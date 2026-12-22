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
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oswald/cloudex/internal/cloud"
	"github.com/oswald/cloudex/internal/syncer"
)

var (
	// ErrAccountNotFound indicates the requested cloud account does not exist.
	ErrAccountNotFound = errors.New("api: cloud account not found")
	// ErrSyncTaskNotFound indicates the requested sync task does not exist.
	ErrSyncTaskNotFound = errors.New("api: sync task not found")
)

// AccountRecord represents a cloud_accounts row plus region counts for API handlers.
type AccountRecord struct {
	ID                  uuid.UUID
	Name                string
	Provider            cloud.Provider
	CloudEnv            string
	CredentialsEnc      []byte
	CredentialHint      string
	ProxyURL            string
	GroupName           string
	SyncIntervalMinutes int
	HealthStatus        string
	LastSyncAt          *time.Time
	LastError           string
	BackoffUntil        *time.Time
	RegionCount         int
	EnabledRegionCount  int
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

// AccountListFilter controls RBAC-scoped account listing.
type AccountListFilter struct {
	AllAccounts bool
	AccountIDs  []uuid.UUID
}

// SyncTaskFilter filters sync_tasks tree queries within RBAC scope.
type SyncTaskFilter struct {
	AllAccounts bool
	AccountIDs  []uuid.UUID
	AccountID   *uuid.UUID
	Status      string
	Limit       int
}

// SyncTaskRecord enriches a syncer.SyncTask with account metadata.
type SyncTaskRecord struct {
	syncer.SyncTask
	AccountName string
	Provider    cloud.Provider
}

// DashboardFilter scopes dashboard summary queries by allowed accounts and current principal.
type DashboardFilter struct {
	PrincipalUserID uuid.UUID
	AllAccounts     bool
	AccountIDs      []uuid.UUID
}

// AccountStore abstracts persistence for cloud accounts, regions, sync tasks, and dashboard summary.
type AccountStore interface {
	ListAccounts(ctx context.Context, filter AccountListFilter) ([]AccountRecord, error)
	GetAccount(ctx context.Context, id uuid.UUID) (AccountRecord, bool, error)
	CreateAccountWithRegions(ctx context.Context, acc AccountRecord, regions []cloud.CloudRegion, enabledRegionIDs []string) (AccountRecord, []syncer.AccountRegion, error)
	UpdateAccount(ctx context.Context, acc AccountRecord, discoveredRegions []cloud.CloudRegion) (AccountRecord, error)
	DeleteAccount(ctx context.Context, id uuid.UUID) (bool, error)

	ListAccountRegions(ctx context.Context, accountID uuid.UUID) ([]syncer.AccountRegion, error)
	SetEnabledRegions(ctx context.Context, accountID uuid.UUID, enabledIDs []string) ([]syncer.AccountRegion, error)
	UpdateRegionsEnabled(ctx context.Context, accountID uuid.UUID, updates map[string]bool) ([]syncer.AccountRegion, error)

	GetSyncTask(ctx context.Context, taskID uuid.UUID) (syncer.SyncTask, bool, error)
	MarkSyncTaskCanceled(ctx context.Context, taskID uuid.UUID, finishedAt time.Time) error
	ListSyncTasks(ctx context.Context, filter SyncTaskFilter) ([]SyncTaskRecord, error)

	GetDashboardSummary(ctx context.Context, filter DashboardFilter) (DashboardSummary, error)
}

// PGAccountStore implements AccountStore backed by PostgreSQL.
type PGAccountStore struct {
	pool *pgxpool.Pool
}

// NewPGAccountStore creates a PostgreSQL-backed AccountStore.
func NewPGAccountStore(pool *pgxpool.Pool) *PGAccountStore {
	return &PGAccountStore{pool: pool}
}

func (s *PGAccountStore) ensurePool() error {
	if s == nil || s.pool == nil {
		return errors.New("api: database pool is not initialized")
	}
	return nil
}

func (s *PGAccountStore) ListAccounts(ctx context.Context, filter AccountListFilter) ([]AccountRecord, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	if !filter.AllAccounts && len(filter.AccountIDs) == 0 {
		return []AccountRecord{}, nil
	}

	query := `
		SELECT a.id, a.name, a.provider, a.cloud_env, a.credentials_enc, a.credential_hint,
		       a.proxy_url, a.group_name, a.sync_interval_minutes, a.health_status,
		       a.last_sync_at, a.last_error, a.backoff_until, a.created_at, a.updated_at,
		       COALESCE(r.region_count, 0), COALESCE(r.enabled_region_count, 0)
		FROM cloud_accounts a
		LEFT JOIN (
			SELECT account_id,
			       COUNT(*)::int AS region_count,
			       COUNT(*) FILTER (WHERE enabled)::int AS enabled_region_count
			FROM cloud_account_regions
			GROUP BY account_id
		) r ON r.account_id = a.id
	`
	var args []any
	if !filter.AllAccounts {
		query += ` WHERE a.id = ANY($1)`
		args = append(args, filter.AccountIDs)
	}
	query += ` ORDER BY a.created_at ASC`

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("api: list cloud_accounts: %w", err)
	}
	defer rows.Close()

	var out []AccountRecord
	for rows.Next() {
		rec, err := scanAccountRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("api: iterate cloud_accounts: %w", err)
	}
	return out, nil
}

func (s *PGAccountStore) GetAccount(ctx context.Context, id uuid.UUID) (AccountRecord, bool, error) {
	if err := s.ensurePool(); err != nil {
		return AccountRecord{}, false, err
	}
	row := s.pool.QueryRow(ctx, `
		SELECT a.id, a.name, a.provider, a.cloud_env, a.credentials_enc, a.credential_hint,
		       a.proxy_url, a.group_name, a.sync_interval_minutes, a.health_status,
		       a.last_sync_at, a.last_error, a.backoff_until, a.created_at, a.updated_at,
		       COALESCE(r.region_count, 0), COALESCE(r.enabled_region_count, 0)
		FROM cloud_accounts a
		LEFT JOIN (
			SELECT account_id,
			       COUNT(*)::int AS region_count,
			       COUNT(*) FILTER (WHERE enabled)::int AS enabled_region_count
			FROM cloud_account_regions
			WHERE account_id = $1
			GROUP BY account_id
		) r ON r.account_id = a.id
		WHERE a.id = $1
	`, id)

	rec, err := scanAccountRecord(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AccountRecord{}, false, nil
		}
		return AccountRecord{}, false, fmt.Errorf("api: get cloud_account: %w", err)
	}
	return rec, true, nil
}

func scanAccountRecord(scanner interface{ Scan(dest ...any) error }) (AccountRecord, error) {
	var rec AccountRecord
	var prov string
	err := scanner.Scan(
		&rec.ID, &rec.Name, &prov, &rec.CloudEnv, &rec.CredentialsEnc, &rec.CredentialHint,
		&rec.ProxyURL, &rec.GroupName, &rec.SyncIntervalMinutes, &rec.HealthStatus,
		&rec.LastSyncAt, &rec.LastError, &rec.BackoffUntil, &rec.CreatedAt, &rec.UpdatedAt,
		&rec.RegionCount, &rec.EnabledRegionCount,
	)
	if err != nil {
		return AccountRecord{}, err
	}
	rec.Provider = cloud.Provider(prov)
	return rec, nil
}

func (s *PGAccountStore) CreateAccountWithRegions(
	ctx context.Context,
	acc AccountRecord,
	regions []cloud.CloudRegion,
	enabledRegionIDs []string,
) (AccountRecord, []syncer.AccountRegion, error) {
	if err := s.ensurePool(); err != nil {
		return AccountRecord{}, nil, err
	}
	if acc.ID == uuid.Nil {
		acc.ID = uuid.New()
	}
	if acc.HealthStatus == "" {
		acc.HealthStatus = "unknown"
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return AccountRecord{}, nil, fmt.Errorf("api: begin create account tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var prov string
	err = tx.QueryRow(ctx, `
		INSERT INTO cloud_accounts (
			id, name, provider, cloud_env, credentials_enc, credential_hint,
			proxy_url, group_name, sync_interval_minutes, health_status
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		RETURNING id, name, provider, cloud_env, credentials_enc, credential_hint,
		          proxy_url, group_name, sync_interval_minutes, health_status,
		          last_sync_at, last_error, backoff_until, created_at, updated_at
	`,
		acc.ID, acc.Name, string(acc.Provider), acc.CloudEnv, acc.CredentialsEnc, acc.CredentialHint,
		acc.ProxyURL, acc.GroupName, acc.SyncIntervalMinutes, acc.HealthStatus,
	).Scan(
		&acc.ID, &acc.Name, &prov, &acc.CloudEnv, &acc.CredentialsEnc, &acc.CredentialHint,
		&acc.ProxyURL, &acc.GroupName, &acc.SyncIntervalMinutes, &acc.HealthStatus,
		&acc.LastSyncAt, &acc.LastError, &acc.BackoffUntil, &acc.CreatedAt, &acc.UpdatedAt,
	)
	if err != nil {
		return AccountRecord{}, nil, fmt.Errorf("api: insert cloud_account: %w", err)
	}
	acc.Provider = cloud.Provider(prov)

	enabledSet := make(map[string]bool, len(enabledRegionIDs))
	for _, rid := range enabledRegionIDs {
		enabledSet[rid] = true
	}

	if len(regions) > 0 {
		batch := &pgx.Batch{}
		for _, r := range regions {
			batch.Queue(`
				INSERT INTO cloud_account_regions (account_id, region_id, region_name, enabled)
				VALUES ($1, $2, $3, $4)
				ON CONFLICT (account_id, region_id) DO UPDATE SET
					region_name = EXCLUDED.region_name,
					enabled = EXCLUDED.enabled
			`, acc.ID, r.ID, r.Name, enabledSet[r.ID])
		}
		br := tx.SendBatch(ctx, batch)
		for i := 0; i < batch.Len(); i++ {
			if _, err := br.Exec(); err != nil {
				_ = br.Close()
				return AccountRecord{}, nil, fmt.Errorf("api: insert cloud_account_region %d: %w", i, err)
			}
		}
		if err := br.Close(); err != nil {
			return AccountRecord{}, nil, fmt.Errorf("api: close region batch: %w", err)
		}
	}

	regRows, err := queryAccountRegionsTx(ctx, tx, acc.ID)
	if err != nil {
		return AccountRecord{}, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return AccountRecord{}, nil, fmt.Errorf("api: commit create account: %w", err)
	}

	acc.RegionCount = len(regRows)
	for _, r := range regRows {
		if r.Enabled {
			acc.EnabledRegionCount++
		}
	}
	return acc, regRows, nil
}

func (s *PGAccountStore) UpdateAccount(ctx context.Context, acc AccountRecord, discoveredRegions []cloud.CloudRegion) (AccountRecord, error) {
	if err := s.ensurePool(); err != nil {
		return AccountRecord{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return AccountRecord{}, fmt.Errorf("api: begin update account tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var prov string
	err = tx.QueryRow(ctx, `
		UPDATE cloud_accounts
		SET name = $2,
		    cloud_env = $3,
		    credentials_enc = $4,
		    credential_hint = $5,
		    proxy_url = $6,
		    group_name = $7,
		    sync_interval_minutes = $8,
		    health_status = $9,
		    last_error = $10,
		    backoff_until = $11,
		    updated_at = NOW()
		WHERE id = $1
		RETURNING id, name, provider, cloud_env, credentials_enc, credential_hint,
		          proxy_url, group_name, sync_interval_minutes, health_status,
		          last_sync_at, last_error, backoff_until, created_at, updated_at
	`,
		acc.ID, acc.Name, acc.CloudEnv, acc.CredentialsEnc, acc.CredentialHint,
		acc.ProxyURL, acc.GroupName, acc.SyncIntervalMinutes,
		acc.HealthStatus, acc.LastError, acc.BackoffUntil,
	).Scan(
		&acc.ID, &acc.Name, &prov, &acc.CloudEnv, &acc.CredentialsEnc, &acc.CredentialHint,
		&acc.ProxyURL, &acc.GroupName, &acc.SyncIntervalMinutes, &acc.HealthStatus,
		&acc.LastSyncAt, &acc.LastError, &acc.BackoffUntil, &acc.CreatedAt, &acc.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AccountRecord{}, ErrAccountNotFound
		}
		return AccountRecord{}, fmt.Errorf("api: update cloud_account: %w", err)
	}
	acc.Provider = cloud.Provider(prov)

	if len(discoveredRegions) > 0 {
		batch := &pgx.Batch{}
		for _, r := range discoveredRegions {
			batch.Queue(`
				INSERT INTO cloud_account_regions (account_id, region_id, region_name, enabled)
				VALUES ($1, $2, $3, false)
				ON CONFLICT (account_id, region_id) DO UPDATE SET
					region_name = EXCLUDED.region_name
			`, acc.ID, r.ID, r.Name)
		}
		br := tx.SendBatch(ctx, batch)
		for i := 0; i < batch.Len(); i++ {
			if _, err := br.Exec(); err != nil {
				_ = br.Close()
				return AccountRecord{}, fmt.Errorf("api: upsert cloud_account_region %d: %w", i, err)
			}
		}
		if err := br.Close(); err != nil {
			return AccountRecord{}, fmt.Errorf("api: close region upsert batch: %w", err)
		}
	}

	regRows, err := queryAccountRegionsTx(ctx, tx, acc.ID)
	if err != nil {
		return AccountRecord{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return AccountRecord{}, fmt.Errorf("api: commit update account: %w", err)
	}

	acc.RegionCount = len(regRows)
	for _, r := range regRows {
		if r.Enabled {
			acc.EnabledRegionCount++
		}
	}
	return acc, nil
}

func (s *PGAccountStore) DeleteAccount(ctx context.Context, id uuid.UUID) (bool, error) {
	if err := s.ensurePool(); err != nil {
		return false, err
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM cloud_accounts WHERE id = $1`, id)
	if err != nil {
		return false, fmt.Errorf("api: delete cloud_account: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

func (s *PGAccountStore) ListAccountRegions(ctx context.Context, accountID uuid.UUID) ([]syncer.AccountRegion, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	return queryAccountRegions(ctx, s.pool, accountID)
}

func (s *PGAccountStore) SetEnabledRegions(ctx context.Context, accountID uuid.UUID, enabledIDs []string) ([]syncer.AccountRegion, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("api: begin set enabled regions tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if len(enabledIDs) == 0 {
		if _, err := tx.Exec(ctx, `UPDATE cloud_account_regions SET enabled = false WHERE account_id = $1`, accountID); err != nil {
			return nil, fmt.Errorf("api: disable all regions: %w", err)
		}
	} else {
		if _, err := tx.Exec(ctx, `
			UPDATE cloud_account_regions
			SET enabled = (region_id = ANY($2))
			WHERE account_id = $1
		`, accountID, enabledIDs); err != nil {
			return nil, fmt.Errorf("api: set enabled regions: %w", err)
		}
	}

	regs, err := queryAccountRegionsTx(ctx, tx, accountID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("api: commit set enabled regions: %w", err)
	}
	return regs, nil
}

func (s *PGAccountStore) UpdateRegionsEnabled(ctx context.Context, accountID uuid.UUID, updates map[string]bool) ([]syncer.AccountRegion, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("api: begin update regions tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if len(updates) > 0 {
		batch := &pgx.Batch{}
		for rid, enabled := range updates {
			batch.Queue(`
				UPDATE cloud_account_regions
				SET enabled = $3
				WHERE account_id = $1 AND region_id = $2
			`, accountID, rid, enabled)
		}
		br := tx.SendBatch(ctx, batch)
		for i := 0; i < batch.Len(); i++ {
			if _, err := br.Exec(); err != nil {
				_ = br.Close()
				return nil, fmt.Errorf("api: update region enabled %d: %w", i, err)
			}
		}
		if err := br.Close(); err != nil {
			return nil, fmt.Errorf("api: close update regions batch: %w", err)
		}
	}

	regs, err := queryAccountRegionsTx(ctx, tx, accountID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("api: commit update regions: %w", err)
	}
	return regs, nil
}

type rowQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func queryAccountRegions(ctx context.Context, q rowQuerier, accountID uuid.UUID) ([]syncer.AccountRegion, error) {
	rows, err := q.Query(ctx, `
		SELECT id, account_id, region_id, region_name, enabled, last_sync_at, vm_count
		FROM cloud_account_regions
		WHERE account_id = $1
		ORDER BY region_id ASC
	`, accountID)
	if err != nil {
		return nil, fmt.Errorf("api: list cloud_account_regions: %w", err)
	}
	defer rows.Close()

	var out []syncer.AccountRegion
	for rows.Next() {
		var r syncer.AccountRegion
		if err := rows.Scan(&r.ID, &r.AccountID, &r.RegionID, &r.RegionName, &r.Enabled, &r.LastSyncAt, &r.VMCount); err != nil {
			return nil, fmt.Errorf("api: scan cloud_account_region: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("api: iterate cloud_account_regions: %w", err)
	}
	return out, nil
}

func queryAccountRegionsTx(ctx context.Context, tx pgx.Tx, accountID uuid.UUID) ([]syncer.AccountRegion, error) {
	return queryAccountRegions(ctx, tx, accountID)
}

func (s *PGAccountStore) GetSyncTask(ctx context.Context, taskID uuid.UUID) (syncer.SyncTask, bool, error) {
	if err := s.ensurePool(); err != nil {
		return syncer.SyncTask{}, false, err
	}
	var task syncer.SyncTask
	var statsRaw []byte
	err := s.pool.QueryRow(ctx, `
		SELECT id, parent_id, account_id, region_id, trigger_source, status, stats, error_message, started_at, finished_at
		FROM sync_tasks
		WHERE id = $1
	`, taskID).Scan(
		&task.ID, &task.ParentID, &task.AccountID, &task.RegionID, &task.TriggerSource,
		&task.Status, &statsRaw, &task.ErrorMessage, &task.StartedAt, &task.FinishedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return syncer.SyncTask{}, false, nil
		}
		return syncer.SyncTask{}, false, fmt.Errorf("api: get sync task: %w", err)
	}
	if len(statsRaw) > 0 {
		if err := json.Unmarshal(statsRaw, &task.Stats); err != nil {
			return syncer.SyncTask{}, false, fmt.Errorf("api: unmarshal sync task stats: %w", err)
		}
	}
	return task, true, nil
}

func (s *PGAccountStore) MarkSyncTaskCanceled(ctx context.Context, taskID uuid.UUID, finishedAt time.Time) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE sync_tasks
		SET status = 'canceled',
		    error_message = CASE WHEN error_message = '' THEN 'sync canceled' ELSE error_message END,
		    finished_at = COALESCE(finished_at, $2)
		WHERE (id = $1 OR parent_id = $1)
		  AND status IN ('pending', 'running')
	`, taskID, finishedAt)
	if err != nil {
		return fmt.Errorf("api: mark sync task canceled: %w", err)
	}
	return nil
}

func (s *PGAccountStore) ListSyncTasks(ctx context.Context, filter SyncTaskFilter) ([]SyncTaskRecord, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	if !filter.AllAccounts && len(filter.AccountIDs) == 0 {
		return []SyncTaskRecord{}, nil
	}
	limit := filter.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}

	var conditions []string
	var args []any
	argIdx := 1

	conditions = append(conditions, "t.parent_id IS NULL")
	if !filter.AllAccounts {
		conditions = append(conditions, fmt.Sprintf("t.account_id = ANY($%d)", argIdx))
		args = append(args, filter.AccountIDs)
		argIdx++
	}
	if filter.AccountID != nil {
		conditions = append(conditions, fmt.Sprintf("t.account_id = $%d", argIdx))
		args = append(args, *filter.AccountID)
		argIdx++
	}
	if filter.Status != "" {
		conditions = append(conditions, fmt.Sprintf("t.status = $%d", argIdx))
		args = append(args, filter.Status)
		argIdx++
	}

	whereClause := "WHERE " + conditions[0]
	for _, cond := range conditions[1:] {
		whereClause += " AND " + cond
	}

	rootSQL := fmt.Sprintf(`
		SELECT t.id, t.parent_id, t.account_id, COALESCE(a.name, ''), COALESCE(a.provider, ''),
		       t.region_id, t.trigger_source, t.status, t.stats, t.error_message, t.started_at, t.finished_at
		FROM sync_tasks t
		LEFT JOIN cloud_accounts a ON a.id = t.account_id
		%s
		ORDER BY t.started_at DESC
		LIMIT $%d
	`, whereClause, argIdx)
	args = append(args, limit)

	rows, err := s.pool.Query(ctx, rootSQL, args...)
	if err != nil {
		return nil, fmt.Errorf("api: list root sync_tasks: %w", err)
	}
	defer rows.Close()

	var out []SyncTaskRecord
	var parentIDs []uuid.UUID
	for rows.Next() {
		rec, err := scanSyncTaskRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
		parentIDs = append(parentIDs, rec.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("api: iterate root sync_tasks: %w", err)
	}

	if len(parentIDs) == 0 {
		return out, nil
	}

	childRows, err := s.pool.Query(ctx, `
		SELECT t.id, t.parent_id, t.account_id, COALESCE(a.name, ''), COALESCE(a.provider, ''),
		       t.region_id, t.trigger_source, t.status, t.stats, t.error_message, t.started_at, t.finished_at
		FROM sync_tasks t
		LEFT JOIN cloud_accounts a ON a.id = t.account_id
		WHERE t.parent_id = ANY($1)
		ORDER BY t.region_id ASC, t.started_at ASC
	`, parentIDs)
	if err != nil {
		return nil, fmt.Errorf("api: list child sync_tasks: %w", err)
	}
	defer childRows.Close()

	for childRows.Next() {
		rec, err := scanSyncTaskRecord(childRows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	if err := childRows.Err(); err != nil {
		return nil, fmt.Errorf("api: iterate child sync_tasks: %w", err)
	}
	return out, nil
}

func scanSyncTaskRecord(scanner interface{ Scan(dest ...any) error }) (SyncTaskRecord, error) {
	var rec SyncTaskRecord
	var prov string
	var statsRaw []byte
	err := scanner.Scan(
		&rec.ID, &rec.ParentID, &rec.AccountID, &rec.AccountName, &prov,
		&rec.RegionID, &rec.TriggerSource, &rec.Status, &statsRaw,
		&rec.ErrorMessage, &rec.StartedAt, &rec.FinishedAt,
	)
	if err != nil {
		return SyncTaskRecord{}, fmt.Errorf("api: scan sync task: %w", err)
	}
	rec.Provider = cloud.Provider(prov)
	if len(statsRaw) > 0 {
		if err := json.Unmarshal(statsRaw, &rec.Stats); err != nil {
			return SyncTaskRecord{}, fmt.Errorf("api: unmarshal sync task stats: %w", err)
		}
	}
	return rec, nil
}

func (s *PGAccountStore) GetDashboardSummary(ctx context.Context, filter DashboardFilter) (DashboardSummary, error) {
	if err := s.ensurePool(); err != nil {
		return DashboardSummary{}, err
	}

	summary := newEmptyDashboardSummary()
	if !filter.AllAccounts && len(filter.AccountIDs) == 0 {
		return summary, nil
	}

	// 1. VM counts aggregated by provider, region_id, status.
	vmSQL := `
		SELECT provider, region_id, status, COUNT(*)::int
		FROM vm_instances
		WHERE deleted_at IS NULL
	`
	var vmArgs []any
	if !filter.AllAccounts {
		vmSQL += ` AND account_id = ANY($1)`
		vmArgs = append(vmArgs, filter.AccountIDs)
	}
	vmSQL += ` GROUP BY provider, region_id, status`

	vmRows, err := s.pool.Query(ctx, vmSQL, vmArgs...)
	if err != nil {
		return DashboardSummary{}, fmt.Errorf("api: dashboard vm counts: %w", err)
	}
	defer vmRows.Close()

	provIdx := map[cloud.Provider]int{
		cloud.ProviderAWS:    0,
		cloud.ProviderAzure:  1,
		cloud.ProviderGoogle: 2,
	}
	regMap := make(map[string]*RegionDistribution)
	for vmRows.Next() {
		var provStr, regionID, status string
		var cnt int
		if err := vmRows.Scan(&provStr, &regionID, &status, &cnt); err != nil {
			return DashboardSummary{}, fmt.Errorf("api: scan dashboard vm counts: %w", err)
		}
		prov := cloud.Provider(provStr)
		summary.VMStats.Total += cnt
		switch status {
		case "running":
			summary.VMStats.Running += cnt
		case "stopped":
			summary.VMStats.Stopped += cnt
		default:
			summary.VMStats.Other += cnt
		}

		if idx, ok := provIdx[prov]; ok {
			summary.ByProvider[idx].Total += cnt
			if status == "running" {
				summary.ByProvider[idx].Running += cnt
			} else if status == "stopped" {
				summary.ByProvider[idx].Stopped += cnt
			}
		}

		rKey := provStr + "|" + regionID
		rd, ok := regMap[rKey]
		if !ok {
			rd = &RegionDistribution{Provider: prov, RegionID: regionID}
			regMap[rKey] = rd
		}
		rd.Total += cnt
		if status == "running" {
			rd.Running += cnt
		} else if status == "stopped" {
			rd.Stopped += cnt
		}
	}
	if err := vmRows.Err(); err != nil {
		return DashboardSummary{}, fmt.Errorf("api: iterate dashboard vm counts: %w", err)
	}
	for _, rd := range regMap {
		summary.ByRegion = append(summary.ByRegion, *rd)
	}

	// 2. Accounts health + latest sync duration.
	acctSQL := `
		SELECT a.id, a.name, a.provider, a.cloud_env, a.group_name, a.health_status,
		       a.last_sync_at, a.last_error, a.backoff_until, a.sync_interval_minutes,
		       COALESCE(r.enabled_region_count, 0),
		       st.duration_ms
		FROM cloud_accounts a
		LEFT JOIN (
			SELECT account_id, COUNT(*) FILTER (WHERE enabled)::int AS enabled_region_count
			FROM cloud_account_regions
			GROUP BY account_id
		) r ON r.account_id = a.id
		LEFT JOIN LATERAL (
			SELECT CASE
			         WHEN (stats ? 'duration_ms') THEN (stats->>'duration_ms')::bigint
			         WHEN finished_at IS NOT NULL THEN (EXTRACT(EPOCH FROM (finished_at - started_at)) * 1000)::bigint
			         ELSE NULL
			       END AS duration_ms
			FROM sync_tasks
			WHERE account_id = a.id AND parent_id IS NULL AND finished_at IS NOT NULL
			ORDER BY started_at DESC
			LIMIT 1
		) st ON true
	`
	var acctArgs []any
	if !filter.AllAccounts {
		acctSQL += ` WHERE a.id = ANY($1)`
		acctArgs = append(acctArgs, filter.AccountIDs)
	}
	acctSQL += ` ORDER BY a.created_at ASC`

	acctRows, err := s.pool.Query(ctx, acctSQL, acctArgs...)
	if err != nil {
		return DashboardSummary{}, fmt.Errorf("api: dashboard account health: %w", err)
	}
	defer acctRows.Close()

	for acctRows.Next() {
		var item DashboardAccountHealth
		var prov string
		if err := acctRows.Scan(
			&item.ID, &item.Name, &prov, &item.CloudEnv, &item.GroupName, &item.HealthStatus,
			&item.LastSyncAt, &item.LastError, &item.BackoffUntil, &item.SyncIntervalMinutes,
			&item.EnabledRegionCount, &item.LastSyncDurationMS,
		); err != nil {
			return DashboardSummary{}, fmt.Errorf("api: scan dashboard account health: %w", err)
		}
		item.Provider = cloud.Provider(prov)
		summary.Accounts = append(summary.Accounts, item)
	}
	if err := acctRows.Err(); err != nil {
		return DashboardSummary{}, fmt.Errorf("api: iterate dashboard account health: %w", err)
	}

	// 3. Recent 10 vm_operations within RBAC scope.
	opSQL := `
		SELECT o.id, o.account_id, o.region_id, o.vm_instance_id,
		       COALESCE(NULLIF(v.name, ''), o.params_summary->>'name', ''), COALESCE(v.external_id, ''),
		       o.action, o.status, o.error_message,
		       o.initiated_by, COALESCE(u.username, ''),
		       o.started_at, o.finished_at
		FROM vm_operations o
		LEFT JOIN vm_instances v ON v.id = o.vm_instance_id
		LEFT JOIN users u ON u.id = o.initiated_by
	`
	var opArgs []any
	if !filter.AllAccounts {
		opSQL += ` WHERE o.account_id = ANY($1)`
		opArgs = append(opArgs, filter.AccountIDs)
	}
	opSQL += ` ORDER BY o.started_at DESC LIMIT 10`

	opRows, err := s.pool.Query(ctx, opSQL, opArgs...)
	if err != nil {
		return DashboardSummary{}, fmt.Errorf("api: dashboard recent operations: %w", err)
	}
	defer opRows.Close()

	for opRows.Next() {
		var op DashboardVMOperation
		if err := opRows.Scan(
			&op.ID, &op.AccountID, &op.RegionID, &op.VMInstanceID,
			&op.VMName, &op.VMExternalID,
			&op.Action, &op.Status, &op.ErrorMessage,
			&op.InitiatedBy, &op.Username,
			&op.StartedAt, &op.FinishedAt,
		); err != nil {
			return DashboardSummary{}, fmt.Errorf("api: scan dashboard operation: %w", err)
		}
		summary.RecentOperations = append(summary.RecentOperations, op)
	}
	if err := opRows.Err(); err != nil {
		return DashboardSummary{}, fmt.Errorf("api: iterate dashboard operations: %w", err)
	}

	// 4. Recent 10 audit_logs within RBAC scope.
	auditSQL := `
		SELECT id, user_id, username, role, action, target_type, target_id,
		       status, error_message, duration_ms, created_at
		FROM audit_logs
	`
	var auditArgs []any
	if !filter.AllAccounts {
		allowedStrs := make([]string, 0, len(filter.AccountIDs))
		for _, id := range filter.AccountIDs {
			allowedStrs = append(allowedStrs, id.String())
		}
		auditSQL += `
			WHERE user_id = $1
			   OR (target_type IN ('cloud_account', 'account') AND target_id = ANY($2))
			   OR (params_summary->>'account_id' = ANY($2))
		`
		auditArgs = append(auditArgs, filter.PrincipalUserID, allowedStrs)
	}
	auditSQL += ` ORDER BY created_at DESC LIMIT 10`

	auditRows, err := s.pool.Query(ctx, auditSQL, auditArgs...)
	if err != nil {
		return DashboardSummary{}, fmt.Errorf("api: dashboard recent audits: %w", err)
	}
	defer auditRows.Close()

	for auditRows.Next() {
		var aud DashboardAuditItem
		if err := auditRows.Scan(
			&aud.ID, &aud.UserID, &aud.Username, &aud.Role, &aud.Action,
			&aud.TargetType, &aud.TargetID, &aud.Status, &aud.ErrorMessage,
			&aud.DurationMS, &aud.CreatedAt,
		); err != nil {
			return DashboardSummary{}, fmt.Errorf("api: scan dashboard audit: %w", err)
		}
		summary.RecentAudits = append(summary.RecentAudits, aud)
	}
	if err := auditRows.Err(); err != nil {
		return DashboardSummary{}, fmt.Errorf("api: iterate dashboard audits: %w", err)
	}

	return summary, nil
}
