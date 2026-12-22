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

package cloud

import (
	"context"
	"fmt"
	"strings"

	"yunion.io/x/cloudmux/pkg/cloudprovider"
	"yunion.io/x/cloudmux/pkg/multicloud/aws"
	"yunion.io/x/cloudmux/pkg/multicloud/azure"
	"yunion.io/x/cloudmux/pkg/multicloud/google"
)

type cloudmuxFactory struct{}

// NewCloudmuxFactory returns the production AdapterFactory backed by selective
// cloudmux drivers (AWS, Azure, GCP) and Azure's region-filtered SKU REST client.
func NewCloudmuxFactory() AdapterFactory {
	return &cloudmuxFactory{}
}

func (f *cloudmuxFactory) Open(ctx context.Context, spec AccountSpec) (ProviderAdapter, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cfg, err := BuildProviderConfig(spec)
	if err != nil {
		return nil, err
	}

	// Upstream cloudmux azure_v2.go currently maps ARM/AAD domains for Public & China only.
	if spec.Provider == ProviderAzure && strings.TrimSpace(spec.CloudEnv) == AzureEnvUSGovernment {
		return nil, fmt.Errorf("azure cloud_env %q is not supported by upstream cloudmux ARM/AAD endpoint table (supported for SDK operations: %s, %s)",
			AzureEnvUSGovernment, AzureEnvPublic, AzureEnvChina)
	}

	provider, err := cloudprovider.GetProvider(cfg)
	if err != nil {
		return nil, fmt.Errorf("open %s provider: %w", spec.Provider, err)
	}

	switch spec.Provider {
	case ProviderAWS:
		return &awsProviderAdapter{provider: provider, spec: spec}, nil
	case ProviderAzure:
		return &azureProviderAdapter{provider: provider, spec: spec}, nil
	case ProviderGoogle:
		return &googleProviderAdapter{provider: provider, spec: spec}, nil
	default:
		return nil, fmt.Errorf("unsupported cloud provider %q", spec.Provider)
	}
}

type awsProviderAdapter struct {
	provider cloudprovider.ICloudProvider
	spec     AccountSpec
}

func (a *awsProviderAdapter) VerifyAndListRegions(ctx context.Context) ([]CloudRegion, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	iregions, err := a.provider.GetIRegions()
	if err != nil {
		return nil, err
	}
	out := make([]CloudRegion, 0, len(iregions))
	for _, ir := range iregions {
		if r, ok := ir.(*aws.SRegion); ok && r.OptInStatus == "not-opted-in" {
			continue
		}
		out = append(out, CloudRegion{
			ID:     ir.GetId(),
			Name:   ir.GetName(),
			Status: "available",
		})
	}
	return out, nil
}

func (a *awsProviderAdapter) Region(regionID string) (RegionAdapter, error) {
	ir, err := a.provider.GetIRegionById(strings.TrimSpace(regionID))
	if err != nil {
		return nil, err
	}
	r, ok := ir.(*aws.SRegion)
	if !ok {
		return nil, fmt.Errorf("unexpected AWS region type %T", ir)
	}
	return &awsRegionAdapter{region: r, regionID: r.RegionId, spec: a.spec}, nil
}

func (a *awsProviderAdapter) GetMetrics(ctx context.Context, req MetricQuery) ([]MetricSeries, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	regionID := strings.TrimSpace(req.RegionID)
	if regionID == "" {
		return nil, fmt.Errorf("aws get metrics requires region_id")
	}
	cwCli, err := newAWSCloudWatchClient(a.spec, regionID)
	if err != nil {
		return nil, err
	}
	return fetchAWSCloudWatchMetrics(ctx, cwCli, req)
}

type azureProviderAdapter struct {
	provider cloudprovider.ICloudProvider
	spec     AccountSpec
}

func (a *azureProviderAdapter) VerifyAndListRegions(ctx context.Context) ([]CloudRegion, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	iregions, err := a.provider.GetIRegions()
	if err != nil {
		return nil, err
	}
	out := make([]CloudRegion, 0, len(iregions))
	for _, ir := range iregions {
		name := ir.GetName()
		if r, ok := ir.(*azure.SRegion); ok && strings.TrimSpace(r.DisplayName) != "" {
			name = r.DisplayName
		}
		out = append(out, CloudRegion{
			ID:     ir.GetId(),
			Name:   name,
			Status: "available",
		})
	}
	return out, nil
}

func (a *azureProviderAdapter) Region(regionID string) (RegionAdapter, error) {
	target := strings.TrimSpace(regionID)
	iregions, err := a.provider.GetIRegions()
	if err != nil {
		return nil, err
	}
	for _, ir := range iregions {
		if strings.EqualFold(ir.GetId(), target) || ir.GetGlobalId() == target {
			r, ok := ir.(*azure.SRegion)
			if !ok {
				return nil, fmt.Errorf("unexpected Azure region type %T", ir)
			}
			return &azureRegionAdapter{region: r, regionID: r.Name, spec: a.spec}, nil
		}
	}
	return nil, fmt.Errorf("azure region %q: %w", regionID, cloudprovider.ErrNotFound)
}

func (a *azureProviderAdapter) GetMetrics(ctx context.Context, req MetricQuery) ([]MetricSeries, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	opts := &cloudprovider.MetricListOptions{
		ResourceType:                     cloudprovider.METRIC_RESOURCE_TYPE_SERVER,
		ResourceId:                       req.VMExternalID,
		RegionExtId:                      req.RegionID,
		StartTime:                        req.StartTime,
		EndTime:                          req.EndTime,
		OsType:                           req.OSType,
		Interval:                         req.IntervalSeconds,
		IsSupportAzureTableStorageMetric: req.IncludeAzureAgentMetrics,
	}
	raw, err := a.provider.GetMetrics(opts)
	if err != nil {
		return nil, err
	}
	return normalizeProviderMetricRates(
		ProviderAzure,
		normalizeMetricSeries(raw, req.MetricNames, req.IncludeAzureAgentMetrics),
		req.IntervalSeconds,
	), nil
}

type googleProviderAdapter struct {
	provider cloudprovider.ICloudProvider
	spec     AccountSpec
}

func (a *googleProviderAdapter) VerifyAndListRegions(ctx context.Context) ([]CloudRegion, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	iregions, err := a.provider.GetIRegions()
	if err != nil {
		return nil, err
	}
	out := make([]CloudRegion, 0, len(iregions))
	for _, ir := range iregions {
		r, ok := ir.(*google.SRegion)
		if !ok || r.Name == "global" || strings.TrimSpace(r.SelfLink) == "" {
			continue
		}
		status := "available"
		if r.Status != "" && !strings.EqualFold(r.Status, "UP") {
			status = "unavailable"
		}
		out = append(out, CloudRegion{
			ID:     r.Name,
			Name:   r.GetName(),
			Status: status,
		})
	}
	return out, nil
}

func (a *googleProviderAdapter) Region(regionID string) (RegionAdapter, error) {
	target := strings.TrimSpace(regionID)
	iregions, err := a.provider.GetIRegions()
	if err != nil {
		return nil, err
	}
	for _, ir := range iregions {
		r, ok := ir.(*google.SRegion)
		if !ok || r.Name == "global" || strings.TrimSpace(r.SelfLink) == "" {
			continue
		}
		if r.Name == target || r.GetGlobalId() == target {
			return &googleRegionAdapter{region: r, regionID: r.Name, spec: a.spec}, nil
		}
	}
	return nil, fmt.Errorf("gcp region %q: %w", regionID, cloudprovider.ErrNotFound)
}

func (a *googleProviderAdapter) GetMetrics(ctx context.Context, req MetricQuery) ([]MetricSeries, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	metricNames := req.MetricNames
	if len(metricNames) == 0 {
		metricNames = CoreMetricNames()
	}

	var allRaw []cloudprovider.MetricValues
	var lastErr error
	var succeeded int

	for _, name := range metricNames {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		mt, ok := cloudmuxMetricTypeForCanonical(name)
		if !ok {
			continue
		}
		opts := &cloudprovider.MetricListOptions{
			ResourceType: cloudprovider.METRIC_RESOURCE_TYPE_SERVER,
			MetricType:   mt,
			ResourceId:   req.VMExternalID,
			RegionExtId:  req.RegionID,
			StartTime:    req.StartTime,
			EndTime:      req.EndTime,
			OsType:       req.OSType,
			Interval:     req.IntervalSeconds,
		}
		mvs, err := a.provider.GetMetrics(opts)
		if err != nil {
			if IsThrottleError(err) {
				return nil, err
			}
			lastErr = err
			continue
		}
		succeeded++
		for _, mv := range mvs {
			if req.VMExternalID == "" || mv.Id == req.VMExternalID {
				allRaw = append(allRaw, mv)
			}
		}
	}

	if succeeded == 0 && lastErr != nil {
		return nil, lastErr
	}
	return normalizeProviderMetricRates(
		ProviderGoogle,
		normalizeMetricSeries(allRaw, metricNames, false),
		req.IntervalSeconds,
	), nil
}
