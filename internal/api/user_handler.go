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
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/oswald/cloudex/internal/audit"
	"github.com/oswald/cloudex/internal/auth"
)

// UserHandler provides Admin-only user management and RBAC grant assignment endpoints.
type UserHandler struct {
	store UserStore
	audit audit.Recorder
}

// NewUserHandler constructs a UserHandler.
func NewUserHandler(store UserStore, recorder audit.Recorder) *UserHandler {
	return &UserHandler{
		store: store,
		audit: recorder,
	}
}

// UserView is the sanitized API representation of a user; PasswordHash is never serialized.
type UserView struct {
	ID          uuid.UUID       `json:"id"`
	Username    string          `json:"username"`
	DisplayName string          `json:"display_name"`
	Role        auth.Role       `json:"role"`
	Enabled     bool            `json:"enabled"`
	Grants      *UserGrantsView `json:"grants,omitempty"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
}

// UserGrantsView represents the account and group grants assigned to a user.
type UserGrantsView struct {
	UserID     uuid.UUID   `json:"user_id"`
	AccountIDs []uuid.UUID `json:"account_ids"`
	GroupNames []string    `json:"group_names"`
}

type createUserRequest struct {
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	Password    string `json:"password"`
	Enabled     *bool  `json:"enabled"`
}

type updateUserRequest struct {
	DisplayName *string `json:"display_name"`
	Role        *string `json:"role"`
	Password    *string `json:"password"`
	Enabled     *bool   `json:"enabled"`
}

type updateUserGrantsRequest struct {
	AccountIDs []uuid.UUID `json:"account_ids"`
	GroupNames []string    `json:"group_names"`
}

// List handles GET /api/v1/users (Admin only).
func (h *UserHandler) List(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "user service unavailable", nil)
		return
	}

	users, err := h.store.ListUsers(r.Context())
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list users", nil)
		return
	}

	sort.Slice(users, func(i, j int) bool {
		return users[i].CreatedAt.Before(users[j].CreatedAt)
	})

	views := make([]UserView, 0, len(users))
	for _, u := range users {
		grants, err := h.store.GetUserGrants(r.Context(), u.ID)
		if err != nil {
			WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load user grants", nil)
			return
		}
		gv := toUserGrantsView(u.ID, grants)
		views = append(views, toUserView(u, &gv))
	}
	WriteJSON(w, http.StatusOK, views)
}

// Create handles POST /api/v1/users (Admin only).
func (h *UserHandler) Create(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "user service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}

	var req createUserRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	username := strings.TrimSpace(req.Username)
	if username == "" || strings.ContainsAny(username, " \t\r\n") {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "valid username without whitespace is required", nil)
		return
	}
	if err := auth.ValidatePanelPassword(req.Password); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	role, err := auth.ParseRole(req.Role)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		displayName = username
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	created, err := h.store.CreateUser(r.Context(), username, displayName, role, hash, enabled)
	if err != nil {
		if errors.Is(err, ErrUsernameExists) {
			WriteError(w, http.StatusConflict, "USERNAME_EXISTS", "username already exists", nil)
			return
		}
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to create user", nil)
		return
	}

	h.recordAudit(r.Context(), principal, r, "user.create", "user", created.ID.String(), map[string]any{
		"username":     created.Username,
		"display_name": created.DisplayName,
		"role":         created.Role,
		"enabled":      created.Enabled,
	}, "succeeded", "", int(time.Since(start).Milliseconds()))

	WriteJSON(w, http.StatusCreated, toUserView(created, nil))
}

// Update handles PATCH /api/v1/users/{id} (Admin only).
func (h *UserHandler) Update(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "user service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	targetID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid user id", nil)
		return
	}

	var req updateUserRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	var upd UserUpdate
	if req.DisplayName != nil {
		dn := strings.TrimSpace(*req.DisplayName)
		if dn == "" {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "display_name cannot be empty", nil)
			return
		}
		upd.DisplayName = &dn
	}
	if req.Role != nil {
		role, err := auth.ParseRole(*req.Role)
		if err != nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
			return
		}
		upd.Role = &role
	}
	if req.Enabled != nil {
		upd.Enabled = req.Enabled
	}
	if req.Password != nil {
		if err := auth.ValidatePanelPassword(*req.Password); err != nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
			return
		}
		hash, err := auth.HashPassword(*req.Password)
		if err != nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
			return
		}
		upd.PasswordHash = &hash
	}

	if targetID == principal.UserID && ((upd.Enabled != nil && !*upd.Enabled) || (upd.Role != nil && *upd.Role != auth.RoleAdmin)) {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "cannot disable or demote your own admin account", nil)
		return
	}

	saved, err := h.store.UpdateUser(r.Context(), targetID, upd)
	if err != nil {
		if errors.Is(err, ErrUserNotFound) {
			WriteError(w, http.StatusNotFound, "USER_NOT_FOUND", "user not found", nil)
			return
		}
		if errors.Is(err, ErrLastAdmin) {
			WriteError(w, http.StatusConflict, "LAST_ADMIN", "cannot disable or demote the last active admin", nil)
			return
		}
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to update user", nil)
		return
	}

	h.recordAudit(r.Context(), principal, r, "user.update", "user", saved.ID.String(), map[string]any{
		"username":         saved.Username,
		"display_name":     saved.DisplayName,
		"role":             saved.Role,
		"enabled":          saved.Enabled,
		"password_changed": upd.PasswordHash != nil,
	}, "succeeded", "", int(time.Since(start).Milliseconds()))

	WriteJSON(w, http.StatusOK, toUserView(saved, nil))
}

// Delete handles DELETE /api/v1/users/{id} (Admin only).
func (h *UserHandler) Delete(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "user service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	targetID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid user id", nil)
		return
	}
	if targetID == principal.UserID {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "cannot delete your own account", nil)
		return
	}

	deletedUser, err := h.store.DeleteUser(r.Context(), targetID)
	if err != nil {
		if errors.Is(err, ErrUserNotFound) {
			WriteError(w, http.StatusNotFound, "USER_NOT_FOUND", "user not found", nil)
			return
		}
		if errors.Is(err, ErrLastAdmin) {
			WriteError(w, http.StatusConflict, "LAST_ADMIN", "cannot delete the last active admin", nil)
			return
		}
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to delete user", nil)
		return
	}

	h.recordAudit(r.Context(), principal, r, "user.delete", "user", targetID.String(), map[string]any{
		"username": deletedUser.Username,
		"role":     deletedUser.Role,
	}, "succeeded", "", int(time.Since(start).Milliseconds()))

	WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": targetID})
}

// GetGrants handles GET /api/v1/users/{id}/grants (Admin only).
func (h *UserHandler) GetGrants(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "user service unavailable", nil)
		return
	}
	targetID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid user id", nil)
		return
	}

	if _, found, err := h.store.GetUser(r.Context(), targetID); err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load user", nil)
		return
	} else if !found {
		WriteError(w, http.StatusNotFound, "USER_NOT_FOUND", "user not found", nil)
		return
	}

	grants, err := h.store.GetUserGrants(r.Context(), targetID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load user grants", nil)
		return
	}
	WriteJSON(w, http.StatusOK, toUserGrantsView(targetID, grants))
}

// UpdateGrants handles PUT /api/v1/users/{id}/grants (Admin only).
func (h *UserHandler) UpdateGrants(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "user service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	targetID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid user id", nil)
		return
	}

	var req updateUserGrantsRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	accountIDs, err := normalizeUUIDList(req.AccountIDs)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	groupNames, err := normalizeGroupNameList(req.GroupNames)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	updated, err := h.store.ReplaceUserGrants(r.Context(), targetID, accountIDs, groupNames)
	if err != nil {
		if errors.Is(err, ErrUserNotFound) {
			WriteError(w, http.StatusNotFound, "USER_NOT_FOUND", "user not found", nil)
			return
		}
		if errors.Is(err, ErrAccountNotFound) {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "one or more granted account_ids do not exist", nil)
			return
		}
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to update user grants", nil)
		return
	}

	h.recordAudit(r.Context(), principal, r, "user.grants.update", "user", targetID.String(), map[string]any{
		"account_ids": accountIDs,
		"group_names": groupNames,
	}, "succeeded", "", int(time.Since(start).Milliseconds()))

	WriteJSON(w, http.StatusOK, toUserGrantsView(targetID, updated))
}

func (h *UserHandler) recordAudit(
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
	uid := principal.UserID
	_ = h.audit.Record(ctx, audit.Entry{
		UserID:        &uid,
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

func toUserView(u UserRecord, grants *UserGrantsView) UserView {
	return UserView{
		ID:          u.ID,
		Username:    u.Username,
		DisplayName: u.DisplayName,
		Role:        u.Role,
		Enabled:     u.Enabled,
		Grants:      grants,
		CreatedAt:   u.CreatedAt,
		UpdatedAt:   u.UpdatedAt,
	}
}

func toUserGrantsView(userID uuid.UUID, grants auth.UserGrants) UserGrantsView {
	accountIDs := make([]uuid.UUID, len(grants.AccountIDs))
	copy(accountIDs, grants.AccountIDs)
	groupNames := make([]string, len(grants.GroupNames))
	copy(groupNames, grants.GroupNames)
	sort.Slice(accountIDs, func(i, j int) bool {
		return accountIDs[i].String() < accountIDs[j].String()
	})
	sort.Strings(groupNames)
	return UserGrantsView{
		UserID:     userID,
		AccountIDs: accountIDs,
		GroupNames: groupNames,
	}
}

func normalizeUUIDList(in []uuid.UUID) ([]uuid.UUID, error) {
	seen := make(map[uuid.UUID]struct{}, len(in))
	out := make([]uuid.UUID, 0, len(in))
	for _, id := range in {
		if id == uuid.Nil {
			return nil, errors.New("account_ids cannot contain empty UUID")
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].String() < out[j].String()
	})
	return out, nil
}

func normalizeGroupNameList(in []string) ([]string, error) {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, g := range in {
		trimmed := strings.TrimSpace(g)
		if trimmed == "" {
			return nil, errors.New("group_names cannot contain empty values")
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	sort.Strings(out)
	return out, nil
}
