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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oswald/cloudex/internal/audit"
	"github.com/oswald/cloudex/internal/auth"
	"github.com/oswald/cloudex/internal/crypto"
	"github.com/oswald/cloudex/internal/sshproxy"
)

const (
	defaultWSConnectParamTimeout = 15 * time.Second
	defaultSSHDialTimeout        = 15 * time.Second
	sshAuditWriteTimeout         = 5 * time.Second
)

// SSHStore abstracts persistence needed for Web SSH connections and TOFU host key trust.
type SSHStore interface {
	sshproxy.HostKeyStore
	GetVM(ctx context.Context, id uuid.UUID) (VMRecord, bool, error)
	GetAccount(ctx context.Context, id uuid.UUID) (AccountRecord, bool, error)
	GetSSHCredential(ctx context.Context, id uuid.UUID) (SSHCredentialRecord, bool, error)
	GetBastion(ctx context.Context, id uuid.UUID) (BastionRecord, bool, error)
	UpsertVMHostKey(ctx context.Context, vmID uuid.UUID, targetIP, keyType, fingerprint string, trustedBy *uuid.UUID) error
	UpdateBastionHostKey(ctx context.Context, bastionID uuid.UUID, fingerprint string) error
}

// PGSSHStore implements SSHStore backed by PostgreSQL.
type PGSSHStore struct {
	pool  *pgxpool.Pool
	vms   *PGVMStore
	vault *PGVaultStore
}

// NewPGSSHStore creates a PostgreSQL-backed SSHStore.
func NewPGSSHStore(pool *pgxpool.Pool) *PGSSHStore {
	return &PGSSHStore{
		pool:  pool,
		vms:   NewPGVMStore(pool),
		vault: NewPGVaultStore(pool),
	}
}

func (s *PGSSHStore) ensurePool() error {
	if s == nil || s.pool == nil {
		return errors.New("api: database pool is not initialized")
	}
	return nil
}

func (s *PGSSHStore) GetVM(ctx context.Context, id uuid.UUID) (VMRecord, bool, error) {
	if err := s.ensurePool(); err != nil {
		return VMRecord{}, false, err
	}
	return s.vms.GetVM(ctx, id)
}

func (s *PGSSHStore) GetAccount(ctx context.Context, id uuid.UUID) (AccountRecord, bool, error) {
	if err := s.ensurePool(); err != nil {
		return AccountRecord{}, false, err
	}
	return s.vms.GetAccount(ctx, id)
}

func (s *PGSSHStore) GetSSHCredential(ctx context.Context, id uuid.UUID) (SSHCredentialRecord, bool, error) {
	if err := s.ensurePool(); err != nil {
		return SSHCredentialRecord{}, false, err
	}
	return s.vms.GetSSHCredential(ctx, id)
}

func (s *PGSSHStore) GetBastion(ctx context.Context, id uuid.UUID) (BastionRecord, bool, error) {
	if err := s.ensurePool(); err != nil {
		return BastionRecord{}, false, err
	}
	return s.vault.GetBastion(ctx, id)
}

func (s *PGSSHStore) GetVMHostKey(ctx context.Context, vmID uuid.UUID, targetIP string) (sshproxy.TrustedHostKey, bool, error) {
	if err := s.ensurePool(); err != nil {
		return sshproxy.TrustedHostKey{}, false, err
	}
	var out sshproxy.TrustedHostKey
	err := s.pool.QueryRow(ctx, `
		SELECT key_type, fingerprint_sha256
		FROM vm_ssh_host_keys
		WHERE vm_instance_id = $1 AND target_ip = $2
	`, vmID, targetIP).Scan(&out.KeyType, &out.Fingerprint)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return sshproxy.TrustedHostKey{}, false, nil
		}
		return sshproxy.TrustedHostKey{}, false, fmt.Errorf("api: get vm ssh host key: %w", err)
	}
	return out, true, nil
}

func (s *PGSSHStore) UpsertVMHostKey(ctx context.Context, vmID uuid.UUID, targetIP, keyType, fingerprint string, trustedBy *uuid.UUID) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO vm_ssh_host_keys (vm_instance_id, target_ip, key_type, fingerprint_sha256, trusted_by, trusted_at)
		VALUES ($1, $2, $3, $4, $5, NOW())
		ON CONFLICT (vm_instance_id, target_ip) DO UPDATE SET
			key_type = EXCLUDED.key_type,
			fingerprint_sha256 = EXCLUDED.fingerprint_sha256,
			trusted_by = EXCLUDED.trusted_by,
			trusted_at = NOW()
	`, vmID, targetIP, keyType, fingerprint, trustedBy)
	if err != nil {
		return fmt.Errorf("api: upsert vm ssh host key: %w", err)
	}
	return nil
}

func (s *PGSSHStore) GetBastionHostKey(ctx context.Context, bastionID uuid.UUID) (sshproxy.TrustedHostKey, bool, error) {
	if err := s.ensurePool(); err != nil {
		return sshproxy.TrustedHostKey{}, false, err
	}
	var fp string
	err := s.pool.QueryRow(ctx, `
		SELECT host_key_fingerprint
		FROM bastions
		WHERE id = $1
	`, bastionID).Scan(&fp)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return sshproxy.TrustedHostKey{}, false, nil
		}
		return sshproxy.TrustedHostKey{}, false, fmt.Errorf("api: get bastion host key: %w", err)
	}
	fp = strings.TrimSpace(fp)
	if fp == "" {
		return sshproxy.TrustedHostKey{}, false, nil
	}
	return sshproxy.TrustedHostKey{Fingerprint: fp}, true, nil
}

func (s *PGSSHStore) UpdateBastionHostKey(ctx context.Context, bastionID uuid.UUID, fingerprint string) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE bastions
		SET host_key_fingerprint = $2,
		    updated_at = NOW()
		WHERE id = $1
	`, bastionID, fingerprint)
	if err != nil {
		return fmt.Errorf("api: update bastion host key: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrBastionNotFound
	}
	return nil
}

// SSHHandler exposes WebSocket SSH proxy and TOFU host key trust APIs.
type SSHHandler struct {
	store      SSHStore
	cipher     *crypto.Cipher
	manager    *sshproxy.Manager
	authorizer *auth.Authorizer
	audit      audit.Recorder
}

// NewSSHHandler constructs an SSHHandler.
func NewSSHHandler(
	store SSHStore,
	cipher *crypto.Cipher,
	manager *sshproxy.Manager,
	authorizer *auth.Authorizer,
	recorder audit.Recorder,
) *SSHHandler {
	return &SSHHandler{
		store:      store,
		cipher:     cipher,
		manager:    manager,
		authorizer: authorizer,
		audit:      recorder,
	}
}

// sshConnectParams intentionally omits any custom bastion host/port or proxy override fields (anti-SSRF).
// Only managed bastion_id UUID references are accepted, and json.Decoder.DisallowUnknownFields rejects extras.
type sshConnectParams struct {
	TargetIP        string     `json:"target_ip"`
	Port            int        `json:"port"`
	UseAccountProxy *bool      `json:"use_account_proxy"`
	BastionID       *uuid.UUID `json:"bastion_id"`
	CredentialID    *uuid.UUID `json:"credential_id"`
	TempUsername    string     `json:"temp_username"`
	TempPassword    string     `json:"temp_password"`
	TempPrivateKey  string     `json:"temp_private_key"`
	TempPassphrase  string     `json:"temp_passphrase"`
	Cols            int        `json:"cols"`
	Rows            int        `json:"rows"`
}

type trustVMHostKeyRequest struct {
	TargetIP    string `json:"target_ip"`
	KeyType     string `json:"key_type"`
	Fingerprint string `json:"fingerprint"`
}

type trustBastionHostKeyRequest struct {
	Fingerprint string `json:"fingerprint"`
}

type wsErrorFrame struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Status  int    `json:"status,omitempty"`
	Message string `json:"message"`
}

type wsHostKeyChallengeFrame struct {
	Type      string                     `json:"type"`
	Code      string                     `json:"code"`
	CanTrust  bool                       `json:"can_trust"`
	Message   string                     `json:"message"`
	Challenge *sshproxy.HostKeyChallenge `json:"challenge"`
}

type wsConnectedFrame struct {
	Type       string     `json:"type"`
	VMID       uuid.UUID  `json:"vm_id"`
	TargetIP   string     `json:"target_ip"`
	Port       int        `json:"port"`
	ViaProxy   bool       `json:"via_proxy"`
	ViaBastion bool       `json:"via_bastion"`
	BastionID  *uuid.UUID `json:"bastion_id,omitempty"`
}

// TrustVMHostKey handles POST /api/v1/vms/{id}/ssh/trust-host-key (Admin + authorized Operator).
func (h *SSHHandler) TrustVMHostKey(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "ssh service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	if principal.Role != auth.RoleAdmin && principal.Role != auth.RoleOperator {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for ssh host key trust", nil)
		return
	}
	vmID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid vm id", nil)
		return
	}

	vm, found, err := h.store.GetVM(r.Context(), vmID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load vm", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "VM_NOT_FOUND", "vm not found", nil)
		return
	}

	allowed, err := h.authorizer.CanAccessAccount(r.Context(), principal, vm.AccountID, true)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to evaluate permissions", nil)
		return
	}
	if !allowed {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for this vm", nil)
		return
	}

	var req trustVMHostKeyRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	targetIP := strings.TrimSpace(req.TargetIP)
	if targetIP == "" {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "target_ip is required", nil)
		return
	}
	if !isAllowedVMTargetIP(vm, targetIP) {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "target_ip does not belong to this VM", nil)
		return
	}

	fp := strings.TrimSpace(req.Fingerprint)
	if !isValidSHA256Fingerprint(fp) {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "fingerprint must be a valid SHA256 fingerprint", nil)
		return
	}
	keyType := strings.TrimSpace(req.KeyType)

	prev, hadPrev, err := h.store.GetVMHostKey(r.Context(), vm.ID, targetIP)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to query existing vm host key", nil)
		return
	}

	if err := h.store.UpsertVMHostKey(r.Context(), vm.ID, targetIP, keyType, fp, principalUserIDPtr(principal)); err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to persist trusted vm host key", nil)
		return
	}

	h.recordAudit(r.Context(), principal, ClientIP(r), "vm.ssh.trust_host_key", "vm", vm.ID.String(), map[string]any{
		"vm_name":              vm.Name,
		"target_ip":            targetIP,
		"key_type":             keyType,
		"fingerprint":          fp,
		"previous_fingerprint": prev.Fingerprint,
		"replaced_existing":    hadPrev,
	}, "succeeded", "", int(time.Since(start).Milliseconds()))

	WriteJSON(w, http.StatusOK, map[string]any{
		"vm_id":       vm.ID,
		"target_ip":   targetIP,
		"key_type":    keyType,
		"fingerprint": fp,
		"trusted":     true,
	})
}

// TrustBastionHostKey handles POST /api/v1/bastions/{id}/trust-host-key (Admin only).
func (h *SSHHandler) TrustBastionHostKey(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "ssh service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	if principal.Role != auth.RoleAdmin {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "only administrators may trust or update bastion host keys", nil)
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

	var req trustBastionHostKeyRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	fp := strings.TrimSpace(req.Fingerprint)
	if !isValidSHA256Fingerprint(fp) {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "fingerprint must be a valid SHA256 fingerprint", nil)
		return
	}

	if err := h.store.UpdateBastionHostKey(r.Context(), bastionID, fp); err != nil {
		if errors.Is(err, ErrBastionNotFound) {
			WriteError(w, http.StatusNotFound, "BASTION_NOT_FOUND", "bastion not found", nil)
			return
		}
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to update bastion host key", nil)
		return
	}

	h.recordAudit(r.Context(), principal, ClientIP(r), "bastion.trust_host_key", "bastion", bastionID.String(), map[string]any{
		"bastion_name":         existing.Name,
		"host":                 existing.Host,
		"fingerprint":          fp,
		"previous_fingerprint": existing.HostKeyFingerprint,
	}, "succeeded", "", int(time.Since(start).Milliseconds()))

	WriteJSON(w, http.StatusOK, map[string]any{
		"bastion_id":           bastionID,
		"host_key_fingerprint": fp,
		"trusted":              true,
	})
}

// ConnectWS handles GET /api/v1/vms/{id}/ssh/ws, upgrading authorized callers to a WebSocket↔PTY SSH proxy.
func (h *SSHHandler) ConnectWS(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil || h.manager == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "ssh service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	if principal.Role != auth.RoleAdmin && principal.Role != auth.RoleOperator {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for web ssh", nil)
		return
	}
	vmID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid vm id", nil)
		return
	}

	if hasForbiddenQueryOverride(r) {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "custom bastion or proxy overrides are forbidden", nil)
		return
	}

	vm, found, err := h.store.GetVM(r.Context(), vmID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load vm", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "VM_NOT_FOUND", "vm not found", nil)
		return
	}

	allowed, err := h.authorizer.CanAccessAccount(r.Context(), principal, vm.AccountID, true)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to evaluate permissions", nil)
		return
	}
	if !allowed {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for this vm", nil)
		return
	}

	// Enforce concurrent session cap prior to WebSocket upgrade so the 21st client gets HTTP 429.
	ticket, err := h.manager.TryAcquire()
	if err != nil {
		if errors.Is(err, sshproxy.ErrSessionLimitReached) {
			WriteError(w, http.StatusTooManyRequests, "SSH_SESSION_LIMIT_REACHED", "maximum concurrent SSH sessions reached", nil)
			return
		}
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to acquire ssh session slot", nil)
		return
	}
	handedToManager := false
	defer func() {
		if !handedToManager {
			ticket.Release()
		}
	}()

	wsConn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	wsConn.SetReadLimit(1 << 20)

	sourceIP := ClientIP(r)
	readCtx, readCancel := context.WithTimeout(r.Context(), defaultWSConnectParamTimeout)
	typ, firstFrame, err := wsConn.Read(readCtx)
	readCancel()
	if err != nil {
		_ = wsConn.Close(websocket.StatusPolicyViolation, "failed to read connect params")
		return
	}
	if typ != websocket.MessageText {
		writeWSErrorAndClose(wsConn, http.StatusBadRequest, "VALIDATION_ERROR", "first frame must be JSON connect parameters", websocket.StatusUnsupportedData)
		return
	}

	params, decodeErr := decodeStrictConnectParams(firstFrame)
	if decodeErr != nil {
		if isForbiddenSSRFUnknownField(decodeErr) {
			h.recordAudit(r.Context(), principal, sourceIP, "ssh.connect", "vm", vm.ID.String(), map[string]any{
				"vm_name": vm.Name,
			}, "failed", "custom bastion or proxy fields forbidden", 0)
			writeWSErrorAndClose(wsConn, http.StatusForbidden, "FORBIDDEN", "custom bastion or proxy fields are forbidden; select a managed bastion_id", websocket.StatusPolicyViolation)
			return
		}
		writeWSErrorAndClose(wsConn, http.StatusBadRequest, "VALIDATION_ERROR", decodeErr.Error(), websocket.StatusInvalidFramePayloadData)
		return
	}

	targetIP := strings.TrimSpace(params.TargetIP)
	if targetIP == "" {
		writeWSErrorAndClose(wsConn, http.StatusBadRequest, "VALIDATION_ERROR", "target_ip is required", websocket.StatusInvalidFramePayloadData)
		return
	}
	if !isAllowedVMTargetIP(vm, targetIP) {
		h.recordAudit(r.Context(), principal, sourceIP, "ssh.connect", "vm", vm.ID.String(), map[string]any{
			"vm_name":   vm.Name,
			"target_ip": targetIP,
		}, "failed", "target_ip does not belong to VM", 0)
		writeWSErrorAndClose(wsConn, http.StatusForbidden, "FORBIDDEN", "target_ip does not belong to this VM", websocket.StatusPolicyViolation)
		return
	}

	port := params.Port
	if port == 0 {
		port = 22
	}
	if port < 1 || port > 65535 {
		writeWSErrorAndClose(wsConn, http.StatusBadRequest, "VALIDATION_ERROR", "port must be between 1 and 65535", websocket.StatusInvalidFramePayloadData)
		return
	}

	allowedGroups, allGroups, err := h.authorizer.AllowedGroupsForVault(r.Context(), principal)
	if err != nil {
		writeWSErrorAndClose(wsConn, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to resolve vault permissions", websocket.StatusInternalError)
		return
	}

	var secrets []string
	var (
		targetUsername string
		targetPassword string
		targetPrivKey  []byte
		targetPassph   []byte
		authMethod     string
	)

	if params.CredentialID != nil && *params.CredentialID != uuid.Nil {
		if params.TempPassword != "" || strings.TrimSpace(params.TempPrivateKey) != "" || params.TempPassphrase != "" {
			writeWSErrorAndClose(wsConn, http.StatusBadRequest, "VALIDATION_ERROR", "specify either credential_id or temporary credentials, not both", websocket.StatusInvalidFramePayloadData)
			return
		}
		cred, found, err := h.store.GetSSHCredential(r.Context(), *params.CredentialID)
		if err != nil {
			writeWSErrorAndClose(wsConn, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load ssh credential", websocket.StatusInternalError)
			return
		}
		if !found {
			writeWSErrorAndClose(wsConn, http.StatusNotFound, "SSH_CREDENTIAL_NOT_FOUND", "ssh credential not found", websocket.StatusPolicyViolation)
			return
		}
		if !isVaultScopeAllowed(cred.Scope, cred.GroupName, allGroups, allowedGroups) {
			writeWSErrorAndClose(wsConn, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for this ssh credential", websocket.StatusPolicyViolation)
			return
		}
		secretPlain, passPlain, err := h.decryptCredentialMaterial(cred)
		if err != nil {
			writeWSErrorAndClose(wsConn, http.StatusInternalServerError, "INTERNAL_ERROR", err.Error(), websocket.StatusInternalError)
			return
		}
		secrets = append(secrets, string(secretPlain))
		if len(passPlain) > 0 {
			secrets = append(secrets, string(passPlain))
		}
		targetUsername = strings.TrimSpace(cred.Username)
		if cred.AuthType == "password" {
			targetPassword = string(secretPlain)
		} else {
			targetPrivKey = secretPlain
			targetPassph = passPlain
		}
		authMethod = "managed_credential"
	} else {
		targetUsername = strings.TrimSpace(params.TempUsername)
		if targetUsername == "" || (params.TempPassword == "" && strings.TrimSpace(params.TempPrivateKey) == "") {
			writeWSErrorAndClose(wsConn, http.StatusBadRequest, "VALIDATION_ERROR", "credential_id or temp_username with temp_password/temp_private_key is required", websocket.StatusInvalidFramePayloadData)
			return
		}
		targetPassword = params.TempPassword
		if strings.TrimSpace(params.TempPrivateKey) != "" {
			targetPrivKey = []byte(params.TempPrivateKey)
		}
		if params.TempPassphrase != "" {
			targetPassph = []byte(params.TempPassphrase)
		}
		if targetPassword != "" {
			secrets = append(secrets, targetPassword)
		}
		if len(targetPrivKey) > 0 {
			secrets = append(secrets, string(targetPrivKey))
		}
		if len(targetPassph) > 0 {
			secrets = append(secrets, string(targetPassph))
		}
		authMethod = "temporary"
	}

	dialCtx, dialCancel := context.WithTimeout(r.Context(), defaultSSHDialTimeout)
	defer dialCancel()

	var bastionCfg *sshproxy.BastionConfig
	var bastionIDCopy *uuid.UUID
	if params.BastionID != nil && *params.BastionID != uuid.Nil {
		bastion, found, err := h.store.GetBastion(r.Context(), *params.BastionID)
		if err != nil {
			writeWSErrorAndClose(wsConn, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load bastion", websocket.StatusInternalError)
			return
		}
		if !found {
			writeWSErrorAndClose(wsConn, http.StatusNotFound, "BASTION_NOT_FOUND", "bastion not found", websocket.StatusPolicyViolation)
			return
		}
		if !isVaultScopeAllowed(bastion.Scope, bastion.GroupName, allGroups, allowedGroups) {
			h.recordAudit(r.Context(), principal, sourceIP, "ssh.connect", "vm", vm.ID.String(), map[string]any{
				"vm_name":    vm.Name,
				"bastion_id": bastion.ID.String(),
			}, "failed", "unauthorized bastion_id", 0)
			writeWSErrorAndClose(wsConn, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for this bastion", websocket.StatusPolicyViolation)
			return
		}
		if bastion.SSHCredentialID == nil || *bastion.SSHCredentialID == uuid.Nil {
			writeWSErrorAndClose(wsConn, http.StatusBadRequest, "BASTION_CREDENTIAL_MISSING", "selected bastion has no configured ssh credential", websocket.StatusPolicyViolation)
			return
		}
		bCred, found, err := h.store.GetSSHCredential(r.Context(), *bastion.SSHCredentialID)
		if err != nil {
			writeWSErrorAndClose(wsConn, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load bastion ssh credential", websocket.StatusInternalError)
			return
		}
		if !found {
			writeWSErrorAndClose(wsConn, http.StatusNotFound, "SSH_CREDENTIAL_NOT_FOUND", "bastion ssh credential not found", websocket.StatusPolicyViolation)
			return
		}
		bSecret, bPass, err := h.decryptCredentialMaterial(bCred)
		if err != nil {
			writeWSErrorAndClose(wsConn, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to decrypt bastion ssh credential", websocket.StatusInternalError)
			return
		}
		secrets = append(secrets, string(bSecret))
		if len(bPass) > 0 {
			secrets = append(secrets, string(bPass))
		}
		bUser := strings.TrimSpace(bastion.Username)
		if bUser == "" {
			bUser = strings.TrimSpace(bCred.Username)
		}
		bChecker := sshproxy.NewBastionTOFUChecker(dialCtx, h.store, bastion.ID, bastion.Host)
		bastionCfg = &sshproxy.BastionConfig{
			ID:              bastion.ID,
			Host:            bastion.Host,
			Port:            bastion.Port,
			Username:        bUser,
			HostKeyCallback: bChecker.Check,
		}
		if bCred.AuthType == "password" {
			bastionCfg.Password = string(bSecret)
		} else {
			bastionCfg.PrivateKey = bSecret
			bastionCfg.Passphrase = bPass
		}
		idVal := bastion.ID
		bastionIDCopy = &idVal
	}

	acc, found, err := h.store.GetAccount(r.Context(), vm.AccountID)
	if err != nil {
		writeWSErrorAndClose(wsConn, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load cloud account", websocket.StatusInternalError)
		return
	}
	if !found {
		writeWSErrorAndClose(wsConn, http.StatusNotFound, "ACCOUNT_NOT_FOUND", "cloud account not found", websocket.StatusInternalError)
		return
	}
	if parsedProxy, err := url.Parse(strings.TrimSpace(acc.ProxyURL)); err == nil && parsedProxy.User != nil {
		if pass, ok := parsedProxy.User.Password(); ok && pass != "" {
			secrets = append(secrets, pass)
		}
	}

	useProxy := strings.TrimSpace(acc.ProxyURL) != ""
	if useProxy && params.UseAccountProxy != nil {
		useProxy = *params.UseAccountProxy
	}

	vmChecker := sshproxy.NewVMTOFUChecker(dialCtx, h.store, vm.ID, targetIP)
	sshClient, closer, err := sshproxy.DialTarget(dialCtx, sshproxy.ConnectRequest{
		TargetHost:            targetIP,
		TargetPort:            port,
		TargetUsername:        targetUsername,
		TargetPassword:        targetPassword,
		TargetPrivateKey:      targetPrivKey,
		TargetPassphrase:      targetPassph,
		TargetHostKeyCallback: vmChecker.Check,
		ProxyURL:              acc.ProxyURL,
		UseProxy:              useProxy,
		Bastion:               bastionCfg,
		DialTimeout:           defaultSSHDialTimeout,
	})
	if err != nil {
		var challenge *sshproxy.HostKeyChallenge
		if errors.As(err, &challenge) {
			canTrust := challenge.Target != sshproxy.HostKeyTargetBastion || principal.Role == auth.RoleAdmin
			code := "HOST_KEY_UNTRUSTED"
			msg := fmt.Sprintf("SSH host key for %s is untrusted (%s)", challenge.Target, challenge.NewFingerprint)
			if challenge.Status == sshproxy.HostKeyStatusChanged {
				code = "HOST_KEY_CHANGED"
				msg = fmt.Sprintf("SSH host key for %s changed (%s -> %s)", challenge.Target, challenge.OldFingerprint, challenge.NewFingerprint)
			}
			if !canTrust {
				msg = "bastion host key verification failed; contact an administrator to verify and trust the bastion fingerprint"
			}

			h.recordAudit(r.Context(), principal, sourceIP, "ssh.connect", "vm", vm.ID.String(), map[string]any{
				"vm_name":     vm.Name,
				"target_ip":   targetIP,
				"via_proxy":   useProxy,
				"via_bastion": bastionCfg != nil,
				"tofu_target": challenge.Target,
				"tofu_status": challenge.Status,
			}, "failed", msg, 0)

			writeWSJSONAndClose(wsConn, wsHostKeyChallengeFrame{
				Type:      "host_key_challenge",
				Code:      code,
				CanTrust:  canTrust,
				Message:   msg,
				Challenge: challenge,
			}, websocket.StatusPolicyViolation, code)
			return
		}

		safeErr := redactSecrets(err.Error(), secrets...)
		h.recordAudit(r.Context(), principal, sourceIP, "ssh.connect", "vm", vm.ID.String(), map[string]any{
			"vm_name":     vm.Name,
			"target_ip":   targetIP,
			"port":        port,
			"via_proxy":   useProxy,
			"via_bastion": bastionCfg != nil,
		}, "failed", safeErr, 0)
		writeWSErrorAndClose(wsConn, http.StatusBadGateway, "SSH_CONNECT_FAILED", safeErr, websocket.StatusInternalError)
		return
	}

	startedAt := time.Now().UTC()
	var bastionIDStr string
	if bastionIDCopy != nil {
		bastionIDStr = bastionIDCopy.String()
	}

	h.recordAudit(r.Context(), principal, sourceIP, "ssh.session.start", "vm", vm.ID.String(), map[string]any{
		"vm_id":       vm.ID.String(),
		"vm_name":     vm.Name,
		"target_ip":   targetIP,
		"port":        port,
		"username":    targetUsername,
		"auth_method": authMethod,
		"via_proxy":   useProxy,
		"via_bastion": bastionCfg != nil,
		"bastion_id":  bastionIDStr,
		"started_at":  startedAt.Format(time.RFC3339),
	}, "succeeded", "", 0)

	readyPayload, _ := json.Marshal(wsConnectedFrame{
		Type:       "connected",
		VMID:       vm.ID,
		TargetIP:   targetIP,
		Port:       port,
		ViaProxy:   useProxy,
		ViaBastion: bastionCfg != nil,
		BastionID:  bastionIDCopy,
	})
	if err := wsConn.Write(r.Context(), websocket.MessageText, readyPayload); err != nil {
		_ = closer.Close()
		_ = wsConn.CloseNow()
		return
	}

	handedToManager = true
	closeReason, serveErr := h.manager.ServeSession(r.Context(), ticket, wsConn, sshClient, closer, params.Cols, params.Rows)

	endedAt := time.Now().UTC()
	duration := endedAt.Sub(startedAt)
	durationMS := int(duration.Milliseconds())
	durationSeconds := int(duration.Seconds())
	safeCloseErr := ""
	status := "succeeded"
	if serveErr != nil {
		safeCloseErr = redactSecrets(serveErr.Error(), secrets...)
		status = "failed"
	}

	auditCtx, auditCancel := context.WithTimeout(context.Background(), sshAuditWriteTimeout)
	defer auditCancel()
	h.recordAudit(auditCtx, principal, sourceIP, "ssh.session.end", "vm", vm.ID.String(), map[string]any{
		"vm_id":            vm.ID.String(),
		"vm_name":          vm.Name,
		"target_ip":        targetIP,
		"port":             port,
		"username":         targetUsername,
		"auth_method":      authMethod,
		"via_proxy":        useProxy,
		"via_bastion":      bastionCfg != nil,
		"bastion_id":       bastionIDStr,
		"started_at":       startedAt.Format(time.RFC3339),
		"ended_at":         endedAt.Format(time.RFC3339),
		"duration_seconds": durationSeconds,
		"close_reason":     closeReason,
	}, status, safeCloseErr, durationMS)
}

func (h *SSHHandler) decryptCredentialMaterial(cred SSHCredentialRecord) (secretPlain, passPlain []byte, err error) {
	if h == nil || h.cipher == nil {
		return nil, nil, errors.New("cipher is required to decrypt ssh credential")
	}
	secretPlain, err = h.cipher.Decrypt(cred.SecretEnc)
	if err != nil {
		return nil, nil, errors.New("failed to decrypt ssh credential")
	}
	if len(cred.PassphraseEnc) > 0 {
		passPlain, err = h.cipher.Decrypt(cred.PassphraseEnc)
		if err != nil {
			return nil, nil, errors.New("failed to decrypt ssh credential passphrase")
		}
	}
	return secretPlain, passPlain, nil
}

func (h *SSHHandler) recordAudit(
	ctx context.Context,
	principal auth.Principal,
	sourceIP string,
	action, targetType, targetID string,
	params map[string]any,
	status, errMsg string,
	durationMS int,
) {
	if h == nil || h.audit == nil {
		return
	}
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sshAuditWriteTimeout)
	defer cancel()
	_ = h.audit.Record(auditCtx, audit.Entry{
		UserID:        principalUserIDPtr(principal),
		Username:      principal.Username,
		Role:          string(principal.Role),
		SourceIP:      sourceIP,
		Action:        action,
		TargetType:    targetType,
		TargetID:      targetID,
		ParamsSummary: params,
		Status:        status,
		ErrorMessage:  errMsg,
		DurationMS:    durationMS,
	})
}

func decodeStrictConnectParams(raw []byte) (sshConnectParams, error) {
	var params sshConnectParams
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&params); err != nil {
		return sshConnectParams{}, fmt.Errorf("invalid connect parameters: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return sshConnectParams{}, errors.New("connect parameters must be a single JSON object")
	}
	return params, nil
}

func isForbiddenSSRFUnknownField(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	if !strings.Contains(msg, "unknown field") {
		return false
	}
	for _, needle := range []string{"bastion", "jump", "proxy", "tunnel", "forward", "socks", "gateway", "route"} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func hasForbiddenQueryOverride(r *http.Request) bool {
	if r == nil {
		return false
	}
	q := r.URL.Query()
	for k := range q {
		lower := strings.ToLower(k)
		for _, needle := range []string{"bastion", "jump", "proxy_url", "proxy_host", "tunnel"} {
			if strings.Contains(lower, needle) {
				return true
			}
		}
	}
	return false
}

func isAllowedVMTargetIP(vm VMRecord, candidate string) bool {
	trimmedCand := strings.TrimSpace(candidate)
	if trimmedCand == "" {
		return false
	}
	candAddr, candErr := netip.ParseAddr(trimmedCand)
	for _, ip := range vm.PublicIPs {
		trimmed := strings.TrimSpace(ip)
		if trimmed == "" {
			continue
		}
		if trimmed == trimmedCand {
			return true
		}
		if candErr == nil {
			if addr, err := netip.ParseAddr(trimmed); err == nil && addr == candAddr {
				return true
			}
		}
	}
	for _, ip := range vm.PrivateIPs {
		trimmed := strings.TrimSpace(ip)
		if trimmed == "" {
			continue
		}
		if trimmed == trimmedCand {
			return true
		}
		if candErr == nil {
			if addr, err := netip.ParseAddr(trimmed); err == nil && addr == candAddr {
				return true
			}
		}
	}
	return false
}

func writeWSErrorAndClose(conn *websocket.Conn, status int, code, msg string, wsCode websocket.StatusCode) {
	writeWSJSONAndClose(conn, wsErrorFrame{
		Type:    "error",
		Code:    code,
		Status:  status,
		Message: msg,
	}, wsCode, code)
}

func writeWSJSONAndClose(conn *websocket.Conn, payload any, wsCode websocket.StatusCode, reason string) {
	if conn == nil {
		return
	}
	b, err := json.Marshal(payload)
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = conn.Write(ctx, websocket.MessageText, b)
		cancel()
	}
	_ = conn.Close(wsCode, reason)
}
