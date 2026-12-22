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
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"yunion.io/x/cloudmux/pkg/cloudprovider"
	"yunion.io/x/cloudmux/pkg/multicloud/azure"
)

const (
	azureSkuAPIVersion                 = "2021-07-01"
	azureVMInstanceViewAPIVersion      = "2023-03-01"
	azureComputeAPIVersion             = "2023-03-01"
	azureDiskAPIVersion                = "2023-04-02"
	azureResourceGroupAPIVersion       = "2021-04-01"
	azureNetworkAPIVersion             = "2023-05-01"
	azureMarketplaceOrderingAPIVersion = "2021-01-01"
	azureSubscriptionsAPIVersion       = "2022-12-01"
	defaultAzurePollInterval           = 2 * time.Second
	azureImageProbeTimeout             = 15 * time.Second
)

// AzureRestConfig configures direct ARM REST requests for region-filtered Azure SKU,
// Marketplace image, networking, and VM operations.
type AzureRestConfig struct {
	CloudEnv       string
	TenantID       string
	SubscriptionID string
	ClientID       string
	ClientSecret   string
	ProxyURL       string
	BaseURL        string
	TokenURL       string
	HTTPClient     *http.Client
	PollInterval   time.Duration
}

// AzureEndpointsForEnv maps Cloudex Azure environment identifiers to their AAD
// OAuth2 authority base URL and ARM resource manager base URL.
func AzureEndpointsForEnv(cloudEnv string) (authBase string, armBase string, err error) {
	env := strings.TrimSpace(cloudEnv)
	if env == "" {
		env = AzureEnvPublic
	}
	switch env {
	case AzureEnvPublic:
		return "https://login.microsoftonline.com", "https://management.azure.com", nil
	case AzureEnvChina:
		return "https://login.chinacloudapi.cn", "https://management.chinacloudapi.cn", nil
	case AzureEnvUSGovernment:
		return "https://login.microsoftonline.us", "https://management.usgovcloudapi.net", nil
	default:
		return "", "", fmt.Errorf("invalid azure cloud_env %q", cloudEnv)
	}
}

type azureTokenResponse struct {
	TokenType   string `json:"token_type"`
	AccessToken string `json:"access_token"`
	Error       string `json:"error"`
	ErrorDesc   string `json:"error_description"`
}

type azureSkuListResponse struct {
	Value    []azureResourceSku `json:"value"`
	NextLink string             `json:"nextLink"`
}

type azureResourceSku struct {
	ResourceType string               `json:"resourceType"`
	Name         string               `json:"name"`
	Tier         string               `json:"tier"`
	Size         string               `json:"size"`
	Family       string               `json:"family"`
	Locations    []string             `json:"locations"`
	LocationInfo []azureSkuLocInfo    `json:"locationInfo"`
	Capabilities []azureSkuCapability `json:"capabilities"`
	Restrictions []azureSkuRestr      `json:"restrictions"`
}

type azureSkuLocInfo struct {
	Location string   `json:"location"`
	Zones    []string `json:"zones"`
}

type azureSkuCapability struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type azureSkuRestr struct {
	Type            string   `json:"type"`
	ReasonCode      string   `json:"reasonCode"`
	Values          []string `json:"values"`
	RestrictionInfo struct {
		Locations []string `json:"locations"`
		Zones     []string `json:"zones"`
	} `json:"restrictionInfo"`
}

// FetchAzureRegionSkus retrieves VM SKUs for a single Azure region using
// ARM `Microsoft.Compute/skus?api-version=2021-07-01&$filter=location eq '<region>'`,
// following `nextLink` pagination, filtering to `resourceType == "virtualMachines"`,
// and excluding SKUs marked `NotAvailableForSubscription`.
func FetchAzureRegionSkus(ctx context.Context, cfg AzureRestConfig, region string) ([]CloudSku, error) {
	region = strings.TrimSpace(region)
	if region == "" {
		return nil, errors.New("azure region is required")
	}

	q := url.Values{}
	q.Set("api-version", azureSkuAPIVersion)
	q.Set("$filter", fmt.Sprintf("location eq '%s'", strings.ReplaceAll(region, "'", "''")))
	relPath := fmt.Sprintf("/subscriptions/%s/providers/Microsoft.Compute/skus?%s",
		url.PathEscape(strings.TrimSpace(cfg.SubscriptionID)), q.Encode())

	var skus []CloudSku
	err := runAzureRestPaginatedGET(ctx, cfg, relPath, "sku", func(body []byte) (string, error) {
		var payload azureSkuListResponse
		if err := json.Unmarshal(body, &payload); err != nil {
			return "", fmt.Errorf("decode azure sku response: %w", err)
		}
		for _, item := range payload.Value {
			if !strings.EqualFold(item.ResourceType, "virtualMachines") {
				continue
			}
			if isAzureSkuUnavailableForRegion(item, region) {
				continue
			}
			skus = append(skus, mapAzureRestSku(region, item))
		}
		return payload.NextLink, nil
	})
	if err != nil {
		return nil, err
	}
	return skus, nil
}

type azureVMStatusListResponse struct {
	Value    []azureVMStatusItem `json:"value"`
	NextLink string              `json:"nextLink"`
}

type azureVMStatusItem struct {
	ID         string   `json:"id"`
	Location   string   `json:"location"`
	Zones      []string `json:"zones"`
	Properties struct {
		InstanceView *azure.VirtualMachineInstanceView `json:"instanceView"`
	} `json:"properties"`
}

// AzureSubscriptionInfo describes an Azure subscription returned by ARM subscription discovery.
type AzureSubscriptionInfo struct {
	SubscriptionID string `json:"subscription_id"`
	DisplayName    string `json:"display_name"`
	State          string `json:"state"`
	TenantID       string `json:"tenant_id,omitempty"`
}

type azureSubscriptionListResponse struct {
	Value []struct {
		SubscriptionID string `json:"subscriptionId"`
		DisplayName    string `json:"displayName"`
		State          string `json:"state"`
		TenantID       string `json:"tenantId"`
	} `json:"value"`
	NextLink string `json:"nextLink"`
}

// DiscoverAzureSubscriptions lists Azure subscriptions accessible to the provided service principal
// (TenantID + ClientID + ClientSecret) without requiring a pre-known SubscriptionID.
func DiscoverAzureSubscriptions(ctx context.Context, cfg AzureRestConfig) ([]AzureSubscriptionInfo, error) {
	if strings.TrimSpace(cfg.TenantID) == "" ||
		strings.TrimSpace(cfg.ClientID) == "" ||
		strings.TrimSpace(cfg.ClientSecret) == "" {
		return nil, errors.New("azure tenant_id, client_id, and client_secret are required")
	}

	authBase, armBase, err := AzureEndpointsForEnv(cfg.CloudEnv)
	if err != nil {
		return nil, err
	}

	httpClient, err := buildAzureRestHTTPClient(cfg)
	if err != nil {
		return nil, err
	}

	tokenURL := strings.TrimSpace(cfg.TokenURL)
	if tokenURL == "" {
		tokenURL = fmt.Sprintf("%s/%s/oauth2/token?api-version=1.0", authBase, url.PathEscape(strings.TrimSpace(cfg.TenantID)))
	}

	bearerToken, err := fetchAzureBearerToken(ctx, httpClient, tokenURL, cfg.ClientID, cfg.ClientSecret, armBase)
	if err != nil {
		return nil, err
	}

	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = armBase
	}
	parsedBase, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid azure base URL: %w", err)
	}

	sess := &azureRestSession{
		client:      httpClient,
		bearerToken: bearerToken,
		baseURL:     baseURL,
		parsedBase:  parsedBase,
	}

	q := url.Values{}
	q.Set("api-version", azureSubscriptionsAPIVersion)
	nextURL := sess.baseURL + "/subscriptions?" + q.Encode()

	const maxPages = 50
	visited := make(map[string]struct{})
	seen := make(map[string]struct{})
	var subs []AzureSubscriptionInfo

	for page := 0; nextURL != "" && page < maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if _, dup := visited[nextURL]; dup {
			break
		}
		visited[nextURL] = struct{}{}

		statusCode, _, body, err := sess.doJSON(ctx, http.MethodGet, nextURL, nil, "subscriptions")
		if err != nil {
			return nil, err
		}
		if statusCode >= 400 {
			return nil, azureRESTAPIError("subscriptions", statusCode, body)
		}

		var payload azureSubscriptionListResponse
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, fmt.Errorf("decode azure subscriptions response: %w", err)
		}
		for _, item := range payload.Value {
			subID := strings.TrimSpace(item.SubscriptionID)
			if subID == "" {
				continue
			}
			key := strings.ToLower(subID)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			display := strings.TrimSpace(item.DisplayName)
			if display == "" {
				display = subID
			}
			subs = append(subs, AzureSubscriptionInfo{
				SubscriptionID: subID,
				DisplayName:    display,
				State:          strings.TrimSpace(item.State),
				TenantID:       strings.TrimSpace(item.TenantID),
			})
		}

		nextURL, err = resolveAzureNextLink(sess.parsedBase, payload.NextLink)
		if err != nil {
			return nil, err
		}
	}

	sort.Slice(subs, func(i, j int) bool {
		iEnabled := strings.EqualFold(subs[i].State, "Enabled")
		jEnabled := strings.EqualFold(subs[j].State, "Enabled")
		if iEnabled != jEnabled {
			return iEnabled
		}
		if !strings.EqualFold(subs[i].DisplayName, subs[j].DisplayName) {
			return strings.ToLower(subs[i].DisplayName) < strings.ToLower(subs[j].DisplayName)
		}
		return subs[i].SubscriptionID < subs[j].SubscriptionID
	})

	return subs, nil
}

// ListAzureSubscriptionVMsREST paginates subscription-wide Azure Compute VMs via ARM REST
// (`/subscriptions/{sub}/providers/Microsoft.Compute/virtualMachines?api-version=2023-03-01`),
// returning all VMs across running, stopped, and deallocated states, deduplicated by lowercased ARM ID.
func ListAzureSubscriptionVMsREST(ctx context.Context, cfg AzureRestConfig) ([]azure.SInstance, error) {
	q := url.Values{}
	q.Set("api-version", azureComputeAPIVersion)
	relPath := fmt.Sprintf("/subscriptions/%s/providers/Microsoft.Compute/virtualMachines?%s",
		url.PathEscape(strings.TrimSpace(cfg.SubscriptionID)), q.Encode())

	seen := make(map[string]struct{})
	var vms []azure.SInstance
	err := runAzureRestPaginatedGET(ctx, cfg, relPath, "subscription vms", func(body []byte) (string, error) {
		var payload azureRestVMListResponse
		if err := json.Unmarshal(body, &payload); err != nil {
			return "", fmt.Errorf("decode azure subscription vms response: %w", err)
		}
		for _, item := range payload.Value {
			key := strings.ToLower(strings.TrimSpace(item.ID))
			if key == "" {
				continue
			}
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			vms = append(vms, item.toAzureSInstance())
		}
		return payload.NextLink, nil
	})
	if err != nil {
		return nil, err
	}
	return vms, nil
}

// ListAzureSubscriptionVMCountsByRegionREST fetches subscription-wide VMs in one paginated ARM call
// and returns VM counts keyed by NormalizeAzureLocationKey(location) across all power states.
func ListAzureSubscriptionVMCountsByRegionREST(ctx context.Context, cfg AzureRestConfig) (map[string]int, error) {
	vms, err := ListAzureSubscriptionVMsREST(ctx, cfg)
	if err != nil {
		return nil, err
	}
	counts := make(map[string]int)
	for i := range vms {
		locKey := NormalizeAzureLocationKey(vms[i].Location)
		if locKey == "" {
			continue
		}
		counts[locKey]++
	}
	return counts, nil
}

type azureFlexInt32 string

func (a *azureFlexInt32) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*a = ""
		return nil
	}
	if strings.HasPrefix(trimmed, `"`) {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		*a = azureFlexInt32(strings.TrimSpace(s))
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(data, &n); err != nil {
		return err
	}
	*a = azureFlexInt32(n.String())
	return nil
}

type azureFlexTime struct {
	time.Time
}

func (a *azureFlexTime) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" || trimmed == `""` {
		a.Time = time.Time{}
		return nil
	}
	var t time.Time
	if err := json.Unmarshal(data, &t); err != nil {
		return err
	}
	a.Time = t
	return nil
}

type azureRestVMListResponse struct {
	Value    []azureRestVMItem `json:"value"`
	NextLink string            `json:"nextLink"`
}

type azureRestVMItem struct {
	ID         string                     `json:"id"`
	Name       string                     `json:"name"`
	Type       string                     `json:"type"`
	Location   string                     `json:"location"`
	Tags       map[string]string          `json:"tags"`
	Resources  []azure.SExtensionResource `json:"resources"`
	Properties struct {
		ProvisioningState string                            `json:"provisioningState"`
		InstanceView      *azure.VirtualMachineInstanceView `json:"instanceView"`
		DomainName        *azure.DomainName                 `json:"domainName"`
		HardwareProfile   azure.HardwareProfile             `json:"hardwareProfile"`
		NetworkProfile    azure.NetworkProfile              `json:"networkProfile"`
		StorageProfile    struct {
			ImageReference azure.ImageReference `json:"imageReference"`
			OsDisk         struct {
				OsType       string                       `json:"osType"`
				Caching      string                       `json:"caching"`
				Name         string                       `json:"name"`
				DiskSizeGB   azureFlexInt32               `json:"diskSizeGB"`
				ManagedDisk  *azure.ManagedDiskParameters `json:"managedDisk"`
				CreateOption string                       `json:"createOption"`
				Vhd          *azure.VirtualHardDisk       `json:"vhd"`
			} `json:"osDisk"`
			DataDisks []struct {
				Lun          int32                        `json:"lun"`
				Name         string                       `json:"name"`
				DiskName     string                       `json:"diskName"`
				Vhd          *azure.VirtualHardDisk       `json:"vhd"`
				Caching      string                       `json:"caching"`
				DiskSizeGB   azureFlexInt32               `json:"diskSizeGB"`
				CreateOption string                       `json:"createOption"`
				ManagedDisk  *azure.ManagedDiskParameters `json:"managedDisk"`
				VhdUri       string                       `json:"vhdUri"`
			} `json:"dataDisks"`
		} `json:"storageProfile"`
		DebugProfile *azure.DebugProfile `json:"debugProfile"`
		OsProfile    azure.OsProfile     `json:"osProfile"`
		VmId         string              `json:"vmId"`
		TimeCreated  azureFlexTime       `json:"timeCreated"`
	} `json:"properties"`
}

func (item azureRestVMItem) toAzureSInstance() azure.SInstance {
	var dataDisks []azure.SDataDisk
	if len(item.Properties.StorageProfile.DataDisks) > 0 {
		dataDisks = make([]azure.SDataDisk, 0, len(item.Properties.StorageProfile.DataDisks))
		for _, dd := range item.Properties.StorageProfile.DataDisks {
			dataDisks = append(dataDisks, azure.SDataDisk{
				Lun:          dd.Lun,
				Name:         dd.Name,
				DiskName:     dd.DiskName,
				Vhd:          dd.Vhd,
				Caching:      dd.Caching,
				DiskSizeGB:   azure.TAzureInt32(dd.DiskSizeGB),
				CreateOption: dd.CreateOption,
				ManagedDisk:  dd.ManagedDisk,
				VhdUri:       dd.VhdUri,
			})
		}
	}
	return azure.SInstance{
		AzureTags: azure.AzureTags{
			Tags: item.Tags,
		},
		ID:        item.ID,
		Name:      item.Name,
		Type:      item.Type,
		Location:  item.Location,
		Resources: item.Resources,
		Properties: azure.VirtualMachineProperties{
			ProvisioningState: item.Properties.ProvisioningState,
			InstanceView:      item.Properties.InstanceView,
			DomainName:        item.Properties.DomainName,
			HardwareProfile:   item.Properties.HardwareProfile,
			NetworkProfile:    item.Properties.NetworkProfile,
			StorageProfile: azure.StorageProfile{
				ImageReference: item.Properties.StorageProfile.ImageReference,
				OsDisk: azure.SOsDisk{
					OsType:       item.Properties.StorageProfile.OsDisk.OsType,
					Caching:      item.Properties.StorageProfile.OsDisk.Caching,
					Name:         item.Properties.StorageProfile.OsDisk.Name,
					DiskSizeGB:   azure.TAzureInt32(item.Properties.StorageProfile.OsDisk.DiskSizeGB),
					ManagedDisk:  item.Properties.StorageProfile.OsDisk.ManagedDisk,
					CreateOption: item.Properties.StorageProfile.OsDisk.CreateOption,
					Vhd:          item.Properties.StorageProfile.OsDisk.Vhd,
				},
				DataDisks: dataDisks,
			},
			DebugProfile: item.Properties.DebugProfile,
			OsProfile:    item.Properties.OsProfile,
			VmId:         item.Properties.VmId,
			TimeCreated:  item.Properties.TimeCreated.Time,
		},
	}
}

// FetchAzureRegionVMInstanceViews batch-fetches VM instance views (including
// PowerState statuses) via ARM `virtualMachines?api-version=2023-03-01&statusOnly=true`
// so ListVMs does not emit N+1 GetInstance calls or misreport stopped/deallocated VMs.
func FetchAzureRegionVMInstanceViews(ctx context.Context, cfg AzureRestConfig, region string) (map[string]*azure.VirtualMachineInstanceView, error) {
	views, _, err := FetchAzureRegionVMViewsAndZones(ctx, cfg, region)
	return views, err
}

// FetchAzureRegionVMViewsAndZones batch-fetches both VM instance views and top-level
// availability zones via ARM `virtualMachines?api-version=2023-03-01&statusOnly=true`.
func FetchAzureRegionVMViewsAndZones(ctx context.Context, cfg AzureRestConfig, region string) (map[string]*azure.VirtualMachineInstanceView, map[string][]string, error) {
	region = strings.TrimSpace(region)
	if region == "" {
		return nil, nil, errors.New("azure region is required")
	}
	target := normalizeAzureLocationKey(region)

	q := url.Values{}
	q.Set("api-version", azureVMInstanceViewAPIVersion)
	q.Set("statusOnly", "true")
	relPath := fmt.Sprintf("/subscriptions/%s/providers/Microsoft.Compute/virtualMachines?%s",
		url.PathEscape(strings.TrimSpace(cfg.SubscriptionID)), q.Encode())

	views := make(map[string]*azure.VirtualMachineInstanceView)
	zones := make(map[string][]string)
	err := runAzureRestPaginatedGET(ctx, cfg, relPath, "vm instanceView", func(body []byte) (string, error) {
		var payload azureVMStatusListResponse
		if err := json.Unmarshal(body, &payload); err != nil {
			return "", fmt.Errorf("decode azure vm status response: %w", err)
		}
		for _, item := range payload.Value {
			if item.ID == "" {
				continue
			}
			if item.Location != "" && normalizeAzureLocationKey(item.Location) != target {
				continue
			}
			key := strings.ToLower(item.ID)
			if item.Properties.InstanceView != nil {
				views[key] = item.Properties.InstanceView
			}
			if len(item.Zones) > 0 {
				zones[key] = append([]string(nil), item.Zones...)
			}
		}
		return payload.NextLink, nil
	})
	if err != nil {
		return nil, nil, err
	}
	return views, zones, nil
}

// FetchAzureVMZonesREST retrieves the availability zones array for a single Azure VM by ARM ID.
func FetchAzureVMZonesREST(ctx context.Context, cfg AzureRestConfig, armVMID string) ([]string, error) {
	armVMID = strings.TrimSpace(armVMID)
	if armVMID == "" {
		return nil, nil
	}
	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return nil, err
	}
	vmURL := sess.baseURL + "/" + strings.TrimLeft(armVMID, "/") + "?api-version=" + url.QueryEscape(azureComputeAPIVersion)
	statusCode, _, body, err := sess.doJSON(ctx, http.MethodGet, vmURL, nil, "vm zones")
	if err != nil {
		return nil, err
	}
	if statusCode >= 400 {
		return nil, azureRESTAPIError("vm zones", statusCode, body)
	}
	var payload struct {
		Zones []string `json:"zones"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decode azure vm zones: %w", err)
	}
	return payload.Zones, nil
}

type azureRestSession struct {
	client         *http.Client
	bearerToken    string
	baseURL        string
	parsedBase     *url.URL
	subscriptionID string
	pollInterval   time.Duration
}

func initAzureRestSession(ctx context.Context, cfg AzureRestConfig) (*azureRestSession, error) {
	subID := strings.TrimSpace(cfg.SubscriptionID)
	if strings.TrimSpace(cfg.TenantID) == "" || subID == "" ||
		strings.TrimSpace(cfg.ClientID) == "" || strings.TrimSpace(cfg.ClientSecret) == "" {
		return nil, errors.New("azure tenant_id, subscription_id, client_id, and client_secret are required")
	}

	authBase, armBase, err := AzureEndpointsForEnv(cfg.CloudEnv)
	if err != nil {
		return nil, err
	}

	httpClient, err := buildAzureRestHTTPClient(cfg)
	if err != nil {
		return nil, err
	}

	tokenURL := strings.TrimSpace(cfg.TokenURL)
	if tokenURL == "" {
		tokenURL = fmt.Sprintf("%s/%s/oauth2/token?api-version=1.0", authBase, url.PathEscape(strings.TrimSpace(cfg.TenantID)))
	}

	bearerToken, err := fetchAzureBearerToken(ctx, httpClient, tokenURL, cfg.ClientID, cfg.ClientSecret, armBase)
	if err != nil {
		return nil, err
	}

	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = armBase
	}
	parsedBase, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid azure base URL: %w", err)
	}

	pollInterval := cfg.PollInterval
	if pollInterval <= 0 {
		pollInterval = defaultAzurePollInterval
	}

	return &azureRestSession{
		client:         httpClient,
		bearerToken:    bearerToken,
		baseURL:        baseURL,
		parsedBase:     parsedBase,
		subscriptionID: subID,
		pollInterval:   pollInterval,
	}, nil
}

func (s *azureRestSession) doJSON(
	ctx context.Context,
	method string,
	fullURL string,
	payload any,
	label string,
) (int, http.Header, []byte, error) {
	var bodyReader io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, nil, fmt.Errorf("encode azure %s request: %w", label, err)
		}
		bodyReader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("build azure %s request: %w", label, err)
	}
	req.Header.Set("Authorization", s.bearerToken)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("azure %s request failed: %w", label, err)
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	resp.Body.Close()
	if readErr != nil {
		return resp.StatusCode, resp.Header, nil, fmt.Errorf("read azure %s response: %w", label, readErr)
	}
	return resp.StatusCode, resp.Header, body, nil
}

func azureRESTAPIError(label string, statusCode int, body []byte) error {
	snippet := strings.TrimSpace(string(body))
	if len(snippet) > 1024 {
		snippet = snippet[:1024]
	}
	if statusCode == http.StatusTooManyRequests {
		return fmt.Errorf("azure %s api %w (status %d): %s", label, cloudprovider.ErrTooManyRequests, statusCode, snippet)
	}
	return fmt.Errorf("azure %s api status %d: %s", label, statusCode, snippet)
}

func (s *azureRestSession) pollOperation(ctx context.Context, resourceURL, asyncOpHeader, label string) error {
	var pollURL string
	useAsyncOp := false
	if strings.TrimSpace(asyncOpHeader) != "" {
		resolved, err := resolveAzureNextLink(s.parsedBase, asyncOpHeader)
		if err != nil {
			return err
		}
		pollURL = resolved
		useAsyncOp = true
	} else {
		pollURL = resourceURL
	}

	const maxPolls = 180
	for i := 0; i < maxPolls; i++ {
		if err := waitUntilCanceledOrInterval(ctx, s.pollInterval); err != nil {
			return err
		}
		statusCode, _, body, err := s.doJSON(ctx, http.MethodGet, pollURL, nil, label+" poll")
		if err != nil {
			return err
		}
		if statusCode >= 400 {
			return azureRESTAPIError(label+" poll", statusCode, body)
		}
		if useAsyncOp {
			var op struct {
				Status string          `json:"status"`
				Error  json.RawMessage `json:"error"`
			}
			if err := json.Unmarshal(body, &op); err != nil {
				return fmt.Errorf("decode azure %s async operation: %w", label, err)
			}
			switch strings.ToLower(strings.TrimSpace(op.Status)) {
			case "succeeded":
				return nil
			case "failed", "canceled", "cancelled":
				detail := strings.TrimSpace(string(op.Error))
				if detail == "" {
					detail = strings.TrimSpace(string(body))
				}
				return fmt.Errorf("azure %s %s: %s", label, op.Status, detail)
			}
		} else {
			var res struct {
				Properties struct {
					ProvisioningState string `json:"provisioningState"`
				} `json:"properties"`
			}
			if err := json.Unmarshal(body, &res); err != nil {
				return fmt.Errorf("decode azure %s poll response: %w", label, err)
			}
			switch strings.ToLower(strings.TrimSpace(res.Properties.ProvisioningState)) {
			case "succeeded":
				return nil
			case "failed", "canceled", "cancelled":
				return fmt.Errorf("azure %s %s: %s", label, res.Properties.ProvisioningState, strings.TrimSpace(string(body)))
			}
		}
	}
	return fmt.Errorf("azure %s timed out waiting for Succeeded state", label)
}

func (s *azureRestSession) pollDeleteOperation(ctx context.Context, resourceURL string, headers http.Header, label string) error {
	if asyncOp := strings.TrimSpace(headers.Get("Azure-AsyncOperation")); asyncOp != "" {
		return s.pollOperation(ctx, resourceURL, asyncOp, label)
	}

	locHeader := strings.TrimSpace(headers.Get("Location"))
	useLocation := false
	pollURL := resourceURL
	if locHeader != "" {
		resolved, err := resolveAzureNextLink(s.parsedBase, locHeader)
		if err != nil {
			return err
		}
		pollURL = resolved
		useLocation = true
	}

	const maxPolls = 180
	for i := 0; i < maxPolls; i++ {
		if err := waitUntilCanceledOrInterval(ctx, s.pollInterval); err != nil {
			return err
		}
		statusCode, _, body, err := s.doJSON(ctx, http.MethodGet, pollURL, nil, label+" poll")
		if err != nil {
			return err
		}
		if statusCode == http.StatusNotFound {
			return nil
		}
		if useLocation {
			if statusCode == http.StatusAccepted {
				continue
			}
			if statusCode == http.StatusOK || statusCode == http.StatusNoContent {
				return nil
			}
		}
		if statusCode >= 400 {
			return azureRESTAPIError(label+" poll", statusCode, body)
		}
	}
	return fmt.Errorf("azure %s timed out waiting for deletion", label)
}

func (s *azureRestSession) getPaginated(
	ctx context.Context,
	relativePathAndQuery string,
	label string,
	onPage func(body []byte) (nextLink string, err error),
) error {
	nextURL := s.baseURL + relativePathAndQuery
	const maxPages = 200
	visited := make(map[string]struct{})

	for page := 0; nextURL != "" && page < maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, dup := visited[nextURL]; dup {
			break
		}
		visited[nextURL] = struct{}{}

		statusCode, _, body, err := s.doJSON(ctx, http.MethodGet, nextURL, nil, label)
		if err != nil {
			return err
		}
		if statusCode >= 400 {
			return azureRESTAPIError(label, statusCode, body)
		}

		rawNext, err := onPage(body)
		if err != nil {
			return err
		}
		nextURL, err = resolveAzureNextLink(s.parsedBase, rawNext)
		if err != nil {
			return err
		}
	}

	return nil
}

func runAzureRestPaginatedGET(
	ctx context.Context,
	cfg AzureRestConfig,
	relativePathAndQuery string,
	label string,
	onPage func(body []byte) (nextLink string, err error),
) error {
	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return err
	}
	return sess.getPaginated(ctx, relativePathAndQuery, label, onPage)
}

func buildAzureRestHTTPClient(cfg AzureRestConfig) (*http.Client, error) {
	if cfg.HTTPClient != nil {
		return cfg.HTTPClient, nil
	}
	proxyFunc, err := parseProxyFunc(cfg.ProxyURL)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = proxyFunc
	return &http.Client{
		Timeout:   30 * time.Second,
		Transport: transport,
	}, nil
}

func fetchAzureBearerToken(ctx context.Context, client *http.Client, tokenURL, clientID, clientSecret, resource string) (string, error) {
	form := url.Values{}
	form.Set("grant_type", "client_credentials")
	form.Set("client_id", strings.TrimSpace(clientID))
	form.Set("client_secret", clientSecret)
	form.Set("resource", resource)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("build azure token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("azure token request failed: %w", err)
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if readErr != nil {
		return "", fmt.Errorf("read azure token response: %w", readErr)
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		return "", fmt.Errorf("azure token api %w (status %d)", cloudprovider.ErrTooManyRequests, resp.StatusCode)
	}

	var tok azureTokenResponse
	if err := json.Unmarshal(body, &tok); err != nil {
		return "", fmt.Errorf("decode azure token response (status %d): %w", resp.StatusCode, err)
	}
	if resp.StatusCode >= 400 || tok.Error != "" || tok.AccessToken == "" {
		errCode := tok.Error
		if errCode == "" {
			errCode = fmt.Sprintf("status_%d", resp.StatusCode)
		}
		return "", fmt.Errorf("azure oauth2 token failed (%s)", errCode)
	}

	tokenType := strings.TrimSpace(tok.TokenType)
	if tokenType == "" {
		tokenType = "Bearer"
	}
	return tokenType + " " + tok.AccessToken, nil
}

func resolveAzureNextLink(base *url.URL, rawNext string) (string, error) {
	rawNext = strings.TrimSpace(rawNext)
	if rawNext == "" {
		return "", nil
	}
	if base == nil {
		return "", errors.New("azure base URL is required")
	}
	parsedNext, err := url.Parse(rawNext)
	if err != nil {
		return "", fmt.Errorf("invalid azure nextLink: %w", err)
	}
	resolved := base.ResolveReference(parsedNext)
	if resolved.Scheme != base.Scheme || !strings.EqualFold(resolved.Host, base.Host) {
		return "", fmt.Errorf("azure nextLink origin %q does not match ARM origin %q", resolved.Scheme+"://"+resolved.Host, base.Scheme+"://"+base.Host)
	}
	if resolved.User != nil {
		return "", errors.New("azure nextLink must not contain userinfo")
	}
	return resolved.String(), nil
}

// NormalizeAzureLocationKey normalizes Azure region identifiers and ARM location strings
// (e.g., "East US", "eastus") into a lowercase spaceless comparison key.
func NormalizeAzureLocationKey(loc string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(loc), " ", ""))
}

func normalizeAzureLocationKey(loc string) string {
	return NormalizeAzureLocationKey(loc)
}

func locationsContainAzureTarget(locs []string, target string) bool {
	for _, loc := range locs {
		if normalizeAzureLocationKey(loc) == target {
			return true
		}
	}
	return false
}

func azureValuesOverlapZones(values, zones []string) bool {
	if len(values) == 0 || len(zones) == 0 {
		return false
	}
	zset := make(map[string]struct{}, len(zones))
	for _, z := range zones {
		zset[strings.TrimSpace(z)] = struct{}{}
	}
	for _, v := range values {
		if _, ok := zset[strings.TrimSpace(v)]; ok {
			return true
		}
	}
	return false
}

func isAzureSkuUnavailableForRegion(item azureResourceSku, region string) bool {
	target := normalizeAzureLocationKey(region)
	var restrictedZones map[string]struct{}

	for _, r := range item.Restrictions {
		if !strings.EqualFold(r.ReasonCode, "NotAvailableForSubscription") {
			continue
		}
		if strings.EqualFold(r.Type, "Zone") && len(r.RestrictionInfo.Zones) > 0 {
			if len(r.RestrictionInfo.Locations) > 0 && !locationsContainAzureTarget(r.RestrictionInfo.Locations, target) {
				continue
			}
			if len(r.RestrictionInfo.Locations) == 0 && len(r.Values) > 0 &&
				!azureValuesOverlapZones(r.Values, r.RestrictionInfo.Zones) &&
				!locationsContainAzureTarget(r.Values, target) {
				continue
			}
			if restrictedZones == nil {
				restrictedZones = make(map[string]struct{})
			}
			for _, z := range r.RestrictionInfo.Zones {
				restrictedZones[strings.TrimSpace(z)] = struct{}{}
			}
			continue
		}

		// Location-level (or unspecified) NotAvailableForSubscription restriction.
		locations := append([]string(nil), r.Values...)
		locations = append(locations, r.RestrictionInfo.Locations...)
		if len(locations) == 0 {
			return true
		}
		if locationsContainAzureTarget(locations, target) {
			return true
		}
	}

	if len(restrictedZones) == 0 {
		return false
	}

	for _, li := range item.LocationInfo {
		if normalizeAzureLocationKey(li.Location) != target {
			continue
		}
		if len(li.Zones) == 0 {
			return false
		}
		for _, z := range li.Zones {
			if _, blocked := restrictedZones[strings.TrimSpace(z)]; !blocked {
				return false
			}
		}
		return true
	}
	return false
}

func mapAzureRestSku(region string, item azureResourceSku) CloudSku {
	var vcpu int
	var memoryMB int
	cpuArch := "x86_64"
	caps := make(map[string]string, len(item.Capabilities))

	for _, c := range item.Capabilities {
		caps[c.Name] = c.Value
		switch c.Name {
		case "vCPUs":
			if n, err := strconv.Atoi(strings.TrimSpace(c.Value)); err == nil {
				vcpu = n
			}
		case "MemoryGB":
			if gb, err := strconv.ParseFloat(strings.TrimSpace(c.Value), 64); err == nil {
				memoryMB = int(math.Round(gb * 1024))
			}
		case "CpuArchitectureType":
			switch strings.ToLower(strings.TrimSpace(c.Value)) {
			case "arm64":
				cpuArch = "arm64"
			case "x64", "x86_64":
				cpuArch = "x86_64"
			default:
				if strings.TrimSpace(c.Value) != "" {
					cpuArch = strings.ToLower(strings.TrimSpace(c.Value))
				}
			}
		}
	}

	var zones []string
	target := normalizeAzureLocationKey(region)
	zoneSeen := make(map[string]struct{})
	for _, li := range item.LocationInfo {
		if normalizeAzureLocationKey(li.Location) == target {
			for _, z := range li.Zones {
				trimmed := strings.TrimSpace(z)
				if trimmed == "" {
					continue
				}
				if _, ok := zoneSeen[trimmed]; ok {
					continue
				}
				zoneSeen[trimmed] = struct{}{}
				zones = append(zones, trimmed)
			}
		}
	}
	sort.Strings(zones)
	zoneSummary := ""
	if len(zones) > 0 {
		zoneSummary = "Zone " + strings.Join(zones, ", ")
	}

	return CloudSku{
		Name:               item.Name,
		InstanceTypeFamily: item.Family,
		RegionID:           region,
		ZoneID:             zoneSummary,
		VCPU:               vcpu,
		MemoryMB:           memoryMB,
		CPUArch:            cpuArch,
		Status:             "available",
		Metadata: map[string]any{
			"tier":         item.Tier,
			"size":         item.Size,
			"zones":        zones,
			"capabilities": caps,
		},
	}
}

func sanitizeAzureVNetRegion(region string) string {
	lower := strings.ToLower(strings.TrimSpace(region))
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
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "default"
	}
	return out
}

func azureDefaultVNetName(region string) string {
	return fmt.Sprintf("cloudex-%s-vnet", sanitizeAzureVNetRegion(region))
}

func sanitizeAzureRGSegment(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	prevDash := false
	for _, r := range trimmed {
		isAllowed := (r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') ||
			r == '_' || r == '.' || r == '-' || r == '(' || r == ')'
		if isAllowed {
			if r == '-' {
				if prevDash || b.Len() == 0 {
					continue
				}
				prevDash = true
			} else {
				prevDash = false
			}
			b.WriteRune(r)
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	out := strings.TrimRight(strings.Trim(b.String(), "-"), ".-")
	out = strings.TrimLeft(out, "-.")
	return out
}

func sanitizeAzureRGName(raw string) string {
	seg := sanitizeAzureRGSegment(raw)
	if seg == "" {
		return ""
	}
	if len(seg) > 90 {
		seg = seg[:90]
	}
	return strings.TrimRight(seg, ".")
}

// BuildDedicatedAzureRGName formats an Azure-compliant per-VM dedicated resource
// group name (`rg-<sanitized-vmName>`), keeping only [A-Za-z0-9_.-()], collapsing
// consecutive hyphens, stripping trailing '.', truncating to <= 90 chars without
// ending in '.', and falling back to "rg-vm".
func BuildDedicatedAzureRGName(vmName string) string {
	seg := sanitizeAzureRGSegment(vmName)
	if seg == "" {
		return "rg-vm"
	}
	full := "rg-" + seg
	if len(full) > 90 {
		full = full[:90]
	}
	full = strings.TrimRight(full, ".")
	if full == "" || full == "rg-" || full == "rg" {
		return "rg-vm"
	}
	return full
}

func sanitizeAzureChildPrefix(raw, fallback string, maxPrefixLen int) string {
	trimmed := strings.TrimSpace(raw)
	var b strings.Builder
	prevDash := false
	for _, r := range trimmed {
		isAlnum := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		if isAlnum || r == '_' || r == '-' {
			if r == '-' {
				if prevDash || b.Len() == 0 {
					continue
				}
				prevDash = true
			} else {
				prevDash = false
			}
			b.WriteRune(r)
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	out := strings.Trim(b.String(), "-_")
	if out == "" {
		out = fallback
	}
	if maxPrefixLen > 0 && len(out) > maxPrefixLen {
		out = strings.TrimRight(out[:maxPrefixLen], "-_")
	}
	if out == "" {
		out = fallback
	}
	return out
}

func buildAzureChildName(base, suffix, fallback string, maxLen int) string {
	maxPrefix := maxLen - len(suffix)
	if maxPrefix < 1 {
		maxPrefix = 1
	}
	return sanitizeAzureChildPrefix(base, fallback, maxPrefix) + suffix
}

func buildAzureVMVNetName(vmName string) string {
	return buildAzureChildName(vmName, "-vnet", "vm", 64)
}

func buildAzureRGVNetName(rg string) string {
	return buildAzureChildName(rg, "-vnet", "rg", 64)
}

func buildAzurePerVMNSGName(vmName string) string {
	return buildAzureChildName(vmName, "-nsg", "vm", 80)
}

func buildAzureNICName(vmName string) string {
	return buildAzureChildName(vmName, "-nic", "vm", 80)
}

func buildAzurePublicIPName(vmName string) string {
	return buildAzureChildName(vmName, "-pip", "vm", 80)
}

func buildAzureOSDiskName(vmName string) string {
	return buildAzureChildName(vmName, "-osdisk", "vm", 80)
}

func buildAzureDataDiskName(vmName string, lun int) string {
	return buildAzureChildName(vmName, fmt.Sprintf("-datadisk-%d", lun), "vm", 80)
}

// EnsureAzureResourceGroupWithTags idempotently creates or updates an Azure Resource Group
// in the target region via ARM PUT with optional resource tags.
func EnsureAzureResourceGroupWithTags(ctx context.Context, cfg AzureRestConfig, resourceGroup, region string, tags map[string]string) error {
	rg := strings.TrimSpace(resourceGroup)
	region = strings.TrimSpace(region)
	if rg == "" || region == "" {
		return errors.New("azure resource group and region are required")
	}
	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return err
	}

	rgURL := fmt.Sprintf("%s/subscriptions/%s/resourcegroups/%s?api-version=%s",
		sess.baseURL,
		url.PathEscape(sess.subscriptionID),
		url.PathEscape(rg),
		azureResourceGroupAPIVersion,
	)
	payload := map[string]any{
		"location": region,
	}
	if len(tags) > 0 {
		cleanTags := make(map[string]string, len(tags))
		for k, v := range tags {
			if tk := strings.TrimSpace(k); tk != "" {
				cleanTags[tk] = v
			}
		}
		if len(cleanTags) > 0 {
			payload["tags"] = cleanTags
		}
	}
	statusCode, _, body, err := sess.doJSON(ctx, http.MethodPut, rgURL, payload, "resource group")
	if err != nil {
		return err
	}
	if statusCode >= 400 {
		return azureRESTAPIError("resource group", statusCode, body)
	}
	return nil
}

// EnsureAzureResourceGroup idempotently creates or updates an Azure Resource Group
// in the target region via ARM PUT.
func EnsureAzureResourceGroup(ctx context.Context, cfg AzureRestConfig, resourceGroup, region string) error {
	return EnsureAzureResourceGroupWithTags(ctx, cfg, resourceGroup, region, nil)
}

// EnsureAzureSubnetInRG idempotently creates a VNet (`vnetName`, 10.0.0.0/16) with
// inline subnet `default` (10.0.0.0/24) in resourceGroup/region, waits until
// provisioningState == "Succeeded", and returns the full subnet ARM ID.
func EnsureAzureSubnetInRG(ctx context.Context, cfg AzureRestConfig, resourceGroup, region, vnetName string) (string, error) {
	rg := strings.TrimSpace(resourceGroup)
	region = strings.TrimSpace(region)
	if rg == "" || region == "" {
		return "", errors.New("azure resource group and region are required")
	}
	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return "", err
	}

	vnet := strings.TrimSpace(vnetName)
	if vnet == "" {
		vnet = azureDefaultVNetName(region)
	}
	vnetURL := fmt.Sprintf("%s/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Network/virtualNetworks/%s?api-version=%s",
		sess.baseURL,
		url.PathEscape(sess.subscriptionID),
		url.PathEscape(rg),
		url.PathEscape(vnet),
		azureNetworkAPIVersion,
	)
	payload := map[string]any{
		"location": region,
		"properties": map[string]any{
			"addressSpace": map[string]any{
				"addressPrefixes": []string{"10.0.0.0/16"},
			},
			"subnets": []map[string]any{
				{
					"name": "default",
					"properties": map[string]any{
						"addressPrefix": "10.0.0.0/24",
					},
				},
			},
		},
	}
	statusCode, headers, body, err := sess.doJSON(ctx, http.MethodPut, vnetURL, payload, "virtual network")
	if err != nil {
		return "", err
	}
	if statusCode >= 400 {
		return "", azureRESTAPIError("virtual network", statusCode, body)
	}

	var vnetResp struct {
		Properties struct {
			ProvisioningState string `json:"provisioningState"`
			Subnets           []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"subnets"`
		} `json:"properties"`
	}
	_ = json.Unmarshal(body, &vnetResp)

	if !strings.EqualFold(strings.TrimSpace(vnetResp.Properties.ProvisioningState), "Succeeded") {
		if err := sess.pollOperation(ctx, vnetURL, headers.Get("Azure-AsyncOperation"), "virtual network"); err != nil {
			return "", err
		}
	}

	for _, s := range vnetResp.Properties.Subnets {
		if strings.TrimSpace(s.ID) != "" {
			return strings.TrimSpace(s.ID), nil
		}
	}
	return fmt.Sprintf("/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Network/virtualNetworks/%s/subnets/default",
		sess.subscriptionID, rg, vnet), nil
}

// EnsureAzureDefaultSubnet idempotently creates a default VNet (`cloudex-<region>-vnet`,
// 10.0.0.0/16) with inline subnet `default` (10.0.0.0/24) in resourceGroup/region,
// waits until provisioningState == "Succeeded", and returns the full subnet ARM ID.
func EnsureAzureDefaultSubnet(ctx context.Context, cfg AzureRestConfig, resourceGroup, region string) (string, error) {
	return EnsureAzureSubnetInRG(ctx, cfg, resourceGroup, region, azureDefaultVNetName(region))
}

func azureDefaultNSGName(region string) string {
	return fmt.Sprintf("cloudex-%s-default-nsg", sanitizeAzureVNetRegion(region))
}

type azureNSGSecurityRule struct {
	ID         string `json:"id,omitempty"`
	Name       string `json:"name"`
	Properties struct {
		Description                string   `json:"description,omitempty"`
		Priority                   int      `json:"priority"`
		Protocol                   string   `json:"protocol"`
		Access                     string   `json:"access"`
		Direction                  string   `json:"direction"`
		SourcePortRange            string   `json:"sourcePortRange,omitempty"`
		SourcePortRanges           []string `json:"sourcePortRanges,omitempty"`
		DestinationPortRange       string   `json:"destinationPortRange,omitempty"`
		DestinationPortRanges      []string `json:"destinationPortRanges,omitempty"`
		SourceAddressPrefix        string   `json:"sourceAddressPrefix,omitempty"`
		SourceAddressPrefixes      []string `json:"sourceAddressPrefixes,omitempty"`
		DestinationAddressPrefix   string   `json:"destinationAddressPrefix,omitempty"`
		DestinationAddressPrefixes []string `json:"destinationAddressPrefixes,omitempty"`
	} `json:"properties"`
}

func azurePortMatchesRule(portStr string, targetPort int) bool {
	s := strings.TrimSpace(portStr)
	if s == "*" {
		return true
	}
	if s == strconv.Itoa(targetPort) {
		return true
	}
	if startStr, endStr, ok := strings.Cut(s, "-"); ok {
		start, err1 := strconv.Atoi(strings.TrimSpace(startStr))
		end, err2 := strconv.Atoi(strings.TrimSpace(endStr))
		if err1 == nil && err2 == nil && targetPort >= start && targetPort <= end {
			return true
		}
	}
	return false
}

func azureNSGRulesAllowInboundTCPPort(rules []azureNSGSecurityRule, port int) bool {
	for _, r := range rules {
		if !strings.EqualFold(strings.TrimSpace(r.Properties.Direction), "Inbound") {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(r.Properties.Access), "Allow") {
			continue
		}
		proto := strings.TrimSpace(r.Properties.Protocol)
		if !strings.EqualFold(proto, "Tcp") && proto != "*" {
			continue
		}
		if azurePortMatchesRule(r.Properties.DestinationPortRange, port) {
			return true
		}
		for _, pr := range r.Properties.DestinationPortRanges {
			if azurePortMatchesRule(pr, port) {
				return true
			}
		}
	}
	return false
}

func buildAzureInboundTCPRule(name string, priority int, port string) map[string]any {
	return map[string]any{
		"name": name,
		"properties": map[string]any{
			"priority":                 priority,
			"protocol":                 "Tcp",
			"access":                   "Allow",
			"direction":                "Inbound",
			"sourcePortRange":          "*",
			"destinationPortRange":     port,
			"sourceAddressPrefix":      "*",
			"destinationAddressPrefix": "*",
		},
	}
}

func nextFreeAzureNSGPriority(used map[int]bool, start int) int {
	for p := start; p <= 4096; p++ {
		if !used[p] {
			used[p] = true
			return p
		}
	}
	return start
}

// EnsureAzureDefaultNSG idempotently ensures a default Network Security Group
// (`cloudex-<region>-default-nsg`) exists in resourceGroup/region with inbound
// SSH (port 22) and, for Windows, inbound RDP (port 3389) rules so Standard Public
// IPs accept management connections. Existing NSGs that already satisfy the required
// port are returned immediately without overwriting user custom rules.
func EnsureAzureDefaultNSG(ctx context.Context, cfg AzureRestConfig, rg, region, osType string) (string, error) {
	rg = strings.TrimSpace(rg)
	region = strings.TrimSpace(region)
	if rg == "" || region == "" {
		return "", errors.New("azure resource group and region are required")
	}
	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return "", err
	}

	nsgName := azureDefaultNSGName(region)
	nsgURL := fmt.Sprintf("%s/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Network/networkSecurityGroups/%s?api-version=%s",
		sess.baseURL,
		url.PathEscape(sess.subscriptionID),
		url.PathEscape(rg),
		url.PathEscape(nsgName),
		azureNetworkAPIVersion,
	)
	fallbackID := fmt.Sprintf("/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Network/networkSecurityGroups/%s",
		sess.subscriptionID, rg, nsgName)
	isWindows := strings.EqualFold(strings.TrimSpace(osType), "windows")

	statusCode, _, getBody, err := sess.doJSON(ctx, http.MethodGet, nsgURL, nil, "network security group")
	if err != nil {
		return "", err
	}

	var payload map[string]any
	switch {
	case statusCode == http.StatusOK:
		var existing struct {
			ID         string            `json:"id"`
			Location   string            `json:"location"`
			Tags       map[string]string `json:"tags"`
			Properties struct {
				SecurityRules []azureNSGSecurityRule `json:"securityRules"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(getBody, &existing); err != nil {
			return "", fmt.Errorf("decode azure network security group: %w", err)
		}
		existingID := strings.TrimSpace(existing.ID)
		if existingID == "" {
			existingID = fallbackID
		}
		requiredPort := 22
		if isWindows {
			requiredPort = 3389
		}
		if azureNSGRulesAllowInboundTCPPort(existing.Properties.SecurityRules, requiredPort) {
			return existingID, nil
		}

		// Preserve all existing custom rules verbatim and append only the missing rule.
		var rawNSG struct {
			Properties struct {
				SecurityRules []map[string]any `json:"securityRules"`
			} `json:"properties"`
		}
		_ = json.Unmarshal(getBody, &rawNSG)

		usedPriorities := make(map[int]bool, len(existing.Properties.SecurityRules))
		for _, r := range existing.Properties.SecurityRules {
			if r.Properties.Priority > 0 {
				usedPriorities[r.Properties.Priority] = true
			}
		}
		mergedRules := make([]map[string]any, 0, len(rawNSG.Properties.SecurityRules)+2)
		mergedRules = append(mergedRules, rawNSG.Properties.SecurityRules...)
		if !azureNSGRulesAllowInboundTCPPort(existing.Properties.SecurityRules, 22) {
			mergedRules = append(mergedRules, buildAzureInboundTCPRule("allow-ssh", nextFreeAzureNSGPriority(usedPriorities, 1000), "22"))
		}
		if isWindows && !azureNSGRulesAllowInboundTCPPort(existing.Properties.SecurityRules, 3389) {
			mergedRules = append(mergedRules, buildAzureInboundTCPRule("allow-rdp", nextFreeAzureNSGPriority(usedPriorities, 1010), "3389"))
		}

		loc := strings.TrimSpace(existing.Location)
		if loc == "" {
			loc = region
		}
		payload = map[string]any{
			"location": loc,
			"properties": map[string]any{
				"securityRules": mergedRules,
			},
		}
		if len(existing.Tags) > 0 {
			payload["tags"] = existing.Tags
		}

	case statusCode == http.StatusNotFound:
		rules := []map[string]any{
			buildAzureInboundTCPRule("allow-ssh", 1000, "22"),
		}
		if isWindows {
			rules = append(rules, buildAzureInboundTCPRule("allow-rdp", 1010, "3389"))
		}
		payload = map[string]any{
			"location": region,
			"properties": map[string]any{
				"securityRules": rules,
			},
		}

	default:
		return "", azureRESTAPIError("network security group", statusCode, getBody)
	}

	putStatus, headers, putBody, err := sess.doJSON(ctx, http.MethodPut, nsgURL, payload, "network security group")
	if err != nil {
		return "", err
	}
	if putStatus >= 400 {
		return "", azureRESTAPIError("network security group", putStatus, putBody)
	}

	var nsgResp struct {
		ID         string `json:"id"`
		Properties struct {
			ProvisioningState string `json:"provisioningState"`
		} `json:"properties"`
	}
	_ = json.Unmarshal(putBody, &nsgResp)

	if !strings.EqualFold(strings.TrimSpace(nsgResp.Properties.ProvisioningState), "Succeeded") {
		if err := sess.pollOperation(ctx, nsgURL, headers.Get("Azure-AsyncOperation"), "network security group"); err != nil {
			return "", err
		}
	}

	if id := strings.TrimSpace(nsgResp.ID); id != "" {
		return id, nil
	}
	return fallbackID, nil
}

// EnsureAzurePerVMNSG idempotently creates a dedicated per-VM Network Security Group
// (`<sanitized-vmName>-nsg`) in resourceGroup/region tagged with `cloudex_managed=true`
// and `cloudex_owner_vm=<vmName>`. Linux VMs open inbound TCP 22; Windows VMs open
// inbound TCP 3389. Existing NSGs that already allow the required port are returned
// without overwriting custom rules.
func EnsureAzurePerVMNSG(ctx context.Context, cfg AzureRestConfig, rg, region, vmName, osType string) (string, error) {
	rg = strings.TrimSpace(rg)
	region = strings.TrimSpace(region)
	vmName = strings.TrimSpace(vmName)
	if rg == "" || region == "" {
		return "", errors.New("azure resource group and region are required")
	}
	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return "", err
	}

	nsgName := buildAzurePerVMNSGName(vmName)
	nsgURL := fmt.Sprintf("%s/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Network/networkSecurityGroups/%s?api-version=%s",
		sess.baseURL,
		url.PathEscape(sess.subscriptionID),
		url.PathEscape(rg),
		url.PathEscape(nsgName),
		azureNetworkAPIVersion,
	)
	fallbackID := fmt.Sprintf("/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Network/networkSecurityGroups/%s",
		sess.subscriptionID, rg, nsgName)
	isWindows := strings.EqualFold(strings.TrimSpace(osType), "windows")
	requiredPort := 22
	if isWindows {
		requiredPort = 3389
	}

	statusCode, _, getBody, err := sess.doJSON(ctx, http.MethodGet, nsgURL, nil, "per-vm network security group")
	if err != nil {
		return "", err
	}

	defaultTags := map[string]string{
		"cloudex_managed": "true",
	}
	if vmName != "" {
		defaultTags["cloudex_owner_vm"] = vmName
	}

	var payload map[string]any
	switch {
	case statusCode == http.StatusOK:
		var existing struct {
			ID         string            `json:"id"`
			Location   string            `json:"location"`
			Tags       map[string]string `json:"tags"`
			Properties struct {
				SecurityRules []azureNSGSecurityRule `json:"securityRules"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(getBody, &existing); err != nil {
			return "", fmt.Errorf("decode azure network security group: %w", err)
		}
		existingID := strings.TrimSpace(existing.ID)
		if existingID == "" {
			existingID = fallbackID
		}
		if azureNSGRulesAllowInboundTCPPort(existing.Properties.SecurityRules, requiredPort) {
			return existingID, nil
		}

		var rawNSG struct {
			Properties struct {
				SecurityRules []map[string]any `json:"securityRules"`
			} `json:"properties"`
		}
		_ = json.Unmarshal(getBody, &rawNSG)

		usedPriorities := make(map[int]bool, len(existing.Properties.SecurityRules))
		for _, r := range existing.Properties.SecurityRules {
			if r.Properties.Priority > 0 {
				usedPriorities[r.Properties.Priority] = true
			}
		}
		mergedRules := make([]map[string]any, 0, len(rawNSG.Properties.SecurityRules)+1)
		mergedRules = append(mergedRules, rawNSG.Properties.SecurityRules...)
		if isWindows {
			mergedRules = append(mergedRules, buildAzureInboundTCPRule("allow-rdp", nextFreeAzureNSGPriority(usedPriorities, 1000), "3389"))
		} else {
			mergedRules = append(mergedRules, buildAzureInboundTCPRule("allow-ssh", nextFreeAzureNSGPriority(usedPriorities, 1000), "22"))
		}

		mergedTags := make(map[string]string, len(existing.Tags)+len(defaultTags))
		for k, v := range existing.Tags {
			mergedTags[k] = v
		}
		for k, v := range defaultTags {
			if strings.TrimSpace(v) != "" {
				mergedTags[k] = v
			}
		}

		loc := strings.TrimSpace(existing.Location)
		if loc == "" {
			loc = region
		}
		payload = map[string]any{
			"location": loc,
			"tags":     mergedTags,
			"properties": map[string]any{
				"securityRules": mergedRules,
			},
		}

	case statusCode == http.StatusNotFound:
		var rules []map[string]any
		if isWindows {
			rules = []map[string]any{
				buildAzureInboundTCPRule("allow-rdp", 1000, "3389"),
			}
		} else {
			rules = []map[string]any{
				buildAzureInboundTCPRule("allow-ssh", 1000, "22"),
			}
		}
		payload = map[string]any{
			"location": region,
			"tags":     defaultTags,
			"properties": map[string]any{
				"securityRules": rules,
			},
		}

	default:
		return "", azureRESTAPIError("per-vm network security group", statusCode, getBody)
	}

	putStatus, headers, putBody, err := sess.doJSON(ctx, http.MethodPut, nsgURL, payload, "per-vm network security group")
	if err != nil {
		return "", err
	}
	if putStatus >= 400 {
		return "", azureRESTAPIError("per-vm network security group", putStatus, putBody)
	}

	var nsgResp struct {
		ID         string `json:"id"`
		Properties struct {
			ProvisioningState string `json:"provisioningState"`
		} `json:"properties"`
	}
	_ = json.Unmarshal(putBody, &nsgResp)

	if !strings.EqualFold(strings.TrimSpace(nsgResp.Properties.ProvisioningState), "Succeeded") {
		if err := sess.pollOperation(ctx, nsgURL, headers.Get("Azure-AsyncOperation"), "per-vm network security group"); err != nil {
			return "", err
		}
	}

	if id := strings.TrimSpace(nsgResp.ID); id != "" {
		return id, nil
	}
	return fallbackID, nil
}

func normalizeAzureNSGReadProtocol(proto string) string {
	switch strings.ToLower(strings.TrimSpace(proto)) {
	case "tcp":
		return "tcp"
	case "udp":
		return "udp"
	case "icmp":
		return "icmp"
	case "", "*", "all", "any":
		return "any"
	default:
		return strings.ToLower(strings.TrimSpace(proto))
	}
}

func normalizeAzureNSGWriteProtocol(proto string) string {
	switch strings.ToLower(strings.TrimSpace(proto)) {
	case "tcp":
		return "Tcp"
	case "udp":
		return "Udp"
	case "icmp":
		return "Icmp"
	default:
		return "*"
	}
}

func normalizeAzureNSGReadPort(single string, multi []string) string {
	var parts []string
	if len(multi) > 0 {
		for _, p := range multi {
			trimmed := strings.TrimSpace(p)
			if trimmed == "" {
				continue
			}
			if trimmed == "*" || trimmed == "0-65535" {
				return ""
			}
			parts = append(parts, trimmed)
		}
		return strings.Join(parts, ",")
	}
	trimmed := strings.TrimSpace(single)
	if trimmed == "" || trimmed == "*" || trimmed == "0-65535" {
		return ""
	}
	return trimmed
}

func normalizeAzureNSGReadCIDRs(single string, multi []string) []string {
	var raw []string
	if len(multi) > 0 {
		raw = multi
	} else if strings.TrimSpace(single) != "" {
		raw = []string{single}
	}
	if len(raw) == 0 {
		return []string{"0.0.0.0/0"}
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" || trimmed == "*" {
			trimmed = "0.0.0.0/0"
		}
		out = appendUniqueString(out, trimmed)
	}
	if len(out) == 0 {
		return []string{"0.0.0.0/0"}
	}
	return out
}

func parseAzureNSGSecurityRules(rawRules []azureNSGSecurityRule) []SecurityGroupRule {
	out := make([]SecurityGroupRule, 0, len(rawRules))
	for _, rr := range rawRules {
		dir := "ingress"
		if strings.EqualFold(strings.TrimSpace(rr.Properties.Direction), "Outbound") {
			dir = "egress"
		}
		action := "allow"
		if strings.EqualFold(strings.TrimSpace(rr.Properties.Access), "Deny") {
			action = "deny"
		}
		proto := normalizeAzureNSGReadProtocol(rr.Properties.Protocol)
		ports := normalizeAzureNSGReadPort(rr.Properties.DestinationPortRange, rr.Properties.DestinationPortRanges)

		var cidrs []string
		if dir == "ingress" {
			cidrs = normalizeAzureNSGReadCIDRs(rr.Properties.SourceAddressPrefix, rr.Properties.SourceAddressPrefixes)
		} else {
			cidrs = normalizeAzureNSGReadCIDRs(rr.Properties.DestinationAddressPrefix, rr.Properties.DestinationAddressPrefixes)
		}
		id := strings.TrimSpace(rr.ID)
		if id == "" {
			id = strings.TrimSpace(rr.Name)
		}
		for _, cidr := range cidrs {
			out = append(out, SecurityGroupRule{
				ID:          id,
				Direction:   dir,
				Action:      action,
				Protocol:    proto,
				Ports:       ports,
				CIDR:        cidr,
				Priority:    rr.Properties.Priority,
				Description: strings.TrimSpace(rr.Properties.Description),
			})
		}
	}
	return out
}

// FetchAzureNSGRulesREST retrieves an Azure Network Security Group's custom rules
// via direct ARM REST (`GET {nsgARMID}?api-version=2023-05-01`), reading accurate
// sourceAddressPrefix(es) for Inbound rules and destinationAddressPrefix(es) for
// Outbound rules as well as multi-port destinationPortRanges.
func FetchAzureNSGRulesREST(ctx context.Context, cfg AzureRestConfig, nsgARMID string) ([]SecurityGroupRule, error) {
	armID := strings.TrimSpace(nsgARMID)
	if !strings.HasPrefix(armID, "/") {
		return nil, fmt.Errorf("azure nsg fetch requires a valid ARM resource ID, got %q", nsgARMID)
	}
	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return nil, err
	}
	nsgURL := fmt.Sprintf("%s%s?api-version=%s", sess.baseURL, armID, azureNetworkAPIVersion)
	statusCode, _, body, err := sess.doJSON(ctx, http.MethodGet, nsgURL, nil, "nsg rules get")
	if err != nil {
		return nil, err
	}
	if statusCode >= 400 {
		return nil, azureRESTAPIError("nsg rules get", statusCode, body)
	}
	var payload struct {
		Properties struct {
			SecurityRules []azureNSGSecurityRule `json:"securityRules"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decode azure nsg rules response: %w", err)
	}
	return parseAzureNSGSecurityRules(payload.Properties.SecurityRules), nil
}

func clampAzureNSGPriority(p int) int {
	if p < 100 {
		return 100
	}
	if p > 4096 {
		return 4096
	}
	return p
}

func nextAutoAzureNSGPriority(used map[int]bool) int {
	for p := 1000; p <= 4096; p += 10 {
		if !used[p] {
			used[p] = true
			return p
		}
	}
	for p := 100; p <= 4096; p++ {
		if !used[p] {
			used[p] = true
			return p
		}
	}
	return 4096
}

func buildAzureNSGARMRules(rules []SecurityGroupRule) ([]map[string]any, error) {
	type normalizedRule struct {
		direction string // "Inbound" or "Outbound"
		dirShort  string // "in" or "out"
		access    string // "Allow" or "Deny"
		protocol  string
		ports     []string
		cidrs     []string
		priority  int
		desc      string
	}

	norm := make([]normalizedRule, 0, len(rules))
	usedByDir := map[string]map[int]bool{
		"Inbound":  make(map[int]bool),
		"Outbound": make(map[int]bool),
	}

	// Pass 1: validate fields and reserve explicit non-colliding priorities per direction.
	for _, r := range rules {
		var dir, dirShort string
		switch strings.ToLower(strings.TrimSpace(r.Direction)) {
		case "", "in", "inbound", "ingress":
			dir = "Inbound"
			dirShort = "in"
		case "out", "outbound", "egress":
			dir = "Outbound"
			dirShort = "out"
		default:
			return nil, fmt.Errorf("invalid azure nsg rule direction %q", r.Direction)
		}

		var access string
		switch strings.ToLower(strings.TrimSpace(r.Action)) {
		case "", "allow":
			access = "Allow"
		case "deny":
			access = "Deny"
		default:
			return nil, fmt.Errorf("invalid azure nsg rule action %q", r.Action)
		}

		proto := normalizeAzureNSGWriteProtocol(r.Protocol)

		var portSegments []string
		rawPorts := strings.TrimSpace(r.Ports)
		if proto != "Icmp" && proto != "*" && rawPorts != "" && rawPorts != "*" && !strings.EqualFold(rawPorts, "all") && rawPorts != "0-65535" {
			for _, seg := range strings.Split(rawPorts, ",") {
				seg = strings.TrimSpace(seg)
				if seg == "" {
					continue
				}
				if seg == "*" || seg == "0-65535" {
					portSegments = nil
					break
				}
				portSegments = append(portSegments, seg)
			}
		}

		var cidrSegments []string
		rawCIDR := strings.TrimSpace(r.CIDR)
		if rawCIDR != "" && rawCIDR != "*" {
			for _, seg := range strings.Split(rawCIDR, ",") {
				seg = strings.TrimSpace(seg)
				if seg == "" {
					continue
				}
				if seg == "*" {
					cidrSegments = nil
					break
				}
				cidrSegments = append(cidrSegments, seg)
			}
		}

		prio := 0
		if r.Priority > 0 {
			cand := clampAzureNSGPriority(r.Priority)
			if !usedByDir[dir][cand] {
				usedByDir[dir][cand] = true
				prio = cand
			}
		}

		desc := strings.TrimSpace(r.Description)
		if len([]rune(desc)) > 140 {
			desc = string([]rune(desc)[:140])
		}

		norm = append(norm, normalizedRule{
			direction: dir,
			dirShort:  dirShort,
			access:    access,
			protocol:  proto,
			ports:     portSegments,
			cidrs:     cidrSegments,
			priority:  prio,
			desc:      desc,
		})
	}

	// Pass 2: assign auto priorities for missing or colliding rules and construct ARM payloads.
	armRules := make([]map[string]any, 0, len(norm))
	for i := range norm {
		r := norm[i]
		if r.priority == 0 {
			r.priority = nextAutoAzureNSGPriority(usedByDir[r.direction])
		}

		props := map[string]any{
			"priority":        r.priority,
			"protocol":        r.protocol,
			"access":          r.access,
			"direction":       r.direction,
			"sourcePortRange": "*",
		}
		if r.desc != "" {
			props["description"] = r.desc
		}

		switch len(r.ports) {
		case 0:
			props["destinationPortRange"] = "*"
		case 1:
			props["destinationPortRange"] = r.ports[0]
		default:
			props["destinationPortRanges"] = r.ports
		}

		if r.direction == "Inbound" {
			props["destinationAddressPrefix"] = "*"
			switch len(r.cidrs) {
			case 0:
				props["sourceAddressPrefix"] = "*"
			case 1:
				props["sourceAddressPrefix"] = r.cidrs[0]
			default:
				props["sourceAddressPrefixes"] = r.cidrs
			}
		} else {
			props["sourceAddressPrefix"] = "*"
			switch len(r.cidrs) {
			case 0:
				props["destinationAddressPrefix"] = "*"
			case 1:
				props["destinationAddressPrefix"] = r.cidrs[0]
			default:
				props["destinationAddressPrefixes"] = r.cidrs
			}
		}

		armRules = append(armRules, map[string]any{
			"name":       fmt.Sprintf("cloudex-%s-%d-%d", r.dirShort, r.priority, i+1),
			"properties": props,
		})
	}

	return armRules, nil
}

// SyncAzureNSGRulesREST replaces an Azure Network Security Group's custom rules
// via ARM REST (`GET` -> preserve location/tags/etag/properties -> replace
// `properties.securityRules` -> `PUT` -> poll until Succeeded), ensuring accurate
// inbound/outbound CIDR prefixes, multi-port `destinationPortRanges`, and unique
// valid priorities in 100..4096.
func SyncAzureNSGRulesREST(ctx context.Context, cfg AzureRestConfig, nsgARMID string, rules []SecurityGroupRule) error {
	armID := strings.TrimSpace(nsgARMID)
	if !strings.HasPrefix(armID, "/") {
		return fmt.Errorf("azure nsg sync requires a valid ARM resource ID, got %q", nsgARMID)
	}
	armRules, err := buildAzureNSGARMRules(rules)
	if err != nil {
		return err
	}

	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return err
	}

	nsgURL := fmt.Sprintf("%s%s?api-version=%s", sess.baseURL, armID, azureNetworkAPIVersion)
	statusCode, _, getBody, err := sess.doJSON(ctx, http.MethodGet, nsgURL, nil, "nsg get")
	if err != nil {
		return err
	}
	if statusCode >= 400 {
		return azureRESTAPIError("nsg get", statusCode, getBody)
	}

	var existing map[string]any
	if err := json.Unmarshal(getBody, &existing); err != nil {
		return fmt.Errorf("decode azure nsg get response: %w", err)
	}

	props, _ := existing["properties"].(map[string]any)
	if props == nil {
		props = make(map[string]any)
	}
	// Strip ARM read-only properties before PUT while preserving writable settings.
	for _, roKey := range []string{
		"provisioningState",
		"resourceGuid",
		"defaultSecurityRules",
		"networkInterfaces",
		"subnets",
		"flowLogs",
	} {
		delete(props, roKey)
	}
	props["securityRules"] = armRules

	payload := map[string]any{
		"location":   existing["location"],
		"properties": props,
	}
	if tags, ok := existing["tags"]; ok && tags != nil {
		payload["tags"] = tags
	}
	if etag, ok := existing["etag"].(string); ok && strings.TrimSpace(etag) != "" {
		payload["etag"] = etag
	}

	putStatus, putHeaders, putBody, err := sess.doJSON(ctx, http.MethodPut, nsgURL, payload, "nsg sync")
	if err != nil {
		return err
	}
	if putStatus >= 400 {
		return azureRESTAPIError("nsg sync", putStatus, putBody)
	}

	var putResp struct {
		Properties struct {
			ProvisioningState string `json:"provisioningState"`
		} `json:"properties"`
	}
	_ = json.Unmarshal(putBody, &putResp)
	if !strings.EqualFold(strings.TrimSpace(putResp.Properties.ProvisioningState), "Succeeded") {
		if err := sess.pollOperation(ctx, nsgURL, putHeaders.Get("Azure-AsyncOperation"), "nsg sync"); err != nil {
			return err
		}
	}
	return nil
}

func extractAzureNICIDFromIPConfigID(ipConfigID string) (string, bool) {
	trimmed := strings.TrimSpace(ipConfigID)
	lower := strings.ToLower(trimmed)
	idx := strings.Index(lower, "/ipconfigurations/")
	if idx <= 0 {
		return "", false
	}
	return trimmed[:idx], true
}

// DissociateAzureEIPREST cleanly dissociates an Azure Public IP from its bound NIC
// via ARM REST using case-insensitive ARM ID comparison, treating 404 or already-unbound
// Public IPs as a no-op success.
func DissociateAzureEIPREST(ctx context.Context, cfg AzureRestConfig, eipARMID string) error {
	armID := strings.TrimSpace(eipARMID)
	if !strings.HasPrefix(armID, "/") {
		return fmt.Errorf("azure eip dissociate requires a valid ARM resource ID, got %q", eipARMID)
	}
	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return err
	}

	eipURL := fmt.Sprintf("%s%s?api-version=%s", sess.baseURL, armID, azureNetworkAPIVersion)
	statusCode, _, getBody, err := sess.doJSON(ctx, http.MethodGet, eipURL, nil, "eip get")
	if err != nil {
		return err
	}
	if statusCode == http.StatusNotFound {
		return nil
	}
	if statusCode >= 400 {
		return azureRESTAPIError("eip get", statusCode, getBody)
	}

	var eipResp struct {
		ID         string `json:"id"`
		Properties struct {
			IPConfiguration *struct {
				ID string `json:"id"`
			} `json:"ipConfiguration"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(getBody, &eipResp); err != nil {
		return fmt.Errorf("decode azure eip response: %w", err)
	}
	if eipResp.Properties.IPConfiguration == nil || strings.TrimSpace(eipResp.Properties.IPConfiguration.ID) == "" {
		return nil
	}
	nicID, ok := extractAzureNICIDFromIPConfigID(eipResp.Properties.IPConfiguration.ID)
	if !ok {
		return fmt.Errorf("azure eip %q is associated with non-NIC ipConfiguration %q", armID, eipResp.Properties.IPConfiguration.ID)
	}
	targetEIPID := strings.TrimSpace(eipResp.ID)
	if targetEIPID == "" {
		targetEIPID = armID
	}
	return sess.dissociateEIPFromNIC(ctx, nicID, targetEIPID)
}

// DissociateAzureEIPFromNICREST clears a Public IP reference from a specific Azure NIC
// using case-insensitive ID matching and updates the NIC via ARM PUT + poll.
func DissociateAzureEIPFromNICREST(ctx context.Context, cfg AzureRestConfig, nicARMID, eipARMID string) error {
	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return err
	}
	return sess.dissociateEIPFromNIC(ctx, nicARMID, eipARMID)
}

func (s *azureRestSession) dissociateEIPFromNIC(ctx context.Context, nicARMID, eipARMID string) error {
	nicID := strings.TrimSpace(nicARMID)
	if !strings.HasPrefix(nicID, "/") {
		return fmt.Errorf("azure nic update requires a valid ARM resource ID, got %q", nicARMID)
	}
	nicURL := fmt.Sprintf("%s%s?api-version=%s", s.baseURL, nicID, azureNetworkAPIVersion)
	statusCode, _, getBody, err := s.doJSON(ctx, http.MethodGet, nicURL, nil, "nic get")
	if err != nil {
		return err
	}
	if statusCode == http.StatusNotFound {
		return nil
	}
	if statusCode >= 400 {
		return azureRESTAPIError("nic get", statusCode, getBody)
	}

	var nicObj map[string]any
	if err := json.Unmarshal(getBody, &nicObj); err != nil {
		return fmt.Errorf("decode azure nic response: %w", err)
	}
	props, _ := nicObj["properties"].(map[string]any)
	if props == nil {
		return nil
	}
	ipConfigs, _ := props["ipConfigurations"].([]any)
	modified := false
	for _, rawCfg := range ipConfigs {
		cfgMap, ok := rawCfg.(map[string]any)
		if !ok {
			continue
		}
		cfgProps, ok := cfgMap["properties"].(map[string]any)
		if !ok {
			continue
		}
		if pubIP, ok := cfgProps["publicIPAddress"].(map[string]any); ok {
			if pubID, _ := pubIP["id"].(string); strings.EqualFold(strings.TrimSpace(pubID), strings.TrimSpace(eipARMID)) {
				cfgProps["publicIPAddress"] = nil
				modified = true
			}
		}
		delete(cfgProps, "provisioningState")
	}
	if !modified {
		return nil
	}

	for _, roKey := range []string{"provisioningState", "resourceGuid", "macAddress", "virtualMachine", "hostedWorkloads"} {
		delete(props, roKey)
	}
	payload := map[string]any{
		"location":   nicObj["location"],
		"properties": props,
	}
	if tags, ok := nicObj["tags"]; ok && tags != nil {
		payload["tags"] = tags
	}
	if etag, ok := nicObj["etag"].(string); ok && strings.TrimSpace(etag) != "" {
		payload["etag"] = etag
	}

	putStatus, putHeaders, putBody, err := s.doJSON(ctx, http.MethodPut, nicURL, payload, "nic dissociate eip")
	if err != nil {
		return err
	}
	if putStatus >= 400 {
		return azureRESTAPIError("nic dissociate eip", putStatus, putBody)
	}

	var putResp struct {
		Properties struct {
			ProvisioningState string `json:"provisioningState"`
		} `json:"properties"`
	}
	_ = json.Unmarshal(putBody, &putResp)
	if !strings.EqualFold(strings.TrimSpace(putResp.Properties.ProvisioningState), "Succeeded") {
		if err := s.pollOperation(ctx, nicURL, putHeaders.Get("Azure-AsyncOperation"), "nic dissociate eip"); err != nil {
			return err
		}
	}
	return nil
}

func (s *azureRestSession) pollPostActionOperation(ctx context.Context, headers http.Header, label string) error {
	if asyncOp := strings.TrimSpace(headers.Get("Azure-AsyncOperation")); asyncOp != "" {
		return s.pollOperation(ctx, "", asyncOp, label)
	}
	locHeader := strings.TrimSpace(headers.Get("Location"))
	if locHeader == "" {
		return nil
	}
	pollURL, err := resolveAzureNextLink(s.parsedBase, locHeader)
	if err != nil {
		return err
	}
	const maxPolls = 180
	for i := 0; i < maxPolls; i++ {
		if err := waitUntilCanceledOrInterval(ctx, s.pollInterval); err != nil {
			return err
		}
		statusCode, _, body, err := s.doJSON(ctx, http.MethodGet, pollURL, nil, label+" poll")
		if err != nil {
			return err
		}
		if statusCode == http.StatusAccepted {
			continue
		}
		if statusCode == http.StatusOK || statusCode == http.StatusNoContent {
			return nil
		}
		if statusCode >= 400 {
			return azureRESTAPIError(label+" poll", statusCode, body)
		}
	}
	return fmt.Errorf("azure %s timed out waiting for completion", label)
}

// RestartAzureVMREST triggers a non-destructive ARM VM restart
// (`POST {vmARMID}/restart?api-version=2023-03-01`) and polls the LRO to completion.
func RestartAzureVMREST(ctx context.Context, cfg AzureRestConfig, vmARMID string) error {
	armID := strings.TrimSpace(vmARMID)
	if !strings.HasPrefix(armID, "/") {
		return fmt.Errorf("azure vm restart requires a valid ARM resource ID, got %q", vmARMID)
	}
	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return err
	}
	restartURL := fmt.Sprintf("%s%s/restart?api-version=%s", sess.baseURL, armID, azureComputeAPIVersion)
	statusCode, headers, body, err := sess.doJSON(ctx, http.MethodPost, restartURL, nil, "vm restart")
	if err != nil {
		return err
	}
	if statusCode >= 400 {
		return azureRESTAPIError("vm restart", statusCode, body)
	}
	if statusCode == http.StatusAccepted ||
		strings.TrimSpace(headers.Get("Azure-AsyncOperation")) != "" ||
		strings.TrimSpace(headers.Get("Location")) != "" {
		return sess.pollPostActionOperation(ctx, headers, "vm restart")
	}
	return nil
}

// AzureImagePlan holds the Marketplace purchase plan metadata required when
// deploying third-party Azure Marketplace VM images (e.g. Rocky Linux).
type AzureImagePlan struct {
	Name      string `json:"name"`
	Product   string `json:"product"`
	Publisher string `json:"publisher"`
}

// ParseAzureImageURN parses either colon-delimited (`Publisher:Offer:Sku:Version`)
// or slash-delimited (`Publisher/Offer/Sku/Version`) Azure Marketplace URNs.
func ParseAzureImageURN(raw string) (publisher, offer, sku, version string, ok bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.HasPrefix(strings.ToLower(trimmed), "/subscriptions/") {
		return "", "", "", "", false
	}
	sep := ":"
	if !strings.Contains(trimmed, ":") && strings.Contains(trimmed, "/") {
		sep = "/"
	}
	parts := strings.Split(trimmed, sep)
	if len(parts) != 4 {
		return "", "", "", "", false
	}
	for _, p := range parts {
		if !azureURNSegment.MatchString(p) {
			return "", "", "", "", false
		}
	}
	return parts[0], parts[1], parts[2], parts[3], true
}

type azureVMImageVersion struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Location string `json:"location"`
}

func decodeAzureVMImageVersions(body []byte) ([]azureVMImageVersion, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var list []azureVMImageVersion
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	var wrapper struct {
		Value []azureVMImageVersion `json:"value"`
	}
	if err := json.Unmarshal(trimmed, &wrapper); err != nil {
		return nil, err
	}
	return wrapper.Value, nil
}

func buildAzureImageVersionsURL(baseURL, subID, region, publisher, offer, sku string) string {
	q := url.Values{}
	q.Set("api-version", azureComputeAPIVersion)
	q.Set("$top", "1")
	q.Set("$orderby", "name desc")
	return fmt.Sprintf("%s/subscriptions/%s/providers/Microsoft.Compute/locations/%s/publishers/%s/artifacttypes/vmimage/offers/%s/skus/%s/versions?%s",
		baseURL,
		url.PathEscape(subID),
		url.PathEscape(region),
		url.PathEscape(publisher),
		url.PathEscape(offer),
		url.PathEscape(sku),
		q.Encode(),
	)
}

// FetchAzureMarketplaceImagePlan queries Azure Compute VM image metadata to detect
// whether a Marketplace image requires a `plan` block during VM creation.
func FetchAzureMarketplaceImagePlan(ctx context.Context, cfg AzureRestConfig, region, publisher, offer, sku, version string) (*AzureImagePlan, error) {
	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return sess.fetchMarketplaceImagePlan(ctx, region, publisher, offer, sku, version)
}

func (s *azureRestSession) fetchMarketplaceImagePlan(ctx context.Context, region, publisher, offer, sku, version string) (*AzureImagePlan, error) {
	region = strings.TrimSpace(region)
	publisher = strings.TrimSpace(publisher)
	offer = strings.TrimSpace(offer)
	sku = strings.TrimSpace(sku)
	version = strings.TrimSpace(version)
	if region == "" || publisher == "" || offer == "" || sku == "" {
		return nil, errors.New("azure region, publisher, offer, and sku are required")
	}

	resolvedVersion := version
	if resolvedVersion == "" || strings.EqualFold(resolvedVersion, "latest") {
		versionsURL := buildAzureImageVersionsURL(s.baseURL, s.subscriptionID, region, publisher, offer, sku)
		statusCode, _, body, err := s.doJSON(ctx, http.MethodGet, versionsURL, nil, "vmimage versions")
		if err != nil {
			return nil, err
		}
		if statusCode == http.StatusNotFound {
			return nil, nil
		}
		if statusCode >= 400 {
			return nil, azureRESTAPIError("vmimage versions", statusCode, body)
		}
		versions, err := decodeAzureVMImageVersions(body)
		if err != nil {
			return nil, fmt.Errorf("decode azure vmimage versions: %w", err)
		}
		if len(versions) == 0 || strings.TrimSpace(versions[0].Name) == "" {
			return nil, nil
		}
		resolvedVersion = strings.TrimSpace(versions[0].Name)
	}

	detailURL := fmt.Sprintf("%s/subscriptions/%s/providers/Microsoft.Compute/locations/%s/publishers/%s/artifacttypes/vmimage/offers/%s/skus/%s/versions/%s?api-version=%s",
		s.baseURL,
		url.PathEscape(s.subscriptionID),
		url.PathEscape(region),
		url.PathEscape(publisher),
		url.PathEscape(offer),
		url.PathEscape(sku),
		url.PathEscape(resolvedVersion),
		azureComputeAPIVersion,
	)
	statusCode, _, body, err := s.doJSON(ctx, http.MethodGet, detailURL, nil, "vmimage version")
	if err != nil {
		return nil, err
	}
	if statusCode == http.StatusNotFound {
		return nil, nil
	}
	if statusCode >= 400 {
		return nil, azureRESTAPIError("vmimage version", statusCode, body)
	}

	var detail struct {
		Properties struct {
			Plan *AzureImagePlan `json:"plan"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(body, &detail); err != nil {
		return nil, fmt.Errorf("decode azure vmimage detail: %w", err)
	}
	p := detail.Properties.Plan
	if p == nil || strings.TrimSpace(p.Name) == "" || strings.TrimSpace(p.Product) == "" || strings.TrimSpace(p.Publisher) == "" {
		return nil, nil
	}
	return &AzureImagePlan{
		Name:      strings.TrimSpace(p.Name),
		Product:   strings.TrimSpace(p.Product),
		Publisher: strings.TrimSpace(p.Publisher),
	}, nil
}

// EnsureAzureMarketplaceTermsAccepted ensures the subscription has accepted the
// Azure Marketplace legal terms for plan before deploying a VM with that plan.
func EnsureAzureMarketplaceTermsAccepted(ctx context.Context, cfg AzureRestConfig, plan AzureImagePlan) error {
	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return err
	}
	return sess.ensureMarketplaceTermsAccepted(ctx, plan)
}

func (s *azureRestSession) ensureMarketplaceTermsAccepted(ctx context.Context, plan AzureImagePlan) error {
	pub := strings.TrimSpace(plan.Publisher)
	product := strings.TrimSpace(plan.Product)
	name := strings.TrimSpace(plan.Name)
	if pub == "" || product == "" || name == "" {
		return errors.New("azure marketplace plan publisher, product, and name are required")
	}

	agreementURL := fmt.Sprintf("%s/subscriptions/%s/providers/Microsoft.MarketplaceOrdering/offerTypes/virtualmachine/publishers/%s/offers/%s/plans/%s/agreements/current?api-version=%s",
		s.baseURL,
		url.PathEscape(s.subscriptionID),
		url.PathEscape(pub),
		url.PathEscape(product),
		url.PathEscape(name),
		azureMarketplaceOrderingAPIVersion,
	)
	statusCode, _, body, err := s.doJSON(ctx, http.MethodGet, agreementURL, nil, "marketplace agreement")
	if err != nil {
		return err
	}
	if statusCode >= 400 {
		return azureRESTAPIError("marketplace agreement", statusCode, body)
	}

	var agreement map[string]any
	if err := json.Unmarshal(body, &agreement); err != nil {
		return fmt.Errorf("decode azure marketplace agreement: %w", err)
	}
	props, _ := agreement["properties"].(map[string]any)
	if props == nil {
		props = make(map[string]any)
		agreement["properties"] = props
	}
	if accepted, _ := props["accepted"].(bool); accepted {
		return nil
	}

	props["accepted"] = true
	putStatus, _, putBody, err := s.doJSON(ctx, http.MethodPut, agreementURL, agreement, "marketplace agreement accept")
	if err != nil {
		return err
	}
	if putStatus >= 400 {
		return azureRESTAPIError("marketplace agreement accept", putStatus, putBody)
	}
	return nil
}

// AzureRESTVMCreateRequest carries parameters for direct ARM REST VM creation
// supporting both Marketplace images (with optional purchase `plan`) and custom ARM images.
type AzureRESTVMCreateRequest struct {
	ResourceGroup  string
	Region         string
	ZoneID         string
	Name           string
	Hostname       string
	InstanceType   string
	ImageID        string
	ImagePublisher string
	ImageOffer     string
	ImageSku       string
	ImageVersion   string
	Plan           *AzureImagePlan
	OSType         string
	SystemDisk     DiskSpec
	DataDisks      []DiskSpec
	NICID          string
	Account        string
	Password       string
	PublicKey      string
	UserData       string
	Tags           map[string]string
}

func sanitizeAzureComputerName(hostname, fallbackName string) string {
	raw := strings.TrimSpace(hostname)
	if raw == "" {
		raw = strings.TrimSpace(fallbackName)
	}
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 15 {
		out = strings.TrimRight(out[:15], "-")
	}
	if out == "" {
		return "cloudexvm"
	}
	return out
}

func generateAzureRandomPassword() (string, error) {
	const (
		uppers  = "ABCDEFGHJKLMNPQRSTUVWXYZ"
		lowers  = "abcdefghijkmnopqrstuvwxyz"
		digits  = "23456789"
		symbols = "!@#$%^&*-_=+"
		all     = uppers + lowers + digits + symbols
	)
	pick := func(charset string) (byte, error) {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(charset))))
		if err != nil {
			return 0, err
		}
		return charset[n.Int64()], nil
	}

	buf := make([]byte, 16)
	required := []string{uppers, lowers, digits, symbols}
	for i, cs := range required {
		ch, err := pick(cs)
		if err != nil {
			return "", err
		}
		buf[i] = ch
	}
	for i := len(required); i < len(buf); i++ {
		ch, err := pick(all)
		if err != nil {
			return "", err
		}
		buf[i] = ch
	}
	// Fisher-Yates shuffle
	for i := len(buf) - 1; i > 0; i-- {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return "", err
		}
		j := int(n.Int64())
		buf[i], buf[j] = buf[j], buf[i]
	}
	return string(buf), nil
}

func normalizeAzureSystemDiskSize(sizeGB int, osType string) int {
	if strings.EqualFold(strings.TrimSpace(osType), "windows") {
		if sizeGB < 128 {
			return 128
		}
		return sizeGB
	}
	if sizeGB <= 0 {
		return 30
	}
	return sizeGB
}

// CreateAzureVMWithPlanREST creates an Azure Virtual Machine directly via ARM REST
// `PUT .../virtualMachines/{name}?api-version=2023-03-01` including the Marketplace
// `plan` block, and waits until provisioningState == "Succeeded".
func CreateAzureVMWithPlanREST(ctx context.Context, cfg AzureRestConfig, req AzureRESTVMCreateRequest) (string, error) {
	rg := strings.TrimSpace(req.ResourceGroup)
	region := strings.TrimSpace(req.Region)
	name := strings.TrimSpace(req.Name)
	instType := strings.TrimSpace(req.InstanceType)
	nicID := strings.TrimSpace(req.NICID)
	if rg == "" || region == "" || name == "" || instType == "" || nicID == "" {
		return "", errors.New("azure vm create requires resource_group, region, name, instance_type, and nic_id")
	}
	customImageID := strings.TrimSpace(req.ImageID)
	hasURN := strings.TrimSpace(req.ImagePublisher) != "" && strings.TrimSpace(req.ImageOffer) != "" && strings.TrimSpace(req.ImageSku) != ""
	if customImageID == "" && !hasURN {
		return "", errors.New("azure vm create requires image_id or image publisher, offer, and sku")
	}

	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return "", err
	}

	adminUser := strings.TrimSpace(req.Account)
	if adminUser == "" || strings.EqualFold(adminUser, "root") {
		adminUser = "azureuser"
	}
	adminPass := req.Password
	if adminPass == "" {
		gen, err := generateAzureRandomPassword()
		if err != nil {
			return "", fmt.Errorf("generate azure admin password: %w", err)
		}
		adminPass = gen
	}

	osProfile := map[string]any{
		"computerName":  sanitizeAzureComputerName(req.Hostname, name),
		"adminUsername": adminUser,
		"adminPassword": adminPass,
	}
	if strings.TrimSpace(req.UserData) != "" {
		osProfile["customData"] = base64.StdEncoding.EncodeToString([]byte(req.UserData))
	}
	isWindows := strings.EqualFold(strings.TrimSpace(req.OSType), "windows")
	if !isWindows && strings.TrimSpace(req.PublicKey) != "" {
		osProfile["linuxConfiguration"] = map[string]any{
			"disablePasswordAuthentication": false,
			"ssh": map[string]any{
				"publicKeys": []map[string]any{
					{
						"path":    fmt.Sprintf("/home/%s/.ssh/authorized_keys", adminUser),
						"keyData": strings.TrimSpace(req.PublicKey),
					},
				},
			},
		}
	}

	imgVersion := strings.TrimSpace(req.ImageVersion)
	if imgVersion == "" {
		imgVersion = "latest"
	}
	sysDiskType := strings.TrimSpace(req.SystemDisk.DiskType)
	if sysDiskType == "" {
		sysDiskType = "StandardSSD_LRS"
	}
	osDiskName := strings.TrimSpace(req.SystemDisk.Name)
	if osDiskName == "" {
		osDiskName = buildAzureOSDiskName(name)
	}
	osDisk := map[string]any{
		"name":         osDiskName,
		"caching":      "ReadWrite",
		"createOption": "FromImage",
		"deleteOption": "Delete",
		"managedDisk": map[string]any{
			"storageAccountType": sysDiskType,
		},
		"diskSizeGB": normalizeAzureSystemDiskSize(req.SystemDisk.SizeGB, req.OSType),
	}

	var imageRef map[string]any
	if customImageID != "" {
		imageRef = map[string]any{
			"id": customImageID,
		}
	} else {
		imageRef = map[string]any{
			"publisher": strings.TrimSpace(req.ImagePublisher),
			"offer":     strings.TrimSpace(req.ImageOffer),
			"sku":       strings.TrimSpace(req.ImageSku),
			"version":   imgVersion,
		}
	}

	storageProfile := map[string]any{
		"imageReference": imageRef,
		"osDisk":         osDisk,
	}
	if len(req.DataDisks) > 0 {
		dataDisks := make([]map[string]any, 0, len(req.DataDisks))
		for i, dd := range req.DataDisks {
			dt := strings.TrimSpace(dd.DiskType)
			if dt == "" {
				dt = "StandardSSD_LRS"
			}
			ddName := strings.TrimSpace(dd.Name)
			if ddName == "" {
				ddName = buildAzureDataDiskName(name, i)
			}
			dataDisks = append(dataDisks, map[string]any{
				"lun":          i,
				"name":         ddName,
				"createOption": "Empty",
				"deleteOption": "Detach",
				"diskSizeGB":   dd.SizeGB,
				"managedDisk": map[string]any{
					"storageAccountType": dt,
				},
			})
		}
		storageProfile["dataDisks"] = dataDisks
	}

	body := map[string]any{
		"location": region,
		"properties": map[string]any{
			"hardwareProfile": map[string]any{
				"vmSize": instType,
			},
			"storageProfile": storageProfile,
			"osProfile":      osProfile,
			"networkProfile": map[string]any{
				"networkInterfaces": []map[string]any{
					{
						"id": nicID,
						"properties": map[string]any{
							"primary":      true,
							"deleteOption": "Delete",
						},
					},
				},
			},
		},
	}
	if req.Plan != nil {
		body["plan"] = map[string]any{
			"name":      req.Plan.Name,
			"product":   req.Plan.Product,
			"publisher": req.Plan.Publisher,
		}
	}
	if z := strings.TrimSpace(req.ZoneID); z == "1" || z == "2" || z == "3" {
		body["zones"] = []string{z}
	}
	if len(req.Tags) > 0 {
		body["tags"] = req.Tags
	}

	vmURL := fmt.Sprintf("%s/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Compute/virtualMachines/%s?api-version=%s",
		sess.baseURL,
		url.PathEscape(sess.subscriptionID),
		url.PathEscape(rg),
		url.PathEscape(name),
		azureComputeAPIVersion,
	)
	statusCode, headers, respBody, err := sess.doJSON(ctx, http.MethodPut, vmURL, body, "vm create")
	if err != nil {
		return "", err
	}
	if statusCode >= 400 {
		return "", azureRESTAPIError("vm create", statusCode, respBody)
	}

	var vmResp struct {
		ID         string `json:"id"`
		Properties struct {
			ProvisioningState string `json:"provisioningState"`
		} `json:"properties"`
	}
	_ = json.Unmarshal(respBody, &vmResp)

	vmID := strings.TrimSpace(vmResp.ID)
	if vmID == "" {
		vmID = fmt.Sprintf("/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Compute/virtualMachines/%s",
			sess.subscriptionID, rg, name)
	}

	if !strings.EqualFold(strings.TrimSpace(vmResp.Properties.ProvisioningState), "Succeeded") {
		if err := sess.pollOperation(ctx, vmURL, headers.Get("Azure-AsyncOperation"), "vm create"); err != nil {
			return "", err
		}
	}
	return vmID, nil
}

func extractAzureResourceGroupFromARMID(armID string) string {
	trimmed := strings.TrimSpace(armID)
	parts := strings.Split(trimmed, "/")
	for i := range parts {
		if strings.EqualFold(parts[i], "resourceGroups") && i+1 < len(parts) && strings.TrimSpace(parts[i+1]) != "" {
			return strings.TrimSpace(parts[i+1])
		}
	}
	return ""
}

func appendUniqueFoldString(dst []string, val string) []string {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return dst
	}
	for _, existing := range dst {
		if strings.EqualFold(existing, trimmed) {
			return dst
		}
	}
	return append(dst, trimmed)
}

func (s *azureRestSession) listRGVMIDs(ctx context.Context, resourceGroup string) ([]string, error) {
	rg := strings.TrimSpace(resourceGroup)
	if rg == "" {
		return nil, errors.New("azure resource group is required")
	}
	q := url.Values{}
	q.Set("api-version", azureComputeAPIVersion)
	nextURL := fmt.Sprintf("%s/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Compute/virtualMachines?%s",
		s.baseURL,
		url.PathEscape(s.subscriptionID),
		url.PathEscape(rg),
		q.Encode(),
	)

	const maxPages = 100
	visited := make(map[string]struct{})
	var vmIDs []string

	for page := 0; nextURL != "" && page < maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if _, dup := visited[nextURL]; dup {
			break
		}
		visited[nextURL] = struct{}{}

		statusCode, _, body, err := s.doJSON(ctx, http.MethodGet, nextURL, nil, "rg virtual machines list")
		if err != nil {
			return nil, err
		}
		if statusCode == http.StatusNotFound {
			return []string{}, nil
		}
		if statusCode >= 400 {
			return nil, azureRESTAPIError("rg virtual machines list", statusCode, body)
		}

		var payload struct {
			Value []struct {
				ID string `json:"id"`
			} `json:"value"`
			NextLink string `json:"nextLink"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, fmt.Errorf("decode azure rg virtual machines response: %w", err)
		}
		for _, item := range payload.Value {
			vmIDs = appendUniqueFoldString(vmIDs, item.ID)
		}
		nextURL, err = resolveAzureNextLink(s.parsedBase, payload.NextLink)
		if err != nil {
			return nil, err
		}
	}
	return vmIDs, nil
}

func (s *azureRestSession) deleteARMResource(ctx context.Context, armID, apiVersion, label string) error {
	trimmed := strings.TrimSpace(armID)
	if !strings.HasPrefix(trimmed, "/") {
		return fmt.Errorf("azure %s requires a valid ARM resource ID, got %q", label, armID)
	}
	resourceURL := fmt.Sprintf("%s%s?api-version=%s", s.baseURL, trimmed, url.QueryEscape(apiVersion))
	statusCode, headers, body, err := s.doJSON(ctx, http.MethodDelete, resourceURL, nil, label)
	if err != nil {
		return err
	}
	if statusCode == http.StatusNotFound {
		return nil
	}
	if statusCode >= 400 {
		return azureRESTAPIError(label, statusCode, body)
	}
	if statusCode == http.StatusAccepted ||
		strings.TrimSpace(headers.Get("Azure-AsyncOperation")) != "" ||
		strings.TrimSpace(headers.Get("Location")) != "" {
		return s.pollDeleteOperation(ctx, resourceURL, headers, label)
	}
	return nil
}

func (s *azureRestSession) deleteResourceGroup(ctx context.Context, resourceGroup string) error {
	rg := strings.TrimSpace(resourceGroup)
	if rg == "" || strings.EqualFold(rg, "Default") {
		return fmt.Errorf("refusing to delete azure resource group %q", rg)
	}
	rgPath := fmt.Sprintf("/subscriptions/%s/resourceGroups/%s",
		url.PathEscape(s.subscriptionID),
		url.PathEscape(rg),
	)
	return s.deleteARMResource(ctx, rgPath, azureResourceGroupAPIVersion, "resource group delete")
}

// DeleteAzureVMREST deletes an Azure VM by ARM ID and waits for async completion.
func DeleteAzureVMREST(ctx context.Context, cfg AzureRestConfig, vmARMID string) error {
	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return err
	}
	return sess.deleteARMResource(ctx, vmARMID, azureComputeAPIVersion, "vm delete")
}

// DeleteAzureNetworkInterfaceREST deletes an Azure NIC by ARM ID and waits for async completion.
func DeleteAzureNetworkInterfaceREST(ctx context.Context, cfg AzureRestConfig, nicARMID string) error {
	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return err
	}
	return sess.deleteARMResource(ctx, nicARMID, azureNetworkAPIVersion, "nic delete")
}

// DeleteAzurePublicIPREST deletes an Azure Public IP by ARM ID and waits for async completion.
func DeleteAzurePublicIPREST(ctx context.Context, cfg AzureRestConfig, pipARMID string) error {
	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return err
	}
	return sess.deleteARMResource(ctx, pipARMID, azureNetworkAPIVersion, "public ip delete")
}

// DeleteAzureDiskREST deletes an Azure Managed Disk by ARM ID (ignoring 404) and waits for async completion.
func DeleteAzureDiskREST(ctx context.Context, cfg AzureRestConfig, diskARMID string) error {
	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return err
	}
	return sess.deleteARMResource(ctx, diskARMID, azureDiskAPIVersion, "disk delete")
}

func isAzurePerVMNSG(nsgName string, tags map[string]string, vmName string) bool {
	vmName = strings.TrimSpace(vmName)
	if vmName == "" {
		return false
	}
	nsgName = strings.TrimSpace(nsgName)
	if strings.EqualFold(nsgName, vmName+"-nsg") || strings.EqualFold(nsgName, buildAzurePerVMNSGName(vmName)) {
		return true
	}
	for k, v := range tags {
		if strings.EqualFold(strings.TrimSpace(k), "cloudex_owner_vm") && strings.EqualFold(strings.TrimSpace(v), vmName) {
			return true
		}
	}
	return false
}

func (s *azureRestSession) deleteNSGIfUnused(ctx context.Context, nsgARMID, requireOwnerVM string) error {
	trimmed := strings.TrimSpace(nsgARMID)
	if !strings.HasPrefix(trimmed, "/") {
		return fmt.Errorf("azure nsg delete requires a valid ARM resource ID, got %q", nsgARMID)
	}
	nsgURL := fmt.Sprintf("%s%s?api-version=%s", s.baseURL, trimmed, azureNetworkAPIVersion)
	statusCode, _, body, err := s.doJSON(ctx, http.MethodGet, nsgURL, nil, "nsg get")
	if err != nil {
		return err
	}
	if statusCode == http.StatusNotFound {
		return nil
	}
	if statusCode >= 400 {
		return azureRESTAPIError("nsg get", statusCode, body)
	}

	var nsg struct {
		Name       string            `json:"name"`
		Tags       map[string]string `json:"tags"`
		Properties struct {
			NetworkInterfaces []any `json:"networkInterfaces"`
			Subnets           []any `json:"subnets"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(body, &nsg); err != nil {
		return fmt.Errorf("decode azure nsg get response: %w", err)
	}
	if requireOwnerVM != "" {
		name := strings.TrimSpace(nsg.Name)
		if name == "" {
			name = lastPathSegment(trimmed)
		}
		if !isAzurePerVMNSG(name, nsg.Tags, requireOwnerVM) {
			return nil
		}
	}
	if len(nsg.Properties.NetworkInterfaces) > 0 || len(nsg.Properties.Subnets) > 0 {
		return nil
	}
	return s.deleteARMResource(ctx, trimmed, azureNetworkAPIVersion, "nsg delete")
}

// DeleteAzureNSGIfUnusedREST deletes an Azure NSG only after verifying via GET
// that both `properties.networkInterfaces` and `properties.subnets` are empty.
func DeleteAzureNSGIfUnusedREST(ctx context.Context, cfg AzureRestConfig, nsgARMID string) error {
	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return err
	}
	return sess.deleteNSGIfUnused(ctx, nsgARMID, "")
}

// DeleteAzureVMWithCleanupREST deletes an Azure VM either by safely deleting its
// entire dedicated resource group (after real-time ARM verification that no other VM
// resides in the group) or by strictly ordering individual cleanup:
// VM -> NIC(s) -> optional Public IP(s) -> OS disk -> optional Data Disk(s) -> unattached per-VM NSG(s).
func DeleteAzureVMWithCleanupREST(ctx context.Context, cfg AzureRestConfig, vmExternalID string, opts DeleteVMOptions) error {
	vmARMID := strings.TrimSpace(vmExternalID)
	if !strings.HasPrefix(vmARMID, "/") {
		return fmt.Errorf("azure vm delete requires a valid ARM resource ID, got %q", vmExternalID)
	}

	if opts.DeleteResourceGroup {
		rg := extractAzureResourceGroupFromARMID(vmARMID)
		if rg == "" || strings.EqualFold(rg, "Default") {
			return fmt.Errorf("refusing to delete azure resource group %q for VM %q", rg, vmARMID)
		}
		sess, err := initAzureRestSession(ctx, cfg)
		if err != nil {
			return err
		}
		vmIDs, err := sess.listRGVMIDs(ctx, rg)
		if err != nil {
			return err
		}
		otherCount := 0
		for _, id := range vmIDs {
			if !strings.EqualFold(strings.TrimSpace(id), vmARMID) {
				otherCount++
			}
		}
		if otherCount > 0 {
			return fmt.Errorf("resource group %q contains %d other VM(s); uncheck delete_resource_group to delete only this VM", rg, otherCount)
		}
		return sess.deleteResourceGroup(ctx, rg)
	}

	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return err
	}

	// 1. Read VM details (404 means already deleted).
	vmURL := fmt.Sprintf("%s%s?api-version=%s", sess.baseURL, vmARMID, azureComputeAPIVersion)
	vmStatus, _, vmBody, err := sess.doJSON(ctx, http.MethodGet, vmURL, nil, "vm get")
	if err != nil {
		return err
	}
	if vmStatus == http.StatusNotFound {
		return nil
	}
	if vmStatus >= 400 {
		return azureRESTAPIError("vm get", vmStatus, vmBody)
	}

	var vmSnapshot azureVMRebuildSnapshot
	if err := json.Unmarshal(vmBody, &vmSnapshot); err != nil {
		return fmt.Errorf("decode azure vm get response: %w", err)
	}

	vmName := strings.TrimSpace(vmSnapshot.Name)
	if vmName == "" {
		vmName = lastPathSegment(vmARMID)
	}

	var osDiskID string
	if vmSnapshot.Properties.StorageProfile.OsDisk.ManagedDisk != nil {
		osDiskID = strings.TrimSpace(vmSnapshot.Properties.StorageProfile.OsDisk.ManagedDisk.ID)
	}
	var dataDiskIDs []string
	for _, dd := range vmSnapshot.Properties.StorageProfile.DataDisks {
		if dd.ManagedDisk != nil {
			dataDiskIDs = appendUniqueFoldString(dataDiskIDs, dd.ManagedDisk.ID)
		}
	}
	var nicIDs []string
	for _, nicRef := range vmSnapshot.Properties.NetworkProfile.NetworkInterfaces {
		nicIDs = appendUniqueFoldString(nicIDs, nicRef.ID)
	}

	// 2. Read each attached NIC to collect bound Public IPs and NSGs before deleting the VM.
	var publicIPIDs []string
	var nsgIDs []string
	for _, nicID := range nicIDs {
		if !strings.HasPrefix(nicID, "/") {
			continue
		}
		nicURL := fmt.Sprintf("%s%s?api-version=%s", sess.baseURL, nicID, azureNetworkAPIVersion)
		nicStatus, _, nicBody, err := sess.doJSON(ctx, http.MethodGet, nicURL, nil, "nic get")
		if err != nil {
			return err
		}
		if nicStatus == http.StatusNotFound {
			continue
		}
		if nicStatus >= 400 {
			return azureRESTAPIError("nic get", nicStatus, nicBody)
		}
		var nic struct {
			Properties struct {
				NetworkSecurityGroup *struct {
					ID string `json:"id"`
				} `json:"networkSecurityGroup"`
				IPConfigurations []struct {
					Properties struct {
						PublicIPAddress *struct {
							ID string `json:"id"`
						} `json:"publicIPAddress"`
					} `json:"properties"`
				} `json:"ipConfigurations"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(nicBody, &nic); err != nil {
			return fmt.Errorf("decode azure nic get response: %w", err)
		}
		if nic.Properties.NetworkSecurityGroup != nil {
			nsgIDs = appendUniqueFoldString(nsgIDs, nic.Properties.NetworkSecurityGroup.ID)
		}
		for _, ipCfg := range nic.Properties.IPConfigurations {
			if ipCfg.Properties.PublicIPAddress != nil {
				publicIPIDs = appendUniqueFoldString(publicIPIDs, ipCfg.Properties.PublicIPAddress.ID)
			}
		}
	}

	// 3. Delete VM and poll to completion to release NIC and disk locks.
	if err := sess.deleteARMResource(ctx, vmARMID, azureComputeAPIVersion, "vm delete"); err != nil {
		return err
	}

	var cleanupErrs []error

	// 4. Delete NICs and wait for completion to release Public IP and NSG references.
	for _, nicID := range nicIDs {
		if err := sess.deleteARMResource(ctx, nicID, azureNetworkAPIVersion, "nic delete"); err != nil {
			cleanupErrs = append(cleanupErrs, fmt.Errorf("delete azure nic %s: %w", nicID, err))
		}
	}

	// 5. Optionally delete collected Public IPs.
	if opts.DeletePublicIP {
		for _, pipID := range publicIPIDs {
			if err := sess.deleteARMResource(ctx, pipID, azureNetworkAPIVersion, "public ip delete"); err != nil {
				cleanupErrs = append(cleanupErrs, fmt.Errorf("delete azure public ip %s: %w", pipID, err))
			}
		}
	}

	// 6. Clean up OS disk (ignore 404 when already removed by deleteOption=Delete).
	if osDiskID != "" {
		if err := sess.deleteARMResource(ctx, osDiskID, azureDiskAPIVersion, "os disk delete"); err != nil {
			cleanupErrs = append(cleanupErrs, fmt.Errorf("delete azure os disk %s: %w", osDiskID, err))
		}
	}

	// 7. Optionally delete collected Data Disks (ignore 404).
	if opts.DeleteDataDisks {
		for _, ddID := range dataDiskIDs {
			if err := sess.deleteARMResource(ctx, ddID, azureDiskAPIVersion, "data disk delete"); err != nil {
				cleanupErrs = append(cleanupErrs, fmt.Errorf("delete azure data disk %s: %w", ddID, err))
			}
		}
	}

	// 8. Clean up unattached per-VM NSGs (<vmName>-nsg or tag cloudex_owner_vm == vmName).
	for _, nsgID := range nsgIDs {
		if err := sess.deleteNSGIfUnused(ctx, nsgID, vmName); err != nil {
			slog.Warn("azure delete vm per-vm nsg cleanup failed", "vm_id", vmARMID, "nsg_id", nsgID, "error", err)
		}
	}

	return errors.Join(cleanupErrs...)
}

type azureVMRebuildSnapshot struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Location   string            `json:"location"`
	Zones      []string          `json:"zones"`
	Tags       map[string]string `json:"tags"`
	Properties struct {
		ProvisioningState string `json:"provisioningState"`
		HardwareProfile   struct {
			VMSize string `json:"vmSize"`
		} `json:"hardwareProfile"`
		NetworkProfile struct {
			NetworkInterfaces []struct {
				ID         string `json:"id"`
				Properties *struct {
					Primary      *bool  `json:"primary,omitempty"`
					DeleteOption string `json:"deleteOption,omitempty"`
				} `json:"properties,omitempty"`
			} `json:"networkInterfaces"`
		} `json:"networkProfile"`
		StorageProfile struct {
			OsDisk struct {
				OsType      string `json:"osType"`
				Name        string `json:"name"`
				Caching     string `json:"caching"`
				DiskSizeGB  int    `json:"diskSizeGB"`
				ManagedDisk *struct {
					ID                 string `json:"id"`
					StorageAccountType string `json:"storageAccountType"`
				} `json:"managedDisk"`
			} `json:"osDisk"`
			DataDisks []struct {
				Lun         int    `json:"lun"`
				Name        string `json:"name"`
				Caching     string `json:"caching"`
				DiskSizeGB  int    `json:"diskSizeGB"`
				ManagedDisk *struct {
					ID                 string `json:"id"`
					StorageAccountType string `json:"storageAccountType"`
				} `json:"managedDisk"`
			} `json:"dataDisks"`
		} `json:"storageProfile"`
		OsProfile *struct {
			ComputerName  string `json:"computerName"`
			AdminUsername string `json:"adminUsername"`
		} `json:"osProfile"`
	} `json:"properties"`
}

// RebuildAzureVMREST rebuilds an Azure VM's OS disk cleanly via direct ARM REST:
// GET current VM -> resolve Marketplace plan/terms -> PATCH NIC deleteOption="Detach"
// -> DELETE VM -> best-effort DELETE old OS disk -> PUT VM at exact same ARM ID
// preserving NICs (Private/Public IP & NSG), zones, tags, size, and attached data disks.
func RebuildAzureVMREST(ctx context.Context, cfg AzureRestConfig, region, vmExternalID string, opts RebuildRootOptions) (string, error) {
	vmARMID := strings.TrimSpace(vmExternalID)
	if !strings.HasPrefix(vmARMID, "/") {
		return "", fmt.Errorf("azure vm rebuild requires a valid ARM resource ID, got %q", vmExternalID)
	}
	rawImageID := strings.TrimSpace(opts.ImageID)
	if rawImageID == "" {
		return "", errors.New("image_id is required")
	}

	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return "", err
	}

	vmURL := fmt.Sprintf("%s%s?api-version=%s", sess.baseURL, vmARMID, azureComputeAPIVersion)

	// 1. Read current VM configuration.
	statusCode, _, getBody, err := sess.doJSON(ctx, http.MethodGet, vmURL, nil, "vm get")
	if err != nil {
		return "", err
	}
	if statusCode >= 400 {
		return "", azureRESTAPIError("vm get", statusCode, getBody)
	}
	var cur azureVMRebuildSnapshot
	if err := json.Unmarshal(getBody, &cur); err != nil {
		return "", fmt.Errorf("decode azure vm get response: %w", err)
	}

	location := strings.TrimSpace(cur.Location)
	if location == "" {
		location = strings.TrimSpace(region)
	}
	if location == "" {
		return "", errors.New("azure vm rebuild: unable to determine VM location")
	}
	vmName := strings.TrimSpace(cur.Name)
	if vmName == "" {
		vmName = lastPathSegment(vmARMID)
	}
	vmSize := strings.TrimSpace(cur.Properties.HardwareProfile.VMSize)
	if vmSize == "" {
		return "", errors.New("azure vm rebuild: existing VM missing hardwareProfile.vmSize")
	}
	if len(cur.Properties.NetworkProfile.NetworkInterfaces) == 0 {
		return "", errors.New("azure vm rebuild: existing VM has no network interfaces")
	}

	// 2. Parse target image and resolve Marketplace plan & legal terms BEFORE mutating VM.
	var imageRef map[string]any
	var plan *AzureImagePlan
	if strings.HasPrefix(strings.ToLower(rawImageID), "/subscriptions/") {
		imageRef = map[string]any{"id": rawImageID}
	} else {
		pub, offer, sku, ver, ok := ParseAzureImageURN(rawImageID)
		if !ok {
			return "", fmt.Errorf("invalid azure image_id %q: expected Publisher:Offer:Sku:Version or ARM resource ID", rawImageID)
		}
		if strings.TrimSpace(ver) == "" {
			ver = "latest"
		}
		imageRef = map[string]any{
			"publisher": pub,
			"offer":     offer,
			"sku":       sku,
			"version":   ver,
		}
		plan, err = sess.fetchMarketplaceImagePlan(ctx, location, pub, offer, sku, ver)
		if err != nil {
			return "", err
		}
		if plan != nil {
			if err := sess.ensureMarketplaceTermsAccepted(ctx, *plan); err != nil {
				return "", err
			}
		}
	}

	buildNICPayload := func(deleteOption string) []map[string]any {
		out := make([]map[string]any, 0, len(cur.Properties.NetworkProfile.NetworkInterfaces))
		for i, nic := range cur.Properties.NetworkProfile.NetworkInterfaces {
			nicProps := map[string]any{
				"deleteOption": deleteOption,
			}
			if nic.Properties != nil && nic.Properties.Primary != nil {
				nicProps["primary"] = *nic.Properties.Primary
			} else if len(cur.Properties.NetworkProfile.NetworkInterfaces) > 1 {
				nicProps["primary"] = (i == 0)
			}
			out = append(out, map[string]any{
				"id":         nic.ID,
				"properties": nicProps,
			})
		}
		return out
	}

	// 3. CRITICAL: Detach NIC deleteOption so DELETE VM preserves NICs, Private/Public IPs, and NSGs.
	patchPayload := map[string]any{
		"properties": map[string]any{
			"networkProfile": map[string]any{
				"networkInterfaces": buildNICPayload("Detach"),
			},
		},
	}
	patchStatus, patchHeaders, patchBody, err := sess.doJSON(ctx, http.MethodPatch, vmURL, patchPayload, "vm detach nics")
	if err != nil {
		return "", err
	}
	if patchStatus >= 400 {
		return "", azureRESTAPIError("vm detach nics", patchStatus, patchBody)
	}
	var patchResp struct {
		Properties struct {
			ProvisioningState string `json:"provisioningState"`
		} `json:"properties"`
	}
	_ = json.Unmarshal(patchBody, &patchResp)
	patchState := strings.TrimSpace(patchResp.Properties.ProvisioningState)
	if patchStatus == http.StatusAccepted ||
		strings.TrimSpace(patchHeaders.Get("Azure-AsyncOperation")) != "" ||
		(patchState != "" && !strings.EqualFold(patchState, "Succeeded")) {
		if err := sess.pollOperation(ctx, vmURL, patchHeaders.Get("Azure-AsyncOperation"), "vm detach nics"); err != nil {
			return "", err
		}
	}

	// 4. Delete the existing VM resource and wait for completion.
	delStatus, delHeaders, delBody, err := sess.doJSON(ctx, http.MethodDelete, vmURL, nil, "vm delete")
	if err != nil {
		return "", err
	}
	if delStatus != http.StatusNotFound && delStatus >= 400 {
		return "", azureRESTAPIError("vm delete", delStatus, delBody)
	}
	if delStatus == http.StatusAccepted || strings.TrimSpace(delHeaders.Get("Azure-AsyncOperation")) != "" {
		if err := sess.pollDeleteOperation(ctx, vmURL, delHeaders, "vm delete"); err != nil {
			return "", err
		}
	}

	// 5. Best-effort delete of the old OS disk (ignore 404; never abort VM recreation).
	if cur.Properties.StorageProfile.OsDisk.ManagedDisk != nil {
		oldOsDiskID := strings.TrimSpace(cur.Properties.StorageProfile.OsDisk.ManagedDisk.ID)
		if strings.HasPrefix(oldOsDiskID, "/") {
			diskURL := fmt.Sprintf("%s%s?api-version=%s", sess.baseURL, oldOsDiskID, azureDiskAPIVersion)
			diskStatus, diskHeaders, diskBody, diskErr := sess.doJSON(ctx, http.MethodDelete, diskURL, nil, "os disk delete")
			if diskErr != nil {
				slog.Warn("azure rebuild best-effort old os disk delete request failed", "vm_id", vmARMID, "disk_id", oldOsDiskID, "error", diskErr)
			} else if diskStatus == http.StatusNotFound {
				// Already auto-deleted by Azure.
			} else if diskStatus >= 400 {
				slog.Warn("azure rebuild best-effort old os disk delete returned error", "vm_id", vmARMID, "disk_id", oldOsDiskID, "status", diskStatus, "body", strings.TrimSpace(string(diskBody)))
			} else if diskStatus == http.StatusAccepted || strings.TrimSpace(diskHeaders.Get("Azure-AsyncOperation")) != "" {
				if pollErr := sess.pollDeleteOperation(ctx, diskURL, diskHeaders, "os disk delete"); pollErr != nil {
					slog.Warn("azure rebuild best-effort old os disk delete poll failed", "vm_id", vmARMID, "disk_id", oldOsDiskID, "error", pollErr)
				}
			}
		}
	}

	// 6. Recreate the VM at the exact same ARM ID with new image, preserved NICs, and attached data disks.
	rawOSType := strings.TrimSpace(opts.OSType)
	if rawOSType == "" {
		rawOSType = strings.TrimSpace(cur.Properties.StorageProfile.OsDisk.OsType)
	}
	isWindows := strings.EqualFold(rawOSType, "windows")

	existingComputerName := ""
	existingAdminUser := ""
	if cur.Properties.OsProfile != nil {
		existingComputerName = strings.TrimSpace(cur.Properties.OsProfile.ComputerName)
		existingAdminUser = strings.TrimSpace(cur.Properties.OsProfile.AdminUsername)
	}
	adminUser := strings.TrimSpace(opts.Account)
	if adminUser == "" || strings.EqualFold(adminUser, "root") {
		adminUser = existingAdminUser
	}
	if adminUser == "" || strings.EqualFold(adminUser, "root") {
		adminUser = "azureuser"
	}
	adminPass := opts.Password
	if adminPass == "" {
		gen, err := generateAzureRandomPassword()
		if err != nil {
			return "", fmt.Errorf("generate azure admin password: %w", err)
		}
		adminPass = gen
	}

	osProfile := map[string]any{
		"computerName":  sanitizeAzureComputerName(existingComputerName, vmName),
		"adminUsername": adminUser,
		"adminPassword": adminPass,
	}
	if strings.TrimSpace(opts.UserData) != "" {
		osProfile["customData"] = base64.StdEncoding.EncodeToString([]byte(opts.UserData))
	}
	if !isWindows && strings.TrimSpace(opts.PublicKey) != "" {
		osProfile["linuxConfiguration"] = map[string]any{
			"disablePasswordAuthentication": false,
			"ssh": map[string]any{
				"publicKeys": []map[string]any{
					{
						"path":    fmt.Sprintf("/home/%s/.ssh/authorized_keys", adminUser),
						"keyData": strings.TrimSpace(opts.PublicKey),
					},
				},
			},
		}
	}

	storageAccountType := ""
	if cur.Properties.StorageProfile.OsDisk.ManagedDisk != nil {
		storageAccountType = strings.TrimSpace(cur.Properties.StorageProfile.OsDisk.ManagedDisk.StorageAccountType)
	}
	if storageAccountType == "" {
		storageAccountType = "StandardSSD_LRS"
	}
	caching := strings.TrimSpace(cur.Properties.StorageProfile.OsDisk.Caching)
	if caching == "" {
		caching = "ReadWrite"
	}
	osDisk := map[string]any{
		"name":         fmt.Sprintf("vdisk_%s_%d", vmName, time.Now().UnixNano()),
		"caching":      caching,
		"createOption": "FromImage",
		"deleteOption": "Delete",
		"managedDisk": map[string]any{
			"storageAccountType": storageAccountType,
		},
	}
	if isWindows {
		osDisk["osType"] = "Windows"
	} else if strings.EqualFold(rawOSType, "linux") {
		osDisk["osType"] = "Linux"
	}

	diskSizeGB := opts.SysSizeGB
	if diskSizeGB <= 0 {
		diskSizeGB = cur.Properties.StorageProfile.OsDisk.DiskSizeGB
	}
	if diskSizeGB > 0 {
		if isWindows && diskSizeGB < 128 {
			diskSizeGB = 128
		}
		osDisk["diskSizeGB"] = diskSizeGB
	}

	storageProfile := map[string]any{
		"imageReference": imageRef,
		"osDisk":         osDisk,
	}
	if len(cur.Properties.StorageProfile.DataDisks) > 0 {
		dataDisks := make([]map[string]any, 0, len(cur.Properties.StorageProfile.DataDisks))
		for _, dd := range cur.Properties.StorageProfile.DataDisks {
			if dd.ManagedDisk == nil || strings.TrimSpace(dd.ManagedDisk.ID) == "" {
				continue
			}
			entry := map[string]any{
				"lun":          dd.Lun,
				"createOption": "Attach",
				"managedDisk": map[string]any{
					"id": strings.TrimSpace(dd.ManagedDisk.ID),
				},
			}
			if strings.TrimSpace(dd.Name) != "" {
				entry["name"] = strings.TrimSpace(dd.Name)
			}
			if strings.TrimSpace(dd.Caching) != "" {
				entry["caching"] = strings.TrimSpace(dd.Caching)
			}
			dataDisks = append(dataDisks, entry)
		}
		if len(dataDisks) > 0 {
			storageProfile["dataDisks"] = dataDisks
		}
	}

	putPayload := map[string]any{
		"location": location,
		"properties": map[string]any{
			"hardwareProfile": map[string]any{
				"vmSize": vmSize,
			},
			"storageProfile": storageProfile,
			"osProfile":      osProfile,
			"networkProfile": map[string]any{
				"networkInterfaces": buildNICPayload("Delete"),
			},
		},
	}
	if plan != nil {
		putPayload["plan"] = map[string]any{
			"name":      plan.Name,
			"product":   plan.Product,
			"publisher": plan.Publisher,
		}
	}
	if len(cur.Zones) > 0 {
		putPayload["zones"] = cur.Zones
	}
	if len(cur.Tags) > 0 {
		putPayload["tags"] = cur.Tags
	}

	putStatus, putHeaders, putBody, err := sess.doJSON(ctx, http.MethodPut, vmURL, putPayload, "vm rebuild")
	if err != nil {
		return "", err
	}
	if putStatus >= 400 {
		return "", azureRESTAPIError("vm rebuild", putStatus, putBody)
	}

	var putResp struct {
		Properties struct {
			ProvisioningState string `json:"provisioningState"`
		} `json:"properties"`
	}
	_ = json.Unmarshal(putBody, &putResp)
	if !strings.EqualFold(strings.TrimSpace(putResp.Properties.ProvisioningState), "Succeeded") {
		if err := sess.pollOperation(ctx, vmURL, putHeaders.Get("Azure-AsyncOperation"), "vm rebuild"); err != nil {
			return "", err
		}
	}

	return vmExternalID, nil
}

// ResolveAzureCuratedImages probes Azure Marketplace VM image versions concurrently
// (bounded worker pool of 4, reusing a single OAuth2 bearer token) for each curated
// catalog template, omitting templates unavailable (404/empty) in the target region
// while preserving original catalog ordering.
func ResolveAzureCuratedImages(ctx context.Context, cfg AzureRestConfig, region string, templates []CuratedImageTemplate) ([]CloudImage, error) {
	region = strings.TrimSpace(region)
	if region == "" {
		return nil, errors.New("azure region is required")
	}

	sess, err := initAzureRestSession(ctx, cfg)
	if err != nil {
		return nil, err
	}

	type probeJob struct {
		idx int
		tpl CuratedImageTemplate
	}
	jobs := make([]probeJob, 0, len(templates))
	for i, tpl := range templates {
		if strings.TrimSpace(tpl.AzureURN) == "" && len(tpl.AzureFallbackURNs) == 0 {
			continue
		}
		jobs = append(jobs, probeJob{idx: i, tpl: tpl})
	}
	if len(jobs) == 0 {
		return []CloudImage{}, nil
	}

	workCtx, cancelWork := context.WithCancel(ctx)
	defer cancelWork()

	results := make([]*CloudImage, len(templates))
	var (
		mu             sync.Mutex
		throttleErr    error
		firstNon404Err error
		non404Count    int
	)

	jobCh := make(chan probeJob, len(jobs))
	for _, j := range jobs {
		jobCh <- j
	}
	close(jobCh)

	const workerCount = 4
	workers := workerCount
	if len(jobs) < workers {
		workers = len(jobs)
	}

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobCh {
				if workCtx.Err() != nil {
					return
				}

				candidates := make([]string, 0, 1+len(job.tpl.AzureFallbackURNs))
				if strings.TrimSpace(job.tpl.AzureURN) != "" {
					candidates = append(candidates, strings.TrimSpace(job.tpl.AzureURN))
				}
				for _, fb := range job.tpl.AzureFallbackURNs {
					if trimmed := strings.TrimSpace(fb); trimmed != "" {
						candidates = append(candidates, trimmed)
					}
				}

				var non404Err error
				var resolved *CloudImage
				for _, candidateURN := range candidates {
					pub, offer, sku, _, ok := ParseAzureImageURN(candidateURN)
					if !ok {
						continue
					}
					probeCtx, cancelProbe := context.WithTimeout(workCtx, azureImageProbeTimeout)
					versionsURL := buildAzureImageVersionsURL(sess.baseURL, sess.subscriptionID, region, pub, offer, sku)
					statusCode, _, body, reqErr := sess.doJSON(probeCtx, http.MethodGet, versionsURL, nil, "vmimage versions")
					cancelProbe()

					if reqErr != nil {
						non404Err = reqErr
						break
					}
					if statusCode == http.StatusTooManyRequests {
						apiErr := azureRESTAPIError("vmimage versions", statusCode, body)
						mu.Lock()
						if throttleErr == nil {
							throttleErr = apiErr
						}
						mu.Unlock()
						cancelWork()
						return
					}
					if statusCode == http.StatusNotFound {
						continue
					}
					if statusCode >= 400 {
						non404Err = azureRESTAPIError("vmimage versions", statusCode, body)
						break
					}
					versions, decErr := decodeAzureVMImageVersions(body)
					if decErr != nil {
						non404Err = fmt.Errorf("decode azure vmimage versions for %s: %w", job.tpl.Key, decErr)
						break
					}
					if len(versions) == 0 || strings.TrimSpace(versions[0].Name) == "" {
						continue
					}
					latestVer := strings.TrimSpace(versions[0].Name)
					img := CloudImage{
						ExternalID:     candidateURN,
						RegionID:       region,
						ZoneID:         region,
						Name:           job.tpl.DisplayName,
						Status:         "available",
						OSType:         job.tpl.OSType,
						OSDistribution: job.tpl.OSDistribution,
						OSVersion:      fmt.Sprintf("%s (%s)", job.tpl.OSVersion, latestVer),
						OSArch:         job.tpl.OSArch,
						OwnerType:      "public",
						CatalogKey:     job.tpl.Key,
					}
					resolved = &img
					break
				}

				if resolved != nil {
					results[job.idx] = resolved
				} else if non404Err != nil {
					mu.Lock()
					non404Count++
					if firstNon404Err == nil {
						firstNon404Err = non404Err
					}
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()

	if throttleErr != nil {
		return nil, throttleErr
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if non404Count == len(jobs) && firstNon404Err != nil {
		return nil, firstNon404Err
	}

	out := make([]CloudImage, 0, len(jobs))
	for _, img := range results {
		if img != nil {
			out = append(out, *img)
		}
	}
	return out, nil
}
