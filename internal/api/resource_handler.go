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
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/oswald/cloudex/internal/audit"
	"github.com/oswald/cloudex/internal/auth"
	"github.com/oswald/cloudex/internal/cloud"
	"github.com/oswald/cloudex/internal/crypto"
	"github.com/oswald/cloudex/internal/syncer"
	"yunion.io/x/cloudmux/pkg/cloudprovider"
)

// ResourceSyncer abstracts post-operation single-region sync triggering and account rate limiting.
type ResourceSyncer interface {
	TriggerRegionSync(ctx context.Context, accountID uuid.UUID, regionID string, source string) (uuid.UUID, error)
	Limiter() *syncer.AccountLimiter
}

var _ ResourceSyncer = (*syncer.Engine)(nil)

// ResourceHandler exposes associated cloud resource management APIs (disks, security groups,
// EIPs, snapshots, custom images, and read-only VPCs/subnets).
type ResourceHandler struct {
	store      ResourceStore
	cipher     *crypto.Cipher
	factory    cloud.AdapterFactory
	syncer     ResourceSyncer
	limiter    *syncer.AccountLimiter
	authorizer *auth.Authorizer
	audit      audit.Recorder

	lockMu        sync.Mutex
	inflightLocks map[string]struct{}
}

type activeVMOperationStore interface {
	GetActiveVMOperation(ctx context.Context, vmID uuid.UUID) (VMOperationRecord, bool, error)
}

type vmExternalIDLookupStore interface {
	FindVMIDByExternalID(ctx context.Context, accountID uuid.UUID, regionID, vmExternalID string) (uuid.UUID, bool, error)
}

// NewResourceHandler constructs a ResourceHandler.
func NewResourceHandler(
	store ResourceStore,
	cipher *crypto.Cipher,
	factory cloud.AdapterFactory,
	syncRunner ResourceSyncer,
	authorizer *auth.Authorizer,
	recorder audit.Recorder,
) *ResourceHandler {
	var limiter *syncer.AccountLimiter
	if syncRunner != nil {
		limiter = syncRunner.Limiter()
	}
	return &ResourceHandler{
		store:         store,
		cipher:        cipher,
		factory:       factory,
		syncer:        syncRunner,
		limiter:       limiter,
		authorizer:    authorizer,
		audit:         recorder,
		inflightLocks: make(map[string]struct{}),
	}
}

type createDiskRequest struct {
	AccountID      uuid.UUID         `json:"account_id"`
	RegionID       string            `json:"region_id"`
	ZoneID         string            `json:"zone_id"`
	Name           string            `json:"name"`
	DiskType       string            `json:"disk_type"`
	SizeGB         int               `json:"size_gb"`
	IOPS           int               `json:"iops"`
	ThroughputMbps int               `json:"throughput_mbps"`
	SnapshotID     string            `json:"snapshot_id"`
	ImageID        string            `json:"image_id"`
	ProjectID      string            `json:"project_id"`
	Description    string            `json:"description"`
	Tags           map[string]string `json:"tags"`
}

type attachDiskRequest struct {
	VMID         *uuid.UUID `json:"vm_id"`
	VMExternalID string     `json:"vm_external_id"`
}

type resizeDiskRequest struct {
	SizeGB    int `json:"size_gb"`
	NewSizeGB int `json:"new_size_gb"`
}

type securityGroupRuleInput struct {
	ID          string `json:"id,omitempty"`
	Direction   string `json:"direction"`
	Action      string `json:"action"`
	Protocol    string `json:"protocol"`
	Ports       string `json:"ports,omitempty"`
	FromPort    *int   `json:"from_port,omitempty"`
	ToPort      *int   `json:"to_port,omitempty"`
	CIDR        string `json:"cidr"`
	Priority    int    `json:"priority,omitempty"`
	Description string `json:"description,omitempty"`
}

type updateSecurityGroupRulesRequest struct {
	Mode  string                   `json:"mode,omitempty"`
	Rules []securityGroupRuleInput `json:"rules"`
}

type setVMSecurityGroupsRequest struct {
	SecurityGroupIDs         []string `json:"security_group_ids"`
	SecurityGroupExternalIDs []string `json:"security_group_external_ids"`
}

type allocateEIPRequest struct {
	AccountID     uuid.UUID         `json:"account_id"`
	RegionID      string            `json:"region_id"`
	Name          string            `json:"name"`
	BandwidthMbps int               `json:"bandwidth_mbps"`
	ChargeType    string            `json:"charge_type"`
	ProjectID     string            `json:"project_id"`
	Tags          map[string]string `json:"tags"`
}

type associateEIPRequest struct {
	VMID         *uuid.UUID `json:"vm_id"`
	VMExternalID string     `json:"vm_external_id"`
}

type replaceVMPublicIPRequest struct {
	ReleaseOld *bool `json:"release_old,omitempty"`
}

type replaceVMPublicIPResponse struct {
	VMID           uuid.UUID  `json:"vm_id"`
	OldIP          string     `json:"old_ip"`
	OldEIPID       *uuid.UUID `json:"old_eip_id,omitempty"`
	NewIP          string     `json:"new_ip"`
	NewEIP         EIPView    `json:"new_eip"`
	ReleasedOld    bool       `json:"released_old"`
	ReleaseWarning string     `json:"release_warning,omitempty"`
}

type createSnapshotRequest struct {
	AccountID      uuid.UUID         `json:"account_id"`
	RegionID       string            `json:"region_id"`
	DiskID         *uuid.UUID        `json:"disk_id"`
	DiskExternalID string            `json:"disk_external_id"`
	Name           string            `json:"name"`
	Description    string            `json:"description"`
	Tags           map[string]string `json:"tags"`
}

type localPersistError struct {
	err error
}

func (e *localPersistError) Error() string { return e.err.Error() }
func (e *localPersistError) Unwrap() error { return e.err }

// ListDisks handles GET /api/v1/disks (supporting orphan_only=true).
func (h *ResourceHandler) ListDisks(w http.ResponseWriter, r *http.Request) {
	base, ok := h.parseResourceListFilter(w, r)
	if !ok {
		return
	}
	orphanOnly := false
	if rawOrphan := strings.TrimSpace(r.URL.Query().Get("orphan_only")); rawOrphan != "" {
		parsed, err := strconv.ParseBool(rawOrphan)
		if err != nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "orphan_only must be a boolean", nil)
			return
		}
		orphanOnly = parsed
	}
	items, total, err := h.store.ListDisks(r.Context(), DiskListFilter{
		ResourceListFilter: base,
		OrphanOnly:         orphanOnly,
	})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list disks", nil)
		return
	}
	writePaginatedList(w, items, base.Page, base.PageSize, total)
}

// CreateDisk handles POST /api/v1/disks.
func (h *ResourceHandler) CreateDisk(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.requireWritePrincipal(w, r)
	if !ok {
		return
	}
	var req createDiskRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	req.RegionID = strings.TrimSpace(req.RegionID)
	req.ZoneID = strings.TrimSpace(req.ZoneID)
	req.Name = strings.TrimSpace(req.Name)
	if req.AccountID == uuid.Nil || req.RegionID == "" || req.Name == "" || req.SizeGB <= 0 {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "account_id, region_id, name, and positive size_gb are required", nil)
		return
	}
	if req.IOPS < 0 || req.ThroughputMbps < 0 {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "iops and throughput_mbps cannot be negative", nil)
		return
	}
	cleanTags, err := validateTagsMap(req.Tags)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	acc, ok := h.requireAuthorizedAccountWrite(w, r, principal, req.AccountID, "disks")
	if !ok {
		return
	}

	params := map[string]any{
		"account_id": acc.ID.String(),
		"region_id":  req.RegionID,
		"zone_id":    req.ZoneID,
		"name":       req.Name,
		"disk_type":  strings.TrimSpace(req.DiskType),
		"size_gb":    req.SizeGB,
	}
	var created DiskView
	if !h.executeResourceWrite(w, r, principal, acc, req.RegionID, "DISK_NOT_FOUND", "disk.create", "disk", "", params,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			d, err := reg.CreateDisk(ctx, cloud.CreateDiskOptions{
				ZoneID:         req.ZoneID,
				Name:           req.Name,
				DiskType:       strings.TrimSpace(req.DiskType),
				SizeGB:         req.SizeGB,
				IOPS:           req.IOPS,
				ThroughputMbps: req.ThroughputMbps,
				SnapshotID:     strings.TrimSpace(req.SnapshotID),
				ImageID:        strings.TrimSpace(req.ImageID),
				ProjectID:      strings.TrimSpace(req.ProjectID),
				Description:    strings.TrimSpace(req.Description),
				Tags:           cleanTags,
			})
			if err != nil {
				return "", err
			}
			if d.RegionID == "" {
				d.RegionID = req.RegionID
			}
			if d.AttachStatus == "" && d.VMExternalID == "" {
				d.AttachStatus = "available"
			}
			saved, dbErr := h.store.UpsertSingleDisk(context.Background(), acc.ID, acc.Provider, req.RegionID, d, time.Now().UTC())
			if dbErr != nil {
				return "", &localPersistError{err: dbErr}
			}
			created = saved
			return saved.ID.String(), nil
		},
	) {
		return
	}
	WriteJSON(w, http.StatusCreated, created)
}

// AttachDisk handles POST /api/v1/disks/{id}/attach.
func (h *ResourceHandler) AttachDisk(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.requireWritePrincipal(w, r)
	if !ok {
		return
	}
	diskID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid disk id", nil)
		return
	}
	var req attachDiskRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	disk, found, err := h.store.GetDisk(r.Context(), diskID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load disk", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "DISK_NOT_FOUND", "disk not found", nil)
		return
	}
	acc, ok := h.requireAuthorizedAccountWrite(w, r, principal, disk.AccountID, "disks")
	if !ok {
		return
	}
	release, ok := h.acquireResourceLockOrRespond(w, "disk:"+disk.ID.String(), "该云盘正在执行变更操作，请等待完成后重试")
	if !ok {
		return
	}
	defer release()
	if disk.VMExternalID != "" {
		WriteError(w, http.StatusConflict, "INVALID_DISK_STATE", "disk is already attached to a VM", nil)
		return
	}

	targetVMID, vmExternalID, fail := h.resolveTargetVM(r.Context(), disk.AccountID, disk.RegionID, req.VMID, req.VMExternalID)
	if fail != nil {
		WriteError(w, fail.status, fail.code, fail.message, nil)
		return
	}
	if !h.checkActiveVMOperationConflict(r.Context(), w, targetVMID, "attach_disk") {
		return
	}

	params := map[string]any{
		"disk_external_id": disk.ExternalID,
		"vm_external_id":   vmExternalID,
	}
	if !h.executeResourceWrite(w, r, principal, acc, disk.RegionID, "DISK_NOT_FOUND", "disk.attach", "disk", disk.ID.String(), params,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			if err := reg.AttachDisk(ctx, disk.ExternalID, vmExternalID); err != nil {
				return disk.ID.String(), err
			}
			if dbErr := h.store.UpdateDiskAttachment(context.Background(), disk.ID, vmExternalID, "attached"); dbErr != nil {
				return disk.ID.String(), &localPersistError{err: dbErr}
			}
			return disk.ID.String(), nil
		},
	) {
		return
	}
	updated, _, err := h.store.GetDisk(r.Context(), disk.ID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to reload disk", nil)
		return
	}
	WriteJSON(w, http.StatusOK, updated)
}

// DetachDisk handles POST /api/v1/disks/{id}/detach.
func (h *ResourceHandler) DetachDisk(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.requireWritePrincipal(w, r)
	if !ok {
		return
	}
	diskID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid disk id", nil)
		return
	}
	var req struct{}
	if err := decodeOptionalStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	disk, found, err := h.store.GetDisk(r.Context(), diskID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load disk", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "DISK_NOT_FOUND", "disk not found", nil)
		return
	}
	acc, ok := h.requireAuthorizedAccountWrite(w, r, principal, disk.AccountID, "disks")
	if !ok {
		return
	}
	release, ok := h.acquireResourceLockOrRespond(w, "disk:"+disk.ID.String(), "该云盘正在执行变更操作，请等待完成后重试")
	if !ok {
		return
	}
	defer release()
	if disk.IsSystem {
		WriteError(w, http.StatusConflict, "INVALID_DISK_STATE", "system disk cannot be detached", nil)
		return
	}
	if disk.VMExternalID == "" {
		WriteError(w, http.StatusConflict, "INVALID_DISK_STATE", "disk is not attached to any VM", nil)
		return
	}
	if !h.checkActiveVMOperationConflictByExternalID(r.Context(), w, disk.AccountID, disk.RegionID, disk.VMExternalID, "detach_disk") {
		return
	}

	params := map[string]any{
		"disk_external_id": disk.ExternalID,
		"vm_external_id":   disk.VMExternalID,
	}
	if !h.executeResourceWrite(w, r, principal, acc, disk.RegionID, "DISK_NOT_FOUND", "disk.detach", "disk", disk.ID.String(), params,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			if err := reg.DetachDisk(ctx, disk.ExternalID, disk.VMExternalID); err != nil {
				return disk.ID.String(), err
			}
			if dbErr := h.store.UpdateDiskAttachment(context.Background(), disk.ID, "", "available"); dbErr != nil {
				return disk.ID.String(), &localPersistError{err: dbErr}
			}
			return disk.ID.String(), nil
		},
	) {
		return
	}
	updated, _, err := h.store.GetDisk(r.Context(), disk.ID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to reload disk", nil)
		return
	}
	WriteJSON(w, http.StatusOK, updated)
}

// ResizeDisk handles POST /api/v1/disks/{id}/resize.
func (h *ResourceHandler) ResizeDisk(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.requireWritePrincipal(w, r)
	if !ok {
		return
	}
	diskID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid disk id", nil)
		return
	}
	var req resizeDiskRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	targetSize := req.SizeGB
	if targetSize == 0 {
		targetSize = req.NewSizeGB
	} else if req.NewSizeGB != 0 && req.NewSizeGB != req.SizeGB {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "conflicting size_gb and new_size_gb values", nil)
		return
	}
	if targetSize <= 0 {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "positive size_gb is required", nil)
		return
	}

	disk, found, err := h.store.GetDisk(r.Context(), diskID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load disk", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "DISK_NOT_FOUND", "disk not found", nil)
		return
	}
	acc, ok := h.requireAuthorizedAccountWrite(w, r, principal, disk.AccountID, "disks")
	if !ok {
		return
	}
	release, ok := h.acquireResourceLockOrRespond(w, "disk:"+disk.ID.String(), "该云盘正在执行变更操作，请等待完成后重试")
	if !ok {
		return
	}
	defer release()
	if targetSize <= disk.SizeGB {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", fmt.Sprintf("new size_gb (%d) must be greater than current size_gb (%d)", targetSize, disk.SizeGB), nil)
		return
	}
	if !h.checkActiveVMOperationConflictByExternalID(r.Context(), w, disk.AccountID, disk.RegionID, disk.VMExternalID, "resize_disk") {
		return
	}

	params := map[string]any{
		"disk_external_id": disk.ExternalID,
		"old_size_gb":      disk.SizeGB,
		"new_size_gb":      targetSize,
	}
	if !h.executeResourceWrite(w, r, principal, acc, disk.RegionID, "DISK_NOT_FOUND", "disk.resize", "disk", disk.ID.String(), params,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			if err := reg.ResizeDisk(ctx, disk.ExternalID, targetSize); err != nil {
				return disk.ID.String(), err
			}
			if dbErr := h.store.UpdateDiskSize(context.Background(), disk.ID, targetSize); dbErr != nil {
				return disk.ID.String(), &localPersistError{err: dbErr}
			}
			return disk.ID.String(), nil
		},
	) {
		return
	}
	updated, _, err := h.store.GetDisk(r.Context(), disk.ID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to reload disk", nil)
		return
	}
	WriteJSON(w, http.StatusOK, updated)
}

// DeleteDisk handles DELETE /api/v1/disks/{id}.
func (h *ResourceHandler) DeleteDisk(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.requireWritePrincipal(w, r)
	if !ok {
		return
	}
	diskID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid disk id", nil)
		return
	}
	disk, found, err := h.store.GetDisk(r.Context(), diskID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load disk", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "DISK_NOT_FOUND", "disk not found", nil)
		return
	}
	acc, ok := h.requireAuthorizedAccountWrite(w, r, principal, disk.AccountID, "disks")
	if !ok {
		return
	}
	release, ok := h.acquireResourceLockOrRespond(w, "disk:"+disk.ID.String(), "该云盘正在执行变更操作，请等待完成后重试")
	if !ok {
		return
	}
	defer release()
	if disk.IsSystem {
		WriteError(w, http.StatusConflict, "INVALID_DISK_STATE", "system disk cannot be deleted directly", nil)
		return
	}
	if disk.VMExternalID != "" {
		WriteError(w, http.StatusConflict, "INVALID_DISK_STATE", "attached disk must be detached before deletion", nil)
		return
	}

	params := map[string]any{"disk_external_id": disk.ExternalID, "name": disk.Name}
	if !h.executeResourceWrite(w, r, principal, acc, disk.RegionID, "DISK_NOT_FOUND", "disk.delete", "disk", disk.ID.String(), params,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			if err := reg.DeleteDisk(ctx, disk.ExternalID); err != nil {
				return disk.ID.String(), err
			}
			if dbErr := h.store.SoftDeleteDisk(context.Background(), disk.ID, time.Now().UTC()); dbErr != nil {
				return disk.ID.String(), &localPersistError{err: dbErr}
			}
			return disk.ID.String(), nil
		},
	) {
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": disk.ID})
}

// ListSecurityGroups handles GET /api/v1/security-groups.
func (h *ResourceHandler) ListSecurityGroups(w http.ResponseWriter, r *http.Request) {
	base, ok := h.parseResourceListFilter(w, r)
	if !ok {
		return
	}
	items, total, err := h.store.ListSecurityGroups(r.Context(), SecurityGroupListFilter{
		ResourceListFilter: base,
		VpcExternalID:      strings.TrimSpace(r.URL.Query().Get("vpc_external_id")),
	})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list security groups", nil)
		return
	}
	writePaginatedList(w, items, base.Page, base.PageSize, total)
}

// GetSecurityGroup handles GET /api/v1/security-groups/{id}.
func (h *ResourceHandler) GetSecurityGroup(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "resource service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	sgID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid security group id", nil)
		return
	}
	sg, found, err := h.store.GetSecurityGroup(r.Context(), sgID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load security group", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "SECURITY_GROUP_NOT_FOUND", "security group not found", nil)
		return
	}
	allowed, err := h.authorizer.CanAccessAccount(r.Context(), principal, sg.AccountID, false)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to evaluate permissions", nil)
		return
	}
	if !allowed {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for this security group", nil)
		return
	}
	WriteJSON(w, http.StatusOK, sg)
}

// UpdateSecurityGroupRules handles PUT /api/v1/security-groups/{id}/rules with strict pre-cloud validation.
func (h *ResourceHandler) UpdateSecurityGroupRules(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.requireWritePrincipal(w, r)
	if !ok {
		return
	}
	sgID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid security group id", nil)
		return
	}

	sg, found, err := h.store.GetSecurityGroup(r.Context(), sgID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load security group", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "SECURITY_GROUP_NOT_FOUND", "security group not found", nil)
		return
	}
	acc, ok := h.requireAuthorizedAccountWrite(w, r, principal, sg.AccountID, "security_groups")
	if !ok {
		return
	}

	var req updateSecurityGroupRulesRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	if req.Rules == nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "rules array is required", nil)
		return
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "replace"
	}
	if (mode == "add" || mode == "delete" || mode == "remove") && len(req.Rules) == 0 {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", fmt.Sprintf("rules must be non-empty when mode is %q", mode), nil)
		return
	}

	validated := make([]cloud.SecurityGroupRule, 0, len(req.Rules))
	for i, rawRule := range req.Rules {
		norm, valErr := validateAndNormalizeSecGroupRule(rawRule)
		if valErr != nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", fmt.Sprintf("rule[%d]: %s", i, valErr.Error()), nil)
			return
		}
		if sg.Provider == cloud.ProviderAWS && norm.Action == "deny" {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "AWS security groups only support allow rules", nil)
			return
		}
		validated = append(validated, norm)
	}

	desiredRules, err := applySecGroupRuleMode(sg.Rules, validated, mode)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	if sg.Provider == cloud.ProviderGoogle && len(desiredRules) == 0 {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "GCP security groups require at least one rule to remain attached to their network tag", nil)
		return
	}

	release, ok := h.acquireResourceLockOrRespond(w, "sg:"+sg.ID.String(), "该安全组正在更新规则，请等待完成后重试")
	if !ok {
		return
	}
	defer release()

	params := map[string]any{
		"security_group_external_id": sg.ExternalID,
		"mode":                       mode,
		"rule_count":                 len(desiredRules),
		"rules":                      desiredRules,
	}
	if !h.executeResourceWrite(w, r, principal, acc, sg.RegionID, "SECURITY_GROUP_NOT_FOUND", "security_group.rules.update", "security_group", sg.ID.String(), params,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			if err := reg.SyncSecurityGroupRules(ctx, sg.ExternalID, desiredRules); err != nil {
				return sg.ID.String(), err
			}
			if dbErr := h.store.UpdateSecurityGroupRules(context.Background(), sg.ID, desiredRules, time.Now().UTC()); dbErr != nil {
				return sg.ID.String(), &localPersistError{err: dbErr}
			}
			return sg.ID.String(), nil
		},
	) {
		return
	}
	updated, _, err := h.store.GetSecurityGroup(r.Context(), sg.ID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to reload security group", nil)
		return
	}
	WriteJSON(w, http.StatusOK, updated)
}

// SetVMSecurityGroups handles PUT /api/v1/vms/{id}/security-groups.
func (h *ResourceHandler) SetVMSecurityGroups(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.requireWritePrincipal(w, r)
	if !ok {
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
	acc, ok := h.requireAuthorizedAccountWrite(w, r, principal, vm.AccountID, "security_groups")
	if !ok {
		return
	}

	var req setVMSecurityGroupsRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	if req.SecurityGroupIDs == nil && req.SecurityGroupExternalIDs == nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "security_group_ids is required", nil)
		return
	}

	externalIDs, fail := h.resolveVMSecurityGroupExternalIDs(r.Context(), vm, req)
	if fail != nil {
		WriteError(w, fail.status, fail.code, fail.message, nil)
		return
	}
	if vm.Provider == cloud.ProviderAzure && len(externalIDs) != 1 {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", fmt.Sprintf("azure supports exactly 1 security group per VM, got %d", len(externalIDs)), nil)
		return
	}
	if vm.Provider == cloud.ProviderAWS && len(externalIDs) == 0 {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "aws requires at least 1 security group per VM", nil)
		return
	}

	release, ok := h.acquireResourceLockOrRespond(w, "vm-sg:"+vm.ID.String(), "该云主机正在调整安全组，请等待完成后重试")
	if !ok {
		return
	}
	defer release()

	if !h.checkActiveVMOperationConflict(r.Context(), w, vm.ID, "set_security_groups") {
		return
	}

	params := map[string]any{
		"vm_external_id":     vm.ExternalID,
		"security_group_ids": externalIDs,
	}
	if !h.executeResourceWrite(w, r, principal, acc, vm.RegionID, "VM_NOT_FOUND", "vm.security_groups.set", "vm", vm.ID.String(), params,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			if err := reg.SetVMSecurityGroups(ctx, vm.ExternalID, externalIDs); err != nil {
				return vm.ID.String(), err
			}
			if dbErr := h.store.UpdateVMSecurityGroups(context.Background(), vm.ID, externalIDs); dbErr != nil {
				return vm.ID.String(), &localPersistError{err: dbErr}
			}
			return vm.ID.String(), nil
		},
	) {
		return
	}
	updatedVM, _, err := h.store.GetVM(r.Context(), vm.ID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to reload vm", nil)
		return
	}
	WriteJSON(w, http.StatusOK, toVMView(updatedVM))
}

// ListEIPs handles GET /api/v1/eips.
func (h *ResourceHandler) ListEIPs(w http.ResponseWriter, r *http.Request) {
	base, ok := h.parseResourceListFilter(w, r)
	if !ok {
		return
	}
	items, total, err := h.store.ListEIPs(r.Context(), EIPListFilter{
		ResourceListFilter: base,
		BindStatus:         strings.TrimSpace(r.URL.Query().Get("bind_status")),
	})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list eips", nil)
		return
	}
	writePaginatedList(w, items, base.Page, base.PageSize, total)
}

// AllocateEIP handles POST /api/v1/eips.
func (h *ResourceHandler) AllocateEIP(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.requireWritePrincipal(w, r)
	if !ok {
		return
	}
	var req allocateEIPRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	req.RegionID = strings.TrimSpace(req.RegionID)
	req.Name = strings.TrimSpace(req.Name)
	if req.AccountID == uuid.Nil || req.RegionID == "" {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "account_id and region_id are required", nil)
		return
	}
	if req.BandwidthMbps < 0 {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "bandwidth_mbps cannot be negative", nil)
		return
	}
	cleanTags, err := validateTagsMap(req.Tags)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	acc, ok := h.requireAuthorizedAccountWrite(w, r, principal, req.AccountID, "eip")
	if !ok {
		return
	}

	params := map[string]any{
		"account_id":     acc.ID.String(),
		"region_id":      req.RegionID,
		"name":           req.Name,
		"bandwidth_mbps": req.BandwidthMbps,
		"charge_type":    strings.TrimSpace(req.ChargeType),
	}
	var created EIPView
	if !h.executeResourceWrite(w, r, principal, acc, req.RegionID, "EIP_NOT_FOUND", "eip.allocate", "eip", "", params,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			ep, err := reg.AllocateEIP(ctx, cloud.AllocateEIPOptions{
				Name:          req.Name,
				BandwidthMbps: req.BandwidthMbps,
				ChargeType:    strings.TrimSpace(req.ChargeType),
				ProjectID:     strings.TrimSpace(req.ProjectID),
				Tags:          cleanTags,
			})
			if err != nil {
				return "", err
			}
			if ep.RegionID == "" {
				ep.RegionID = req.RegionID
			}
			if ep.BindStatus == "" && ep.VMExternalID == "" {
				ep.BindStatus = "unbound"
			}
			saved, dbErr := h.store.UpsertSingleEIP(context.Background(), acc.ID, acc.Provider, req.RegionID, ep, time.Now().UTC())
			if dbErr != nil {
				return "", &localPersistError{err: dbErr}
			}
			created = saved
			return saved.ID.String(), nil
		},
	) {
		return
	}
	WriteJSON(w, http.StatusCreated, created)
}

// AssociateEIP handles POST /api/v1/eips/{id}/associate.
func (h *ResourceHandler) AssociateEIP(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.requireWritePrincipal(w, r)
	if !ok {
		return
	}
	eipID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid eip id", nil)
		return
	}
	var req associateEIPRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	eip, found, err := h.store.GetEIP(r.Context(), eipID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load eip", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "EIP_NOT_FOUND", "eip not found", nil)
		return
	}
	acc, ok := h.requireAuthorizedAccountWrite(w, r, principal, eip.AccountID, "eip")
	if !ok {
		return
	}
	if eip.VMExternalID != "" {
		WriteError(w, http.StatusConflict, "INVALID_EIP_STATE", "eip is already associated with a VM", nil)
		return
	}

	targetVMID, vmExternalID, fail := h.resolveTargetVM(r.Context(), eip.AccountID, eip.RegionID, req.VMID, req.VMExternalID)
	if fail != nil {
		WriteError(w, fail.status, fail.code, fail.message, nil)
		return
	}
	if targetVMID != uuid.Nil {
		releaseVMLock, ok := h.acquireResourceLockOrRespond(w, "vm-eip:"+targetVMID.String(), "该云主机正在变更公网 IP，请等待完成后重试")
		if !ok {
			return
		}
		defer releaseVMLock()
	}
	release, ok := h.acquireResourceLockOrRespond(w, "eip:"+eip.ID.String(), "该弹性公网 IP 正在执行变更操作，请等待完成后重试")
	if !ok {
		return
	}
	defer release()
	if !h.checkActiveVMOperationConflict(r.Context(), w, targetVMID, "associate_eip") {
		return
	}

	params := map[string]any{
		"eip_external_id": eip.ExternalID,
		"vm_external_id":  vmExternalID,
	}
	if !h.executeResourceWrite(w, r, principal, acc, eip.RegionID, "EIP_NOT_FOUND", "eip.associate", "eip", eip.ID.String(), params,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			if err := reg.AssociateEIP(ctx, eip.ExternalID, vmExternalID); err != nil {
				return eip.ID.String(), err
			}
			if dbErr := h.store.UpdateEIPAssociation(context.Background(), eip.ID, vmExternalID, "bound"); dbErr != nil {
				return eip.ID.String(), &localPersistError{err: dbErr}
			}
			return eip.ID.String(), nil
		},
	) {
		return
	}
	updated, _, err := h.store.GetEIP(r.Context(), eip.ID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to reload eip", nil)
		return
	}
	WriteJSON(w, http.StatusOK, updated)
}

// DissociateEIP handles POST /api/v1/eips/{id}/dissociate.
func (h *ResourceHandler) DissociateEIP(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.requireWritePrincipal(w, r)
	if !ok {
		return
	}
	eipID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid eip id", nil)
		return
	}
	var req struct{}
	if err := decodeOptionalStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	eip, found, err := h.store.GetEIP(r.Context(), eipID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load eip", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "EIP_NOT_FOUND", "eip not found", nil)
		return
	}
	acc, ok := h.requireAuthorizedAccountWrite(w, r, principal, eip.AccountID, "eip")
	if !ok {
		return
	}
	if eip.VMExternalID == "" && eip.BindStatus != "bound" {
		WriteError(w, http.StatusConflict, "INVALID_EIP_STATE", "eip is not associated with any VM", nil)
		return
	}
	var targetVMID uuid.UUID
	if eip.VMExternalID != "" {
		resolvedID, foundVM, findErr := h.resolveVMIDByExternalID(r.Context(), eip.AccountID, eip.RegionID, eip.VMExternalID)
		if findErr != nil {
			WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to resolve associated vm", nil)
			return
		}
		if foundVM {
			targetVMID = resolvedID
		}
	}
	if targetVMID != uuid.Nil {
		releaseVMLock, ok := h.acquireResourceLockOrRespond(w, "vm-eip:"+targetVMID.String(), "该云主机正在变更公网 IP，请等待完成后重试")
		if !ok {
			return
		}
		defer releaseVMLock()
	}
	release, ok := h.acquireResourceLockOrRespond(w, "eip:"+eip.ID.String(), "该弹性公网 IP 正在执行变更操作，请等待完成后重试")
	if !ok {
		return
	}
	defer release()
	if !h.checkActiveVMOperationConflict(r.Context(), w, targetVMID, "dissociate_eip") {
		return
	}

	params := map[string]any{
		"eip_external_id": eip.ExternalID,
		"vm_external_id":  eip.VMExternalID,
	}
	if !h.executeResourceWrite(w, r, principal, acc, eip.RegionID, "EIP_NOT_FOUND", "eip.dissociate", "eip", eip.ID.String(), params,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			if err := reg.DissociateEIP(ctx, eip.ExternalID); err != nil {
				return eip.ID.String(), err
			}
			if dbErr := h.store.UpdateEIPAssociation(context.Background(), eip.ID, "", "unbound"); dbErr != nil {
				return eip.ID.String(), &localPersistError{err: dbErr}
			}
			return eip.ID.String(), nil
		},
	) {
		return
	}
	updated, _, err := h.store.GetEIP(r.Context(), eip.ID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to reload eip", nil)
		return
	}
	WriteJSON(w, http.StatusOK, updated)
}

// ReleaseEIP handles DELETE /api/v1/eips/{id}.
func (h *ResourceHandler) ReleaseEIP(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.requireWritePrincipal(w, r)
	if !ok {
		return
	}
	eipID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid eip id", nil)
		return
	}
	eip, found, err := h.store.GetEIP(r.Context(), eipID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load eip", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "EIP_NOT_FOUND", "eip not found", nil)
		return
	}
	acc, ok := h.requireAuthorizedAccountWrite(w, r, principal, eip.AccountID, "eip")
	if !ok {
		return
	}
	release, ok := h.acquireResourceLockOrRespond(w, "eip:"+eip.ID.String(), "该弹性公网 IP 正在执行变更操作，请等待完成后重试")
	if !ok {
		return
	}
	defer release()
	if eip.VMExternalID != "" {
		WriteError(w, http.StatusConflict, "INVALID_EIP_STATE", "associated eip must be dissociated before release", nil)
		return
	}

	params := map[string]any{"eip_external_id": eip.ExternalID, "ip_address": eip.IPAddress}
	if !h.executeResourceWrite(w, r, principal, acc, eip.RegionID, "EIP_NOT_FOUND", "eip.release", "eip", eip.ID.String(), params,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			if err := reg.ReleaseEIP(ctx, eip.ExternalID); err != nil {
				return eip.ID.String(), err
			}
			if dbErr := h.store.SoftDeleteEIP(context.Background(), eip.ID, time.Now().UTC()); dbErr != nil {
				return eip.ID.String(), &localPersistError{err: dbErr}
			}
			return eip.ID.String(), nil
		},
	) {
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": eip.ID})
}

const replacePublicIPReleaseWarning = "新公网 IP 已生效，旧弹性 IP 释放失败，请稍后手动释放"

// ReplaceVMPublicIP handles POST /api/v1/vms/{id}/replace-public-ip.
// It atomically allocates a new EIP, dissociates any existing bound EIP, associates
// the new EIP (rolling back on association failure), and optionally releases the old EIP.
func (h *ResourceHandler) ReplaceVMPublicIP(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.requireWritePrincipal(w, r)
	if !ok {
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
	acc, ok := h.requireAuthorizedAccountWrite(w, r, principal, vm.AccountID, "eip")
	if !ok {
		return
	}

	var req replaceVMPublicIPRequest
	if err := decodeOptionalStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	releaseOld := true
	if req.ReleaseOld != nil {
		releaseOld = *req.ReleaseOld
	}
	if strings.TrimSpace(vm.ExternalID) == "" {
		WriteError(w, http.StatusConflict, "INVALID_VM_STATE", "vm has no cloud external_id", nil)
		return
	}

	releaseVMLock, ok := h.acquireResourceLockOrRespond(w, "vm-eip:"+vm.ID.String(), "该云主机正在变更公网 IP，请等待完成后重试")
	if !ok {
		return
	}
	defer releaseVMLock()

	if !h.checkActiveVMOperationConflict(r.Context(), w, vm.ID, "replace_public_ip") {
		return
	}

	oldEIP, err := h.findVMBoundEIP(r.Context(), vm)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load vm eips", nil)
		return
	}
	if oldEIP != nil {
		releaseOldEIPLock, ok := h.acquireResourceLockOrRespond(w, "eip:"+oldEIP.ID.String(), "该弹性公网 IP 正在执行变更操作，请等待完成后重试")
		if !ok {
			return
		}
		defer releaseOldEIPLock()
	}

	var (
		oldIP    string
		oldEIPID *uuid.UUID
	)
	if oldEIP != nil {
		oldIP = strings.TrimSpace(oldEIP.IPAddress)
		id := oldEIP.ID
		oldEIPID = &id
	}
	if oldIP == "" && len(vm.PublicIPs) > 0 {
		oldIP = strings.TrimSpace(vm.PublicIPs[0])
	}

	allocOpts := cloud.AllocateEIPOptions{
		Name: buildReplacePublicIPName(vm.Name),
	}
	if acc.Provider == cloud.ProviderAzure {
		projectID := extractAzureResourceGroupFromARMID(vm.ExternalID)
		if projectID == "" && oldEIP != nil {
			projectID = extractAzureResourceGroupFromARMID(oldEIP.ExternalID)
		}
		if projectID == "" && vm.Metadata != nil {
			if rawRG, ok := vm.Metadata["resource_group"].(string); ok {
				projectID = strings.TrimSpace(rawRG)
			}
		}
		allocOpts.ProjectID = projectID
	}

	params := map[string]any{
		"vm_external_id": vm.ExternalID,
		"old_ip":         oldIP,
		"release_old":    releaseOld,
	}
	if oldEIP != nil {
		params["old_eip_id"] = oldEIP.ID.String()
		params["old_eip_external_id"] = oldEIP.ExternalID
	}

	var (
		savedNewEIP    EIPView
		releasedOld    bool
		releaseWarning string
	)
	if !h.executeResourceWrite(w, r, principal, acc, vm.RegionID, "VM_NOT_FOUND", "vm.replace_public_ip", "vm", vm.ID.String(), params,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			allocated, err := reg.AllocateEIP(ctx, allocOpts)
			if err != nil {
				return vm.ID.String(), err
			}
			params["new_eip_external_id"] = allocated.ExternalID
			params["new_ip"] = allocated.IPAddress
			if allocated.RegionID == "" {
				allocated.RegionID = vm.RegionID
			}
			if allocated.BindStatus == "" && allocated.VMExternalID == "" {
				allocated.BindStatus = "unbound"
			}
			saved, dbErr := h.store.UpsertSingleEIP(context.Background(), acc.ID, acc.Provider, vm.RegionID, allocated, time.Now().UTC())
			if dbErr != nil {
				releaseUnusedNewCloudEIP(ctx, reg, vm.ID, allocated.ExternalID)
				return vm.ID.String(), &localPersistError{err: dbErr}
			}
			params["new_eip_id"] = saved.ID.String()

			cleanupNewEIP := func() {
				if releaseUnusedNewCloudEIP(ctx, reg, vm.ID, allocated.ExternalID) {
					_ = h.store.SoftDeleteEIP(context.Background(), saved.ID, time.Now().UTC())
				}
			}

			if oldEIP != nil {
				if err := reg.DissociateEIP(ctx, oldEIP.ExternalID); err != nil {
					cleanupNewEIP()
					return vm.ID.String(), err
				}
				if dbErr := h.store.UpdateEIPAssociation(context.Background(), oldEIP.ID, "", "unbound"); dbErr != nil {
					rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
					defer cancel()
					if reAssocErr := reg.AssociateEIP(rbCtx, oldEIP.ExternalID, vm.ExternalID); reAssocErr != nil {
						slog.Warn("best-effort re-associate of old eip failed after local persist error", "vm_id", vm.ID, "old_eip_id", oldEIP.ID)
					}
					cleanupNewEIP()
					return vm.ID.String(), &localPersistError{err: dbErr}
				}
			}

			if err := reg.AssociateEIP(ctx, allocated.ExternalID, vm.ExternalID); err != nil {
				if oldEIP != nil {
					rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
					defer cancel()
					if reAssocErr := reg.AssociateEIP(rbCtx, oldEIP.ExternalID, vm.ExternalID); reAssocErr == nil {
						if restoreErr := h.store.UpdateEIPAssociation(context.Background(), oldEIP.ID, vm.ExternalID, "bound"); restoreErr != nil {
							slog.Warn("failed to restore local old eip association during rollback", "vm_id", vm.ID, "old_eip_id", oldEIP.ID)
						}
					} else {
						slog.Warn("best-effort re-associate of old eip failed during rollback", "vm_id", vm.ID, "old_eip_id", oldEIP.ID)
					}
				}
				cleanupNewEIP()
				return vm.ID.String(), err
			}

			if dbErr := h.store.UpdateEIPAssociation(context.Background(), saved.ID, vm.ExternalID, "bound"); dbErr != nil {
				return vm.ID.String(), &localPersistError{err: dbErr}
			}
			if reloaded, found, reloadErr := h.store.GetEIP(context.Background(), saved.ID); reloadErr == nil && found {
				saved = reloaded
			} else {
				saved.VMExternalID = vm.ExternalID
				saved.BindStatus = "bound"
			}
			savedNewEIP = saved

			if oldEIP != nil && releaseOld {
				if relErr := reg.ReleaseEIP(ctx, oldEIP.ExternalID); relErr != nil {
					releasedOld = false
					releaseWarning = replacePublicIPReleaseWarning
				} else {
					if delErr := h.store.SoftDeleteEIP(context.Background(), oldEIP.ID, time.Now().UTC()); delErr != nil {
						slog.Warn("failed to soft-delete released old eip", "vm_id", vm.ID, "old_eip_id", oldEIP.ID)
					}
					releasedOld = true
				}
			}
			params["released_old"] = releasedOld
			if releaseWarning != "" {
				params["release_warning"] = releaseWarning
			}
			return vm.ID.String(), nil
		},
	) {
		return
	}

	WriteJSON(w, http.StatusOK, replaceVMPublicIPResponse{
		VMID:           vm.ID,
		OldIP:          oldIP,
		OldEIPID:       oldEIPID,
		NewIP:          savedNewEIP.IPAddress,
		NewEIP:         savedNewEIP,
		ReleasedOld:    releasedOld,
		ReleaseWarning: releaseWarning,
	})
}

func releaseUnusedNewCloudEIP(ctx context.Context, reg cloud.RegionAdapter, vmID uuid.UUID, eipExternalID string) bool {
	rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if relErr := reg.ReleaseEIP(rbCtx, eipExternalID); relErr == nil || isCloudNotFoundMsg(relErr) {
		return true
	}
	slog.Warn("best-effort release of unused new eip failed", "vm_id", vmID, "eip_external_id", eipExternalID)
	return false
}

func (h *ResourceHandler) findVMBoundEIP(ctx context.Context, vm VMRecord) (*EIPView, error) {
	accountID := vm.AccountID
	vmExtID := strings.TrimSpace(vm.ExternalID)
	vmEIPExtID := strings.TrimSpace(vm.EipExternalID)
	var byVMFallback *EIPView
	for page := 1; ; page++ {
		eips, total, err := h.store.ListEIPs(ctx, EIPListFilter{
			ResourceListFilter: ResourceListFilter{
				AccountIDs: []uuid.UUID{accountID},
				AccountID:  &accountID,
				RegionID:   vm.RegionID,
				Page:       page,
				PageSize:   maxVMPageSize,
			},
		})
		if err != nil {
			return nil, err
		}
		for i := range eips {
			ep := eips[i]
			if vmEIPExtID != "" && ep.ExternalID != "" && strings.EqualFold(ep.ExternalID, vmEIPExtID) {
				matched := ep
				return &matched, nil
			}
			if byVMFallback == nil && vmExtID != "" && ep.VMExternalID != "" && strings.EqualFold(ep.VMExternalID, vmExtID) {
				matched := ep
				byVMFallback = &matched
			}
		}
		if len(eips) == 0 || int64(page*maxVMPageSize) >= total {
			return byVMFallback, nil
		}
	}
}

func buildReplacePublicIPName(vmName string) string {
	lower := strings.ToLower(strings.TrimSpace(vmName))
	var b strings.Builder
	prevDash := false
	for _, r := range lower {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	base := strings.Trim(b.String(), "-")
	if base == "" {
		base = "vm"
	} else if base[0] < 'a' || base[0] > 'z' {
		base = "vm-" + base
	}
	const maxBaseLen = 48
	if len(base) > maxBaseLen {
		base = strings.TrimRight(base[:maxBaseLen], "-")
		if base == "" {
			base = "vm"
		}
	}
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:4]
	return base + "-pip-" + suffix
}

func extractAzureResourceGroupFromARMID(externalID string) string {
	trimmed := strings.TrimSpace(externalID)
	if trimmed == "" || !strings.Contains(strings.ToLower(trimmed), "/resourcegroups/") {
		return ""
	}
	parts := strings.Split(trimmed, "/")
	for i := range parts {
		if strings.EqualFold(parts[i], "resourcegroups") && i+1 < len(parts) {
			return strings.TrimSpace(parts[i+1])
		}
	}
	return ""
}

// ListSnapshots handles GET /api/v1/snapshots.
func (h *ResourceHandler) ListSnapshots(w http.ResponseWriter, r *http.Request) {
	base, ok := h.parseResourceListFilter(w, r)
	if !ok {
		return
	}
	items, total, err := h.store.ListSnapshots(r.Context(), SnapshotListFilter{
		ResourceListFilter: base,
		DiskExternalID:     strings.TrimSpace(r.URL.Query().Get("disk_external_id")),
	})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list snapshots", nil)
		return
	}
	writePaginatedList(w, items, base.Page, base.PageSize, total)
}

// CreateSnapshot handles POST /api/v1/snapshots.
func (h *ResourceHandler) CreateSnapshot(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.requireWritePrincipal(w, r)
	if !ok {
		return
	}
	var req createSnapshotRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	req.RegionID = strings.TrimSpace(req.RegionID)
	req.DiskExternalID = strings.TrimSpace(req.DiskExternalID)
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "snapshot name is required", nil)
		return
	}

	var diskVMExternalID string
	if req.DiskID != nil {
		if *req.DiskID == uuid.Nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid disk_id", nil)
			return
		}
		disk, found, err := h.store.GetDisk(r.Context(), *req.DiskID)
		if err != nil {
			WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load disk", nil)
			return
		}
		if !found {
			WriteError(w, http.StatusNotFound, "DISK_NOT_FOUND", "disk not found", nil)
			return
		}
		if req.AccountID == uuid.Nil {
			req.AccountID = disk.AccountID
		} else if req.AccountID != disk.AccountID {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "account_id does not match disk account", nil)
			return
		}
		if req.RegionID == "" {
			req.RegionID = disk.RegionID
		} else if req.RegionID != disk.RegionID {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "region_id does not match disk region", nil)
			return
		}
		if req.DiskExternalID == "" {
			req.DiskExternalID = disk.ExternalID
		} else if req.DiskExternalID != disk.ExternalID {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "disk_external_id does not match disk_id", nil)
			return
		}
		diskVMExternalID = disk.VMExternalID
	}

	if req.AccountID == uuid.Nil || req.RegionID == "" || req.DiskExternalID == "" {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "disk_id or (account_id, region_id, disk_external_id) is required", nil)
		return
	}
	cleanTags, err := validateTagsMap(req.Tags)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	acc, ok := h.requireAuthorizedAccountWrite(w, r, principal, req.AccountID, "snapshots")
	if !ok {
		return
	}

	snapDiskKey := acc.ID.String() + "|" + req.RegionID + "|" + req.DiskExternalID
	if req.DiskID != nil && *req.DiskID != uuid.Nil {
		snapDiskKey = req.DiskID.String()
	}
	release, ok := h.acquireResourceLockOrRespond(w, "snapshot-disk:"+snapDiskKey, "该云盘正在创建快照，请等待完成后重试")
	if !ok {
		return
	}
	defer release()

	if req.DiskID == nil && diskVMExternalID == "" {
		resolvedVMExtID, lookupErr := h.lookupDiskVMExternalID(r.Context(), acc.ID, req.RegionID, req.DiskExternalID)
		if lookupErr != nil {
			WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to inspect source disk", nil)
			return
		}
		diskVMExternalID = resolvedVMExtID
	}
	if !h.checkActiveVMOperationConflictByExternalID(r.Context(), w, acc.ID, req.RegionID, diskVMExternalID, "create_snapshot") {
		return
	}

	params := map[string]any{
		"account_id":       acc.ID.String(),
		"region_id":        req.RegionID,
		"disk_external_id": req.DiskExternalID,
		"name":             req.Name,
	}
	var created SnapshotView
	if !h.executeResourceWrite(w, r, principal, acc, req.RegionID, "SNAPSHOT_NOT_FOUND", "snapshot.create", "snapshot", "", params,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			sn, err := reg.CreateSnapshot(ctx, cloud.CreateSnapshotOptions{
				DiskExternalID: req.DiskExternalID,
				Name:           req.Name,
				Description:    strings.TrimSpace(req.Description),
				Tags:           cleanTags,
			})
			if err != nil {
				return "", err
			}
			if sn.RegionID == "" {
				sn.RegionID = req.RegionID
			}
			if sn.DiskExternalID == "" {
				sn.DiskExternalID = req.DiskExternalID
			}
			saved, dbErr := h.store.UpsertSingleSnapshot(context.Background(), acc.ID, acc.Provider, req.RegionID, sn, time.Now().UTC())
			if dbErr != nil {
				return "", &localPersistError{err: dbErr}
			}
			created = saved
			return saved.ID.String(), nil
		},
	) {
		return
	}
	WriteJSON(w, http.StatusCreated, created)
}

// DeleteSnapshot handles DELETE /api/v1/snapshots/{id}.
func (h *ResourceHandler) DeleteSnapshot(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.requireWritePrincipal(w, r)
	if !ok {
		return
	}
	snapID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid snapshot id", nil)
		return
	}
	snap, found, err := h.store.GetSnapshot(r.Context(), snapID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load snapshot", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "SNAPSHOT_NOT_FOUND", "snapshot not found", nil)
		return
	}
	acc, ok := h.requireAuthorizedAccountWrite(w, r, principal, snap.AccountID, "snapshots")
	if !ok {
		return
	}
	release, ok := h.acquireResourceLockOrRespond(w, "snapshot:"+snap.ID.String(), "该快照正在删除中，请等待完成后重试")
	if !ok {
		return
	}
	defer release()

	params := map[string]any{"snapshot_external_id": snap.ExternalID, "name": snap.Name}
	if !h.executeResourceWrite(w, r, principal, acc, snap.RegionID, "SNAPSHOT_NOT_FOUND", "snapshot.delete", "snapshot", snap.ID.String(), params,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			if err := reg.DeleteSnapshot(ctx, snap.ExternalID); err != nil {
				return snap.ID.String(), err
			}
			if dbErr := h.store.SoftDeleteSnapshot(context.Background(), snap.ID, time.Now().UTC()); dbErr != nil {
				return snap.ID.String(), &localPersistError{err: dbErr}
			}
			return snap.ID.String(), nil
		},
	) {
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": snap.ID})
}

// ListImages handles GET /api/v1/images.
func (h *ResourceHandler) ListImages(w http.ResponseWriter, r *http.Request) {
	base, ok := h.parseResourceListFilter(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	items, total, err := h.store.ListImages(r.Context(), ImageListFilter{
		ResourceListFilter: base,
		OSType:             strings.TrimSpace(q.Get("os_type")),
		OwnerType:          strings.TrimSpace(q.Get("owner_type")),
	})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list images", nil)
		return
	}
	writePaginatedList(w, items, base.Page, base.PageSize, total)
}

// DeleteImage handles DELETE /api/v1/images/{id}.
func (h *ResourceHandler) DeleteImage(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.requireWritePrincipal(w, r)
	if !ok {
		return
	}
	imgID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid image id", nil)
		return
	}
	img, found, err := h.store.GetImage(r.Context(), imgID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load image", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "IMAGE_NOT_FOUND", "image not found", nil)
		return
	}
	acc, ok := h.requireAuthorizedAccountWrite(w, r, principal, img.AccountID, "")
	if !ok {
		return
	}
	release, ok := h.acquireResourceLockOrRespond(w, "image:"+img.ID.String(), "该镜像正在删除中，请等待完成后重试")
	if !ok {
		return
	}
	defer release()

	params := map[string]any{"image_external_id": img.ExternalID, "name": img.Name}
	if !h.executeResourceWrite(w, r, principal, acc, img.RegionID, "IMAGE_NOT_FOUND", "image.delete", "image", img.ID.String(), params,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			if err := reg.DeleteImage(ctx, img.ExternalID); err != nil {
				return img.ID.String(), err
			}
			if dbErr := h.store.SoftDeleteImage(context.Background(), img.ID, time.Now().UTC()); dbErr != nil {
				return img.ID.String(), &localPersistError{err: dbErr}
			}
			return img.ID.String(), nil
		},
	) {
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": img.ID})
}

// ListVPCs handles GET /api/v1/vpcs (read-only VPCs with nested subnets and active VM counts).
func (h *ResourceHandler) ListVPCs(w http.ResponseWriter, r *http.Request) {
	base, ok := h.parseResourceListFilter(w, r)
	if !ok {
		return
	}
	items, total, err := h.store.ListVPCs(r.Context(), VPCListFilter{
		ResourceListFilter: base,
	})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list vpcs", nil)
		return
	}
	writePaginatedList(w, items, base.Page, base.PageSize, total)
}

func (h *ResourceHandler) parseResourceListFilter(w http.ResponseWriter, r *http.Request) (ResourceListFilter, bool) {
	if h == nil || h.store == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "resource service unavailable", nil)
		return ResourceListFilter{}, false
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return ResourceListFilter{}, false
	}
	allowedIDs, allAccounts, err := h.authorizer.AllowedAccountIDs(r.Context(), principal)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to resolve account scope", nil)
		return ResourceListFilter{}, false
	}

	q := r.URL.Query()
	var provider cloud.Provider
	if rawProv := strings.TrimSpace(q.Get("provider")); rawProv != "" {
		provider = cloud.Provider(rawProv)
		if !provider.Valid() {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", fmt.Sprintf("unsupported provider %q", rawProv), nil)
			return ResourceListFilter{}, false
		}
	}

	var accountFilter *uuid.UUID
	if rawAccID := strings.TrimSpace(q.Get("account_id")); rawAccID != "" {
		parsed, err := uuid.Parse(rawAccID)
		if err != nil || parsed == uuid.Nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid account_id filter", nil)
			return ResourceListFilter{}, false
		}
		if !allAccounts && !slices.Contains(allowedIDs, parsed) {
			WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for this account", nil)
			return ResourceListFilter{}, false
		}
		accountFilter = &parsed
	}

	page := 1
	if rawPage := strings.TrimSpace(q.Get("page")); rawPage != "" {
		parsed, err := strconv.Atoi(rawPage)
		if err != nil || parsed <= 0 {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "page must be a positive integer", nil)
			return ResourceListFilter{}, false
		}
		page = parsed
	}

	pageSize := defaultVMPageSize
	if rawSize := strings.TrimSpace(q.Get("page_size")); rawSize != "" {
		parsed, err := strconv.Atoi(rawSize)
		if err != nil || parsed <= 0 {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "page_size must be a positive integer", nil)
			return ResourceListFilter{}, false
		}
		if parsed > maxVMPageSize {
			parsed = maxVMPageSize
		}
		pageSize = parsed
	}

	return ResourceListFilter{
		AllAccounts: allAccounts,
		AccountIDs:  allowedIDs,
		Provider:    provider,
		AccountID:   accountFilter,
		RegionID:    strings.TrimSpace(q.Get("region_id")),
		Status:      strings.TrimSpace(q.Get("status")),
		GroupName:   strings.TrimSpace(q.Get("group_name")),
		Q:           strings.TrimSpace(q.Get("q")),
		Page:        page,
		PageSize:    pageSize,
	}, true
}

func writePaginatedList[T any](w http.ResponseWriter, items []T, page, pageSize int, total int64) {
	if items == nil {
		items = []T{}
	}
	totalPages := 0
	if total > 0 {
		totalPages = int((total + int64(pageSize) - 1) / int64(pageSize))
	}
	WriteJSONWithMeta(w, http.StatusOK, items, &Meta{
		Page:       page,
		PageSize:   pageSize,
		Total:      total,
		TotalPages: totalPages,
	})
}

func (h *ResourceHandler) requireWritePrincipal(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
	if h == nil || h.store == nil || h.factory == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "resource service unavailable", nil)
		return auth.Principal{}, false
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return auth.Principal{}, false
	}
	if !canWriteRole(principal.Role) {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions", nil)
		return auth.Principal{}, false
	}
	return principal, true
}

func (h *ResourceHandler) requireAuthorizedAccountWrite(
	w http.ResponseWriter,
	r *http.Request,
	principal auth.Principal,
	accountID uuid.UUID,
	capName string,
) (AccountRecord, bool) {
	allowed, err := h.authorizer.CanAccessAccount(r.Context(), principal, accountID, true)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to evaluate permissions", nil)
		return AccountRecord{}, false
	}
	if !allowed {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for this account", nil)
		return AccountRecord{}, false
	}
	acc, found, err := h.store.GetAccount(r.Context(), accountID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load cloud account", nil)
		return AccountRecord{}, false
	}
	if !found {
		WriteError(w, http.StatusNotFound, "ACCOUNT_NOT_FOUND", "cloud account not found", nil)
		return AccountRecord{}, false
	}
	if capName != "" && !checkVMCapability(w, acc.Provider, capName) {
		return AccountRecord{}, false
	}
	return acc, true
}

func (h *ResourceHandler) resolveTargetVM(
	ctx context.Context,
	accountID uuid.UUID,
	regionID string,
	vmID *uuid.UUID,
	rawVMExtID string,
) (uuid.UUID, string, *vmHTTPFailure) {
	vmExtID := strings.TrimSpace(rawVMExtID)
	if vmID != nil {
		if *vmID == uuid.Nil {
			return uuid.Nil, "", &vmHTTPFailure{status: http.StatusBadRequest, code: "VALIDATION_ERROR", message: "invalid vm_id"}
		}
		vm, found, err := h.store.GetVM(ctx, *vmID)
		if err != nil {
			return uuid.Nil, "", &vmHTTPFailure{status: http.StatusInternalServerError, code: "INTERNAL_ERROR", message: "failed to load target vm"}
		}
		if !found {
			return uuid.Nil, "", &vmHTTPFailure{status: http.StatusNotFound, code: "VM_NOT_FOUND", message: "target vm not found"}
		}
		if vm.AccountID != accountID || vm.RegionID != regionID {
			return uuid.Nil, "", &vmHTTPFailure{status: http.StatusBadRequest, code: "VALIDATION_ERROR", message: "target vm must belong to the same account and region"}
		}
		if vmExtID != "" && vmExtID != vm.ExternalID {
			return uuid.Nil, "", &vmHTTPFailure{status: http.StatusBadRequest, code: "VALIDATION_ERROR", message: "vm_external_id does not match vm_id"}
		}
		return vm.ID, vm.ExternalID, nil
	}
	if vmExtID == "" {
		return uuid.Nil, "", &vmHTTPFailure{status: http.StatusBadRequest, code: "VALIDATION_ERROR", message: "vm_id or vm_external_id is required"}
	}
	resolvedID, found, err := h.resolveVMIDByExternalID(ctx, accountID, regionID, vmExtID)
	if err != nil {
		return uuid.Nil, "", &vmHTTPFailure{status: http.StatusInternalServerError, code: "INTERNAL_ERROR", message: "failed to resolve target vm"}
	}
	if !found {
		return uuid.Nil, vmExtID, nil
	}
	return resolvedID, vmExtID, nil
}

func (h *ResourceHandler) resolveVMIDByExternalID(ctx context.Context, accountID uuid.UUID, regionID, vmExternalID string) (uuid.UUID, bool, error) {
	if strings.TrimSpace(vmExternalID) == "" {
		return uuid.Nil, false, nil
	}
	lookup, ok := h.store.(vmExternalIDLookupStore)
	if !ok {
		return uuid.Nil, false, nil
	}
	return lookup.FindVMIDByExternalID(ctx, accountID, regionID, vmExternalID)
}

func (h *ResourceHandler) lookupDiskVMExternalID(ctx context.Context, accountID uuid.UUID, regionID, diskExternalID string) (string, error) {
	if strings.TrimSpace(diskExternalID) == "" {
		return "", nil
	}
	items, _, err := h.store.ListDisks(ctx, DiskListFilter{
		ResourceListFilter: ResourceListFilter{
			AllAccounts: true,
			AccountID:   &accountID,
			RegionID:    regionID,
			Q:           diskExternalID,
			Page:        1,
			PageSize:    maxVMPageSize,
		},
	})
	if err != nil {
		return "", err
	}
	for _, d := range items {
		if d.ExternalID == diskExternalID {
			return d.VMExternalID, nil
		}
	}
	return "", nil
}

func (h *ResourceHandler) resolveVMSecurityGroupExternalIDs(
	ctx context.Context,
	vm VMRecord,
	req setVMSecurityGroupsRequest,
) ([]string, *vmHTTPFailure) {
	rawList := make([]string, 0, len(req.SecurityGroupIDs)+len(req.SecurityGroupExternalIDs))
	rawList = append(rawList, req.SecurityGroupIDs...)
	rawList = append(rawList, req.SecurityGroupExternalIDs...)

	seen := make(map[string]struct{}, len(rawList))
	out := make([]string, 0, len(rawList))
	for _, raw := range rawList {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return nil, &vmHTTPFailure{status: http.StatusBadRequest, code: "VALIDATION_ERROR", message: "security group id cannot be empty"}
		}
		extID := trimmed
		if parsed, err := uuid.Parse(trimmed); err == nil {
			if parsed == uuid.Nil {
				return nil, &vmHTTPFailure{status: http.StatusBadRequest, code: "VALIDATION_ERROR", message: "security group uuid cannot be nil"}
			}
			sg, found, err := h.store.GetSecurityGroup(ctx, parsed)
			if err != nil {
				return nil, &vmHTTPFailure{status: http.StatusInternalServerError, code: "INTERNAL_ERROR", message: "failed to load security group"}
			}
			if !found {
				return nil, &vmHTTPFailure{status: http.StatusNotFound, code: "SECURITY_GROUP_NOT_FOUND", message: "security group not found"}
			}
			if sg.AccountID != vm.AccountID || sg.RegionID != vm.RegionID {
				return nil, &vmHTTPFailure{status: http.StatusBadRequest, code: "VALIDATION_ERROR", message: "security group must belong to the same account and region as the VM"}
			}
			extID = sg.ExternalID
		}
		if _, dup := seen[extID]; dup {
			continue
		}
		seen[extID] = struct{}{}
		out = append(out, extID)
	}
	return out, nil
}

func (h *ResourceHandler) acquireResourceLock(key string) (func(), bool) {
	if h == nil || strings.TrimSpace(key) == "" {
		return func() {}, true
	}
	h.lockMu.Lock()
	if h.inflightLocks == nil {
		h.inflightLocks = make(map[string]struct{})
	}
	if _, busy := h.inflightLocks[key]; busy {
		h.lockMu.Unlock()
		return nil, false
	}
	h.inflightLocks[key] = struct{}{}
	h.lockMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			h.lockMu.Lock()
			delete(h.inflightLocks, key)
			h.lockMu.Unlock()
		})
	}, true
}

func (h *ResourceHandler) acquireResourceLockOrRespond(w http.ResponseWriter, key, message string) (func(), bool) {
	release, ok := h.acquireResourceLock(key)
	if !ok {
		WriteError(w, http.StatusConflict, "OPERATION_IN_PROGRESS", message, nil)
		return nil, false
	}
	return release, true
}

func (h *ResourceHandler) checkActiveVMOperationConflict(ctx context.Context, w http.ResponseWriter, vmID uuid.UUID, requestedAction string) bool {
	if vmID == uuid.Nil {
		return true
	}
	opStore, ok := h.store.(activeVMOperationStore)
	if !ok {
		return true
	}
	activeOp, busy, err := opStore.GetActiveVMOperation(ctx, vmID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to check active vm operation", nil)
		return false
	}
	if busy && vmOperationsConflict(requestedAction, activeOp.Action) {
		details := map[string]any{
			"active_operation_action": activeOp.Action,
			"active_operation_status": activeOp.Status,
		}
		if activeOp.ID != uuid.Nil {
			details["active_operation_id"] = activeOp.ID
		}
		WriteError(w, http.StatusConflict, "OPERATION_IN_PROGRESS", activeVMOperationMessage(activeOp), details)
		return false
	}
	return true
}

func (h *ResourceHandler) checkActiveVMOperationConflictByExternalID(
	ctx context.Context,
	w http.ResponseWriter,
	accountID uuid.UUID,
	regionID, vmExternalID, requestedAction string,
) bool {
	if strings.TrimSpace(vmExternalID) == "" {
		return true
	}
	vmID, found, err := h.resolveVMIDByExternalID(ctx, accountID, regionID, vmExternalID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to resolve associated vm", nil)
		return false
	}
	if !found || vmID == uuid.Nil {
		return true
	}
	return h.checkActiveVMOperationConflict(ctx, w, vmID, requestedAction)
}

func (h *ResourceHandler) executeResourceWrite(
	w http.ResponseWriter,
	r *http.Request,
	principal auth.Principal,
	acc AccountRecord,
	regionID, notFoundCode, auditAction, targetType, targetID string,
	params map[string]any,
	fn func(ctx context.Context, reg cloud.RegionAdapter) (string, error),
) bool {
	start := time.Now()
	spec, err := decryptAccountSpec(h.cipher, acc)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to decrypt cloud account credentials", nil)
		return false
	}
	secrets := collectSecretsFromSpec(spec)

	reg, err := openRegionWithLimiter(r.Context(), h.factory, h.limiter, acc.ID, spec, regionID)
	if err != nil {
		safeErr := redactSecrets(err.Error(), secrets...)
		h.recordAudit(r.Context(), principal, r, auditAction, targetType, targetID, params, "failed", safeErr, int(time.Since(start).Milliseconds()))
		writeMappedResourceCloudError(w, notFoundCode, err, secrets...)
		return false
	}

	resolvedID, err := fn(r.Context(), reg)
	if err != nil {
		if resolvedID != "" {
			targetID = resolvedID
		}
		var persistErr *localPersistError
		if errors.As(err, &persistErr) {
			safeErr := redactSecrets(persistErr.Error(), secrets...)
			h.recordAudit(r.Context(), principal, r, auditAction, targetType, targetID, params, "failed", safeErr, int(time.Since(start).Milliseconds()))
			WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "cloud operation succeeded but failed to persist local state", nil)
			return false
		}
		if cloud.IsThrottleError(err) && h.limiter != nil {
			h.limiter.RecordThrottle(acc.ID)
		}
		safeErr := redactSecrets(err.Error(), secrets...)
		h.recordAudit(r.Context(), principal, r, auditAction, targetType, targetID, params, "failed", safeErr, int(time.Since(start).Milliseconds()))
		writeMappedResourceCloudError(w, notFoundCode, err, secrets...)
		return false
	}

	if resolvedID != "" {
		targetID = resolvedID
	}
	if h.limiter != nil {
		h.limiter.ResetBackoff(acc.ID)
	}
	if h.syncer != nil {
		syncCtx, cancel := detachedWriteContext(r.Context())
		_, _ = h.syncer.TriggerRegionSync(syncCtx, acc.ID, regionID, "post_op")
		cancel()
	}
	h.recordAudit(r.Context(), principal, r, auditAction, targetType, targetID, params, "succeeded", "", int(time.Since(start).Milliseconds()))
	return true
}

func (h *ResourceHandler) recordAudit(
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
	recordAuditSafely(ctx, h.audit, audit.Entry{
		UserID:        principalUserIDPtr(principal),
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

func validateAndNormalizeSecGroupRule(in securityGroupRuleInput) (cloud.SecurityGroupRule, error) {
	var dir string
	switch strings.ToLower(strings.TrimSpace(in.Direction)) {
	case "in", "inbound", "ingress":
		dir = "ingress"
	case "out", "outbound", "egress":
		dir = "egress"
	default:
		return cloud.SecurityGroupRule{}, fmt.Errorf("invalid direction %q: expected in/ingress or out/egress", in.Direction)
	}

	var action string
	switch strings.ToLower(strings.TrimSpace(in.Action)) {
	case "allow":
		action = "allow"
	case "deny":
		action = "deny"
	default:
		return cloud.SecurityGroupRule{}, fmt.Errorf("invalid action %q: expected allow or deny", in.Action)
	}

	var proto string
	switch strings.ToLower(strings.TrimSpace(in.Protocol)) {
	case "tcp":
		proto = "tcp"
	case "udp":
		proto = "udp"
	case "icmp":
		proto = "icmp"
	case "all", "any", "*":
		proto = "any"
	default:
		return cloud.SecurityGroupRule{}, fmt.Errorf("invalid protocol %q: expected tcp, udp, icmp, or all", in.Protocol)
	}

	cidr := strings.TrimSpace(in.CIDR)
	if cidr == "" {
		return cloud.SecurityGroupRule{}, errors.New("cidr is required")
	}
	if _, err := netip.ParsePrefix(cidr); err != nil {
		return cloud.SecurityGroupRule{}, fmt.Errorf("invalid cidr %q: %w", cidr, err)
	}

	if in.Priority < 0 {
		return cloud.SecurityGroupRule{}, errors.New("priority cannot be negative")
	}

	rawPorts := strings.TrimSpace(in.Ports)
	var normalizedPorts string
	if in.FromPort != nil || in.ToPort != nil {
		if rawPorts != "" {
			return cloud.SecurityGroupRule{}, errors.New("specify either ports or from_port/to_port, not both")
		}
		if in.FromPort == nil {
			return cloud.SecurityGroupRule{}, errors.New("from_port is required when to_port is specified")
		}
		from := *in.FromPort
		to := from
		if in.ToPort != nil {
			to = *in.ToPort
		}
		if from < 0 || from > 65535 || to < 0 || to > 65535 || from > to {
			return cloud.SecurityGroupRule{}, fmt.Errorf("invalid port range %d..%d: must be within 0..65535 with from_port <= to_port", from, to)
		}
		if proto == "icmp" || proto == "any" {
			if !(from == 0 && (to == 0 || to == 65535)) {
				return cloud.SecurityGroupRule{}, fmt.Errorf("ports cannot be specified for protocol %q", proto)
			}
			normalizedPorts = ""
		} else if from == 0 && to == 65535 {
			normalizedPorts = ""
		} else if from == to {
			normalizedPorts = strconv.Itoa(from)
		} else {
			normalizedPorts = fmt.Sprintf("%d-%d", from, to)
		}
	} else if rawPorts != "" {
		if rawPorts == "*" || strings.EqualFold(rawPorts, "all") || rawPorts == "0-65535" {
			normalizedPorts = ""
		} else {
			if proto == "icmp" || proto == "any" {
				return cloud.SecurityGroupRule{}, fmt.Errorf("ports %q cannot be specified for protocol %q", rawPorts, proto)
			}
			segments := strings.Split(rawPorts, ",")
			cleanSegs := make([]string, 0, len(segments))
			for _, seg := range segments {
				seg = strings.TrimSpace(seg)
				if seg == "" {
					return cloud.SecurityGroupRule{}, fmt.Errorf("invalid ports specification %q", rawPorts)
				}
				if strings.Contains(seg, "-") {
					parts := strings.Split(seg, "-")
					if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
						return cloud.SecurityGroupRule{}, fmt.Errorf("invalid port range %q", seg)
					}
					from, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
					to, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
					if err1 != nil || err2 != nil || from < 0 || to > 65535 || from > to {
						return cloud.SecurityGroupRule{}, fmt.Errorf("invalid port range %q: must be within 0..65535 with from <= to", seg)
					}
					if from == to {
						cleanSegs = append(cleanSegs, strconv.Itoa(from))
					} else {
						cleanSegs = append(cleanSegs, fmt.Sprintf("%d-%d", from, to))
					}
				} else {
					port, err := strconv.Atoi(seg)
					if err != nil || port < 0 || port > 65535 {
						return cloud.SecurityGroupRule{}, fmt.Errorf("invalid port %q: must be within 0..65535", seg)
					}
					cleanSegs = append(cleanSegs, strconv.Itoa(port))
				}
			}
			normalizedPorts = strings.Join(cleanSegs, ",")
		}
	}

	return cloud.SecurityGroupRule{
		ID:          strings.TrimSpace(in.ID),
		Direction:   dir,
		Action:      action,
		Protocol:    proto,
		Ports:       normalizedPorts,
		CIDR:        cidr,
		Priority:    in.Priority,
		Description: strings.TrimSpace(in.Description),
	}, nil
}

func applySecGroupRuleMode(existing, incoming []cloud.SecurityGroupRule, mode string) ([]cloud.SecurityGroupRule, error) {
	switch mode {
	case "", "replace":
		return dedupSecRules(incoming), nil
	case "add":
		combined := make([]cloud.SecurityGroupRule, 0, len(existing)+len(incoming))
		combined = append(combined, existing...)
		combined = append(combined, incoming...)
		return dedupSecRules(combined), nil
	case "delete", "remove":
		toRemove := make(map[string]struct{}, len(incoming))
		for _, r := range incoming {
			toRemove[canonicalSecRuleSig(r)] = struct{}{}
		}
		out := make([]cloud.SecurityGroupRule, 0, len(existing))
		for _, r := range existing {
			if _, drop := toRemove[canonicalSecRuleSig(r)]; drop {
				continue
			}
			out = append(out, r)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported mode %q: expected replace, add, or delete", mode)
	}
}

func dedupSecRules(in []cloud.SecurityGroupRule) []cloud.SecurityGroupRule {
	seen := make(map[string]struct{}, len(in))
	out := make([]cloud.SecurityGroupRule, 0, len(in))
	for _, r := range in {
		sig := canonicalSecRuleSig(r)
		if _, dup := seen[sig]; dup {
			continue
		}
		seen[sig] = struct{}{}
		out = append(out, r)
	}
	return out
}

func canonicalSecRuleSig(r cloud.SecurityGroupRule) string {
	dir := strings.ToLower(strings.TrimSpace(r.Direction))
	if dir == "in" || dir == "inbound" {
		dir = "ingress"
	} else if dir == "out" || dir == "outbound" {
		dir = "egress"
	}
	act := strings.ToLower(strings.TrimSpace(r.Action))
	if act == "" {
		act = "allow"
	}
	proto := strings.ToLower(strings.TrimSpace(r.Protocol))
	if proto == "" || proto == "*" || proto == "all" {
		proto = "any"
	}
	ports := strings.TrimSpace(r.Ports)
	if ports == "*" || strings.EqualFold(ports, "all") || ports == "0-65535" {
		ports = ""
	}
	cidr := strings.TrimSpace(r.CIDR)
	if cidr == "" {
		cidr = "0.0.0.0/0"
	}
	prio := r.Priority
	if prio <= 0 {
		prio = 100
	}
	return fmt.Sprintf("%s|%s|%s|%s|%s|%d", dir, act, proto, ports, cidr, prio)
}

func openRegionWithLimiter(
	ctx context.Context,
	factory cloud.AdapterFactory,
	limiter *syncer.AccountLimiter,
	accountID uuid.UUID,
	spec cloud.AccountSpec,
	regionID string,
) (cloud.RegionAdapter, error) {
	if factory == nil {
		return nil, errors.New("api: cloud adapter factory is unavailable")
	}
	if limiter != nil {
		if err := limiter.Wait(ctx, accountID); err != nil {
			return nil, err
		}
	}
	prov, err := factory.Open(ctx, spec)
	if err != nil {
		if cloud.IsThrottleError(err) && limiter != nil {
			limiter.RecordThrottle(accountID)
		}
		return nil, err
	}
	reg, err := prov.Region(regionID)
	if err != nil {
		if cloud.IsThrottleError(err) && limiter != nil {
			limiter.RecordThrottle(accountID)
		}
		return nil, err
	}
	return reg, nil
}

func writeMappedResourceCloudError(w http.ResponseWriter, notFoundCode string, err error, secrets ...string) {
	safe := redactSecrets(err.Error(), secrets...)
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		WriteError(w, http.StatusGatewayTimeout, "REQUEST_TIMEOUT", safe, nil)
	case cloud.IsThrottleError(err):
		WriteError(w, http.StatusTooManyRequests, "CLOUD_THROTTLED", safe, nil)
	case errors.Is(err, cloud.ErrCapabilityNotSupported):
		WriteError(w, http.StatusBadRequest, "CAPABILITY_NOT_SUPPORTED", safe, nil)
	case errors.Is(err, cloudprovider.ErrNotFound) || isCloudNotFoundMsg(err):
		WriteError(w, http.StatusNotFound, notFoundCode, safe, nil)
	default:
		WriteError(w, http.StatusBadGateway, "CLOUD_API_ERROR", safe, nil)
	}
}
