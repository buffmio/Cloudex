// Copyright 2026 buffmio
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package audit

import (
	"context"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// RedactedValue replaces sensitive fields inside sanitized audit parameter payloads.
const RedactedValue = "[REDACTED]"

const maxSanitizeDepth = 64

var sensitiveSubstrings = []string{
	"secret",
	"password",
	"private_key",
	"passphrase",
	"token",
	"credentials",
}

// Entry describes an auditable user or system action prior to sanitization and persistence.
type Entry struct {
	ID            uuid.UUID
	UserID        *uuid.UUID
	Username      string
	Role          string
	SourceIP      string
	Action        string
	TargetType    string
	TargetID      string
	ParamsSummary any
	Status        string
	ErrorMessage  string
	DurationMS    int
	CreatedAt     time.Time
}

// LogRow is the sanitized, serialized row persisted to audit_logs.
type LogRow struct {
	ID            uuid.UUID
	UserID        *uuid.UUID
	Username      string
	Role          string
	SourceIP      string
	Action        string
	TargetType    string
	TargetID      string
	ParamsSummary json.RawMessage
	Status        string
	ErrorMessage  string
	DurationMS    int
	CreatedAt     time.Time
}

// Store abstracts audit log persistence.
type Store interface {
	InsertAuditLog(ctx context.Context, row LogRow) error
}

// Recorder writes redacted audit entries.
type Recorder interface {
	Record(ctx context.Context, entry Entry) error
}

// PGStore persists audit logs into PostgreSQL.
type PGStore struct {
	pool *pgxpool.Pool
}

// NewPGStore creates a PostgreSQL-backed audit Store.
func NewPGStore(pool *pgxpool.Pool) *PGStore {
	return &PGStore{pool: pool}
}

func (s *PGStore) InsertAuditLog(ctx context.Context, row LogRow) error {
	if s == nil || s.pool == nil {
		return errors.New("audit: database pool is not initialized")
	}

	params := row.ParamsSummary
	if len(params) == 0 {
		params = json.RawMessage("{}")
	}

	_, err := s.pool.Exec(ctx, `
		INSERT INTO audit_logs (
			id, user_id, username, role, source_ip, action,
			target_type, target_id, params_summary, status, error_message, duration_ms, created_at
		) VALUES (
			$1, $2, $3, $4, $5, $6,
			$7, $8, $9::jsonb, $10, $11, $12, $13
		)
	`,
		row.ID,
		row.UserID,
		row.Username,
		row.Role,
		row.SourceIP,
		row.Action,
		row.TargetType,
		row.TargetID,
		[]byte(params),
		row.Status,
		row.ErrorMessage,
		row.DurationMS,
		row.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("audit: insert audit log: %w", err)
	}
	return nil
}

// Service validates, sanitizes, and records audit entries via a Store.
type Service struct {
	store Store
}

// NewRecorder builds a redacting audit Recorder backed by store.
func NewRecorder(store Store) *Service {
	return &Service{store: store}
}

// NewPGRecorder builds a PostgreSQL-backed redacting audit Recorder.
func NewPGRecorder(pool *pgxpool.Pool) *Service {
	return NewRecorder(NewPGStore(pool))
}

// Record sanitizes entry.ParamsSummary recursively and writes the audit row to the store.
func (s *Service) Record(ctx context.Context, entry Entry) error {
	if s == nil || s.store == nil {
		return errors.New("audit: store is not initialized")
	}
	if strings.TrimSpace(entry.Action) == "" {
		return errors.New("audit: action cannot be empty")
	}

	id := entry.ID
	if id == uuid.Nil {
		id = uuid.New()
	}

	var userID *uuid.UUID
	if entry.UserID != nil && *entry.UserID != uuid.Nil {
		uid := *entry.UserID
		userID = &uid
	}

	status := strings.TrimSpace(entry.Status)
	if status == "" {
		if entry.ErrorMessage != "" {
			status = "failed"
		} else {
			status = "succeeded"
		}
	}

	createdAt := entry.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}

	paramsSummary, err := SanitizeParams(entry.ParamsSummary)
	if err != nil {
		return err
	}

	return s.store.InsertAuditLog(ctx, LogRow{
		ID:            id,
		UserID:        userID,
		Username:      entry.Username,
		Role:          entry.Role,
		SourceIP:      entry.SourceIP,
		Action:        entry.Action,
		TargetType:    entry.TargetType,
		TargetID:      entry.TargetID,
		ParamsSummary: paramsSummary,
		Status:        status,
		ErrorMessage:  entry.ErrorMessage,
		DurationMS:    entry.DurationMS,
		CreatedAt:     createdAt,
	})
}

// SanitizeParams recursively redacts sensitive keys and returns serialized JSONB bytes.
func SanitizeParams(params any) (json.RawMessage, error) {
	if params == nil {
		return json.RawMessage("{}"), nil
	}

	sanitized := sanitizeValue(params, 0)
	if sanitized == nil {
		return json.RawMessage("{}"), nil
	}

	encoded, err := json.Marshal(sanitized)
	if err != nil {
		return nil, fmt.Errorf("audit: marshal sanitized params: %w", err)
	}
	if string(encoded) == "null" {
		return json.RawMessage("{}"), nil
	}
	return json.RawMessage(encoded), nil
}

// SanitizeValue recursively clones maps, slices, structs, and JSON payloads while replacing
// values under sensitive keys with "[REDACTED]".
func SanitizeValue(v any) any {
	return sanitizeValue(v, 0)
}

func isSensitiveKey(key string) bool {
	lower := strings.ToLower(key)
	compact := strings.NewReplacer("_", "", "-", "").Replace(lower)
	for _, needle := range sensitiveSubstrings {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return strings.Contains(compact, "privatekey")
}

func sanitizeValue(v any, depth int) any {
	if v == nil {
		return nil
	}
	if depth >= maxSanitizeDepth {
		return RedactedValue
	}

	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Interface || rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	v = rv.Interface()

	switch typed := v.(type) {
	case json.RawMessage:
		if len(typed) == 0 {
			return nil
		}
		var parsed any
		if err := json.Unmarshal(typed, &parsed); err == nil {
			return sanitizeValue(parsed, depth+1)
		}
		return string(typed)
	case []byte:
		if len(typed) == 0 {
			return ""
		}
		trimmed := strings.TrimSpace(string(typed))
		if isJSONObjectOrArray(trimmed) {
			var parsed any
			if err := json.Unmarshal(typed, &parsed); err == nil {
				return sanitizeValue(parsed, depth+1)
			}
		}
		return string(typed)
	case string:
		trimmed := strings.TrimSpace(typed)
		if isJSONObjectOrArray(trimmed) {
			var parsed any
			if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
				sanitized := sanitizeValue(parsed, depth+1)
				if reencoded, err := json.Marshal(sanitized); err == nil {
					return string(reencoded)
				}
			}
		}
		return typed
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, val := range typed {
			if isSensitiveKey(k) {
				out[k] = RedactedValue
			} else {
				out[k] = sanitizeValue(val, depth+1)
			}
		}
		return out
	case time.Time, uuid.UUID:
		return typed
	}

	// Preserve scalar text-marshaled types (e.g. net.IP, netip.Addr).
	if _, ok := v.(encoding.TextMarshaler); ok {
		return v
	}

	switch rv.Kind() {
	case reflect.String:
		return sanitizeValue(rv.String(), depth+1)
	case reflect.Map:
		out := make(map[string]any, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			k := fmt.Sprint(iter.Key().Interface())
			if isSensitiveKey(k) {
				out[k] = RedactedValue
			} else {
				out[k] = sanitizeValue(iter.Value().Interface(), depth+1)
			}
		}
		return out
	case reflect.Slice, reflect.Array:
		n := rv.Len()
		out := make([]any, 0, n)
		for i := 0; i < n; i++ {
			out = append(out, sanitizeValue(rv.Index(i).Interface(), depth+1))
		}
		return out
	case reflect.Struct:
		return sanitizeStruct(rv, depth)
	default:
		return v
	}
}

func isJSONObjectOrArray(trimmed string) bool {
	return (strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")) ||
		(strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]"))
}

func sanitizeStruct(rv reflect.Value, depth int) map[string]any {
	rt := rv.Type()
	out := make(map[string]any, rt.NumField())
	for i := 0; i < rt.NumField(); i++ {
		sf := rt.Field(i)
		if !sf.IsExported() {
			continue
		}

		jsonName, omitempty, skip := parseJSONTag(sf)
		if skip {
			continue
		}

		fv := rv.Field(i)
		if sf.Anonymous && sf.Tag.Get("json") == "" {
			embedded := sanitizeValue(fv.Interface(), depth+1)
			if embMap, ok := embedded.(map[string]any); ok {
				for k, val := range embMap {
					out[k] = val
				}
				continue
			}
		}

		if omitempty && fv.IsZero() {
			continue
		}

		if isSensitiveKey(jsonName) || isSensitiveKey(sf.Name) {
			out[jsonName] = RedactedValue
			continue
		}
		out[jsonName] = sanitizeValue(fv.Interface(), depth+1)
	}
	return out
}

func parseJSONTag(sf reflect.StructField) (name string, omitempty, skip bool) {
	tag := sf.Tag.Get("json")
	if tag == "-" {
		return "", false, true
	}
	if tag == "" {
		return sf.Name, false, false
	}
	parts := strings.Split(tag, ",")
	name = parts[0]
	if name == "" {
		name = sf.Name
	}
	for _, opt := range parts[1:] {
		if opt == "omitempty" || opt == "omitzero" {
			omitempty = true
		}
	}
	return name, omitempty, false
}
