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
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/hashicorp/golang-lru/v2/expirable"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oswald/cloudex/internal/auth"
	"github.com/oswald/cloudex/internal/cloud"
	"github.com/oswald/cloudex/internal/crypto"
	"github.com/oswald/cloudex/internal/syncer"
	"golang.org/x/sync/singleflight"
)

const (
	metadataCacheTTL            = 24 * time.Hour
	defaultMetadataFetchTimeout = 2 * time.Minute
	publicImagesCacheVersion    = "v2"
	pricingCacheKind            = "pricing"
	pricingCacheVersion         = "v1"
	skuPricingLRUMaxEntries     = 256
	skuPricingLRUTTL            = 10 * time.Minute
)

// MetadataCacheKey identifies a row in the metadata_cache table by its composite primary key.
type MetadataCacheKey struct {
	Provider  cloud.Provider
	CloudEnv  string
	RegionID  string
	Kind      string
	FilterKey string
}

// MetadataCacheEntry holds a cached metadata JSON payload and its 24h TTL timestamps.
type MetadataCacheEntry struct {
	Key       MetadataCacheKey
	Payload   json.RawMessage
	ExpiresAt time.Time
	UpdatedAt time.Time
}

// MetadataStore abstracts cloud account lookup and metadata_cache persistence.
type MetadataStore interface {
	GetAccount(ctx context.Context, id uuid.UUID) (AccountRecord, bool, error)
	GetMetadataCache(ctx context.Context, key MetadataCacheKey) (MetadataCacheEntry, bool, error)
	UpsertMetadataCache(ctx context.Context, entry MetadataCacheEntry) error
}

// PGMetadataStore implements MetadataStore backed by PostgreSQL.
type PGMetadataStore struct {
	pool     *pgxpool.Pool
	accounts *PGAccountStore
}

// NewPGMetadataStore constructs a PostgreSQL-backed MetadataStore.
func NewPGMetadataStore(pool *pgxpool.Pool) *PGMetadataStore {
	return &PGMetadataStore{
		pool:     pool,
		accounts: NewPGAccountStore(pool),
	}
}

func (s *PGMetadataStore) ensurePool() error {
	if s == nil || s.pool == nil {
		return errors.New("api: database pool is not initialized")
	}
	return nil
}

func (s *PGMetadataStore) GetAccount(ctx context.Context, id uuid.UUID) (AccountRecord, bool, error) {
	if err := s.ensurePool(); err != nil {
		return AccountRecord{}, false, err
	}
	return s.accounts.GetAccount(ctx, id)
}

func (s *PGMetadataStore) GetMetadataCache(ctx context.Context, key MetadataCacheKey) (MetadataCacheEntry, bool, error) {
	if err := s.ensurePool(); err != nil {
		return MetadataCacheEntry{}, false, err
	}
	var payload []byte
	var expiresAt, updatedAt time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT payload, expires_at, updated_at
		FROM metadata_cache
		WHERE provider = $1 AND cloud_env = $2 AND region_id = $3 AND kind = $4 AND filter_key = $5
	`, string(key.Provider), key.CloudEnv, key.RegionID, key.Kind, key.FilterKey).Scan(&payload, &expiresAt, &updatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return MetadataCacheEntry{}, false, nil
		}
		return MetadataCacheEntry{}, false, fmt.Errorf("api: get metadata_cache: %w", err)
	}
	return MetadataCacheEntry{
		Key:       key,
		Payload:   json.RawMessage(payload),
		ExpiresAt: expiresAt,
		UpdatedAt: updatedAt,
	}, true, nil
}

func (s *PGMetadataStore) UpsertMetadataCache(ctx context.Context, entry MetadataCacheEntry) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	payload := entry.Payload
	if len(payload) == 0 {
		payload = json.RawMessage("[]")
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO metadata_cache (
			provider, cloud_env, region_id, kind, filter_key, payload, expires_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8)
		ON CONFLICT (provider, cloud_env, region_id, kind, filter_key)
		DO UPDATE SET
			payload = EXCLUDED.payload,
			expires_at = EXCLUDED.expires_at,
			updated_at = EXCLUDED.updated_at
	`,
		string(entry.Key.Provider),
		entry.Key.CloudEnv,
		entry.Key.RegionID,
		entry.Key.Kind,
		entry.Key.FilterKey,
		[]byte(payload),
		entry.ExpiresAt,
		entry.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("api: upsert metadata_cache: %w", err)
	}
	return nil
}

// MetadataHandler provides on-demand region metadata APIs (SKUs, curated public images,
// and regional USD pricing) backed by a 24h PostgreSQL metadata_cache and singleflight coalescing.
type MetadataHandler struct {
	store               MetadataStore
	cipher              *crypto.Cipher
	factory             cloud.AdapterFactory
	limiter             *syncer.AccountLimiter
	authorizer          *auth.Authorizer
	now                 func() time.Time
	sf                  singleflight.Group
	skuPricingCache     *expirable.LRU[string, cloud.RegionPricing]
	skuPricingCacheOnce sync.Once
}

// NewMetadataHandler constructs a MetadataHandler.
func NewMetadataHandler(
	store MetadataStore,
	cipher *crypto.Cipher,
	factory cloud.AdapterFactory,
	limiter *syncer.AccountLimiter,
	authorizer *auth.Authorizer,
) *MetadataHandler {
	return &MetadataHandler{
		store:           store,
		cipher:          cipher,
		factory:         factory,
		limiter:         limiter,
		authorizer:      authorizer,
		now:             time.Now,
		skuPricingCache: expirable.NewLRU[string, cloud.RegionPricing](skuPricingLRUMaxEntries, nil, skuPricingLRUTTL),
	}
}

func (h *MetadataHandler) getSKUPricingCache() *expirable.LRU[string, cloud.RegionPricing] {
	h.skuPricingCacheOnce.Do(func() {
		if h.skuPricingCache == nil {
			h.skuPricingCache = expirable.NewLRU[string, cloud.RegionPricing](skuPricingLRUMaxEntries, nil, skuPricingLRUTTL)
		}
	})
	return h.skuPricingCache
}

type metadataFetchResult[T any] struct {
	items  []T
	cached bool
}

type redactedCloudError struct {
	cause   error
	safeMsg string
}

func (e *redactedCloudError) Error() string {
	return e.safeMsg
}

func (e *redactedCloudError) Unwrap() error {
	return e.cause
}

type metadataInternalError struct {
	publicMsg string
	cause     error
}

func (e *metadataInternalError) Error() string {
	return e.cause.Error()
}

func (e *metadataInternalError) Unwrap() error {
	return e.cause
}

// ListSkus handles GET /api/v1/metadata/skus?account_id=&region_id=&zone_id=&force_refresh=.
func (h *MetadataHandler) ListSkus(w http.ResponseWriter, r *http.Request) {
	zoneID := strings.TrimSpace(r.URL.Query().Get("zone_id"))
	serveMetadata(h, w, r, "skus", zoneID, func(ctx context.Context, reg cloud.RegionAdapter) ([]cloud.CloudSku, error) {
		return reg.ListSkus(ctx, zoneID)
	})
}

// ListPublicImages handles GET /api/v1/metadata/public-images?account_id=&region_id=&force_refresh=.
func (h *MetadataHandler) ListPublicImages(w http.ResponseWriter, r *http.Request) {
	serveMetadata(h, w, r, "public_images", publicImagesCacheVersion, func(ctx context.Context, reg cloud.RegionAdapter) ([]cloud.CloudImage, error) {
		return reg.ListCuratedPublicImages(ctx)
	})
}

type pricingFetchResult struct {
	pricing cloud.RegionPricing
	cached  bool
}

// GetPricing handles GET /api/v1/metadata/pricing?account_id=&region_id=&sku_name=&force_refresh=.
func (h *MetadataHandler) GetPricing(w http.ResponseWriter, r *http.Request) {
	params, ok := h.prepareRequest(w, r)
	if !ok {
		return
	}
	skuName := strings.TrimSpace(r.URL.Query().Get("sku_name"))
	pgKey := MetadataCacheKey{
		Provider:  params.acc.Provider,
		CloudEnv:  params.acc.CloudEnv,
		RegionID:  params.regionID,
		Kind:      pricingCacheKind,
		FilterKey: pricingCacheVersion,
	}

	if !params.forceRefresh {
		entry, hit, err := h.store.GetMetadataCache(r.Context(), pgKey)
		if err != nil {
			WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to read metadata cache", nil)
			return
		}
		if hit && entry.ExpiresAt.After(params.nowFn().UTC()) {
			if full, decErr := decodePricingPayload(entry.Payload); decErr == nil {
				out := full
				if skuName != "" {
					out = sliceRegionPricing(full, skuName)
				}
				w.Header().Set("X-Cache", "HIT")
				WriteJSON(w, http.StatusOK, out)
				return
			}
		}
	}

	if skuName != "" {
		h.serveSingleSKUPricing(w, r, params, pgKey, skuName)
		return
	}
	h.serveFullRegionPricing(w, r, params, pgKey)
}

func (h *MetadataHandler) serveFullRegionPricing(
	w http.ResponseWriter,
	r *http.Request,
	params metadataRequestParams,
	pgKey MetadataCacheKey,
) {
	sfKey := fmt.Sprintf("pricing|%s|%s|%s|%s|%t", pgKey.Provider, pgKey.CloudEnv, pgKey.RegionID, pgKey.FilterKey, params.forceRefresh)
	ch := h.sf.DoChan(sfKey, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), defaultMetadataFetchTimeout)
		defer cancel()

		if !params.forceRefresh {
			entry, hit, err := h.store.GetMetadataCache(ctx, pgKey)
			if err == nil && hit && entry.ExpiresAt.After(params.nowFn().UTC()) {
				if full, decErr := decodePricingPayload(entry.Payload); decErr == nil {
					return pricingFetchResult{pricing: full, cached: true}, nil
				}
			}
		}

		pricing, err := fetchRegionWithLimiter(ctx, h, params.acc, params.regionID, func(ctx context.Context, reg cloud.RegionAdapter) (cloud.RegionPricing, error) {
			return reg.GetRegionPricing(ctx, "")
		})
		if err != nil {
			return nil, err
		}
		pricing = cloneRegionPricing(pricing)
		if err := persistMetadataCache(ctx, h.store, pgKey, pricing, params.nowFn); err != nil {
			return nil, err
		}
		return pricingFetchResult{pricing: pricing, cached: false}, nil
	})
	awaitPricingResult(w, r, ch)
}

func (h *MetadataHandler) serveSingleSKUPricing(
	w http.ResponseWriter,
	r *http.Request,
	params metadataRequestParams,
	pgKey MetadataCacheKey,
	skuName string,
) {
	lru := h.getSKUPricingCache()
	lruKey := fmt.Sprintf("%s|%s|%s|%s", pgKey.Provider, pgKey.CloudEnv, pgKey.RegionID, skuName)
	if !params.forceRefresh {
		if cached, hit := lru.Get(lruKey); hit {
			w.Header().Set("X-Cache", "HIT")
			WriteJSON(w, http.StatusOK, cloneRegionPricing(cached))
			return
		}
	}

	sfKey := fmt.Sprintf("pricing-sku|%s|%s|%s|%s|%t", pgKey.Provider, pgKey.CloudEnv, pgKey.RegionID, skuName, params.forceRefresh)
	ch := h.sf.DoChan(sfKey, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), defaultMetadataFetchTimeout)
		defer cancel()

		if !params.forceRefresh {
			entry, hit, err := h.store.GetMetadataCache(ctx, pgKey)
			if err == nil && hit && entry.ExpiresAt.After(params.nowFn().UTC()) {
				if full, decErr := decodePricingPayload(entry.Payload); decErr == nil {
					return pricingFetchResult{pricing: sliceRegionPricing(full, skuName), cached: true}, nil
				}
			}
			if cached, hit := lru.Get(lruKey); hit {
				return pricingFetchResult{pricing: cloneRegionPricing(cached), cached: true}, nil
			}
		}

		pricing, err := fetchRegionWithLimiter(ctx, h, params.acc, params.regionID, func(ctx context.Context, reg cloud.RegionAdapter) (cloud.RegionPricing, error) {
			return reg.GetRegionPricing(ctx, skuName)
		})
		if err != nil {
			return nil, err
		}
		cloned := cloneRegionPricing(pricing)
		// Never write partial single-SKU payloads into the PostgreSQL full-region cache key.
		lru.Add(lruKey, cloneRegionPricing(cloned))
		return pricingFetchResult{pricing: cloned, cached: false}, nil
	})
	awaitPricingResult(w, r, ch)
}

func awaitPricingResult(w http.ResponseWriter, r *http.Request, ch <-chan singleflight.Result) {
	select {
	case res := <-ch:
		if res.Err != nil {
			writeSingleflightMetadataError(w, res.Err)
			return
		}
		out := res.Val.(pricingFetchResult)
		if out.cached {
			w.Header().Set("X-Cache", "HIT")
		} else {
			w.Header().Set("X-Cache", "MISS")
		}
		WriteJSON(w, http.StatusOK, cloneRegionPricing(out.pricing))
	case <-r.Context().Done():
		WriteError(w, http.StatusRequestTimeout, "REQUEST_CANCELED", "metadata request canceled or timed out", nil)
	}
}

type metadataRequestParams struct {
	acc          AccountRecord
	regionID     string
	forceRefresh bool
	nowFn        func() time.Time
}

func (h *MetadataHandler) prepareRequest(w http.ResponseWriter, r *http.Request) (metadataRequestParams, bool) {
	if h == nil || h.store == nil || h.factory == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "metadata service unavailable", nil)
		return metadataRequestParams{}, false
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return metadataRequestParams{}, false
	}

	q := r.URL.Query()
	rawAccountID := strings.TrimSpace(q.Get("account_id"))
	accountID, err := uuid.Parse(rawAccountID)
	if err != nil || accountID == uuid.Nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "valid account_id query parameter is required", nil)
		return metadataRequestParams{}, false
	}
	regionID := strings.TrimSpace(q.Get("region_id"))
	if regionID == "" {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "region_id query parameter is required", nil)
		return metadataRequestParams{}, false
	}

	forceRefresh := false
	if rawRefresh := strings.TrimSpace(q.Get("force_refresh")); rawRefresh != "" {
		parsed, err := strconv.ParseBool(rawRefresh)
		if err != nil {
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "force_refresh must be a boolean", nil)
			return metadataRequestParams{}, false
		}
		forceRefresh = parsed
	}

	allowed, err := h.authorizer.CanAccessAccount(r.Context(), principal, accountID, false)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to evaluate permissions", nil)
		return metadataRequestParams{}, false
	}
	if !allowed {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for this account", nil)
		return metadataRequestParams{}, false
	}

	acc, found, err := h.store.GetAccount(r.Context(), accountID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load cloud account", nil)
		return metadataRequestParams{}, false
	}
	if !found {
		WriteError(w, http.StatusNotFound, "ACCOUNT_NOT_FOUND", "cloud account not found", nil)
		return metadataRequestParams{}, false
	}

	nowFn := h.now
	if nowFn == nil {
		nowFn = time.Now
	}
	return metadataRequestParams{
		acc:          acc,
		regionID:     regionID,
		forceRefresh: forceRefresh,
		nowFn:        nowFn,
	}, true
}

func fetchRegionWithLimiter[T any](
	ctx context.Context,
	h *MetadataHandler,
	acc AccountRecord,
	regionID string,
	fetchFn func(ctx context.Context, reg cloud.RegionAdapter) (T, error),
) (T, error) {
	var zero T
	spec, err := decryptAccountSpec(h.cipher, acc)
	if err != nil {
		return zero, &metadataInternalError{
			publicMsg: "failed to decrypt cloud account credentials",
			cause:     err,
		}
	}
	secrets := collectSecretsFromSpec(spec)

	reg, err := openRegionWithLimiter(ctx, h.factory, h.limiter, acc.ID, spec, regionID)
	if err != nil {
		return zero, &redactedCloudError{
			cause:   err,
			safeMsg: redactSecrets(err.Error(), secrets...),
		}
	}

	val, err := fetchFn(ctx, reg)
	if err != nil {
		if cloud.IsThrottleError(err) && h.limiter != nil {
			h.limiter.RecordThrottle(acc.ID)
		}
		return zero, &redactedCloudError{
			cause:   err,
			safeMsg: redactSecrets(err.Error(), secrets...),
		}
	}
	if h.limiter != nil {
		h.limiter.ResetBackoff(acc.ID)
	}
	return val, nil
}

func writeSingleflightMetadataError(w http.ResponseWriter, err error) {
	var intErr *metadataInternalError
	if errors.As(err, &intErr) {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", intErr.publicMsg, nil)
		return
	}
	writeMappedResourceCloudError(w, "METADATA_NOT_FOUND", err)
}

func persistMetadataCache(
	ctx context.Context,
	store MetadataStore,
	key MetadataCacheKey,
	payload any,
	nowFn func() time.Time,
) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return &metadataInternalError{
			publicMsg: "failed to serialize metadata payload",
			cause:     err,
		}
	}
	now := nowFn().UTC()
	if err := store.UpsertMetadataCache(ctx, MetadataCacheEntry{
		Key:       key,
		Payload:   json.RawMessage(encoded),
		ExpiresAt: now.Add(metadataCacheTTL),
		UpdatedAt: now,
	}); err != nil {
		return &metadataInternalError{
			publicMsg: "failed to persist metadata cache",
			cause:     err,
		}
	}
	return nil
}

func serveMetadata[T any](
	h *MetadataHandler,
	w http.ResponseWriter,
	r *http.Request,
	kind string,
	filterKey string,
	fetchFn func(ctx context.Context, reg cloud.RegionAdapter) ([]T, error),
) {
	params, ok := h.prepareRequest(w, r)
	if !ok {
		return
	}

	key := MetadataCacheKey{
		Provider:  params.acc.Provider,
		CloudEnv:  params.acc.CloudEnv,
		RegionID:  params.regionID,
		Kind:      kind,
		FilterKey: filterKey,
	}

	if !params.forceRefresh {
		entry, hit, err := h.store.GetMetadataCache(r.Context(), key)
		if err != nil {
			WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to read metadata cache", nil)
			return
		}
		if hit && entry.ExpiresAt.After(params.nowFn().UTC()) {
			items, decErr := decodeMetadataPayload[T](entry.Payload)
			if decErr == nil {
				w.Header().Set("X-Cache", "HIT")
				WriteJSON(w, http.StatusOK, items)
				return
			}
		}
	}

	sfKey := fmt.Sprintf("%s|%s|%s|%s|%s|%t", key.Provider, key.CloudEnv, key.RegionID, key.Kind, key.FilterKey, params.forceRefresh)
	ch := h.sf.DoChan(sfKey, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), defaultMetadataFetchTimeout)
		defer cancel()

		if !params.forceRefresh {
			entry, hit, err := h.store.GetMetadataCache(ctx, key)
			if err == nil && hit && entry.ExpiresAt.After(params.nowFn().UTC()) {
				if items, decErr := decodeMetadataPayload[T](entry.Payload); decErr == nil {
					return metadataFetchResult[T]{items: items, cached: true}, nil
				}
			}
		}

		items, err := fetchRegionWithLimiter(ctx, h, params.acc, params.regionID, fetchFn)
		if err != nil {
			return nil, err
		}
		if items == nil {
			items = []T{}
		}
		if err := persistMetadataCache(ctx, h.store, key, items, params.nowFn); err != nil {
			return nil, err
		}

		return metadataFetchResult[T]{items: items, cached: false}, nil
	})

	select {
	case res := <-ch:
		if res.Err != nil {
			writeSingleflightMetadataError(w, res.Err)
			return
		}
		out := res.Val.(metadataFetchResult[T])
		if out.cached {
			w.Header().Set("X-Cache", "HIT")
		} else {
			w.Header().Set("X-Cache", "MISS")
		}
		WriteJSON(w, http.StatusOK, out.items)
	case <-r.Context().Done():
		WriteError(w, http.StatusRequestTimeout, "REQUEST_CANCELED", "metadata request canceled or timed out", nil)
	}
}

func decodePricingPayload(raw json.RawMessage) (cloud.RegionPricing, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return cloud.RegionPricing{}, errors.New("empty pricing payload")
	}
	var pricing cloud.RegionPricing
	if err := json.Unmarshal(raw, &pricing); err != nil {
		return cloud.RegionPricing{}, err
	}
	return cloneRegionPricing(pricing), nil
}

func sliceRegionPricing(full cloud.RegionPricing, skuName string) cloud.RegionPricing {
	out := cloud.RegionPricing{
		Provider:          full.Provider,
		RegionID:          full.RegionID,
		Currency:          full.Currency,
		Source:            full.Source,
		FetchedAt:         full.FetchedAt,
		Partial:           full.Partial,
		Compute:           make(map[string]cloud.ComputeSkuPrice),
		Disks:             cloneDiskPricingMap(full.Disks),
		PublicIPHourlyUSD: cloneFloat64Ptr(full.PublicIPHourlyUSD),
	}
	trimmed := strings.TrimSpace(skuName)
	if trimmed == "" || len(full.Compute) == 0 {
		return out
	}
	if price, ok := full.Compute[trimmed]; ok {
		out.Compute[trimmed] = cloneComputeSkuPrice(price)
		return out
	}
	var matchedKey string
	var matchedPrice cloud.ComputeSkuPrice
	found := false
	for k, v := range full.Compute {
		if strings.EqualFold(k, trimmed) && (!found || k < matchedKey) {
			matchedKey = k
			matchedPrice = v
			found = true
		}
	}
	if found {
		out.Compute[matchedKey] = cloneComputeSkuPrice(matchedPrice)
	}
	return out
}

func cloneRegionPricing(in cloud.RegionPricing) cloud.RegionPricing {
	out := cloud.RegionPricing{
		Provider:          in.Provider,
		RegionID:          in.RegionID,
		Currency:          in.Currency,
		Source:            in.Source,
		FetchedAt:         in.FetchedAt,
		Partial:           in.Partial,
		Compute:           make(map[string]cloud.ComputeSkuPrice, len(in.Compute)),
		Disks:             cloneDiskPricingMap(in.Disks),
		PublicIPHourlyUSD: cloneFloat64Ptr(in.PublicIPHourlyUSD),
	}
	for k, v := range in.Compute {
		out.Compute[k] = cloneComputeSkuPrice(v)
	}
	return out
}

func cloneComputeSkuPrice(in cloud.ComputeSkuPrice) cloud.ComputeSkuPrice {
	return cloud.ComputeSkuPrice{
		LinuxHourlyUSD:   cloneFloat64Ptr(in.LinuxHourlyUSD),
		WindowsHourlyUSD: cloneFloat64Ptr(in.WindowsHourlyUSD),
	}
}

func cloneDiskPricingMap(in map[string]cloud.DiskTypePricing) map[string]cloud.DiskTypePricing {
	out := make(map[string]cloud.DiskTypePricing, len(in))
	for k, v := range in {
		out[k] = cloud.DiskTypePricing{
			Mode:               v.Mode,
			MonthlyPerGBUSD:    cloneFloat64Ptr(v.MonthlyPerGBUSD),
			IopsMonthlyPerUnit: cloneFloat64Ptr(v.IopsMonthlyPerUnit),
			FreeIopsBaseline:   v.FreeIopsBaseline,
			Tiers:              slices.Clone(v.Tiers),
		}
	}
	return out
}

func cloneFloat64Ptr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func decodeMetadataPayload[T any](raw json.RawMessage) ([]T, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return []T{}, nil
	}
	var items []T
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	if items == nil {
		items = []T{}
	}
	return items, nil
}
