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
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/oswald/cloudex/internal/audit"
	"github.com/oswald/cloudex/internal/auth"
	"github.com/oswald/cloudex/internal/cloud"
	"github.com/oswald/cloudex/internal/crypto"
	"github.com/oswald/cloudex/internal/syncer"
)

const (
	defaultSyncIntervalMinutes = 5
	maxRegionProbeConcurrency  = 3
)

// SyncEngine abstracts the synchronization operations consumed by AccountHandler.
type SyncEngine interface {
	TriggerAccountSync(ctx context.Context, accountID uuid.UUID, source string) (uuid.UUID, error)
	TriggerRegionSync(ctx context.Context, accountID uuid.UUID, regionID string, source string) (uuid.UUID, error)
	CancelTask(taskID uuid.UUID) bool
}

// AccountHandler exposes cloud account, region probing, sync task tree, and dashboard summary APIs.
type AccountHandler struct {
	store             AccountStore
	cipher            *crypto.Cipher
	factory           cloud.AdapterFactory
	syncEngine        SyncEngine
	limiter           *syncer.AccountLimiter
	authorizer        *auth.Authorizer
	audit             audit.Recorder
	discoverAzureSubs func(ctx context.Context, cfg cloud.AzureRestConfig) ([]cloud.AzureSubscriptionInfo, error)
	listAzureVMCounts func(ctx context.Context, cfg cloud.AzureRestConfig) (map[string]int, error)
}

// NewAccountHandler constructs an AccountHandler.
func NewAccountHandler(
	store AccountStore,
	cipher *crypto.Cipher,
	factory cloud.AdapterFactory,
	syncEngine SyncEngine,
	authorizer *auth.Authorizer,
	recorder audit.Recorder,
) *AccountHandler {
	var limiter *syncer.AccountLimiter
	if lp, ok := syncEngine.(interface{ Limiter() *syncer.AccountLimiter }); ok {
		limiter = lp.Limiter()
	}
	return &AccountHandler{
		store:             store,
		cipher:            cipher,
		factory:           factory,
		syncEngine:        syncEngine,
		limiter:           limiter,
		authorizer:        authorizer,
		audit:             recorder,
		discoverAzureSubs: cloud.DiscoverAzureSubscriptions,
		listAzureVMCounts: cloud.ListAzureSubscriptionVMCountsByRegionREST,
	}
}

// AccountView is the sanitized API representation of a cloud account; it never includes encrypted or plaintext secrets.
type AccountView struct {
	ID                  uuid.UUID           `json:"id"`
	Name                string              `json:"name"`
	Provider            cloud.Provider      `json:"provider"`
	CloudEnv            string              `json:"cloud_env"`
	CredentialHint      string              `json:"credential_hint"`
	ProxyURL            string              `json:"proxy_url"`
	GroupName           string              `json:"group_name"`
	SyncIntervalMinutes int                 `json:"sync_interval_minutes"`
	HealthStatus        string              `json:"health_status"`
	LastSyncAt          *time.Time          `json:"last_sync_at,omitempty"`
	LastError           string              `json:"last_error"`
	BackoffUntil        *time.Time          `json:"backoff_until,omitempty"`
	RegionCount         int                 `json:"region_count"`
	EnabledRegionCount  int                 `json:"enabled_region_count"`
	Regions             []AccountRegionView `json:"regions,omitempty"`
	CreatedAt           time.Time           `json:"created_at"`
	UpdatedAt           time.Time           `json:"updated_at"`
}

// AccountRegionView represents a cloud account region row for API responses.
type AccountRegionView struct {
	ID         uuid.UUID  `json:"id"`
	AccountID  uuid.UUID  `json:"account_id"`
	RegionID   string     `json:"region_id"`
	RegionName string     `json:"region_name"`
	Enabled    bool       `json:"enabled"`
	LastSyncAt *time.Time `json:"last_sync_at,omitempty"`
	VMCount    int        `json:"vm_count"`
}

// ProbeRegionItem reports per-region VM discovery and recommendation during active-region probing.
type ProbeRegionItem struct {
	RegionID    string `json:"region_id"`
	RegionName  string `json:"region_name"`
	Enabled     bool   `json:"enabled"`
	VMCount     int    `json:"vm_count"`
	Recommended bool   `json:"recommended"`
	Error       string `json:"error,omitempty"`
}

// ProbeRegionsResult summarizes a bounded concurrent region probe run.
type ProbeRegionsResult struct {
	AccountID            uuid.UUID         `json:"account_id"`
	ProbedCount          int               `json:"probed_count"`
	RecommendedRegionIDs []string          `json:"recommended_region_ids"`
	Regions              []ProbeRegionItem `json:"regions"`
}

// SyncTaskNode represents a root or child node in the 2-level Account -> Region sync task tree.
type SyncTaskNode struct {
	ID            uuid.UUID        `json:"id"`
	ParentID      *uuid.UUID       `json:"parent_id,omitempty"`
	AccountID     uuid.UUID        `json:"account_id"`
	AccountName   string           `json:"account_name,omitempty"`
	Provider      cloud.Provider   `json:"provider,omitempty"`
	RegionID      string           `json:"region_id"`
	TriggerSource string           `json:"trigger_source"`
	Status        string           `json:"status"`
	Stats         syncer.SyncStats `json:"stats"`
	ErrorMessage  string           `json:"error_message"`
	StartedAt     time.Time        `json:"started_at"`
	FinishedAt    *time.Time       `json:"finished_at,omitempty"`
	Children      []SyncTaskNode   `json:"children"`
}

// DashboardVMStats holds aggregated active VM counts across running/stopped/other states.
type DashboardVMStats struct {
	Total   int `json:"total"`
	Running int `json:"running"`
	Stopped int `json:"stopped"`
	Other   int `json:"other"`
}

// ProviderDistribution holds VM counts for a single cloud provider.
type ProviderDistribution struct {
	Provider cloud.Provider `json:"provider"`
	Total    int            `json:"total"`
	Running  int            `json:"running"`
	Stopped  int            `json:"stopped"`
}

// RegionDistribution holds VM counts for a single (provider, region) bucket.
type RegionDistribution struct {
	Provider cloud.Provider `json:"provider"`
	RegionID string         `json:"region_id"`
	Total    int            `json:"total"`
	Running  int            `json:"running"`
	Stopped  int            `json:"stopped"`
}

// DashboardAccountHealth holds sanitized sync health status for an authorized cloud account.
type DashboardAccountHealth struct {
	ID                  uuid.UUID      `json:"id"`
	Name                string         `json:"name"`
	Provider            cloud.Provider `json:"provider"`
	CloudEnv            string         `json:"cloud_env"`
	GroupName           string         `json:"group_name"`
	HealthStatus        string         `json:"health_status"`
	LastSyncAt          *time.Time     `json:"last_sync_at,omitempty"`
	LastError           string         `json:"last_error"`
	BackoffUntil        *time.Time     `json:"backoff_until,omitempty"`
	SyncIntervalMinutes int            `json:"sync_interval_minutes"`
	EnabledRegionCount  int            `json:"enabled_region_count"`
	LastSyncDurationMS  *int64         `json:"last_sync_duration_ms,omitempty"`
}

// DashboardVMOperation describes a recent VM write operation in the dashboard activity feed.
type DashboardVMOperation struct {
	ID           uuid.UUID  `json:"id"`
	AccountID    uuid.UUID  `json:"account_id"`
	RegionID     string     `json:"region_id"`
	VMInstanceID *uuid.UUID `json:"vm_instance_id,omitempty"`
	VMName       string     `json:"vm_name,omitempty"`
	VMExternalID string     `json:"vm_external_id,omitempty"`
	Action       string     `json:"action"`
	Status       string     `json:"status"`
	ErrorMessage string     `json:"error_message,omitempty"`
	InitiatedBy  *uuid.UUID `json:"initiated_by,omitempty"`
	Username     string     `json:"username,omitempty"`
	StartedAt    time.Time  `json:"started_at"`
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
}

// DashboardAuditItem describes a recent audit log entry in the dashboard feed.
type DashboardAuditItem struct {
	ID           uuid.UUID  `json:"id"`
	UserID       *uuid.UUID `json:"user_id,omitempty"`
	Username     string     `json:"username"`
	Role         string     `json:"role"`
	Action       string     `json:"action"`
	TargetType   string     `json:"target_type"`
	TargetID     string     `json:"target_id"`
	Status       string     `json:"status"`
	ErrorMessage string     `json:"error_message,omitempty"`
	DurationMS   int        `json:"duration_ms"`
	CreatedAt    time.Time  `json:"created_at"`
}

// DashboardAttentionItem highlights operational issues requiring admin/operator attention.
type DashboardAttentionItem struct {
	ItemKey   string    `json:"item_key,omitempty"`
	Kind      string    `json:"kind"`
	Severity  string    `json:"severity"`
	Title     string    `json:"title"`
	Detail    string    `json:"detail,omitempty"`
	AccountID uuid.UUID `json:"account_id,omitempty"`
}

// DashboardSummary aggregates RBAC-filtered overview stats for GET /api/v1/dashboard/summary.
type DashboardSummary struct {
	VMStats          DashboardVMStats         `json:"vm_stats"`
	ByProvider       []ProviderDistribution   `json:"by_provider"`
	ByRegion         []RegionDistribution     `json:"by_region"`
	Accounts         []DashboardAccountHealth `json:"accounts"`
	RecentOperations []DashboardVMOperation   `json:"recent_operations"`
	RecentAudits     []DashboardAuditItem     `json:"recent_audits"`
	AttentionItems   []DashboardAttentionItem `json:"attention_items"`
}

func newEmptyDashboardSummary() DashboardSummary {
	return DashboardSummary{
		ByProvider: []ProviderDistribution{
			{Provider: cloud.ProviderAWS},
			{Provider: cloud.ProviderAzure},
			{Provider: cloud.ProviderGoogle},
		},
		ByRegion:         []RegionDistribution{},
		Accounts:         []DashboardAccountHealth{},
		RecentOperations: []DashboardVMOperation{},
		RecentAudits:     []DashboardAuditItem{},
		AttentionItems:   []DashboardAttentionItem{},
	}
}

type accountCredentialsInput struct {
	// AWS
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
	AccountID       string `json:"account_id"`
	AssumeRoleName  string `json:"assume_role_name"`
	// Azure
	TenantID       string `json:"tenant_id"`
	SubscriptionID string `json:"subscription_id"`
	ClientID       string `json:"client_id"`
	ClientSecret   string `json:"client_secret"`
	// GCP
	ProjectID          string          `json:"project_id"`
	ClientEmail        string          `json:"client_email"`
	PrivateKeyID       string          `json:"private_key_id"`
	PrivateKey         string          `json:"private_key"`
	ServiceAccountJSON json.RawMessage `json:"service_account_json"`
}

type createAccountRequest struct {
	Name                string                   `json:"name"`
	Provider            string                   `json:"provider"`
	CloudEnv            string                   `json:"cloud_env"`
	ProxyURL            string                   `json:"proxy_url"`
	GroupName           string                   `json:"group_name"`
	SyncIntervalMinutes *int                     `json:"sync_interval_minutes"`
	EnabledRegions      []string                 `json:"enabled_regions"`
	Credentials         *accountCredentialsInput `json:"credentials"`

	// Optional flat credential fields for callers not nesting under credentials.
	AccessKeyID        string          `json:"access_key_id"`
	SecretAccessKey    string          `json:"secret_access_key"`
	AccountID          string          `json:"account_id"`
	AssumeRoleName     string          `json:"assume_role_name"`
	TenantID           string          `json:"tenant_id"`
	SubscriptionID     string          `json:"subscription_id"`
	ClientID           string          `json:"client_id"`
	ClientSecret       string          `json:"client_secret"`
	ProjectID          string          `json:"project_id"`
	ClientEmail        string          `json:"client_email"`
	PrivateKeyID       string          `json:"private_key_id"`
	PrivateKey         string          `json:"private_key"`
	ServiceAccountJSON json.RawMessage `json:"service_account_json"`
}

type testConnectionRequest struct {
	Name        string                   `json:"name"`
	Provider    string                   `json:"provider"`
	CloudEnv    string                   `json:"cloud_env"`
	ProxyURL    string                   `json:"proxy_url"`
	Credentials *accountCredentialsInput `json:"credentials"`

	AccessKeyID        string          `json:"access_key_id"`
	SecretAccessKey    string          `json:"secret_access_key"`
	AccountID          string          `json:"account_id"`
	AssumeRoleName     string          `json:"assume_role_name"`
	TenantID           string          `json:"tenant_id"`
	SubscriptionID     string          `json:"subscription_id"`
	ClientID           string          `json:"client_id"`
	ClientSecret       string          `json:"client_secret"`
	ProjectID          string          `json:"project_id"`
	ClientEmail        string          `json:"client_email"`
	PrivateKeyID       string          `json:"private_key_id"`
	PrivateKey         string          `json:"private_key"`
	ServiceAccountJSON json.RawMessage `json:"service_account_json"`
}

type updateAccountRequest struct {
	Name                *string                  `json:"name"`
	CloudEnv            *string                  `json:"cloud_env"`
	ProxyURL            *string                  `json:"proxy_url"`
	GroupName           *string                  `json:"group_name"`
	SyncIntervalMinutes *int                     `json:"sync_interval_minutes"`
	Credentials         *accountCredentialsInput `json:"credentials"`
}

type updateRegionsRequest struct {
	EnabledRegionIDs []string              `json:"enabled_region_ids"`
	Regions          []regionEnabledUpdate `json:"regions"`
}

type regionEnabledUpdate struct {
	RegionID string `json:"region_id"`
	Enabled  bool   `json:"enabled"`
}

type probeRegionsRequest struct {
	AutoEnable bool `json:"auto_enable"`
}

type triggerSyncRequest struct {
	RegionID string `json:"region_id"`
}

// List handles GET /api/v1/accounts, scoped by Authorizer.AllowedAccountIDs.
func (h *AccountHandler) List(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "account service unavailable", nil)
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

	accounts, err := h.store.ListAccounts(r.Context(), AccountListFilter{
		AllAccounts: allAccounts,
		AccountIDs:  allowedIDs,
	})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list cloud accounts", nil)
		return
	}

	views := make([]AccountView, 0, len(accounts))
	for _, acc := range accounts {
		views = append(views, toAccountView(acc, nil))
	}
	WriteJSON(w, http.StatusOK, views)
}

// Get handles GET /api/v1/accounts/{id}, scoped by Authorizer.CanAccessAccount.
func (h *AccountHandler) Get(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "account service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	accountID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid account id", nil)
		return
	}

	allowed, err := h.authorizer.CanAccessAccount(r.Context(), principal, accountID, false)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to evaluate permissions", nil)
		return
	}
	if !allowed {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for this account", nil)
		return
	}

	acc, found, err := h.store.GetAccount(r.Context(), accountID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load cloud account", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "ACCOUNT_NOT_FOUND", "cloud account not found", nil)
		return
	}

	regions, err := h.store.ListAccountRegions(r.Context(), accountID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load account regions", nil)
		return
	}

	WriteJSON(w, http.StatusOK, toAccountView(acc, regions))
}

// TestConnection handles POST /api/v1/accounts/test-connection (Admin only).
func (h *AccountHandler) TestConnection(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.factory == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "account service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}

	var req testConnectionRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	creds := mergeCredentialInputs(req.Credentials, accountCredentialsInput{
		AccessKeyID:        req.AccessKeyID,
		SecretAccessKey:    req.SecretAccessKey,
		AccountID:          req.AccountID,
		AssumeRoleName:     req.AssumeRoleName,
		TenantID:           req.TenantID,
		SubscriptionID:     req.SubscriptionID,
		ClientID:           req.ClientID,
		ClientSecret:       req.ClientSecret,
		ProjectID:          req.ProjectID,
		ClientEmail:        req.ClientEmail,
		PrivateKeyID:       req.PrivateKeyID,
		PrivateKey:         req.PrivateKey,
		ServiceAccountJSON: req.ServiceAccountJSON,
	})

	spec, secrets, err := buildValidatedAccountSpec(req.Name, req.Provider, req.CloudEnv, req.ProxyURL, creds)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", redactSecrets(err.Error(), secrets...), nil)
		return
	}

	regions, err := h.verifyAndListRegions(r.Context(), spec)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "CLOUD_AUTH_FAILED", redactSecrets(err.Error(), secrets...), nil)
		return
	}

	hint := computeCredentialHint(spec)
	h.recordAudit(r.Context(), principal, r, "account.test_connection", "cloud_account", "", map[string]any{
		"provider":        spec.Provider,
		"cloud_env":       spec.CloudEnv,
		"credential_hint": hint,
		"region_count":    len(regions),
	}, "succeeded", "", 0)

	WriteJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"provider":        spec.Provider,
		"cloud_env":       spec.CloudEnv,
		"credential_hint": hint,
		"regions":         regions,
	})
}

type discoverAzureSubscriptionsRequest struct {
	CloudEnv     string                   `json:"cloud_env"`
	ProxyURL     string                   `json:"proxy_url"`
	Credentials  *accountCredentialsInput `json:"credentials"`
	TenantID     string                   `json:"tenant_id"`
	ClientID     string                   `json:"client_id"`
	ClientSecret string                   `json:"client_secret"`
}

// DiscoverAzureSubscriptions handles POST /api/v1/accounts/discover-azure-subscriptions (Admin only).
func (h *AccountHandler) DiscoverAzureSubscriptions(w http.ResponseWriter, r *http.Request) {
	if h == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "account service unavailable", nil)
		return
	}
	if _, ok := auth.PrincipalFromContext(r.Context()); !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}

	var req discoverAzureSubscriptionsRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	creds := mergeCredentialInputs(req.Credentials, accountCredentialsInput{
		TenantID:     req.TenantID,
		ClientID:     req.ClientID,
		ClientSecret: req.ClientSecret,
	})

	tenantID := strings.TrimSpace(creds.TenantID)
	clientID := strings.TrimSpace(creds.ClientID)
	clientSecret := strings.TrimSpace(creds.ClientSecret)
	proxyURL := strings.TrimSpace(req.ProxyURL)
	cloudEnv := normalizeCloudEnv(cloud.ProviderAzure, req.CloudEnv)

	secrets := []string{}
	if clientSecret != "" {
		secrets = append(secrets, clientSecret)
	}
	if proxyURL != "" {
		if u, err := url.Parse(proxyURL); err == nil && u.User != nil {
			if pwd, ok := u.User.Password(); ok && pwd != "" {
				secrets = append(secrets, pwd)
			}
		}
	}

	if tenantID == "" || clientID == "" || clientSecret == "" {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "tenant_id, client_id, and client_secret are required", nil)
		return
	}
	if _, _, err := cloud.AzureEndpointsForEnv(cloudEnv); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	discoverFn := h.discoverAzureSubs
	if discoverFn == nil {
		discoverFn = cloud.DiscoverAzureSubscriptions
	}
	subs, err := discoverFn(r.Context(), cloud.AzureRestConfig{
		CloudEnv:     cloudEnv,
		TenantID:     tenantID,
		ClientID:     clientID,
		ClientSecret: clientSecret,
		ProxyURL:     proxyURL,
	})
	if err != nil {
		WriteError(w, http.StatusBadRequest, "CLOUD_AUTH_FAILED", redactSecrets(err.Error(), secrets...), nil)
		return
	}
	if subs == nil {
		subs = []cloud.AzureSubscriptionInfo{}
	}
	WriteJSON(w, http.StatusOK, map[string]any{
		"cloud_env":     cloudEnv,
		"subscriptions": subs,
	})
}

// Create handles POST /api/v1/accounts (Admin only).
func (h *AccountHandler) Create(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil || h.cipher == nil || h.factory == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "account service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}

	var req createAccountRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "account name is required", nil)
		return
	}

	syncInterval := defaultSyncIntervalMinutes
	if req.SyncIntervalMinutes != nil {
		if *req.SyncIntervalMinutes < 0 {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "sync_interval_minutes cannot be negative", nil)
			return
		}
		syncInterval = *req.SyncIntervalMinutes
	}

	creds := mergeCredentialInputs(req.Credentials, accountCredentialsInput{
		AccessKeyID:        req.AccessKeyID,
		SecretAccessKey:    req.SecretAccessKey,
		AccountID:          req.AccountID,
		AssumeRoleName:     req.AssumeRoleName,
		TenantID:           req.TenantID,
		SubscriptionID:     req.SubscriptionID,
		ClientID:           req.ClientID,
		ClientSecret:       req.ClientSecret,
		ProjectID:          req.ProjectID,
		ClientEmail:        req.ClientEmail,
		PrivateKeyID:       req.PrivateKeyID,
		PrivateKey:         req.PrivateKey,
		ServiceAccountJSON: req.ServiceAccountJSON,
	})

	spec, secrets, err := buildValidatedAccountSpec(name, req.Provider, req.CloudEnv, req.ProxyURL, creds)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", redactSecrets(err.Error(), secrets...), nil)
		return
	}

	accountID := uuid.New()
	spec.ID = accountID.String()

	regions, err := h.verifyAndListRegions(r.Context(), spec)
	if err != nil {
		safeErr := redactSecrets(err.Error(), secrets...)
		h.recordAudit(r.Context(), principal, r, "account.create", "cloud_account", "", map[string]any{
			"name":            name,
			"provider":        spec.Provider,
			"cloud_env":       spec.CloudEnv,
			"group_name":      strings.TrimSpace(req.GroupName),
			"credential_hint": computeCredentialHint(spec),
		}, "failed", safeErr, int(time.Since(start).Milliseconds()))
		WriteError(w, http.StatusBadRequest, "CLOUD_AUTH_FAILED", safeErr, nil)
		return
	}

	enc, err := encryptAccountSpec(h.cipher, spec)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to encrypt account credentials", nil)
		return
	}

	hint := computeCredentialHint(spec)
	enabledIDs := normalizeRegionIDList(req.EnabledRegions)
	if len(enabledIDs) > 0 {
		known := make(map[string]bool, len(regions))
		for _, reg := range regions {
			known[reg.ID] = true
		}
		for _, rid := range enabledIDs {
			if !known[rid] {
				WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", fmt.Sprintf("unknown region_id %q", rid), nil)
				return
			}
		}
	}

	accRec := AccountRecord{
		ID:                  accountID,
		Name:                name,
		Provider:            spec.Provider,
		CloudEnv:            spec.CloudEnv,
		CredentialsEnc:      enc,
		CredentialHint:      hint,
		ProxyURL:            spec.ProxyURL,
		GroupName:           strings.TrimSpace(req.GroupName),
		SyncIntervalMinutes: syncInterval,
		HealthStatus:        "unknown",
	}

	created, regRows, err := h.store.CreateAccountWithRegions(r.Context(), accRec, regions, enabledIDs)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to create cloud account", nil)
		return
	}

	h.recordAudit(r.Context(), principal, r, "account.create", "cloud_account", created.ID.String(), map[string]any{
		"name":                  created.Name,
		"provider":              created.Provider,
		"cloud_env":             created.CloudEnv,
		"group_name":            created.GroupName,
		"sync_interval_minutes": created.SyncIntervalMinutes,
		"credential_hint":       created.CredentialHint,
		"has_proxy":             created.ProxyURL != "",
		"region_count":          len(regRows),
		"enabled_regions":       enabledIDs,
	}, "succeeded", "", int(time.Since(start).Milliseconds()))

	WriteJSON(w, http.StatusCreated, toAccountView(created, regRows))
}

// Update handles PATCH /api/v1/accounts/{id} (Admin only).
func (h *AccountHandler) Update(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil || h.cipher == nil || h.factory == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "account service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	accountID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid account id", nil)
		return
	}

	var req updateAccountRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	existing, found, err := h.store.GetAccount(r.Context(), accountID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load cloud account", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "ACCOUNT_NOT_FOUND", "cloud account not found", nil)
		return
	}

	updated := existing
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "account name cannot be empty", nil)
			return
		}
		updated.Name = name
	}
	if req.GroupName != nil {
		updated.GroupName = strings.TrimSpace(*req.GroupName)
	}
	if req.SyncIntervalMinutes != nil {
		if *req.SyncIntervalMinutes < 0 {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "sync_interval_minutes cannot be negative", nil)
			return
		}
		updated.SyncIntervalMinutes = *req.SyncIntervalMinutes
	}

	cloudEnvChanged := req.CloudEnv != nil && strings.TrimSpace(*req.CloudEnv) != existing.CloudEnv
	proxyChanged := req.ProxyURL != nil && strings.TrimSpace(*req.ProxyURL) != existing.ProxyURL
	if req.CloudEnv != nil {
		updated.CloudEnv = strings.TrimSpace(*req.CloudEnv)
	}
	if req.ProxyURL != nil {
		updated.ProxyURL = strings.TrimSpace(*req.ProxyURL)
	}

	var discoveredRegions []cloud.CloudRegion
	credsOrTransportChanged := req.Credentials != nil || cloudEnvChanged || proxyChanged
	if credsOrTransportChanged {
		var spec cloud.AccountSpec
		var secrets []string
		if req.Credentials != nil {
			spec, secrets, err = buildValidatedAccountSpec(updated.Name, string(existing.Provider), updated.CloudEnv, updated.ProxyURL, *req.Credentials)
			if err != nil {
				WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", redactSecrets(err.Error(), secrets...), nil)
				return
			}
			spec.ID = existing.ID.String()
		} else {
			spec, err = decryptAccountSpec(h.cipher, existing)
			if err != nil {
				WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to decrypt stored account credentials", nil)
				return
			}
			spec.Name = updated.Name
			spec.CloudEnv = normalizeCloudEnv(existing.Provider, updated.CloudEnv)
			spec.ProxyURL = updated.ProxyURL
			secrets = collectSecretsFromSpec(spec)
			if _, cfgErr := cloud.BuildProviderConfig(spec); cfgErr != nil {
				WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", redactSecrets(cfgErr.Error(), secrets...), nil)
				return
			}
		}

		discoveredRegions, err = h.verifyAndListRegions(r.Context(), spec)
		if err != nil {
			safeErr := redactSecrets(err.Error(), secrets...)
			h.recordAudit(r.Context(), principal, r, "account.update", "cloud_account", existing.ID.String(), map[string]any{
				"name":            updated.Name,
				"provider":        updated.Provider,
				"cloud_env":       spec.CloudEnv,
				"group_name":      updated.GroupName,
				"credential_hint": computeCredentialHint(spec),
			}, "failed", safeErr, int(time.Since(start).Milliseconds()))
			WriteError(w, http.StatusBadRequest, "CLOUD_AUTH_FAILED", safeErr, nil)
			return
		}

		enc, err := encryptAccountSpec(h.cipher, spec)
		if err != nil {
			WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to encrypt account credentials", nil)
			return
		}
		updated.CloudEnv = spec.CloudEnv
		updated.CredentialsEnc = enc
		updated.CredentialHint = computeCredentialHint(spec)
		updated.LastError = ""
		updated.BackoffUntil = nil
		if updated.HealthStatus == "error" || updated.HealthStatus == "throttled" {
			updated.HealthStatus = "unknown"
		}
	}

	saved, err := h.store.UpdateAccount(r.Context(), updated, discoveredRegions)
	if err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			WriteError(w, http.StatusNotFound, "ACCOUNT_NOT_FOUND", "cloud account not found", nil)
			return
		}
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to update cloud account", nil)
		return
	}
	if credsOrTransportChanged && h.limiter != nil {
		h.limiter.ResetBackoff(saved.ID)
	}

	h.recordAudit(r.Context(), principal, r, "account.update", "cloud_account", saved.ID.String(), map[string]any{
		"name":                  saved.Name,
		"provider":              saved.Provider,
		"cloud_env":             saved.CloudEnv,
		"group_name":            saved.GroupName,
		"sync_interval_minutes": saved.SyncIntervalMinutes,
		"credential_hint":       saved.CredentialHint,
		"credentials_updated":   req.Credentials != nil,
		"has_proxy":             saved.ProxyURL != "",
	}, "succeeded", "", int(time.Since(start).Milliseconds()))

	WriteJSON(w, http.StatusOK, toAccountView(saved, nil))
}

// Delete handles DELETE /api/v1/accounts/{id} (Admin only).
func (h *AccountHandler) Delete(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "account service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	accountID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid account id", nil)
		return
	}

	existing, found, err := h.store.GetAccount(r.Context(), accountID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load cloud account", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "ACCOUNT_NOT_FOUND", "cloud account not found", nil)
		return
	}

	deleted, err := h.store.DeleteAccount(r.Context(), accountID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to delete cloud account", nil)
		return
	}
	if !deleted {
		WriteError(w, http.StatusNotFound, "ACCOUNT_NOT_FOUND", "cloud account not found", nil)
		return
	}

	h.recordAudit(r.Context(), principal, r, "account.delete", "cloud_account", accountID.String(), map[string]any{
		"name":     existing.Name,
		"provider": existing.Provider,
	}, "succeeded", "", int(time.Since(start).Milliseconds()))

	WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": accountID})
}

// ListRegions handles GET /api/v1/accounts/{id}/regions (Admin / authorized Operator / authorized Viewer).
func (h *AccountHandler) ListRegions(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "account service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	accountID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid account id", nil)
		return
	}

	allowed, err := h.authorizer.CanAccessAccount(r.Context(), principal, accountID, false)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to evaluate permissions", nil)
		return
	}
	if !allowed {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for this account", nil)
		return
	}

	_, found, err := h.store.GetAccount(r.Context(), accountID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load cloud account", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "ACCOUNT_NOT_FOUND", "cloud account not found", nil)
		return
	}

	regs, err := h.store.ListAccountRegions(r.Context(), accountID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load account regions", nil)
		return
	}

	WriteJSON(w, http.StatusOK, toAccountRegionViews(regs))
}

// UpdateRegions handles PUT /api/v1/accounts/{id}/regions (Admin only).
func (h *AccountHandler) UpdateRegions(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "account service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	accountID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid account id", nil)
		return
	}

	var req updateRegionsRequest
	if err := DecodeStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	if (req.EnabledRegionIDs == nil && req.Regions == nil) || (req.EnabledRegionIDs != nil && req.Regions != nil) {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "specify either enabled_region_ids or regions", nil)
		return
	}

	_, found, err := h.store.GetAccount(r.Context(), accountID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load cloud account", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "ACCOUNT_NOT_FOUND", "cloud account not found", nil)
		return
	}

	existingRegs, err := h.store.ListAccountRegions(r.Context(), accountID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load account regions", nil)
		return
	}
	known := make(map[string]bool, len(existingRegs))
	for _, reg := range existingRegs {
		known[reg.RegionID] = true
	}

	var updatedRegs []syncer.AccountRegion
	if req.EnabledRegionIDs != nil {
		enabledIDs := normalizeRegionIDList(req.EnabledRegionIDs)
		for _, rid := range enabledIDs {
			if !known[rid] {
				WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", fmt.Sprintf("unknown region_id %q", rid), nil)
				return
			}
		}
		updatedRegs, err = h.store.SetEnabledRegions(r.Context(), accountID, enabledIDs)
	} else {
		updates := make(map[string]bool, len(req.Regions))
		for _, item := range req.Regions {
			rid := strings.TrimSpace(item.RegionID)
			if rid == "" || !known[rid] {
				WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", fmt.Sprintf("unknown region_id %q", item.RegionID), nil)
				return
			}
			updates[rid] = item.Enabled
		}
		updatedRegs, err = h.store.UpdateRegionsEnabled(r.Context(), accountID, updates)
	}
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to update account regions", nil)
		return
	}

	var enabledSummary []string
	for _, reg := range updatedRegs {
		if reg.Enabled {
			enabledSummary = append(enabledSummary, reg.RegionID)
		}
	}
	h.recordAudit(r.Context(), principal, r, "account.regions.update", "cloud_account", accountID.String(), map[string]any{
		"enabled_region_ids": enabledSummary,
		"enabled_count":      len(enabledSummary),
	}, "succeeded", "", int(time.Since(start).Milliseconds()))

	WriteJSON(w, http.StatusOK, toAccountRegionViews(updatedRegs))
}

// ProbeActiveRegions handles POST /api/v1/accounts/{id}/probe-active-regions (Admin only).
// It probes regions concurrently with a hard semaphore cap of 3 while honoring request ctx.
func (h *AccountHandler) ProbeActiveRegions(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil || h.cipher == nil || h.factory == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "account service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	accountID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid account id", nil)
		return
	}

	var req probeRegionsRequest
	if err := decodeOptionalStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}

	acc, found, err := h.store.GetAccount(r.Context(), accountID)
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
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to decrypt account credentials", nil)
		return
	}
	secrets := collectSecretsFromSpec(spec)

	regions, err := h.store.ListAccountRegions(r.Context(), accountID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load account regions", nil)
		return
	}

	var (
		useAzureFastProbe bool
		azureRestCfg      cloud.AzureRestConfig
	)
	if acc.Provider == cloud.ProviderAzure {
		if cfg, cfgErr := buildAzureRestConfigFromSpec(spec); cfgErr == nil {
			useAzureFastProbe = true
			azureRestCfg = cfg
		}
	}

	var adapter cloud.ProviderAdapter
	if !useAzureFastProbe || len(regions) == 0 {
		adapter, err = h.factory.Open(r.Context(), spec)
		if err != nil {
			WriteError(w, http.StatusBadRequest, "CLOUD_AUTH_FAILED", redactSecrets(err.Error(), secrets...), nil)
			return
		}
	}
	if len(regions) == 0 {
		discovered, err := adapter.VerifyAndListRegions(r.Context())
		if err != nil {
			WriteError(w, http.StatusBadRequest, "CLOUD_AUTH_FAILED", redactSecrets(err.Error(), secrets...), nil)
			return
		}
		for _, dr := range discovered {
			regions = append(regions, syncer.AccountRegion{
				AccountID:  accountID,
				RegionID:   dr.ID,
				RegionName: dr.Name,
			})
		}
	}

	results := make([]ProbeRegionItem, len(regions))
	if useAzureFastProbe {
		if h.limiter != nil {
			if waitErr := h.limiter.Wait(r.Context(), accountID); waitErr != nil {
				if r.Context().Err() != nil || errors.Is(waitErr, context.Canceled) || errors.Is(waitErr, context.DeadlineExceeded) {
					WriteError(w, http.StatusRequestTimeout, "REQUEST_CANCELED", "region probe canceled or timed out", nil)
					return
				}
				WriteError(w, http.StatusBadGateway, "CLOUD_API_ERROR", redactSecrets(waitErr.Error(), secrets...), nil)
				return
			}
		}
		if r.Context().Err() != nil {
			WriteError(w, http.StatusRequestTimeout, "REQUEST_CANCELED", "region probe canceled or timed out", nil)
			return
		}
		listCountsFn := h.listAzureVMCounts
		if listCountsFn == nil {
			listCountsFn = cloud.ListAzureSubscriptionVMCountsByRegionREST
		}
		countsByRegion, err := listCountsFn(r.Context(), azureRestCfg)
		if err != nil {
			if r.Context().Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				WriteError(w, http.StatusRequestTimeout, "REQUEST_CANCELED", "region probe canceled or timed out", nil)
				return
			}
			if cloud.IsThrottleError(err) {
				if h.limiter != nil {
					h.limiter.RecordThrottle(accountID)
				}
				WriteError(w, http.StatusTooManyRequests, "CLOUD_THROTTLED", redactSecrets(err.Error(), secrets...), nil)
				return
			}
			WriteError(w, http.StatusBadGateway, "CLOUD_API_ERROR", redactSecrets(err.Error(), secrets...), nil)
			return
		}
		if h.limiter != nil {
			h.limiter.ResetBackoff(accountID)
		}
		for i, reg := range regions {
			vmCount := countsByRegion[cloud.NormalizeAzureLocationKey(reg.RegionID)]
			results[i] = ProbeRegionItem{
				RegionID:    reg.RegionID,
				RegionName:  reg.RegionName,
				Enabled:     reg.Enabled,
				VMCount:     vmCount,
				Recommended: vmCount > 0,
			}
		}
	} else {
		sem := make(chan struct{}, maxRegionProbeConcurrency)
		var wg sync.WaitGroup

		for i, reg := range regions {
			i, reg := i, reg
			results[i] = ProbeRegionItem{
				RegionID:   reg.RegionID,
				RegionName: reg.RegionName,
				Enabled:    reg.Enabled,
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
				case <-r.Context().Done():
					results[i].Error = r.Context().Err().Error()
					return
				}
				defer func() { <-sem }()

				if h.limiter != nil {
					if waitErr := h.limiter.Wait(r.Context(), accountID); waitErr != nil {
						results[i].Error = waitErr.Error()
						return
					}
				}
				if r.Context().Err() != nil {
					results[i].Error = r.Context().Err().Error()
					return
				}

				regAdapter, err := adapter.Region(reg.RegionID)
				if err != nil {
					results[i].Error = redactSecrets(err.Error(), secrets...)
					return
				}
				vms, err := regAdapter.ListVMs(r.Context())
				if err != nil {
					results[i].Error = redactSecrets(err.Error(), secrets...)
					return
				}
				results[i].VMCount = len(vms)
				results[i].Recommended = len(vms) > 0
			}()
		}
		wg.Wait()
	}

	if err := r.Context().Err(); err != nil {
		WriteError(w, http.StatusRequestTimeout, "REQUEST_CANCELED", "region probe canceled or timed out", nil)
		return
	}

	recommended := make([]string, 0)
	for _, item := range results {
		if item.Recommended {
			recommended = append(recommended, item.RegionID)
		}
	}
	sort.Strings(recommended)

	if req.AutoEnable && len(recommended) > 0 {
		updates := make(map[string]bool, len(recommended))
		for _, rid := range recommended {
			updates[rid] = true
		}
		if _, err := h.store.UpdateRegionsEnabled(r.Context(), accountID, updates); err != nil {
			WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to enable recommended regions", nil)
			return
		}
		for i := range results {
			if updates[results[i].RegionID] {
				results[i].Enabled = true
			}
		}
	}

	h.recordAudit(r.Context(), principal, r, "account.regions.probe", "cloud_account", accountID.String(), map[string]any{
		"probed_count":           len(results),
		"recommended_count":      len(recommended),
		"recommended_region_ids": recommended,
		"auto_enable":            req.AutoEnable,
	}, "succeeded", "", int(time.Since(start).Milliseconds()))

	WriteJSON(w, http.StatusOK, ProbeRegionsResult{
		AccountID:            accountID,
		ProbedCount:          len(results),
		RecommendedRegionIDs: recommended,
		Regions:              results,
	})
}

// Sync handles POST /api/v1/accounts/{id}/sync (Admin + authorized Operator).
func (h *AccountHandler) Sync(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil || h.syncEngine == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "sync service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	accountID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid account id", nil)
		return
	}

	allowed, err := h.authorizer.CanAccessAccount(r.Context(), principal, accountID, true)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to evaluate permissions", nil)
		return
	}
	if !allowed {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for this account", nil)
		return
	}

	var req triggerSyncRequest
	if err := decodeOptionalStrictJSON(r, &req); err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	regionID := strings.TrimSpace(req.RegionID)

	_, found, err := h.store.GetAccount(r.Context(), accountID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load cloud account", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "ACCOUNT_NOT_FOUND", "cloud account not found", nil)
		return
	}

	var taskID uuid.UUID
	if regionID != "" {
		regs, err := h.store.ListAccountRegions(r.Context(), accountID)
		if err != nil {
			WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load account regions", nil)
			return
		}
		regionExists := false
		for _, reg := range regs {
			if reg.RegionID == regionID {
				regionExists = true
				break
			}
		}
		if !regionExists {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", fmt.Sprintf("unknown region_id %q for account", regionID), nil)
			return
		}
		taskID, err = h.syncEngine.TriggerRegionSync(r.Context(), accountID, regionID, "manual")
	} else {
		taskID, err = h.syncEngine.TriggerAccountSync(r.Context(), accountID, "manual")
	}
	if err != nil {
		if errors.Is(err, syncer.ErrAccountNotFound) {
			WriteError(w, http.StatusNotFound, "ACCOUNT_NOT_FOUND", "cloud account not found", nil)
			return
		}
		if errors.Is(err, syncer.ErrSyncInProgress) {
			WriteError(w, http.StatusConflict, "OPERATION_IN_PROGRESS", "该云账号已有同步任务正在执行，请等待完成后重试", nil)
			return
		}
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to trigger sync", nil)
		return
	}

	h.recordAudit(r.Context(), principal, r, "account.sync", "cloud_account", accountID.String(), map[string]any{
		"account_id": accountID.String(),
		"region_id":  regionID,
		"task_id":    taskID.String(),
	}, "succeeded", "", int(time.Since(start).Milliseconds()))

	WriteJSON(w, http.StatusAccepted, map[string]any{
		"task_id":    taskID,
		"account_id": accountID,
		"region_id":  regionID,
		"status":     "accepted",
	})
}

// ListSyncTasks handles GET /api/v1/sync-tasks and builds the 2-level Account -> Region task tree.
func (h *AccountHandler) ListSyncTasks(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "sync service unavailable", nil)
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

	var accountFilter *uuid.UUID
	if rawAccID := strings.TrimSpace(r.URL.Query().Get("account_id")); rawAccID != "" {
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

	limit := 20
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil || parsed <= 0 {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "limit must be a positive integer", nil)
			return
		}
		if parsed > 100 {
			parsed = 100
		}
		limit = parsed
	}

	records, err := h.store.ListSyncTasks(r.Context(), SyncTaskFilter{
		AllAccounts: allAccounts,
		AccountIDs:  allowedIDs,
		AccountID:   accountFilter,
		Status:      strings.TrimSpace(r.URL.Query().Get("status")),
		Limit:       limit,
	})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load sync tasks", nil)
		return
	}

	WriteJSON(w, http.StatusOK, buildSyncTaskTree(records))
}

// CancelSyncTask handles POST /api/v1/sync-tasks/{id}/cancel (Admin + authorized Operator).
func (h *AccountHandler) CancelSyncTask(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if h == nil || h.store == nil || h.syncEngine == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "sync service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	taskID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid task id", nil)
		return
	}

	task, found, err := h.store.GetSyncTask(r.Context(), taskID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load sync task", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "SYNC_TASK_NOT_FOUND", "sync task not found", nil)
		return
	}

	allowed, err := h.authorizer.CanAccessAccount(r.Context(), principal, task.AccountID, true)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to evaluate permissions", nil)
		return
	}
	if !allowed {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for this sync task", nil)
		return
	}

	canceled := h.syncEngine.CancelTask(taskID)
	if !canceled {
		switch task.Status {
		case "succeeded", "failed", "canceled":
			WriteError(w, http.StatusConflict, "TASK_ALREADY_FINISHED", "sync task has already finished", nil)
			return
		default:
			if err := h.store.MarkSyncTaskCanceled(r.Context(), taskID, time.Now().UTC()); err != nil {
				WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to cancel sync task", nil)
				return
			}
			canceled = true
		}
	}

	h.recordAudit(r.Context(), principal, r, "sync_task.cancel", "sync_task", taskID.String(), map[string]any{
		"account_id": task.AccountID.String(),
		"region_id":  task.RegionID,
	}, "succeeded", "", int(time.Since(start).Milliseconds()))

	WriteJSON(w, http.StatusOK, map[string]any{
		"task_id":  taskID,
		"canceled": canceled,
	})
}

// DashboardSummary handles GET /api/v1/dashboard/summary, returning RBAC-scoped aggregations.
func (h *AccountHandler) DashboardSummary(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "dashboard service unavailable", nil)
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

	summary, err := h.store.GetDashboardSummary(r.Context(), DashboardFilter{
		PrincipalUserID: principal.UserID,
		AllAccounts:     allAccounts,
		AccountIDs:      allowedIDs,
	})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to aggregate dashboard summary", nil)
		return
	}

	sort.Slice(summary.ByRegion, func(i, j int) bool {
		if summary.ByRegion[i].Total != summary.ByRegion[j].Total {
			return summary.ByRegion[i].Total > summary.ByRegion[j].Total
		}
		if summary.ByRegion[i].Provider != summary.ByRegion[j].Provider {
			return summary.ByRegion[i].Provider < summary.ByRegion[j].Provider
		}
		return summary.ByRegion[i].RegionID < summary.ByRegion[j].RegionID
	})

	if len(summary.AttentionItems) == 0 {
		summary.AttentionItems = synthesizeAttentionItems(summary)
	}
	WriteJSON(w, http.StatusOK, summary)
}

func (h *AccountHandler) verifyAndListRegions(ctx context.Context, spec cloud.AccountSpec) ([]cloud.CloudRegion, error) {
	adapter, err := h.factory.Open(ctx, spec)
	if err != nil {
		return nil, err
	}
	regions, err := adapter.VerifyAndListRegions(ctx)
	if err != nil {
		return nil, err
	}
	sort.Slice(regions, func(i, j int) bool {
		return regions[i].ID < regions[j].ID
	})
	return regions, nil
}

func (h *AccountHandler) recordAudit(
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

func buildSyncTaskTree(records []SyncTaskRecord) []SyncTaskNode {
	rootsByID := make(map[uuid.UUID]*SyncTaskNode)
	rootOrder := make([]uuid.UUID, 0)
	var orphanChildren []SyncTaskRecord

	for _, rec := range records {
		if rec.ParentID == nil {
			node := SyncTaskNode{
				ID:            rec.ID,
				AccountID:     rec.AccountID,
				AccountName:   rec.AccountName,
				Provider:      rec.Provider,
				RegionID:      rec.RegionID,
				TriggerSource: rec.TriggerSource,
				Status:        rec.Status,
				Stats:         rec.Stats,
				ErrorMessage:  rec.ErrorMessage,
				StartedAt:     rec.StartedAt,
				FinishedAt:    rec.FinishedAt,
				Children:      []SyncTaskNode{},
			}
			rootsByID[rec.ID] = &node
			rootOrder = append(rootOrder, rec.ID)
		} else {
			orphanChildren = append(orphanChildren, rec)
		}
	}

	for _, ch := range orphanChildren {
		if ch.ParentID == nil {
			continue
		}
		parent, ok := rootsByID[*ch.ParentID]
		if !ok {
			continue
		}
		parent.Children = append(parent.Children, SyncTaskNode{
			ID:            ch.ID,
			ParentID:      ch.ParentID,
			AccountID:     ch.AccountID,
			AccountName:   ch.AccountName,
			Provider:      ch.Provider,
			RegionID:      ch.RegionID,
			TriggerSource: ch.TriggerSource,
			Status:        ch.Status,
			Stats:         ch.Stats,
			ErrorMessage:  ch.ErrorMessage,
			StartedAt:     ch.StartedAt,
			FinishedAt:    ch.FinishedAt,
			Children:      []SyncTaskNode{},
		})
	}

	roots := make([]SyncTaskNode, 0, len(rootOrder))
	for _, id := range rootOrder {
		node := rootsByID[id]
		sort.Slice(node.Children, func(i, j int) bool {
			if node.Children[i].RegionID != node.Children[j].RegionID {
				return node.Children[i].RegionID < node.Children[j].RegionID
			}
			return node.Children[i].StartedAt.Before(node.Children[j].StartedAt)
		})
		roots = append(roots, *node)
	}
	sort.Slice(roots, func(i, j int) bool {
		return roots[i].StartedAt.After(roots[j].StartedAt)
	})
	return roots
}

func synthesizeAttentionItems(summary DashboardSummary) []DashboardAttentionItem {
	items := make([]DashboardAttentionItem, 0)
	for _, acc := range summary.Accounts {
		switch acc.HealthStatus {
		case "throttled":
			items = append(items, DashboardAttentionItem{
				ItemKey:   "account_throttled:" + acc.ID.String(),
				Kind:      "account_throttled",
				Severity:  "warning",
				Title:     fmt.Sprintf("%s 触发云端限流", acc.Name),
				Detail:    acc.LastError,
				AccountID: acc.ID,
			})
		case "error":
			items = append(items, DashboardAttentionItem{
				ItemKey:   "account_error:" + acc.ID.String(),
				Kind:      "account_error",
				Severity:  "danger",
				Title:     fmt.Sprintf("%s 最近同步失败", acc.Name),
				Detail:    acc.LastError,
				AccountID: acc.ID,
			})
		}
		if acc.EnabledRegionCount == 0 {
			items = append(items, DashboardAttentionItem{
				ItemKey:   "no_enabled_regions:" + acc.ID.String(),
				Kind:      "no_enabled_regions",
				Severity:  "warning",
				Title:     fmt.Sprintf("%s 尚未启用任何同步区域", acc.Name),
				Detail:    "请探测并勾选至少一个活跃区域以同步云主机",
				AccountID: acc.ID,
			})
		}
	}

	type opScopeKey struct {
		accountID uuid.UUID
		regionID  string
		action    string
	}
	succeededScopes := make(map[opScopeKey]struct{})
	for _, op := range summary.RecentOperations {
		scope := opScopeKey{
			accountID: op.AccountID,
			regionID:  op.RegionID,
			action:    op.Action,
		}
		if op.Status == "succeeded" {
			succeededScopes[scope] = struct{}{}
			continue
		}
		if op.Status == "failed" {
			if _, superseded := succeededScopes[scope]; superseded {
				continue
			}
			items = append(items, DashboardAttentionItem{
				ItemKey:   "operation_failed:" + op.ID.String(),
				Kind:      "operation_failed",
				Severity:  "danger",
				Title:     fmt.Sprintf("操作 %s 执行失败", op.Action),
				Detail:    op.ErrorMessage,
				AccountID: op.AccountID,
			})
			break
		}
	}
	return items
}

func mergeCredentialInputs(nested *accountCredentialsInput, flat accountCredentialsInput) accountCredentialsInput {
	if nested == nil {
		return flat
	}
	out := *nested
	if out.AccessKeyID == "" {
		out.AccessKeyID = flat.AccessKeyID
	}
	if out.SecretAccessKey == "" {
		out.SecretAccessKey = flat.SecretAccessKey
	}
	if out.AccountID == "" {
		out.AccountID = flat.AccountID
	}
	if out.AssumeRoleName == "" {
		out.AssumeRoleName = flat.AssumeRoleName
	}
	if out.TenantID == "" {
		out.TenantID = flat.TenantID
	}
	if out.SubscriptionID == "" {
		out.SubscriptionID = flat.SubscriptionID
	}
	if out.ClientID == "" {
		out.ClientID = flat.ClientID
	}
	if out.ClientSecret == "" {
		out.ClientSecret = flat.ClientSecret
	}
	if out.ProjectID == "" {
		out.ProjectID = flat.ProjectID
	}
	if out.ClientEmail == "" {
		out.ClientEmail = flat.ClientEmail
	}
	if out.PrivateKeyID == "" {
		out.PrivateKeyID = flat.PrivateKeyID
	}
	if out.PrivateKey == "" {
		out.PrivateKey = flat.PrivateKey
	}
	if len(out.ServiceAccountJSON) == 0 {
		out.ServiceAccountJSON = flat.ServiceAccountJSON
	}
	return out
}

func buildValidatedAccountSpec(
	name, rawProvider, rawCloudEnv, rawProxyURL string,
	creds accountCredentialsInput,
) (cloud.AccountSpec, []string, error) {
	prov := cloud.Provider(strings.TrimSpace(rawProvider))
	if !prov.Valid() {
		return cloud.AccountSpec{}, nil, fmt.Errorf("unsupported cloud provider %q", rawProvider)
	}

	cloudEnv := normalizeCloudEnv(prov, rawCloudEnv)
	proxyURL := strings.TrimSpace(rawProxyURL)

	spec := cloud.AccountSpec{
		Name:     strings.TrimSpace(name),
		Provider: prov,
		CloudEnv: cloudEnv,
		ProxyURL: proxyURL,
	}

	switch prov {
	case cloud.ProviderAWS:
		spec.AccessKeyID = strings.TrimSpace(creds.AccessKeyID)
		spec.SecretAccessKey = strings.TrimSpace(creds.SecretAccessKey)
		spec.AccountID = strings.TrimSpace(creds.AccountID)
		spec.AssumeRoleName = strings.TrimSpace(creds.AssumeRoleName)
	case cloud.ProviderAzure:
		spec.TenantID = strings.TrimSpace(creds.TenantID)
		spec.SubscriptionID = strings.TrimSpace(creds.SubscriptionID)
		spec.ClientID = strings.TrimSpace(creds.ClientID)
		spec.ClientSecret = strings.TrimSpace(creds.ClientSecret)
	case cloud.ProviderGoogle:
		if err := applyGCPServiceAccountJSON(&creds); err != nil {
			return cloud.AccountSpec{}, collectSecretsFromInput(proxyURL, creds), err
		}
		spec.ProjectID = strings.TrimSpace(creds.ProjectID)
		spec.ClientEmail = strings.TrimSpace(creds.ClientEmail)
		spec.PrivateKeyID = strings.TrimSpace(creds.PrivateKeyID)
		spec.PrivateKey = creds.PrivateKey
	}

	secrets := collectSecretsFromSpec(spec)
	if _, err := cloud.BuildProviderConfig(spec); err != nil {
		return cloud.AccountSpec{}, secrets, err
	}
	return spec, secrets, nil
}

func applyGCPServiceAccountJSON(creds *accountCredentialsInput) error {
	raw := strings.TrimSpace(string(creds.ServiceAccountJSON))
	if raw == "" || raw == "null" {
		return nil
	}

	// Accept either a JSON string containing the Service Account JSON, or an inline JSON object.
	if strings.HasPrefix(raw, `"`) {
		var unquoted string
		if err := json.Unmarshal(creds.ServiceAccountJSON, &unquoted); err != nil {
			return fmt.Errorf("invalid service_account_json string: %w", err)
		}
		raw = strings.TrimSpace(unquoted)
	}

	var parsed struct {
		ProjectID    string `json:"project_id"`
		ClientEmail  string `json:"client_email"`
		PrivateKeyID string `json:"private_key_id"`
		PrivateKey   string `json:"private_key"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return fmt.Errorf("invalid gcp service_account_json: %w", err)
	}
	if creds.ProjectID == "" {
		creds.ProjectID = parsed.ProjectID
	}
	if creds.ClientEmail == "" {
		creds.ClientEmail = parsed.ClientEmail
	}
	if creds.PrivateKeyID == "" {
		creds.PrivateKeyID = parsed.PrivateKeyID
	}
	if creds.PrivateKey == "" {
		creds.PrivateKey = parsed.PrivateKey
	}
	return nil
}

func normalizeCloudEnv(prov cloud.Provider, raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed != "" {
		return trimmed
	}
	switch prov {
	case cloud.ProviderAWS:
		return cloud.AWSEnvInternational
	case cloud.ProviderAzure:
		return cloud.AzureEnvPublic
	default:
		return ""
	}
}

func computeCredentialHint(spec cloud.AccountSpec) string {
	switch spec.Provider {
	case cloud.ProviderAWS:
		return crypto.MaskSecret(spec.AccessKeyID)
	case cloud.ProviderAzure:
		return strings.TrimSpace(spec.SubscriptionID)
	case cloud.ProviderGoogle:
		return strings.TrimSpace(spec.ClientEmail)
	default:
		return ""
	}
}

// encryptAccountSpec serializes cloud.AccountSpec using the exact JSON layout expected by
// syncer.Engine.decryptAccountSpec and encrypts it with AES-256-GCM.
func encryptAccountSpec(cipher *crypto.Cipher, spec cloud.AccountSpec) ([]byte, error) {
	if cipher == nil {
		return nil, errors.New("api: cipher is required")
	}
	plain, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	return cipher.Encrypt(plain)
}

func decryptAccountSpec(cipher *crypto.Cipher, acc AccountRecord) (cloud.AccountSpec, error) {
	spec := cloud.AccountSpec{
		ID:       acc.ID.String(),
		Name:     acc.Name,
		Provider: acc.Provider,
		CloudEnv: acc.CloudEnv,
		ProxyURL: acc.ProxyURL,
	}
	if len(acc.CredentialsEnc) == 0 {
		return spec, nil
	}
	if cipher == nil {
		return cloud.AccountSpec{}, errors.New("api: cipher is required")
	}
	plain, err := cipher.Decrypt(acc.CredentialsEnc)
	if err != nil {
		return cloud.AccountSpec{}, err
	}
	if err := json.Unmarshal(plain, &spec); err != nil {
		return cloud.AccountSpec{}, err
	}
	spec.ID = acc.ID.String()
	spec.Name = acc.Name
	spec.Provider = acc.Provider
	if spec.CloudEnv == "" {
		spec.CloudEnv = acc.CloudEnv
	}
	if spec.ProxyURL == "" {
		spec.ProxyURL = acc.ProxyURL
	}
	return spec, nil
}

func buildAzureRestConfigFromSpec(spec cloud.AccountSpec) (cloud.AzureRestConfig, error) {
	tenantID := strings.TrimSpace(spec.TenantID)
	subID := strings.TrimSpace(spec.SubscriptionID)
	clientID := strings.TrimSpace(spec.ClientID)
	clientSecret := spec.ClientSecret
	if tenantID == "" || subID == "" || clientID == "" || strings.TrimSpace(clientSecret) == "" {
		return cloud.AzureRestConfig{}, errors.New("azure account credentials (tenant_id, subscription_id, client_id, client_secret) are incomplete")
	}
	cloudEnv := strings.TrimSpace(spec.CloudEnv)
	if cloudEnv == "" {
		cloudEnv = cloud.AzureEnvPublic
	}
	return cloud.AzureRestConfig{
		CloudEnv:       cloudEnv,
		TenantID:       tenantID,
		SubscriptionID: subID,
		ClientID:       clientID,
		ClientSecret:   clientSecret,
		ProxyURL:       strings.TrimSpace(spec.ProxyURL),
	}, nil
}

func toAccountView(acc AccountRecord, regions []syncer.AccountRegion) AccountView {
	view := AccountView{
		ID:                  acc.ID,
		Name:                acc.Name,
		Provider:            acc.Provider,
		CloudEnv:            acc.CloudEnv,
		CredentialHint:      acc.CredentialHint,
		ProxyURL:            maskProxyURL(acc.ProxyURL),
		GroupName:           acc.GroupName,
		SyncIntervalMinutes: acc.SyncIntervalMinutes,
		HealthStatus:        acc.HealthStatus,
		LastSyncAt:          acc.LastSyncAt,
		LastError:           acc.LastError,
		BackoffUntil:        acc.BackoffUntil,
		RegionCount:         acc.RegionCount,
		EnabledRegionCount:  acc.EnabledRegionCount,
		CreatedAt:           acc.CreatedAt,
		UpdatedAt:           acc.UpdatedAt,
	}
	if regions != nil {
		view.Regions = toAccountRegionViews(regions)
		if view.RegionCount == 0 {
			view.RegionCount = len(regions)
		}
	}
	return view
}

func toAccountRegionViews(regs []syncer.AccountRegion) []AccountRegionView {
	out := make([]AccountRegionView, 0, len(regs))
	for _, r := range regs {
		out = append(out, AccountRegionView{
			ID:         r.ID,
			AccountID:  r.AccountID,
			RegionID:   r.RegionID,
			RegionName: r.RegionName,
			Enabled:    r.Enabled,
			LastSyncAt: r.LastSyncAt,
			VMCount:    r.VMCount,
		})
	}
	return out
}

func maskProxyURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "[REDACTED]"
	}
	if parsed.User != nil {
		if _, hasPass := parsed.User.Password(); hasPass {
			parsed.User = url.UserPassword(parsed.User.Username(), "****")
		}
	}
	return parsed.String()
}

func extractProxyURLSecrets(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if parsed, err := url.Parse(trimmed); err == nil {
		if parsed.User != nil {
			if pass, ok := parsed.User.Password(); ok && pass != "" {
				return []string{pass}
			}
		}
		return nil
	}

	secrets := []string{trimmed}
	if raw != trimmed {
		secrets = append(secrets, raw)
	}
	rest := trimmed
	if idx := strings.Index(rest, "://"); idx >= 0 {
		rest = rest[idx+3:]
	}
	authority := rest
	if cut := strings.IndexAny(authority, "/?#"); cut >= 0 {
		authority = authority[:cut]
	}
	for _, candidate := range []string{authority, rest} {
		if at := strings.LastIndex(candidate, "@"); at > 0 {
			userinfo := candidate[:at]
			if colon := strings.Index(userinfo, ":"); colon >= 0 && colon+1 < len(userinfo) {
				if pass := userinfo[colon+1:]; pass != "" {
					secrets = append(secrets, pass)
				}
			}
		}
	}
	return secrets
}

func collectSecretsFromSpec(spec cloud.AccountSpec) []string {
	var secrets []string
	for _, cand := range []string{
		spec.SecretAccessKey,
		spec.AccessKeyID,
		spec.ClientSecret,
		spec.PrivateKey,
		spec.PrivateKeyID,
	} {
		if strings.TrimSpace(cand) != "" {
			secrets = append(secrets, cand)
		}
	}
	secrets = append(secrets, extractProxyURLSecrets(spec.ProxyURL)...)
	return secrets
}

func collectSecretsFromInput(proxyURL string, creds accountCredentialsInput) []string {
	var secrets []string
	for _, cand := range []string{
		creds.SecretAccessKey,
		creds.AccessKeyID,
		creds.ClientSecret,
		creds.PrivateKey,
		creds.PrivateKeyID,
		string(creds.ServiceAccountJSON),
	} {
		if strings.TrimSpace(cand) != "" {
			secrets = append(secrets, cand)
		}
	}
	secrets = append(secrets, extractProxyURLSecrets(proxyURL)...)
	return secrets
}

func redactSecrets(msg string, secrets ...string) string {
	out := msg
	for _, s := range secrets {
		if s == "" {
			continue
		}
		out = strings.ReplaceAll(out, s, audit.RedactedValue)
		trimmed := strings.TrimSpace(s)
		if trimmed != "" && trimmed != s {
			out = strings.ReplaceAll(out, trimmed, audit.RedactedValue)
		}
	}
	return out
}

func normalizeRegionIDList(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func parseUUIDParam(r *http.Request, param string) (uuid.UUID, error) {
	raw := strings.TrimSpace(chi.URLParam(r, param))
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, errors.New("invalid uuid")
	}
	return id, nil
}

func decodeOptionalStrictJSON(r *http.Request, dst any) error {
	if r == nil || r.Body == nil || r.Body == http.NoBody {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxJSONBodyBytes+1))
	if err != nil {
		return fmt.Errorf("read request body: %w", err)
	}
	if int64(len(raw)) > maxJSONBodyBytes {
		return errors.New("request body exceeds maximum size")
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("request body must contain a single JSON object")
	}
	return nil
}
