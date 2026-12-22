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

package syncer

import (
	"bytes"
	"encoding/json"
	"sort"
	"time"

	"github.com/oswald/cloudex/internal/cloud"
)

// DiffResult holds the three-way set comparison outcome between local and remote resource maps.
type DiffResult[T any] struct {
	ToCreate     []T
	ToUpdate     []T
	ToSoftDelete []T
	Unchanged    int
}

// DiffSets performs a deterministic three-way diff between local and remote maps keyed by external ID.
// Items present only in remote go to ToCreate; items in both that differ per equal go to ToUpdate;
// items in both that satisfy equal are counted in Unchanged and skipped; items only in local go to ToSoftDelete.
func DiffSets[T any](local map[string]T, remote map[string]T, equal func(a, b T) bool) DiffResult[T] {
	var res DiffResult[T]

	if len(remote) > 0 {
		remoteKeys := make([]string, 0, len(remote))
		for k := range remote {
			remoteKeys = append(remoteKeys, k)
		}
		sort.Strings(remoteKeys)

		for _, k := range remoteKeys {
			remVal := remote[k]
			locVal, exists := local[k]
			if !exists {
				res.ToCreate = append(res.ToCreate, remVal)
				continue
			}
			if equal == nil || !equal(locVal, remVal) {
				res.ToUpdate = append(res.ToUpdate, remVal)
				continue
			}
			res.Unchanged++
		}
	}

	if len(local) > 0 {
		var delKeys []string
		for k := range local {
			if _, exists := remote[k]; !exists {
				delKeys = append(delKeys, k)
			}
		}
		sort.Strings(delKeys)
		for _, k := range delKeys {
			res.ToSoftDelete = append(res.ToSoftDelete, local[k])
		}
	}

	return res
}

func equalStringMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 {
		return true
	}
	for k, va := range a {
		if vb, ok := b[k]; !ok || va != vb {
			return false
		}
	}
	return true
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalAnyMaps(a, b map[string]any) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	if len(a) != len(b) {
		return false
	}
	ba, errA := json.Marshal(a)
	bb, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return false
	}
	return bytes.Equal(ba, bb)
}

func equalTimePtr(a, b *time.Time) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.UTC().Truncate(time.Microsecond).Equal(b.UTC().Truncate(time.Microsecond))
}

func equalSecRules(a, b []cloud.SecurityGroupRule) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalVpc(a, b cloud.CloudVpc) bool {
	return a.ExternalID == b.ExternalID &&
		a.RegionID == b.RegionID &&
		a.ZoneID == b.ZoneID &&
		a.Name == b.Name &&
		a.Status == b.Status &&
		a.CidrBlock == b.CidrBlock &&
		a.IsDefault == b.IsDefault &&
		equalStringMaps(a.Tags, b.Tags) &&
		equalAnyMaps(a.Metadata, b.Metadata)
}

func equalSubnet(a, b cloud.CloudSubnet) bool {
	return a.ExternalID == b.ExternalID &&
		a.RegionID == b.RegionID &&
		a.ZoneID == b.ZoneID &&
		a.VpcExternalID == b.VpcExternalID &&
		a.Name == b.Name &&
		a.Status == b.Status &&
		a.CidrBlock == b.CidrBlock &&
		a.AvailableIPCount == b.AvailableIPCount &&
		a.IsDefault == b.IsDefault &&
		equalStringMaps(a.Tags, b.Tags) &&
		equalAnyMaps(a.Metadata, b.Metadata)
}

func equalEip(a, b cloud.CloudEip) bool {
	return a.ExternalID == b.ExternalID &&
		a.RegionID == b.RegionID &&
		a.ZoneID == b.ZoneID &&
		a.Name == b.Name &&
		a.Status == b.Status &&
		a.IPAddress == b.IPAddress &&
		a.BandwidthMbps == b.BandwidthMbps &&
		a.BillingType == b.BillingType &&
		a.BindStatus == b.BindStatus &&
		a.VMExternalID == b.VMExternalID &&
		equalStringMaps(a.Tags, b.Tags) &&
		equalAnyMaps(a.Metadata, b.Metadata)
}

func equalSecGroup(a, b cloud.CloudSecGroup) bool {
	return a.ExternalID == b.ExternalID &&
		a.RegionID == b.RegionID &&
		a.ZoneID == b.ZoneID &&
		a.VpcExternalID == b.VpcExternalID &&
		a.Name == b.Name &&
		a.Status == b.Status &&
		a.Description == b.Description &&
		equalSecRules(a.Rules, b.Rules) &&
		equalStringMaps(a.Tags, b.Tags) &&
		equalAnyMaps(a.Metadata, b.Metadata)
}

func equalDisk(a, b cloud.CloudDisk) bool {
	return a.ExternalID == b.ExternalID &&
		a.RegionID == b.RegionID &&
		a.ZoneID == b.ZoneID &&
		a.Name == b.Name &&
		a.Status == b.Status &&
		a.DiskType == b.DiskType &&
		a.SizeGB == b.SizeGB &&
		a.IsSystem == b.IsSystem &&
		a.AttachStatus == b.AttachStatus &&
		a.VMExternalID == b.VMExternalID &&
		a.DeleteWithInstance == b.DeleteWithInstance &&
		a.IOPS == b.IOPS &&
		a.ThroughputMbps == b.ThroughputMbps &&
		equalStringMaps(a.Tags, b.Tags) &&
		equalAnyMaps(a.Metadata, b.Metadata)
}

func equalVM(a, b cloud.CloudVM) bool {
	return a.ExternalID == b.ExternalID &&
		a.RegionID == b.RegionID &&
		a.ZoneID == b.ZoneID &&
		a.Name == b.Name &&
		a.Status == b.Status &&
		a.PowerState == b.PowerState &&
		a.InstanceType == b.InstanceType &&
		a.VCPU == b.VCPU &&
		a.MemoryMB == b.MemoryMB &&
		a.OSType == b.OSType &&
		a.OSName == b.OSName &&
		a.ImageID == b.ImageID &&
		a.VpcExternalID == b.VpcExternalID &&
		a.SubnetExternalID == b.SubnetExternalID &&
		a.EipExternalID == b.EipExternalID &&
		a.BillingType == b.BillingType &&
		equalTimePtr(a.LaunchedAt, b.LaunchedAt) &&
		equalStringSlices(a.RawPrivateIPs, b.RawPrivateIPs) &&
		equalStringSlices(a.RawPublicIPs, b.RawPublicIPs) &&
		equalStringSlices(a.RawSecGroupIDs, b.RawSecGroupIDs) &&
		equalStringMaps(a.Tags, b.Tags) &&
		equalAnyMaps(a.Metadata, b.Metadata)
}

func equalSnapshot(a, b cloud.CloudSnapshot) bool {
	return a.ExternalID == b.ExternalID &&
		a.RegionID == b.RegionID &&
		a.ZoneID == b.ZoneID &&
		a.Name == b.Name &&
		a.Status == b.Status &&
		a.DiskExternalID == b.DiskExternalID &&
		a.SizeGB == b.SizeGB &&
		equalTimePtr(a.CreatedAtCloud, b.CreatedAtCloud) &&
		equalStringMaps(a.Tags, b.Tags) &&
		equalAnyMaps(a.Metadata, b.Metadata)
}

func equalImage(a, b cloud.CloudImage) bool {
	return a.ExternalID == b.ExternalID &&
		a.RegionID == b.RegionID &&
		a.ZoneID == b.ZoneID &&
		a.Name == b.Name &&
		a.Status == b.Status &&
		a.OSType == b.OSType &&
		a.OSArch == b.OSArch &&
		a.SizeGB == b.SizeGB &&
		a.OwnerType == b.OwnerType &&
		equalStringMaps(a.Tags, b.Tags) &&
		equalAnyMaps(a.Metadata, b.Metadata)
}
