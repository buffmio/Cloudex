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

package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
)

type contextKey struct{}

var principalContextKey = contextKey{}

// UserStatusChecker validates live user existence, enabled status, and current role/profile.
type UserStatusChecker interface {
	GetUserByID(ctx context.Context, id uuid.UUID) (UserRecord, bool, error)
}

// ContextWithPrincipal stores Principal p on ctx.
func ContextWithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalContextKey, p)
}

// PrincipalFromContext retrieves the authenticated Principal from ctx, if present.
func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalContextKey).(Principal)
	return p, ok
}

// Middleware enforces JWT cookie authentication and RBAC role checks on HTTP handlers.
type Middleware struct {
	tokens *TokenManager
	users  UserStatusChecker
}

// NewMiddleware constructs an authentication/authorization Middleware backed by tokens.
func NewMiddleware(tokens *TokenManager) *Middleware {
	return &Middleware{tokens: tokens}
}

// NewMiddlewareWithStore constructs a Middleware that also validates live user state on every request.
func NewMiddlewareWithStore(tokens *TokenManager, users UserStatusChecker) *Middleware {
	return &Middleware{tokens: tokens, users: users}
}

// RequireAuth validates the session JWT (from cloudex_session cookie or Bearer header),
// verifies live user status when a UserStatusChecker is configured,
// and injects the authenticated Principal into the request context.
func (m *Middleware) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if m == nil || m.tokens == nil {
			writeAuthError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
			return
		}

		token, ok := extractSessionToken(r)
		if !ok {
			writeAuthError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
			return
		}

		principal, err := m.tokens.Parse(token)
		if err != nil {
			writeAuthError(w, http.StatusUnauthorized, "UNAUTHORIZED", "invalid or expired session")
			return
		}

		if m.users != nil {
			user, found, err := m.users.GetUserByID(r.Context(), principal.UserID)
			if err != nil {
				writeAuthError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to verify session user")
				return
			}
			if !found {
				writeAuthError(w, http.StatusUnauthorized, "UNAUTHORIZED", "session user no longer exists")
				return
			}
			if !user.Enabled {
				writeAuthError(w, http.StatusForbidden, "USER_DISABLED", "user account is disabled")
				return
			}
			if user.ID != uuid.Nil {
				principal.UserID = user.ID
			}
			if user.Username != "" {
				principal.Username = user.Username
			}
			if user.DisplayName != "" {
				principal.DisplayName = user.DisplayName
			}
			principal.Role = user.Role
		}

		ctx := ContextWithPrincipal(r.Context(), principal)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequireRole rejects requests whose authenticated Principal does not match one of roles.
func (m *Middleware) RequireRole(roles ...Role) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := PrincipalFromContext(r.Context())
			if !ok {
				writeAuthError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
				return
			}
			if !slices.Contains(roles, p.Role) {
				writeAuthError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func extractSessionToken(r *http.Request) (string, bool) {
	cookie, err := r.Cookie(SessionCookieName)
	if err == nil && strings.TrimSpace(cookie.Value) != "" {
		return strings.TrimSpace(cookie.Value), true
	}
	if err != nil && !errors.Is(err, http.ErrNoCookie) {
		return "", false
	}

	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authHeader) > len("Bearer ") && strings.EqualFold(authHeader[:len("Bearer ")], "Bearer ") {
		token := strings.TrimSpace(authHeader[len("Bearer "):])
		if token != "" {
			return token, true
		}
	}
	return "", false
}

func writeAuthError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{
			"code":    code,
			"message": msg,
		},
	})
}
