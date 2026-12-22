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
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
	googleOAuth "golang.org/x/oauth2/google"
	"yunion.io/x/cloudmux/pkg/cloudprovider"
)

const (
	defaultGCPBillingCatalogURL = "https://cloudbilling.googleapis.com"
	gcpComputeEngineServiceID   = "6F81-5844-456A"
	gcpCloudBillingScope        = "https://www.googleapis.com/auth/cloud-billing.readonly"
	defaultGCPPublicIPHourly    = 0.004
	maxGCPBillingPages          = 30
)

var errGCPBillingMissingCredentials = errors.New("gcp billing credentials are not configured")

type gcpFlexInt64 int64

func (v *gcpFlexInt64) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*v = 0
		return nil
	}
	if strings.HasPrefix(trimmed, `"`) {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*v = 0
			return nil
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return err
		}
		*v = gcpFlexInt64(n)
		return nil
	}
	var n int64
	if err := json.Unmarshal(data, &n); err != nil {
		return err
	}
	*v = gcpFlexInt64(n)
	return nil
}

type gcpBillingSku struct {
	Description    string   `json:"description"`
	ServiceRegions []string `json:"serviceRegions"`
	Category       struct {
		ResourceFamily string `json:"resourceFamily"`
		ResourceGroup  string `json:"resourceGroup"`
		UsageType      string `json:"usageType"`
	} `json:"category"`
	PricingInfo []struct {
		PricingExpression struct {
			UsageUnit       string  `json:"usageUnit"`
			DisplayQuantity float64 `json:"displayQuantity"`
			TieredRates     []struct {
				StartUsageAmount float64 `json:"startUsageAmount"`
				UnitPrice        struct {
					CurrencyCode string       `json:"currencyCode"`
					Units        gcpFlexInt64 `json:"units"`
					Nanos        int64        `json:"nanos"`
				} `json:"unitPrice"`
			} `json:"tieredRates"`
		} `json:"pricingExpression"`
	} `json:"pricingInfo"`
}

type gcpCatalogRates struct {
	familyCore         map[string]float64
	familyRAM          map[string]float64
	sharedCore         map[string]float64
	diskPerGB          map[string]float64
	winLicenseRegional *float64
	winLicenseGlobal   *float64
	publicIPRegional   *float64
	publicIPGlobal     *float64
}

func newGCPBillingHTTPClient(ctx context.Context, spec AccountSpec) (*http.Client, error) {
	clientEmail := strings.TrimSpace(spec.ClientEmail)
	privateKey := strings.ReplaceAll(strings.TrimSpace(spec.PrivateKey), `\n`, "\n")
	if clientEmail == "" || privateKey == "" {
		return nil, errGCPBillingMissingCredentials
	}

	proxyFunc, err := parseProxyFunc(spec.ProxyURL)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = proxyFunc
	baseHTTPClient := &http.Client{
		Timeout:   45 * time.Second,
		Transport: transport,
	}

	saPayload := struct {
		Type         string `json:"type"`
		ProjectID    string `json:"project_id,omitempty"`
		PrivateKeyID string `json:"private_key_id,omitempty"`
		PrivateKey   string `json:"private_key"`
		ClientEmail  string `json:"client_email"`
		TokenURI     string `json:"token_uri"`
	}{
		Type:         "service_account",
		ProjectID:    strings.TrimSpace(spec.ProjectID),
		PrivateKeyID: strings.TrimSpace(spec.PrivateKeyID),
		PrivateKey:   privateKey,
		ClientEmail:  clientEmail,
		TokenURI:     googleOAuth.JWTTokenURL,
	}
	saJSON, err := json.Marshal(saPayload)
	if err != nil {
		return nil, fmt.Errorf("encode gcp service account json: %w", err)
	}

	oauthCtx := context.WithValue(ctx, oauth2.HTTPClient, baseHTTPClient)
	creds, err := googleOAuth.CredentialsFromJSON(oauthCtx, saJSON, gcpCloudBillingScope)
	if err != nil {
		return nil, err
	}
	return oauth2.NewClient(oauthCtx, creds.TokenSource), nil
}

// FetchGCPRegionPricing fetches Compute Engine catalog SKUs from Google Cloud
// Billing API, streaming each page to retain only region-matched rates (never
// storing raw catalog payloads in memory) and computing hourly USD prices for skus.
func FetchGCPRegionPricing(ctx context.Context, httpClient *http.Client, baseURL, regionID, skuName string, skus []CloudSku) (RegionPricing, error) {
	if err := ctx.Err(); err != nil {
		return RegionPricing{}, err
	}
	regionTrimmed := strings.TrimSpace(regionID)
	if regionTrimmed == "" {
		return RegionPricing{}, errors.New("gcp region is required")
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 45 * time.Second}
	}

	catalogURL, err := resolveGCPCatalogSKUsURL(baseURL)
	if err != nil {
		return RegionPricing{}, err
	}

	out := RegionPricing{
		Provider:          ProviderGoogle,
		RegionID:          regionTrimmed,
		Currency:          "USD",
		Source:            "gcp_billing_catalog",
		FetchedAt:         time.Now().UTC(),
		Compute:           make(map[string]ComputeSkuPrice),
		Disks:             make(map[string]DiskTypePricing),
		PublicIPHourlyUSD: float64Ptr(defaultGCPPublicIPHourly),
	}

	rates := gcpCatalogRates{
		familyCore: make(map[string]float64),
		familyRAM:  make(map[string]float64),
		sharedCore: make(map[string]float64),
		diskPerGB:  make(map[string]float64),
	}

	var pageToken string
	seenTokens := make(map[string]struct{})
	for page := 0; page < maxGCPBillingPages; page++ {
		if err := ctx.Err(); err != nil {
			return RegionPricing{}, err
		}

		reqURL := *catalogURL
		q := reqURL.Query()
		q.Set("currencyCode", "USD")
		q.Set("pageSize", "5000")
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		reqURL.RawQuery = q.Encode()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL.String(), nil)
		if err != nil {
			return RegionPricing{}, fmt.Errorf("build gcp billing catalog request: %w", err)
		}
		req.Header.Set("Accept", "application/json")

		resp, err := httpClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return RegionPricing{}, ctx.Err()
			}
			if isGCPAuthPermissionError(err) {
				out.Partial = true
				return out, nil
			}
			return RegionPricing{}, fmt.Errorf("gcp billing catalog request failed: %w", err)
		}

		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			out.Partial = true
			return out, nil
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			return RegionPricing{}, fmt.Errorf("gcp billing catalog api %w (status %d)", cloudprovider.ErrTooManyRequests, resp.StatusCode)
		}
		if resp.StatusCode >= 400 {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
			resp.Body.Close()
			return RegionPricing{}, fmt.Errorf("gcp billing catalog api status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}

		nextToken, decodeErr := streamGCPBillingPage(resp.Body, regionTrimmed, &rates)
		resp.Body.Close()
		if decodeErr != nil {
			return RegionPricing{}, decodeErr
		}
		nextToken = strings.TrimSpace(nextToken)
		if nextToken == "" {
			pageToken = ""
			break
		}
		if _, dup := seenTokens[nextToken]; dup {
			out.Partial = true
			break
		}
		seenTokens[nextToken] = struct{}{}
		pageToken = nextToken
	}
	if pageToken != "" {
		out.Partial = true
	}

	if rates.publicIPRegional != nil {
		out.PublicIPHourlyUSD = rates.publicIPRegional
	} else if rates.publicIPGlobal != nil {
		out.PublicIPHourlyUSD = rates.publicIPGlobal
	}

	for diskType, rate := range rates.diskPerGB {
		if rate <= 0 {
			continue
		}
		out.Disks[diskType] = DiskTypePricing{
			Mode:            "per_gb_month",
			MonthlyPerGBUSD: float64Ptr(rate),
		}
	}

	winLicRate := 0.0
	if rates.winLicenseRegional != nil {
		winLicRate = *rates.winLicenseRegional
	} else if rates.winLicenseGlobal != nil {
		winLicRate = *rates.winLicenseGlobal
	}

	targets := selectGCPTargetSkus(skus, strings.TrimSpace(skuName), regionTrimmed)
	for _, sku := range targets {
		linuxHourly, ok := resolveGCPLinuxHourly(sku, rates)
		if !ok || linuxHourly <= 0 {
			out.Partial = true
			continue
		}
		price := ComputeSkuPrice{
			LinuxHourlyUSD: float64Ptr(linuxHourly),
		}
		family := gcpSkuFamily(sku)
		if winLicRate > 0 && family != "t2a" && sku.VCPU > 0 {
			winHourly := linuxHourly + winLicRate*float64(sku.VCPU)
			price.WindowsHourlyUSD = float64Ptr(winHourly)
		}
		out.Compute[sku.Name] = price
	}

	if strings.TrimSpace(skuName) != "" && len(out.Compute) == 0 {
		out.Partial = true
	}

	return out, nil
}

func resolveGCPCatalogSKUsURL(baseURL string) (*url.URL, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if trimmed == "" {
		trimmed = defaultGCPBillingCatalogURL
	}
	suffix := "/v1/services/" + gcpComputeEngineServiceID + "/skus"
	if !strings.HasSuffix(trimmed, suffix) {
		trimmed += suffix
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("invalid gcp billing catalog base URL: %w", err)
	}
	return u, nil
}

func isGCPAuthPermissionError(err error) bool {
	var retrieveErr *oauth2.RetrieveError
	if errors.As(err, &retrieveErr) && retrieveErr.Response != nil {
		code := retrieveErr.Response.StatusCode
		if code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusBadRequest {
			return true
		}
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "unauthorized") ||
		strings.Contains(lower, "forbidden") ||
		strings.Contains(lower, "access_denied") ||
		strings.Contains(lower, "permission")
}

func streamGCPBillingPage(r io.Reader, regionID string, rates *gcpCatalogRates) (string, error) {
	dec := json.NewDecoder(io.LimitReader(r, 64<<20))
	tok, err := dec.Token()
	if err != nil {
		return "", fmt.Errorf("decode gcp billing catalog response: %w", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return "", fmt.Errorf("decode gcp billing catalog response: expected JSON object")
	}

	var nextPageToken string
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return "", fmt.Errorf("decode gcp billing catalog key: %w", err)
		}
		key, _ := keyTok.(string)
		switch key {
		case "skus":
			arrTok, err := dec.Token()
			if err != nil {
				return "", fmt.Errorf("decode gcp billing catalog skus: %w", err)
			}
			if arrTok == nil {
				continue
			}
			delim, ok := arrTok.(json.Delim)
			if !ok || delim != '[' {
				return "", fmt.Errorf("decode gcp billing catalog skus: expected array")
			}
			for dec.More() {
				var sku gcpBillingSku
				if err := dec.Decode(&sku); err != nil {
					return "", fmt.Errorf("decode gcp billing sku: %w", err)
				}
				consumeGCPBillingSku(rates, regionID, sku)
			}
			endArrTok, err := dec.Token()
			if err != nil {
				return "", fmt.Errorf("decode gcp billing catalog skus end: %w", err)
			}
			if delim, ok := endArrTok.(json.Delim); !ok || delim != ']' {
				return "", fmt.Errorf("decode gcp billing catalog skus end: expected array close")
			}
		case "nextPageToken":
			if err := dec.Decode(&nextPageToken); err != nil {
				return "", fmt.Errorf("decode gcp billing catalog nextPageToken: %w", err)
			}
		default:
			var discard json.RawMessage
			if err := dec.Decode(&discard); err != nil {
				return "", fmt.Errorf("decode gcp billing catalog field %q: %w", key, err)
			}
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return "", fmt.Errorf("decode gcp billing catalog response end: %w", err)
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return "", fmt.Errorf("decode gcp billing catalog response end: expected JSON object close")
	}
	return nextPageToken, nil
}

func gcpSkuMatchesRegion(regions []string, target string) (isRegional bool, isGlobal bool) {
	for _, r := range regions {
		trimmed := strings.TrimSpace(r)
		if strings.EqualFold(trimmed, target) {
			isRegional = true
		} else if strings.EqualFold(trimmed, "global") {
			isGlobal = true
		}
	}
	return isRegional, isGlobal
}

func consumeGCPBillingSku(rates *gcpCatalogRates, regionID string, sku gcpBillingSku) {
	isRegional, isGlobal := gcpSkuMatchesRegion(sku.ServiceRegions, regionID)
	if !isRegional && !isGlobal {
		return
	}
	if sku.Category.UsageType != "" && !strings.EqualFold(strings.TrimSpace(sku.Category.UsageType), "OnDemand") {
		return
	}

	lower := strings.ToLower(strings.TrimSpace(sku.Description))
	if lower == "" || hasExcludedGCPDescriptionMarker(lower) {
		return
	}

	if isGCPExternalIPSku(lower, sku.Category.ResourceFamily) {
		if rate, ok := extractGCPHourlyRate(sku); ok && rate > 0 {
			if isRegional {
				rates.publicIPRegional = minFloat64Ptr(rates.publicIPRegional, rate)
			} else if isGlobal {
				rates.publicIPGlobal = minFloat64Ptr(rates.publicIPGlobal, rate)
			}
		}
		return
	}

	if isGCPWindowsLicenseSku(lower, sku.Category.ResourceFamily) {
		if rate, ok := extractGCPHourlyRate(sku); ok && rate > 0 {
			if isRegional {
				rates.winLicenseRegional = minFloat64Ptr(rates.winLicenseRegional, rate)
			} else if isGlobal {
				rates.winLicenseGlobal = minFloat64Ptr(rates.winLicenseGlobal, rate)
			}
		}
		return
	}

	// All compute and disk SKUs must match the target region directly.
	if !isRegional {
		return
	}

	if diskType, ok := classifyGCPDiskSku(lower, sku.Category.ResourceFamily); ok {
		if rate, ok := extractGCPMonthlyPerGiBRate(sku); ok && rate > 0 {
			setMinMapRate(rates.diskPerGB, diskType, rate)
		}
		return
	}

	if sharedName, ok := classifyGCPSharedCoreSku(lower); ok {
		if rate, ok := extractGCPHourlyRate(sku); ok && rate > 0 {
			setMinMapRate(rates.sharedCore, sharedName, rate)
		}
		return
	}

	family, kind, ok := classifyGCPComputeFamilySku(lower, sku.Category.ResourceGroup)
	if !ok {
		return
	}
	rate, ok := extractGCPHourlyRate(sku)
	if !ok || rate <= 0 {
		return
	}
	switch kind {
	case "core":
		setMinMapRate(rates.familyCore, family, rate)
	case "ram":
		setMinMapRate(rates.familyRAM, family, rate)
	}
}

func hasExcludedGCPDescriptionMarker(lower string) bool {
	for _, marker := range []string{
		"preemptible",
		"spot",
		"commit",
		"sole tenancy",
		"custom",
		"extended",
		"local ssd",
		"gpu",
		"tpu",
		"confidential",
		"nested",
		"snapshot",
		"regional",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func isGCPExternalIPSku(lower, resourceFamily string) bool {
	if strings.Contains(lower, "external ip charge on a standard vm") {
		return true
	}
	return strings.EqualFold(resourceFamily, "Network") &&
		strings.Contains(lower, "external ip charge") &&
		!strings.Contains(lower, "static") &&
		!strings.Contains(lower, "unused")
}

func isGCPWindowsLicenseSku(lower, resourceFamily string) bool {
	if !strings.Contains(lower, "windows server") {
		return false
	}
	for _, excluded := range []string{"sql", "byol", "f1-micro", "g1-small"} {
		if strings.Contains(lower, excluded) {
			return false
		}
	}
	return resourceFamily == "" ||
		strings.EqualFold(resourceFamily, "License") ||
		strings.Contains(lower, "licensing fee")
}

func classifyGCPDiskSku(lower, resourceFamily string) (string, bool) {
	if resourceFamily != "" && !strings.EqualFold(resourceFamily, "Storage") {
		return "", false
	}
	switch {
	case strings.Contains(lower, "hyperdisk balanced capacity"):
		return "hyperdisk-balanced", true
	case strings.Contains(lower, "ssd backed pd capacity"):
		return "pd-ssd", true
	case strings.Contains(lower, "balanced pd capacity"):
		return "pd-balanced", true
	case strings.Contains(lower, "storage pd capacity"):
		return "pd-standard", true
	default:
		return "", false
	}
}

func classifyGCPSharedCoreSku(lower string) (string, bool) {
	switch {
	case strings.HasPrefix(lower, "e2 micro"):
		return "e2-micro", true
	case strings.HasPrefix(lower, "e2 small"):
		return "e2-small", true
	case strings.HasPrefix(lower, "e2 medium"):
		return "e2-medium", true
	case strings.Contains(lower, "micro instance with burstable cpu") || strings.HasPrefix(lower, "f1 micro"):
		return "f1-micro", true
	case strings.Contains(lower, "small instance with 1 vcpu") || strings.HasPrefix(lower, "g1 small"):
		return "g1-small", true
	default:
		return "", false
	}
}

func classifyGCPComputeFamilySku(lower, resourceGroup string) (family string, kind string, ok bool) {
	isCore := strings.EqualFold(resourceGroup, "CPU") || strings.Contains(lower, " core")
	isRAM := strings.EqualFold(resourceGroup, "RAM") || strings.Contains(lower, " ram")
	if isCore == isRAM {
		return "", "", false
	}
	if isCore {
		kind = "core"
	} else {
		kind = "ram"
	}

	prefixes := []struct {
		prefix string
		family string
	}{
		{"n2d ", "n2d"},
		{"n2 ", "n2"},
		{"n1 predefined ", "n1"},
		{"n1 ", "n1"},
		{"n4 ", "n4"},
		{"c3d ", "c3d"},
		{"c3 ", "c3"},
		{"c2d ", "c2d"},
		{"c2 ", "c2"},
		{"compute optimized ", "c2"},
		{"t2d ", "t2d"},
		{"t2a ", "t2a"},
		{"e2 ", "e2"},
		{"m3 ", "m3"},
		{"m2 ", "m2"},
		{"m1 ", "m1"},
	}
	for _, p := range prefixes {
		if strings.HasPrefix(lower, p.prefix) {
			return p.family, kind, true
		}
	}
	return "", "", false
}

func extractGCPBasePositivePrice(sku gcpBillingSku) (usd float64, unit string, ok bool) {
	if len(sku.PricingInfo) == 0 {
		return 0, "", false
	}
	expr := sku.PricingInfo[0].PricingExpression
	displayQty := expr.DisplayQuantity
	if displayQty <= 0 {
		displayQty = 1
	}

	bestStart := math.MaxFloat64
	bestRate := 0.0
	found := false

	for _, tier := range expr.TieredRates {
		if tier.UnitPrice.CurrencyCode != "" && !strings.EqualFold(tier.UnitPrice.CurrencyCode, "USD") {
			continue
		}
		rate := (float64(tier.UnitPrice.Units) + float64(tier.UnitPrice.Nanos)/1e9) / displayQty
		if rate <= 0 || math.IsNaN(rate) || math.IsInf(rate, 0) {
			continue
		}
		if !found || tier.StartUsageAmount < bestStart {
			found = true
			bestStart = tier.StartUsageAmount
			bestRate = rate
		}
	}
	if !found {
		return 0, "", false
	}
	return bestRate, strings.TrimSpace(expr.UsageUnit), true
}

func extractGCPHourlyRate(sku gcpBillingSku) (float64, bool) {
	rate, unit, ok := extractGCPBasePositivePrice(sku)
	if !ok {
		return 0, false
	}
	switch strings.ToLower(unit) {
	case "", "h":
		return rate, true
	case "s":
		return rate * 3600, true
	case "d":
		return rate / 24, true
	case "mo":
		return rate / 730, true
	default:
		return 0, false
	}
}

func extractGCPMonthlyPerGiBRate(sku gcpBillingSku) (float64, bool) {
	rate, unit, ok := extractGCPBasePositivePrice(sku)
	if !ok {
		return 0, false
	}
	switch strings.ToLower(unit) {
	case "", "giby.mo", "gib.mo":
		return rate, true
	case "giby.h", "gib.h":
		return rate * 730, true
	case "giby.d", "gib.d":
		return rate * (730.0 / 24.0), true
	case "miby.mo", "mib.mo":
		return rate * 1024, true
	case "tiby.mo", "tib.mo":
		return rate / 1024, true
	default:
		return 0, false
	}
}

func setMinMapRate(m map[string]float64, key string, val float64) {
	if val <= 0 {
		return
	}
	if prev, exists := m[key]; !exists || val < prev {
		m[key] = val
	}
}

func selectGCPTargetSkus(skus []CloudSku, skuName, regionID string) []CloudSku {
	seen := make(map[string]struct{}, len(skus))
	targets := make([]CloudSku, 0, len(skus))
	for _, s := range skus {
		name := strings.TrimSpace(s.Name)
		if name == "" {
			continue
		}
		if skuName != "" && !strings.EqualFold(name, skuName) {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		targets = append(targets, s)
	}

	if skuName != "" && len(targets) == 0 {
		if parsed, ok := parseGCPMachineTypeSpec(skuName, regionID); ok {
			targets = append(targets, parsed)
		}
	}
	return targets
}

func parseGCPMachineTypeSpec(name, regionID string) (CloudSku, bool) {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return CloudSku{}, false
	}

	switch lower {
	case "e2-micro":
		return CloudSku{Name: name, InstanceTypeFamily: "e2", RegionID: regionID, VCPU: 2, MemoryMB: 1024}, true
	case "e2-small":
		return CloudSku{Name: name, InstanceTypeFamily: "e2", RegionID: regionID, VCPU: 2, MemoryMB: 2048}, true
	case "e2-medium":
		return CloudSku{Name: name, InstanceTypeFamily: "e2", RegionID: regionID, VCPU: 2, MemoryMB: 4096}, true
	case "f1-micro":
		return CloudSku{Name: name, InstanceTypeFamily: "f1", RegionID: regionID, VCPU: 1, MemoryMB: 614}, true
	case "g1-small":
		return CloudSku{Name: name, InstanceTypeFamily: "g1", RegionID: regionID, VCPU: 1, MemoryMB: 1740}, true
	}

	if vcpu, memMB := parseCustomGCPMachineType(lower); vcpu > 0 && memMB > 0 {
		family := "n1"
		if dash := strings.Index(lower, "-"); dash > 0 && !strings.HasPrefix(lower, "custom-") {
			family = lower[:dash]
		}
		return CloudSku{Name: name, InstanceTypeFamily: family, RegionID: regionID, VCPU: vcpu, MemoryMB: memMB}, true
	}

	parts := strings.Split(lower, "-")
	if len(parts) != 3 {
		return CloudSku{}, false
	}
	vcpu, err := strconv.Atoi(parts[2])
	if err != nil || vcpu <= 0 {
		return CloudSku{}, false
	}
	family := parts[0]
	var memMB int
	switch parts[1] {
	case "standard":
		if family == "n1" {
			memMB = 3840 * vcpu
		} else {
			memMB = 4096 * vcpu
		}
	case "highmem":
		if family == "n1" {
			memMB = 6656 * vcpu
		} else {
			memMB = 8192 * vcpu
		}
	case "highcpu":
		switch family {
		case "n1":
			memMB = int(math.Round(921.6 * float64(vcpu)))
		case "c3", "c3d":
			memMB = 2048 * vcpu
		default:
			memMB = 1024 * vcpu
		}
	default:
		return CloudSku{}, false
	}
	return CloudSku{
		Name:               name,
		InstanceTypeFamily: family,
		RegionID:           regionID,
		VCPU:               vcpu,
		MemoryMB:           memMB,
	}, true
}

func gcpSkuFamily(sku CloudSku) string {
	family := strings.ToLower(strings.TrimSpace(sku.InstanceTypeFamily))
	if family != "" {
		return family
	}
	name := strings.ToLower(strings.TrimSpace(sku.Name))
	if dash := strings.Index(name, "-"); dash > 0 {
		return name[:dash]
	}
	return ""
}

func resolveGCPLinuxHourly(sku CloudSku, rates gcpCatalogRates) (float64, bool) {
	lowerName := strings.ToLower(strings.TrimSpace(sku.Name))
	if rate, ok := rates.sharedCore[lowerName]; ok && rate > 0 {
		return rate, true
	}

	// Real GCP billing catalog may represent e2-micro/small/medium via E2 Core + E2 Ram fractions.
	if core, hasCore := rates.familyCore["e2"]; hasCore {
		if ram, hasRAM := rates.familyRAM["e2"]; hasRAM {
			switch lowerName {
			case "e2-micro":
				return 0.25*core + 1.0*ram, true
			case "e2-small":
				return 0.5*core + 2.0*ram, true
			case "e2-medium":
				return 1.0*core + 4.0*ram, true
			}
		}
	}

	family := gcpSkuFamily(sku)
	core, hasCore := rates.familyCore[family]
	ram, hasRAM := rates.familyRAM[family]
	if !hasCore || !hasRAM || sku.VCPU <= 0 || sku.MemoryMB <= 0 {
		return 0, false
	}
	memGiB := float64(sku.MemoryMB) / 1024.0
	return core*float64(sku.VCPU) + ram*memGiB, true
}
