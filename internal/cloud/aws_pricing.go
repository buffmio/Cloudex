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
	"math"
	"strconv"
	"strings"
	"time"

	awsSDK "github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/service/pricing"
	"github.com/aws/aws-sdk-go/service/pricing/pricingiface"
)

const (
	defaultAWSPublicIPHourly = 0.005
	awsGP3FreeIopsBaseline   = 3000
	maxAWSEC2PricingPages    = 50
	maxAWSEBSPricingPages    = 10
)

func newAWSPricingClient(spec AccountSpec) (pricingiface.PricingAPI, error) {
	sess, err := newAWSSession(spec, "us-east-1")
	if err != nil {
		return nil, err
	}
	return pricing.New(sess, &awsSDK.Config{Region: awsSDK.String("us-east-1")}), nil
}

func isAWSPricingPermissionError(err error) bool {
	return isAWSErrorCode(
		err,
		"AccessDeniedException",
		"AccessDenied",
		"UnauthorizedOperation",
		"Unauthorized",
		"OptInRequired",
	)
}

// FetchAWSRegionPricing retrieves on-demand USD EC2 compute, EBS storage, and
// public IPv4 pricing for regionID using the AWS Price List Query API.
// Missing IAM permissions (e.g. AccessDeniedException) degrade gracefully to
// Partial=true with err==nil and known constant rates.
func FetchAWSRegionPricing(ctx context.Context, pricingCli pricingiface.PricingAPI, regionID, skuName string) (RegionPricing, error) {
	if err := ctx.Err(); err != nil {
		return RegionPricing{}, err
	}
	regionTrimmed := strings.TrimSpace(regionID)
	if regionTrimmed == "" {
		return RegionPricing{}, errors.New("aws region is required")
	}
	if pricingCli == nil {
		return RegionPricing{}, errors.New("aws pricing client is required")
	}

	out := RegionPricing{
		Provider:          ProviderAWS,
		RegionID:          regionTrimmed,
		Currency:          "USD",
		Source:            "aws_pricing",
		FetchedAt:         time.Now().UTC(),
		Compute:           make(map[string]ComputeSkuPrice),
		Disks:             make(map[string]DiskTypePricing),
		PublicIPHourlyUSD: float64Ptr(defaultAWSPublicIPHourly),
	}

	skuTrimmed := strings.TrimSpace(skuName)
	ec2Specs := []struct {
		osName    string
		operation string
	}{
		{osName: "Linux", operation: "RunInstances"},
		{osName: "Windows", operation: "RunInstances:0002"},
	}

	for _, spec := range ec2Specs {
		filters := []*pricing.Filter{
			awsTermMatch("regionCode", regionTrimmed),
			awsTermMatch("productFamily", "Compute Instance"),
			awsTermMatch("operatingSystem", spec.osName),
			awsTermMatch("operation", spec.operation),
			awsTermMatch("preInstalledSw", "NA"),
			awsTermMatch("licenseModel", "No License required"),
			awsTermMatch("tenancy", "Shared"),
			awsTermMatch("capacitystatus", "Used"),
		}
		if skuTrimmed != "" {
			filters = append(filters, awsTermMatch("instanceType", skuTrimmed))
		}
		truncated, err := fetchAWSProductsPages(ctx, pricingCli, filters, maxAWSEC2PricingPages, func(item awsSDK.JSONValue) {
			consumeAWSEC2Product(out.Compute, item, skuTrimmed)
		})
		if err != nil {
			if ctx.Err() != nil {
				return RegionPricing{}, ctx.Err()
			}
			if isAWSPricingPermissionError(err) {
				out.Partial = true
				return out, nil
			}
			return RegionPricing{}, err
		}
		if truncated {
			out.Partial = true
		}
	}

	for _, family := range []string{"Storage", "System Operation"} {
		filters := []*pricing.Filter{
			awsTermMatch("regionCode", regionTrimmed),
			awsTermMatch("productFamily", family),
		}
		truncated, err := fetchAWSProductsPages(ctx, pricingCli, filters, maxAWSEBSPricingPages, func(item awsSDK.JSONValue) {
			consumeAWSEBSProduct(out.Disks, item)
		})
		if err != nil {
			if ctx.Err() != nil {
				return RegionPricing{}, ctx.Err()
			}
			if isAWSPricingPermissionError(err) {
				out.Partial = true
				return out, nil
			}
			return RegionPricing{}, err
		}
		if truncated {
			out.Partial = true
		}
	}

	return out, nil
}

func awsTermMatch(field, value string) *pricing.Filter {
	return &pricing.Filter{
		Type:  awsSDK.String(pricing.FilterTypeTermMatch),
		Field: awsSDK.String(field),
		Value: awsSDK.String(value),
	}
}

func fetchAWSProductsPages(
	ctx context.Context,
	cli pricingiface.PricingAPI,
	filters []*pricing.Filter,
	maxPages int,
	onProduct func(awsSDK.JSONValue),
) (bool, error) {
	var nextToken string
	seenTokens := make(map[string]struct{})

	for page := 0; page < maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		input := &pricing.GetProductsInput{
			ServiceCode:   awsSDK.String("AmazonEC2"),
			FormatVersion: awsSDK.String("aws_v1"),
			MaxResults:    awsSDK.Int64(100),
			Filters:       filters,
		}
		if nextToken != "" {
			input.NextToken = awsSDK.String(nextToken)
		}
		resp, err := cli.GetProductsWithContext(ctx, input)
		if err != nil {
			return false, err
		}
		if resp == nil {
			return false, nil
		}
		for _, item := range resp.PriceList {
			if item != nil {
				onProduct(item)
			}
		}
		next := strings.TrimSpace(awsSDK.StringValue(resp.NextToken))
		if next == "" {
			return false, nil
		}
		if _, dup := seenTokens[next]; dup {
			return true, nil
		}
		seenTokens[next] = struct{}{}
		nextToken = next
	}
	return nextToken != "", nil
}

func consumeAWSEC2Product(compute map[string]ComputeSkuPrice, item awsSDK.JSONValue, filterSku string) {
	attrs := extractAWSProductAttrs(item)
	if attrs == nil {
		return
	}
	instType := strings.TrimSpace(jsonString(attrs["instanceType"]))
	if instType == "" {
		return
	}
	if filterSku != "" && !strings.EqualFold(instType, filterSku) {
		return
	}
	if tenancy := strings.TrimSpace(jsonString(attrs["tenancy"])); tenancy != "" && !strings.EqualFold(tenancy, "Shared") {
		return
	}
	if capStatus := strings.TrimSpace(jsonString(attrs["capacitystatus"])); capStatus != "" && !strings.EqualFold(capStatus, "Used") {
		return
	}
	if preSW := strings.TrimSpace(jsonString(attrs["preInstalledSw"])); preSW != "" && !strings.EqualFold(preSW, "NA") {
		return
	}
	if licModel := strings.TrimSpace(jsonString(attrs["licenseModel"])); licModel != "" && !strings.EqualFold(licModel, "No License required") {
		return
	}

	osName := strings.TrimSpace(jsonString(attrs["operatingSystem"]))
	rate, ok := extractAWSOnDemandPrice(item, "Hrs")
	if !ok || rate <= 0 {
		return
	}

	cur := compute[instType]
	switch {
	case strings.EqualFold(osName, "Linux"):
		cur.LinuxHourlyUSD = minFloat64Ptr(cur.LinuxHourlyUSD, rate)
	case strings.EqualFold(osName, "Windows"):
		cur.WindowsHourlyUSD = minFloat64Ptr(cur.WindowsHourlyUSD, rate)
	default:
		return
	}
	compute[instType] = cur
}

func consumeAWSEBSProduct(disks map[string]DiskTypePricing, item awsSDK.JSONValue) {
	attrs := extractAWSProductAttrs(item)
	if attrs == nil {
		return
	}
	volType := strings.ToLower(strings.TrimSpace(jsonString(attrs["volumeApiName"])))
	switch volType {
	case "gp3", "gp2", "io2", "st1":
	default:
		return
	}
	usageType := strings.ToLower(strings.TrimSpace(jsonString(attrs["usagetype"])))
	if strings.Contains(usageType, "snapshot") {
		return
	}

	entry, exists := disks[volType]
	if !exists {
		entry = DiskTypePricing{Mode: "per_gb_month"}
	}
	if volType == "gp3" {
		entry.FreeIopsBaseline = awsGP3FreeIopsBaseline
	}

	updated := false
	if gbRate, ok := extractAWSOnDemandPrice(item, "GB-Mo"); ok && gbRate > 0 {
		entry.MonthlyPerGBUSD = minFloat64Ptr(entry.MonthlyPerGBUSD, gbRate)
		updated = true
	}
	if (volType == "gp3" || volType == "io2") && (usageType == "" || strings.Contains(usageType, "iops")) {
		if iopsRate, ok := extractAWSOnDemandPrice(item, "IOPS-Mo"); ok && iopsRate > 0 {
			entry.IopsMonthlyPerUnit = minFloat64Ptr(entry.IopsMonthlyPerUnit, iopsRate)
			updated = true
		}
	}
	if updated {
		disks[volType] = entry
	}
}

func extractAWSProductAttrs(item awsSDK.JSONValue) map[string]any {
	prod, _ := item["product"].(map[string]any)
	if prod == nil {
		return nil
	}
	attrs, _ := prod["attributes"].(map[string]any)
	return attrs
}

func extractAWSOnDemandPrice(item awsSDK.JSONValue, targetUnit string) (float64, bool) {
	terms, _ := item["terms"].(map[string]any)
	if terms == nil {
		return 0, false
	}
	onDemand, _ := terms["OnDemand"].(map[string]any)
	if onDemand == nil {
		return 0, false
	}

	bestFound := false
	bestBegin := math.MaxFloat64
	bestPrice := 0.0

	for _, rawTerm := range onDemand {
		term, _ := rawTerm.(map[string]any)
		if term == nil {
			continue
		}
		dims, _ := term["priceDimensions"].(map[string]any)
		for _, rawDim := range dims {
			dim, _ := rawDim.(map[string]any)
			if dim == nil {
				continue
			}
			unit := strings.TrimSpace(jsonString(dim["unit"]))
			if !strings.EqualFold(unit, targetUnit) {
				continue
			}
			pricePerUnit, _ := dim["pricePerUnit"].(map[string]any)
			if pricePerUnit == nil {
				continue
			}
			usd, ok := parseFlexibleFloat(pricePerUnit["USD"])
			if !ok || usd <= 0 {
				continue
			}
			begin := 0.0
			if b, ok := parseFlexibleFloat(dim["beginRange"]); ok {
				begin = b
			}
			if !bestFound || begin < bestBegin || (begin == bestBegin && usd < bestPrice) {
				bestFound = true
				bestBegin = begin
				bestPrice = usd
			}
		}
	}
	return bestPrice, bestFound
}

func jsonString(v any) string {
	s, _ := v.(string)
	return s
}

func parseFlexibleFloat(v any) (float64, bool) {
	switch val := v.(type) {
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	case float64:
		if math.IsNaN(val) || math.IsInf(val, 0) {
			return 0, false
		}
		return val, true
	case int:
		return float64(val), true
	case int64:
		return float64(val), true
	case json.Number:
		f, err := val.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	default:
		if val == nil {
			return 0, false
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(val)), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	}
}
