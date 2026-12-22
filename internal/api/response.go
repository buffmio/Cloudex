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

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/oswald/cloudex/internal/audit"
)

const (
	maxJSONBodyBytes  int64 = 1 << 20 // 1 MiB
	auditWriteTimeout       = 5 * time.Second
)

// Envelope wraps successful JSON API responses.
type Envelope struct {
	Data any   `json:"data"`
	Meta *Meta `json:"meta,omitempty"`
}

// Meta carries pagination metadata for list API responses.
type Meta struct {
	Page       int   `json:"page,omitempty"`
	PageSize   int   `json:"page_size,omitempty"`
	Total      int64 `json:"total,omitempty"`
	TotalPages int   `json:"total_pages,omitempty"`
}

// ErrorBody describes a structured API error.
type ErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
}

// ErrorEnvelope wraps JSON error API responses.
type ErrorEnvelope struct {
	Error ErrorBody `json:"error"`
}

// WriteJSON writes status and wraps data inside the standard {"data": ...} envelope.
func WriteJSON(w http.ResponseWriter, status int, data any) {
	WriteJSONWithMeta(w, status, data, nil)
}

// WriteJSONWithMeta writes status and wraps data and optional meta inside {"data": ..., "meta": ...}.
func WriteJSONWithMeta(w http.ResponseWriter, status int, data any, meta *Meta) {
	WriteRawJSON(w, status, Envelope{
		Data: data,
		Meta: meta,
	})
}

// WriteRawJSON writes an arbitrary JSON payload with status and application/json header.
func WriteRawJSON(w http.ResponseWriter, status int, payload any) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"code":"INTERNAL_ERROR","message":"failed to encode response"}}`))
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(encoded)
	_, _ = w.Write([]byte("\n"))
}

// WriteError writes a structured JSON error envelope.
func WriteError(w http.ResponseWriter, status int, code, msg string, details any) {
	WriteRawJSON(w, status, ErrorEnvelope{
		Error: ErrorBody{
			Code:    code,
			Message: msg,
			Details: details,
		},
	})
}

// DecodeJSON decodes a bounded JSON request body into dst.
func DecodeJSON(r *http.Request, dst any) error {
	return decodeJSON(r, dst, false)
}

// DecodeStrictJSON decodes a bounded JSON request body into dst while rejecting unknown fields.
func DecodeStrictJSON(r *http.Request, dst any) error {
	return decodeJSON(r, dst, true)
}

func decodeJSON(r *http.Request, dst any, disallowUnknown bool) error {
	if r == nil || r.Body == nil {
		return errors.New("request body is empty")
	}

	limited := io.LimitReader(r.Body, maxJSONBodyBytes+1)
	dec := json.NewDecoder(limited)
	if disallowUnknown {
		dec.DisallowUnknownFields()
	}

	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("request body must contain a single JSON object")
	}
	return nil
}

// ClientIP extracts the caller IP address from proxy headers or RemoteAddr.
func ClientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		first, _, _ := strings.Cut(xff, ",")
		if trimmed := strings.TrimSpace(first); trimmed != "" {
			return trimmed
		}
	}
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		return xri
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

// IsSecureRequest reports whether the request arrived over TLS directly or via an HTTPS proxy.
func IsSecureRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

// detachedWriteContext returns a bounded context decoupled from request cancellation so
// post-mutation persistence, operation tracking, and audit writes survive client disconnects.
func detachedWriteContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		return context.WithTimeout(context.Background(), auditWriteTimeout)
	}
	return context.WithTimeout(context.WithoutCancel(ctx), auditWriteTimeout)
}

// recordAuditSafely writes an audit entry using a detached timeout context and logs any failure.
func recordAuditSafely(ctx context.Context, recorder audit.Recorder, entry audit.Entry) {
	if recorder == nil {
		return
	}
	writeCtx, cancel := detachedWriteContext(ctx)
	defer cancel()
	if err := recorder.Record(writeCtx, entry); err != nil {
		slog.Warn("failed to record audit entry",
			"action", entry.Action,
			"target_type", entry.TargetType,
			"target_id", entry.TargetID,
			"status", entry.Status,
			"error", err,
		)
	}
}
