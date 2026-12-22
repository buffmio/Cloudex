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
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const setupAdvisoryLockID int64 = 0x636c6f75646578

// ErrAlreadyInitialized is returned when initial admin setup is attempted after users exist.
var ErrAlreadyInitialized = errors.New("auth: system is already initialized")

// UserRecord represents a row in the users table.
type UserRecord struct {
	ID           uuid.UUID
	Username     string
	DisplayName  string
	Role         Role
	PasswordHash string
	Enabled      bool
}

// Principal converts a UserRecord into an authenticated Principal.
func (u UserRecord) Principal() Principal {
	return Principal{
		UserID:      u.ID,
		Username:    u.Username,
		DisplayName: u.DisplayName,
		Role:        u.Role,
	}
}

// AuthStore abstracts persistence required for authentication and initial setup.
type AuthStore interface {
	HasAnyUser(ctx context.Context) (bool, error)
	CreateInitialAdmin(ctx context.Context, username, displayName, passwordHash string) (UserRecord, error)
	GetUserByUsername(ctx context.Context, username string) (UserRecord, bool, error)
	GetUserByID(ctx context.Context, id uuid.UUID) (UserRecord, bool, error)
}

// PGAuthStore implements AuthStore backed by a PostgreSQL connection pool.
type PGAuthStore struct {
	pool *pgxpool.Pool
}

// NewPGAuthStore creates a PostgreSQL-backed AuthStore.
func NewPGAuthStore(pool *pgxpool.Pool) *PGAuthStore {
	return &PGAuthStore{pool: pool}
}

func (s *PGAuthStore) HasAnyUser(ctx context.Context) (bool, error) {
	if s == nil || s.pool == nil {
		return false, errors.New("auth: database pool is not initialized")
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users)`).Scan(&exists); err != nil {
		return false, fmt.Errorf("auth: check initialized status: %w", err)
	}
	return exists, nil
}

func (s *PGAuthStore) CreateInitialAdmin(ctx context.Context, username, displayName, passwordHash string) (UserRecord, error) {
	if s == nil || s.pool == nil {
		return UserRecord{}, errors.New("auth: database pool is not initialized")
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return UserRecord{}, fmt.Errorf("auth: begin setup transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Serialize concurrent setup/bootstrap requests without blocking read queries.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, setupAdvisoryLockID); err != nil {
		return UserRecord{}, fmt.Errorf("auth: acquire setup lock: %w", err)
	}

	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users)`).Scan(&exists); err != nil {
		return UserRecord{}, fmt.Errorf("auth: check users table: %w", err)
	}
	if exists {
		return UserRecord{}, ErrAlreadyInitialized
	}

	var rec UserRecord
	var roleStr string
	err = tx.QueryRow(ctx, `
		INSERT INTO users (username, display_name, role, password_hash, enabled)
		VALUES ($1, $2, 'admin', $3, true)
		RETURNING id, username, display_name, role, password_hash, enabled
	`, username, displayName, passwordHash).Scan(
		&rec.ID, &rec.Username, &rec.DisplayName, &roleStr, &rec.PasswordHash, &rec.Enabled,
	)
	if err != nil {
		return UserRecord{}, fmt.Errorf("auth: insert initial admin: %w", err)
	}
	rec.Role = Role(roleStr)

	if err := tx.Commit(ctx); err != nil {
		return UserRecord{}, fmt.Errorf("auth: commit initial admin: %w", err)
	}
	return rec, nil
}

func (s *PGAuthStore) GetUserByUsername(ctx context.Context, username string) (UserRecord, bool, error) {
	if s == nil || s.pool == nil {
		return UserRecord{}, false, errors.New("auth: database pool is not initialized")
	}
	var rec UserRecord
	var roleStr string
	err := s.pool.QueryRow(ctx, `
		SELECT id, username, display_name, role, password_hash, enabled
		FROM users
		WHERE username = $1
	`, username).Scan(&rec.ID, &rec.Username, &rec.DisplayName, &roleStr, &rec.PasswordHash, &rec.Enabled)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return UserRecord{}, false, nil
		}
		return UserRecord{}, false, fmt.Errorf("auth: query user by username: %w", err)
	}
	rec.Role = Role(roleStr)
	return rec, true, nil
}

func (s *PGAuthStore) GetUserByID(ctx context.Context, id uuid.UUID) (UserRecord, bool, error) {
	if s == nil || s.pool == nil {
		return UserRecord{}, false, errors.New("auth: database pool is not initialized")
	}
	var rec UserRecord
	var roleStr string
	err := s.pool.QueryRow(ctx, `
		SELECT id, username, display_name, role, password_hash, enabled
		FROM users
		WHERE id = $1
	`, id).Scan(&rec.ID, &rec.Username, &rec.DisplayName, &roleStr, &rec.PasswordHash, &rec.Enabled)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return UserRecord{}, false, nil
		}
		return UserRecord{}, false, fmt.Errorf("auth: query user by id: %w", err)
	}
	rec.Role = Role(roleStr)
	return rec, true, nil
}

// EnsureInitAdmin idempotently creates the initial admin user in PostgreSQL when the
// users table is empty and both username and password are non-empty.
func EnsureInitAdmin(ctx context.Context, pool *pgxpool.Pool, username, password string) error {
	return EnsureInitAdminWithStore(ctx, NewPGAuthStore(pool), username, password)
}

// EnsureInitAdminWithStore is the store-abstracted variant of EnsureInitAdmin.
func EnsureInitAdminWithStore(ctx context.Context, store AuthStore, username, password string) error {
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		return nil
	}
	if store == nil {
		return errors.New("auth: store cannot be nil")
	}

	initialized, err := store.HasAnyUser(ctx)
	if err != nil {
		return err
	}
	if initialized {
		return nil
	}

	hash, err := HashPassword(password)
	if err != nil {
		return err
	}

	_, err = store.CreateInitialAdmin(ctx, username, username, hash)
	if errors.Is(err, ErrAlreadyInitialized) {
		return nil
	}
	return err
}

// UserGrants holds the raw account and group grants assigned to a user.
type UserGrants struct {
	AccountIDs []uuid.UUID
	GroupNames []string
}

// AccountSummary holds minimal cloud account fields required for RBAC resolution.
type AccountSummary struct {
	ID        uuid.UUID
	GroupName string
}

// GrantStore abstracts persistence queries needed by Authorizer.
type GrantStore interface {
	GetUserGrants(ctx context.Context, userID uuid.UUID) (UserGrants, error)
	GetAccountSummary(ctx context.Context, accountID uuid.UUID) (AccountSummary, bool, error)
	ListAccountSummariesByIDs(ctx context.Context, accountIDs []uuid.UUID) ([]AccountSummary, error)
	ListAccountIDsByGroupNames(ctx context.Context, groupNames []string) ([]uuid.UUID, error)
}

// PGGrantStore implements GrantStore backed by a PostgreSQL connection pool.
type PGGrantStore struct {
	pool *pgxpool.Pool
}

// NewPGGrantStore creates a PostgreSQL-backed GrantStore.
func NewPGGrantStore(pool *pgxpool.Pool) *PGGrantStore {
	return &PGGrantStore{pool: pool}
}

func (s *PGGrantStore) GetUserGrants(ctx context.Context, userID uuid.UUID) (UserGrants, error) {
	if s == nil || s.pool == nil {
		return UserGrants{}, errors.New("auth: database pool is not initialized")
	}

	rows, err := s.pool.Query(ctx, `
		SELECT account_id, group_name
		FROM user_grants
		WHERE user_id = $1
	`, userID)
	if err != nil {
		return UserGrants{}, fmt.Errorf("auth: query user grants: %w", err)
	}
	defer rows.Close()

	var grants UserGrants
	for rows.Next() {
		var accountID *uuid.UUID
		var groupName *string
		if err := rows.Scan(&accountID, &groupName); err != nil {
			return UserGrants{}, fmt.Errorf("auth: scan user grant: %w", err)
		}
		if accountID != nil && *accountID != uuid.Nil {
			grants.AccountIDs = append(grants.AccountIDs, *accountID)
		}
		if groupName != nil && *groupName != "" {
			grants.GroupNames = append(grants.GroupNames, *groupName)
		}
	}
	if err := rows.Err(); err != nil {
		return UserGrants{}, fmt.Errorf("auth: iterate user grants: %w", err)
	}
	return grants, nil
}

func (s *PGGrantStore) GetAccountSummary(ctx context.Context, accountID uuid.UUID) (AccountSummary, bool, error) {
	if s == nil || s.pool == nil {
		return AccountSummary{}, false, errors.New("auth: database pool is not initialized")
	}

	var acct AccountSummary
	err := s.pool.QueryRow(ctx, `
		SELECT id, group_name
		FROM cloud_accounts
		WHERE id = $1
	`, accountID).Scan(&acct.ID, &acct.GroupName)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AccountSummary{}, false, nil
		}
		return AccountSummary{}, false, fmt.Errorf("auth: query account summary: %w", err)
	}
	return acct, true, nil
}

func (s *PGGrantStore) ListAccountSummariesByIDs(ctx context.Context, accountIDs []uuid.UUID) ([]AccountSummary, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("auth: database pool is not initialized")
	}
	if len(accountIDs) == 0 {
		return nil, nil
	}

	rows, err := s.pool.Query(ctx, `
		SELECT id, group_name
		FROM cloud_accounts
		WHERE id = ANY($1)
	`, accountIDs)
	if err != nil {
		return nil, fmt.Errorf("auth: list account summaries: %w", err)
	}
	defer rows.Close()

	var out []AccountSummary
	for rows.Next() {
		var acct AccountSummary
		if err := rows.Scan(&acct.ID, &acct.GroupName); err != nil {
			return nil, fmt.Errorf("auth: scan account summary: %w", err)
		}
		out = append(out, acct)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("auth: iterate account summaries: %w", err)
	}
	return out, nil
}

func (s *PGGrantStore) ListAccountIDsByGroupNames(ctx context.Context, groupNames []string) ([]uuid.UUID, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("auth: database pool is not initialized")
	}
	if len(groupNames) == 0 {
		return nil, nil
	}

	rows, err := s.pool.Query(ctx, `
		SELECT id
		FROM cloud_accounts
		WHERE group_name <> '' AND group_name = ANY($1)
	`, groupNames)
	if err != nil {
		return nil, fmt.Errorf("auth: list accounts by group: %w", err)
	}
	defer rows.Close()

	var out []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("auth: scan account id: %w", err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("auth: iterate account ids: %w", err)
	}
	return out, nil
}

// Authorizer enforces Cloudex RBAC policies across cloud accounts and SSH vault scopes.
type Authorizer struct {
	store GrantStore
}

// NewAuthorizer builds an Authorizer using the provided GrantStore.
func NewAuthorizer(store GrantStore) *Authorizer {
	return &Authorizer{store: store}
}

// NewPGAuthorizer builds a PostgreSQL-backed Authorizer.
func NewPGAuthorizer(pool *pgxpool.Pool) *Authorizer {
	return NewAuthorizer(NewPGGrantStore(pool))
}

// CanAccessAccount reports whether Principal p may read (write=false) or mutate (write=true) accountID.
func (a *Authorizer) CanAccessAccount(ctx context.Context, p Principal, accountID uuid.UUID, write bool) (bool, error) {
	if !p.Role.Valid() || accountID == uuid.Nil {
		return false, nil
	}
	if p.Role == RoleAdmin {
		return true, nil
	}
	if p.Role == RoleViewer && write {
		return false, nil
	}
	if p.UserID == uuid.Nil {
		return false, nil
	}
	if a == nil || a.store == nil {
		return false, errors.New("auth: authorizer store is not initialized")
	}

	grants, err := a.store.GetUserGrants(ctx, p.UserID)
	if err != nil {
		return false, err
	}
	if slices.Contains(grants.AccountIDs, accountID) {
		return true, nil
	}
	if len(grants.GroupNames) == 0 {
		return false, nil
	}

	acct, found, err := a.store.GetAccountSummary(ctx, accountID)
	if err != nil {
		return false, err
	}
	if !found || acct.GroupName == "" {
		return false, nil
	}
	return slices.Contains(grants.GroupNames, acct.GroupName), nil
}

// AllowedAccountIDs returns the set of authorized cloud account IDs for Principal p,
// or all=true when p is an Admin with unrestricted visibility.
func (a *Authorizer) AllowedAccountIDs(ctx context.Context, p Principal) (ids []uuid.UUID, all bool, err error) {
	if !p.Role.Valid() {
		return nil, false, nil
	}
	if p.Role == RoleAdmin {
		return nil, true, nil
	}
	if p.UserID == uuid.Nil {
		return nil, false, nil
	}
	if a == nil || a.store == nil {
		return nil, false, errors.New("auth: authorizer store is not initialized")
	}

	grants, err := a.store.GetUserGrants(ctx, p.UserID)
	if err != nil {
		return nil, false, err
	}

	seen := make(map[uuid.UUID]struct{}, len(grants.AccountIDs))
	for _, id := range grants.AccountIDs {
		if id != uuid.Nil {
			seen[id] = struct{}{}
		}
	}

	if len(grants.GroupNames) > 0 {
		byGroup, err := a.store.ListAccountIDsByGroupNames(ctx, grants.GroupNames)
		if err != nil {
			return nil, false, err
		}
		for _, id := range byGroup {
			if id != uuid.Nil {
				seen[id] = struct{}{}
			}
		}
	}

	out := make([]uuid.UUID, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].String() < out[j].String()
	})
	return out, false, nil
}

// AllowedGroupsForVault returns the group names visible to Principal p for SSH vault credentials
// and bastions, aggregating direct group_name grants and group_names inherited from granted accounts.
// Viewers are barred from SSH vault usage and always receive an empty slice.
func (a *Authorizer) AllowedGroupsForVault(ctx context.Context, p Principal) (groups []string, all bool, err error) {
	if p.Role == RoleAdmin {
		return nil, true, nil
	}
	if p.Role != RoleOperator || p.UserID == uuid.Nil {
		return nil, false, nil
	}
	if a == nil || a.store == nil {
		return nil, false, errors.New("auth: authorizer store is not initialized")
	}

	grants, err := a.store.GetUserGrants(ctx, p.UserID)
	if err != nil {
		return nil, false, err
	}

	seen := make(map[string]struct{}, len(grants.GroupNames))
	for _, grp := range grants.GroupNames {
		if grp != "" {
			seen[grp] = struct{}{}
		}
	}

	if len(grants.AccountIDs) > 0 {
		accts, err := a.store.ListAccountSummariesByIDs(ctx, grants.AccountIDs)
		if err != nil {
			return nil, false, err
		}
		for _, acct := range accts {
			if acct.GroupName != "" {
				seen[acct.GroupName] = struct{}{}
			}
		}
	}

	out := make([]string, 0, len(seen))
	for grp := range seen {
		out = append(out, grp)
	}
	sort.Strings(out)
	return out, false, nil
}
