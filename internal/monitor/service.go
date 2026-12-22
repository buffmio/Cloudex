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

package monitor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/hashicorp/golang-lru/v2/expirable"
	"github.com/oswald/cloudex/internal/cloud"
	"github.com/oswald/cloudex/internal/syncer"
	"golang.org/x/sync/singleflight"
)

const (
	// DefaultCacheMaxEntries bounds the in-memory VM metrics LRU cache to prevent unbounded memory growth.
	DefaultCacheMaxEntries = 512
	// DefaultCacheTTL is the 90-second expiration window for cached VM metrics responses.
	DefaultCacheTTL = 90 * time.Second

	defaultUpstreamTimeout = 30 * time.Second
)

var (
	// ErrInvalidWindow indicates an unsupported metrics lookback window parameter.
	ErrInvalidWindow = errors.New("monitor: window must be one of 1h, 6h, 24h, 7d")
	// ErrInvalidQuery indicates missing or invalid VM metric query parameters.
	ErrInvalidQuery = errors.New("monitor: provider, region_id, and vm_external_id are required")
)

type windowSpec struct {
	duration        time.Duration
	intervalSeconds int
}

var allowedWindows = map[string]windowSpec{
	"1h":  {duration: 1 * time.Hour, intervalSeconds: 60},
	"6h":  {duration: 6 * time.Hour, intervalSeconds: 300},
	"24h": {duration: 24 * time.Hour, intervalSeconds: 900},
	"7d":  {duration: 7 * 24 * time.Hour, intervalSeconds: 3600},
}

// IsValidWindow reports whether window is one of the allowed monitoring windows (1h, 6h, 24h, 7d).
func IsValidWindow(window string) bool {
	_, ok := allowedWindows[window]
	return ok
}

// MapErrorStatus maps monitor domain validation errors to HTTP status and error code.
func MapErrorStatus(err error) (int, string) {
	switch {
	case errors.Is(err, ErrInvalidWindow):
		return http.StatusBadRequest, "INVALID_WINDOW"
	case errors.Is(err, ErrInvalidQuery):
		return http.StatusBadRequest, "VALIDATION_ERROR"
	default:
		return http.StatusBadGateway, "CLOUD_API_ERROR"
	}
}

// VMMetricsResponse represents normalized on-demand VM performance metrics for a given time window.
type VMMetricsResponse struct {
	Provider     cloud.Provider       `json:"provider"`
	RegionID     string               `json:"region_id"`
	VMExternalID string               `json:"vm_external_id"`
	Window       string               `json:"window"`
	StartTime    time.Time            `json:"start_time"`
	EndTime      time.Time            `json:"end_time"`
	Interval     int                  `json:"interval_seconds"`
	Cached       bool                 `json:"cached"`
	FetchedAt    time.Time            `json:"fetched_at"`
	Series       []cloud.MetricSeries `json:"series"`
}

// ServiceOptions configures optional dependencies for constructing a monitor Service.
type ServiceOptions struct {
	Limiter         *syncer.AccountLimiter
	UpstreamTimeout time.Duration
	Now             func() time.Time
}

// Service fetches VM performance metrics on demand with singleflight deduplication and a
// bounded 90-second in-memory LRU cache (max 512 entries, zero database writes).
type Service struct {
	factory         cloud.AdapterFactory
	limiter         *syncer.AccountLimiter
	upstreamTimeout time.Duration
	now             func() time.Time
	cache           *expirable.LRU[string, VMMetricsResponse]
	sf              singleflight.Group
}

// NewService constructs a monitor Service with the default 512-entry, 90-second TTL LRU cache.
func NewService(factory cloud.AdapterFactory) *Service {
	return NewServiceWithOptions(factory, ServiceOptions{})
}

// NewServiceWithOptions constructs a monitor Service with optional rate limiter and clock overrides.
func NewServiceWithOptions(factory cloud.AdapterFactory, opts ServiceOptions) *Service {
	timeout := opts.UpstreamTimeout
	if timeout <= 0 {
		timeout = defaultUpstreamTimeout
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Service{
		factory:         factory,
		limiter:         opts.Limiter,
		upstreamTimeout: timeout,
		now:             nowFn,
		cache:           expirable.NewLRU[string, VMMetricsResponse](DefaultCacheMaxEntries, nil, DefaultCacheTTL),
	}
}

type metricsFetchResult struct {
	resp      VMMetricsResponse
	fromCache bool
}

// QueryVMMetrics queries cloud-native VM metrics on demand with singleflight coalescing and 90s LRU caching.
func (s *Service) QueryVMMetrics(
	ctx context.Context,
	spec cloud.AccountSpec,
	regionID, vmExternalID, window string,
) (VMMetricsResponse, error) {
	return s.QueryVMMetricsWithOS(ctx, spec, regionID, vmExternalID, "", window)
}

// QueryVMMetricsWithOS behaves identically to QueryVMMetrics while forwarding VM OS type hints to cloud adapters.
func (s *Service) QueryVMMetricsWithOS(
	ctx context.Context,
	spec cloud.AccountSpec,
	regionID, vmExternalID, osType, window string,
) (VMMetricsResponse, error) {
	wSpec, ok := allowedWindows[window]
	if !ok {
		return VMMetricsResponse{}, ErrInvalidWindow
	}
	if s == nil || s.factory == nil {
		return VMMetricsResponse{}, errors.New("monitor: service is not initialized")
	}

	regionID = strings.TrimSpace(regionID)
	vmExternalID = strings.TrimSpace(vmExternalID)
	if !spec.Provider.Valid() || regionID == "" || vmExternalID == "" {
		return VMMetricsResponse{}, ErrInvalidQuery
	}

	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return VMMetricsResponse{}, err
	}

	cacheKey := buildCacheKey(spec, regionID, vmExternalID, window)
	if cached, hit := s.cache.Get(cacheKey); hit {
		out := cloneResponse(cached)
		out.Cached = true
		return out, nil
	}

	ch := s.sf.DoChan(cacheKey, func() (any, error) {
		if cached, hit := s.cache.Get(cacheKey); hit {
			return metricsFetchResult{resp: cloneResponse(cached), fromCache: true}, nil
		}

		// Decouple upstream call from any single caller's cancellation so one aborted request
		// never fails other coalesced callers sharing the singleflight execution.
		fetchCtx, cancel := context.WithTimeout(context.Background(), s.upstreamTimeout)
		defer cancel()

		accountUUID, hasAccountUUID := parseAccountUUID(spec.ID)
		if s.limiter != nil && hasAccountUUID {
			if err := s.limiter.Wait(fetchCtx, accountUUID); err != nil {
				return nil, err
			}
		}

		adapter, err := s.factory.Open(fetchCtx, spec)
		if err != nil {
			if cloud.IsThrottleError(err) && s.limiter != nil && hasAccountUUID {
				s.limiter.RecordThrottle(accountUUID)
			}
			return nil, err
		}

		endTime := s.now().UTC()
		startTime := endTime.Add(-wSpec.duration)
		query := cloud.MetricQuery{
			RegionID:                 regionID,
			VMExternalID:             vmExternalID,
			StartTime:                startTime,
			EndTime:                  endTime,
			IntervalSeconds:          wSpec.intervalSeconds,
			OSType:                   strings.TrimSpace(osType),
			MetricNames:              cloud.CoreMetricNames(),
			IncludeAzureAgentMetrics: spec.Provider == cloud.ProviderAzure,
		}

		rawSeries, err := adapter.GetMetrics(fetchCtx, query)
		if err != nil {
			if cloud.IsThrottleError(err) && s.limiter != nil && hasAccountUUID {
				s.limiter.RecordThrottle(accountUUID)
			}
			return nil, err
		}
		if s.limiter != nil && hasAccountUUID {
			s.limiter.ResetBackoff(accountUUID)
		}

		normalized := normalizeResponseSeries(rawSeries, spec.Provider == cloud.ProviderAzure)
		resp := VMMetricsResponse{
			Provider:     spec.Provider,
			RegionID:     regionID,
			VMExternalID: vmExternalID,
			Window:       window,
			StartTime:    startTime,
			EndTime:      endTime,
			Interval:     wSpec.intervalSeconds,
			Cached:       false,
			FetchedAt:    endTime,
			Series:       normalized,
		}
		s.cache.Add(cacheKey, cloneResponse(resp))
		return metricsFetchResult{resp: resp, fromCache: false}, nil
	})

	select {
	case res := <-ch:
		if res.Err != nil {
			return VMMetricsResponse{}, res.Err
		}
		out := res.Val.(metricsFetchResult)
		resp := cloneResponse(out.resp)
		resp.Cached = out.fromCache
		return resp, nil
	case <-ctx.Done():
		return VMMetricsResponse{}, ctx.Err()
	}
}

func buildCacheKey(spec cloud.AccountSpec, regionID, vmExternalID, window string) string {
	accountScope := strings.TrimSpace(spec.ID)
	if accountScope == "" {
		accountScope = fmt.Sprintf("%s:%s:%s:%s:%s", spec.Provider, spec.CloudEnv, spec.AccountID, spec.SubscriptionID, spec.ProjectID)
	}
	return fmt.Sprintf("%s|%s|%s|%s|%s", spec.Provider, accountScope, regionID, vmExternalID, window)
}

func parseAccountUUID(raw string) (uuid.UUID, bool) {
	id, err := uuid.Parse(strings.TrimSpace(raw))
	if err != nil || id == uuid.Nil {
		return uuid.Nil, false
	}
	return id, true
}

func defaultMetricUnit(name string) string {
	switch name {
	case cloud.MetricCPUUsage, cloud.MetricMemUsage, cloud.MetricDiskUsage:
		return "%"
	case cloud.MetricDiskReadIOPS, cloud.MetricDiskWriteIOPS:
		return "ops/s"
	default:
		return "B/s"
	}
}

func normalizeResponseSeries(raw []cloud.MetricSeries, includeAzureOptional bool) []cloud.MetricSeries {
	byName := make(map[string]cloud.MetricSeries, len(raw))
	for _, s := range raw {
		name := strings.TrimSpace(s.Name)
		if name == "" {
			continue
		}
		unit := strings.TrimSpace(s.Unit)
		if unit == "" {
			unit = defaultMetricUnit(name)
		}
		existing, exists := byName[name]
		if !exists {
			pts := slices.Clone(s.Points)
			if pts == nil {
				pts = []cloud.MetricPoint{}
			}
			byName[name] = cloud.MetricSeries{
				Name:   name,
				Unit:   unit,
				Points: pts,
			}
			continue
		}
		if len(existing.Points) == 0 && len(s.Points) > 0 {
			existing.Points = slices.Clone(s.Points)
			if existing.Unit == "" {
				existing.Unit = unit
			}
			byName[name] = existing
		}
	}

	coreNames := cloud.CoreMetricNames()
	out := make([]cloud.MetricSeries, 0, len(coreNames)+2)
	for _, name := range coreNames {
		if s, ok := byName[name]; ok {
			sortMetricPoints(s.Points)
			out = append(out, s)
			continue
		}
		out = append(out, cloud.MetricSeries{
			Name:   name,
			Unit:   defaultMetricUnit(name),
			Points: []cloud.MetricPoint{},
		})
	}

	if includeAzureOptional {
		for _, optName := range []string{cloud.MetricMemUsage, cloud.MetricDiskUsage} {
			if s, ok := byName[optName]; ok && len(s.Points) > 0 {
				sortMetricPoints(s.Points)
				out = append(out, s)
			}
		}
	}

	return out
}

func sortMetricPoints(points []cloud.MetricPoint) {
	if len(points) <= 1 {
		return
	}
	sort.Slice(points, func(i, j int) bool {
		return points[i].Timestamp.Before(points[j].Timestamp)
	})
}

func cloneResponse(in VMMetricsResponse) VMMetricsResponse {
	out := in
	out.Series = make([]cloud.MetricSeries, len(in.Series))
	for i, s := range in.Series {
		pts := slices.Clone(s.Points)
		if pts == nil {
			pts = []cloud.MetricPoint{}
		}
		out.Series[i] = cloud.MetricSeries{
			Name:   s.Name,
			Unit:   s.Unit,
			Points: pts,
		}
	}
	return out
}
