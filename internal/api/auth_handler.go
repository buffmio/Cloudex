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
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/oswald/cloudex/internal/audit"
	"github.com/oswald/cloudex/internal/auth"
)

// AuthScope summarizes the authenticated user's authorized cloud accounts and SSH vault groups.
type AuthScope struct {
	AllAccounts bool        `json:"all_accounts"`
	AccountIDs  []uuid.UUID `json:"account_ids"`
	VaultGroups []string    `json:"vault_groups"`
	CanWrite    bool        `json:"can_write"`
	CanSSH      bool        `json:"can_ssh"`
}

// AuthHandler serves authentication, initialization wizard, and current-user endpoints.
type AuthHandler struct {
	store        auth.AuthStore
	tokens       *auth.TokenManager
	authorizer   *auth.Authorizer
	audit        audit.Recorder
	hashPassword func(string) (string, error)
}

// NewAuthHandler constructs an AuthHandler.
func NewAuthHandler(store auth.AuthStore, tokens *auth.TokenManager, authorizer *auth.Authorizer, recorder audit.Recorder) *AuthHandler {
	return &AuthHandler{
		store:        store,
		tokens:       tokens,
		authorizer:   authorizer,
		audit:        recorder,
		hashPassword: auth.HashPassword,
	}
}

type setupRequest struct {
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Password    string `json:"password"`
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// Status handles GET /api/v1/auth/status and reports whether an initial user exists.
func (h *AuthHandler) Status(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "auth service unavailable", nil)
		return
	}

	initialized, err := h.store.HasAnyUser(r.Context())
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to query initialization status", nil)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]bool{"initialized": initialized})
}

// Setup handles POST /api/v1/auth/setup and creates the first admin account only when users is empty.
func (h *AuthHandler) Setup(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil || h.tokens == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "auth service unavailable", nil)
		return
	}

	initialized, err := h.store.HasAnyUser(r.Context())
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to query initialization status", nil)
		return
	}
	if initialized {
		WriteError(w, http.StatusConflict, "ALREADY_INITIALIZED", "initial admin is already configured", nil)
		return
	}

	var req setupRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	username := strings.TrimSpace(req.Username)
	displayName := strings.TrimSpace(req.DisplayName)
	if username == "" || strings.ContainsAny(username, " \t\r\n") {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "valid username without whitespace is required", nil)
		return
	}
	if err := auth.ValidatePanelPassword(req.Password); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	if displayName == "" {
		displayName = username
	}

	hashFn := h.hashPassword
	if hashFn == nil {
		hashFn = auth.HashPassword
	}
	hash, err := hashFn(req.Password)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	user, err := h.store.CreateInitialAdmin(r.Context(), username, displayName, hash)
	if err != nil {
		if errors.Is(err, auth.ErrAlreadyInitialized) {
			WriteError(w, http.StatusConflict, "ALREADY_INITIALIZED", "initial admin is already configured", nil)
			return
		}
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to create initial admin", nil)
		return
	}

	principal := user.Principal()
	token, err := h.tokens.Issue(principal, auth.DefaultSessionTTL)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to issue session token", nil)
		return
	}

	setSessionCookie(w, r, token, int(auth.DefaultSessionTTL.Seconds()))
	h.recordAudit(r.Context(), audit.Entry{
		UserID:     &user.ID,
		Username:   user.Username,
		Role:       string(user.Role),
		SourceIP:   ClientIP(r),
		Action:     "auth.setup",
		TargetType: "user",
		TargetID:   user.ID.String(),
		ParamsSummary: map[string]any{
			"username":     user.Username,
			"display_name": user.DisplayName,
			"role":         user.Role,
		},
		Status:     "succeeded",
		DurationMS: int(time.Since(start).Milliseconds()),
	})

	WriteJSON(w, http.StatusCreated, map[string]any{
		"user":        principal,
		"initialized": true,
	})
}

// Login handles POST /api/v1/auth/login, validates credentials, sets cloudex_session cookie, and records audit logs.
func (h *AuthHandler) Login(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil || h.tokens == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "auth service unavailable", nil)
		return
	}

	var req loginRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	username := strings.TrimSpace(req.Username)
	if username == "" || req.Password == "" {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "username and password are required", nil)
		return
	}

	sourceIP := ClientIP(r)
	user, found, err := h.store.GetUserByUsername(r.Context(), username)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to authenticate user", nil)
		return
	}
	if !found {
		h.recordAudit(r.Context(), audit.Entry{
			Username:   username,
			SourceIP:   sourceIP,
			Action:     "auth.login",
			TargetType: "user",
			ParamsSummary: map[string]any{
				"username": username,
			},
			Status:       "failed",
			ErrorMessage: "invalid credentials",
			DurationMS:   int(time.Since(start).Milliseconds()),
		})
		WriteError(w, http.StatusUnauthorized, "INVALID_CREDENTIALS", "invalid username or password", nil)
		return
	}

	ok, err := auth.VerifyPassword(req.Password, user.PasswordHash)
	if err != nil || !ok {
		h.recordAudit(r.Context(), audit.Entry{
			UserID:     &user.ID,
			Username:   user.Username,
			Role:       string(user.Role),
			SourceIP:   sourceIP,
			Action:     "auth.login",
			TargetType: "user",
			TargetID:   user.ID.String(),
			ParamsSummary: map[string]any{
				"username": user.Username,
			},
			Status:       "failed",
			ErrorMessage: "invalid credentials",
			DurationMS:   int(time.Since(start).Milliseconds()),
		})
		WriteError(w, http.StatusUnauthorized, "INVALID_CREDENTIALS", "invalid username or password", nil)
		return
	}

	if !user.Enabled {
		h.recordAudit(r.Context(), audit.Entry{
			UserID:     &user.ID,
			Username:   user.Username,
			Role:       string(user.Role),
			SourceIP:   sourceIP,
			Action:     "auth.login",
			TargetType: "user",
			TargetID:   user.ID.String(),
			ParamsSummary: map[string]any{
				"username": user.Username,
			},
			Status:       "failed",
			ErrorMessage: "user disabled",
			DurationMS:   int(time.Since(start).Milliseconds()),
		})
		WriteError(w, http.StatusForbidden, "USER_DISABLED", "user account is disabled", nil)
		return
	}

	principal := user.Principal()
	token, err := h.tokens.Issue(principal, auth.DefaultSessionTTL)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to issue session token", nil)
		return
	}

	setSessionCookie(w, r, token, int(auth.DefaultSessionTTL.Seconds()))
	h.recordAudit(r.Context(), audit.Entry{
		UserID:     &user.ID,
		Username:   user.Username,
		Role:       string(user.Role),
		SourceIP:   sourceIP,
		Action:     "auth.login",
		TargetType: "user",
		TargetID:   user.ID.String(),
		ParamsSummary: map[string]any{
			"username": user.Username,
		},
		Status:     "succeeded",
		DurationMS: int(time.Since(start).Milliseconds()),
	})

	WriteJSON(w, http.StatusOK, map[string]any{"user": principal})
}

// Logout handles POST /api/v1/auth/logout and clears the session cookie.
func (h *AuthHandler) Logout(w http.ResponseWriter, r *http.Request) {
	if p, ok := auth.PrincipalFromContext(r.Context()); ok {
		h.recordAudit(r.Context(), audit.Entry{
			UserID:     &p.UserID,
			Username:   p.Username,
			Role:       string(p.Role),
			SourceIP:   ClientIP(r),
			Action:     "auth.logout",
			TargetType: "user",
			TargetID:   p.UserID.String(),
			Status:     "succeeded",
		})
	} else if h != nil && h.tokens != nil {
		if cookie, err := r.Cookie(auth.SessionCookieName); err == nil && cookie.Value != "" {
			if p, err := h.tokens.Parse(cookie.Value); err == nil {
				h.recordAudit(r.Context(), audit.Entry{
					UserID:     &p.UserID,
					Username:   p.Username,
					Role:       string(p.Role),
					SourceIP:   ClientIP(r),
					Action:     "auth.logout",
					TargetType: "user",
					TargetID:   p.UserID.String(),
					Status:     "succeeded",
				})
			}
		}
	}

	setSessionCookie(w, r, "", -1)
	WriteJSON(w, http.StatusOK, map[string]bool{"logged_out": true})
}

// Me handles GET /api/v1/auth/me and returns the current Principal alongside an authorization scope summary.
func (h *AuthHandler) Me(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "auth service unavailable", nil)
		return
	}

	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}

	user, found, err := h.store.GetUserByID(r.Context(), principal.UserID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load current user", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "session user no longer exists", nil)
		return
	}
	if !user.Enabled {
		WriteError(w, http.StatusForbidden, "USER_DISABLED", "user account is disabled", nil)
		return
	}

	principal = user.Principal()

	accountIDs, allAccounts, err := h.authorizer.AllowedAccountIDs(r.Context(), principal)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to resolve account scope", nil)
		return
	}
	if accountIDs == nil {
		accountIDs = []uuid.UUID{}
	}

	vaultGroups, _, err := h.authorizer.AllowedGroupsForVault(r.Context(), principal)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to resolve vault scope", nil)
		return
	}
	if vaultGroups == nil {
		vaultGroups = []string{}
	}

	canWrite := principal.Role == auth.RoleAdmin || principal.Role == auth.RoleOperator
	scope := AuthScope{
		AllAccounts: allAccounts,
		AccountIDs:  accountIDs,
		VaultGroups: vaultGroups,
		CanWrite:    canWrite,
		CanSSH:      canWrite,
	}

	WriteJSON(w, http.StatusOK, map[string]any{
		"user":  principal,
		"scope": scope,
	})
}

func (h *AuthHandler) recordAudit(ctx context.Context, entry audit.Entry) {
	if h == nil || h.audit == nil {
		return
	}
	recordAuditSafely(ctx, h.audit, entry)
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   IsSecureRequest(r),
	})
}
