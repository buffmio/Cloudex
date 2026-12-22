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
	"github.com/oswald/cloudex/internal/cloud"
)

var (
	// ErrDiskNotFound indicates the requested disk does not exist or is soft-deleted.
	ErrDiskNotFound = errors.New("api: disk not found")
	// ErrSecurityGroupNotFound indicates the requested security group does not exist or is soft-deleted.
	ErrSecurityGroupNotFound = errors.New("api: security group not found")
	// ErrEIPNotFound indicates the requested EIP does not exist or is soft-deleted.
	ErrEIPNotFound = errors.New("api: eip not found")
	// ErrSnapshotNotFound indicates the requested snapshot does not exist or is soft-deleted.
	ErrSnapshotNotFound = errors.New("api: snapshot not found")
	// ErrImageNotFound indicates the requested image does not exist or is soft-deleted.
	ErrImageNotFound = errors.New("api: image not found")
)

// ResourceListFilter captures common RBAC-scoped list filters and pagination parameters.
type ResourceListFilter struct {
	AllAccounts bool
	AccountIDs  []uuid.UUID
	Provider    cloud.Provider
	AccountID   *uuid.UUID
	RegionID    string
	Status      string
	GroupName   string
	Q           string
	Page        int
	PageSize    int
}

// DiskListFilter configures disk list queries including orphan-disk filtering.
type DiskListFilter struct {
	ResourceListFilter
	OrphanOnly bool
}

// SecurityGroupListFilter configures security group list queries.
type SecurityGroupListFilter struct {
	ResourceListFilter
	VpcExternalID string
}

// EIPListFilter configures elastic IP list queries.
type EIPListFilter struct {
	ResourceListFilter
	BindStatus string
}

// SnapshotListFilter configures snapshot list queries.
type SnapshotListFilter struct {
	ResourceListFilter
	DiskExternalID string
}

// ImageListFilter configures custom image list queries.
type ImageListFilter struct {
	ResourceListFilter
	OSType    string
	OwnerType string
}

// VPCListFilter configures VPC list queries.
type VPCListFilter struct {
	ResourceListFilter
}

// DiskView represents a disk row joined with account and optional attached VM metadata.
type DiskView struct {
	ID                 uuid.UUID         `json:"id"`
	AccountID          uuid.UUID         `json:"account_id"`
	AccountName        string            `json:"account_name,omitempty"`
	GroupName          string            `json:"group_name,omitempty"`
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
	VMID               *uuid.UUID        `json:"vm_id,omitempty"`
	VMName             string            `json:"vm_name,omitempty"`
	DeleteWithInstance bool              `json:"delete_with_instance"`
	IOPS               int               `json:"iops"`
	ThroughputMbps     int               `json:"throughput_mbps"`
	Tags               map[string]string `json:"tags"`
	Metadata           map[string]any    `json:"metadata,omitempty"`
	SyncedAt           *time.Time        `json:"synced_at,omitempty"`
}

// SecurityGroupView represents a security group row with rules and account metadata.
type SecurityGroupView struct {
	ID            uuid.UUID                 `json:"id"`
	AccountID     uuid.UUID                 `json:"account_id"`
	AccountName   string                    `json:"account_name,omitempty"`
	GroupName     string                    `json:"group_name,omitempty"`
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
	Metadata      map[string]any            `json:"metadata,omitempty"`
	SyncedAt      *time.Time                `json:"synced_at,omitempty"`
}

// EIPView represents an elastic/static IP row with account and optional bound VM metadata.
type EIPView struct {
	ID            uuid.UUID         `json:"id"`
	AccountID     uuid.UUID         `json:"account_id"`
	AccountName   string            `json:"account_name,omitempty"`
	GroupName     string            `json:"group_name,omitempty"`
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
	VMID          *uuid.UUID        `json:"vm_id,omitempty"`
	VMName        string            `json:"vm_name,omitempty"`
	Tags          map[string]string `json:"tags"`
	Metadata      map[string]any    `json:"metadata,omitempty"`
	SyncedAt      *time.Time        `json:"synced_at,omitempty"`
}

// SnapshotView represents a disk snapshot row with account metadata.
type SnapshotView struct {
	ID             uuid.UUID         `json:"id"`
	AccountID      uuid.UUID         `json:"account_id"`
	AccountName    string            `json:"account_name,omitempty"`
	GroupName      string            `json:"group_name,omitempty"`
	Provider       cloud.Provider    `json:"provider"`
	RegionID       string            `json:"region_id"`
	ZoneID         string            `json:"zone_id"`
	ExternalID     string            `json:"external_id"`
	Name           string            `json:"name"`
	Status         string            `json:"status"`
	DiskExternalID string            `json:"disk_external_id"`
	SizeGB         int               `json:"size_gb"`
	CreatedAtCloud *time.Time        `json:"created_at_cloud,omitempty"`
	Tags           map[string]string `json:"tags"`
	Metadata       map[string]any    `json:"metadata,omitempty"`
	SyncedAt       *time.Time        `json:"synced_at,omitempty"`
}

// ImageView represents a custom/account image row with account metadata.
type ImageView struct {
	ID          uuid.UUID         `json:"id"`
	AccountID   uuid.UUID         `json:"account_id"`
	AccountName string            `json:"account_name,omitempty"`
	GroupName   string            `json:"group_name,omitempty"`
	Provider    cloud.Provider    `json:"provider"`
	RegionID    string            `json:"region_id"`
	ZoneID      string            `json:"zone_id"`
	ExternalID  string            `json:"external_id"`
	Name        string            `json:"name"`
	Status      string            `json:"status"`
	OSType      string            `json:"os_type"`
	OSArch      string            `json:"os_arch"`
	SizeGB      int               `json:"size_gb"`
	OwnerType   string            `json:"owner_type"`
	Tags        map[string]string `json:"tags"`
	Metadata    map[string]any    `json:"metadata,omitempty"`
	SyncedAt    *time.Time        `json:"synced_at,omitempty"`
}

// SubnetView represents a subnet nested under a VPC with its associated active VM count.
type SubnetView struct {
	ID               uuid.UUID         `json:"id"`
	AccountID        uuid.UUID         `json:"account_id"`
	Provider         cloud.Provider    `json:"provider"`
	RegionID         string            `json:"region_id"`
	ZoneID           string            `json:"zone_id"`
	ExternalID       string            `json:"external_id"`
	VpcExternalID    string            `json:"vpc_external_id"`
	Name             string            `json:"name"`
	Status           string            `json:"status"`
	CidrBlock        string            `json:"cidr_block"`
	AvailableIPCount int               `json:"available_ip_count"`
	IsDefault        bool              `json:"is_default"`
	VMCount          int               `json:"vm_count"`
	Tags             map[string]string `json:"tags"`
	SyncedAt         *time.Time        `json:"synced_at,omitempty"`
}

// VPCView represents a read-only VPC with nested subnets and active VM counts.
type VPCView struct {
	ID          uuid.UUID         `json:"id"`
	AccountID   uuid.UUID         `json:"account_id"`
	AccountName string            `json:"account_name,omitempty"`
	GroupName   string            `json:"group_name,omitempty"`
	Provider    cloud.Provider    `json:"provider"`
	RegionID    string            `json:"region_id"`
	ZoneID      string            `json:"zone_id"`
	ExternalID  string            `json:"external_id"`
	Name        string            `json:"name"`
	Status      string            `json:"status"`
	CidrBlock   string            `json:"cidr_block"`
	IsDefault   bool              `json:"is_default"`
	VMCount     int               `json:"vm_count"`
	Subnets     []SubnetView      `json:"subnets"`
	Tags        map[string]string `json:"tags"`
	Metadata    map[string]any    `json:"metadata,omitempty"`
	SyncedAt    *time.Time        `json:"synced_at,omitempty"`
}

// ResourceStore abstracts persistence for associated cloud resources (disks, security groups,
// EIPs, snapshots, images, VPCs/subnets) and VM security group associations.
type ResourceStore interface {
	GetAccount(ctx context.Context, id uuid.UUID) (AccountRecord, bool, error)
	GetVM(ctx context.Context, id uuid.UUID) (VMRecord, bool, error)
	UpdateVMSecurityGroups(ctx context.Context, vmID uuid.UUID, secGroupExternalIDs []string) error

	ListDisks(ctx context.Context, filter DiskListFilter) ([]DiskView, int64, error)
	GetDisk(ctx context.Context, id uuid.UUID) (DiskView, bool, error)
	UpsertSingleDisk(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, disk cloud.CloudDisk, syncedAt time.Time) (DiskView, error)
	UpdateDiskAttachment(ctx context.Context, diskID uuid.UUID, vmExternalID, attachStatus string) error
	UpdateDiskSize(ctx context.Context, diskID uuid.UUID, sizeGB int) error
	SoftDeleteDisk(ctx context.Context, diskID uuid.UUID, deletedAt time.Time) error

	ListSecurityGroups(ctx context.Context, filter SecurityGroupListFilter) ([]SecurityGroupView, int64, error)
	GetSecurityGroup(ctx context.Context, id uuid.UUID) (SecurityGroupView, bool, error)
	UpdateSecurityGroupRules(ctx context.Context, sgID uuid.UUID, rules []cloud.SecurityGroupRule, syncedAt time.Time) error

	ListEIPs(ctx context.Context, filter EIPListFilter) ([]EIPView, int64, error)
	GetEIP(ctx context.Context, id uuid.UUID) (EIPView, bool, error)
	UpsertSingleEIP(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, eip cloud.CloudEip, syncedAt time.Time) (EIPView, error)
	UpdateEIPAssociation(ctx context.Context, eipID uuid.UUID, vmExternalID, bindStatus string) error
	SoftDeleteEIP(ctx context.Context, eipID uuid.UUID, deletedAt time.Time) error

	ListSnapshots(ctx context.Context, filter SnapshotListFilter) ([]SnapshotView, int64, error)
	GetSnapshot(ctx context.Context, id uuid.UUID) (SnapshotView, bool, error)
	UpsertSingleSnapshot(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, snap cloud.CloudSnapshot, syncedAt time.Time) (SnapshotView, error)
	SoftDeleteSnapshot(ctx context.Context, snapID uuid.UUID, deletedAt time.Time) error

	ListImages(ctx context.Context, filter ImageListFilter) ([]ImageView, int64, error)
	GetImage(ctx context.Context, id uuid.UUID) (ImageView, bool, error)
	SoftDeleteImage(ctx context.Context, imgID uuid.UUID, deletedAt time.Time) error

	ListVPCs(ctx context.Context, filter VPCListFilter) ([]VPCView, int64, error)
}

// PGResourceStore implements ResourceStore backed by PostgreSQL.
type PGResourceStore struct {
	pool     *pgxpool.Pool
	accounts *PGAccountStore
	vms      *PGVMStore
}

// NewPGResourceStore constructs a PostgreSQL-backed ResourceStore.
func NewPGResourceStore(pool *pgxpool.Pool) *PGResourceStore {
	return &PGResourceStore{
		pool:     pool,
		accounts: NewPGAccountStore(pool),
		vms:      NewPGVMStore(pool),
	}
}

func (s *PGResourceStore) ensurePool() error {
	if s == nil || s.pool == nil {
		return errors.New("api: database pool is not initialized")
	}
	return nil
}

func (s *PGResourceStore) GetAccount(ctx context.Context, id uuid.UUID) (AccountRecord, bool, error) {
	if err := s.ensurePool(); err != nil {
		return AccountRecord{}, false, err
	}
	return s.accounts.GetAccount(ctx, id)
}

func (s *PGResourceStore) GetVM(ctx context.Context, id uuid.UUID) (VMRecord, bool, error) {
	if err := s.ensurePool(); err != nil {
		return VMRecord{}, false, err
	}
	return s.vms.GetVM(ctx, id)
}

// GetActiveVMOperation checks whether the VM has a pending or running operation in vm_operations.
func (s *PGResourceStore) GetActiveVMOperation(ctx context.Context, vmID uuid.UUID) (VMOperationRecord, bool, error) {
	if err := s.ensurePool(); err != nil {
		return VMOperationRecord{}, false, err
	}
	return s.vms.GetActiveVMOperation(ctx, vmID)
}

// FindVMIDByExternalID resolves an active VM UUID by account, region, and cloud external ID.
func (s *PGResourceStore) FindVMIDByExternalID(ctx context.Context, accountID uuid.UUID, regionID, vmExternalID string) (uuid.UUID, bool, error) {
	if err := s.ensurePool(); err != nil {
		return uuid.Nil, false, err
	}
	regionID = strings.TrimSpace(regionID)
	vmExternalID = strings.TrimSpace(vmExternalID)
	if accountID == uuid.Nil || regionID == "" || vmExternalID == "" {
		return uuid.Nil, false, nil
	}
	var id uuid.UUID
	err := s.pool.QueryRow(ctx, `
		SELECT id
		FROM vm_instances
		WHERE account_id = $1 AND region_id = $2 AND external_id = $3 AND deleted_at IS NULL
		LIMIT 1
	`, accountID, regionID, vmExternalID).Scan(&id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, false, nil
		}
		return uuid.Nil, false, fmt.Errorf("api: find vm by external id: %w", err)
	}
	return id, true, nil
}

func (s *PGResourceStore) UpdateVMSecurityGroups(ctx context.Context, vmID uuid.UUID, secGroupExternalIDs []string) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	if secGroupExternalIDs == nil {
		secGroupExternalIDs = []string{}
	}
	encoded, err := json.Marshal(secGroupExternalIDs)
	if err != nil {
		return fmt.Errorf("api: marshal vm security_group_ids: %w", err)
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE vm_instances
		SET security_group_ids = $2::jsonb
		WHERE id = $1 AND deleted_at IS NULL
	`, vmID, encoded)
	if err != nil {
		return fmt.Errorf("api: update vm security_group_ids: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrVMNotFound
	}
	return nil
}

func (s *PGResourceStore) ListDisks(ctx context.Context, filter DiskListFilter) ([]DiskView, int64, error) {
	if err := s.ensurePool(); err != nil {
		return nil, 0, err
	}
	if !filter.AllAccounts && len(filter.AccountIDs) == 0 {
		return []DiskView{}, 0, nil
	}

	var extraConds []string
	if filter.OrphanOnly {
		extraConds = append(extraConds, "d.vm_external_id = ''", "d.is_system = false")
	}
	whereSQL, args, nextIdx := buildResourceWhere(
		"d", filter.ResourceListFilter, extraConds, nil,
		`(d.name ILIKE $%d ESCAPE '\' OR d.external_id ILIKE $%d ESCAPE '\' OR d.vm_external_id ILIKE $%d ESCAPE '\')`, 3,
	)

	total, err := countResourceRows(ctx, s.pool, "disks d JOIN cloud_accounts a ON a.id = d.account_id", whereSQL, args)
	if err != nil || total == 0 {
		return []DiskView{}, total, err
	}

	page, pageSize, offset := normalizePagination(filter.Page, filter.PageSize)
	_ = page
	querySQL := fmt.Sprintf(`
		SELECT d.id, d.account_id, COALESCE(a.name, ''), COALESCE(a.group_name, ''),
		       d.provider, d.region_id, d.zone_id, d.external_id, d.name, d.status,
		       d.disk_type, d.size_gb, d.is_system, d.attach_status, d.vm_external_id,
		       v.id, COALESCE(v.name, ''), d.delete_with_instance, d.iops, d.throughput_mbps,
		       d.tags, d.metadata, d.synced_at
		FROM disks d
		JOIN cloud_accounts a ON a.id = d.account_id
		LEFT JOIN vm_instances v ON v.account_id = d.account_id
		     AND v.region_id = d.region_id
		     AND v.external_id = d.vm_external_id
		     AND v.deleted_at IS NULL
		     AND d.vm_external_id <> ''
		%s
		ORDER BY d.is_system ASC, d.name ASC, d.external_id ASC
		LIMIT $%d OFFSET $%d
	`, whereSQL, nextIdx, nextIdx+1)
	args = append(args, pageSize, offset)

	rows, err := s.pool.Query(ctx, querySQL, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("api: list disks: %w", err)
	}
	defer rows.Close()

	out := make([]DiskView, 0)
	for rows.Next() {
		item, err := scanDiskView(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, item)
	}
	return out, total, rows.Err()
}

func (s *PGResourceStore) GetDisk(ctx context.Context, id uuid.UUID) (DiskView, bool, error) {
	if err := s.ensurePool(); err != nil {
		return DiskView{}, false, err
	}
	row := s.pool.QueryRow(ctx, `
		SELECT d.id, d.account_id, COALESCE(a.name, ''), COALESCE(a.group_name, ''),
		       d.provider, d.region_id, d.zone_id, d.external_id, d.name, d.status,
		       d.disk_type, d.size_gb, d.is_system, d.attach_status, d.vm_external_id,
		       v.id, COALESCE(v.name, ''), d.delete_with_instance, d.iops, d.throughput_mbps,
		       d.tags, d.metadata, d.synced_at
		FROM disks d
		JOIN cloud_accounts a ON a.id = d.account_id
		LEFT JOIN vm_instances v ON v.account_id = d.account_id
		     AND v.region_id = d.region_id
		     AND v.external_id = d.vm_external_id
		     AND v.deleted_at IS NULL
		     AND d.vm_external_id <> ''
		WHERE d.id = $1 AND d.deleted_at IS NULL
	`, id)
	item, err := scanDiskView(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return DiskView{}, false, nil
		}
		return DiskView{}, false, err
	}
	return item, true, nil
}

func (s *PGResourceStore) UpsertSingleDisk(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, disk cloud.CloudDisk, syncedAt time.Time) (DiskView, error) {
	if err := s.ensurePool(); err != nil {
		return DiskView{}, err
	}
	tagsJSON, err := encodeJSONObject(disk.Tags)
	if err != nil {
		return DiskView{}, fmt.Errorf("api: marshal disk tags: %w", err)
	}
	metaJSON, err := encodeJSONObject(disk.Metadata)
	if err != nil {
		return DiskView{}, fmt.Errorf("api: marshal disk metadata: %w", err)
	}
	var id uuid.UUID
	err = s.pool.QueryRow(ctx, `
		INSERT INTO disks (
			account_id, provider, region_id, zone_id, external_id, name, status,
			tags, metadata, synced_at, deleted_at, disk_type, size_gb, is_system,
			attach_status, vm_external_id, delete_with_instance, iops, throughput_mbps
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7,
			$8::jsonb, $9::jsonb, $10, NULL, $11, $12, $13,
			$14, $15, $16, $17, $18
		)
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
		RETURNING id
	`,
		accountID, string(provider), regionID, disk.ZoneID, disk.ExternalID, disk.Name, disk.Status,
		tagsJSON, metaJSON, syncedAt, disk.DiskType, disk.SizeGB, disk.IsSystem,
		disk.AttachStatus, disk.VMExternalID, disk.DeleteWithInstance, disk.IOPS, disk.ThroughputMbps,
	).Scan(&id)
	if err != nil {
		return DiskView{}, fmt.Errorf("api: upsert disk: %w", err)
	}
	v, found, err := s.GetDisk(ctx, id)
	if err != nil {
		return DiskView{}, err
	}
	if !found {
		return DiskView{}, ErrDiskNotFound
	}
	return v, nil
}

func (s *PGResourceStore) UpdateDiskAttachment(ctx context.Context, diskID uuid.UUID, vmExternalID, attachStatus string) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE disks
		SET vm_external_id = $2, attach_status = $3, synced_at = NOW()
		WHERE id = $1 AND deleted_at IS NULL
	`, diskID, vmExternalID, attachStatus)
	if err != nil {
		return fmt.Errorf("api: update disk attachment: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrDiskNotFound
	}
	return nil
}

func (s *PGResourceStore) UpdateDiskSize(ctx context.Context, diskID uuid.UUID, sizeGB int) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE disks
		SET size_gb = $2, synced_at = NOW()
		WHERE id = $1 AND deleted_at IS NULL
	`, diskID, sizeGB)
	if err != nil {
		return fmt.Errorf("api: update disk size: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrDiskNotFound
	}
	return nil
}

func (s *PGResourceStore) SoftDeleteDisk(ctx context.Context, diskID uuid.UUID, deletedAt time.Time) error {
	return softDeleteResourceRow(ctx, s.pool, "disks", diskID, deletedAt, ErrDiskNotFound)
}

func (s *PGResourceStore) ListSecurityGroups(ctx context.Context, filter SecurityGroupListFilter) ([]SecurityGroupView, int64, error) {
	if err := s.ensurePool(); err != nil {
		return nil, 0, err
	}
	if !filter.AllAccounts && len(filter.AccountIDs) == 0 {
		return []SecurityGroupView{}, 0, nil
	}

	var extraConds []string
	var extraArgs []any
	if filter.VpcExternalID != "" {
		extraConds = append(extraConds, "sg.vpc_external_id = $%d")
		extraArgs = append(extraArgs, filter.VpcExternalID)
	}
	whereSQL, args, nextIdx := buildResourceWhere(
		"sg", filter.ResourceListFilter, extraConds, extraArgs,
		`(sg.name ILIKE $%d ESCAPE '\' OR sg.external_id ILIKE $%d ESCAPE '\' OR sg.description ILIKE $%d ESCAPE '\')`, 3,
	)

	total, err := countResourceRows(ctx, s.pool, "security_groups sg JOIN cloud_accounts a ON a.id = sg.account_id", whereSQL, args)
	if err != nil || total == 0 {
		return []SecurityGroupView{}, total, err
	}

	_, pageSize, offset := normalizePagination(filter.Page, filter.PageSize)
	querySQL := fmt.Sprintf(`
		SELECT sg.id, sg.account_id, COALESCE(a.name, ''), COALESCE(a.group_name, ''),
		       sg.provider, sg.region_id, sg.zone_id, sg.external_id, sg.name, sg.status,
		       sg.vpc_external_id, sg.description, sg.rules, sg.tags, sg.metadata, sg.synced_at
		FROM security_groups sg
		JOIN cloud_accounts a ON a.id = sg.account_id
		%s
		ORDER BY sg.name ASC, sg.external_id ASC
		LIMIT $%d OFFSET $%d
	`, whereSQL, nextIdx, nextIdx+1)
	args = append(args, pageSize, offset)

	rows, err := s.pool.Query(ctx, querySQL, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("api: list security_groups: %w", err)
	}
	defer rows.Close()

	out := make([]SecurityGroupView, 0)
	for rows.Next() {
		item, err := scanSecurityGroupView(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, item)
	}
	return out, total, rows.Err()
}

func (s *PGResourceStore) GetSecurityGroup(ctx context.Context, id uuid.UUID) (SecurityGroupView, bool, error) {
	if err := s.ensurePool(); err != nil {
		return SecurityGroupView{}, false, err
	}
	row := s.pool.QueryRow(ctx, `
		SELECT sg.id, sg.account_id, COALESCE(a.name, ''), COALESCE(a.group_name, ''),
		       sg.provider, sg.region_id, sg.zone_id, sg.external_id, sg.name, sg.status,
		       sg.vpc_external_id, sg.description, sg.rules, sg.tags, sg.metadata, sg.synced_at
		FROM security_groups sg
		JOIN cloud_accounts a ON a.id = sg.account_id
		WHERE sg.id = $1 AND sg.deleted_at IS NULL
	`, id)
	item, err := scanSecurityGroupView(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SecurityGroupView{}, false, nil
		}
		return SecurityGroupView{}, false, err
	}
	return item, true, nil
}

func (s *PGResourceStore) UpdateSecurityGroupRules(ctx context.Context, sgID uuid.UUID, rules []cloud.SecurityGroupRule, syncedAt time.Time) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	if rules == nil {
		rules = []cloud.SecurityGroupRule{}
	}
	rulesJSON, err := json.Marshal(rules)
	if err != nil {
		return fmt.Errorf("api: marshal security group rules: %w", err)
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE security_groups
		SET rules = $2::jsonb, synced_at = $3
		WHERE id = $1 AND deleted_at IS NULL
	`, sgID, rulesJSON, syncedAt)
	if err != nil {
		return fmt.Errorf("api: update security group rules: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrSecurityGroupNotFound
	}
	return nil
}

func (s *PGResourceStore) ListEIPs(ctx context.Context, filter EIPListFilter) ([]EIPView, int64, error) {
	if err := s.ensurePool(); err != nil {
		return nil, 0, err
	}
	if !filter.AllAccounts && len(filter.AccountIDs) == 0 {
		return []EIPView{}, 0, nil
	}

	var extraConds []string
	var extraArgs []any
	if filter.BindStatus != "" {
		extraConds = append(extraConds, "e.bind_status = $%d")
		extraArgs = append(extraArgs, filter.BindStatus)
	}
	whereSQL, args, nextIdx := buildResourceWhere(
		"e", filter.ResourceListFilter, extraConds, extraArgs,
		`(e.name ILIKE $%d ESCAPE '\' OR e.external_id ILIKE $%d ESCAPE '\' OR e.ip_address ILIKE $%d ESCAPE '\' OR e.vm_external_id ILIKE $%d ESCAPE '\')`, 4,
	)

	total, err := countResourceRows(ctx, s.pool, "eips e JOIN cloud_accounts a ON a.id = e.account_id", whereSQL, args)
	if err != nil || total == 0 {
		return []EIPView{}, total, err
	}

	_, pageSize, offset := normalizePagination(filter.Page, filter.PageSize)
	querySQL := fmt.Sprintf(`
		SELECT e.id, e.account_id, COALESCE(a.name, ''), COALESCE(a.group_name, ''),
		       e.provider, e.region_id, e.zone_id, e.external_id, e.name, e.status,
		       e.ip_address, e.bandwidth_mbps, e.billing_type, e.bind_status, e.vm_external_id,
		       v.id, COALESCE(v.name, ''), e.tags, e.metadata, e.synced_at
		FROM eips e
		JOIN cloud_accounts a ON a.id = e.account_id
		LEFT JOIN vm_instances v ON v.account_id = e.account_id
		     AND v.region_id = e.region_id
		     AND v.external_id = e.vm_external_id
		     AND v.deleted_at IS NULL
		     AND e.vm_external_id <> ''
		%s
		ORDER BY e.ip_address ASC, e.external_id ASC
		LIMIT $%d OFFSET $%d
	`, whereSQL, nextIdx, nextIdx+1)
	args = append(args, pageSize, offset)

	rows, err := s.pool.Query(ctx, querySQL, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("api: list eips: %w", err)
	}
	defer rows.Close()

	out := make([]EIPView, 0)
	for rows.Next() {
		item, err := scanEIPView(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, item)
	}
	return out, total, rows.Err()
}

func (s *PGResourceStore) GetEIP(ctx context.Context, id uuid.UUID) (EIPView, bool, error) {
	if err := s.ensurePool(); err != nil {
		return EIPView{}, false, err
	}
	row := s.pool.QueryRow(ctx, `
		SELECT e.id, e.account_id, COALESCE(a.name, ''), COALESCE(a.group_name, ''),
		       e.provider, e.region_id, e.zone_id, e.external_id, e.name, e.status,
		       e.ip_address, e.bandwidth_mbps, e.billing_type, e.bind_status, e.vm_external_id,
		       v.id, COALESCE(v.name, ''), e.tags, e.metadata, e.synced_at
		FROM eips e
		JOIN cloud_accounts a ON a.id = e.account_id
		LEFT JOIN vm_instances v ON v.account_id = e.account_id
		     AND v.region_id = e.region_id
		     AND v.external_id = e.vm_external_id
		     AND v.deleted_at IS NULL
		     AND e.vm_external_id <> ''
		WHERE e.id = $1 AND e.deleted_at IS NULL
	`, id)
	item, err := scanEIPView(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return EIPView{}, false, nil
		}
		return EIPView{}, false, err
	}
	return item, true, nil
}

func (s *PGResourceStore) UpsertSingleEIP(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, eip cloud.CloudEip, syncedAt time.Time) (EIPView, error) {
	if err := s.ensurePool(); err != nil {
		return EIPView{}, err
	}
	tagsJSON, err := encodeJSONObject(eip.Tags)
	if err != nil {
		return EIPView{}, fmt.Errorf("api: marshal eip tags: %w", err)
	}
	metaJSON, err := encodeJSONObject(eip.Metadata)
	if err != nil {
		return EIPView{}, fmt.Errorf("api: marshal eip metadata: %w", err)
	}
	var id uuid.UUID
	err = s.pool.QueryRow(ctx, `
		INSERT INTO eips (
			account_id, provider, region_id, zone_id, external_id, name, status,
			tags, metadata, synced_at, deleted_at, ip_address, bandwidth_mbps,
			billing_type, bind_status, vm_external_id
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7,
			$8::jsonb, $9::jsonb, $10, NULL, $11, $12,
			$13, $14, $15
		)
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
		RETURNING id
	`,
		accountID, string(provider), regionID, eip.ZoneID, eip.ExternalID, eip.Name, eip.Status,
		tagsJSON, metaJSON, syncedAt, eip.IPAddress, eip.BandwidthMbps,
		eip.BillingType, eip.BindStatus, eip.VMExternalID,
	).Scan(&id)
	if err != nil {
		return EIPView{}, fmt.Errorf("api: upsert eip: %w", err)
	}
	v, found, err := s.GetEIP(ctx, id)
	if err != nil {
		return EIPView{}, err
	}
	if !found {
		return EIPView{}, ErrEIPNotFound
	}
	return v, nil
}

func addIPToPublicIPs(ips []string, ip string) []string {
	ip = strings.TrimSpace(ip)
	out := make([]string, 0, len(ips)+1)
	found := false
	for _, existing := range ips {
		trimmed := strings.TrimSpace(existing)
		if trimmed == "" {
			continue
		}
		if trimmed == ip {
			found = true
		}
		out = append(out, trimmed)
	}
	if ip != "" && !found {
		out = append(out, ip)
	}
	return out
}

func removeIPFromPublicIPs(ips []string, ip string) []string {
	ip = strings.TrimSpace(ip)
	out := make([]string, 0, len(ips))
	for _, existing := range ips {
		trimmed := strings.TrimSpace(existing)
		if trimmed == "" || (ip != "" && trimmed == ip) {
			continue
		}
		out = append(out, trimmed)
	}
	return out
}

func (s *PGResourceStore) UpdateEIPAssociation(ctx context.Context, eipID uuid.UUID, vmExternalID, bindStatus string) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("api: begin eip association tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		accountID        uuid.UUID
		regionID         string
		eipExternalID    string
		ipAddress        string
		prevVMExternalID string
	)
	err = tx.QueryRow(ctx, `
		SELECT account_id, region_id, external_id, ip_address, vm_external_id
		FROM eips
		WHERE id = $1 AND deleted_at IS NULL
		FOR UPDATE
	`, eipID).Scan(&accountID, &regionID, &eipExternalID, &ipAddress, &prevVMExternalID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrEIPNotFound
		}
		return fmt.Errorf("api: load eip for association update: %w", err)
	}

	tag, err := tx.Exec(ctx, `
		UPDATE eips
		SET vm_external_id = $2, bind_status = $3, synced_at = NOW()
		WHERE id = $1 AND deleted_at IS NULL
	`, eipID, vmExternalID, bindStatus)
	if err != nil {
		return fmt.Errorf("api: update eip association: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrEIPNotFound
	}

	if bindStatus == "bound" && strings.TrimSpace(vmExternalID) != "" {
		var vmRowID uuid.UUID
		var pubRaw []byte
		err := tx.QueryRow(ctx, `
			SELECT id, public_ips
			FROM vm_instances
			WHERE account_id = $1 AND region_id = $2 AND external_id = $3 AND deleted_at IS NULL
			FOR UPDATE
		`, accountID, regionID, vmExternalID).Scan(&vmRowID, &pubRaw)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("api: load vm for eip associate: %w", err)
		}
		if err == nil {
			var pubIPs []string
			if len(pubRaw) > 0 {
				_ = json.Unmarshal(pubRaw, &pubIPs)
			}
			updatedIPs := addIPToPublicIPs(pubIPs, ipAddress)
			pubJSON, mErr := json.Marshal(updatedIPs)
			if mErr != nil {
				return fmt.Errorf("api: marshal vm public_ips: %w", mErr)
			}
			if _, err := tx.Exec(ctx, `
				UPDATE vm_instances
				SET eip_external_id = $2, public_ips = $3::jsonb, synced_at = NOW()
				WHERE id = $1
			`, vmRowID, eipExternalID, pubJSON); err != nil {
				return fmt.Errorf("api: sync vm on eip associate: %w", err)
			}
		}
	} else {
		type vmTarget struct {
			id      uuid.UUID
			eipExt  string
			pubRaw  []byte
		}
		rows, err := tx.Query(ctx, `
			SELECT id, eip_external_id, public_ips
			FROM vm_instances
			WHERE account_id = $1 AND region_id = $2 AND deleted_at IS NULL
			  AND ((external_id = $3 AND $3 <> '') OR (eip_external_id = $4 AND $4 <> ''))
			FOR UPDATE
		`, accountID, regionID, prevVMExternalID, eipExternalID)
		if err != nil {
			return fmt.Errorf("api: query vm for eip dissociate: %w", err)
		}
		var targets []vmTarget
		for rows.Next() {
			var t vmTarget
			if err := rows.Scan(&t.id, &t.eipExt, &t.pubRaw); err != nil {
				rows.Close()
				return fmt.Errorf("api: scan vm for eip dissociate: %w", err)
			}
			targets = append(targets, t)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("api: iterate vm for eip dissociate: %w", err)
		}
		rows.Close()

		for _, t := range targets {
			var pubIPs []string
			if len(t.pubRaw) > 0 {
				_ = json.Unmarshal(t.pubRaw, &pubIPs)
			}
			updatedIPs := removeIPFromPublicIPs(pubIPs, ipAddress)
			pubJSON, mErr := json.Marshal(updatedIPs)
			if mErr != nil {
				return fmt.Errorf("api: marshal vm public_ips: %w", mErr)
			}
			newEipExt := t.eipExt
			if newEipExt == eipExternalID {
				newEipExt = ""
			}
			if _, err := tx.Exec(ctx, `
				UPDATE vm_instances
				SET eip_external_id = $2, public_ips = $3::jsonb, synced_at = NOW()
				WHERE id = $1
			`, t.id, newEipExt, pubJSON); err != nil {
				return fmt.Errorf("api: sync vm on eip dissociate: %w", err)
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("api: commit eip association tx: %w", err)
	}
	return nil
}

func (s *PGResourceStore) SoftDeleteEIP(ctx context.Context, eipID uuid.UUID, deletedAt time.Time) error {
	return softDeleteResourceRow(ctx, s.pool, "eips", eipID, deletedAt, ErrEIPNotFound)
}

func (s *PGResourceStore) ListSnapshots(ctx context.Context, filter SnapshotListFilter) ([]SnapshotView, int64, error) {
	if err := s.ensurePool(); err != nil {
		return nil, 0, err
	}
	if !filter.AllAccounts && len(filter.AccountIDs) == 0 {
		return []SnapshotView{}, 0, nil
	}

	var extraConds []string
	var extraArgs []any
	if filter.DiskExternalID != "" {
		extraConds = append(extraConds, "sn.disk_external_id = $%d")
		extraArgs = append(extraArgs, filter.DiskExternalID)
	}
	whereSQL, args, nextIdx := buildResourceWhere(
		"sn", filter.ResourceListFilter, extraConds, extraArgs,
		`(sn.name ILIKE $%d ESCAPE '\' OR sn.external_id ILIKE $%d ESCAPE '\' OR sn.disk_external_id ILIKE $%d ESCAPE '\')`, 3,
	)

	total, err := countResourceRows(ctx, s.pool, "snapshots sn JOIN cloud_accounts a ON a.id = sn.account_id", whereSQL, args)
	if err != nil || total == 0 {
		return []SnapshotView{}, total, err
	}

	_, pageSize, offset := normalizePagination(filter.Page, filter.PageSize)
	querySQL := fmt.Sprintf(`
		SELECT sn.id, sn.account_id, COALESCE(a.name, ''), COALESCE(a.group_name, ''),
		       sn.provider, sn.region_id, sn.zone_id, sn.external_id, sn.name, sn.status,
		       sn.disk_external_id, sn.size_gb, sn.created_at_cloud, sn.tags, sn.metadata, sn.synced_at
		FROM snapshots sn
		JOIN cloud_accounts a ON a.id = sn.account_id
		%s
		ORDER BY sn.created_at_cloud DESC NULLS LAST, sn.name ASC, sn.external_id ASC
		LIMIT $%d OFFSET $%d
	`, whereSQL, nextIdx, nextIdx+1)
	args = append(args, pageSize, offset)

	rows, err := s.pool.Query(ctx, querySQL, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("api: list snapshots: %w", err)
	}
	defer rows.Close()

	out := make([]SnapshotView, 0)
	for rows.Next() {
		item, err := scanSnapshotView(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, item)
	}
	return out, total, rows.Err()
}

func (s *PGResourceStore) GetSnapshot(ctx context.Context, id uuid.UUID) (SnapshotView, bool, error) {
	if err := s.ensurePool(); err != nil {
		return SnapshotView{}, false, err
	}
	row := s.pool.QueryRow(ctx, `
		SELECT sn.id, sn.account_id, COALESCE(a.name, ''), COALESCE(a.group_name, ''),
		       sn.provider, sn.region_id, sn.zone_id, sn.external_id, sn.name, sn.status,
		       sn.disk_external_id, sn.size_gb, sn.created_at_cloud, sn.tags, sn.metadata, sn.synced_at
		FROM snapshots sn
		JOIN cloud_accounts a ON a.id = sn.account_id
		WHERE sn.id = $1 AND sn.deleted_at IS NULL
	`, id)
	item, err := scanSnapshotView(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SnapshotView{}, false, nil
		}
		return SnapshotView{}, false, err
	}
	return item, true, nil
}

func (s *PGResourceStore) UpsertSingleSnapshot(ctx context.Context, accountID uuid.UUID, provider cloud.Provider, regionID string, snap cloud.CloudSnapshot, syncedAt time.Time) (SnapshotView, error) {
	if err := s.ensurePool(); err != nil {
		return SnapshotView{}, err
	}
	tagsJSON, err := encodeJSONObject(snap.Tags)
	if err != nil {
		return SnapshotView{}, fmt.Errorf("api: marshal snapshot tags: %w", err)
	}
	metaJSON, err := encodeJSONObject(snap.Metadata)
	if err != nil {
		return SnapshotView{}, fmt.Errorf("api: marshal snapshot metadata: %w", err)
	}
	var id uuid.UUID
	err = s.pool.QueryRow(ctx, `
		INSERT INTO snapshots (
			account_id, provider, region_id, zone_id, external_id, name, status,
			tags, metadata, synced_at, deleted_at, disk_external_id, size_gb, created_at_cloud
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7,
			$8::jsonb, $9::jsonb, $10, NULL, $11, $12, $13
		)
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
		RETURNING id
	`,
		accountID, string(provider), regionID, snap.ZoneID, snap.ExternalID, snap.Name, snap.Status,
		tagsJSON, metaJSON, syncedAt, snap.DiskExternalID, snap.SizeGB, snap.CreatedAtCloud,
	).Scan(&id)
	if err != nil {
		return SnapshotView{}, fmt.Errorf("api: upsert snapshot: %w", err)
	}
	v, found, err := s.GetSnapshot(ctx, id)
	if err != nil {
		return SnapshotView{}, err
	}
	if !found {
		return SnapshotView{}, ErrSnapshotNotFound
	}
	return v, nil
}

func (s *PGResourceStore) SoftDeleteSnapshot(ctx context.Context, snapID uuid.UUID, deletedAt time.Time) error {
	return softDeleteResourceRow(ctx, s.pool, "snapshots", snapID, deletedAt, ErrSnapshotNotFound)
}

func (s *PGResourceStore) ListImages(ctx context.Context, filter ImageListFilter) ([]ImageView, int64, error) {
	if err := s.ensurePool(); err != nil {
		return nil, 0, err
	}
	if !filter.AllAccounts && len(filter.AccountIDs) == 0 {
		return []ImageView{}, 0, nil
	}

	var extraConds []string
	var extraArgs []any
	if filter.OSType != "" {
		extraConds = append(extraConds, "im.os_type = $%d")
		extraArgs = append(extraArgs, filter.OSType)
	}
	if filter.OwnerType != "" {
		extraConds = append(extraConds, "im.owner_type = $%d")
		extraArgs = append(extraArgs, filter.OwnerType)
	}
	whereSQL, args, nextIdx := buildResourceWhere(
		"im", filter.ResourceListFilter, extraConds, extraArgs,
		`(im.name ILIKE $%d ESCAPE '\' OR im.external_id ILIKE $%d ESCAPE '\' OR im.os_type ILIKE $%d ESCAPE '\')`, 3,
	)

	total, err := countResourceRows(ctx, s.pool, "images im JOIN cloud_accounts a ON a.id = im.account_id", whereSQL, args)
	if err != nil || total == 0 {
		return []ImageView{}, total, err
	}

	_, pageSize, offset := normalizePagination(filter.Page, filter.PageSize)
	querySQL := fmt.Sprintf(`
		SELECT im.id, im.account_id, COALESCE(a.name, ''), COALESCE(a.group_name, ''),
		       im.provider, im.region_id, im.zone_id, im.external_id, im.name, im.status,
		       im.os_type, im.os_arch, im.size_gb, im.owner_type, im.tags, im.metadata, im.synced_at
		FROM images im
		JOIN cloud_accounts a ON a.id = im.account_id
		%s
		ORDER BY im.name ASC, im.external_id ASC
		LIMIT $%d OFFSET $%d
	`, whereSQL, nextIdx, nextIdx+1)
	args = append(args, pageSize, offset)

	rows, err := s.pool.Query(ctx, querySQL, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("api: list images: %w", err)
	}
	defer rows.Close()

	out := make([]ImageView, 0)
	for rows.Next() {
		item, err := scanImageView(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, item)
	}
	return out, total, rows.Err()
}

func (s *PGResourceStore) GetImage(ctx context.Context, id uuid.UUID) (ImageView, bool, error) {
	if err := s.ensurePool(); err != nil {
		return ImageView{}, false, err
	}
	row := s.pool.QueryRow(ctx, `
		SELECT im.id, im.account_id, COALESCE(a.name, ''), COALESCE(a.group_name, ''),
		       im.provider, im.region_id, im.zone_id, im.external_id, im.name, im.status,
		       im.os_type, im.os_arch, im.size_gb, im.owner_type, im.tags, im.metadata, im.synced_at
		FROM images im
		JOIN cloud_accounts a ON a.id = im.account_id
		WHERE im.id = $1 AND im.deleted_at IS NULL
	`, id)
	item, err := scanImageView(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ImageView{}, false, nil
		}
		return ImageView{}, false, err
	}
	return item, true, nil
}

func (s *PGResourceStore) SoftDeleteImage(ctx context.Context, imgID uuid.UUID, deletedAt time.Time) error {
	return softDeleteResourceRow(ctx, s.pool, "images", imgID, deletedAt, ErrImageNotFound)
}

func (s *PGResourceStore) ListVPCs(ctx context.Context, filter VPCListFilter) ([]VPCView, int64, error) {
	if err := s.ensurePool(); err != nil {
		return nil, 0, err
	}
	if !filter.AllAccounts && len(filter.AccountIDs) == 0 {
		return []VPCView{}, 0, nil
	}

	whereSQL, args, nextIdx := buildResourceWhere(
		"v", filter.ResourceListFilter, nil, nil,
		`(v.name ILIKE $%d ESCAPE '\' OR v.external_id ILIKE $%d ESCAPE '\' OR v.cidr_block ILIKE $%d ESCAPE '\')`, 3,
	)

	total, err := countResourceRows(ctx, s.pool, "vpcs v JOIN cloud_accounts a ON a.id = v.account_id", whereSQL, args)
	if err != nil || total == 0 {
		return []VPCView{}, total, err
	}

	_, pageSize, offset := normalizePagination(filter.Page, filter.PageSize)
	querySQL := fmt.Sprintf(`
		SELECT v.id, v.account_id, COALESCE(a.name, ''), COALESCE(a.group_name, ''),
		       v.provider, v.region_id, v.zone_id, v.external_id, v.name, v.status,
		       v.cidr_block, v.is_default, COALESCE(vmc.cnt, 0) AS vm_count,
		       v.tags, v.metadata, v.synced_at
		FROM vpcs v
		JOIN cloud_accounts a ON a.id = v.account_id
		LEFT JOIN (
			SELECT account_id, region_id, vpc_external_id, COUNT(*)::int AS cnt
			FROM vm_instances
			WHERE deleted_at IS NULL AND vpc_external_id <> ''
			GROUP BY account_id, region_id, vpc_external_id
		) vmc ON vmc.account_id = v.account_id
		     AND vmc.region_id = v.region_id
		     AND vmc.vpc_external_id = v.external_id
		%s
		ORDER BY v.is_default DESC, v.name ASC, v.external_id ASC
		LIMIT $%d OFFSET $%d
	`, whereSQL, nextIdx, nextIdx+1)
	args = append(args, pageSize, offset)

	rows, err := s.pool.Query(ctx, querySQL, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("api: list vpcs: %w", err)
	}
	defer rows.Close()

	out := make([]VPCView, 0)
	accountSet := make(map[uuid.UUID]struct{})
	vpcExtSet := make(map[string]struct{})
	for rows.Next() {
		item, err := scanVPCView(rows)
		if err != nil {
			return nil, 0, err
		}
		item.Subnets = []SubnetView{}
		accountSet[item.AccountID] = struct{}{}
		vpcExtSet[item.ExternalID] = struct{}{}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("api: iterate vpcs: %w", err)
	}
	if len(out) == 0 {
		return out, total, nil
	}

	accountIDs := make([]uuid.UUID, 0, len(accountSet))
	for id := range accountSet {
		accountIDs = append(accountIDs, id)
	}
	vpcExts := make([]string, 0, len(vpcExtSet))
	for ext := range vpcExtSet {
		vpcExts = append(vpcExts, ext)
	}

	subRows, err := s.pool.Query(ctx, `
		SELECT s.id, s.account_id, s.provider, s.region_id, s.zone_id, s.external_id,
		       s.vpc_external_id, s.name, s.status, s.cidr_block, s.available_ip_count,
		       s.is_default, COALESCE(vmc.cnt, 0) AS vm_count, s.tags, s.synced_at
		FROM subnets s
		LEFT JOIN (
			SELECT account_id, region_id, subnet_external_id, COUNT(*)::int AS cnt
			FROM vm_instances
			WHERE deleted_at IS NULL AND subnet_external_id <> ''
			GROUP BY account_id, region_id, subnet_external_id
		) vmc ON vmc.account_id = s.account_id
		     AND vmc.region_id = s.region_id
		     AND vmc.subnet_external_id = s.external_id
		WHERE s.deleted_at IS NULL AND s.account_id = ANY($1) AND s.vpc_external_id = ANY($2)
		ORDER BY s.name ASC, s.external_id ASC
	`, accountIDs, vpcExts)
	if err != nil {
		return nil, 0, fmt.Errorf("api: list vpc subnets: %w", err)
	}
	defer subRows.Close()

	type vpcKey struct {
		accountID uuid.UUID
		regionID  string
		vpcExtID  string
	}
	byVPC := make(map[vpcKey][]SubnetView, len(out))
	for subRows.Next() {
		sub, err := scanSubnetView(subRows)
		if err != nil {
			return nil, 0, err
		}
		k := vpcKey{accountID: sub.AccountID, regionID: sub.RegionID, vpcExtID: sub.VpcExternalID}
		byVPC[k] = append(byVPC[k], sub)
	}
	if err := subRows.Err(); err != nil {
		return nil, 0, fmt.Errorf("api: iterate vpc subnets: %w", err)
	}

	for i := range out {
		k := vpcKey{accountID: out[i].AccountID, regionID: out[i].RegionID, vpcExtID: out[i].ExternalID}
		if subs := byVPC[k]; len(subs) > 0 {
			out[i].Subnets = subs
		}
	}
	return out, total, nil
}

func buildResourceWhere(
	alias string,
	f ResourceListFilter,
	extraCondTmpls []string,
	extraArgs []any,
	qFormat string,
	qParamRepeat int,
) (string, []any, int) {
	conditions := []string{alias + ".deleted_at IS NULL"}
	var args []any
	argIdx := 1

	if !f.AllAccounts {
		conditions = append(conditions, fmt.Sprintf("%s.account_id = ANY($%d)", alias, argIdx))
		args = append(args, f.AccountIDs)
		argIdx++
	}
	if f.Provider != "" {
		conditions = append(conditions, fmt.Sprintf("%s.provider = $%d", alias, argIdx))
		args = append(args, string(f.Provider))
		argIdx++
	}
	if f.AccountID != nil {
		conditions = append(conditions, fmt.Sprintf("%s.account_id = $%d", alias, argIdx))
		args = append(args, *f.AccountID)
		argIdx++
	}
	if f.RegionID != "" {
		conditions = append(conditions, fmt.Sprintf("%s.region_id = $%d", alias, argIdx))
		args = append(args, f.RegionID)
		argIdx++
	}
	if f.Status != "" {
		conditions = append(conditions, fmt.Sprintf("%s.status = $%d", alias, argIdx))
		args = append(args, f.Status)
		argIdx++
	}
	if f.GroupName != "" {
		conditions = append(conditions, fmt.Sprintf("a.group_name = $%d", argIdx))
		args = append(args, f.GroupName)
		argIdx++
	}

	argCursor := 0
	for _, tmpl := range extraCondTmpls {
		if strings.Contains(tmpl, "%d") {
			conditions = append(conditions, fmt.Sprintf(tmpl, argIdx))
			args = append(args, extraArgs[argCursor])
			argCursor++
			argIdx++
		} else {
			conditions = append(conditions, tmpl)
		}
	}

	if f.Q != "" && qFormat != "" {
		pattern := "%" + escapeSQLILIKE(f.Q) + "%"
		placeholders := make([]any, qParamRepeat)
		for i := range placeholders {
			placeholders[i] = argIdx
		}
		conditions = append(conditions, fmt.Sprintf(qFormat, placeholders...))
		args = append(args, pattern)
		argIdx++
	}

	return "WHERE " + strings.Join(conditions, " AND "), args, argIdx
}

func countResourceRows(ctx context.Context, pool *pgxpool.Pool, fromSQL, whereSQL string, args []any) (int64, error) {
	query := fmt.Sprintf("SELECT COUNT(*) FROM %s %s", fromSQL, whereSQL)
	var total int64
	if err := pool.QueryRow(ctx, query, args...).Scan(&total); err != nil {
		return 0, fmt.Errorf("api: count %s: %w", fromSQL, err)
	}
	return total, nil
}

func normalizePagination(page, pageSize int) (int, int, int) {
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = defaultVMPageSize
	}
	if pageSize > maxVMPageSize {
		pageSize = maxVMPageSize
	}
	return page, pageSize, (page - 1) * pageSize
}

func softDeleteResourceRow(ctx context.Context, pool *pgxpool.Pool, table string, id uuid.UUID, deletedAt time.Time, notFoundErr error) error {
	if pool == nil {
		return errors.New("api: database pool is not initialized")
	}
	tag, err := pool.Exec(ctx, fmt.Sprintf(`
		UPDATE %s
		SET deleted_at = $2, synced_at = $2
		WHERE id = $1 AND deleted_at IS NULL
	`, table), id, deletedAt)
	if err != nil {
		return fmt.Errorf("api: soft delete %s: %w", table, err)
	}
	if tag.RowsAffected() == 0 {
		return notFoundErr
	}
	return nil
}

func scanDiskView(scanner interface{ Scan(dest ...any) error }) (DiskView, error) {
	var v DiskView
	var prov string
	var tagsRaw, metaRaw []byte
	err := scanner.Scan(
		&v.ID, &v.AccountID, &v.AccountName, &v.GroupName,
		&prov, &v.RegionID, &v.ZoneID, &v.ExternalID, &v.Name, &v.Status,
		&v.DiskType, &v.SizeGB, &v.IsSystem, &v.AttachStatus, &v.VMExternalID,
		&v.VMID, &v.VMName, &v.DeleteWithInstance, &v.IOPS, &v.ThroughputMbps,
		&tagsRaw, &metaRaw, &v.SyncedAt,
	)
	if err != nil {
		return DiskView{}, fmt.Errorf("api: scan disk: %w", err)
	}
	v.Provider = cloud.Provider(prov)
	v.Tags = decodeJSONStringMap(tagsRaw)
	v.Metadata = decodeJSONAnyMap(metaRaw)
	return v, nil
}

func scanSecurityGroupView(scanner interface{ Scan(dest ...any) error }) (SecurityGroupView, error) {
	var v SecurityGroupView
	var prov string
	var rulesRaw, tagsRaw, metaRaw []byte
	err := scanner.Scan(
		&v.ID, &v.AccountID, &v.AccountName, &v.GroupName,
		&prov, &v.RegionID, &v.ZoneID, &v.ExternalID, &v.Name, &v.Status,
		&v.VpcExternalID, &v.Description, &rulesRaw, &tagsRaw, &metaRaw, &v.SyncedAt,
	)
	if err != nil {
		return SecurityGroupView{}, fmt.Errorf("api: scan security_group: %w", err)
	}
	v.Provider = cloud.Provider(prov)
	v.Rules = decodeSecRulesSlice(rulesRaw)
	v.Tags = decodeJSONStringMap(tagsRaw)
	v.Metadata = decodeJSONAnyMap(metaRaw)
	return v, nil
}

func scanEIPView(scanner interface{ Scan(dest ...any) error }) (EIPView, error) {
	var v EIPView
	var prov string
	var tagsRaw, metaRaw []byte
	err := scanner.Scan(
		&v.ID, &v.AccountID, &v.AccountName, &v.GroupName,
		&prov, &v.RegionID, &v.ZoneID, &v.ExternalID, &v.Name, &v.Status,
		&v.IPAddress, &v.BandwidthMbps, &v.BillingType, &v.BindStatus, &v.VMExternalID,
		&v.VMID, &v.VMName, &tagsRaw, &metaRaw, &v.SyncedAt,
	)
	if err != nil {
		return EIPView{}, fmt.Errorf("api: scan eip: %w", err)
	}
	v.Provider = cloud.Provider(prov)
	v.Tags = decodeJSONStringMap(tagsRaw)
	v.Metadata = decodeJSONAnyMap(metaRaw)
	return v, nil
}

func scanSnapshotView(scanner interface{ Scan(dest ...any) error }) (SnapshotView, error) {
	var v SnapshotView
	var prov string
	var tagsRaw, metaRaw []byte
	err := scanner.Scan(
		&v.ID, &v.AccountID, &v.AccountName, &v.GroupName,
		&prov, &v.RegionID, &v.ZoneID, &v.ExternalID, &v.Name, &v.Status,
		&v.DiskExternalID, &v.SizeGB, &v.CreatedAtCloud, &tagsRaw, &metaRaw, &v.SyncedAt,
	)
	if err != nil {
		return SnapshotView{}, fmt.Errorf("api: scan snapshot: %w", err)
	}
	v.Provider = cloud.Provider(prov)
	v.Tags = decodeJSONStringMap(tagsRaw)
	v.Metadata = decodeJSONAnyMap(metaRaw)
	return v, nil
}

func scanImageView(scanner interface{ Scan(dest ...any) error }) (ImageView, error) {
	var v ImageView
	var prov string
	var tagsRaw, metaRaw []byte
	err := scanner.Scan(
		&v.ID, &v.AccountID, &v.AccountName, &v.GroupName,
		&prov, &v.RegionID, &v.ZoneID, &v.ExternalID, &v.Name, &v.Status,
		&v.OSType, &v.OSArch, &v.SizeGB, &v.OwnerType, &tagsRaw, &metaRaw, &v.SyncedAt,
	)
	if err != nil {
		return ImageView{}, fmt.Errorf("api: scan image: %w", err)
	}
	v.Provider = cloud.Provider(prov)
	v.Tags = decodeJSONStringMap(tagsRaw)
	v.Metadata = decodeJSONAnyMap(metaRaw)
	return v, nil
}

func scanVPCView(scanner interface{ Scan(dest ...any) error }) (VPCView, error) {
	var v VPCView
	var prov string
	var tagsRaw, metaRaw []byte
	err := scanner.Scan(
		&v.ID, &v.AccountID, &v.AccountName, &v.GroupName,
		&prov, &v.RegionID, &v.ZoneID, &v.ExternalID, &v.Name, &v.Status,
		&v.CidrBlock, &v.IsDefault, &v.VMCount, &tagsRaw, &metaRaw, &v.SyncedAt,
	)
	if err != nil {
		return VPCView{}, fmt.Errorf("api: scan vpc: %w", err)
	}
	v.Provider = cloud.Provider(prov)
	v.Tags = decodeJSONStringMap(tagsRaw)
	v.Metadata = decodeJSONAnyMap(metaRaw)
	return v, nil
}

func scanSubnetView(scanner interface{ Scan(dest ...any) error }) (SubnetView, error) {
	var v SubnetView
	var prov string
	var tagsRaw []byte
	err := scanner.Scan(
		&v.ID, &v.AccountID, &prov, &v.RegionID, &v.ZoneID, &v.ExternalID,
		&v.VpcExternalID, &v.Name, &v.Status, &v.CidrBlock, &v.AvailableIPCount,
		&v.IsDefault, &v.VMCount, &tagsRaw, &v.SyncedAt,
	)
	if err != nil {
		return SubnetView{}, fmt.Errorf("api: scan subnet: %w", err)
	}
	v.Provider = cloud.Provider(prov)
	v.Tags = decodeJSONStringMap(tagsRaw)
	return v, nil
}
