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
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oswald/cloudex/internal/auth"
)

const userAdminMutationLockID int64 = 0x636c6f7564657802

var (
	// ErrUserNotFound indicates the requested user does not exist.
	ErrUserNotFound = errors.New("api: user not found")
	// ErrUsernameExists indicates a duplicate username conflict.
	ErrUsernameExists = errors.New("api: username already exists")
	// ErrLastAdmin indicates an update or delete would leave zero enabled admin users.
	ErrLastAdmin = errors.New("api: cannot disable, demote, or delete the last active admin")
)

// UserRecord represents a full row in users (never serialized directly in API responses).
type UserRecord struct {
	ID           uuid.UUID
	Username     string
	DisplayName  string
	Role         auth.Role
	PasswordHash string
	Enabled      bool
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// UserUpdate specifies mutable fields for PATCH /api/v1/users/{id}.
type UserUpdate struct {
	DisplayName  *string
	Role         *auth.Role
	PasswordHash *string
	Enabled      *bool
}

// UserStore abstracts persistence for user management and RBAC grant assignments.
type UserStore interface {
	ListUsers(ctx context.Context) ([]UserRecord, error)
	GetUser(ctx context.Context, id uuid.UUID) (UserRecord, bool, error)
	CreateUser(ctx context.Context, username, displayName string, role auth.Role, passwordHash string, enabled bool) (UserRecord, error)
	UpdateUser(ctx context.Context, id uuid.UUID, upd UserUpdate) (UserRecord, error)
	DeleteUser(ctx context.Context, id uuid.UUID) (UserRecord, error)
	GetUserGrants(ctx context.Context, userID uuid.UUID) (auth.UserGrants, error)
	ReplaceUserGrants(ctx context.Context, userID uuid.UUID, accountIDs []uuid.UUID, groupNames []string) (auth.UserGrants, error)
}

// PGUserStore implements UserStore backed by PostgreSQL.
type PGUserStore struct {
	pool *pgxpool.Pool
}

// NewPGUserStore constructs a PostgreSQL-backed UserStore.
func NewPGUserStore(pool *pgxpool.Pool) *PGUserStore {
	return &PGUserStore{pool: pool}
}

func (s *PGUserStore) ensurePool() error {
	if s == nil || s.pool == nil {
		return errors.New("api: database pool is not initialized")
	}
	return nil
}

func (s *PGUserStore) ListUsers(ctx context.Context) ([]UserRecord, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, username, display_name, role, password_hash, enabled, created_at, updated_at
		FROM users
		ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("api: list users: %w", err)
	}
	defer rows.Close()

	var out []UserRecord
	for rows.Next() {
		rec, err := scanUserRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("api: iterate users: %w", err)
	}
	return out, nil
}

func (s *PGUserStore) GetUser(ctx context.Context, id uuid.UUID) (UserRecord, bool, error) {
	if err := s.ensurePool(); err != nil {
		return UserRecord{}, false, err
	}
	rec, err := scanUserRecord(s.pool.QueryRow(ctx, `
		SELECT id, username, display_name, role, password_hash, enabled, created_at, updated_at
		FROM users
		WHERE id = $1
	`, id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return UserRecord{}, false, nil
		}
		return UserRecord{}, false, fmt.Errorf("api: get user: %w", err)
	}
	return rec, true, nil
}

func (s *PGUserStore) CreateUser(ctx context.Context, username, displayName string, role auth.Role, passwordHash string, enabled bool) (UserRecord, error) {
	if err := s.ensurePool(); err != nil {
		return UserRecord{}, err
	}
	rec, err := scanUserRecord(s.pool.QueryRow(ctx, `
		INSERT INTO users (username, display_name, role, password_hash, enabled)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id, username, display_name, role, password_hash, enabled, created_at, updated_at
	`, username, displayName, string(role), passwordHash, enabled))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return UserRecord{}, ErrUsernameExists
		}
		return UserRecord{}, fmt.Errorf("api: insert user: %w", err)
	}
	return rec, nil
}

func (s *PGUserStore) UpdateUser(ctx context.Context, id uuid.UUID, upd UserUpdate) (UserRecord, error) {
	if err := s.ensurePool(); err != nil {
		return UserRecord{}, err
	}
	var roleStr *string
	if upd.Role != nil {
		rs := string(*upd.Role)
		roleStr = &rs
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return UserRecord{}, fmt.Errorf("api: begin update user tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := lockAndVerifyNotLastAdminTx(ctx, tx, id, func(role auth.Role, enabled bool) bool {
		finalRole := role
		if upd.Role != nil {
			finalRole = *upd.Role
		}
		finalEnabled := enabled
		if upd.Enabled != nil {
			finalEnabled = *upd.Enabled
		}
		return !finalEnabled || finalRole != auth.RoleAdmin
	}); err != nil {
		return UserRecord{}, err
	}

	rec, err := scanUserRecord(tx.QueryRow(ctx, `
		UPDATE users
		SET display_name = COALESCE($2, display_name),
		    role = COALESCE($3, role),
		    password_hash = COALESCE($4, password_hash),
		    enabled = COALESCE($5, enabled),
		    updated_at = NOW()
		WHERE id = $1
		RETURNING id, username, display_name, role, password_hash, enabled, created_at, updated_at
	`, id, upd.DisplayName, roleStr, upd.PasswordHash, upd.Enabled))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return UserRecord{}, ErrUserNotFound
		}
		return UserRecord{}, fmt.Errorf("api: update user: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return UserRecord{}, fmt.Errorf("api: commit update user: %w", err)
	}
	return rec, nil
}

func (s *PGUserStore) DeleteUser(ctx context.Context, id uuid.UUID) (UserRecord, error) {
	if err := s.ensurePool(); err != nil {
		return UserRecord{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return UserRecord{}, fmt.Errorf("api: begin delete user tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	existing, err := lockAndVerifyNotLastAdminTx(ctx, tx, id, func(_ auth.Role, _ bool) bool {
		return true
	})
	if err != nil {
		return UserRecord{}, err
	}

	tag, err := tx.Exec(ctx, `DELETE FROM users WHERE id = $1`, id)
	if err != nil {
		return UserRecord{}, fmt.Errorf("api: delete user: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return UserRecord{}, ErrUserNotFound
	}
	if err := tx.Commit(ctx); err != nil {
		return UserRecord{}, fmt.Errorf("api: commit delete user: %w", err)
	}
	return existing, nil
}

func lockAndVerifyNotLastAdminTx(
	ctx context.Context,
	tx pgx.Tx,
	id uuid.UUID,
	willDisableOrDemote func(role auth.Role, enabled bool) bool,
) (UserRecord, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, userAdminMutationLockID); err != nil {
		return UserRecord{}, fmt.Errorf("api: acquire user admin lock: %w", err)
	}

	existing, err := scanUserRecord(tx.QueryRow(ctx, `
		SELECT id, username, display_name, role, password_hash, enabled, created_at, updated_at
		FROM users
		WHERE id = $1
		FOR UPDATE
	`, id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return UserRecord{}, ErrUserNotFound
		}
		return UserRecord{}, fmt.Errorf("api: lock user row: %w", err)
	}

	if existing.Role == auth.RoleAdmin && existing.Enabled && willDisableOrDemote(existing.Role, existing.Enabled) {
		var otherAdmins int
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*)::int
			FROM users
			WHERE id <> $1 AND role = 'admin' AND enabled = true
		`, id).Scan(&otherAdmins); err != nil {
			return UserRecord{}, fmt.Errorf("api: count enabled admins: %w", err)
		}
		if otherAdmins == 0 {
			return UserRecord{}, ErrLastAdmin
		}
	}
	return existing, nil
}

func (s *PGUserStore) GetUserGrants(ctx context.Context, userID uuid.UUID) (auth.UserGrants, error) {
	if err := s.ensurePool(); err != nil {
		return auth.UserGrants{}, err
	}
	return auth.NewPGGrantStore(s.pool).GetUserGrants(ctx, userID)
}

func (s *PGUserStore) ReplaceUserGrants(ctx context.Context, userID uuid.UUID, accountIDs []uuid.UUID, groupNames []string) (auth.UserGrants, error) {
	if err := s.ensurePool(); err != nil {
		return auth.UserGrants{}, err
	}
	normIDs, err := normalizeUUIDList(accountIDs)
	if err != nil {
		return auth.UserGrants{}, err
	}
	normGroups, err := normalizeGroupNameList(groupNames)
	if err != nil {
		return auth.UserGrants{}, err
	}
	accountIDs = normIDs
	groupNames = normGroups

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return auth.UserGrants{}, fmt.Errorf("api: begin replace grants tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var userExists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id = $1)`, userID).Scan(&userExists); err != nil {
		return auth.UserGrants{}, fmt.Errorf("api: check user exists: %w", err)
	}
	if !userExists {
		return auth.UserGrants{}, ErrUserNotFound
	}

	if len(accountIDs) > 0 {
		var matched int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*)::int FROM cloud_accounts WHERE id = ANY($1)`, accountIDs).Scan(&matched); err != nil {
			return auth.UserGrants{}, fmt.Errorf("api: verify granted accounts: %w", err)
		}
		if matched != len(accountIDs) {
			return auth.UserGrants{}, ErrAccountNotFound
		}
	}

	if _, err := tx.Exec(ctx, `DELETE FROM user_grants WHERE user_id = $1`, userID); err != nil {
		return auth.UserGrants{}, fmt.Errorf("api: clear user grants: %w", err)
	}

	if len(accountIDs) > 0 || len(groupNames) > 0 {
		batch := &pgx.Batch{}
		for _, aid := range accountIDs {
			batch.Queue(`INSERT INTO user_grants (user_id, account_id) VALUES ($1, $2)`, userID, aid)
		}
		for _, grp := range groupNames {
			batch.Queue(`INSERT INTO user_grants (user_id, group_name) VALUES ($1, $2)`, userID, grp)
		}
		br := tx.SendBatch(ctx, batch)
		for i := 0; i < batch.Len(); i++ {
			if _, err := br.Exec(); err != nil {
				_ = br.Close()
				return auth.UserGrants{}, fmt.Errorf("api: insert user grant %d: %w", i, err)
			}
		}
		if err := br.Close(); err != nil {
			return auth.UserGrants{}, fmt.Errorf("api: close user grants batch: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return auth.UserGrants{}, fmt.Errorf("api: commit replace grants: %w", err)
	}

	return auth.UserGrants{
		AccountIDs: accountIDs,
		GroupNames: groupNames,
	}, nil
}

func scanUserRecord(scanner interface{ Scan(dest ...any) error }) (UserRecord, error) {
	var rec UserRecord
	var roleStr string
	err := scanner.Scan(
		&rec.ID, &rec.Username, &rec.DisplayName, &roleStr,
		&rec.PasswordHash, &rec.Enabled, &rec.CreatedAt, &rec.UpdatedAt,
	)
	if err != nil {
		return UserRecord{}, err
	}
	rec.Role = auth.Role(roleStr)
	return rec, nil
}
