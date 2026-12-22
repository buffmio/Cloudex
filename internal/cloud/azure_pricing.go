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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"yunion.io/x/cloudmux/pkg/cloudprovider"
)

const (
	defaultAzureRetailPricesURL = "https://prices.azure.com/api/retail/prices"
	azureRetailPricesAPIVersion = "2023-01-01-preview"
	defaultAzurePublicIPHourly  = 0.005
	maxAzurePricingPages        = 20
)

var (
	azureManagedDiskLRSRegex = regexp.MustCompile(`^(E|P|S)(\d+) LRS Disk$`)
	azureDiskTierSizeByNum   = map[int]int{
		1:  4,
		2:  8,
		3:  16,
		4:  32,
		6:  64,
		10: 128,
		15: 256,
		20: 512,
		30: 1024,
		40: 2048,
		50: 4096,
		60: 8192,
		70: 16384,
		80: 32768,
	}
)

type azureRetailPriceItem struct {
	ProductName   string  `json:"productName"`
	SkuName       string  `json:"skuName"`
	MeterName     string  `json:"meterName"`
	ArmSkuName    string  `json:"armSkuName"`
	UnitOfMeasure string  `json:"unitOfMeasure"`
	Type          string  `json:"type"`
	RetailPrice   float64 `json:"retailPrice"`
}

// FetchAzureRegionPricing fetches on-demand USD compute, managed disk tier, and
// public IPv4 pricing from Azure's public Retail Prices API.
// When skuName is non-empty, only that armSkuName is queried for compute.
func FetchAzureRegionPricing(ctx context.Context, httpClient *http.Client, baseURL, regionID, skuName string) (RegionPricing, error) {
	if err := ctx.Err(); err != nil {
		return RegionPricing{}, err
	}
	regionTrimmed := strings.TrimSpace(regionID)
	if regionTrimmed == "" {
		return RegionPricing{}, errors.New("azure region is required")
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}

	resolvedBase := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if resolvedBase == "" {
		resolvedBase = defaultAzureRetailPricesURL
	}
	parsedBase, err := url.Parse(resolvedBase)
	if err != nil {
		return RegionPricing{}, fmt.Errorf("invalid azure retail prices base URL: %w", err)
	}

	regionKey := NormalizeAzureLocationKey(regionTrimmed)
	regionFilter := escapeODataString(regionKey)
	skuTrimmed := strings.TrimSpace(skuName)

	out := RegionPricing{
		Provider:  ProviderAzure,
		RegionID:  regionTrimmed,
		Currency:  "USD",
		Source:    "azure_retail_prices",
		FetchedAt: time.Now().UTC(),
		Compute:   make(map[string]ComputeSkuPrice),
		Disks:     make(map[string]DiskTypePricing),
	}

	vmFilter := fmt.Sprintf(
		"armRegionName eq '%s' and serviceName eq 'Virtual Machines' and priceType eq 'Consumption'",
		regionFilter,
	)
	if skuTrimmed != "" {
		vmFilter += fmt.Sprintf(" and armSkuName eq '%s'", escapeODataString(skuTrimmed))
	}
	vmTruncated, err := fetchAzureRetailPages(ctx, httpClient, parsedBase, vmFilter, maxAzurePricingPages, func(item azureRetailPriceItem) {
		consumeAzureVMPriceItem(out.Compute, item)
	})
	if err != nil {
		return RegionPricing{}, err
	}
	if vmTruncated {
		out.Partial = true
	}

	diskFilter := fmt.Sprintf(
		"armRegionName eq '%s' and serviceName eq 'Storage' and priceType eq 'Consumption' and (productName eq 'Standard SSD Managed Disks' or productName eq 'Premium SSD Managed Disks' or productName eq 'Standard HDD Managed Disks')",
		regionFilter,
	)
	diskTiers := map[string]map[string]DiskTierPrice{
		"StandardSSD_LRS": make(map[string]DiskTierPrice),
		"Premium_LRS":     make(map[string]DiskTierPrice),
		"Standard_LRS":    make(map[string]DiskTierPrice),
	}
	diskTruncated, err := fetchAzureRetailPages(ctx, httpClient, parsedBase, diskFilter, maxAzurePricingPages, func(item azureRetailPriceItem) {
		consumeAzureDiskPriceItem(diskTiers, item)
	})
	if err != nil {
		return RegionPricing{}, err
	}
	if diskTruncated {
		out.Partial = true
	}
	for diskType, byTier := range diskTiers {
		if len(byTier) == 0 {
			continue
		}
		tiers := make([]DiskTierPrice, 0, len(byTier))
		for _, tier := range byTier {
			tiers = append(tiers, tier)
		}
		sort.Slice(tiers, func(i, j int) bool {
			if tiers[i].MaxSizeGB != tiers[j].MaxSizeGB {
				return tiers[i].MaxSizeGB < tiers[j].MaxSizeGB
			}
			return tiers[i].Name < tiers[j].Name
		})
		out.Disks[diskType] = DiskTypePricing{
			Mode:  "tier_month",
			Tiers: tiers,
		}
	}

	ipFilter := fmt.Sprintf(
		"armRegionName eq '%s' and serviceName eq 'Virtual Network' and productName eq 'IP Addresses' and priceType eq 'Consumption'",
		regionFilter,
	)
	var publicIPHourly *float64
	ipTruncated, err := fetchAzureRetailPages(ctx, httpClient, parsedBase, ipFilter, 5, func(item azureRetailPriceItem) {
		if item.RetailPrice <= 0 || !strings.EqualFold(strings.TrimSpace(item.UnitOfMeasure), "1 Hour") {
			return
		}
		if item.Type != "" && !strings.EqualFold(strings.TrimSpace(item.Type), "Consumption") {
			return
		}
		if strings.EqualFold(strings.TrimSpace(item.MeterName), "Standard IPv4 Static Public IP") {
			publicIPHourly = minFloat64Ptr(publicIPHourly, item.RetailPrice)
		}
	})
	if err != nil {
		if ctx.Err() != nil {
			return RegionPricing{}, ctx.Err()
		}
		out.Partial = true
	} else if ipTruncated {
		out.Partial = true
	}
	if publicIPHourly == nil {
		publicIPHourly = float64Ptr(defaultAzurePublicIPHourly)
	}
	out.PublicIPHourlyUSD = publicIPHourly

	return out, nil
}

func escapeODataString(s string) string {
	return strings.ReplaceAll(strings.TrimSpace(s), "'", "''")
}

func buildAzureRetailQueryURL(base *url.URL, filter string) string {
	u := *base
	q := u.Query()
	q.Set("api-version", azureRetailPricesAPIVersion)
	q.Set("currencyCode", "USD")
	q.Set("$filter", filter)
	u.RawQuery = q.Encode()
	return u.String()
}

func urlPortOrDefault(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	default:
		return ""
	}
}

func resolveAzureRetailNextLink(base *url.URL, rawNext string) (string, error) {
	rawNext = strings.TrimSpace(rawNext)
	if rawNext == "" {
		return "", nil
	}
	parsedNext, err := url.Parse(rawNext)
	if err != nil {
		return "", fmt.Errorf("invalid azure retail nextLink: %w", err)
	}
	resolved := base.ResolveReference(parsedNext)
	if !strings.EqualFold(resolved.Scheme, base.Scheme) ||
		!strings.EqualFold(resolved.Hostname(), base.Hostname()) ||
		urlPortOrDefault(resolved) != urlPortOrDefault(base) {
		return "", fmt.Errorf("azure retail nextLink origin %q does not match base origin %q",
			resolved.Scheme+"://"+resolved.Host, base.Scheme+"://"+base.Host)
	}
	if resolved.User != nil {
		return "", errors.New("azure retail nextLink must not contain userinfo")
	}
	return resolved.String(), nil
}

func fetchAzureRetailPages(
	ctx context.Context,
	httpClient *http.Client,
	base *url.URL,
	filter string,
	maxPages int,
	onItem func(azureRetailPriceItem),
) (bool, error) {
	nextURL := buildAzureRetailQueryURL(base, filter)
	visited := make(map[string]struct{})

	for page := 0; nextURL != "" && page < maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if _, dup := visited[nextURL]; dup {
			return true, nil
		}
		visited[nextURL] = struct{}{}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, nextURL, nil)
		if err != nil {
			return false, fmt.Errorf("build azure retail prices request: %w", err)
		}
		req.Header.Set("Accept", "application/json")

		resp, err := httpClient.Do(req)
		if err != nil {
			return false, fmt.Errorf("azure retail prices request failed: %w", err)
		}
		rawNext, decodeErr := streamAzureRetailPage(resp, onItem)
		resp.Body.Close()
		if decodeErr != nil {
			return false, decodeErr
		}

		nextURL, err = resolveAzureRetailNextLink(base, rawNext)
		if err != nil {
			return false, err
		}
	}
	return nextURL != "", nil
}

func streamAzureRetailPage(resp *http.Response, onItem func(azureRetailPriceItem)) (string, error) {
	if resp.StatusCode == http.StatusTooManyRequests {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return "", fmt.Errorf("azure retail prices api %w (status %d)", cloudprovider.ErrTooManyRequests, resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return "", fmt.Errorf("azure retail prices api status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	dec := json.NewDecoder(io.LimitReader(resp.Body, 32<<20))
	tok, err := dec.Token()
	if err != nil {
		return "", fmt.Errorf("decode azure retail prices response: %w", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return "", fmt.Errorf("decode azure retail prices response: expected JSON object")
	}

	var nextPageLink string
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return "", fmt.Errorf("decode azure retail prices key: %w", err)
		}
		key, _ := keyTok.(string)
		switch key {
		case "Items":
			arrTok, err := dec.Token()
			if err != nil {
				return "", fmt.Errorf("decode azure retail prices Items: %w", err)
			}
			if arrTok == nil {
				continue
			}
			delim, ok := arrTok.(json.Delim)
			if !ok || delim != '[' {
				return "", fmt.Errorf("decode azure retail prices Items: expected array")
			}
			for dec.More() {
				var item azureRetailPriceItem
				if err := dec.Decode(&item); err != nil {
					return "", fmt.Errorf("decode azure retail price item: %w", err)
				}
				onItem(item)
			}
			endArrTok, err := dec.Token()
			if err != nil {
				return "", fmt.Errorf("decode azure retail prices Items end: %w", err)
			}
			if delim, ok := endArrTok.(json.Delim); !ok || delim != ']' {
				return "", fmt.Errorf("decode azure retail prices Items end: expected array close")
			}
		case "NextPageLink":
			var link string
			if err := dec.Decode(&link); err != nil {
				return "", fmt.Errorf("decode azure retail prices NextPageLink: %w", err)
			}
			nextPageLink = link
		default:
			var discard json.RawMessage
			if err := dec.Decode(&discard); err != nil {
				return "", fmt.Errorf("decode azure retail prices field %q: %w", key, err)
			}
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return "", fmt.Errorf("decode azure retail prices response end: %w", err)
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return "", fmt.Errorf("decode azure retail prices response end: expected JSON object close")
	}
	return nextPageLink, nil
}

func consumeAzureVMPriceItem(compute map[string]ComputeSkuPrice, item azureRetailPriceItem) {
	if item.RetailPrice <= 0 {
		return
	}
	if item.Type != "" && !strings.EqualFold(strings.TrimSpace(item.Type), "Consumption") {
		return
	}
	if !strings.EqualFold(strings.TrimSpace(item.UnitOfMeasure), "1 Hour") {
		return
	}
	productName := strings.TrimSpace(item.ProductName)
	if !strings.HasPrefix(productName, "Virtual Machines") {
		return
	}
	if isExcludedAzureVMProduct(productName, item.SkuName, item.MeterName) {
		return
	}
	sku := strings.TrimSpace(item.ArmSkuName)
	if sku == "" {
		return
	}

	cur := compute[sku]
	if strings.Contains(strings.ToLower(productName), "windows") {
		cur.WindowsHourlyUSD = minFloat64Ptr(cur.WindowsHourlyUSD, item.RetailPrice)
	} else {
		cur.LinuxHourlyUSD = minFloat64Ptr(cur.LinuxHourlyUSD, item.RetailPrice)
	}
	compute[sku] = cur
}

func isExcludedAzureVMProduct(productName, skuName, meterName string) bool {
	for _, field := range []string{productName, skuName, meterName} {
		lower := strings.ToLower(field)
		for _, marker := range []string{"spot", "low priority", "dedicated host", "cloud services", "promo"} {
			if strings.Contains(lower, marker) {
				return true
			}
		}
	}
	return false
}

func consumeAzureDiskPriceItem(diskTiers map[string]map[string]DiskTierPrice, item azureRetailPriceItem) {
	if item.RetailPrice <= 0 {
		return
	}
	if item.Type != "" && !strings.EqualFold(strings.TrimSpace(item.Type), "Consumption") {
		return
	}
	if !strings.EqualFold(strings.TrimSpace(item.UnitOfMeasure), "1/Month") {
		return
	}

	var diskType, wantPrefix string
	switch strings.TrimSpace(item.ProductName) {
	case "Standard SSD Managed Disks":
		diskType = "StandardSSD_LRS"
		wantPrefix = "E"
	case "Premium SSD Managed Disks":
		diskType = "Premium_LRS"
		wantPrefix = "P"
	case "Standard HDD Managed Disks":
		diskType = "Standard_LRS"
		wantPrefix = "S"
	default:
		return
	}

	m := azureManagedDiskLRSRegex.FindStringSubmatch(strings.TrimSpace(item.MeterName))
	if len(m) != 3 || m[1] != wantPrefix {
		return
	}
	tierNum, err := strconv.Atoi(m[2])
	if err != nil {
		return
	}
	if wantPrefix == "S" && tierNum < 4 {
		return
	}
	maxGB, ok := azureDiskTierSizeByNum[tierNum]
	if !ok {
		return
	}

	tierName := m[1] + m[2]
	existing, found := diskTiers[diskType][tierName]
	if !found || item.RetailPrice < existing.MonthlyUSD {
		diskTiers[diskType][tierName] = DiskTierPrice{
			Name:       tierName,
			MaxSizeGB:  maxGB,
			MonthlyUSD: item.RetailPrice,
		}
	}
}

func float64Ptr(v float64) *float64 {
	return &v
}

func minFloat64Ptr(cur *float64, v float64) *float64 {
	if cur == nil || v < *cur {
		return float64Ptr(v)
	}
	return cur
}
