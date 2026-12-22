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
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oswald/cloudex/internal/audit"
	"github.com/oswald/cloudex/internal/auth"
	"github.com/oswald/cloudex/internal/crypto"
	"golang.org/x/crypto/ssh"
)

const (
	defaultAuditPageSize = 20
	maxAuditPageSize     = 100
)

// ErrBastionNotFound indicates the requested managed bastion does not exist.
var ErrBastionNotFound = errors.New("api: bastion not found")

// SSHCredentialListFilter scopes SSH credential listing by RBAC vault groups.
type SSHCredentialListFilter struct {
	All           bool
	AllowedGroups []string
}

// BastionListFilter scopes managed bastion listing by RBAC vault groups.
type BastionListFilter struct {
	All           bool
	AllowedGroups []string
}

// BastionRecord represents a row in bastions joined with its optional credential name.
type BastionRecord struct {
	ID                 uuid.UUID
	Name               string
	Host               string
	Port               int
	Username           string
	SSHCredentialID    *uuid.UUID
	SSHCredentialName  string
	Scope              string
	GroupName          string
	HostKeyFingerprint string
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// AuditLogFilter filters and paginates audit_logs queries.
type AuditLogFilter struct {
	User       string
	Action     string
	TargetType string
	Status     string
	From       *time.Time
	To         *time.Time
	Page       int
	PageSize   int
}

// AuditLogRecord represents a persisted row in audit_logs.
type AuditLogRecord struct {
	ID            uuid.UUID
	UserID        *uuid.UUID
	Username      string
	Role          string
	SourceIP      string
	Action        string
	TargetType    string
	TargetID      string
	ParamsSummary map[string]any
	Status        string
	ErrorMessage  string
	DurationMS    int
	CreatedAt     time.Time
}

// SSHCredentialView is the sanitized API view of an SSH credential; encrypted or plaintext secrets are never serialized.
type SSHCredentialView struct {
	ID            uuid.UUID  `json:"id"`
	Name          string     `json:"name"`
	Username      string     `json:"username"`
	AuthType      string     `json:"auth_type"`
	Scope         string     `json:"scope,omitempty"`
	GroupName     string     `json:"group_name,omitempty"`
	HasPassphrase *bool      `json:"has_passphrase,omitempty"`
	CreatedBy     *uuid.UUID `json:"created_by,omitempty"`
	CreatedAt     *time.Time `json:"created_at,omitempty"`
	UpdatedAt     *time.Time `json:"updated_at,omitempty"`
}

// BastionView is the API representation of a managed bastion host.
type BastionView struct {
	ID                 uuid.UUID  `json:"id"`
	Name               string     `json:"name"`
	Host               string     `json:"host"`
	Port               int        `json:"port"`
	Username           string     `json:"username"`
	SSHCredentialID    *uuid.UUID `json:"ssh_credential_id,omitempty"`
	SSHCredentialName  string     `json:"ssh_credential_name,omitempty"`
	Scope              string     `json:"scope"`
	GroupName          string     `json:"group_name,omitempty"`
	HostKeyFingerprint string     `json:"host_key_fingerprint"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

// AuditLogView is the API representation of an audit log entry.
type AuditLogView struct {
	ID            uuid.UUID      `json:"id"`
	UserID        *uuid.UUID     `json:"user_id,omitempty"`
	Username      string         `json:"username"`
	Role          string         `json:"role"`
	SourceIP      string         `json:"source_ip"`
	Action        string         `json:"action"`
	TargetType    string         `json:"target_type"`
	TargetID      string         `json:"target_id"`
	ParamsSummary map[string]any `json:"params_summary"`
	Status        string         `json:"status"`
	ErrorMessage  string         `json:"error_message,omitempty"`
	DurationMS    int            `json:"duration_ms"`
	CreatedAt     time.Time      `json:"created_at"`
}

// VaultStore abstracts persistence for SSH credentials, managed bastions, and audit logs.
type VaultStore interface {
	ListSSHCredentials(ctx context.Context, filter SSHCredentialListFilter) ([]SSHCredentialRecord, error)
	GetSSHCredential(ctx context.Context, id uuid.UUID) (SSHCredentialRecord, bool, error)
	CreateSSHCredential(ctx context.Context, rec SSHCredentialRecord) (SSHCredentialRecord, error)
	UpdateSSHCredential(ctx context.Context, rec SSHCredentialRecord) (SSHCredentialRecord, error)
	DeleteSSHCredential(ctx context.Context, id uuid.UUID) (bool, error)

	ListBastions(ctx context.Context, filter BastionListFilter) ([]BastionRecord, error)
	GetBastion(ctx context.Context, id uuid.UUID) (BastionRecord, bool, error)
	CreateBastion(ctx context.Context, rec BastionRecord) (BastionRecord, error)
	UpdateBastion(ctx context.Context, rec BastionRecord) (BastionRecord, error)
	DeleteBastion(ctx context.Context, id uuid.UUID) (bool, error)

	ListAuditLogs(ctx context.Context, filter AuditLogFilter) ([]AuditLogRecord, int64, error)
}

// PGVaultStore implements VaultStore backed by PostgreSQL.
type PGVaultStore struct {
	pool *pgxpool.Pool
	vms  *PGVMStore
}

// NewPGVaultStore creates a PostgreSQL-backed VaultStore.
func NewPGVaultStore(pool *pgxpool.Pool) *PGVaultStore {
	return &PGVaultStore{
		pool: pool,
		vms:  NewPGVMStore(pool),
	}
}

func (s *PGVaultStore) ensurePool() error {
	if s == nil || s.pool == nil {
		return errors.New("api: database pool is not initialized")
	}
	return nil
}

func (s *PGVaultStore) ListSSHCredentials(ctx context.Context, filter SSHCredentialListFilter) ([]SSHCredentialRecord, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	query := `
		SELECT id, name, username, auth_type, secret_enc, passphrase_enc, scope, group_name, created_by, created_at, updated_at
		FROM ssh_credentials
	`
	var args []any
	if !filter.All {
		if len(filter.AllowedGroups) == 0 {
			query += ` WHERE scope = 'global'`
		} else {
			query += ` WHERE scope = 'global' OR (scope = 'group' AND group_name <> '' AND group_name = ANY($1))`
			args = append(args, filter.AllowedGroups)
		}
	}
	query += ` ORDER BY created_at ASC, name ASC`

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("api: list ssh_credentials: %w", err)
	}
	defer rows.Close()

	var out []SSHCredentialRecord
	for rows.Next() {
		var rec SSHCredentialRecord
		if err := rows.Scan(
			&rec.ID, &rec.Name, &rec.Username, &rec.AuthType,
			&rec.SecretEnc, &rec.PassphraseEnc, &rec.Scope, &rec.GroupName,
			&rec.CreatedBy, &rec.CreatedAt, &rec.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("api: scan ssh_credential: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("api: iterate ssh_credentials: %w", err)
	}
	return out, nil
}

func (s *PGVaultStore) GetSSHCredential(ctx context.Context, id uuid.UUID) (SSHCredentialRecord, bool, error) {
	if err := s.ensurePool(); err != nil {
		return SSHCredentialRecord{}, false, err
	}
	return s.vms.GetSSHCredential(ctx, id)
}

func (s *PGVaultStore) CreateSSHCredential(ctx context.Context, rec SSHCredentialRecord) (SSHCredentialRecord, error) {
	if err := s.ensurePool(); err != nil {
		return SSHCredentialRecord{}, err
	}
	if rec.ID == uuid.Nil {
		rec.ID = uuid.New()
	}
	var out SSHCredentialRecord
	err := s.pool.QueryRow(ctx, `
		INSERT INTO ssh_credentials (
			id, name, username, auth_type, secret_enc, passphrase_enc, scope, group_name, created_by
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING id, name, username, auth_type, secret_enc, passphrase_enc, scope, group_name, created_by, created_at, updated_at
	`,
		rec.ID, rec.Name, rec.Username, rec.AuthType, rec.SecretEnc, rec.PassphraseEnc, rec.Scope, rec.GroupName, rec.CreatedBy,
	).Scan(
		&out.ID, &out.Name, &out.Username, &out.AuthType,
		&out.SecretEnc, &out.PassphraseEnc, &out.Scope, &out.GroupName,
		&out.CreatedBy, &out.CreatedAt, &out.UpdatedAt,
	)
	if err != nil {
		return SSHCredentialRecord{}, fmt.Errorf("api: insert ssh_credential: %w", err)
	}
	return out, nil
}

func (s *PGVaultStore) UpdateSSHCredential(ctx context.Context, rec SSHCredentialRecord) (SSHCredentialRecord, error) {
	if err := s.ensurePool(); err != nil {
		return SSHCredentialRecord{}, err
	}
	var out SSHCredentialRecord
	err := s.pool.QueryRow(ctx, `
		UPDATE ssh_credentials
		SET name = $2,
		    username = $3,
		    auth_type = $4,
		    secret_enc = $5,
		    passphrase_enc = $6,
		    scope = $7,
		    group_name = $8,
		    updated_at = NOW()
		WHERE id = $1
		RETURNING id, name, username, auth_type, secret_enc, passphrase_enc, scope, group_name, created_by, created_at, updated_at
	`,
		rec.ID, rec.Name, rec.Username, rec.AuthType, rec.SecretEnc, rec.PassphraseEnc, rec.Scope, rec.GroupName,
	).Scan(
		&out.ID, &out.Name, &out.Username, &out.AuthType,
		&out.SecretEnc, &out.PassphraseEnc, &out.Scope, &out.GroupName,
		&out.CreatedBy, &out.CreatedAt, &out.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SSHCredentialRecord{}, ErrSSHCredentialNotFound
		}
		return SSHCredentialRecord{}, fmt.Errorf("api: update ssh_credential: %w", err)
	}
	return out, nil
}

func (s *PGVaultStore) DeleteSSHCredential(ctx context.Context, id uuid.UUID) (bool, error) {
	if err := s.ensurePool(); err != nil {
		return false, err
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM ssh_credentials WHERE id = $1`, id)
	if err != nil {
		return false, fmt.Errorf("api: delete ssh_credential: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

func (s *PGVaultStore) ListBastions(ctx context.Context, filter BastionListFilter) ([]BastionRecord, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	query := `
		SELECT b.id, b.name, b.host, b.port, b.username, b.ssh_credential_id,
		       COALESCE(c.name, ''), b.scope, b.group_name, b.host_key_fingerprint,
		       b.created_at, b.updated_at
		FROM bastions b
		LEFT JOIN ssh_credentials c ON c.id = b.ssh_credential_id
	`
	var args []any
	if !filter.All {
		if len(filter.AllowedGroups) == 0 {
			query += ` WHERE b.scope = 'global'`
		} else {
			query += ` WHERE b.scope = 'global' OR (b.scope = 'group' AND b.group_name <> '' AND b.group_name = ANY($1))`
			args = append(args, filter.AllowedGroups)
		}
	}
	query += ` ORDER BY b.created_at ASC, b.name ASC`

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("api: list bastions: %w", err)
	}
	defer rows.Close()

	var out []BastionRecord
	for rows.Next() {
		var rec BastionRecord
		if err := rows.Scan(
			&rec.ID, &rec.Name, &rec.Host, &rec.Port, &rec.Username,
			&rec.SSHCredentialID, &rec.SSHCredentialName, &rec.Scope, &rec.GroupName,
			&rec.HostKeyFingerprint, &rec.CreatedAt, &rec.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("api: scan bastion: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("api: iterate bastions: %w", err)
	}
	return out, nil
}

func (s *PGVaultStore) GetBastion(ctx context.Context, id uuid.UUID) (BastionRecord, bool, error) {
	if err := s.ensurePool(); err != nil {
		return BastionRecord{}, false, err
	}
	var rec BastionRecord
	err := s.pool.QueryRow(ctx, `
		SELECT b.id, b.name, b.host, b.port, b.username, b.ssh_credential_id,
		       COALESCE(c.name, ''), b.scope, b.group_name, b.host_key_fingerprint,
		       b.created_at, b.updated_at
		FROM bastions b
		LEFT JOIN ssh_credentials c ON c.id = b.ssh_credential_id
		WHERE b.id = $1
	`, id).Scan(
		&rec.ID, &rec.Name, &rec.Host, &rec.Port, &rec.Username,
		&rec.SSHCredentialID, &rec.SSHCredentialName, &rec.Scope, &rec.GroupName,
		&rec.HostKeyFingerprint, &rec.CreatedAt, &rec.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return BastionRecord{}, false, nil
		}
		return BastionRecord{}, false, fmt.Errorf("api: get bastion: %w", err)
	}
	return rec, true, nil
}

func (s *PGVaultStore) CreateBastion(ctx context.Context, rec BastionRecord) (BastionRecord, error) {
	if err := s.ensurePool(); err != nil {
		return BastionRecord{}, err
	}
	if rec.ID == uuid.Nil {
		rec.ID = uuid.New()
	}
	var id uuid.UUID
	err := s.pool.QueryRow(ctx, `
		INSERT INTO bastions (
			id, name, host, port, username, ssh_credential_id, scope, group_name, host_key_fingerprint
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING id
	`,
		rec.ID, rec.Name, rec.Host, rec.Port, rec.Username, rec.SSHCredentialID, rec.Scope, rec.GroupName, rec.HostKeyFingerprint,
	).Scan(&id)
	if err != nil {
		return BastionRecord{}, fmt.Errorf("api: insert bastion: %w", err)
	}
	saved, found, err := s.GetBastion(ctx, id)
	if err != nil {
		return BastionRecord{}, err
	}
	if !found {
		return BastionRecord{}, ErrBastionNotFound
	}
	return saved, nil
}

func (s *PGVaultStore) UpdateBastion(ctx context.Context, rec BastionRecord) (BastionRecord, error) {
	if err := s.ensurePool(); err != nil {
		return BastionRecord{}, err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE bastions
		SET name = $2,
		    host = $3,
		    port = $4,
		    username = $5,
		    ssh_credential_id = $6,
		    scope = $7,
		    group_name = $8,
		    host_key_fingerprint = $9,
		    updated_at = NOW()
		WHERE id = $1
	`,
		rec.ID, rec.Name, rec.Host, rec.Port, rec.Username, rec.SSHCredentialID, rec.Scope, rec.GroupName, rec.HostKeyFingerprint,
	)
	if err != nil {
		return BastionRecord{}, fmt.Errorf("api: update bastion: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return BastionRecord{}, ErrBastionNotFound
	}
	saved, found, err := s.GetBastion(ctx, rec.ID)
	if err != nil {
		return BastionRecord{}, err
	}
	if !found {
		return BastionRecord{}, ErrBastionNotFound
	}
	return saved, nil
}

func (s *PGVaultStore) DeleteBastion(ctx context.Context, id uuid.UUID) (bool, error) {
	if err := s.ensurePool(); err != nil {
		return false, err
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM bastions WHERE id = $1`, id)
	if err != nil {
		return false, fmt.Errorf("api: delete bastion: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

func (s *PGVaultStore) ListAuditLogs(ctx context.Context, filter AuditLogFilter) ([]AuditLogRecord, int64, error) {
	if err := s.ensurePool(); err != nil {
		return nil, 0, err
	}
	page := filter.Page
	if page <= 0 {
		page = 1
	}
	pageSize := filter.PageSize
	if pageSize <= 0 {
		pageSize = defaultAuditPageSize
	}
	if pageSize > maxAuditPageSize {
		pageSize = maxAuditPageSize
	}

	var conditions []string
	var args []any
	argIdx := 1

	if filter.User != "" {
		if parsedUID, err := uuid.Parse(filter.User); err == nil && parsedUID != uuid.Nil {
			conditions = append(conditions, fmt.Sprintf("(user_id = $%d OR LOWER(username) = LOWER($%d))", argIdx, argIdx+1))
			args = append(args, parsedUID, filter.User)
			argIdx += 2
		} else {
			conditions = append(conditions, fmt.Sprintf("LOWER(username) = LOWER($%d)", argIdx))
			args = append(args, filter.User)
			argIdx++
		}
	}
	if filter.Action != "" {
		conditions = append(conditions, fmt.Sprintf("action = $%d", argIdx))
		args = append(args, filter.Action)
		argIdx++
	}
	if filter.TargetType != "" {
		conditions = append(conditions, fmt.Sprintf("target_type = $%d", argIdx))
		args = append(args, filter.TargetType)
		argIdx++
	}
	if filter.Status != "" {
		conditions = append(conditions, fmt.Sprintf("status = $%d", argIdx))
		args = append(args, filter.Status)
		argIdx++
	}
	if filter.From != nil {
		conditions = append(conditions, fmt.Sprintf("created_at >= $%d", argIdx))
		args = append(args, *filter.From)
		argIdx++
	}
	if filter.To != nil {
		conditions = append(conditions, fmt.Sprintf("created_at <= $%d", argIdx))
		args = append(args, *filter.To)
		argIdx++
	}

	whereClause := ""
	if len(conditions) > 0 {
		whereClause = "WHERE " + strings.Join(conditions, " AND ")
	}

	var total int64
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM audit_logs `+whereClause, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("api: count audit_logs: %w", err)
	}
	if total == 0 {
		return []AuditLogRecord{}, 0, nil
	}

	offset := (page - 1) * pageSize
	dataSQL := fmt.Sprintf(`
		SELECT id, user_id, username, role, source_ip, action,
		       target_type, target_id, params_summary, status, error_message, duration_ms, created_at
		FROM audit_logs
		%s
		ORDER BY created_at DESC, id DESC
		LIMIT $%d OFFSET $%d
	`, whereClause, argIdx, argIdx+1)
	args = append(args, pageSize, offset)

	rows, err := s.pool.Query(ctx, dataSQL, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("api: list audit_logs: %w", err)
	}
	defer rows.Close()

	out := make([]AuditLogRecord, 0)
	for rows.Next() {
		var rec AuditLogRecord
		var paramsRaw []byte
		if err := rows.Scan(
			&rec.ID, &rec.UserID, &rec.Username, &rec.Role, &rec.SourceIP, &rec.Action,
			&rec.TargetType, &rec.TargetID, &paramsRaw, &rec.Status, &rec.ErrorMessage, &rec.DurationMS, &rec.CreatedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("api: scan audit_log: %w", err)
		}
		rec.ParamsSummary = decodeJSONAnyMap(paramsRaw)
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("api: iterate audit_logs: %w", err)
	}
	return out, total, nil
}

// VaultHandler exposes SSH credential vault, managed bastion, and audit log query APIs.
type VaultHandler struct {
	store      VaultStore
	cipher     *crypto.Cipher
	authorizer *auth.Authorizer
	audit      audit.Recorder
}

// NewVaultHandler constructs a VaultHandler.
func NewVaultHandler(
	store VaultStore,
	cipher *crypto.Cipher,
	authorizer *auth.Authorizer,
	recorder audit.Recorder,
) *VaultHandler {
	return &VaultHandler{
		store:      store,
		cipher:     cipher,
		authorizer: authorizer,
		audit:      recorder,
	}
}

type createSSHCredentialRequest struct {
	Name       string `json:"name"`
	Username   string `json:"username"`
	AuthType   string `json:"auth_type"`
	Secret     string `json:"secret"`
	Passphrase string `json:"passphrase"`
	Scope      string `json:"scope"`
	GroupName  string `json:"group_name"`
}

type updateSSHCredentialRequest struct {
	Name            *string `json:"name"`
	Username        *string `json:"username"`
	AuthType        *string `json:"auth_type"`
	Secret          *string `json:"secret"`
	Passphrase      *string `json:"passphrase"`
	ClearPassphrase bool    `json:"clear_passphrase"`
	Scope           *string `json:"scope"`
	GroupName       *string `json:"group_name"`
}

type optionalUUIDField struct {
	Set   bool
	Value *uuid.UUID
}

func (o *optionalUUIDField) UnmarshalJSON(data []byte) error {
	o.Set = true
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		o.Value = nil
		return nil
	}
	var id uuid.UUID
	if err := json.Unmarshal(data, &id); err != nil {
		return err
	}
	o.Value = &id
	return nil
}

type createBastionRequest struct {
	Name               string     `json:"name"`
	Host               string     `json:"host"`
	Port               int        `json:"port"`
	Username           string     `json:"username"`
	SSHCredentialID    *uuid.UUID `json:"ssh_credential_id"`
	Scope              string     `json:"scope"`
	GroupName          string     `json:"group_name"`
	HostKeyFingerprint string     `json:"host_key_fingerprint"`
}

type updateBastionRequest struct {
	Name               *string           `json:"name"`
	Host               *string           `json:"host"`
	Port               *int              `json:"port"`
	Username           *string           `json:"username"`
	SSHCredentialID    optionalUUIDField `json:"ssh_credential_id"`
	Scope              *string           `json:"scope"`
	GroupName          *string           `json:"group_name"`
	HostKeyFingerprint *string           `json:"host_key_fingerprint"`
}

// ListSSHCredentials handles GET /api/v1/ssh-credentials.
// Admin sees all credentials; Operator may only query with ?selectable=true scoped to global + inherited groups; Viewer is blocked.
func (h *VaultHandler) ListSSHCredentials(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "vault service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	if principal.Role != auth.RoleAdmin && principal.Role != auth.RoleOperator {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for ssh credentials", nil)
		return
	}

	selectable := false
	if rawSel := strings.TrimSpace(r.URL.Query().Get("selectable")); rawSel != "" {
		parsed, err := strconv.ParseBool(rawSel)
		if err != nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "selectable must be a boolean", nil)
			return
		}
		selectable = parsed
	}

	if principal.Role == auth.RoleOperator && !selectable {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "operators may only query selectable=true ssh credentials", nil)
		return
	}

	allowedGroups, allGroups, err := h.authorizer.AllowedGroupsForVault(r.Context(), principal)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to resolve vault permissions", nil)
		return
	}
	if !allGroups && principal.Role != auth.RoleOperator {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for ssh credentials", nil)
		return
	}

	records, err := h.store.ListSSHCredentials(r.Context(), SSHCredentialListFilter{
		All:           allGroups,
		AllowedGroups: allowedGroups,
	})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list ssh credentials", nil)
		return
	}

	views := make([]SSHCredentialView, 0, len(records))
	for _, rec := range records {
		views = append(views, toSSHCredentialView(rec, selectable))
	}
	WriteJSON(w, http.StatusOK, views)
}

// CreateSSHCredential handles POST /api/v1/ssh-credentials (Admin only).
func (h *VaultHandler) CreateSSHCredential(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil || h.cipher == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "vault service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	if principal.Role != auth.RoleAdmin {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "admin privileges required", nil)
		return
	}

	var req createSSHCredentialRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	name := strings.TrimSpace(req.Name)
	username := strings.TrimSpace(req.Username)
	authType := strings.TrimSpace(req.AuthType)
	if name == "" || username == "" {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "name and username are required", nil)
		return
	}
	if authType != "key" && authType != "password" {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "auth_type must be key or password", nil)
		return
	}
	if req.Secret == "" {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "secret is required", nil)
		return
	}
	if authType == "password" && req.Passphrase != "" {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "passphrase is only valid for key credentials", nil)
		return
	}

	scope, groupName, err := normalizeVaultScope(req.Scope, req.GroupName)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	if authType == "key" {
		if err := validateSSHPrivateKeyMaterial([]byte(req.Secret), []byte(req.Passphrase)); err != nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
			return
		}
	}

	secretEnc, err := h.cipher.Encrypt([]byte(req.Secret))
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to encrypt ssh credential secret", nil)
		return
	}
	var passEnc []byte
	if req.Passphrase != "" {
		passEnc, err = h.cipher.Encrypt([]byte(req.Passphrase))
		if err != nil {
			WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to encrypt ssh credential passphrase", nil)
			return
		}
	}

	created, err := h.store.CreateSSHCredential(r.Context(), SSHCredentialRecord{
		ID:            uuid.New(),
		Name:          name,
		Username:      username,
		AuthType:      authType,
		SecretEnc:     secretEnc,
		PassphraseEnc: passEnc,
		Scope:         scope,
		GroupName:     groupName,
		CreatedBy:     principalUserIDPtr(principal),
	})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to create ssh credential", nil)
		return
	}

	h.recordAudit(r.Context(), principal, r, "ssh_credential.create", "ssh_credential", created.ID.String(), map[string]any{
		"name":           created.Name,
		"username":       created.Username,
		"auth_type":      created.AuthType,
		"scope":          created.Scope,
		"group_name":     created.GroupName,
		"passphrase_set": len(created.PassphraseEnc) > 0,
	}, "succeeded", "", int(time.Since(start).Milliseconds()))

	WriteJSON(w, http.StatusCreated, toSSHCredentialView(created, false))
}

// UpdateSSHCredential handles PATCH /api/v1/ssh-credentials/{id} (Admin only).
func (h *VaultHandler) UpdateSSHCredential(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil || h.cipher == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "vault service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	if principal.Role != auth.RoleAdmin {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "admin privileges required", nil)
		return
	}
	credID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid ssh credential id", nil)
		return
	}

	var req updateSSHCredentialRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	existing, found, err := h.store.GetSSHCredential(r.Context(), credID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load ssh credential", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "SSH_CREDENTIAL_NOT_FOUND", "ssh credential not found", nil)
		return
	}

	updated := existing
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "name cannot be empty", nil)
			return
		}
		updated.Name = name
	}
	if req.Username != nil {
		user := strings.TrimSpace(*req.Username)
		if user == "" {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "username cannot be empty", nil)
			return
		}
		updated.Username = user
	}
	if req.AuthType != nil {
		at := strings.TrimSpace(*req.AuthType)
		if at != "key" && at != "password" {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "auth_type must be key or password", nil)
			return
		}
		updated.AuthType = at
	}
	if req.Scope != nil || req.GroupName != nil {
		rawScope := updated.Scope
		if req.Scope != nil {
			rawScope = *req.Scope
		}
		rawGroup := updated.GroupName
		if req.GroupName != nil {
			rawGroup = *req.GroupName
		} else if req.Scope != nil && strings.TrimSpace(*req.Scope) == "global" {
			rawGroup = ""
		}
		scope, groupName, err := normalizeVaultScope(rawScope, rawGroup)
		if err != nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
			return
		}
		updated.Scope = scope
		updated.GroupName = groupName
	}

	if updated.AuthType == "password" {
		if req.Passphrase != nil && *req.Passphrase != "" {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "passphrase is only valid for key credentials", nil)
			return
		}
		updated.PassphraseEnc = nil
	}

	if req.Secret != nil || req.Passphrase != nil || req.ClearPassphrase || updated.AuthType != existing.AuthType {
		var secretPlain []byte
		if req.Secret != nil {
			if *req.Secret == "" {
				WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "secret cannot be empty", nil)
				return
			}
			secretPlain = []byte(*req.Secret)
		} else {
			secretPlain, err = h.cipher.Decrypt(existing.SecretEnc)
			if err != nil {
				WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to decrypt existing ssh credential", nil)
				return
			}
		}

		var passPlain []byte
		switch {
		case updated.AuthType == "password" || req.ClearPassphrase:
			passPlain = nil
		case req.Passphrase != nil:
			if *req.Passphrase != "" {
				passPlain = []byte(*req.Passphrase)
			}
		case len(existing.PassphraseEnc) > 0:
			passPlain, err = h.cipher.Decrypt(existing.PassphraseEnc)
			if err != nil {
				WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to decrypt existing passphrase", nil)
				return
			}
		}

		if updated.AuthType == "key" {
			if err := validateSSHPrivateKeyMaterial(secretPlain, passPlain); err != nil {
				WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
				return
			}
		}

		if req.Secret != nil {
			updated.SecretEnc, err = h.cipher.Encrypt(secretPlain)
			if err != nil {
				WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to encrypt ssh credential secret", nil)
				return
			}
		}
		if updated.AuthType == "password" || req.ClearPassphrase {
			updated.PassphraseEnc = nil
		} else if req.Passphrase != nil {
			if *req.Passphrase == "" {
				updated.PassphraseEnc = nil
			} else {
				updated.PassphraseEnc, err = h.cipher.Encrypt(passPlain)
				if err != nil {
					WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to encrypt ssh credential passphrase", nil)
					return
				}
			}
		}
	}

	saved, err := h.store.UpdateSSHCredential(r.Context(), updated)
	if err != nil {
		if errors.Is(err, ErrSSHCredentialNotFound) {
			WriteError(w, http.StatusNotFound, "SSH_CREDENTIAL_NOT_FOUND", "ssh credential not found", nil)
			return
		}
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to update ssh credential", nil)
		return
	}

	h.recordAudit(r.Context(), principal, r, "ssh_credential.update", "ssh_credential", saved.ID.String(), map[string]any{
		"name":           saved.Name,
		"username":       saved.Username,
		"auth_type":      saved.AuthType,
		"scope":          saved.Scope,
		"group_name":     saved.GroupName,
		"secret_rotated": req.Secret != nil,
		"passphrase_set": len(saved.PassphraseEnc) > 0,
	}, "succeeded", "", int(time.Since(start).Milliseconds()))

	WriteJSON(w, http.StatusOK, toSSHCredentialView(saved, false))
}

// DeleteSSHCredential handles DELETE /api/v1/ssh-credentials/{id} (Admin only).
func (h *VaultHandler) DeleteSSHCredential(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "vault service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	if principal.Role != auth.RoleAdmin {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "admin privileges required", nil)
		return
	}
	credID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid ssh credential id", nil)
		return
	}

	existing, found, err := h.store.GetSSHCredential(r.Context(), credID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load ssh credential", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "SSH_CREDENTIAL_NOT_FOUND", "ssh credential not found", nil)
		return
	}

	deleted, err := h.store.DeleteSSHCredential(r.Context(), credID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to delete ssh credential", nil)
		return
	}
	if !deleted {
		WriteError(w, http.StatusNotFound, "SSH_CREDENTIAL_NOT_FOUND", "ssh credential not found", nil)
		return
	}

	h.recordAudit(r.Context(), principal, r, "ssh_credential.delete", "ssh_credential", credID.String(), map[string]any{
		"name":       existing.Name,
		"auth_type":  existing.AuthType,
		"scope":      existing.Scope,
		"group_name": existing.GroupName,
	}, "succeeded", "", int(time.Since(start).Milliseconds()))

	WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": credID})
}

// ListBastions handles GET /api/v1/bastions (Admin sees all; Operator sees global + inherited groups; Viewer is blocked).
func (h *VaultHandler) ListBastions(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "vault service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	if principal.Role != auth.RoleAdmin && principal.Role != auth.RoleOperator {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for bastions", nil)
		return
	}

	allowedGroups, allGroups, err := h.authorizer.AllowedGroupsForVault(r.Context(), principal)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to resolve bastion permissions", nil)
		return
	}
	if !allGroups && principal.Role != auth.RoleOperator {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for bastions", nil)
		return
	}

	records, err := h.store.ListBastions(r.Context(), BastionListFilter{
		All:           allGroups,
		AllowedGroups: allowedGroups,
	})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list bastions", nil)
		return
	}

	views := make([]BastionView, 0, len(records))
	for _, rec := range records {
		views = append(views, toBastionView(rec))
	}
	WriteJSON(w, http.StatusOK, views)
}

// CreateBastion handles POST /api/v1/bastions (Admin only).
func (h *VaultHandler) CreateBastion(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "vault service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	if principal.Role != auth.RoleAdmin {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "admin privileges required", nil)
		return
	}

	var req createBastionRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	name := strings.TrimSpace(req.Name)
	host := strings.TrimSpace(req.Host)
	if name == "" {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "name is required", nil)
		return
	}
	if err := validateBastionHost(host); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	port := req.Port
	if port == 0 {
		port = 22
	}
	if port < 1 || port > 65535 {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "port must be between 1 and 65535", nil)
		return
	}

	scope, groupName, err := normalizeVaultScope(req.Scope, req.GroupName)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	fp := strings.TrimSpace(req.HostKeyFingerprint)
	if fp != "" && !isValidSHA256Fingerprint(fp) {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "host_key_fingerprint must be a valid SHA256 fingerprint", nil)
		return
	}

	var credID *uuid.UUID
	if req.SSHCredentialID != nil {
		if *req.SSHCredentialID == uuid.Nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid ssh_credential_id", nil)
			return
		}
		if _, found, err := h.store.GetSSHCredential(r.Context(), *req.SSHCredentialID); err != nil {
			WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to verify ssh_credential_id", nil)
			return
		} else if !found {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "referenced ssh_credential_id does not exist", nil)
			return
		}
		idCopy := *req.SSHCredentialID
		credID = &idCopy
	}

	created, err := h.store.CreateBastion(r.Context(), BastionRecord{
		ID:                 uuid.New(),
		Name:               name,
		Host:               host,
		Port:               port,
		Username:           strings.TrimSpace(req.Username),
		SSHCredentialID:    credID,
		Scope:              scope,
		GroupName:          groupName,
		HostKeyFingerprint: fp,
	})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to create bastion", nil)
		return
	}

	h.recordAudit(r.Context(), principal, r, "bastion.create", "bastion", created.ID.String(), map[string]any{
		"name":              created.Name,
		"host":              created.Host,
		"port":              created.Port,
		"username":          created.Username,
		"ssh_credential_id": created.SSHCredentialID,
		"scope":             created.Scope,
		"group_name":        created.GroupName,
	}, "succeeded", "", int(time.Since(start).Milliseconds()))

	WriteJSON(w, http.StatusCreated, toBastionView(created))
}

// UpdateBastion handles PATCH /api/v1/bastions/{id} (Admin only).
func (h *VaultHandler) UpdateBastion(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "vault service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	if principal.Role != auth.RoleAdmin {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "admin privileges required", nil)
		return
	}
	bastionID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid bastion id", nil)
		return
	}

	var req updateBastionRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	existing, found, err := h.store.GetBastion(r.Context(), bastionID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load bastion", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "BASTION_NOT_FOUND", "bastion not found", nil)
		return
	}

	updated := existing
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "name cannot be empty", nil)
			return
		}
		updated.Name = name
	}
	if req.Host != nil {
		host := strings.TrimSpace(*req.Host)
		if err := validateBastionHost(host); err != nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
			return
		}
		updated.Host = host
	}
	if req.Port != nil {
		if *req.Port < 1 || *req.Port > 65535 {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "port must be between 1 and 65535", nil)
			return
		}
		updated.Port = *req.Port
	}
	if req.Username != nil {
		updated.Username = strings.TrimSpace(*req.Username)
	}
	if req.SSHCredentialID.Set {
		if req.SSHCredentialID.Value == nil {
			updated.SSHCredentialID = nil
		} else {
			if *req.SSHCredentialID.Value == uuid.Nil {
				WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid ssh_credential_id", nil)
				return
			}
			if _, found, err := h.store.GetSSHCredential(r.Context(), *req.SSHCredentialID.Value); err != nil {
				WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to verify ssh_credential_id", nil)
				return
			} else if !found {
				WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "referenced ssh_credential_id does not exist", nil)
				return
			}
			idCopy := *req.SSHCredentialID.Value
			updated.SSHCredentialID = &idCopy
		}
	}
	if req.Scope != nil || req.GroupName != nil {
		rawScope := updated.Scope
		if req.Scope != nil {
			rawScope = *req.Scope
		}
		rawGroup := updated.GroupName
		if req.GroupName != nil {
			rawGroup = *req.GroupName
		} else if req.Scope != nil && strings.TrimSpace(*req.Scope) == "global" {
			rawGroup = ""
		}
		scope, groupName, err := normalizeVaultScope(rawScope, rawGroup)
		if err != nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
			return
		}
		updated.Scope = scope
		updated.GroupName = groupName
	}
	if req.HostKeyFingerprint != nil {
		fp := strings.TrimSpace(*req.HostKeyFingerprint)
		if fp != "" && !isValidSHA256Fingerprint(fp) {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "host_key_fingerprint must be a valid SHA256 fingerprint", nil)
			return
		}
		updated.HostKeyFingerprint = fp
	}

	saved, err := h.store.UpdateBastion(r.Context(), updated)
	if err != nil {
		if errors.Is(err, ErrBastionNotFound) {
			WriteError(w, http.StatusNotFound, "BASTION_NOT_FOUND", "bastion not found", nil)
			return
		}
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to update bastion", nil)
		return
	}

	h.recordAudit(r.Context(), principal, r, "bastion.update", "bastion", saved.ID.String(), map[string]any{
		"name":              saved.Name,
		"host":              saved.Host,
		"port":              saved.Port,
		"username":          saved.Username,
		"ssh_credential_id": saved.SSHCredentialID,
		"scope":             saved.Scope,
		"group_name":        saved.GroupName,
	}, "succeeded", "", int(time.Since(start).Milliseconds()))

	WriteJSON(w, http.StatusOK, toBastionView(saved))
}

// DeleteBastion handles DELETE /api/v1/bastions/{id} (Admin only).
func (h *VaultHandler) DeleteBastion(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "vault service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	if principal.Role != auth.RoleAdmin {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "admin privileges required", nil)
		return
	}
	bastionID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid bastion id", nil)
		return
	}

	existing, found, err := h.store.GetBastion(r.Context(), bastionID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load bastion", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "BASTION_NOT_FOUND", "bastion not found", nil)
		return
	}

	deleted, err := h.store.DeleteBastion(r.Context(), bastionID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to delete bastion", nil)
		return
	}
	if !deleted {
		WriteError(w, http.StatusNotFound, "BASTION_NOT_FOUND", "bastion not found", nil)
		return
	}

	h.recordAudit(r.Context(), principal, r, "bastion.delete", "bastion", bastionID.String(), map[string]any{
		"name":       existing.Name,
		"host":       existing.Host,
		"port":       existing.Port,
		"scope":      existing.Scope,
		"group_name": existing.GroupName,
	}, "succeeded", "", int(time.Since(start).Milliseconds()))

	WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": bastionID})
}

// ListAuditLogs handles GET /api/v1/audit-logs (Admin only).
func (h *VaultHandler) ListAuditLogs(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "audit service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	if principal.Role != auth.RoleAdmin {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "admin privileges required", nil)
		return
	}

	q := r.URL.Query()
	page := 1
	if rawPage := strings.TrimSpace(q.Get("page")); rawPage != "" {
		parsed, err := strconv.Atoi(rawPage)
		if err != nil || parsed <= 0 {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "page must be a positive integer", nil)
			return
		}
		page = parsed
	}
	pageSize := defaultAuditPageSize
	if rawSize := strings.TrimSpace(q.Get("page_size")); rawSize != "" {
		parsed, err := strconv.Atoi(rawSize)
		if err != nil || parsed <= 0 {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "page_size must be a positive integer", nil)
			return
		}
		if parsed > maxAuditPageSize {
			parsed = maxAuditPageSize
		}
		pageSize = parsed
	}

	var fromTime *time.Time
	if rawFrom := strings.TrimSpace(q.Get("from")); rawFrom != "" {
		parsed, err := parseAuditQueryTime(rawFrom, false)
		if err != nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid from timestamp (expected RFC3339 or YYYY-MM-DD)", nil)
			return
		}
		fromTime = &parsed
	}
	var toTime *time.Time
	if rawTo := strings.TrimSpace(q.Get("to")); rawTo != "" {
		parsed, err := parseAuditQueryTime(rawTo, true)
		if err != nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid to timestamp (expected RFC3339 or YYYY-MM-DD)", nil)
			return
		}
		toTime = &parsed
	}
	if fromTime != nil && toTime != nil && fromTime.After(*toTime) {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "from cannot be later than to", nil)
		return
	}

	records, total, err := h.store.ListAuditLogs(r.Context(), AuditLogFilter{
		User:       strings.TrimSpace(q.Get("user")),
		Action:     strings.TrimSpace(q.Get("action")),
		TargetType: strings.TrimSpace(q.Get("target_type")),
		Status:     strings.TrimSpace(q.Get("status")),
		From:       fromTime,
		To:         toTime,
		Page:       page,
		PageSize:   pageSize,
	})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to query audit logs", nil)
		return
	}

	views := make([]AuditLogView, 0, len(records))
	for _, rec := range records {
		params := rec.ParamsSummary
		if params == nil {
			params = map[string]any{}
		}
		views = append(views, AuditLogView{
			ID:            rec.ID,
			UserID:        rec.UserID,
			Username:      rec.Username,
			Role:          rec.Role,
			SourceIP:      rec.SourceIP,
			Action:        rec.Action,
			TargetType:    rec.TargetType,
			TargetID:      rec.TargetID,
			ParamsSummary: params,
			Status:        rec.Status,
			ErrorMessage:  rec.ErrorMessage,
			DurationMS:    rec.DurationMS,
			CreatedAt:     rec.CreatedAt,
		})
	}

	totalPages := 0
	if total > 0 {
		totalPages = int((total + int64(pageSize) - 1) / int64(pageSize))
	}
	WriteJSONWithMeta(w, http.StatusOK, views, &Meta{
		Page:       page,
		PageSize:   pageSize,
		Total:      total,
		TotalPages: totalPages,
	})
}

func (h *VaultHandler) recordAudit(
	ctx context.Context,
	principal auth.Principal,
	r *http.Request,
	action, targetType, targetID string,
	params map[string]any,
	status, errMsg string,
	durationMS int,
) {
	if h == nil || h.audit == nil {
		return
	}
	_ = h.audit.Record(ctx, audit.Entry{
		UserID:        principalUserIDPtr(principal),
		Username:      principal.Username,
		Role:          string(principal.Role),
		SourceIP:      ClientIP(r),
		Action:        action,
		TargetType:    targetType,
		TargetID:      targetID,
		ParamsSummary: params,
		Status:        status,
		ErrorMessage:  errMsg,
		DurationMS:    durationMS,
	})
}

func toSSHCredentialView(rec SSHCredentialRecord, selectable bool) SSHCredentialView {
	view := SSHCredentialView{
		ID:        rec.ID,
		Name:      rec.Name,
		Username:  rec.Username,
		AuthType:  rec.AuthType,
		Scope:     rec.Scope,
		GroupName: rec.GroupName,
	}
	if !selectable {
		hasPass := len(rec.PassphraseEnc) > 0
		view.HasPassphrase = &hasPass
		view.CreatedBy = rec.CreatedBy
		if !rec.CreatedAt.IsZero() {
			t := rec.CreatedAt
			view.CreatedAt = &t
		}
		if !rec.UpdatedAt.IsZero() {
			t := rec.UpdatedAt
			view.UpdatedAt = &t
		}
	}
	return view
}

func toBastionView(rec BastionRecord) BastionView {
	return BastionView{
		ID:                 rec.ID,
		Name:               rec.Name,
		Host:               rec.Host,
		Port:               rec.Port,
		Username:           rec.Username,
		SSHCredentialID:    rec.SSHCredentialID,
		SSHCredentialName:  rec.SSHCredentialName,
		Scope:              rec.Scope,
		GroupName:          rec.GroupName,
		HostKeyFingerprint: rec.HostKeyFingerprint,
		CreatedAt:          rec.CreatedAt,
		UpdatedAt:          rec.UpdatedAt,
	}
}

func normalizeVaultScope(rawScope, rawGroup string) (scope, groupName string, err error) {
	scope = strings.TrimSpace(rawScope)
	groupName = strings.TrimSpace(rawGroup)
	if scope == "" {
		if groupName != "" {
			scope = "group"
		} else {
			scope = "global"
		}
	}
	switch scope {
	case "global":
		if groupName != "" {
			return "", "", errors.New("group_name must be empty when scope is global")
		}
		return "global", "", nil
	case "group":
		if groupName == "" {
			return "", "", errors.New("group_name is required when scope is group")
		}
		return "group", groupName, nil
	default:
		return "", "", errors.New("scope must be global or group")
	}
}

func validateSSHPrivateKeyMaterial(secret, passphrase []byte) error {
	if len(passphrase) > 0 {
		if _, err := ssh.ParsePrivateKeyWithPassphrase(secret, passphrase); err != nil {
			return errors.New("invalid SSH private key or passphrase")
		}
		return nil
	}
	if _, err := ssh.ParsePrivateKey(secret); err != nil {
		return errors.New("invalid SSH private key")
	}
	return nil
}

func validateBastionHost(host string) error {
	if host == "" {
		return errors.New("host is required")
	}
	if strings.ContainsAny(host, " \t\r\n/[]") || strings.Contains(host, "://") {
		return errors.New("host must be a valid hostname or IP address without scheme, brackets, or path")
	}
	if strings.Contains(host, ":") {
		if _, err := netip.ParseAddr(host); err != nil {
			return errors.New("host must not include a port (use the port field)")
		}
	}
	return nil
}

func isValidSHA256Fingerprint(fp string) bool {
	trimmed := strings.TrimSpace(fp)
	return strings.HasPrefix(trimmed, "SHA256:") && len(trimmed) > len("SHA256:") && !strings.ContainsAny(trimmed, " \t\r\n")
}

func parseAuditQueryTime(raw string, endOfDay bool) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		if endOfDay {
			return t.UTC().Add(24*time.Hour - time.Nanosecond), nil
		}
		return t.UTC(), nil
	}
	return time.Time{}, errors.New("invalid timestamp")
}

func isVaultScopeAllowed(scope, groupName string, allGroups bool, allowedGroups []string) bool {
	if allGroups {
		return true
	}
	switch scope {
	case "global":
		return true
	case "group":
		return groupName != "" && slices.Contains(allowedGroups, groupName)
	default:
		return false
	}
}
