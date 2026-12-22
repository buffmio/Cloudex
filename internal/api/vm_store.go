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
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oswald/cloudex/internal/audit"
	"github.com/oswald/cloudex/internal/cloud"
	"github.com/oswald/cloudex/internal/syncer"
)

var (
	// ErrVMNotFound indicates the requested VM instance does not exist or is soft-deleted.
	ErrVMNotFound = errors.New("api: vm not found")
	// ErrOperationNotFound indicates the requested VM operation record does not exist.
	ErrOperationNotFound = errors.New("api: vm operation not found")
	// ErrSSHCredentialNotFound indicates the requested SSH credential does not exist.
	ErrSSHCredentialNotFound = errors.New("api: ssh credential not found")
)

// VMListFilter defines multi-dimensional filters and pagination for listing VMs.
type VMListFilter struct {
	AllAccounts bool
	AccountIDs  []uuid.UUID
	Provider    cloud.Provider
	AccountID   *uuid.UUID
	RegionID    string
	Status      string
	GroupName   string
	TagKey      string
	TagValue    string
	Q           string
	Page        int
	PageSize    int
}

// VMRecord represents a row in vm_instances joined with cloud_accounts metadata.
type VMRecord struct {
	ID               uuid.UUID
	AccountID        uuid.UUID
	AccountName      string
	GroupName        string
	Provider         cloud.Provider
	RegionID         string
	ZoneID           string
	ExternalID       string
	Name             string
	Status           string
	Tags             map[string]string
	Metadata         map[string]any
	SyncedAt         *time.Time
	InstanceType     string
	VCPU             int
	MemoryMB         int
	OSType           string
	OSName           string
	ImageID          string
	VpcExternalID    string
	SubnetExternalID string
	PrivateIPs       []string
	PublicIPs        []string
	EipExternalID    string
	SecurityGroupIDs []string
	BillingType      string
	PowerState       string
	LaunchedAt       *time.Time
}

// VMDiskView represents an attached or associated disk on a VM detail view.
type VMDiskView struct {
	ID                 uuid.UUID         `json:"id"`
	AccountID          uuid.UUID         `json:"account_id"`
	Provider           cloud.Provider    `json:"provider"`
	RegionID           string            `json:"region_id"`
	ZoneID             string            `json:"zone_id"`
	ExternalID         string            `json:"external_id"`
	Name               string            `json:"name"`
	Status             string            `json:"status"`
	DiskType           string            `json:"disk_type"`
	SizeGB             int               `json:"size_gb"`
	IsSystem           bool              `json:"is_system"`
	AttachStatus       string            `json:"attach_status"`
	VMExternalID       string            `json:"vm_external_id"`
	DeleteWithInstance bool              `json:"delete_with_instance"`
	IOPS               int               `json:"iops"`
	ThroughputMbps     int               `json:"throughput_mbps"`
	Tags               map[string]string `json:"tags"`
	SyncedAt           *time.Time        `json:"synced_at,omitempty"`
}

// VMEIPView represents a public/elastic IP associated with a VM.
type VMEIPView struct {
	ID            uuid.UUID         `json:"id"`
	AccountID     uuid.UUID         `json:"account_id"`
	Provider      cloud.Provider    `json:"provider"`
	RegionID      string            `json:"region_id"`
	ZoneID        string            `json:"zone_id"`
	ExternalID    string            `json:"external_id"`
	Name          string            `json:"name"`
	Status        string            `json:"status"`
	IPAddress     string            `json:"ip_address"`
	BandwidthMbps int               `json:"bandwidth_mbps"`
	BillingType   string            `json:"billing_type"`
	BindStatus    string            `json:"bind_status"`
	VMExternalID  string            `json:"vm_external_id"`
	Tags          map[string]string `json:"tags"`
	SyncedAt      *time.Time        `json:"synced_at,omitempty"`
}

// VMSecurityGroupView represents a security group bound to a VM.
type VMSecurityGroupView struct {
	ID            uuid.UUID                 `json:"id"`
	AccountID     uuid.UUID                 `json:"account_id"`
	Provider      cloud.Provider            `json:"provider"`
	RegionID      string                    `json:"region_id"`
	ZoneID        string                    `json:"zone_id"`
	ExternalID    string                    `json:"external_id"`
	Name          string                    `json:"name"`
	Status        string                    `json:"status"`
	VpcExternalID string                    `json:"vpc_external_id"`
	Description   string                    `json:"description"`
	Rules         []cloud.SecurityGroupRule `json:"rules"`
	Tags          map[string]string         `json:"tags"`
	SyncedAt      *time.Time                `json:"synced_at,omitempty"`
}

// VMOperationRecord represents a row in vm_operations.
type VMOperationRecord struct {
	ID            uuid.UUID
	AccountID     uuid.UUID
	RegionID      string
	VMInstanceID  *uuid.UUID
	VMName        string
	VMExternalID  string
	Action        string
	ParamsSummary map[string]any
	Status        string
	ErrorMessage  string
	InitiatedBy   *uuid.UUID
	Username      string
	StartedAt     time.Time
	FinishedAt    *time.Time
}

// SSHCredentialRecord holds ssh_credentials columns for vault listing and SSH credential resolution.
type SSHCredentialRecord struct {
	ID            uuid.UUID
	Name          string
	Username      string
	AuthType      string
	SecretEnc     []byte
	PassphraseEnc []byte
	Scope         string
	GroupName     string
	CreatedBy     *uuid.UUID
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// VMStore abstracts persistence for VM instances, associations, operations, and credential lookup.
type VMStore interface {
	ListVMs(ctx context.Context, filter VMListFilter) ([]VMRecord, int64, error)
	GetVM(ctx context.Context, id uuid.UUID) (VMRecord, bool, error)
	ListVMDisks(ctx context.Context, accountID uuid.UUID, regionID, vmExternalID string) ([]VMDiskView, error)
	ListVMEIPs(ctx context.Context, accountID uuid.UUID, regionID, vmExternalID, eipExternalID string) ([]VMEIPView, error)
	ListVMSecurityGroups(ctx context.Context, accountID uuid.UUID, regionID string, secGroupExternalIDs []string) ([]VMSecurityGroupView, error)
	ListVMOperations(ctx context.Context, vmID uuid.UUID, limit int) ([]VMOperationRecord, error)
	CountOtherActiveVMsInAzureRG(ctx context.Context, accountID uuid.UUID, excludeVMID uuid.UUID, resourceGroup string) (int, error)

	GetAccount(ctx context.Context, id uuid.UUID) (AccountRecord, bool, error)
	GetSSHCredential(ctx context.Context, id uuid.UUID) (SSHCredentialRecord, bool, error)
	EnsureAccountRegionEnabled(ctx context.Context, accountID uuid.UUID, regionID string) error

	UpsertSingleVM(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, vm cloud.CloudVM, syncedAt time.Time) (uuid.UUID, error)
	UpdateVMName(ctx context.Context, vmID uuid.UUID, name string) error
	UpdateVMTags(ctx context.Context, vmID uuid.UUID, tags map[string]string) error

	CreateVMOperation(ctx context.Context, op VMOperationRecord) (VMOperationRecord, error)
	UpdateVMOperation(ctx context.Context, opID uuid.UUID, vmInstanceID *uuid.UUID, status string, errMsg string, finishedAt *time.Time) error
	GetOperation(ctx context.Context, opID uuid.UUID) (VMOperationRecord, bool, error)
	GetActiveVMOperation(ctx context.Context, vmID uuid.UUID) (VMOperationRecord, bool, error)
	ListRecentOperations(ctx context.Context, allAccounts bool, accountIDs []uuid.UUID, activeOnly bool, limit int) ([]VMOperationRecord, error)
}

// PGVMStore implements VMStore backed by PostgreSQL.
type PGVMStore struct {
	pool     *pgxpool.Pool
	accounts *PGAccountStore
	syncer   *syncer.PGStore
}

// NewPGVMStore creates a PostgreSQL-backed VMStore.
func NewPGVMStore(pool *pgxpool.Pool) *PGVMStore {
	return &PGVMStore{
		pool:     pool,
		accounts: NewPGAccountStore(pool),
		syncer:   syncer.NewPGStore(pool),
	}
}

func (s *PGVMStore) ensurePool() error {
	if s == nil || s.pool == nil {
		return errors.New("api: database pool is not initialized")
	}
	return nil
}

func (s *PGVMStore) ListVMs(ctx context.Context, filter VMListFilter) ([]VMRecord, int64, error) {
	if err := s.ensurePool(); err != nil {
		return nil, 0, err
	}
	if !filter.AllAccounts && len(filter.AccountIDs) == 0 {
		return []VMRecord{}, 0, nil
	}

	page := filter.Page
	if page <= 0 {
		page = 1
	}
	pageSize := filter.PageSize
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}

	conditions := []string{"v.deleted_at IS NULL"}
	var args []any
	argIdx := 1

	if !filter.AllAccounts {
		conditions = append(conditions, fmt.Sprintf("v.account_id = ANY($%d)", argIdx))
		args = append(args, filter.AccountIDs)
		argIdx++
	}
	if filter.Provider != "" {
		conditions = append(conditions, fmt.Sprintf("v.provider = $%d", argIdx))
		args = append(args, string(filter.Provider))
		argIdx++
	}
	if filter.AccountID != nil {
		conditions = append(conditions, fmt.Sprintf("v.account_id = $%d", argIdx))
		args = append(args, *filter.AccountID)
		argIdx++
	}
	if filter.RegionID != "" {
		conditions = append(conditions, fmt.Sprintf("v.region_id = $%d", argIdx))
		args = append(args, filter.RegionID)
		argIdx++
	}
	if filter.Status != "" {
		conditions = append(conditions, fmt.Sprintf("v.status = $%d", argIdx))
		args = append(args, filter.Status)
		argIdx++
	}
	if filter.GroupName != "" {
		conditions = append(conditions, fmt.Sprintf("a.group_name = $%d", argIdx))
		args = append(args, filter.GroupName)
		argIdx++
	}
	if filter.TagKey != "" && filter.TagValue != "" {
		conditions = append(conditions, fmt.Sprintf("v.tags ->> $%d = $%d", argIdx, argIdx+1))
		args = append(args, filter.TagKey, filter.TagValue)
		argIdx += 2
	} else if filter.TagKey != "" {
		conditions = append(conditions, fmt.Sprintf("v.tags ? $%d", argIdx))
		args = append(args, filter.TagKey)
		argIdx++
	} else if filter.TagValue != "" {
		conditions = append(conditions, fmt.Sprintf("EXISTS (SELECT 1 FROM jsonb_each_text(v.tags) AS kv WHERE kv.value = $%d)", argIdx))
		args = append(args, filter.TagValue)
		argIdx++
	}
	if filter.Q != "" {
		pattern := "%" + escapeSQLILIKE(filter.Q) + "%"
		conditions = append(conditions, fmt.Sprintf(`(
			v.name ILIKE $%d ESCAPE '\'
			OR v.external_id ILIKE $%d ESCAPE '\'
			OR EXISTS (SELECT 1 FROM jsonb_array_elements_text(v.private_ips) AS ip WHERE ip ILIKE $%d ESCAPE '\')
			OR EXISTS (SELECT 1 FROM jsonb_array_elements_text(v.public_ips) AS ip WHERE ip ILIKE $%d ESCAPE '\')
		)`, argIdx, argIdx, argIdx, argIdx))
		args = append(args, pattern)
		argIdx++
	}

	whereClause := "WHERE " + strings.Join(conditions, " AND ")

	countSQL := fmt.Sprintf(`
		SELECT COUNT(*)
		FROM vm_instances v
		JOIN cloud_accounts a ON a.id = v.account_id
		%s
	`, whereClause)
	var total int64
	if err := s.pool.QueryRow(ctx, countSQL, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("api: count vm_instances: %w", err)
	}
	if total == 0 {
		return []VMRecord{}, 0, nil
	}

	offset := (page - 1) * pageSize
	dataSQL := fmt.Sprintf(`
		SELECT v.id, v.account_id, COALESCE(a.name, ''), COALESCE(a.group_name, ''),
		       v.provider, v.region_id, v.zone_id, v.external_id, v.name, v.status,
		       v.tags, v.metadata, v.synced_at, v.instance_type, v.vcpu, v.memory_mb,
		       v.os_type, v.os_name, v.image_id, v.vpc_external_id, v.subnet_external_id,
		       v.private_ips, v.public_ips, v.eip_external_id, v.security_group_ids,
		       v.billing_type, v.power_state, v.launched_at
		FROM vm_instances v
		JOIN cloud_accounts a ON a.id = v.account_id
		%s
		ORDER BY v.launched_at DESC NULLS LAST, v.name ASC, v.id ASC
		LIMIT $%d OFFSET $%d
	`, whereClause, argIdx, argIdx+1)
	args = append(args, pageSize, offset)

	rows, err := s.pool.Query(ctx, dataSQL, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("api: list vm_instances: %w", err)
	}
	defer rows.Close()

	var out []VMRecord
	for rows.Next() {
		rec, err := scanVMRecord(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("api: iterate vm_instances: %w", err)
	}
	return out, total, nil
}

func (s *PGVMStore) GetVM(ctx context.Context, id uuid.UUID) (VMRecord, bool, error) {
	if err := s.ensurePool(); err != nil {
		return VMRecord{}, false, err
	}
	row := s.pool.QueryRow(ctx, `
		SELECT v.id, v.account_id, COALESCE(a.name, ''), COALESCE(a.group_name, ''),
		       v.provider, v.region_id, v.zone_id, v.external_id, v.name, v.status,
		       v.tags, v.metadata, v.synced_at, v.instance_type, v.vcpu, v.memory_mb,
		       v.os_type, v.os_name, v.image_id, v.vpc_external_id, v.subnet_external_id,
		       v.private_ips, v.public_ips, v.eip_external_id, v.security_group_ids,
		       v.billing_type, v.power_state, v.launched_at
		FROM vm_instances v
		JOIN cloud_accounts a ON a.id = v.account_id
		WHERE v.id = $1 AND v.deleted_at IS NULL
	`, id)

	rec, err := scanVMRecord(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return VMRecord{}, false, nil
		}
		return VMRecord{}, false, err
	}
	return rec, true, nil
}

func (s *PGVMStore) ListVMDisks(ctx context.Context, accountID uuid.UUID, regionID, vmExternalID string) ([]VMDiskView, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, account_id, provider, region_id, zone_id, external_id, name, status,
		       disk_type, size_gb, is_system, attach_status, vm_external_id,
		       delete_with_instance, iops, throughput_mbps, tags, synced_at
		FROM disks
		WHERE account_id = $1 AND region_id = $2 AND vm_external_id = $3 AND deleted_at IS NULL
		ORDER BY is_system DESC, name ASC, external_id ASC
	`, accountID, regionID, vmExternalID)
	if err != nil {
		return nil, fmt.Errorf("api: list vm disks: %w", err)
	}
	defer rows.Close()

	var out []VMDiskView
	for rows.Next() {
		var d VMDiskView
		var prov string
		var tagsRaw []byte
		if err := rows.Scan(
			&d.ID, &d.AccountID, &prov, &d.RegionID, &d.ZoneID, &d.ExternalID, &d.Name, &d.Status,
			&d.DiskType, &d.SizeGB, &d.IsSystem, &d.AttachStatus, &d.VMExternalID,
			&d.DeleteWithInstance, &d.IOPS, &d.ThroughputMbps, &tagsRaw, &d.SyncedAt,
		); err != nil {
			return nil, fmt.Errorf("api: scan vm disk: %w", err)
		}
		d.Provider = cloud.Provider(prov)
		d.Tags = decodeJSONStringMap(tagsRaw)
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("api: iterate vm disks: %w", err)
	}
	return out, nil
}

func (s *PGVMStore) ListVMEIPs(ctx context.Context, accountID uuid.UUID, regionID, vmExternalID, eipExternalID string) ([]VMEIPView, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, account_id, provider, region_id, zone_id, external_id, name, status,
		       ip_address, bandwidth_mbps, billing_type, bind_status, vm_external_id, tags, synced_at
		FROM eips
		WHERE account_id = $1 AND region_id = $2 AND deleted_at IS NULL
		  AND (vm_external_id = $3 OR ($4 <> '' AND external_id = $4))
		ORDER BY ip_address ASC, external_id ASC
	`, accountID, regionID, vmExternalID, eipExternalID)
	if err != nil {
		return nil, fmt.Errorf("api: list vm eips: %w", err)
	}
	defer rows.Close()

	var out []VMEIPView
	for rows.Next() {
		var e VMEIPView
		var prov string
		var tagsRaw []byte
		if err := rows.Scan(
			&e.ID, &e.AccountID, &prov, &e.RegionID, &e.ZoneID, &e.ExternalID, &e.Name, &e.Status,
			&e.IPAddress, &e.BandwidthMbps, &e.BillingType, &e.BindStatus, &e.VMExternalID, &tagsRaw, &e.SyncedAt,
		); err != nil {
			return nil, fmt.Errorf("api: scan vm eip: %w", err)
		}
		e.Provider = cloud.Provider(prov)
		e.Tags = decodeJSONStringMap(tagsRaw)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("api: iterate vm eips: %w", err)
	}
	return out, nil
}

func (s *PGVMStore) ListVMSecurityGroups(ctx context.Context, accountID uuid.UUID, regionID string, secGroupExternalIDs []string) ([]VMSecurityGroupView, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	if len(secGroupExternalIDs) == 0 {
		return []VMSecurityGroupView{}, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, account_id, provider, region_id, zone_id, external_id, name, status,
		       vpc_external_id, description, rules, tags, synced_at
		FROM security_groups
		WHERE account_id = $1 AND region_id = $2 AND external_id = ANY($3) AND deleted_at IS NULL
		ORDER BY name ASC, external_id ASC
	`, accountID, regionID, secGroupExternalIDs)
	if err != nil {
		return nil, fmt.Errorf("api: list vm security groups: %w", err)
	}
	defer rows.Close()

	var out []VMSecurityGroupView
	for rows.Next() {
		var sg VMSecurityGroupView
		var prov string
		var rulesRaw, tagsRaw []byte
		if err := rows.Scan(
			&sg.ID, &sg.AccountID, &prov, &sg.RegionID, &sg.ZoneID, &sg.ExternalID, &sg.Name, &sg.Status,
			&sg.VpcExternalID, &sg.Description, &rulesRaw, &tagsRaw, &sg.SyncedAt,
		); err != nil {
			return nil, fmt.Errorf("api: scan vm security group: %w", err)
		}
		sg.Provider = cloud.Provider(prov)
		sg.Rules = decodeSecRulesSlice(rulesRaw)
		sg.Tags = decodeJSONStringMap(tagsRaw)
		out = append(out, sg)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("api: iterate vm security groups: %w", err)
	}
	return out, nil
}

func (s *PGVMStore) ListVMOperations(ctx context.Context, vmID uuid.UUID, limit int) ([]VMOperationRecord, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.pool.Query(ctx, `
		SELECT o.id, o.account_id, o.region_id, o.vm_instance_id,
		       COALESCE(NULLIF(v.name, ''), o.params_summary->>'name', ''), COALESCE(v.external_id, ''),
		       o.action, o.params_summary, o.status, o.error_message,
		       o.initiated_by, COALESCE(u.username, ''), o.started_at, o.finished_at
		FROM vm_operations o
		LEFT JOIN vm_instances v ON v.id = o.vm_instance_id
		LEFT JOIN users u ON u.id = o.initiated_by
		WHERE o.vm_instance_id = $1
		ORDER BY o.started_at DESC
		LIMIT $2
	`, vmID, limit)
	if err != nil {
		return nil, fmt.Errorf("api: list vm operations: %w", err)
	}
	defer rows.Close()

	var out []VMOperationRecord
	for rows.Next() {
		rec, err := scanVMOperationRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("api: iterate vm operations: %w", err)
	}
	return out, nil
}

func (s *PGVMStore) CountOtherActiveVMsInAzureRG(ctx context.Context, accountID uuid.UUID, excludeVMID uuid.UUID, resourceGroup string) (int, error) {
	if err := s.ensurePool(); err != nil {
		return 0, err
	}
	rg := strings.TrimSpace(resourceGroup)
	if rg == "" {
		return 0, nil
	}
	var count int
	err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM vm_instances
		WHERE account_id = $1
		  AND id <> $2
		  AND deleted_at IS NULL
		  AND provider = 'azure'
		  AND (
		      LOWER(BTRIM(COALESCE(metadata->>'resource_group', ''))) = LOWER($3)
		      OR (
		          BTRIM(COALESCE(metadata->>'resource_group', '')) = ''
		          AND LOWER(COALESCE((regexp_match(external_id, '/resourceGroups/([^/]+)(?:/|$)', 'i'))[1], '')) = LOWER($3)
		      )
		  )
	`, accountID, excludeVMID, rg).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("api: count other active vms in azure resource group: %w", err)
	}
	return count, nil
}

func (s *PGVMStore) GetAccount(ctx context.Context, id uuid.UUID) (AccountRecord, bool, error) {
	if err := s.ensurePool(); err != nil {
		return AccountRecord{}, false, err
	}
	return s.accounts.GetAccount(ctx, id)
}

func (s *PGVMStore) GetSSHCredential(ctx context.Context, id uuid.UUID) (SSHCredentialRecord, bool, error) {
	if err := s.ensurePool(); err != nil {
		return SSHCredentialRecord{}, false, err
	}
	var cred SSHCredentialRecord
	err := s.pool.QueryRow(ctx, `
		SELECT id, name, username, auth_type, secret_enc, passphrase_enc, scope, group_name, created_by, created_at, updated_at
		FROM ssh_credentials
		WHERE id = $1
	`, id).Scan(
		&cred.ID, &cred.Name, &cred.Username, &cred.AuthType,
		&cred.SecretEnc, &cred.PassphraseEnc, &cred.Scope, &cred.GroupName,
		&cred.CreatedBy, &cred.CreatedAt, &cred.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SSHCredentialRecord{}, false, nil
		}
		return SSHCredentialRecord{}, false, fmt.Errorf("api: get ssh credential: %w", err)
	}
	return cred, true, nil
}

func (s *PGVMStore) UpsertSingleVM(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, vm cloud.CloudVM, syncedAt time.Time) (uuid.UUID, error) {
	if err := s.ensurePool(); err != nil {
		return uuid.Nil, err
	}
	return s.syncer.UpsertSingleVM(ctx, accountID, provider, regionID, vm, syncedAt)
}

// EnsureAccountRegionEnabled marks (accountID, regionID) as enabled in cloud_account_regions
// without overwriting an existing region_name on conflict.
func (s *PGVMStore) EnsureAccountRegionEnabled(ctx context.Context, accountID uuid.UUID, regionID string) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	regionID = strings.TrimSpace(regionID)
	if accountID == uuid.Nil || regionID == "" {
		return nil
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO cloud_account_regions (account_id, region_id, region_name, enabled)
		VALUES ($1, $2, $2, true)
		ON CONFLICT (account_id, region_id) DO UPDATE SET enabled = true
	`, accountID, regionID); err != nil {
		return fmt.Errorf("api: ensure account region enabled: %w", err)
	}
	return nil
}

func (s *PGVMStore) UpdateVMName(ctx context.Context, vmID uuid.UUID, name string) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE vm_instances
		SET name = $2
		WHERE id = $1 AND deleted_at IS NULL
	`, vmID, name)
	if err != nil {
		return fmt.Errorf("api: update vm name: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrVMNotFound
	}
	return nil
}

func (s *PGVMStore) UpdateVMTags(ctx context.Context, vmID uuid.UUID, tags map[string]string) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	tagsJSON, err := encodeJSONObject(tags)
	if err != nil {
		return fmt.Errorf("api: marshal vm tags: %w", err)
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE vm_instances
		SET tags = $2::jsonb
		WHERE id = $1 AND deleted_at IS NULL
	`, vmID, tagsJSON)
	if err != nil {
		return fmt.Errorf("api: update vm tags: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrVMNotFound
	}
	return nil
}

func (s *PGVMStore) CreateVMOperation(ctx context.Context, op VMOperationRecord) (VMOperationRecord, error) {
	if err := s.ensurePool(); err != nil {
		return VMOperationRecord{}, err
	}
	if op.ID == uuid.Nil {
		op.ID = uuid.New()
	}
	if op.Status == "" {
		op.Status = "pending"
	}
	if op.StartedAt.IsZero() {
		op.StartedAt = time.Now().UTC()
	}

	paramsJSON, err := audit.SanitizeParams(op.ParamsSummary)
	if err != nil {
		return VMOperationRecord{}, fmt.Errorf("api: sanitize vm operation params: %w", err)
	}

	_, err = s.pool.Exec(ctx, `
		INSERT INTO vm_operations (
			id, account_id, region_id, vm_instance_id, action, params_summary,
			status, error_message, initiated_by, started_at, finished_at
		) VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8, $9, $10, $11)
	`,
		op.ID, op.AccountID, op.RegionID, op.VMInstanceID, op.Action, []byte(paramsJSON),
		op.Status, op.ErrorMessage, op.InitiatedBy, op.StartedAt, op.FinishedAt,
	)
	if err != nil {
		return VMOperationRecord{}, fmt.Errorf("api: insert vm operation: %w", err)
	}
	return op, nil
}

func (s *PGVMStore) UpdateVMOperation(ctx context.Context, opID uuid.UUID, vmInstanceID *uuid.UUID, status string, errMsg string, finishedAt *time.Time) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	return s.syncer.UpdateVMOperation(ctx, opID, vmInstanceID, status, errMsg, finishedAt)
}

func (s *PGVMStore) GetOperation(ctx context.Context, opID uuid.UUID) (VMOperationRecord, bool, error) {
	if err := s.ensurePool(); err != nil {
		return VMOperationRecord{}, false, err
	}
	row := s.pool.QueryRow(ctx, `
		SELECT o.id, o.account_id, o.region_id, o.vm_instance_id,
		       COALESCE(NULLIF(v.name, ''), o.params_summary->>'name', ''), COALESCE(v.external_id, ''),
		       o.action, o.params_summary, o.status, o.error_message,
		       o.initiated_by, COALESCE(u.username, ''), o.started_at, o.finished_at
		FROM vm_operations o
		LEFT JOIN vm_instances v ON v.id = o.vm_instance_id
		LEFT JOIN users u ON u.id = o.initiated_by
		WHERE o.id = $1
	`, opID)
	rec, err := scanVMOperationRecord(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return VMOperationRecord{}, false, nil
		}
		return VMOperationRecord{}, false, err
	}
	return rec, true, nil
}

// GetActiveVMOperation returns the most recent pending or running operation for vmID, if any.
func (s *PGVMStore) GetActiveVMOperation(ctx context.Context, vmID uuid.UUID) (VMOperationRecord, bool, error) {
	if err := s.ensurePool(); err != nil {
		return VMOperationRecord{}, false, err
	}
	if vmID == uuid.Nil {
		return VMOperationRecord{}, false, nil
	}
	row := s.pool.QueryRow(ctx, `
		SELECT o.id, o.account_id, o.region_id, o.vm_instance_id,
		       COALESCE(NULLIF(v.name, ''), o.params_summary->>'name', ''), COALESCE(v.external_id, ''),
		       o.action, o.params_summary, o.status, o.error_message,
		       o.initiated_by, COALESCE(u.username, ''), o.started_at, o.finished_at
		FROM vm_operations o
		LEFT JOIN vm_instances v ON v.id = o.vm_instance_id
		LEFT JOIN users u ON u.id = o.initiated_by
		WHERE o.vm_instance_id = $1 AND o.status IN ('pending', 'running')
		ORDER BY o.started_at DESC
		LIMIT 1
	`, vmID)
	rec, err := scanVMOperationRecord(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return VMOperationRecord{}, false, nil
		}
		return VMOperationRecord{}, false, fmt.Errorf("api: get active vm operation: %w", err)
	}
	return rec, true, nil
}

func (s *PGVMStore) ListRecentOperations(ctx context.Context, allAccounts bool, accountIDs []uuid.UUID, activeOnly bool, limit int) ([]VMOperationRecord, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	if !allAccounts && len(accountIDs) == 0 {
		return []VMOperationRecord{}, nil
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}

	var conditions []string
	var args []any
	argIdx := 1

	if !allAccounts {
		conditions = append(conditions, fmt.Sprintf("o.account_id = ANY($%d)", argIdx))
		args = append(args, accountIDs)
		argIdx++
	}
	if activeOnly {
		conditions = append(conditions, "o.status IN ('pending', 'running')")
	}

	whereClause := ""
	if len(conditions) > 0 {
		whereClause = "WHERE " + strings.Join(conditions, " AND ")
	}
	args = append(args, limit)

	query := fmt.Sprintf(`
		SELECT o.id, o.account_id, o.region_id, o.vm_instance_id,
		       COALESCE(NULLIF(v.name, ''), o.params_summary->>'name', ''), COALESCE(v.external_id, ''),
		       o.action, o.params_summary, o.status, o.error_message,
		       o.initiated_by, COALESCE(u.username, ''), o.started_at, o.finished_at
		FROM vm_operations o
		LEFT JOIN vm_instances v ON v.id = o.vm_instance_id
		LEFT JOIN users u ON u.id = o.initiated_by
		%s
		ORDER BY CASE WHEN o.status IN ('pending', 'running') THEN 0 ELSE 1 END, o.started_at DESC
		LIMIT $%d
	`, whereClause, argIdx)

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("api: list recent operations: %w", err)
	}
	defer rows.Close()

	out := make([]VMOperationRecord, 0, limit)
	for rows.Next() {
		rec, err := scanVMOperationRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("api: iterate recent operations: %w", err)
	}
	return out, nil
}

func scanVMRecord(scanner interface{ Scan(dest ...any) error }) (VMRecord, error) {
	var rec VMRecord
	var prov string
	var tagsRaw, metaRaw, privRaw, pubRaw, sgRaw []byte
	err := scanner.Scan(
		&rec.ID, &rec.AccountID, &rec.AccountName, &rec.GroupName,
		&prov, &rec.RegionID, &rec.ZoneID, &rec.ExternalID, &rec.Name, &rec.Status,
		&tagsRaw, &metaRaw, &rec.SyncedAt, &rec.InstanceType, &rec.VCPU, &rec.MemoryMB,
		&rec.OSType, &rec.OSName, &rec.ImageID, &rec.VpcExternalID, &rec.SubnetExternalID,
		&privRaw, &pubRaw, &rec.EipExternalID, &sgRaw,
		&rec.BillingType, &rec.PowerState, &rec.LaunchedAt,
	)
	if err != nil {
		return VMRecord{}, fmt.Errorf("api: scan vm_instance: %w", err)
	}
	rec.Provider = cloud.Provider(prov)
	rec.Tags = decodeJSONStringMap(tagsRaw)
	rec.Metadata = decodeJSONAnyMap(metaRaw)
	rec.PrivateIPs = decodeJSONStringSlice(privRaw)
	rec.PublicIPs = decodeJSONStringSlice(pubRaw)
	rec.SecurityGroupIDs = decodeJSONStringSlice(sgRaw)
	return rec, nil
}

func scanVMOperationRecord(scanner interface{ Scan(dest ...any) error }) (VMOperationRecord, error) {
	var rec VMOperationRecord
	var paramsRaw []byte
	err := scanner.Scan(
		&rec.ID, &rec.AccountID, &rec.RegionID, &rec.VMInstanceID,
		&rec.VMName, &rec.VMExternalID,
		&rec.Action, &paramsRaw, &rec.Status, &rec.ErrorMessage,
		&rec.InitiatedBy, &rec.Username, &rec.StartedAt, &rec.FinishedAt,
	)
	if err != nil {
		return VMOperationRecord{}, fmt.Errorf("api: scan vm_operation: %w", err)
	}
	rec.ParamsSummary = decodeJSONAnyMap(paramsRaw)
	return rec, nil
}

func decodeJSONStringMap(raw []byte) map[string]string {
	if len(raw) == 0 || string(raw) == "null" || string(raw) == "{}" {
		return map[string]string{}
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return map[string]string{}
	}
	return m
}

func decodeJSONAnyMap(raw []byte) map[string]any {
	if len(raw) == 0 || string(raw) == "null" || string(raw) == "{}" {
		return map[string]any{}
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return map[string]any{}
	}
	return m
}

func decodeJSONStringSlice(raw []byte) []string {
	if len(raw) == 0 || string(raw) == "null" || string(raw) == "[]" {
		return []string{}
	}
	var s []string
	if err := json.Unmarshal(raw, &s); err != nil || s == nil {
		return []string{}
	}
	return s
}

func decodeSecRulesSlice(raw []byte) []cloud.SecurityGroupRule {
	if len(raw) == 0 || string(raw) == "null" || string(raw) == "[]" {
		return []cloud.SecurityGroupRule{}
	}
	var rules []cloud.SecurityGroupRule
	if err := json.Unmarshal(raw, &rules); err != nil || rules == nil {
		return []cloud.SecurityGroupRule{}
	}
	return rules
}

func encodeJSONObject(v any) ([]byte, error) {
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

func escapeSQLILIKE(q string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)
}
