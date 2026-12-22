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
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/oswald/cloudex/internal/audit"
	"github.com/oswald/cloudex/internal/auth"
	"github.com/oswald/cloudex/internal/cloud"
	"github.com/oswald/cloudex/internal/crypto"
	"github.com/oswald/cloudex/internal/syncer"
	"golang.org/x/crypto/ssh"
)

const (
	defaultVMPageSize       = 20
	maxVMPageSize           = 100
	maxBatchVMCount         = 100
	maxBatchVMConcurrency   = 5
	defaultAsyncVMOpTimeout = 10 * time.Minute
)

// VMPostOpRunner abstracts post-operation polling, region sync triggering, and rate limiting.
type VMPostOpRunner interface {
	StartPostOpPoll(accountID uuid.UUID, regionID, vmExternalID string, targetStatuses []string, opID uuid.UUID)
	RefreshVM(ctx context.Context, accountID uuid.UUID, regionID, externalID string) error
	TriggerRegionSync(ctx context.Context, accountID uuid.UUID, regionID string, source string) (uuid.UUID, error)
	Limiter() *syncer.AccountLimiter
}

var _ VMPostOpRunner = (*syncer.Engine)(nil)

// VMHandler exposes VM inventory, lifecycle, cross-cloud provisioning, and batch operation APIs.
type VMHandler struct {
	store      VMStore
	cipher     *crypto.Cipher
	factory    cloud.AdapterFactory
	postOp     VMPostOpRunner
	limiter    *syncer.AccountLimiter
	authorizer *auth.Authorizer
	audit      audit.Recorder

	wg              sync.WaitGroup
	bgMu            sync.Mutex
	bgCtx           context.Context
	bgCancel        context.CancelFunc
	opMu            sync.Mutex
	inflightOps     map[uuid.UUID]map[string]int
	createMu        sync.Mutex
	inflightCreates map[string]struct{}
}

// NewVMHandler constructs a VMHandler.
func NewVMHandler(
	store VMStore,
	cipher *crypto.Cipher,
	factory cloud.AdapterFactory,
	postOp VMPostOpRunner,
	authorizer *auth.Authorizer,
	recorder audit.Recorder,
) *VMHandler {
	var limiter *syncer.AccountLimiter
	if postOp != nil {
		limiter = postOp.Limiter()
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &VMHandler{
		store:           store,
		cipher:          cipher,
		factory:         factory,
		postOp:          postOp,
		limiter:         limiter,
		authorizer:      authorizer,
		audit:           recorder,
		bgCtx:           bgCtx,
		bgCancel:        bgCancel,
		inflightOps:     make(map[uuid.UUID]map[string]int),
		inflightCreates: make(map[string]struct{}),
	}
}

// WaitIdle waits until all asynchronous VM background tasks finish or ctx expires.
func (h *VMHandler) WaitIdle(ctx context.Context) error {
	if h == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		h.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Shutdown cancels background VM operations and waits for in-flight goroutines to exit.
func (h *VMHandler) Shutdown(ctx context.Context) error {
	if h == nil {
		return nil
	}
	h.bgMu.Lock()
	cancel := h.bgCancel
	h.bgMu.Unlock()
	if cancel != nil {
		cancel()
	}
	return h.WaitIdle(ctx)
}

// VMView is the API representation of a cached VM instance.
type VMView struct {
	ID               uuid.UUID         `json:"id"`
	AccountID        uuid.UUID         `json:"account_id"`
	AccountName      string            `json:"account_name,omitempty"`
	GroupName        string            `json:"group_name,omitempty"`
	Provider         cloud.Provider    `json:"provider"`
	RegionID         string            `json:"region_id"`
	ZoneID           string            `json:"zone_id"`
	ExternalID       string            `json:"external_id"`
	Name             string            `json:"name"`
	Status           string            `json:"status"`
	PowerState       string            `json:"power_state"`
	InstanceType     string            `json:"instance_type"`
	VCPU             int               `json:"vcpu"`
	MemoryMB         int               `json:"memory_mb"`
	OSType           string            `json:"os_type"`
	OSName           string            `json:"os_name"`
	ImageID          string            `json:"image_id"`
	VpcExternalID    string            `json:"vpc_external_id"`
	SubnetExternalID string            `json:"subnet_external_id"`
	PrivateIPs       []string          `json:"private_ips"`
	PublicIPs        []string          `json:"public_ips"`
	EipExternalID    string            `json:"eip_external_id,omitempty"`
	SecurityGroupIDs []string          `json:"security_group_ids"`
	BillingType      string            `json:"billing_type"`
	Tags             map[string]string `json:"tags"`
	Metadata         map[string]any    `json:"metadata,omitempty"`
	LaunchedAt       *time.Time        `json:"launched_at,omitempty"`
	SyncedAt         *time.Time        `json:"synced_at,omitempty"`
}

// VMOperationView represents a persisted asynchronous or synchronous VM write operation.
type VMOperationView struct {
	ID            uuid.UUID      `json:"id"`
	AccountID     uuid.UUID      `json:"account_id"`
	RegionID      string         `json:"region_id"`
	VMInstanceID  *uuid.UUID     `json:"vm_instance_id,omitempty"`
	VMName        string         `json:"vm_name,omitempty"`
	VMExternalID  string         `json:"vm_external_id,omitempty"`
	Action        string         `json:"action"`
	ParamsSummary map[string]any `json:"params_summary"`
	Status        string         `json:"status"`
	ErrorMessage  string         `json:"error_message,omitempty"`
	InitiatedBy   *uuid.UUID     `json:"initiated_by,omitempty"`
	Username      string         `json:"username,omitempty"`
	StartedAt     time.Time      `json:"started_at"`
	FinishedAt    *time.Time     `json:"finished_at,omitempty"`
}

// VMDeleteCleanupHint advises the UI whether an Azure VM's resource group can be safely deleted alongside the VM.
type VMDeleteCleanupHint struct {
	ResourceGroup          string `json:"resource_group,omitempty"`
	CanDeleteResourceGroup bool   `json:"can_delete_resource_group"`
	SharedVMCountInRG      int    `json:"shared_vm_count_in_rg"`
}

// VMDetailView enriches VMView with associated disks, EIPs, security groups, provider capabilities, and recent operations.
type VMDetailView struct {
	VMView
	Disks             []VMDiskView               `json:"disks"`
	EIPs              []VMEIPView                `json:"eips"`
	SecurityGroups    []VMSecurityGroupView      `json:"security_groups"`
	Capabilities      cloud.ProviderCapabilities `json:"capabilities"`
	RecentOperations  []VMOperationView          `json:"recent_operations"`
	DeleteCleanupHint *VMDeleteCleanupHint       `json:"delete_cleanup_hint,omitempty"`
}

// VMOperationAccepted is returned with HTTP 202 when a VM operation is accepted for post-op tracking or async execution.
type VMOperationAccepted struct {
	OperationID uuid.UUID  `json:"operation_id"`
	AccountID   uuid.UUID  `json:"account_id"`
	RegionID    string     `json:"region_id"`
	VMID        *uuid.UUID `json:"vm_id,omitempty"`
	Action      string     `json:"action"`
	Status      string     `json:"status"`
}

// BatchVMItemResult reports the per-instance outcome of a batch operation.
type BatchVMItemResult struct {
	VMID        uuid.UUID `json:"vm_id"`
	OK          bool      `json:"ok"`
	OperationID uuid.UUID `json:"operation_id,omitempty"`
	Error       string    `json:"error,omitempty"`
}

// BatchVMResponse summarizes a batch VM operation across all requested instances.
type BatchVMResponse struct {
	Action    string              `json:"action"`
	Total     int                 `json:"total"`
	Succeeded int                 `json:"succeeded"`
	Failed    int                 `json:"failed"`
	Results   []BatchVMItemResult `json:"results"`
}

type createVMRequest struct {
	AccountID              uuid.UUID         `json:"account_id"`
	RegionID               string            `json:"region_id"`
	ZoneID                 string            `json:"zone_id"`
	Name                   string            `json:"name"`
	Hostname               string            `json:"hostname"`
	InstanceType           string            `json:"instance_type"`
	VCPU                   int               `json:"vcpu"`
	MemoryMB               int               `json:"memory_mb"`
	ImageID                string            `json:"image_id"`
	OSType                 string            `json:"os_type"`
	VpcExternalID          string            `json:"vpc_external_id"`
	SubnetExternalID       string            `json:"subnet_external_id"`
	SecurityGroupIDs       []string          `json:"security_group_ids"`
	AllocatePublicIP       bool              `json:"allocate_public_ip"`
	PublicIPBandwidthMbps  int               `json:"public_ip_bandwidth_mbps"`
	SystemDisk             *cloud.DiskSpec   `json:"system_disk"`
	DataDisks              []cloud.DiskSpec  `json:"data_disks"`
	Account                string            `json:"account"`
	Password               string            `json:"password"`
	PublicKey              string            `json:"public_key"`
	KeypairName            string            `json:"keypair_name"`
	SSHCredentialID        *uuid.UUID        `json:"ssh_credential_id"`
	UserData               string            `json:"user_data"`
	ProjectID              string            `json:"project_id"`
	DedicatedResourceGroup bool              `json:"dedicated_resource_group,omitempty"`
	Description            string            `json:"description"`
	Tags                   map[string]string `json:"tags"`
}

type stopVMRequest struct {
	Force        bool `json:"force"`
	StopCharging bool `json:"stop_charging"`
}

type changeConfigRequest struct {
	InstanceType string `json:"instance_type"`
	VCPU         int    `json:"vcpu"`
	MemoryMB     int    `json:"memory_mb"`
}

type rebuildRootRequest struct {
	ImageID         string     `json:"image_id"`
	OSType          string     `json:"os_type"`
	Account         string     `json:"account"`
	Password        string     `json:"password"`
	PublicKey       string     `json:"public_key"`
	KeypairName     string     `json:"keypair_name"`
	SSHCredentialID *uuid.UUID `json:"ssh_credential_id"`
	SysSizeGB       int        `json:"sys_size_gb"`
	UserData        string     `json:"user_data"`
}

type deployVMRequest struct {
	Username        string     `json:"username"`
	Password        string     `json:"password"`
	PublicKey       string     `json:"public_key"`
	KeypairName     string     `json:"keypair_name"`
	SSHCredentialID *uuid.UUID `json:"ssh_credential_id"`
	DeleteKeypair   bool       `json:"delete_keypair"`
	UserData        string     `json:"user_data"`
}

type updateVMNameRequest struct {
	Name string `json:"name"`
}

type setVMTagsRequest struct {
	Tags    map[string]string `json:"tags"`
	Replace *bool             `json:"replace"`
}

type saveImageRequest struct {
	Name  string `json:"name"`
	Notes string `json:"notes"`
}

type deleteVMRequest struct {
	ConfirmName         string `json:"confirm_name"`
	DeletePublicIP      *bool  `json:"delete_public_ip,omitempty"`
	DeleteDataDisks     bool   `json:"delete_data_disks,omitempty"`
	DeleteResourceGroup bool   `json:"delete_resource_group,omitempty"`
}

type batchVMRequest struct {
	Action       string            `json:"action"`
	VMIDs        []uuid.UUID       `json:"vm_ids"`
	Force        bool              `json:"force"`
	StopCharging bool              `json:"stop_charging"`
	Tags         map[string]string `json:"tags"`
	Replace      *bool             `json:"replace"`
}

type vmHTTPFailure struct {
	status  int
	code    string
	message string
}

// List handles GET /api/v1/vms with multi-dimensional filtering, RBAC scoping, and pagination.
func (h *VMHandler) List(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "vm service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}

	allowedIDs, allAccounts, err := h.authorizer.AllowedAccountIDs(r.Context(), principal)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to resolve account scope", nil)
		return
	}

	q := r.URL.Query()
	var provider cloud.Provider
	if rawProv := strings.TrimSpace(q.Get("provider")); rawProv != "" {
		provider = cloud.Provider(rawProv)
		if !provider.Valid() {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", fmt.Sprintf("unsupported provider %q", rawProv), nil)
			return
		}
	}

	var accountFilter *uuid.UUID
	if rawAccID := strings.TrimSpace(q.Get("account_id")); rawAccID != "" {
		parsed, err := uuid.Parse(rawAccID)
		if err != nil || parsed == uuid.Nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid account_id filter", nil)
			return
		}
		if !allAccounts && !slices.Contains(allowedIDs, parsed) {
			WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for this account", nil)
			return
		}
		accountFilter = &parsed
	}

	page := 1
	if rawPage := strings.TrimSpace(q.Get("page")); rawPage != "" {
		parsed, err := strconv.Atoi(rawPage)
		if err != nil || parsed <= 0 {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "page must be a positive integer", nil)
			return
		}
		page = parsed
	}

	pageSize := defaultVMPageSize
	if rawSize := strings.TrimSpace(q.Get("page_size")); rawSize != "" {
		parsed, err := strconv.Atoi(rawSize)
		if err != nil || parsed <= 0 {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "page_size must be a positive integer", nil)
			return
		}
		if parsed > maxVMPageSize {
			parsed = maxVMPageSize
		}
		pageSize = parsed
	}

	records, total, err := h.store.ListVMs(r.Context(), VMListFilter{
		AllAccounts: allAccounts,
		AccountIDs:  allowedIDs,
		Provider:    provider,
		AccountID:   accountFilter,
		RegionID:    strings.TrimSpace(q.Get("region_id")),
		Status:      strings.TrimSpace(q.Get("status")),
		GroupName:   strings.TrimSpace(q.Get("group_name")),
		TagKey:      strings.TrimSpace(q.Get("tag_key")),
		TagValue:    strings.TrimSpace(q.Get("tag_value")),
		Q:           strings.TrimSpace(q.Get("q")),
		Page:        page,
		PageSize:    pageSize,
	})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list virtual machines", nil)
		return
	}

	views := make([]VMView, 0, len(records))
	for _, rec := range records {
		views = append(views, toVMView(rec))
	}

	totalPages := 0
	if total > 0 {
		totalPages = int((total + int64(pageSize) - 1) / int64(pageSize))
	}
	WriteJSONWithMeta(w, http.StatusOK, views, &Meta{
		Page:       page,
		PageSize:   pageSize,
		Total:      total,
		TotalPages: totalPages,
	})
}

// Get handles GET /api/v1/vms/{id}, returning VM details, associations, capabilities, and recent operations.
func (h *VMHandler) Get(w http.ResponseWriter, r *http.Request) {
	_, vm, ok := h.requireAuthorizedVM(w, r, false)
	if !ok {
		return
	}

	disks, err := h.store.ListVMDisks(r.Context(), vm.AccountID, vm.RegionID, vm.ExternalID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load vm disks", nil)
		return
	}
	if disks == nil {
		disks = []VMDiskView{}
	}

	eips, err := h.store.ListVMEIPs(r.Context(), vm.AccountID, vm.RegionID, vm.ExternalID, vm.EipExternalID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load vm eips", nil)
		return
	}
	if eips == nil {
		eips = []VMEIPView{}
	}

	secGroups, err := h.store.ListVMSecurityGroups(r.Context(), vm.AccountID, vm.RegionID, vm.SecurityGroupIDs)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load vm security groups", nil)
		return
	}
	if secGroups == nil {
		secGroups = []VMSecurityGroupView{}
	}

	ops, err := h.store.ListVMOperations(r.Context(), vm.ID, 20)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load vm operations", nil)
		return
	}
	opViews := make([]VMOperationView, 0, len(ops))
	for _, op := range ops {
		opViews = append(opViews, toVMOperationView(op))
	}

	var deleteCleanupHint *VMDeleteCleanupHint
	if vm.Provider == cloud.ProviderAzure {
		rg := extractAzureVMResourceGroup(vm)
		sharedCount := 0
		if rg != "" {
			cnt, cntErr := h.store.CountOtherActiveVMsInAzureRG(r.Context(), vm.AccountID, vm.ID, rg)
			if cntErr != nil {
				WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to inspect vm resource group", nil)
				return
			}
			sharedCount = cnt
		}
		deleteCleanupHint = &VMDeleteCleanupHint{
			ResourceGroup:          rg,
			CanDeleteResourceGroup: rg != "" && !strings.EqualFold(rg, "Default") && sharedCount == 0,
			SharedVMCountInRG:      sharedCount,
		}
	}

	caps := cloud.CapabilityMatrix()[vm.Provider]
	WriteJSON(w, http.StatusOK, VMDetailView{
		VMView:            toVMView(vm),
		Disks:             disks,
		EIPs:              eips,
		SecurityGroups:    secGroups,
		Capabilities:      caps,
		RecentOperations:  opViews,
		DeleteCleanupHint: deleteCleanupHint,
	})
}

// ListOperations handles GET /api/v1/operations, returning recent/active VM operations scoped by RBAC.
func (h *VMHandler) ListOperations(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "vm service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	allowedIDs, allAccounts, err := h.authorizer.AllowedAccountIDs(r.Context(), principal)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to resolve account scope", nil)
		return
	}

	activeOnly := false
	if raw := strings.TrimSpace(r.URL.Query().Get("active_only")); raw != "" {
		activeOnly = strings.EqualFold(raw, "true") || raw == "1"
	}
	limit := 20
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, convErr := strconv.Atoi(raw)
		if convErr != nil || parsed <= 0 {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "limit must be a positive integer", nil)
			return
		}
		if parsed > 50 {
			parsed = 50
		}
		limit = parsed
	}

	ops, err := h.store.ListRecentOperations(r.Context(), allAccounts, allowedIDs, activeOnly, limit)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list operations", nil)
		return
	}
	views := make([]VMOperationView, 0, len(ops))
	for _, op := range ops {
		views = append(views, toVMOperationView(op))
	}
	WriteJSON(w, http.StatusOK, views)
}

// GetOperation handles GET /api/v1/operations/{id}, returning the status of an async or synced VM operation.
func (h *VMHandler) GetOperation(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "vm service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	opID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid operation id", nil)
		return
	}

	op, found, err := h.store.GetOperation(r.Context(), opID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load operation", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "OPERATION_NOT_FOUND", "operation not found", nil)
		return
	}

	allowed, err := h.authorizer.CanAccessAccount(r.Context(), principal, op.AccountID, false)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to evaluate permissions", nil)
		return
	}
	if !allowed {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for this operation", nil)
		return
	}

	WriteJSON(w, http.StatusOK, toVMOperationView(op))
}

// Create handles POST /api/v1/vms (asynchronous cross-cloud VM creation returning 202 + operation_id).
func (h *VMHandler) Create(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil || h.factory == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "vm service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	if !canWriteRole(principal.Role) {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions", nil)
		return
	}

	var req createVMRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	req.RegionID = strings.TrimSpace(req.RegionID)
	req.ZoneID = strings.TrimSpace(req.ZoneID)
	req.Name = strings.TrimSpace(req.Name)
	req.Hostname = strings.TrimSpace(req.Hostname)
	req.InstanceType = strings.TrimSpace(req.InstanceType)
	req.ImageID = strings.TrimSpace(req.ImageID)
	if req.AccountID == uuid.Nil || req.RegionID == "" || req.Name == "" || req.ImageID == "" {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "account_id, region_id, name, and image_id are required", nil)
		return
	}
	if req.InstanceType == "" && (req.VCPU <= 0 || req.MemoryMB <= 0) {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "instance_type or positive vcpu and memory_mb are required", nil)
		return
	}
	if req.Password != "" {
		if err := validateVMPassword(req.Password); err != nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
			return
		}
	}

	allowed, err := h.authorizer.CanAccessAccount(r.Context(), principal, req.AccountID, true)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to evaluate permissions", nil)
		return
	}
	if !allowed {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for this account", nil)
		return
	}

	acc, found, err := h.store.GetAccount(r.Context(), req.AccountID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load cloud account", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "ACCOUNT_NOT_FOUND", "cloud account not found", nil)
		return
	}

	if !checkVMCapability(w, acc.Provider, "create_vm") {
		return
	}
	if acc.Provider == cloud.ProviderAWS && req.SystemDisk != nil {
		dt := strings.ToLower(strings.TrimSpace(req.SystemDisk.DiskType))
		if dt == "st1" || dt == "sc1" {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", fmt.Sprintf("AWS system disk does not support %q; use gp3, gp2, or io2", dt), nil)
			return
		}
	}

	spec, err := decryptAccountSpec(h.cipher, acc)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to decrypt cloud account credentials", nil)
		return
	}

	cleanTags, err := validateTagsMap(req.Tags)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	pubKey, accountUser, credName, credSecrets, fail := h.resolveManagedPublicKey(
		r.Context(), principal, req.SSHCredentialID, req.PublicKey, req.Account,
	)
	if fail != nil {
		WriteError(w, fail.status, fail.code, fail.message, nil)
		return
	}

	var sysDisk cloud.DiskSpec
	if req.SystemDisk != nil {
		sysDisk = *req.SystemDisk
	}

	opts := cloud.CreateVMOptions{
		Name:                   req.Name,
		Hostname:               req.Hostname,
		ZoneID:                 req.ZoneID,
		InstanceType:           req.InstanceType,
		VCPU:                   req.VCPU,
		MemoryMB:               req.MemoryMB,
		ImageID:                req.ImageID,
		OSType:                 strings.TrimSpace(req.OSType),
		VpcExternalID:          strings.TrimSpace(req.VpcExternalID),
		SubnetExternalID:       strings.TrimSpace(req.SubnetExternalID),
		SecurityGroupIDs:       slices.Clone(req.SecurityGroupIDs),
		AllocatePublicIP:       req.AllocatePublicIP,
		PublicIPBandwidthMbps:  req.PublicIPBandwidthMbps,
		SystemDisk:             sysDisk,
		DataDisks:              slices.Clone(req.DataDisks),
		Account:                accountUser,
		Password:               req.Password,
		PublicKey:              pubKey,
		KeypairName:            strings.TrimSpace(req.KeypairName),
		UserData:               req.UserData,
		ProjectID:              strings.TrimSpace(req.ProjectID),
		DedicatedResourceGroup: req.DedicatedResourceGroup,
		Description:            strings.TrimSpace(req.Description),
		Tags:                   cleanTags,
	}

	summary := map[string]any{
		"name":                     req.Name,
		"provider":                 acc.Provider,
		"region_id":                req.RegionID,
		"zone_id":                  req.ZoneID,
		"instance_type":            req.InstanceType,
		"image_id":                 req.ImageID,
		"allocate_public_ip":       req.AllocatePublicIP,
		"dedicated_resource_group": req.DedicatedResourceGroup,
		"has_password":             req.Password != "",
		"has_public_key":           pubKey != "",
		"has_user_data":            strings.TrimSpace(req.UserData) != "",
	}
	if req.SSHCredentialID != nil && *req.SSHCredentialID != uuid.Nil {
		summary["ssh_credential_id"] = req.SSHCredentialID.String()
		summary["ssh_credential_name"] = credName
	}

	uid := principalUserIDPtr(principal)
	createKey := acc.ID.String() + "|" + req.RegionID + "|" + strings.ToLower(strings.TrimSpace(req.Name))
	releaseCreate, ok := h.acquireCreateLock(createKey)
	if !ok {
		WriteError(w, http.StatusConflict, "OPERATION_IN_PROGRESS", "同账号、同区域下存在同名云主机正在创建中，请等待完成后重试", nil)
		return
	}
	launched := false
	defer func() {
		if !launched {
			releaseCreate()
		}
	}()

	op, err := h.store.CreateVMOperation(r.Context(), VMOperationRecord{
		ID:            uuid.New(),
		AccountID:     acc.ID,
		RegionID:      req.RegionID,
		Action:        "create_vm",
		ParamsSummary: summary,
		Status:        "pending",
		InitiatedBy:   uid,
		Username:      principal.Username,
		StartedAt:     time.Now().UTC(),
	})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to create vm operation", nil)
		return
	}

	h.recordAudit(r.Context(), principal, r, "vm.create", "vm_operation", op.ID.String(), summary, "succeeded", "", int(time.Since(start).Milliseconds()))

	secrets := collectSecretsFromSpec(spec)
	secrets = append(secrets, credSecrets...)
	if len(strings.TrimSpace(req.Password)) >= 4 {
		secrets = append(secrets, req.Password)
	}
	if len(strings.TrimSpace(req.UserData)) >= 4 {
		secrets = append(secrets, req.UserData)
	}

	sourceIP := ClientIP(r)
	launched = true
	h.launchAsync(func(bgCtx context.Context) {
		defer releaseCreate()
		ctx, cancel := context.WithTimeout(bgCtx, defaultAsyncVMOpTimeout)
		defer cancel()

		_ = h.store.UpdateVMOperation(context.Background(), op.ID, nil, "running", "", nil)

		reg, err := h.openRegionAdapter(ctx, acc.ID, spec, req.RegionID)
		if err != nil {
			h.finishAsyncVMFailure(op.ID, acc.ID, principal, sourceIP, "vm.create", summary, err, secrets...)
			return
		}

		createdVM, err := reg.CreateVM(ctx, opts)
		if err != nil {
			h.finishAsyncVMFailure(op.ID, acc.ID, principal, sourceIP, "vm.create", summary, err, secrets...)
			return
		}
		if h.limiter != nil {
			h.limiter.ResetBackoff(acc.ID)
		}

		if createdVM.ExternalID == "" {
			fin := time.Now().UTC()
			_ = h.store.UpdateVMOperation(context.Background(), op.ID, nil, "failed", "cloud CreateVM returned empty external_id", &fin)
			return
		}
		if createdVM.RegionID == "" {
			createdVM.RegionID = req.RegionID
		}
		if enableErr := h.store.EnsureAccountRegionEnabled(context.Background(), acc.ID, req.RegionID); enableErr != nil {
			slog.Warn("failed to auto-enable account region after vm create", "account_id", acc.ID, "region_id", req.RegionID, "error", enableErr)
		}
		vmUUID, upErr := h.store.UpsertSingleVM(context.Background(), acc.ID, acc.Provider, req.RegionID, createdVM, time.Now().UTC())
		var vmPtr *uuid.UUID
		if upErr == nil && vmUUID != uuid.Nil {
			vmPtr = &vmUUID
		}

		if h.postOp != nil {
			_ = h.store.UpdateVMOperation(context.Background(), op.ID, vmPtr, "running", "", nil)
			h.postOp.StartPostOpPoll(acc.ID, req.RegionID, createdVM.ExternalID, []string{"running"}, op.ID)
			return
		}

		fin := time.Now().UTC()
		_ = h.store.UpdateVMOperation(context.Background(), op.ID, vmPtr, "succeeded", "", &fin)
	})

	WriteJSON(w, http.StatusAccepted, VMOperationAccepted{
		OperationID: op.ID,
		AccountID:   acc.ID,
		RegionID:    req.RegionID,
		Action:      "create_vm",
		Status:      "pending",
	})
}

// Start handles POST /api/v1/vms/{id}/start.
func (h *VMHandler) Start(w http.ResponseWriter, r *http.Request) {
	principal, vm, ok := h.requireAuthorizedVM(w, r, true)
	if !ok {
		return
	}
	if !checkVMCapability(w, vm.Provider, "start_stop") {
		return
	}
	var req struct{}
	if err := decodeOptionalStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	h.executeAsyncPostOpAction(w, r, principal, vm, "start_vm", "vm.start", nil, []string{"running"}, nil,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			return vm.ExternalID, reg.StartVM(ctx, vm.ExternalID)
		},
	)
}

// Stop handles POST /api/v1/vms/{id}/stop (supporting force and stop_charging options).
func (h *VMHandler) Stop(w http.ResponseWriter, r *http.Request) {
	principal, vm, ok := h.requireAuthorizedVM(w, r, true)
	if !ok {
		return
	}
	if !checkVMCapability(w, vm.Provider, "start_stop") {
		return
	}
	var req stopVMRequest
	if err := decodeOptionalStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	params := map[string]any{
		"force":         req.Force,
		"stop_charging": req.StopCharging,
	}
	h.executeAsyncPostOpAction(w, r, principal, vm, "stop_vm", "vm.stop", params, []string{"stopped"}, nil,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			return vm.ExternalID, reg.StopVM(ctx, vm.ExternalID, cloud.StopVMOptions{
				Force:        req.Force,
				StopCharging: req.StopCharging,
			})
		},
	)
}

// Reboot handles POST /api/v1/vms/{id}/reboot.
func (h *VMHandler) Reboot(w http.ResponseWriter, r *http.Request) {
	principal, vm, ok := h.requireAuthorizedVM(w, r, true)
	if !ok {
		return
	}
	if !checkVMCapability(w, vm.Provider, "start_stop") {
		return
	}
	var req struct{}
	if err := decodeOptionalStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	h.executeAsyncPostOpAction(w, r, principal, vm, "reboot_vm", "vm.reboot", nil, []string{"running"}, nil,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			return vm.ExternalID, reg.RebootVM(ctx, vm.ExternalID)
		},
	)
}

// ChangeConfig handles POST /api/v1/vms/{id}/change-config, verifying the VM is stopped first.
func (h *VMHandler) ChangeConfig(w http.ResponseWriter, r *http.Request) {
	principal, vm, ok := h.requireAuthorizedVM(w, r, true)
	if !ok {
		return
	}
	if !checkVMCapability(w, vm.Provider, "change_config") {
		return
	}

	var req changeConfigRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	req.InstanceType = strings.TrimSpace(req.InstanceType)
	if req.InstanceType == "" && (req.VCPU <= 0 || req.MemoryMB <= 0) {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "instance_type or positive vcpu and memory_mb are required", nil)
		return
	}

	release, ok := h.acquireVMOperationLockOrRespond(r.Context(), w, vm.ID, "change_config")
	if !ok {
		return
	}
	defer release()

	if !strings.EqualFold(strings.TrimSpace(vm.Status), "stopped") {
		WriteError(w, http.StatusConflict, "INVALID_VM_STATE", fmt.Sprintf("instance must be stopped before changing configuration (current status: %s)", vm.Status), map[string]any{
			"current_status":  vm.Status,
			"required_status": "stopped",
		})
		return
	}

	params := map[string]any{
		"instance_type": req.InstanceType,
		"vcpu":          req.VCPU,
		"memory_mb":     req.MemoryMB,
	}
	h.executeAsyncPostOpActionLocked(w, r, principal, vm, "change_config", "vm.change_config", params, []string{"stopped", "running"}, nil,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			return vm.ExternalID, reg.ChangeConfig(ctx, vm.ExternalID, cloud.ChangeVMConfigOptions{
				InstanceType: req.InstanceType,
				VCPU:         req.VCPU,
				MemoryMB:     req.MemoryMB,
			})
		},
	)
}

// RebuildRoot handles POST /api/v1/vms/{id}/rebuild-root, supporting managed SSH public keys.
func (h *VMHandler) RebuildRoot(w http.ResponseWriter, r *http.Request) {
	principal, vm, ok := h.requireAuthorizedVM(w, r, true)
	if !ok {
		return
	}
	if !checkVMCapability(w, vm.Provider, "rebuild_root") {
		return
	}

	var req rebuildRootRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	req.ImageID = strings.TrimSpace(req.ImageID)
	if req.ImageID == "" {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "image_id is required", nil)
		return
	}
	if req.SysSizeGB < 0 {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "sys_size_gb cannot be negative", nil)
		return
	}
	if req.Password != "" {
		if err := validateVMPassword(req.Password); err != nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
			return
		}
	}

	pubKey, accountUser, credName, credSecrets, fail := h.resolveManagedPublicKey(
		r.Context(), principal, req.SSHCredentialID, req.PublicKey, req.Account,
	)
	if fail != nil {
		WriteError(w, fail.status, fail.code, fail.message, nil)
		return
	}

	params := map[string]any{
		"image_id":       req.ImageID,
		"os_type":        strings.TrimSpace(req.OSType),
		"sys_size_gb":    req.SysSizeGB,
		"has_password":   req.Password != "",
		"has_public_key": pubKey != "",
		"has_user_data":  strings.TrimSpace(req.UserData) != "",
	}
	if req.SSHCredentialID != nil && *req.SSHCredentialID != uuid.Nil {
		params["ssh_credential_id"] = req.SSHCredentialID.String()
		params["ssh_credential_name"] = credName
	}

	var extraSecrets []string
	extraSecrets = append(extraSecrets, credSecrets...)
	if len(strings.TrimSpace(req.Password)) >= 4 {
		extraSecrets = append(extraSecrets, req.Password)
	}
	if len(strings.TrimSpace(req.UserData)) >= 4 {
		extraSecrets = append(extraSecrets, req.UserData)
	}

	h.executeAsyncPostOpAction(w, r, principal, vm, "rebuild_root", "vm.rebuild_root", params, []string{"running"}, extraSecrets,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			newExtID, err := reg.RebuildRoot(ctx, vm.ExternalID, cloud.RebuildRootOptions{
				ImageID:     req.ImageID,
				OSType:      strings.TrimSpace(req.OSType),
				Account:     accountUser,
				Password:    req.Password,
				PublicKey:   pubKey,
				KeypairName: strings.TrimSpace(req.KeypairName),
				SysSizeGB:   req.SysSizeGB,
				UserData:    req.UserData,
			})
			if err != nil {
				return "", err
			}
			if strings.TrimSpace(newExtID) != "" {
				return strings.TrimSpace(newExtID), nil
			}
			return vm.ExternalID, nil
		},
	)
}

// Deploy handles POST /api/v1/vms/{id}/deploy with pre-SDK capability gating.
func (h *VMHandler) Deploy(w http.ResponseWriter, r *http.Request) {
	principal, vm, ok := h.requireAuthorizedVM(w, r, true)
	if !ok {
		return
	}
	if !checkVMCapability(w, vm.Provider, "deploy_vm") {
		return
	}

	var req deployVMRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	if req.Password != "" {
		if err := validateVMPassword(req.Password); err != nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
			return
		}
	}

	pubKey, username, credName, credSecrets, fail := h.resolveManagedPublicKey(
		r.Context(), principal, req.SSHCredentialID, req.PublicKey, req.Username,
	)
	if fail != nil {
		WriteError(w, fail.status, fail.code, fail.message, nil)
		return
	}

	keypairName := strings.TrimSpace(req.KeypairName)
	if req.Password == "" && pubKey == "" && keypairName == "" && !req.DeleteKeypair && strings.TrimSpace(req.UserData) == "" {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "at least one deploy action (password, public_key, ssh_credential_id, keypair_name, delete_keypair, or user_data) is required", nil)
		return
	}

	params := map[string]any{
		"username":       username,
		"delete_keypair": req.DeleteKeypair,
		"has_password":   req.Password != "",
		"has_public_key": pubKey != "",
		"has_user_data":  strings.TrimSpace(req.UserData) != "",
	}
	if req.SSHCredentialID != nil && *req.SSHCredentialID != uuid.Nil {
		params["ssh_credential_id"] = req.SSHCredentialID.String()
		params["ssh_credential_name"] = credName
	}

	var extraSecrets []string
	extraSecrets = append(extraSecrets, credSecrets...)
	if len(strings.TrimSpace(req.Password)) >= 4 {
		extraSecrets = append(extraSecrets, req.Password)
	}
	if len(strings.TrimSpace(req.UserData)) >= 4 {
		extraSecrets = append(extraSecrets, req.UserData)
	}

	targetStatuses := []string{"running", "stopped"}
	if strings.EqualFold(vm.Status, "stopped") {
		targetStatuses = []string{"stopped"}
	} else if strings.EqualFold(vm.Status, "running") {
		targetStatuses = []string{"running"}
	}

	h.executeAsyncPostOpAction(w, r, principal, vm, "deploy_vm", "vm.deploy", params, targetStatuses, extraSecrets,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			return vm.ExternalID, reg.DeployVM(ctx, vm.ExternalID, cloud.DeployVMOptions{
				Username:      username,
				Password:      req.Password,
				PublicKey:     pubKey,
				KeypairName:   keypairName,
				DeleteKeypair: req.DeleteKeypair,
				UserData:      req.UserData,
			})
		},
	)
}

// UpdateName handles PATCH /api/v1/vms/{id}/name with pre-SDK capability gating.
func (h *VMHandler) UpdateName(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	principal, vm, ok := h.requireAuthorizedVM(w, r, true)
	if !ok {
		return
	}
	if !checkVMCapability(w, vm.Provider, "update_vm_name") {
		return
	}

	var req updateVMNameRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	newName := strings.TrimSpace(req.Name)
	if newName == "" {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "name is required", nil)
		return
	}
	release, ok := h.acquireVMOperationLockOrRespond(r.Context(), w, vm.ID, "update_vm_name")
	if !ok {
		return
	}
	defer release()

	acc, found, err := h.store.GetAccount(r.Context(), vm.AccountID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load cloud account", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "ACCOUNT_NOT_FOUND", "cloud account not found", nil)
		return
	}
	spec, err := decryptAccountSpec(h.cipher, acc)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to decrypt cloud account credentials", nil)
		return
	}
	secrets := collectSecretsFromSpec(spec)
	params := map[string]any{"old_name": vm.Name, "new_name": newName}

	reg, err := h.openRegionAdapter(r.Context(), acc.ID, spec, vm.RegionID)
	if err != nil {
		h.recordFailedSyncOp(r.Context(), r, principal, vm, "update_vm_name", "vm.update_name", params, start, err, secrets...)
		writeMappedCloudError(w, err, secrets...)
		return
	}

	if err := reg.UpdateVMName(r.Context(), vm.ExternalID, newName); err != nil {
		h.recordFailedSyncOp(r.Context(), r, principal, vm, "update_vm_name", "vm.update_name", params, start, err, secrets...)
		writeMappedCloudError(w, err, secrets...)
		return
	}
	if h.limiter != nil {
		h.limiter.ResetBackoff(acc.ID)
	}

	persistCtx, persistCancel := detachedWriteContext(r.Context())
	defer persistCancel()
	if err := h.store.UpdateVMName(persistCtx, vm.ID, newName); err != nil {
		h.recordLocalPersistFailure(r.Context(), r, principal, vm, "update_vm_name", "vm.update_name", params, start, err, secrets...)
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "cloud operation succeeded but failed to persist local state", nil)
		return
	}
	vm.Name = newName

	now := time.Now().UTC()
	uid := principalUserIDPtr(principal)
	vmID := vm.ID
	_, _ = h.store.CreateVMOperation(persistCtx, VMOperationRecord{
		ID:            uuid.New(),
		AccountID:     vm.AccountID,
		RegionID:      vm.RegionID,
		VMInstanceID:  &vmID,
		Action:        "update_vm_name",
		ParamsSummary: params,
		Status:        "succeeded",
		InitiatedBy:   uid,
		StartedAt:     start.UTC(),
		FinishedAt:    &now,
	})
	h.recordAudit(r.Context(), principal, r, "vm.update_name", "vm", vm.ID.String(), params, "succeeded", "", int(time.Since(start).Milliseconds()))

	WriteJSON(w, http.StatusOK, toVMView(vm))
}

// SetTags handles PUT /api/v1/vms/{id}/tags, updating both cloud tags and local tags JSONB.
func (h *VMHandler) SetTags(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	principal, vm, ok := h.requireAuthorizedVM(w, r, true)
	if !ok {
		return
	}
	if !checkVMCapability(w, vm.Provider, "set_tags") {
		return
	}

	var req setVMTagsRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	if req.Tags == nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "tags object is required", nil)
		return
	}
	cleanTags, err := validateTagsMap(req.Tags)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	replace := true
	if req.Replace != nil {
		replace = *req.Replace
	}
	release, ok := h.acquireVMOperationLockOrRespond(r.Context(), w, vm.ID, "set_tags")
	if !ok {
		return
	}
	defer release()

	acc, found, err := h.store.GetAccount(r.Context(), vm.AccountID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load cloud account", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "ACCOUNT_NOT_FOUND", "cloud account not found", nil)
		return
	}
	spec, err := decryptAccountSpec(h.cipher, acc)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to decrypt cloud account credentials", nil)
		return
	}
	secrets := collectSecretsFromSpec(spec)
	params := map[string]any{"tags": cleanTags, "replace": replace}

	reg, err := h.openRegionAdapter(r.Context(), acc.ID, spec, vm.RegionID)
	if err != nil {
		h.recordFailedSyncOp(r.Context(), r, principal, vm, "set_tags", "vm.set_tags", params, start, err, secrets...)
		writeMappedCloudError(w, err, secrets...)
		return
	}

	if err := reg.SetVMTags(r.Context(), vm.ExternalID, cleanTags, replace); err != nil {
		h.recordFailedSyncOp(r.Context(), r, principal, vm, "set_tags", "vm.set_tags", params, start, err, secrets...)
		writeMappedCloudError(w, err, secrets...)
		return
	}
	if h.limiter != nil {
		h.limiter.ResetBackoff(acc.ID)
	}

	persistCtx, persistCancel := detachedWriteContext(r.Context())
	defer persistCancel()
	finalTags := mergeTagsMap(vm.Tags, cleanTags, replace)
	if err := h.store.UpdateVMTags(persistCtx, vm.ID, finalTags); err != nil {
		h.recordLocalPersistFailure(r.Context(), r, principal, vm, "set_tags", "vm.set_tags", params, start, err, secrets...)
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "cloud operation succeeded but failed to persist local state", nil)
		return
	}
	vm.Tags = finalTags

	now := time.Now().UTC()
	uid := principalUserIDPtr(principal)
	vmID := vm.ID
	_, _ = h.store.CreateVMOperation(persistCtx, VMOperationRecord{
		ID:            uuid.New(),
		AccountID:     vm.AccountID,
		RegionID:      vm.RegionID,
		VMInstanceID:  &vmID,
		Action:        "set_tags",
		ParamsSummary: params,
		Status:        "succeeded",
		InitiatedBy:   uid,
		StartedAt:     start.UTC(),
		FinishedAt:    &now,
	})
	h.recordAudit(r.Context(), principal, r, "vm.set_tags", "vm", vm.ID.String(), params, "succeeded", "", int(time.Since(start).Milliseconds()))

	WriteJSON(w, http.StatusOK, toVMView(vm))
}

// SaveImage handles POST /api/v1/vms/{id}/save-image asynchronously, recording vm_operations.
func (h *VMHandler) SaveImage(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	principal, vm, ok := h.requireAuthorizedVM(w, r, true)
	if !ok {
		return
	}
	if !checkVMCapability(w, vm.Provider, "save_image") {
		return
	}

	var req saveImageRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.Notes = strings.TrimSpace(req.Notes)
	if req.Name == "" {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "image name is required", nil)
		return
	}
	release, ok := h.acquireVMOperationLockOrRespond(r.Context(), w, vm.ID, "save_image")
	if !ok {
		return
	}
	defer release()

	acc, found, err := h.store.GetAccount(r.Context(), vm.AccountID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load cloud account", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "ACCOUNT_NOT_FOUND", "cloud account not found", nil)
		return
	}
	spec, err := decryptAccountSpec(h.cipher, acc)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to decrypt cloud account credentials", nil)
		return
	}
	secrets := collectSecretsFromSpec(spec)

	summary := map[string]any{
		"image_name": req.Name,
		"notes":      req.Notes,
	}
	uid := principalUserIDPtr(principal)
	vmID := vm.ID
	op, err := h.store.CreateVMOperation(r.Context(), VMOperationRecord{
		ID:            uuid.New(),
		AccountID:     vm.AccountID,
		RegionID:      vm.RegionID,
		VMInstanceID:  &vmID,
		Action:        "save_image",
		ParamsSummary: summary,
		Status:        "pending",
		InitiatedBy:   uid,
		StartedAt:     time.Now().UTC(),
	})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to create save-image operation", nil)
		return
	}

	h.recordAudit(r.Context(), principal, r, "vm.save_image", "vm", vm.ID.String(), summary, "succeeded", "", int(time.Since(start).Milliseconds()))

	sourceIP := ClientIP(r)
	h.launchAsync(func(bgCtx context.Context) {
		ctx, cancel := context.WithTimeout(bgCtx, defaultAsyncVMOpTimeout)
		defer cancel()

		_ = h.store.UpdateVMOperation(context.Background(), op.ID, &vmID, "running", "", nil)

		reg, err := h.openRegionAdapter(ctx, acc.ID, spec, vm.RegionID)
		if err != nil {
			h.finishAsyncVMFailure(op.ID, acc.ID, principal, sourceIP, "vm.save_image", summary, err, secrets...)
			return
		}

		_, err = reg.SaveImage(ctx, vm.ExternalID, cloud.SaveImageOptions{
			Name:  req.Name,
			Notes: req.Notes,
		})
		if err != nil {
			h.finishAsyncVMFailure(op.ID, acc.ID, principal, sourceIP, "vm.save_image", summary, err, secrets...)
			return
		}
		if h.limiter != nil {
			h.limiter.ResetBackoff(acc.ID)
		}

		fin := time.Now().UTC()
		_ = h.store.UpdateVMOperation(context.Background(), op.ID, &vmID, "succeeded", "", &fin)
		if h.postOp != nil {
			_, _ = h.postOp.TriggerRegionSync(context.Background(), vm.AccountID, vm.RegionID, "post_op")
		}
	})

	WriteJSON(w, http.StatusAccepted, VMOperationAccepted{
		OperationID: op.ID,
		AccountID:   vm.AccountID,
		RegionID:    vm.RegionID,
		VMID:        &vmID,
		Action:      "save_image",
		Status:      "pending",
	})
}

// Delete handles DELETE /api/v1/vms/{id}, requiring exact confirm_name matching vm.Name or vm.ExternalID.
func (h *VMHandler) Delete(w http.ResponseWriter, r *http.Request) {
	principal, vm, ok := h.requireAuthorizedVM(w, r, true)
	if !ok {
		return
	}
	if !checkVMCapability(w, vm.Provider, "delete_vm") {
		return
	}

	req, err := decodeDeleteVMRequest(r)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	if req.ConfirmName == "" || (req.ConfirmName != vm.Name && req.ConfirmName != vm.ExternalID) {
		WriteError(w, http.StatusBadRequest, "CONFIRMATION_MISMATCH", "confirm_name must exactly match the VM name or external_id", nil)
		return
	}

	deletePublicIP := true
	if req.DeletePublicIP != nil {
		deletePublicIP = *req.DeletePublicIP
	}
	deleteResourceGroup := req.DeleteResourceGroup && vm.Provider == cloud.ProviderAzure
	deleteOpts := cloud.DeleteVMOptions{
		DeletePublicIP:      deletePublicIP,
		DeleteDataDisks:     req.DeleteDataDisks,
		DeleteResourceGroup: deleteResourceGroup,
	}

	params := map[string]any{
		"confirm_name":          req.ConfirmName,
		"vm_name":               vm.Name,
		"external_id":           vm.ExternalID,
		"delete_public_ip":      deleteOpts.DeletePublicIP,
		"delete_data_disks":     deleteOpts.DeleteDataDisks,
		"delete_resource_group": deleteOpts.DeleteResourceGroup,
	}
	h.executeAsyncPostOpAction(w, r, principal, vm, "delete_vm", "vm.delete", params, []string{"deleted"}, nil,
		func(ctx context.Context, reg cloud.RegionAdapter) (string, error) {
			return vm.ExternalID, reg.DeleteVM(ctx, vm.ExternalID, deleteOpts)
		},
	)
}

// Batch handles POST /api/v1/vms/batch for start|stop|reboot|set_tags with bounded concurrency and per-account rate limiting.
func (h *VMHandler) Batch(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil || h.factory == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "vm service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	if !canWriteRole(principal.Role) {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions", nil)
		return
	}

	var req batchVMRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	req.Action = strings.ToLower(strings.TrimSpace(req.Action))
	switch req.Action {
	case "start", "stop", "reboot", "set_tags":
	default:
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", fmt.Sprintf("unsupported batch action %q", req.Action), nil)
		return
	}

	vmIDs, err := dedupOrderedUUIDs(req.VMIDs)
	if err != nil || len(vmIDs) == 0 {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "vm_ids must contain at least one valid UUID", nil)
		return
	}
	if len(vmIDs) > maxBatchVMCount {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", fmt.Sprintf("batch requests are limited to %d VMs", maxBatchVMCount), nil)
		return
	}

	var cleanTags map[string]string
	replace := true
	if req.Action == "set_tags" {
		if req.Tags == nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "tags object is required for set_tags", nil)
			return
		}
		cleanTags, err = validateTagsMap(req.Tags)
		if err != nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
			return
		}
		if req.Replace != nil {
			replace = *req.Replace
		}
	}

	results := make([]BatchVMItemResult, len(vmIDs))
	sem := make(chan struct{}, maxBatchVMConcurrency)
	var wg sync.WaitGroup

	for i, vmID := range vmIDs {
		i, vmID := i, vmID
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			results[i] = h.executeBatchItem(r.Context(), r, principal, req, vmID, cleanTags, replace)
		}()
	}
	wg.Wait()

	succeeded := 0
	for _, res := range results {
		if res.OK {
			succeeded++
		}
	}

	WriteJSON(w, http.StatusOK, BatchVMResponse{
		Action:    req.Action,
		Total:     len(results),
		Succeeded: succeeded,
		Failed:    len(results) - succeeded,
		Results:   results,
	})
}

func (h *VMHandler) executeBatchItem(
	ctx context.Context,
	r *http.Request,
	principal auth.Principal,
	req batchVMRequest,
	vmID uuid.UUID,
	cleanTags map[string]string,
	replace bool,
) BatchVMItemResult {
	start := time.Now()
	vm, found, err := h.store.GetVM(ctx, vmID)
	if err != nil {
		return BatchVMItemResult{VMID: vmID, OK: false, Error: "failed to load vm"}
	}
	if !found {
		return BatchVMItemResult{VMID: vmID, OK: false, Error: "vm not found"}
	}

	allowed, err := h.authorizer.CanAccessAccount(ctx, principal, vm.AccountID, true)
	if err != nil {
		return BatchVMItemResult{VMID: vmID, OK: false, Error: "failed to evaluate permissions"}
	}
	if !allowed {
		return BatchVMItemResult{VMID: vmID, OK: false, Error: "forbidden: insufficient permissions for this vm"}
	}

	capName := "start_stop"
	opAction := req.Action + "_vm"
	if req.Action == "set_tags" {
		capName = "set_tags"
		opAction = "set_tags"
	}
	if supported, reason := cloud.CheckCapability(vm.Provider, capName); !supported {
		return BatchVMItemResult{VMID: vmID, OK: false, Error: reason}
	}
	release, conflict, err := h.acquireVMOperationLock(ctx, vm.ID, opAction)
	if err != nil {
		return BatchVMItemResult{VMID: vmID, OK: false, Error: "failed to check active vm operation"}
	}
	if conflict != nil {
		return BatchVMItemResult{
			VMID:  vmID,
			OK:    false,
			Error: fmt.Sprintf("OPERATION_IN_PROGRESS: %s", activeVMOperationMessage(*conflict)),
		}
	}
	defer release()

	acc, found, err := h.store.GetAccount(ctx, vm.AccountID)
	if err != nil || !found {
		return BatchVMItemResult{VMID: vmID, OK: false, Error: "cloud account not found"}
	}
	spec, err := decryptAccountSpec(h.cipher, acc)
	if err != nil {
		return BatchVMItemResult{VMID: vmID, OK: false, Error: "failed to decrypt account credentials"}
	}
	secrets := collectSecretsFromSpec(spec)

	reg, err := h.openRegionAdapter(ctx, acc.ID, spec, vm.RegionID)
	if err != nil {
		safeErr := redactSecrets(err.Error(), secrets...)
		h.recordFailedSyncOp(ctx, r, principal, vm, opAction, "vm.batch."+req.Action, nil, start, err, secrets...)
		return BatchVMItemResult{VMID: vmID, OK: false, Error: safeErr}
	}

	var targetStatuses []string
	var params map[string]any
	switch req.Action {
	case "start":
		targetStatuses = []string{"running"}
		err = reg.StartVM(ctx, vm.ExternalID)
	case "stop":
		targetStatuses = []string{"stopped"}
		params = map[string]any{"force": req.Force, "stop_charging": req.StopCharging}
		err = reg.StopVM(ctx, vm.ExternalID, cloud.StopVMOptions{Force: req.Force, StopCharging: req.StopCharging})
	case "reboot":
		targetStatuses = []string{"running"}
		err = reg.RebootVM(ctx, vm.ExternalID)
	case "set_tags":
		params = map[string]any{"tags": cleanTags, "replace": replace}
		err = reg.SetVMTags(ctx, vm.ExternalID, cleanTags, replace)
	}
	if err != nil {
		safeErr := redactSecrets(err.Error(), secrets...)
		h.recordFailedSyncOp(ctx, r, principal, vm, opAction, "vm.batch."+req.Action, params, start, err, secrets...)
		return BatchVMItemResult{VMID: vmID, OK: false, Error: safeErr}
	}

	if h.limiter != nil {
		h.limiter.ResetBackoff(acc.ID)
	}

	now := time.Now().UTC()
	uid := principalUserIDPtr(principal)
	vmPtr := vm.ID

	if req.Action == "set_tags" {
		persistCtx, persistCancel := detachedWriteContext(ctx)
		defer persistCancel()
		finalTags := mergeTagsMap(vm.Tags, cleanTags, replace)
		if upErr := h.store.UpdateVMTags(persistCtx, vm.ID, finalTags); upErr != nil {
			h.recordLocalPersistFailure(ctx, r, principal, vm, opAction, "vm.batch."+req.Action, params, start, upErr, secrets...)
			return BatchVMItemResult{VMID: vmID, OK: false, Error: "cloud tags updated, failed to persist local tags"}
		}
		op, _ := h.store.CreateVMOperation(persistCtx, VMOperationRecord{
			ID:            uuid.New(),
			AccountID:     vm.AccountID,
			RegionID:      vm.RegionID,
			VMInstanceID:  &vmPtr,
			Action:        opAction,
			ParamsSummary: params,
			Status:        "succeeded",
			InitiatedBy:   uid,
			StartedAt:     start.UTC(),
			FinishedAt:    &now,
		})
		h.recordAudit(ctx, principal, r, "vm.batch."+req.Action, "vm", vm.ID.String(), params, "succeeded", "", int(time.Since(start).Milliseconds()))
		return BatchVMItemResult{VMID: vmID, OK: true, OperationID: op.ID}
	}

	status := "succeeded"
	var fin *time.Time = &now
	if h.postOp != nil {
		status = "running"
		fin = nil
	}
	op, err := h.store.CreateVMOperation(context.Background(), VMOperationRecord{
		ID:            uuid.New(),
		AccountID:     vm.AccountID,
		RegionID:      vm.RegionID,
		VMInstanceID:  &vmPtr,
		Action:        opAction,
		ParamsSummary: params,
		Status:        status,
		InitiatedBy:   uid,
		StartedAt:     start.UTC(),
		FinishedAt:    fin,
	})
	if err == nil && h.postOp != nil {
		h.postOp.StartPostOpPoll(vm.AccountID, vm.RegionID, vm.ExternalID, targetStatuses, op.ID)
	}
	h.recordAudit(context.Background(), principal, r, "vm.batch."+req.Action, "vm", vm.ID.String(), params, "succeeded", "", int(time.Since(start).Milliseconds()))
	return BatchVMItemResult{VMID: vmID, OK: true, OperationID: op.ID}
}

func (h *VMHandler) requireAuthorizedVM(w http.ResponseWriter, r *http.Request, write bool) (auth.Principal, VMRecord, bool) {
	if h == nil || h.store == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "vm service unavailable", nil)
		return auth.Principal{}, VMRecord{}, false
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return auth.Principal{}, VMRecord{}, false
	}
	if write && !canWriteRole(principal.Role) {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions", nil)
		return auth.Principal{}, VMRecord{}, false
	}
	vmID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid vm id", nil)
		return auth.Principal{}, VMRecord{}, false
	}

	vm, found, err := h.store.GetVM(r.Context(), vmID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load vm", nil)
		return auth.Principal{}, VMRecord{}, false
	}
	if !found {
		WriteError(w, http.StatusNotFound, "VM_NOT_FOUND", "vm not found", nil)
		return auth.Principal{}, VMRecord{}, false
	}

	allowed, err := h.authorizer.CanAccessAccount(r.Context(), principal, vm.AccountID, write)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to evaluate permissions", nil)
		return auth.Principal{}, VMRecord{}, false
	}
	if !allowed {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for this vm", nil)
		return auth.Principal{}, VMRecord{}, false
	}
	return principal, vm, true
}

func (h *VMHandler) executeAsyncPostOpAction(
	w http.ResponseWriter,
	r *http.Request,
	principal auth.Principal,
	vm VMRecord,
	opAction, auditAction string,
	params map[string]any,
	targetStatuses []string,
	extraSecrets []string,
	fn func(ctx context.Context, reg cloud.RegionAdapter) (string, error),
) {
	release, ok := h.acquireVMOperationLockOrRespond(r.Context(), w, vm.ID, opAction)
	if !ok {
		return
	}
	defer release()
	h.executeAsyncPostOpActionLocked(w, r, principal, vm, opAction, auditAction, params, targetStatuses, extraSecrets, fn)
}

func (h *VMHandler) executeAsyncPostOpActionLocked(
	w http.ResponseWriter,
	r *http.Request,
	principal auth.Principal,
	vm VMRecord,
	opAction, auditAction string,
	params map[string]any,
	targetStatuses []string,
	extraSecrets []string,
	fn func(ctx context.Context, reg cloud.RegionAdapter) (string, error),
) {
	start := time.Now()
	acc, found, err := h.store.GetAccount(r.Context(), vm.AccountID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load cloud account", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "ACCOUNT_NOT_FOUND", "cloud account not found", nil)
		return
	}
	spec, err := decryptAccountSpec(h.cipher, acc)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to decrypt cloud account credentials", nil)
		return
	}
	secrets := collectSecretsFromSpec(spec)
	secrets = append(secrets, extraSecrets...)

	uid := principalUserIDPtr(principal)
	vmID := vm.ID
	op, err := h.store.CreateVMOperation(r.Context(), VMOperationRecord{
		ID:            uuid.New(),
		AccountID:     vm.AccountID,
		RegionID:      vm.RegionID,
		VMInstanceID:  &vmID,
		Action:        opAction,
		ParamsSummary: params,
		Status:        "pending",
		InitiatedBy:   uid,
		Username:      principal.Username,
		StartedAt:     time.Now().UTC(),
	})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to record vm operation", nil)
		return
	}

	h.recordAudit(r.Context(), principal, r, auditAction, "vm", vm.ID.String(), params, "succeeded", "", int(time.Since(start).Milliseconds()))

	sourceIP := ClientIP(r)
	h.launchAsync(func(bgCtx context.Context) {
		ctx, cancel := context.WithTimeout(bgCtx, defaultAsyncVMOpTimeout)
		defer cancel()

		_ = h.store.UpdateVMOperation(context.Background(), op.ID, &vmID, "running", "", nil)

		reg, err := h.openRegionAdapter(ctx, acc.ID, spec, vm.RegionID)
		if err != nil {
			h.finishAsyncVMFailure(op.ID, acc.ID, principal, sourceIP, auditAction, params, err, secrets...)
			return
		}

		pollExtID, err := fn(ctx, reg)
		if err != nil {
			h.finishAsyncVMFailure(op.ID, acc.ID, principal, sourceIP, auditAction, params, err, secrets...)
			return
		}
		if h.limiter != nil {
			h.limiter.ResetBackoff(acc.ID)
		}
		if strings.TrimSpace(pollExtID) == "" {
			pollExtID = vm.ExternalID
		}

		if h.postOp != nil {
			_ = h.store.UpdateVMOperation(context.Background(), op.ID, &vmID, "running", "", nil)
			h.postOp.StartPostOpPoll(vm.AccountID, vm.RegionID, pollExtID, targetStatuses, op.ID)
			return
		}

		fin := time.Now().UTC()
		_ = h.store.UpdateVMOperation(context.Background(), op.ID, &vmID, "succeeded", "", &fin)
	})

	WriteJSON(w, http.StatusAccepted, VMOperationAccepted{
		OperationID: op.ID,
		AccountID:   vm.AccountID,
		RegionID:    vm.RegionID,
		VMID:        &vmID,
		Action:      opAction,
		Status:      "pending",
	})
}

func (h *VMHandler) openRegionAdapter(ctx context.Context, accountID uuid.UUID, spec cloud.AccountSpec, regionID string) (cloud.RegionAdapter, error) {
	if h.factory == nil {
		return nil, errors.New("api: cloud adapter factory is unavailable")
	}
	if h.limiter != nil {
		if err := h.limiter.Wait(ctx, accountID); err != nil {
			return nil, err
		}
	}
	prov, err := h.factory.Open(ctx, spec)
	if err != nil {
		if cloud.IsThrottleError(err) && h.limiter != nil {
			h.limiter.RecordThrottle(accountID)
		}
		return nil, err
	}
	reg, err := prov.Region(regionID)
	if err != nil {
		if cloud.IsThrottleError(err) && h.limiter != nil {
			h.limiter.RecordThrottle(accountID)
		}
		return nil, err
	}
	return reg, nil
}

func (h *VMHandler) resolveManagedPublicKey(
	ctx context.Context,
	principal auth.Principal,
	credID *uuid.UUID,
	explicitPubKey, explicitAccount string,
) (pubKey, account, credName string, secrets []string, fail *vmHTTPFailure) {
	pubKey = strings.TrimSpace(explicitPubKey)
	account = strings.TrimSpace(explicitAccount)
	if credID == nil || *credID == uuid.Nil {
		return pubKey, account, "", nil, nil
	}
	if pubKey != "" {
		return "", "", "", nil, &vmHTTPFailure{
			status:  http.StatusBadRequest,
			code:    "VALIDATION_ERROR",
			message: "specify either ssh_credential_id or public_key, not both",
		}
	}

	cred, found, err := h.store.GetSSHCredential(ctx, *credID)
	if err != nil {
		return "", "", "", nil, &vmHTTPFailure{
			status:  http.StatusInternalServerError,
			code:    "INTERNAL_ERROR",
			message: "failed to load ssh credential",
		}
	}
	if !found {
		return "", "", "", nil, &vmHTTPFailure{
			status:  http.StatusNotFound,
			code:    "SSH_CREDENTIAL_NOT_FOUND",
			message: "ssh credential not found",
		}
	}

	allowedGroups, allGroups, err := h.authorizer.AllowedGroupsForVault(ctx, principal)
	if err != nil {
		return "", "", "", nil, &vmHTTPFailure{
			status:  http.StatusInternalServerError,
			code:    "INTERNAL_ERROR",
			message: "failed to evaluate ssh credential permissions",
		}
	}
	if !allGroups {
		if principal.Role != auth.RoleOperator {
			return "", "", "", nil, &vmHTTPFailure{
				status:  http.StatusForbidden,
				code:    "FORBIDDEN",
				message: "insufficient permissions for ssh credentials",
			}
		}
		switch cred.Scope {
		case "global":
		case "group":
			if cred.GroupName == "" || !slices.Contains(allowedGroups, cred.GroupName) {
				return "", "", "", nil, &vmHTTPFailure{
					status:  http.StatusForbidden,
					code:    "FORBIDDEN",
					message: "insufficient permissions for this ssh credential",
				}
			}
		default:
			return "", "", "", nil, &vmHTTPFailure{
				status:  http.StatusForbidden,
				code:    "FORBIDDEN",
				message: "insufficient permissions for this ssh credential",
			}
		}
	}

	if cred.AuthType != "key" {
		return "", "", "", nil, &vmHTTPFailure{
			status:  http.StatusBadRequest,
			code:    "VALIDATION_ERROR",
			message: "ssh_credential_id must reference an SSH key credential",
		}
	}
	if h.cipher == nil {
		return "", "", "", nil, &vmHTTPFailure{
			status:  http.StatusInternalServerError,
			code:    "INTERNAL_ERROR",
			message: "cipher is required to decrypt ssh credential",
		}
	}

	secretPlain, err := h.cipher.Decrypt(cred.SecretEnc)
	if err != nil {
		return "", "", "", nil, &vmHTTPFailure{
			status:  http.StatusInternalServerError,
			code:    "INTERNAL_ERROR",
			message: "failed to decrypt ssh credential",
		}
	}
	secrets = append(secrets, string(secretPlain))

	var passphrasePlain []byte
	if len(cred.PassphraseEnc) > 0 {
		passphrasePlain, err = h.cipher.Decrypt(cred.PassphraseEnc)
		if err != nil {
			return "", "", "", secrets, &vmHTTPFailure{
				status:  http.StatusInternalServerError,
				code:    "INTERNAL_ERROR",
				message: "failed to decrypt ssh credential passphrase",
			}
		}
		secrets = append(secrets, string(passphrasePlain))
	}

	derivedPub, err := extractPublicKeyFromSecret(secretPlain, passphrasePlain)
	if err != nil {
		return "", "", "", secrets, &vmHTTPFailure{
			status:  http.StatusBadRequest,
			code:    "VALIDATION_ERROR",
			message: "stored ssh credential does not contain a valid SSH key",
		}
	}
	if account == "" && strings.TrimSpace(cred.Username) != "" {
		account = strings.TrimSpace(cred.Username)
	}
	return derivedPub, account, cred.Name, secrets, nil
}

func extractPublicKeyFromSecret(secretPlain, passphrase []byte) (string, error) {
	var signer ssh.Signer
	var err error
	if len(passphrase) > 0 {
		signer, err = ssh.ParsePrivateKeyWithPassphrase(secretPlain, passphrase)
	} else {
		signer, err = ssh.ParsePrivateKey(secretPlain)
	}
	if err == nil {
		return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))), nil
	}

	pub, _, _, _, pubErr := ssh.ParseAuthorizedKey(secretPlain)
	if pubErr == nil {
		return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))), nil
	}
	return "", err
}

func (h *VMHandler) recordFailedSyncOp(
	ctx context.Context,
	r *http.Request,
	principal auth.Principal,
	vm VMRecord,
	opAction, auditAction string,
	params map[string]any,
	start time.Time,
	err error,
	secrets ...string,
) {
	if cloud.IsThrottleError(err) && h.limiter != nil {
		h.limiter.RecordThrottle(vm.AccountID)
	}
	safeErr := redactSecrets(err.Error(), secrets...)
	writeCtx, cancel := detachedWriteContext(ctx)
	defer cancel()
	now := time.Now().UTC()
	uid := principalUserIDPtr(principal)
	vmID := vm.ID
	if _, opErr := h.store.CreateVMOperation(writeCtx, VMOperationRecord{
		ID:            uuid.New(),
		AccountID:     vm.AccountID,
		RegionID:      vm.RegionID,
		VMInstanceID:  &vmID,
		Action:        opAction,
		ParamsSummary: params,
		Status:        "failed",
		ErrorMessage:  safeErr,
		InitiatedBy:   uid,
		StartedAt:     start.UTC(),
		FinishedAt:    &now,
	}); opErr != nil {
		slog.Warn("failed to record failed vm operation",
			"action", opAction,
			"vm_id", vm.ID,
			"error", opErr,
		)
	}
	h.recordAudit(ctx, principal, r, auditAction, "vm", vm.ID.String(), params, "failed", safeErr, int(time.Since(start).Milliseconds()))
}

func (h *VMHandler) recordLocalPersistFailure(
	ctx context.Context,
	r *http.Request,
	principal auth.Principal,
	vm VMRecord,
	opAction, auditAction string,
	params map[string]any,
	start time.Time,
	persistErr error,
	secrets ...string,
) {
	safeErr := redactSecrets(fmt.Sprintf("local_persist_error: %v", persistErr), secrets...)
	auditParams := maps.Clone(params)
	if auditParams == nil {
		auditParams = map[string]any{}
	}
	auditParams["local_persist_error"] = true

	writeCtx, cancel := detachedWriteContext(ctx)
	defer cancel()

	now := time.Now().UTC()
	uid := principalUserIDPtr(principal)
	vmID := vm.ID
	if _, opErr := h.store.CreateVMOperation(writeCtx, VMOperationRecord{
		ID:            uuid.New(),
		AccountID:     vm.AccountID,
		RegionID:      vm.RegionID,
		VMInstanceID:  &vmID,
		Action:        opAction,
		ParamsSummary: auditParams,
		Status:        "failed",
		ErrorMessage:  safeErr,
		InitiatedBy:   uid,
		StartedAt:     start.UTC(),
		FinishedAt:    &now,
	}); opErr != nil {
		slog.Warn("failed to record vm operation after local persistence error",
			"action", opAction,
			"vm_id", vm.ID,
			"error", opErr,
		)
	}
	h.recordAudit(ctx, principal, r, auditAction, "vm", vm.ID.String(), auditParams, "failed", safeErr, int(time.Since(start).Milliseconds()))

	if h.postOp != nil {
		if refreshErr := h.postOp.RefreshVM(writeCtx, vm.AccountID, vm.RegionID, vm.ExternalID); refreshErr != nil {
			slog.Warn("best-effort RefreshVM failed after local persistence error",
				"action", opAction,
				"vm_id", vm.ID,
				"error", refreshErr,
			)
		}
	}
}

func (h *VMHandler) finishAsyncVMFailure(
	opID, accountID uuid.UUID,
	principal auth.Principal,
	sourceIP, auditAction string,
	summary map[string]any,
	err error,
	secrets ...string,
) {
	if cloud.IsThrottleError(err) && h.limiter != nil {
		h.limiter.RecordThrottle(accountID)
	}
	safeErr := redactSecrets(err.Error(), secrets...)
	writeCtx, cancel := detachedWriteContext(context.Background())
	defer cancel()
	fin := time.Now().UTC()
	if upErr := h.store.UpdateVMOperation(writeCtx, opID, nil, "failed", safeErr, &fin); upErr != nil {
		slog.Warn("failed to mark async vm operation as failed",
			"operation_id", opID,
			"action", auditAction,
			"error", upErr,
		)
	}
	if h != nil && h.audit != nil {
		uid := principal.UserID
		recordAuditSafely(writeCtx, h.audit, audit.Entry{
			UserID:        &uid,
			Username:      principal.Username,
			Role:          string(principal.Role),
			SourceIP:      sourceIP,
			Action:        auditAction,
			TargetType:    "vm_operation",
			TargetID:      opID.String(),
			ParamsSummary: summary,
			Status:        "failed",
			ErrorMessage:  safeErr,
		})
	}
}

func (h *VMHandler) launchAsync(fn func(ctx context.Context)) {
	h.bgMu.Lock()
	bgCtx := h.bgCtx
	h.bgMu.Unlock()
	if bgCtx == nil {
		bgCtx = context.Background()
	}

	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		fn(bgCtx)
	}()
}

func (h *VMHandler) recordAudit(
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
	recordAuditSafely(ctx, h.audit, audit.Entry{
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

func (h *VMHandler) acquireCreateLock(key string) (func(), bool) {
	h.createMu.Lock()
	if h.inflightCreates == nil {
		h.inflightCreates = make(map[string]struct{})
	}
	if _, busy := h.inflightCreates[key]; busy {
		h.createMu.Unlock()
		return nil, false
	}
	h.inflightCreates[key] = struct{}{}
	h.createMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			h.createMu.Lock()
			delete(h.inflightCreates, key)
			h.createMu.Unlock()
		})
	}, true
}

var (
	exclusiveVMActions = map[string]bool{
		"create_vm": true,
		"delete_vm": true,
	}
	lifecycleVMActions = map[string]bool{
		"start_vm":       true,
		"stop_vm":        true,
		"reboot_vm":      true,
		"change_config":  true,
		"rebuild_root":   true,
		"deploy_vm":      true,
		"update_vm_name": true,
		"save_image":     true,
	}
	publicIPVMActions = map[string]bool{
		"replace_public_ip": true,
		"associate_eip":     true,
		"dissociate_eip":    true,
	}
	diskVMActions = map[string]bool{
		"attach_disk":     true,
		"detach_disk":     true,
		"resize_disk":     true,
		"create_snapshot": true,
	}
)

func isKnownVMAction(action string) bool {
	return exclusiveVMActions[action] ||
		lifecycleVMActions[action] ||
		publicIPVMActions[action] ||
		diskVMActions[action] ||
		action == "set_security_groups" ||
		action == "set_tags"
}

// vmOperationsConflict implements the fine-grained per-VM operation mutex matrix.
// Unknown actions conservatively conflict with every action.
func vmOperationsConflict(requestedAction, activeAction string) bool {
	req := strings.ToLower(strings.TrimSpace(requestedAction))
	act := strings.ToLower(strings.TrimSpace(activeAction))
	if !isKnownVMAction(req) || !isKnownVMAction(act) {
		return true
	}
	if exclusiveVMActions[req] || exclusiveVMActions[act] {
		return true
	}
	if (req == "rebuild_root" && (publicIPVMActions[act] || diskVMActions[act])) ||
		(act == "rebuild_root" && (publicIPVMActions[req] || diskVMActions[req])) {
		return true
	}
	if lifecycleVMActions[req] && lifecycleVMActions[act] {
		return true
	}
	if publicIPVMActions[req] && publicIPVMActions[act] {
		return true
	}
	if diskVMActions[req] && diskVMActions[act] {
		return true
	}
	if req == "set_security_groups" && act == "set_security_groups" {
		return true
	}
	if req == "set_tags" && act == "set_tags" {
		return true
	}
	return false
}

func (h *VMHandler) acquireVMOperationLock(ctx context.Context, vmID uuid.UUID, action string) (func(), *VMOperationRecord, error) {
	normAction := strings.ToLower(strings.TrimSpace(action))
	h.opMu.Lock()
	if h.inflightOps == nil {
		h.inflightOps = make(map[uuid.UUID]map[string]int)
	}
	for existingAction, count := range h.inflightOps[vmID] {
		if count > 0 && vmOperationsConflict(normAction, existingAction) {
			h.opMu.Unlock()
			id := vmID
			return nil, &VMOperationRecord{
				VMInstanceID: &id,
				Action:       existingAction,
				Status:       "running",
			}, nil
		}
	}
	if h.inflightOps[vmID] == nil {
		h.inflightOps[vmID] = make(map[string]int)
	}
	h.inflightOps[vmID][normAction]++
	h.opMu.Unlock()

	var once sync.Once
	release := func() {
		once.Do(func() {
			h.opMu.Lock()
			if actions := h.inflightOps[vmID]; actions != nil {
				if cur := actions[normAction]; cur <= 1 {
					delete(actions, normAction)
				} else {
					actions[normAction] = cur - 1
				}
				if len(actions) == 0 {
					delete(h.inflightOps, vmID)
				}
			}
			h.opMu.Unlock()
		})
	}

	activeOp, found, err := h.store.GetActiveVMOperation(ctx, vmID)
	if err != nil {
		release()
		return nil, nil, err
	}
	if found && vmOperationsConflict(normAction, activeOp.Action) {
		release()
		return nil, &activeOp, nil
	}
	return release, nil, nil
}

func (h *VMHandler) acquireVMOperationLockOrRespond(ctx context.Context, w http.ResponseWriter, vmID uuid.UUID, action string) (func(), bool) {
	release, conflict, err := h.acquireVMOperationLock(ctx, vmID, action)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to check active vm operation", nil)
		return nil, false
	}
	if conflict != nil {
		details := map[string]any{
			"active_operation_action": conflict.Action,
			"active_operation_status": conflict.Status,
		}
		if conflict.ID != uuid.Nil {
			details["active_operation_id"] = conflict.ID
		}
		WriteError(w, http.StatusConflict, "OPERATION_IN_PROGRESS", activeVMOperationMessage(*conflict), details)
		return nil, false
	}
	return release, true
}

func activeVMOperationMessage(op VMOperationRecord) string {
	return fmt.Sprintf("实例当前正在执行「%s」操作，请等待完成后重试", vmOperationActionLabel(op.Action))
}

func vmOperationActionLabel(action string) string {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "create_vm":
		return "创建云主机"
	case "start_vm":
		return "开机"
	case "stop_vm":
		return "关机"
	case "reboot_vm":
		return "重启"
	case "change_config":
		return "变更配置"
	case "rebuild_root":
		return "重装系统"
	case "deploy_vm":
		return "重置密码/公钥"
	case "update_vm_name":
		return "修改名称"
	case "set_tags":
		return "设置标签"
	case "save_image":
		return "制作镜像"
	case "delete_vm":
		return "销毁实例"
	case "replace_public_ip":
		return "更换公网 IP"
	case "associate_eip":
		return "绑定弹性公网 IP"
	case "dissociate_eip":
		return "解绑弹性公网 IP"
	case "set_security_groups":
		return "变更安全组"
	case "attach_disk":
		return "挂载云盘"
	case "detach_disk":
		return "卸载云盘"
	case "resize_disk":
		return "扩容云盘"
	case "create_snapshot":
		return "创建快照"
	default:
		if trimmed := strings.TrimSpace(action); trimmed != "" {
			return trimmed
		}
		return "未知操作"
	}
}

func checkVMCapability(w http.ResponseWriter, provider cloud.Provider, capName string) bool {
	supported, reason := cloud.CheckCapability(provider, capName)
	if !supported {
		WriteError(w, http.StatusBadRequest, "CAPABILITY_NOT_SUPPORTED", reason, map[string]any{
			"provider":   provider,
			"capability": capName,
		})
		return false
	}
	return true
}

func canWriteRole(role auth.Role) bool {
	return role == auth.RoleAdmin || role == auth.RoleOperator
}

func principalUserIDPtr(p auth.Principal) *uuid.UUID {
	if p.UserID == uuid.Nil {
		return nil
	}
	id := p.UserID
	return &id
}

func writeMappedCloudError(w http.ResponseWriter, err error, secrets ...string) {
	safe := redactSecrets(err.Error(), secrets...)
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		WriteError(w, http.StatusGatewayTimeout, "REQUEST_TIMEOUT", safe, nil)
	case cloud.IsThrottleError(err):
		WriteError(w, http.StatusTooManyRequests, "CLOUD_THROTTLED", safe, nil)
	case errors.Is(err, cloud.ErrCapabilityNotSupported):
		WriteError(w, http.StatusBadRequest, "CAPABILITY_NOT_SUPPORTED", safe, nil)
	case isCloudNotFoundMsg(err):
		WriteError(w, http.StatusNotFound, "VM_NOT_FOUND", safe, nil)
	default:
		WriteError(w, http.StatusBadGateway, "CLOUD_API_ERROR", safe, nil)
	}
}

func isCloudNotFoundMsg(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "not found") ||
		strings.Contains(lower, "notfound") ||
		strings.Contains(lower, "invalidinstanceid.notfound")
}

func extractAzureVMResourceGroup(vm VMRecord) string {
	if vm.Metadata != nil {
		if raw, ok := vm.Metadata["resource_group"].(string); ok {
			if rg := strings.TrimSpace(raw); rg != "" {
				return rg
			}
		}
	}
	trimmed := strings.TrimSpace(vm.ExternalID)
	if trimmed == "" || !strings.Contains(strings.ToLower(trimmed), "/resourcegroups/") {
		return ""
	}
	parts := strings.Split(trimmed, "/")
	for i := range parts {
		if strings.EqualFold(parts[i], "resourceGroups") && i+1 < len(parts) {
			return strings.TrimSpace(parts[i+1])
		}
	}
	return ""
}

func decodeDeleteVMRequest(r *http.Request) (deleteVMRequest, error) {
	var req deleteVMRequest
	if r == nil || r.Body == nil || r.Body == http.NoBody {
		return req, nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxJSONBodyBytes+1))
	if err != nil {
		return req, fmt.Errorf("read request body: %w", err)
	}
	if int64(len(raw)) > maxJSONBodyBytes {
		return req, errors.New("request body exceeds maximum size")
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return req, nil
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, fmt.Errorf("invalid JSON body: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return req, errors.New("request body must contain a single JSON object")
	}
	return req, nil
}

const (
	vmPasswordMinLen = 12
	vmPasswordMaxLen = 72
	vmPasswordErrMsg = "vm password must be 12-72 characters and include at least 3 of: uppercase letters, lowercase letters, digits, and special characters"
)

func validateVMPassword(password string) error {
	if strings.TrimSpace(password) == "" {
		return errors.New(vmPasswordErrMsg)
	}
	n := utf8.RuneCountInString(password)
	if n < vmPasswordMinLen || n > vmPasswordMaxLen {
		return errors.New(vmPasswordErrMsg)
	}
	var hasUpper, hasLower, hasDigit, hasSpecial bool
	for _, r := range password {
		switch {
		case unicode.IsControl(r):
			return errors.New(vmPasswordErrMsg)
		case r >= 'A' && r <= 'Z':
			hasUpper = true
		case r >= 'a' && r <= 'z':
			hasLower = true
		case r >= '0' && r <= '9':
			hasDigit = true
		case !unicode.IsSpace(r) && !unicode.IsLetter(r) && !unicode.IsDigit(r) && unicode.IsPrint(r):
			hasSpecial = true
		}
	}
	classes := 0
	if hasUpper {
		classes++
	}
	if hasLower {
		classes++
	}
	if hasDigit {
		classes++
	}
	if hasSpecial {
		classes++
	}
	if classes < 3 {
		return errors.New(vmPasswordErrMsg)
	}
	return nil
}

func validateTagsMap(in map[string]string) (map[string]string, error) {
	if in == nil {
		return nil, nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		trimmed := strings.TrimSpace(k)
		if trimmed == "" {
			return nil, errors.New("tag keys cannot be empty")
		}
		out[trimmed] = v
	}
	return out, nil
}

func mergeTagsMap(existing, incoming map[string]string, replace bool) map[string]string {
	if replace {
		if incoming == nil {
			return map[string]string{}
		}
		return maps.Clone(incoming)
	}
	merged := map[string]string{}
	for k, v := range existing {
		merged[k] = v
	}
	for k, v := range incoming {
		merged[k] = v
	}
	return merged
}

func dedupOrderedUUIDs(in []uuid.UUID) ([]uuid.UUID, error) {
	seen := make(map[uuid.UUID]struct{}, len(in))
	out := make([]uuid.UUID, 0, len(in))
	for _, id := range in {
		if id == uuid.Nil {
			return nil, errors.New("vm_ids cannot contain empty UUID")
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out, nil
}

func toVMView(rec VMRecord) VMView {
	priv := rec.PrivateIPs
	if priv == nil {
		priv = []string{}
	}
	pub := rec.PublicIPs
	if pub == nil {
		pub = []string{}
	}
	sgs := rec.SecurityGroupIDs
	if sgs == nil {
		sgs = []string{}
	}
	tags := rec.Tags
	if tags == nil {
		tags = map[string]string{}
	}
	return VMView{
		ID:               rec.ID,
		AccountID:        rec.AccountID,
		AccountName:      rec.AccountName,
		GroupName:        rec.GroupName,
		Provider:         rec.Provider,
		RegionID:         rec.RegionID,
		ZoneID:           rec.ZoneID,
		ExternalID:       rec.ExternalID,
		Name:             rec.Name,
		Status:           rec.Status,
		PowerState:       rec.PowerState,
		InstanceType:     rec.InstanceType,
		VCPU:             rec.VCPU,
		MemoryMB:         rec.MemoryMB,
		OSType:           rec.OSType,
		OSName:           rec.OSName,
		ImageID:          rec.ImageID,
		VpcExternalID:    rec.VpcExternalID,
		SubnetExternalID: rec.SubnetExternalID,
		PrivateIPs:       priv,
		PublicIPs:        pub,
		EipExternalID:    rec.EipExternalID,
		SecurityGroupIDs: sgs,
		BillingType:      rec.BillingType,
		Tags:             tags,
		Metadata:         rec.Metadata,
		LaunchedAt:       rec.LaunchedAt,
		SyncedAt:         rec.SyncedAt,
	}
}

func toVMOperationView(op VMOperationRecord) VMOperationView {
	params := op.ParamsSummary
	if params == nil {
		params = map[string]any{}
	}
	vmName := op.VMName
	if vmName == "" {
		if raw, ok := params["name"].(string); ok && strings.TrimSpace(raw) != "" {
			vmName = strings.TrimSpace(raw)
		}
	}
	return VMOperationView{
		ID:            op.ID,
		AccountID:     op.AccountID,
		RegionID:      op.RegionID,
		VMInstanceID:  op.VMInstanceID,
		VMName:        vmName,
		VMExternalID:  op.VMExternalID,
		Action:        op.Action,
		ParamsSummary: params,
		Status:        op.Status,
		ErrorMessage:  op.ErrorMessage,
		InitiatedBy:   op.InitiatedBy,
		Username:      op.Username,
		StartedAt:     op.StartedAt,
		FinishedAt:    op.FinishedAt,
	}
}
