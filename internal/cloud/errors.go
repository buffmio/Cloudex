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
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"yunion.io/x/cloudmux/pkg/cloudprovider"
	yerrors "yunion.io/x/pkg/errors"
	"yunion.io/x/pkg/util/cloudinit"
	"yunion.io/x/pkg/util/secrules"
)

var (
	throttleStatus429Regex = regexp.MustCompile(`(^|[^0-9a-zA-Z])429([^0-9a-zA-Z]|$)`)
	throttleSubstrings     = []string{
		"toomanyrequests",
		"too many requests",
		"throttling",
		"throttled",
		"requestlimitexceeded",
		"ratelimitexceeded",
		"rate limit exceeded",
		"rate_limit_exceeded",
		"userratelimitexceeded",
		"resource_exhausted",
		"resourceexhausted",
		"resourcecollectionrequeststhrottled",
	}
)

// IsThrottleError reports whether err represents a cloud API rate-limit or
// throttling condition across AWS, Azure, and GCP (HTTP 429, Throttling,
// RequestLimitExceeded, RateLimitExceeded, TooManyRequests, RESOURCE_EXHAUSTED).
func IsThrottleError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, cloudprovider.ErrTooManyRequests) || yerrors.Cause(err) == cloudprovider.ErrTooManyRequests {
		return true
	}

	msg := err.Error()
	if throttleStatus429Regex.MatchString(msg) {
		return true
	}
	lower := strings.ToLower(msg)
	for _, marker := range throttleSubstrings {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func isNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, cloudprovider.ErrNotFound) || yerrors.Cause(err) == cloudprovider.ErrNotFound
}

func appendUniqueString(dst []string, val string) []string {
	val = strings.TrimSpace(val)
	if val == "" {
		return dst
	}
	for _, existing := range dst {
		if existing == val {
			return dst
		}
	}
	return append(dst, val)
}

func lastPathSegment(s string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(s), "/")
	if trimmed == "" {
		return ""
	}
	if idx := strings.LastIndex(trimmed, "/"); idx >= 0 {
		return trimmed[idx+1:]
	}
	return trimmed
}

func normalizeVMStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "running":
		return "running"
	case "ready", "stopped", "deallocated", "terminated":
		return "stopped"
	case "starting", "staging":
		return "starting"
	case "stopping", "shutting-down", "deallocating":
		return "stopping"
	case "deploying", "provisioning", "pending", "creating", "updating":
		return "pending"
	case "deleting":
		return "deleting"
	case "suspend", "suspended":
		return "suspended"
	case "suspending":
		return "suspending"
	case "failed", "error":
		return "error"
	default:
		return "unknown"
	}
}

func vmPowerStateFromStatus(status string) string {
	switch status {
	case "running", "starting", "stopping", "suspending":
		return "on"
	case "stopped", "suspended", "pending", "deleting", "error":
		return "off"
	default:
		return "unknown"
	}
}

func normalizeDiskStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "ready", "available", "in-use", "succeeded":
		return "available"
	case "allocating", "creating", "updating":
		return "creating"
	case "dealloc", "deleting":
		return "deleting"
	case "alloc_failed", "failed", "error":
		return "error"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func normalizeSnapshotStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "ready", "completed", "succeeded", "uploading":
		return "ready"
	case "creating", "pending":
		return "creating"
	case "deleting":
		return "deleting"
	default:
		return "unknown"
	}
}

func normalizeEipStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "ready", "succeeded", "reserved", "in_use", "available":
		return "ready"
	case "allocate", "reserving", "updating":
		return "allocating"
	default:
		return "unknown"
	}
}

func mapCloudmuxSecRule(r cloudprovider.ISecurityGroupRule) []SecurityGroupRule {
	dir := "ingress"
	if r.GetDirection() == secrules.DIR_OUT {
		dir = "egress"
	}
	action := "allow"
	if r.GetAction() == secrules.SecurityRuleDeny {
		action = "deny"
	}
	proto := strings.ToLower(strings.TrimSpace(r.GetProtocol()))
	if proto == "" || proto == string(secrules.PROTO_ANY) {
		proto = "any"
	}
	ports := strings.TrimSpace(r.GetPorts())
	desc := r.GetDescription()
	priority := r.GetPriority()
	id := r.GetGlobalId()

	cidrs := r.GetCIDRs()
	if len(cidrs) == 0 {
		return []SecurityGroupRule{{
			ID:          id,
			Direction:   dir,
			Action:      action,
			Protocol:    proto,
			Ports:       ports,
			CIDR:        "0.0.0.0/0",
			Priority:    priority,
			Description: desc,
		}}
	}

	out := make([]SecurityGroupRule, 0, len(cidrs))
	for _, cidr := range cidrs {
		c := strings.TrimSpace(cidr)
		if c == "" {
			c = "0.0.0.0/0"
		}
		out = append(out, SecurityGroupRule{
			ID:          id,
			Direction:   dir,
			Action:      action,
			Protocol:    proto,
			Ports:       ports,
			CIDR:        c,
			Priority:    priority,
			Description: desc,
		})
	}
	return out
}

func normalizeSecRulePriority(p int, ignorePriority bool) int {
	if ignorePriority {
		return 0
	}
	if p <= 0 {
		return 100
	}
	return p
}

func secRuleSignature(r SecurityGroupRule, ignorePriority bool) string {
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
	if ports == "*" || ports == "all" || ports == "0-65535" {
		ports = ""
	}
	cidr := strings.TrimSpace(r.CIDR)
	if cidr == "" {
		cidr = "0.0.0.0/0"
	}
	priority := normalizeSecRulePriority(r.Priority, ignorePriority)
	return fmt.Sprintf("%s|%s|%s|%s|%s|%d", dir, act, proto, ports, cidr, priority)
}

func toCloudmuxRuleOptions(r SecurityGroupRule) (*cloudprovider.SecurityGroupRuleCreateOptions, error) {
	var dir secrules.TSecurityRuleDirection
	switch strings.ToLower(strings.TrimSpace(r.Direction)) {
	case "", "in", "inbound", "ingress":
		dir = secrules.DIR_IN
	case "out", "outbound", "egress":
		dir = secrules.DIR_OUT
	default:
		return nil, fmt.Errorf("invalid security group rule direction %q", r.Direction)
	}

	act := secrules.SecurityRuleAllow
	switch strings.ToLower(strings.TrimSpace(r.Action)) {
	case "", "allow":
		act = secrules.SecurityRuleAllow
	case "deny":
		act = secrules.SecurityRuleDeny
	default:
		return nil, fmt.Errorf("invalid security group rule action %q", r.Action)
	}

	proto := strings.ToLower(strings.TrimSpace(r.Protocol))
	if proto == "" || proto == "*" || proto == "all" {
		proto = secrules.PROTO_ANY
	}
	cidr := strings.TrimSpace(r.CIDR)
	if cidr == "" {
		cidr = "0.0.0.0/0"
	}
	priority := normalizeSecRulePriority(r.Priority, false)

	return &cloudprovider.SecurityGroupRuleCreateOptions{
		Desc:       r.Description,
		Priority:   priority,
		Protocol:   proto,
		Ports:      strings.TrimSpace(r.Ports),
		Direction:  dir,
		CIDR:       cidr,
		TargetType: cloudprovider.SecurityGroupRuleTargetTypeCidr,
		Action:     act,
	}, nil
}

type preparedSecRule struct {
	sig  string
	opts *cloudprovider.SecurityGroupRuleCreateOptions
}

func expandSecGroupRulePorts(r SecurityGroupRule) []SecurityGroupRule {
	raw := strings.TrimSpace(r.Ports)
	if !strings.Contains(raw, ",") {
		return []SecurityGroupRule{r}
	}
	parts := strings.Split(raw, ",")
	out := make([]SecurityGroupRule, 0, len(parts))
	for _, p := range parts {
		seg := strings.TrimSpace(p)
		if seg == "" {
			continue
		}
		clone := r
		clone.Ports = seg
		out = append(out, clone)
	}
	if len(out) == 0 {
		return []SecurityGroupRule{r}
	}
	return out
}

func syncCloudmuxSecurityGroupRules(ctx context.Context, sg cloudprovider.ICloudSecurityGroup, desired []SecurityGroupRule, ignorePriority bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	// Validate, expand comma-separated ports, and convert all desired rules before deleting any existing rules.
	desiredBySig := make(map[string]struct{}, len(desired))
	prepared := make([]preparedSecRule, 0, len(desired))
	for _, rawRule := range desired {
		for _, r := range expandSecGroupRulePorts(rawRule) {
			opts, err := toCloudmuxRuleOptions(r)
			if err != nil {
				return err
			}
			sig := secRuleSignature(r, ignorePriority)
			if _, dup := desiredBySig[sig]; dup {
				continue
			}
			desiredBySig[sig] = struct{}{}
			prepared = append(prepared, preparedSecRule{sig: sig, opts: opts})
		}
	}

	existing, err := sg.GetRules()
	if err != nil {
		return fmt.Errorf("get existing security group rules: %w", err)
	}

	existingSigs := make(map[string]struct{}, len(existing))
	for _, er := range existing {
		if err := ctx.Err(); err != nil {
			return err
		}
		rawMapped := mapCloudmuxSecRule(er)
		mapped := make([]SecurityGroupRule, 0, len(rawMapped))
		for _, mr := range rawMapped {
			mapped = append(mapped, expandSecGroupRulePorts(mr)...)
		}
		// Keep a multi-CIDR/multi-port rule only when every expanded entry stays desired.
		allDesired := len(mapped) > 0
		sigs := make([]string, 0, len(mapped))
		for _, mr := range mapped {
			sig := secRuleSignature(mr, ignorePriority)
			sigs = append(sigs, sig)
			if _, ok := desiredBySig[sig]; !ok {
				allDesired = false
			}
		}
		if allDesired {
			for _, sig := range sigs {
				existingSigs[sig] = struct{}{}
			}
			continue
		}
		if err := er.Delete(); err != nil {
			return fmt.Errorf("delete security group rule %s: %w", er.GetGlobalId(), err)
		}
	}

	for _, item := range prepared {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, exists := existingSigs[item.sig]; exists {
			continue
		}
		if _, err := sg.CreateRule(item.opts); err != nil {
			return fmt.Errorf("create security group rule: %w", err)
		}
	}
	return nil
}

func canonicalMetricFromCloudmux(mt cloudprovider.TMetricType) (name string, unit string, ok bool) {
	switch mt {
	case cloudprovider.VM_METRIC_TYPE_CPU_USAGE:
		return MetricCPUUsage, "%", true
	case cloudprovider.VM_METRIC_TYPE_NET_BPS_RX:
		return MetricNetRxBps, "B/s", true
	case cloudprovider.VM_METRIC_TYPE_NET_BPS_TX:
		return MetricNetTxBps, "B/s", true
	case cloudprovider.VM_METRIC_TYPE_DISK_IO_READ_BPS:
		return MetricDiskReadBps, "B/s", true
	case cloudprovider.VM_METRIC_TYPE_DISK_IO_WRITE_BPS:
		return MetricDiskWriteBps, "B/s", true
	case cloudprovider.VM_METRIC_TYPE_DISK_IO_READ_IOPS:
		return MetricDiskReadIOPS, "ops/s", true
	case cloudprovider.VM_METRIC_TYPE_DISK_IO_WRITE_IOPS:
		return MetricDiskWriteIOPS, "ops/s", true
	case cloudprovider.VM_METRIC_TYPE_MEM_USAGE:
		return MetricMemUsage, "%", true
	case cloudprovider.VM_METRIC_TYPE_DISK_USAGE:
		return MetricDiskUsage, "%", true
	default:
		return "", "", false
	}
}

func cloudmuxMetricTypeForCanonical(name string) (cloudprovider.TMetricType, bool) {
	switch name {
	case MetricCPUUsage:
		return cloudprovider.VM_METRIC_TYPE_CPU_USAGE, true
	case MetricNetRxBps:
		return cloudprovider.VM_METRIC_TYPE_NET_BPS_RX, true
	case MetricNetTxBps:
		return cloudprovider.VM_METRIC_TYPE_NET_BPS_TX, true
	case MetricDiskReadBps:
		return cloudprovider.VM_METRIC_TYPE_DISK_IO_READ_BPS, true
	case MetricDiskWriteBps:
		return cloudprovider.VM_METRIC_TYPE_DISK_IO_WRITE_BPS, true
	case MetricDiskReadIOPS:
		return cloudprovider.VM_METRIC_TYPE_DISK_IO_READ_IOPS, true
	case MetricDiskWriteIOPS:
		return cloudprovider.VM_METRIC_TYPE_DISK_IO_WRITE_IOPS, true
	case MetricMemUsage:
		return cloudprovider.VM_METRIC_TYPE_MEM_USAGE, true
	case MetricDiskUsage:
		return cloudprovider.VM_METRIC_TYPE_DISK_USAGE, true
	default:
		return "", false
	}
}

func defaultUnitForMetric(name string) string {
	switch name {
	case MetricCPUUsage, MetricMemUsage, MetricDiskUsage:
		return "%"
	case MetricDiskReadIOPS, MetricDiskWriteIOPS:
		return "ops/s"
	default:
		return "B/s"
	}
}

func normalizeMetricSeries(raw []cloudprovider.MetricValues, requested []string, includeAzureOptional bool) []MetricSeries {
	byName := make(map[string]*MetricSeries)
	for _, mv := range raw {
		name, defUnit, ok := canonicalMetricFromCloudmux(mv.MetricType)
		if !ok {
			continue
		}
		if (name == MetricMemUsage || name == MetricDiskUsage) && len(mv.Values) == 0 {
			continue
		}
		series, exists := byName[name]
		if !exists {
			unit := defUnit
			if strings.TrimSpace(mv.Unit) != "" {
				unit = mv.Unit
			}
			series = &MetricSeries{
				Name:   name,
				Unit:   unit,
				Points: make([]MetricPoint, 0, len(mv.Values)),
			}
			byName[name] = series
		}
		// Prefer populated points when a provider emits multiple sub-series (e.g. AWS DiskReadOps + EBSReadOps).
		if len(series.Points) == 0 && len(mv.Values) > 0 {
			for _, pt := range mv.Values {
				series.Points = append(series.Points, MetricPoint{
					Timestamp: pt.Timestamp,
					Value:     pt.Value,
					Tags:      pt.Tags,
				})
			}
		} else if len(mv.Values) > 0 && len(series.Points) > 0 {
			// Append points if timestamps differ; avoid duplicating identical series.
			existingTS := make(map[int64]struct{}, len(series.Points))
			for _, p := range series.Points {
				existingTS[p.Timestamp.Unix()] = struct{}{}
			}
			for _, pt := range mv.Values {
				if _, dup := existingTS[pt.Timestamp.Unix()]; !dup {
					series.Points = append(series.Points, MetricPoint{
						Timestamp: pt.Timestamp,
						Value:     pt.Value,
						Tags:      pt.Tags,
					})
				}
			}
		}
	}

	order := requested
	if len(order) == 0 {
		order = CoreMetricNames()
	}

	out := make([]MetricSeries, 0, len(order)+2)
	seen := make(map[string]struct{}, len(order)+2)
	for _, name := range order {
		seen[name] = struct{}{}
		if s, ok := byName[name]; ok {
			sort.Slice(s.Points, func(i, j int) bool {
				return s.Points[i].Timestamp.Before(s.Points[j].Timestamp)
			})
			out = append(out, *s)
		} else if name != MetricMemUsage && name != MetricDiskUsage {
			out = append(out, MetricSeries{
				Name:   name,
				Unit:   defaultUnitForMetric(name),
				Points: []MetricPoint{},
			})
		}
	}

	if includeAzureOptional {
		for _, optName := range []string{MetricMemUsage, MetricDiskUsage} {
			if _, already := seen[optName]; already {
				continue
			}
			if s, ok := byName[optName]; ok && len(s.Points) > 0 {
				sort.Slice(s.Points, func(i, j int) bool {
					return s.Points[i].Timestamp.Before(s.Points[j].Timestamp)
				})
				out = append(out, *s)
			}
		}
	}

	return out
}

const defaultCloudmuxMetricBucketSeconds = 60.0

// isCumulativeByteUnit reports whether a cloud metric unit represents cumulative bytes
// over an aggregation bucket (e.g. Azure Monitor "Bytes" for Network In/Out Total & Disk Read/Write Bytes)
// rather than an already-normalized per-second rate (e.g. "BytesPerSecond" or "B/s").
func isCumulativeByteUnit(unit string) bool {
	u := strings.ToLower(strings.TrimSpace(unit))
	return u == "bytes" || u == "byte" || u == "unitbytes"
}

func inferMetricBucketSeconds(points []MetricPoint, requestedIntervalSeconds int) float64 {
	if len(points) >= 2 && requestedIntervalSeconds > 60 {
		minDelta := 0
		for i := 1; i < len(points); i++ {
			d := int(points[i].Timestamp.Sub(points[i-1].Timestamp).Seconds())
			if d > 0 && (minDelta == 0 || d < minDelta) {
				minDelta = d
			}
		}
		if minDelta == requestedIntervalSeconds {
			return float64(requestedIntervalSeconds)
		}
	}
	return defaultCloudmuxMetricBucketSeconds
}

// normalizeProviderMetricRates converts provider-specific cumulative bucket totals returned by cloudmux
// into canonical per-second rates (B/s, ops/s) and normalizes canonical units:
//   - Azure: cloudmux hardcodes interval=PT1M (60s) and queries "Network In/Out Total" & "Disk Read/Write Bytes"
//     whose unit is "Bytes" (total bytes per minute), while IOPS ("CountPerSecond") and CPU ("Percent") are already rates.
//   - Google: cloudmux queries raw 60s DELTA counters (*_bytes_count, *_ops_count) without dividing by bucket duration.
func normalizeProviderMetricRates(provider Provider, series []MetricSeries, requestedIntervalSeconds int) []MetricSeries {
	for i := range series {
		s := &series[i]
		shouldDivide := false
		switch provider {
		case ProviderAzure:
			switch s.Name {
			case MetricNetRxBps, MetricNetTxBps, MetricDiskReadBps, MetricDiskWriteBps:
				shouldDivide = isCumulativeByteUnit(s.Unit)
			}
		case ProviderGoogle:
			switch s.Name {
			case MetricNetRxBps, MetricNetTxBps, MetricDiskReadBps, MetricDiskWriteBps,
				MetricDiskReadIOPS, MetricDiskWriteIOPS:
				shouldDivide = true
			}
		}

		if shouldDivide && len(s.Points) > 0 {
			bucketSec := inferMetricBucketSeconds(s.Points, requestedIntervalSeconds)
			for j := range s.Points {
				s.Points[j].Value = s.Points[j].Value / bucketSec
			}
		}
		s.Unit = defaultUnitForMetric(s.Name)
	}
	return series
}

func buildCloudInitUserData(osType, account, password, publicKey, rawUserData string) (string, error) {
	if strings.TrimSpace(password) == "" && strings.TrimSpace(publicKey) == "" {
		if strings.TrimSpace(rawUserData) == "" {
			return "", nil
		}
		cfg := cloudprovider.SManagedVMCreateConfig{
			OsType:   osType,
			UserData: rawUserData,
		}
		return cfg.GetUserData()
	}

	if account == "" {
		if strings.EqualFold(osType, "windows") {
			account = "Administrator"
		} else {
			account = "ubuntu"
		}
	}

	cfg := cloudprovider.SManagedVMCreateConfig{
		OsType:                          osType,
		Account:                         account,
		Password:                        password,
		PublicKey:                       publicKey,
		UserData:                        rawUserData,
		IsNeedInjectPasswordByCloudInit: true,
	}
	if strings.EqualFold(osType, "windows") {
		cfg.WindowsUserDataType = cloudprovider.CLOUD_EC2
		cfg.IsWindowsUserDataTypeNeedEncode = true
	}
	if err := cfg.InjectPasswordByCloudInit(); err != nil {
		return "", err
	}
	return cfg.GetUserData()
}

// buildGCPStartupScript produces plain-text shell or PowerShell script for GCE
// startup-script / windows-startup-script-ps1 metadata (not base64-encoded).
func buildGCPStartupScript(osType, account, password, publicKey, rawUserData string) (string, error) {
	if strings.TrimSpace(password) == "" && strings.TrimSpace(publicKey) == "" {
		return rawUserData, nil
	}

	if account == "" {
		if strings.EqualFold(osType, "windows") {
			account = "Administrator"
		} else {
			account = "ubuntu"
		}
	}

	conf := cloudinit.SCloudConfig{
		SshPwauth: cloudinit.SSH_PASSWORD_AUTH_ON,
	}
	if strings.TrimSpace(rawUserData) != "" {
		parsed, err := cloudinit.ParseUserData(rawUserData)
		if err != nil {
			return "", fmt.Errorf("parse user data: %w", err)
		}
		conf.Merge(parsed)
	}
	user := cloudinit.NewUser(account)
	if password != "" {
		user.Password(password)
	}
	if publicKey != "" {
		user.SshKey(publicKey)
	}
	conf.MergeUser(user)

	if strings.EqualFold(osType, "windows") {
		return conf.UserDataPowerShell(), nil
	}
	return conf.UserDataScript(), nil
}

func wrapPostCreateEIPFailure(vmID, action string, cause error, releaseFn func() error) error {
	if releaseFn != nil {
		if relErr := releaseFn(); relErr != nil {
			return fmt.Errorf("vm %s created, %s failed (%w) and rollback release eip failed: %v", vmID, action, cause, relErr)
		}
	}
	return fmt.Errorf("vm %s created, %s failed: %w", vmID, action, cause)
}

func waitUntilCanceledOrInterval(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
