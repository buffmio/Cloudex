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

package syncer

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
)

// AccountRecord holds the cloud_accounts fields needed by the synchronization engine.
type AccountRecord struct {
	ID                  uuid.UUID
	Name                string
	Provider            cloud.Provider
	CloudEnv            string
	CredentialsEnc      []byte
	ProxyURL            string
	GroupName           string
	SyncIntervalMinutes int
	HealthStatus        string
	LastSyncAt          *time.Time
	LastError           string
	BackoffUntil        *time.Time
}

// AccountRegion represents a row in cloud_account_regions.
type AccountRegion struct {
	ID         uuid.UUID
	AccountID  uuid.UUID
	RegionID   string
	RegionName string
	Enabled    bool
	LastSyncAt *time.Time
	VMCount    int
}

// AccountHealthUpdate specifies which cloud_accounts status fields to update.
type AccountHealthUpdate struct {
	HealthStatus       string
	LastError          string
	UpdateLastSyncAt   bool
	LastSyncAt         *time.Time
	UpdateBackoffUntil bool
	BackoffUntil       *time.Time
}

// ResourceDiffStats records created/updated/soft-deleted counts for one resource type.
type ResourceDiffStats struct {
	Created int `json:"created"`
	Updated int `json:"updated"`
	Deleted int `json:"deleted"`
}

// SyncStats summarizes resource changes and region coverage for a sync task.
type SyncStats struct {
	Zones          int               `json:"zones,omitempty"`
	VPCs           ResourceDiffStats `json:"vpcs,omitempty"`
	Subnets        ResourceDiffStats `json:"subnets,omitempty"`
	EIPs           ResourceDiffStats `json:"eips,omitempty"`
	SecurityGroups ResourceDiffStats `json:"security_groups,omitempty"`
	Disks          ResourceDiffStats `json:"disks,omitempty"`
	VMs            ResourceDiffStats `json:"vms,omitempty"`
	Snapshots      ResourceDiffStats `json:"snapshots,omitempty"`
	Images         ResourceDiffStats `json:"images,omitempty"`
	DurationMS     int64             `json:"duration_ms,omitempty"`
	RegionsTotal   int               `json:"regions_total,omitempty"`
	RegionsDone    int               `json:"regions_done,omitempty"`
	RegionsFailed  int               `json:"regions_failed,omitempty"`
}

// SyncTask represents a row in sync_tasks (account parent or region child).
type SyncTask struct {
	ID            uuid.UUID
	ParentID      *uuid.UUID
	AccountID     uuid.UUID
	RegionID      string
	TriggerSource string
	Status        string
	Stats         SyncStats
	ErrorMessage  string
	StartedAt     time.Time
	FinishedAt    *time.Time
}

// Store abstracts syncer persistence so unit tests can use a deterministic in-memory fake
// while production uses PGStore backed by pgxpool and pgx.Batch.
type Store interface {
	ListAccounts(ctx context.Context) ([]AccountRecord, error)
	GetAccount(ctx context.Context, accountID uuid.UUID) (AccountRecord, bool, error)
	ListEnabledRegions(ctx context.Context, accountID uuid.UUID) ([]AccountRegion, error)
	UpdateAccountHealth(ctx context.Context, accountID uuid.UUID, upd AccountHealthUpdate) error
	UpdateRegionSyncState(ctx context.Context, accountID uuid.UUID, regionID string, vmCount int, syncedAt time.Time) error

	CreateSyncTask(ctx context.Context, task SyncTask) error
	UpdateSyncTask(ctx context.Context, taskID uuid.UUID, status string, stats SyncStats, errMsg string, finishedAt *time.Time) error
	GetSyncTask(ctx context.Context, taskID uuid.UUID) (SyncTask, bool, error)

	UpdateVMOperation(ctx context.Context, opID uuid.UUID, vmInstanceID *uuid.UUID, status string, errMsg string, finishedAt *time.Time) error
	GetVMInstanceID(ctx context.Context, accountID uuid.UUID, regionID, externalID string) (*uuid.UUID, error)

	SaveZones(ctx context.Context, provider cloud.Provider, cloudEnv, regionID string, zones []cloud.CloudZone, now time.Time) error

	ListRegionVPCs(ctx context.Context, accountID uuid.UUID, regionID string) (map[string]cloud.CloudVpc, error)
	ApplyVPCDiff(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, diff DiffResult[cloud.CloudVpc], syncedAt time.Time) error

	ListRegionSubnets(ctx context.Context, accountID uuid.UUID, regionID string) (map[string]cloud.CloudSubnet, error)
	ApplySubnetDiff(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, diff DiffResult[cloud.CloudSubnet], syncedAt time.Time) error

	ListRegionEIPs(ctx context.Context, accountID uuid.UUID, regionID string) (map[string]cloud.CloudEip, error)
	ApplyEIPDiff(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, diff DiffResult[cloud.CloudEip], syncedAt time.Time) error

	ListRegionSecurityGroups(ctx context.Context, accountID uuid.UUID, regionID string) (map[string]cloud.CloudSecGroup, error)
	ApplySecurityGroupDiff(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, diff DiffResult[cloud.CloudSecGroup], syncedAt time.Time) error

	ListRegionDisks(ctx context.Context, accountID uuid.UUID, regionID string) (map[string]cloud.CloudDisk, error)
	ApplyDiskDiff(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, diff DiffResult[cloud.CloudDisk], syncedAt time.Time) error

	ListRegionVMs(ctx context.Context, accountID uuid.UUID, regionID string) (map[string]cloud.CloudVM, error)
	ApplyVMDiff(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, diff DiffResult[cloud.CloudVM], syncedAt time.Time) error

	ListRegionSnapshots(ctx context.Context, accountID uuid.UUID, regionID string) (map[string]cloud.CloudSnapshot, error)
	ApplySnapshotDiff(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, diff DiffResult[cloud.CloudSnapshot], syncedAt time.Time) error

	ListRegionImages(ctx context.Context, accountID uuid.UUID, regionID string) (map[string]cloud.CloudImage, error)
	ApplyImageDiff(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, diff DiffResult[cloud.CloudImage], syncedAt time.Time) error

	UpsertSingleVM(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, vm cloud.CloudVM, syncedAt time.Time) (uuid.UUID, error)
	SoftDeleteSingleVM(ctx context.Context, accountID uuid.UUID, regionID, externalID string, deletedAt time.Time) error
	CountActiveRegionVMs(ctx context.Context, accountID uuid.UUID, regionID string) (int, error)
}

// PGStore implements Store using PostgreSQL via pgxpool and pgx.Batch.
type PGStore struct {
	pool *pgxpool.Pool
}

// NewPGStore creates a PostgreSQL-backed syncer Store.
func NewPGStore(pool *pgxpool.Pool) *PGStore {
	return &PGStore{pool: pool}
}

func (s *PGStore) ensurePool() error {
	if s == nil || s.pool == nil {
		return errors.New("syncer: database pool is not initialized")
	}
	return nil
}

func (s *PGStore) ListAccounts(ctx context.Context) ([]AccountRecord, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, name, provider, cloud_env, credentials_enc, proxy_url, group_name,
		       sync_interval_minutes, health_status, last_sync_at, last_error, backoff_until
		FROM cloud_accounts
		ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("syncer: list cloud_accounts: %w", err)
	}
	defer rows.Close()

	var out []AccountRecord
	for rows.Next() {
		var rec AccountRecord
		var prov string
		if err := rows.Scan(
			&rec.ID, &rec.Name, &prov, &rec.CloudEnv, &rec.CredentialsEnc, &rec.ProxyURL,
			&rec.GroupName, &rec.SyncIntervalMinutes, &rec.HealthStatus, &rec.LastSyncAt,
			&rec.LastError, &rec.BackoffUntil,
		); err != nil {
			return nil, fmt.Errorf("syncer: scan cloud_account: %w", err)
		}
		rec.Provider = cloud.Provider(prov)
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("syncer: iterate cloud_accounts: %w", err)
	}
	return out, nil
}

func (s *PGStore) GetAccount(ctx context.Context, accountID uuid.UUID) (AccountRecord, bool, error) {
	if err := s.ensurePool(); err != nil {
		return AccountRecord{}, false, err
	}
	var rec AccountRecord
	var prov string
	err := s.pool.QueryRow(ctx, `
		SELECT id, name, provider, cloud_env, credentials_enc, proxy_url, group_name,
		       sync_interval_minutes, health_status, last_sync_at, last_error, backoff_until
		FROM cloud_accounts
		WHERE id = $1
	`, accountID).Scan(
		&rec.ID, &rec.Name, &prov, &rec.CloudEnv, &rec.CredentialsEnc, &rec.ProxyURL,
		&rec.GroupName, &rec.SyncIntervalMinutes, &rec.HealthStatus, &rec.LastSyncAt,
		&rec.LastError, &rec.BackoffUntil,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AccountRecord{}, false, nil
		}
		return AccountRecord{}, false, fmt.Errorf("syncer: get cloud_account: %w", err)
	}
	rec.Provider = cloud.Provider(prov)
	return rec, true, nil
}

func (s *PGStore) ListEnabledRegions(ctx context.Context, accountID uuid.UUID) ([]AccountRegion, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, account_id, region_id, region_name, enabled, last_sync_at, vm_count
		FROM cloud_account_regions
		WHERE account_id = $1 AND enabled = true
		ORDER BY region_id ASC
	`, accountID)
	if err != nil {
		return nil, fmt.Errorf("syncer: list enabled regions: %w", err)
	}
	defer rows.Close()

	var out []AccountRegion
	for rows.Next() {
		var r AccountRegion
		if err := rows.Scan(&r.ID, &r.AccountID, &r.RegionID, &r.RegionName, &r.Enabled, &r.LastSyncAt, &r.VMCount); err != nil {
			return nil, fmt.Errorf("syncer: scan enabled region: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("syncer: iterate enabled regions: %w", err)
	}
	return out, nil
}

func (s *PGStore) UpdateAccountHealth(ctx context.Context, accountID uuid.UUID, upd AccountHealthUpdate) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE cloud_accounts
		SET health_status = $2,
		    last_error = $3,
		    last_sync_at = CASE WHEN $4::boolean THEN $5::timestamptz ELSE last_sync_at END,
		    backoff_until = CASE WHEN $6::boolean THEN $7::timestamptz ELSE backoff_until END,
		    updated_at = NOW()
		WHERE id = $1
	`, accountID, upd.HealthStatus, upd.LastError, upd.UpdateLastSyncAt, upd.LastSyncAt, upd.UpdateBackoffUntil, upd.BackoffUntil)
	if err != nil {
		return fmt.Errorf("syncer: update cloud_account health: %w", err)
	}
	return nil
}

func (s *PGStore) UpdateRegionSyncState(ctx context.Context, accountID uuid.UUID, regionID string, vmCount int, syncedAt time.Time) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE cloud_account_regions
		SET vm_count = $3, last_sync_at = $4
		WHERE account_id = $1 AND region_id = $2
	`, accountID, regionID, vmCount, syncedAt)
	if err != nil {
		return fmt.Errorf("syncer: update region sync state: %w", err)
	}
	return nil
}

func (s *PGStore) CreateSyncTask(ctx context.Context, task SyncTask) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	statsJSON, err := marshalJSONObject(task.Stats)
	if err != nil {
		return fmt.Errorf("syncer: marshal sync task stats: %w", err)
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO sync_tasks (id, parent_id, account_id, region_id, trigger_source, status, stats, error_message, started_at, finished_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8, $9, $10)
	`, task.ID, task.ParentID, task.AccountID, task.RegionID, task.TriggerSource, task.Status, statsJSON, task.ErrorMessage, task.StartedAt, task.FinishedAt)
	if err != nil {
		return fmt.Errorf("syncer: create sync task: %w", err)
	}
	return nil
}

func (s *PGStore) UpdateSyncTask(ctx context.Context, taskID uuid.UUID, status string, stats SyncStats, errMsg string, finishedAt *time.Time) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	statsJSON, err := marshalJSONObject(stats)
	if err != nil {
		return fmt.Errorf("syncer: marshal sync task stats: %w", err)
	}
	_, err = s.pool.Exec(ctx, `
		UPDATE sync_tasks
		SET status = $2, stats = $3::jsonb, error_message = $4, finished_at = $5
		WHERE id = $1
	`, taskID, status, statsJSON, errMsg, finishedAt)
	if err != nil {
		return fmt.Errorf("syncer: update sync task: %w", err)
	}
	return nil
}

func (s *PGStore) GetSyncTask(ctx context.Context, taskID uuid.UUID) (SyncTask, bool, error) {
	if err := s.ensurePool(); err != nil {
		return SyncTask{}, false, err
	}
	var task SyncTask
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
			return SyncTask{}, false, nil
		}
		return SyncTask{}, false, fmt.Errorf("syncer: get sync task: %w", err)
	}
	if len(statsRaw) > 0 {
		if err := json.Unmarshal(statsRaw, &task.Stats); err != nil {
			return SyncTask{}, false, fmt.Errorf("syncer: unmarshal sync task stats: %w", err)
		}
	}
	return task, true, nil
}

func (s *PGStore) UpdateVMOperation(ctx context.Context, opID uuid.UUID, vmInstanceID *uuid.UUID, status string, errMsg string, finishedAt *time.Time) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE vm_operations
		SET vm_instance_id = COALESCE($2, vm_instance_id),
		    status = $3,
		    error_message = $4,
		    finished_at = $5
		WHERE id = $1
	`, opID, vmInstanceID, status, errMsg, finishedAt)
	if err != nil {
		return fmt.Errorf("syncer: update vm operation: %w", err)
	}
	return nil
}

func (s *PGStore) GetVMInstanceID(ctx context.Context, accountID uuid.UUID, regionID, externalID string) (*uuid.UUID, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	var id uuid.UUID
	err := s.pool.QueryRow(ctx, `
		SELECT id FROM vm_instances
		WHERE account_id = $1 AND region_id = $2 AND external_id = $3 AND deleted_at IS NULL
	`, accountID, regionID, externalID).Scan(&id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("syncer: get vm instance id: %w", err)
	}
	return &id, nil
}

func (s *PGStore) SaveZones(ctx context.Context, provider cloud.Provider, cloudEnv, regionID string, zones []cloud.CloudZone, now time.Time) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	payload, err := marshalJSONArray(zones)
	if err != nil {
		return fmt.Errorf("syncer: marshal zones: %w", err)
	}
	expiresAt := now.Add(24 * time.Hour)
	_, err = s.pool.Exec(ctx, `
		INSERT INTO metadata_cache (provider, cloud_env, region_id, kind, filter_key, payload, expires_at, updated_at)
		VALUES ($1, $2, $3, 'zones', '', $4::jsonb, $5, $6)
		ON CONFLICT (provider, cloud_env, region_id, kind, filter_key)
		DO UPDATE SET payload = EXCLUDED.payload, expires_at = EXCLUDED.expires_at, updated_at = EXCLUDED.updated_at
	`, string(provider), cloudEnv, regionID, payload, expiresAt, now)
	if err != nil {
		return fmt.Errorf("syncer: cache zones: %w", err)
	}
	return nil
}

// applyDiffBatch runs all creates, updates, and soft-deletes for one resource table
// inside a single PostgreSQL transaction using pgx.Batch.
func applyDiffBatch[T any](
	ctx context.Context,
	pool *pgxpool.Pool,
	accountID uuid.UUID,
	regionID string,
	table string,
	diff DiffResult[T],
	syncedAt time.Time,
	queueUpsert func(b *pgx.Batch, item T) error,
	extIDFn func(T) string,
) error {
	totalOps := len(diff.ToCreate) + len(diff.ToUpdate) + len(diff.ToSoftDelete)
	if totalOps == 0 {
		return nil
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("syncer: begin %s batch tx: %w", table, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	batch := &pgx.Batch{}
	for _, item := range diff.ToCreate {
		if err := queueUpsert(batch, item); err != nil {
			return fmt.Errorf("syncer: encode %s create: %w", table, err)
		}
	}
	for _, item := range diff.ToUpdate {
		if err := queueUpsert(batch, item); err != nil {
			return fmt.Errorf("syncer: encode %s update: %w", table, err)
		}
	}
	softDeleteSQL := fmt.Sprintf(`
		UPDATE %s
		SET deleted_at = NOW(), synced_at = $4
		WHERE account_id = $1 AND region_id = $2 AND external_id = $3 AND deleted_at IS NULL
	`, table)
	for _, item := range diff.ToSoftDelete {
		batch.Queue(softDeleteSQL, accountID, regionID, extIDFn(item), syncedAt)
	}

	br := tx.SendBatch(ctx, batch)
	for i := 0; i < batch.Len(); i++ {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return fmt.Errorf("syncer: execute %s batch op %d: %w", table, i, err)
		}
	}
	if err := br.Close(); err != nil {
		return fmt.Errorf("syncer: close %s batch: %w", table, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("syncer: commit %s batch: %w", table, err)
	}
	return nil
}

func (s *PGStore) ListRegionVPCs(ctx context.Context, accountID uuid.UUID, regionID string) (map[string]cloud.CloudVpc, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT region_id, zone_id, external_id, name, status, tags, metadata, cidr_block, is_default
		FROM vpcs
		WHERE account_id = $1 AND region_id = $2 AND deleted_at IS NULL
	`, accountID, regionID)
	if err != nil {
		return nil, fmt.Errorf("syncer: list region vpcs: %w", err)
	}
	defer rows.Close()

	out := make(map[string]cloud.CloudVpc)
	for rows.Next() {
		var v cloud.CloudVpc
		var tagsRaw, metaRaw []byte
		if err := rows.Scan(&v.RegionID, &v.ZoneID, &v.ExternalID, &v.Name, &v.Status, &tagsRaw, &metaRaw, &v.CidrBlock, &v.IsDefault); err != nil {
			return nil, fmt.Errorf("syncer: scan vpc: %w", err)
		}
		v.Tags = unmarshalStringMap(tagsRaw)
		v.Metadata = unmarshalAnyMap(metaRaw)
		out[v.ExternalID] = v
	}
	return out, rows.Err()
}

func (s *PGStore) ApplyVPCDiff(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, diff DiffResult[cloud.CloudVpc], syncedAt time.Time) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	return applyDiffBatch(ctx, s.pool, accountID, regionID, "vpcs", diff, syncedAt, func(b *pgx.Batch, v cloud.CloudVpc) error {
		tagsJSON, err := marshalJSONObject(v.Tags)
		if err != nil {
			return err
		}
		metaJSON, err := marshalJSONObject(v.Metadata)
		if err != nil {
			return err
		}
		b.Queue(`
			INSERT INTO vpcs (account_id, provider, region_id, zone_id, external_id, name, status, tags, metadata, synced_at, deleted_at, cidr_block, is_default)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9::jsonb, $10, NULL, $11, $12)
			ON CONFLICT (account_id, region_id, external_id) DO UPDATE SET
				zone_id = EXCLUDED.zone_id,
				name = EXCLUDED.name,
				status = EXCLUDED.status,
				tags = EXCLUDED.tags,
				metadata = EXCLUDED.metadata,
				synced_at = EXCLUDED.synced_at,
				deleted_at = NULL,
				cidr_block = EXCLUDED.cidr_block,
				is_default = EXCLUDED.is_default
		`, accountID, string(provider), regionID, v.ZoneID, v.ExternalID, v.Name, v.Status, tagsJSON, metaJSON, syncedAt, v.CidrBlock, v.IsDefault)
		return nil
	}, func(v cloud.CloudVpc) string { return v.ExternalID })
}

func (s *PGStore) ListRegionSubnets(ctx context.Context, accountID uuid.UUID, regionID string) (map[string]cloud.CloudSubnet, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT region_id, zone_id, external_id, name, status, tags, metadata, vpc_external_id, cidr_block, available_ip_count, is_default
		FROM subnets
		WHERE account_id = $1 AND region_id = $2 AND deleted_at IS NULL
	`, accountID, regionID)
	if err != nil {
		return nil, fmt.Errorf("syncer: list region subnets: %w", err)
	}
	defer rows.Close()

	out := make(map[string]cloud.CloudSubnet)
	for rows.Next() {
		var sub cloud.CloudSubnet
		var tagsRaw, metaRaw []byte
		if err := rows.Scan(&sub.RegionID, &sub.ZoneID, &sub.ExternalID, &sub.Name, &sub.Status, &tagsRaw, &metaRaw, &sub.VpcExternalID, &sub.CidrBlock, &sub.AvailableIPCount, &sub.IsDefault); err != nil {
			return nil, fmt.Errorf("syncer: scan subnet: %w", err)
		}
		sub.Tags = unmarshalStringMap(tagsRaw)
		sub.Metadata = unmarshalAnyMap(metaRaw)
		out[sub.ExternalID] = sub
	}
	return out, rows.Err()
}

func (s *PGStore) ApplySubnetDiff(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, diff DiffResult[cloud.CloudSubnet], syncedAt time.Time) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	return applyDiffBatch(ctx, s.pool, accountID, regionID, "subnets", diff, syncedAt, func(b *pgx.Batch, sub cloud.CloudSubnet) error {
		tagsJSON, err := marshalJSONObject(sub.Tags)
		if err != nil {
			return err
		}
		metaJSON, err := marshalJSONObject(sub.Metadata)
		if err != nil {
			return err
		}
		b.Queue(`
			INSERT INTO subnets (account_id, provider, region_id, zone_id, external_id, name, status, tags, metadata, synced_at, deleted_at, vpc_external_id, cidr_block, available_ip_count, is_default)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9::jsonb, $10, NULL, $11, $12, $13, $14)
			ON CONFLICT (account_id, region_id, external_id) DO UPDATE SET
				zone_id = EXCLUDED.zone_id,
				name = EXCLUDED.name,
				status = EXCLUDED.status,
				tags = EXCLUDED.tags,
				metadata = EXCLUDED.metadata,
				synced_at = EXCLUDED.synced_at,
				deleted_at = NULL,
				vpc_external_id = EXCLUDED.vpc_external_id,
				cidr_block = EXCLUDED.cidr_block,
				available_ip_count = EXCLUDED.available_ip_count,
				is_default = EXCLUDED.is_default
		`, accountID, string(provider), regionID, sub.ZoneID, sub.ExternalID, sub.Name, sub.Status, tagsJSON, metaJSON, syncedAt, sub.VpcExternalID, sub.CidrBlock, sub.AvailableIPCount, sub.IsDefault)
		return nil
	}, func(sub cloud.CloudSubnet) string { return sub.ExternalID })
}

func (s *PGStore) ListRegionEIPs(ctx context.Context, accountID uuid.UUID, regionID string) (map[string]cloud.CloudEip, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT region_id, zone_id, external_id, name, status, tags, metadata, ip_address, bandwidth_mbps, billing_type, bind_status, vm_external_id
		FROM eips
		WHERE account_id = $1 AND region_id = $2 AND deleted_at IS NULL
	`, accountID, regionID)
	if err != nil {
		return nil, fmt.Errorf("syncer: list region eips: %w", err)
	}
	defer rows.Close()

	out := make(map[string]cloud.CloudEip)
	for rows.Next() {
		var e cloud.CloudEip
		var tagsRaw, metaRaw []byte
		if err := rows.Scan(&e.RegionID, &e.ZoneID, &e.ExternalID, &e.Name, &e.Status, &tagsRaw, &metaRaw, &e.IPAddress, &e.BandwidthMbps, &e.BillingType, &e.BindStatus, &e.VMExternalID); err != nil {
			return nil, fmt.Errorf("syncer: scan eip: %w", err)
		}
		e.Tags = unmarshalStringMap(tagsRaw)
		e.Metadata = unmarshalAnyMap(metaRaw)
		out[e.ExternalID] = e
	}
	return out, rows.Err()
}

func (s *PGStore) ApplyEIPDiff(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, diff DiffResult[cloud.CloudEip], syncedAt time.Time) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	return applyDiffBatch(ctx, s.pool, accountID, regionID, "eips", diff, syncedAt, func(b *pgx.Batch, e cloud.CloudEip) error {
		tagsJSON, err := marshalJSONObject(e.Tags)
		if err != nil {
			return err
		}
		metaJSON, err := marshalJSONObject(e.Metadata)
		if err != nil {
			return err
		}
		b.Queue(`
			INSERT INTO eips (account_id, provider, region_id, zone_id, external_id, name, status, tags, metadata, synced_at, deleted_at, ip_address, bandwidth_mbps, billing_type, bind_status, vm_external_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9::jsonb, $10, NULL, $11, $12, $13, $14, $15)
			ON CONFLICT (account_id, region_id, external_id) DO UPDATE SET
				zone_id = EXCLUDED.zone_id,
				name = EXCLUDED.name,
				status = EXCLUDED.status,
				tags = EXCLUDED.tags,
				metadata = EXCLUDED.metadata,
				synced_at = EXCLUDED.synced_at,
				deleted_at = NULL,
				ip_address = EXCLUDED.ip_address,
				bandwidth_mbps = EXCLUDED.bandwidth_mbps,
				billing_type = EXCLUDED.billing_type,
				bind_status = EXCLUDED.bind_status,
				vm_external_id = EXCLUDED.vm_external_id
		`, accountID, string(provider), regionID, e.ZoneID, e.ExternalID, e.Name, e.Status, tagsJSON, metaJSON, syncedAt, e.IPAddress, e.BandwidthMbps, e.BillingType, e.BindStatus, e.VMExternalID)
		return nil
	}, func(e cloud.CloudEip) string { return e.ExternalID })
}

func (s *PGStore) ListRegionSecurityGroups(ctx context.Context, accountID uuid.UUID, regionID string) (map[string]cloud.CloudSecGroup, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT region_id, zone_id, external_id, name, status, tags, metadata, vpc_external_id, description, rules
		FROM security_groups
		WHERE account_id = $1 AND region_id = $2 AND deleted_at IS NULL
	`, accountID, regionID)
	if err != nil {
		return nil, fmt.Errorf("syncer: list region security_groups: %w", err)
	}
	defer rows.Close()

	out := make(map[string]cloud.CloudSecGroup)
	for rows.Next() {
		var sg cloud.CloudSecGroup
		var tagsRaw, metaRaw, rulesRaw []byte
		if err := rows.Scan(&sg.RegionID, &sg.ZoneID, &sg.ExternalID, &sg.Name, &sg.Status, &tagsRaw, &metaRaw, &sg.VpcExternalID, &sg.Description, &rulesRaw); err != nil {
			return nil, fmt.Errorf("syncer: scan security_group: %w", err)
		}
		sg.Tags = unmarshalStringMap(tagsRaw)
		sg.Metadata = unmarshalAnyMap(metaRaw)
		sg.Rules = unmarshalSecRules(rulesRaw)
		out[sg.ExternalID] = sg
	}
	return out, rows.Err()
}

func (s *PGStore) ApplySecurityGroupDiff(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, diff DiffResult[cloud.CloudSecGroup], syncedAt time.Time) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	return applyDiffBatch(ctx, s.pool, accountID, regionID, "security_groups", diff, syncedAt, func(b *pgx.Batch, sg cloud.CloudSecGroup) error {
		tagsJSON, err := marshalJSONObject(sg.Tags)
		if err != nil {
			return err
		}
		metaJSON, err := marshalJSONObject(sg.Metadata)
		if err != nil {
			return err
		}
		rulesJSON, err := marshalJSONArray(sg.Rules)
		if err != nil {
			return err
		}
		b.Queue(`
			INSERT INTO security_groups (account_id, provider, region_id, zone_id, external_id, name, status, tags, metadata, synced_at, deleted_at, vpc_external_id, description, rules)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9::jsonb, $10, NULL, $11, $12, $13::jsonb)
			ON CONFLICT (account_id, region_id, external_id) DO UPDATE SET
				zone_id = EXCLUDED.zone_id,
				name = EXCLUDED.name,
				status = EXCLUDED.status,
				tags = EXCLUDED.tags,
				metadata = EXCLUDED.metadata,
				synced_at = EXCLUDED.synced_at,
				deleted_at = NULL,
				vpc_external_id = EXCLUDED.vpc_external_id,
				description = EXCLUDED.description,
				rules = EXCLUDED.rules
		`, accountID, string(provider), regionID, sg.ZoneID, sg.ExternalID, sg.Name, sg.Status, tagsJSON, metaJSON, syncedAt, sg.VpcExternalID, sg.Description, rulesJSON)
		return nil
	}, func(sg cloud.CloudSecGroup) string { return sg.ExternalID })
}

func (s *PGStore) ListRegionDisks(ctx context.Context, accountID uuid.UUID, regionID string) (map[string]cloud.CloudDisk, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT region_id, zone_id, external_id, name, status, tags, metadata, disk_type, size_gb, is_system, attach_status, vm_external_id, delete_with_instance, iops, throughput_mbps
		FROM disks
		WHERE account_id = $1 AND region_id = $2 AND deleted_at IS NULL
	`, accountID, regionID)
	if err != nil {
		return nil, fmt.Errorf("syncer: list region disks: %w", err)
	}
	defer rows.Close()

	out := make(map[string]cloud.CloudDisk)
	for rows.Next() {
		var d cloud.CloudDisk
		var tagsRaw, metaRaw []byte
		if err := rows.Scan(&d.RegionID, &d.ZoneID, &d.ExternalID, &d.Name, &d.Status, &tagsRaw, &metaRaw, &d.DiskType, &d.SizeGB, &d.IsSystem, &d.AttachStatus, &d.VMExternalID, &d.DeleteWithInstance, &d.IOPS, &d.ThroughputMbps); err != nil {
			return nil, fmt.Errorf("syncer: scan disk: %w", err)
		}
		d.Tags = unmarshalStringMap(tagsRaw)
		d.Metadata = unmarshalAnyMap(metaRaw)
		out[d.ExternalID] = d
	}
	return out, rows.Err()
}

func (s *PGStore) ApplyDiskDiff(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, diff DiffResult[cloud.CloudDisk], syncedAt time.Time) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	return applyDiffBatch(ctx, s.pool, accountID, regionID, "disks", diff, syncedAt, func(b *pgx.Batch, d cloud.CloudDisk) error {
		tagsJSON, err := marshalJSONObject(d.Tags)
		if err != nil {
			return err
		}
		metaJSON, err := marshalJSONObject(d.Metadata)
		if err != nil {
			return err
		}
		b.Queue(`
			INSERT INTO disks (account_id, provider, region_id, zone_id, external_id, name, status, tags, metadata, synced_at, deleted_at, disk_type, size_gb, is_system, attach_status, vm_external_id, delete_with_instance, iops, throughput_mbps)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9::jsonb, $10, NULL, $11, $12, $13, $14, $15, $16, $17, $18)
			ON CONFLICT (account_id, region_id, external_id) DO UPDATE SET
				zone_id = EXCLUDED.zone_id,
				name = EXCLUDED.name,
				status = EXCLUDED.status,
				tags = EXCLUDED.tags,
				metadata = EXCLUDED.metadata,
				synced_at = EXCLUDED.synced_at,
				deleted_at = NULL,
				disk_type = EXCLUDED.disk_type,
				size_gb = EXCLUDED.size_gb,
				is_system = EXCLUDED.is_system,
				attach_status = EXCLUDED.attach_status,
				vm_external_id = EXCLUDED.vm_external_id,
				delete_with_instance = EXCLUDED.delete_with_instance,
				iops = EXCLUDED.iops,
				throughput_mbps = EXCLUDED.throughput_mbps
		`, accountID, string(provider), regionID, d.ZoneID, d.ExternalID, d.Name, d.Status, tagsJSON, metaJSON, syncedAt, d.DiskType, d.SizeGB, d.IsSystem, d.AttachStatus, d.VMExternalID, d.DeleteWithInstance, d.IOPS, d.ThroughputMbps)
		return nil
	}, func(d cloud.CloudDisk) string { return d.ExternalID })
}

func (s *PGStore) ListRegionVMs(ctx context.Context, accountID uuid.UUID, regionID string) (map[string]cloud.CloudVM, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT region_id, zone_id, external_id, name, status, tags, metadata,
		       instance_type, vcpu, memory_mb, os_type, os_name, image_id,
		       vpc_external_id, subnet_external_id, private_ips, public_ips,
		       eip_external_id, security_group_ids, billing_type, power_state, launched_at
		FROM vm_instances
		WHERE account_id = $1 AND region_id = $2 AND deleted_at IS NULL
	`, accountID, regionID)
	if err != nil {
		return nil, fmt.Errorf("syncer: list region vms: %w", err)
	}
	defer rows.Close()

	out := make(map[string]cloud.CloudVM)
	for rows.Next() {
		var vm cloud.CloudVM
		var tagsRaw, metaRaw, privRaw, pubRaw, sgRaw []byte
		if err := rows.Scan(
			&vm.RegionID, &vm.ZoneID, &vm.ExternalID, &vm.Name, &vm.Status, &tagsRaw, &metaRaw,
			&vm.InstanceType, &vm.VCPU, &vm.MemoryMB, &vm.OSType, &vm.OSName, &vm.ImageID,
			&vm.VpcExternalID, &vm.SubnetExternalID, &privRaw, &pubRaw,
			&vm.EipExternalID, &sgRaw, &vm.BillingType, &vm.PowerState, &vm.LaunchedAt,
		); err != nil {
			return nil, fmt.Errorf("syncer: scan vm: %w", err)
		}
		vm.Tags = unmarshalStringMap(tagsRaw)
		vm.Metadata = unmarshalAnyMap(metaRaw)
		vm.RawPrivateIPs = unmarshalStringSlice(privRaw)
		vm.RawPublicIPs = unmarshalStringSlice(pubRaw)
		vm.RawSecGroupIDs = unmarshalStringSlice(sgRaw)
		out[vm.ExternalID] = vm
	}
	return out, rows.Err()
}

func (s *PGStore) ApplyVMDiff(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, diff DiffResult[cloud.CloudVM], syncedAt time.Time) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	return applyDiffBatch(ctx, s.pool, accountID, regionID, "vm_instances", diff, syncedAt, func(b *pgx.Batch, vm cloud.CloudVM) error {
		tagsJSON, err := marshalJSONObject(vm.Tags)
		if err != nil {
			return err
		}
		metaJSON, err := marshalJSONObject(vm.Metadata)
		if err != nil {
			return err
		}
		privJSON, err := marshalJSONArray(vm.RawPrivateIPs)
		if err != nil {
			return err
		}
		pubJSON, err := marshalJSONArray(vm.RawPublicIPs)
		if err != nil {
			return err
		}
		sgJSON, err := marshalJSONArray(vm.RawSecGroupIDs)
		if err != nil {
			return err
		}
		b.Queue(`
			INSERT INTO vm_instances (
				account_id, provider, region_id, zone_id, external_id, name, status, tags, metadata, synced_at, deleted_at,
				instance_type, vcpu, memory_mb, os_type, os_name, image_id,
				vpc_external_id, subnet_external_id, private_ips, public_ips, eip_external_id, security_group_ids,
				billing_type, power_state, launched_at
			)
			VALUES (
				$1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9::jsonb, $10, NULL,
				$11, $12, $13, $14, $15, $16,
				$17, $18, $19::jsonb, $20::jsonb, $21, $22::jsonb,
				$23, $24, $25
			)
			ON CONFLICT (account_id, region_id, external_id) DO UPDATE SET
				zone_id = EXCLUDED.zone_id,
				name = EXCLUDED.name,
				status = EXCLUDED.status,
				tags = EXCLUDED.tags,
				metadata = EXCLUDED.metadata,
				synced_at = EXCLUDED.synced_at,
				deleted_at = NULL,
				instance_type = EXCLUDED.instance_type,
				vcpu = EXCLUDED.vcpu,
				memory_mb = EXCLUDED.memory_mb,
				os_type = EXCLUDED.os_type,
				os_name = EXCLUDED.os_name,
				image_id = EXCLUDED.image_id,
				vpc_external_id = EXCLUDED.vpc_external_id,
				subnet_external_id = EXCLUDED.subnet_external_id,
				private_ips = EXCLUDED.private_ips,
				public_ips = EXCLUDED.public_ips,
				eip_external_id = EXCLUDED.eip_external_id,
				security_group_ids = EXCLUDED.security_group_ids,
				billing_type = EXCLUDED.billing_type,
				power_state = EXCLUDED.power_state,
				launched_at = EXCLUDED.launched_at
		`,
			accountID, string(provider), regionID, vm.ZoneID, vm.ExternalID, vm.Name, vm.Status, tagsJSON, metaJSON, syncedAt,
			vm.InstanceType, vm.VCPU, vm.MemoryMB, vm.OSType, vm.OSName, vm.ImageID,
			vm.VpcExternalID, vm.SubnetExternalID, privJSON, pubJSON, vm.EipExternalID, sgJSON,
			vm.BillingType, vm.PowerState, vm.LaunchedAt,
		)
		return nil
	}, func(vm cloud.CloudVM) string { return vm.ExternalID })
}

func (s *PGStore) ListRegionSnapshots(ctx context.Context, accountID uuid.UUID, regionID string) (map[string]cloud.CloudSnapshot, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT region_id, zone_id, external_id, name, status, tags, metadata, disk_external_id, size_gb, created_at_cloud
		FROM snapshots
		WHERE account_id = $1 AND region_id = $2 AND deleted_at IS NULL
	`, accountID, regionID)
	if err != nil {
		return nil, fmt.Errorf("syncer: list region snapshots: %w", err)
	}
	defer rows.Close()

	out := make(map[string]cloud.CloudSnapshot)
	for rows.Next() {
		var sn cloud.CloudSnapshot
		var tagsRaw, metaRaw []byte
		if err := rows.Scan(&sn.RegionID, &sn.ZoneID, &sn.ExternalID, &sn.Name, &sn.Status, &tagsRaw, &metaRaw, &sn.DiskExternalID, &sn.SizeGB, &sn.CreatedAtCloud); err != nil {
			return nil, fmt.Errorf("syncer: scan snapshot: %w", err)
		}
		sn.Tags = unmarshalStringMap(tagsRaw)
		sn.Metadata = unmarshalAnyMap(metaRaw)
		out[sn.ExternalID] = sn
	}
	return out, rows.Err()
}

func (s *PGStore) ApplySnapshotDiff(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, diff DiffResult[cloud.CloudSnapshot], syncedAt time.Time) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	return applyDiffBatch(ctx, s.pool, accountID, regionID, "snapshots", diff, syncedAt, func(b *pgx.Batch, sn cloud.CloudSnapshot) error {
		tagsJSON, err := marshalJSONObject(sn.Tags)
		if err != nil {
			return err
		}
		metaJSON, err := marshalJSONObject(sn.Metadata)
		if err != nil {
			return err
		}
		b.Queue(`
			INSERT INTO snapshots (account_id, provider, region_id, zone_id, external_id, name, status, tags, metadata, synced_at, deleted_at, disk_external_id, size_gb, created_at_cloud)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9::jsonb, $10, NULL, $11, $12, $13)
			ON CONFLICT (account_id, region_id, external_id) DO UPDATE SET
				zone_id = EXCLUDED.zone_id,
				name = EXCLUDED.name,
				status = EXCLUDED.status,
				tags = EXCLUDED.tags,
				metadata = EXCLUDED.metadata,
				synced_at = EXCLUDED.synced_at,
				deleted_at = NULL,
				disk_external_id = EXCLUDED.disk_external_id,
				size_gb = EXCLUDED.size_gb,
				created_at_cloud = EXCLUDED.created_at_cloud
		`, accountID, string(provider), regionID, sn.ZoneID, sn.ExternalID, sn.Name, sn.Status, tagsJSON, metaJSON, syncedAt, sn.DiskExternalID, sn.SizeGB, sn.CreatedAtCloud)
		return nil
	}, func(sn cloud.CloudSnapshot) string { return sn.ExternalID })
}

func (s *PGStore) ListRegionImages(ctx context.Context, accountID uuid.UUID, regionID string) (map[string]cloud.CloudImage, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT region_id, zone_id, external_id, name, status, tags, metadata, os_type, os_arch, size_gb, owner_type
		FROM images
		WHERE account_id = $1 AND region_id = $2 AND deleted_at IS NULL
	`, accountID, regionID)
	if err != nil {
		return nil, fmt.Errorf("syncer: list region images: %w", err)
	}
	defer rows.Close()

	out := make(map[string]cloud.CloudImage)
	for rows.Next() {
		var img cloud.CloudImage
		var tagsRaw, metaRaw []byte
		if err := rows.Scan(&img.RegionID, &img.ZoneID, &img.ExternalID, &img.Name, &img.Status, &tagsRaw, &metaRaw, &img.OSType, &img.OSArch, &img.SizeGB, &img.OwnerType); err != nil {
			return nil, fmt.Errorf("syncer: scan image: %w", err)
		}
		img.Tags = unmarshalStringMap(tagsRaw)
		img.Metadata = unmarshalAnyMap(metaRaw)
		out[img.ExternalID] = img
	}
	return out, rows.Err()
}

func (s *PGStore) ApplyImageDiff(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, diff DiffResult[cloud.CloudImage], syncedAt time.Time) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	return applyDiffBatch(ctx, s.pool, accountID, regionID, "images", diff, syncedAt, func(b *pgx.Batch, img cloud.CloudImage) error {
		tagsJSON, err := marshalJSONObject(img.Tags)
		if err != nil {
			return err
		}
		metaJSON, err := marshalJSONObject(img.Metadata)
		if err != nil {
			return err
		}
		b.Queue(`
			INSERT INTO images (account_id, provider, region_id, zone_id, external_id, name, status, tags, metadata, synced_at, deleted_at, os_type, os_arch, size_gb, owner_type)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9::jsonb, $10, NULL, $11, $12, $13, $14)
			ON CONFLICT (account_id, region_id, external_id) DO UPDATE SET
				zone_id = EXCLUDED.zone_id,
				name = EXCLUDED.name,
				status = EXCLUDED.status,
				tags = EXCLUDED.tags,
				metadata = EXCLUDED.metadata,
				synced_at = EXCLUDED.synced_at,
				deleted_at = NULL,
				os_type = EXCLUDED.os_type,
				os_arch = EXCLUDED.os_arch,
				size_gb = EXCLUDED.size_gb,
				owner_type = EXCLUDED.owner_type
		`, accountID, string(provider), regionID, img.ZoneID, img.ExternalID, img.Name, img.Status, tagsJSON, metaJSON, syncedAt, img.OSType, img.OSArch, img.SizeGB, img.OwnerType)
		return nil
	}, func(img cloud.CloudImage) string { return img.ExternalID })
}

func (s *PGStore) UpsertSingleVM(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, vm cloud.CloudVM, syncedAt time.Time) (uuid.UUID, error) {
	if err := s.ensurePool(); err != nil {
		return uuid.Nil, err
	}
	eipExternalID := vm.EipExternalID
	if eipExternalID == "" {
		if len(vm.RawPublicIPs) > 0 {
			var found string
			_ = s.pool.QueryRow(ctx, `
				SELECT external_id FROM eips
				WHERE account_id = $1 AND region_id = $2 AND deleted_at IS NULL AND ip_address = ANY($3)
				LIMIT 1
			`, accountID, regionID, vm.RawPublicIPs).Scan(&found)
			eipExternalID = found
		}
		if eipExternalID == "" {
			var found string
			_ = s.pool.QueryRow(ctx, `
				SELECT external_id FROM eips
				WHERE account_id = $1 AND region_id = $2 AND deleted_at IS NULL AND vm_external_id = $3
				LIMIT 1
			`, accountID, regionID, vm.ExternalID).Scan(&found)
			eipExternalID = found
		}
	}

	tagsJSON, err := marshalJSONObject(vm.Tags)
	if err != nil {
		return uuid.Nil, err
	}
	metaJSON, err := marshalJSONObject(vm.Metadata)
	if err != nil {
		return uuid.Nil, err
	}
	privJSON, err := marshalJSONArray(vm.RawPrivateIPs)
	if err != nil {
		return uuid.Nil, err
	}
	pubJSON, err := marshalJSONArray(vm.RawPublicIPs)
	if err != nil {
		return uuid.Nil, err
	}
	sgJSON, err := marshalJSONArray(vm.RawSecGroupIDs)
	if err != nil {
		return uuid.Nil, err
	}

	var id uuid.UUID
	err = s.pool.QueryRow(ctx, `
		INSERT INTO vm_instances (
			account_id, provider, region_id, zone_id, external_id, name, status, tags, metadata, synced_at, deleted_at,
			instance_type, vcpu, memory_mb, os_type, os_name, image_id,
			vpc_external_id, subnet_external_id, private_ips, public_ips, eip_external_id, security_group_ids,
			billing_type, power_state, launched_at
		)
		VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9::jsonb, $10, NULL,
			$11, $12, $13, $14, $15, $16,
			$17, $18, $19::jsonb, $20::jsonb, $21, $22::jsonb,
			$23, $24, $25
		)
		ON CONFLICT (account_id, region_id, external_id) DO UPDATE SET
			zone_id = EXCLUDED.zone_id,
			name = EXCLUDED.name,
			status = EXCLUDED.status,
			tags = EXCLUDED.tags,
			metadata = EXCLUDED.metadata,
			synced_at = EXCLUDED.synced_at,
			deleted_at = NULL,
			instance_type = EXCLUDED.instance_type,
			vcpu = EXCLUDED.vcpu,
			memory_mb = EXCLUDED.memory_mb,
			os_type = EXCLUDED.os_type,
			os_name = EXCLUDED.os_name,
			image_id = EXCLUDED.image_id,
			vpc_external_id = EXCLUDED.vpc_external_id,
			subnet_external_id = EXCLUDED.subnet_external_id,
			private_ips = EXCLUDED.private_ips,
			public_ips = EXCLUDED.public_ips,
			eip_external_id = EXCLUDED.eip_external_id,
			security_group_ids = EXCLUDED.security_group_ids,
			billing_type = EXCLUDED.billing_type,
			power_state = EXCLUDED.power_state,
			launched_at = EXCLUDED.launched_at
		RETURNING id
	`,
		accountID, string(provider), regionID, vm.ZoneID, vm.ExternalID, vm.Name, vm.Status, tagsJSON, metaJSON, syncedAt,
		vm.InstanceType, vm.VCPU, vm.MemoryMB, vm.OSType, vm.OSName, vm.ImageID,
		vm.VpcExternalID, vm.SubnetExternalID, privJSON, pubJSON, eipExternalID, sgJSON,
		vm.BillingType, vm.PowerState, vm.LaunchedAt,
	).Scan(&id)
	if err != nil {
		return uuid.Nil, fmt.Errorf("syncer: upsert single vm: %w", err)
	}
	return id, nil
}

func (s *PGStore) SoftDeleteSingleVM(ctx context.Context, accountID uuid.UUID, regionID, externalID string, deletedAt time.Time) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("syncer: begin soft delete vm tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
		UPDATE vm_instances
		SET deleted_at = $4, synced_at = $4
		WHERE account_id = $1 AND region_id = $2 AND external_id = $3 AND deleted_at IS NULL
	`, accountID, regionID, externalID, deletedAt); err != nil {
		return fmt.Errorf("syncer: soft delete vm: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE disks
		SET vm_external_id = '', attach_status = 'available', synced_at = $4
		WHERE account_id = $1 AND region_id = $2 AND vm_external_id = $3 AND deleted_at IS NULL
	`, accountID, regionID, externalID, deletedAt); err != nil {
		return fmt.Errorf("syncer: clear disks on soft delete vm: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE eips
		SET vm_external_id = '', bind_status = 'unbound', synced_at = $4
		WHERE account_id = $1 AND region_id = $2 AND vm_external_id = $3 AND deleted_at IS NULL
	`, accountID, regionID, externalID, deletedAt); err != nil {
		return fmt.Errorf("syncer: clear eips on soft delete vm: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("syncer: commit soft delete vm tx: %w", err)
	}
	return nil
}

func (s *PGStore) CountActiveRegionVMs(ctx context.Context, accountID uuid.UUID, regionID string) (int, error) {
	if err := s.ensurePool(); err != nil {
		return 0, err
	}
	var cnt int
	if err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM vm_instances
		WHERE account_id = $1 AND region_id = $2 AND deleted_at IS NULL
	`, accountID, regionID).Scan(&cnt); err != nil {
		return 0, fmt.Errorf("syncer: count active region vms: %w", err)
	}
	return cnt, nil
}

func marshalJSONObject(v any) ([]byte, error) {
	if v == nil {
		return []byte("{}"), nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if len(b) == 0 || string(b) == "null" {
		return []byte("{}"), nil
	}
	return b, nil
}

func marshalJSONArray(v any) ([]byte, error) {
	if v == nil {
		return []byte("[]"), nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if len(b) == 0 || string(b) == "null" {
		return []byte("[]"), nil
	}
	return b, nil
}

func unmarshalStringMap(raw []byte) map[string]string {
	if len(raw) == 0 || string(raw) == "null" || string(raw) == "{}" {
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	if len(m) == 0 {
		return nil
	}
	return m
}

func unmarshalAnyMap(raw []byte) map[string]any {
	if len(raw) == 0 || string(raw) == "null" || string(raw) == "{}" {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	if len(m) == 0 {
		return nil
	}
	return m
}

func unmarshalStringSlice(raw []byte) []string {
	if len(raw) == 0 || string(raw) == "null" || string(raw) == "[]" {
		return nil
	}
	var s []string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil
	}
	if len(s) == 0 {
		return nil
	}
	return s
}

func unmarshalSecRules(raw []byte) []cloud.SecurityGroupRule {
	if len(raw) == 0 || string(raw) == "null" || string(raw) == "[]" {
		return nil
	}
	var s []cloud.SecurityGroupRule
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil
	}
	if len(s) == 0 {
		return nil
	}
	return s
}
