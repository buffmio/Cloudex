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
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"yunion.io/x/cloudmux/pkg/cloudprovider"
	"yunion.io/x/cloudmux/pkg/multicloud/google"
)

type googleRegionAdapter struct {
	region          *google.SRegion
	regionID        string
	spec            AccountSpec
	getImageFn      func(id string) (*google.SImage, error)
	billingClientFn func(ctx context.Context) (*http.Client, error)
	listSkusFn      func(ctx context.Context, zoneID string) ([]CloudSku, error)
}

var _ RegionAdapter = (*googleRegionAdapter)(nil)

func googleTagsMap(t *google.GoogleTags) map[string]string {
	if t == nil {
		return nil
	}
	m, err := t.GetTags()
	if err != nil || len(m) == 0 {
		return nil
	}
	return m
}

func formatGCPSecGroupExternalID(vpcID, tag string) string {
	tag = strings.TrimSpace(tag)
	vpcID = strings.TrimSpace(vpcID)
	if vpcID == "" {
		return tag
	}
	return vpcID + ":" + tag
}

func parseGCPSecGroupExternalID(externalID string) (vpcID, tag string) {
	trimmed := strings.TrimSpace(externalID)
	if idx := strings.Index(trimmed, ":"); idx > 0 {
		return strings.TrimSpace(trimmed[:idx]), strings.TrimSpace(trimmed[idx+1:])
	}
	if idx := strings.Index(trimmed, "/"); idx > 0 {
		return strings.TrimSpace(trimmed[:idx]), strings.TrimSpace(trimmed[idx+1:])
	}
	return "", trimmed
}

func gcpSecGroupTag(externalID string) string {
	_, tag := parseGCPSecGroupExternalID(externalID)
	return tag
}

func normalizeGCPSelfLinkKey(link string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(link), "/")
	if idx := strings.Index(trimmed, "/projects/"); idx >= 0 {
		return trimmed[idx+1:]
	}
	return trimmed
}

func putGCPSelfLink(m map[string]string, link, id string) {
	if strings.TrimSpace(link) == "" || strings.TrimSpace(id) == "" {
		return
	}
	trimmed := strings.TrimRight(strings.TrimSpace(link), "/")
	m[trimmed] = id
	if norm := normalizeGCPSelfLinkKey(trimmed); norm != "" {
		m[norm] = id
	}
}

func lookupSelfLinkMap(m map[string]string, link string) (string, bool) {
	if len(m) == 0 || strings.TrimSpace(link) == "" {
		return "", false
	}
	trimmed := strings.TrimRight(strings.TrimSpace(link), "/")
	if v, ok := m[trimmed]; ok {
		return v, true
	}
	if norm := normalizeGCPSelfLinkKey(trimmed); norm != "" {
		if v, ok := m[norm]; ok {
			return v, true
		}
	}
	return "", false
}

func parseCustomGCPMachineType(name string) (vcpu, memMB int) {
	// Formats: custom-2-4096 or e2-custom-2-4096 or n2-custom-4-8192
	parts := strings.Split(name, "-")
	if len(parts) < 3 {
		return 0, 0
	}
	for i := 0; i+2 < len(parts); i++ {
		if parts[i] == "custom" {
			cpu, err1 := strconv.Atoi(parts[i+1])
			mem, err2 := strconv.Atoi(parts[i+2])
			if err1 == nil && err2 == nil {
				return cpu, mem
			}
		}
	}
	return 0, 0
}

func mapGoogleInstance(
	regionID string,
	zoneID string,
	inst google.SInstance,
	subBySelfLink map[string]string,
	netBySelfLink map[string]string,
	diskBySelfLink map[string]string,
	mtMap map[string]google.SMachineType,
) CloudVM {
	if zoneID == "" {
		zoneID = lastPathSegment(inst.Zone)
	}
	mtName := lastPathSegment(inst.MachineType)
	var vcpu, memMB int
	if mt, ok := mtMap[zoneID+"/"+mtName]; ok {
		vcpu = mt.GuestCpus
		memMB = mt.MemoryMb
	} else {
		vcpu, memMB = parseCustomGCPMachineType(mtName)
	}

	rawDisks := make([]string, 0, len(inst.Disks))
	osType := "linux"
	for _, d := range inst.Disks {
		diskID := d.Source
		if mapped, ok := lookupSelfLinkMap(diskBySelfLink, d.Source); ok && mapped != "" {
			diskID = mapped
		}
		rawDisks = appendUniqueString(rawDisks, diskID)
		for _, lic := range d.Licenses {
			if strings.Contains(strings.ToLower(lic), "windows") {
				osType = "windows"
			}
		}
	}

	var privateIPs, publicIPs []string
	var vpcID, subnetID string
	for _, nic := range inst.NetworkInterfaces {
		if vpcID == "" && nic.Network != "" {
			if mapped, ok := lookupSelfLinkMap(netBySelfLink, nic.Network); ok {
				vpcID = mapped
			} else {
				vpcID = lastPathSegment(nic.Network)
			}
		}
		if subnetID == "" && nic.Subnetwork != "" {
			if mapped, ok := lookupSelfLinkMap(subBySelfLink, nic.Subnetwork); ok {
				subnetID = mapped
			} else {
				subnetID = lastPathSegment(nic.Subnetwork)
			}
		}
		privateIPs = appendUniqueString(privateIPs, nic.NetworkIP)
		for _, ac := range nic.AccessConfigs {
			publicIPs = appendUniqueString(publicIPs, ac.NatIP)
		}
	}

	secGroupIDs := make([]string, 0, len(inst.Tags.Items))
	for _, tag := range inst.Tags.Items {
		if strings.TrimSpace(tag) == "" {
			continue
		}
		secGroupIDs = appendUniqueString(secGroupIDs, formatGCPSecGroupExternalID(vpcID, tag))
	}

	status := normalizeVMStatus(inst.Status)
	var launchedAt *time.Time
	if !inst.CreationTimestamp.IsZero() {
		t := inst.CreationTimestamp
		launchedAt = &t
	}

	extID := inst.Id
	if extID == "" {
		extID = inst.GetGlobalId()
	}

	return CloudVM{
		ExternalID:       extID,
		RegionID:         regionID,
		ZoneID:           zoneID,
		Name:             inst.Name,
		Status:           status,
		PowerState:       vmPowerStateFromStatus(status),
		InstanceType:     mtName,
		VCPU:             vcpu,
		MemoryMB:         memMB,
		OSType:           osType,
		VpcExternalID:    vpcID,
		SubnetExternalID: subnetID,
		BillingType:      "postpaid",
		LaunchedAt:       launchedAt,
		RawDiskIDs:       rawDisks,
		RawPrivateIPs:    privateIPs,
		RawPublicIPs:     publicIPs,
		RawSecGroupIDs:   secGroupIDs,
		Tags:             googleTagsMap(&inst.GoogleTags),
		Metadata: map[string]any{
			"self_link":    inst.SelfLink,
			"cpu_platform": inst.CpuPlatform,
		},
	}
}

func mapGoogleDisk(
	regionID string,
	d google.SDisk,
	vmBySelfLink map[string]string,
	bootDiskLinks map[string]bool,
) CloudDisk {
	attachStatus := "available"
	var vmID string
	for _, userLink := range d.Users {
		if strings.TrimSpace(userLink) == "" {
			continue
		}
		attachStatus = "attached"
		if mapped, ok := lookupSelfLinkMap(vmBySelfLink, userLink); ok {
			vmID = mapped
		} else {
			vmID = lastPathSegment(userLink)
		}
		break
	}
	isSystem := false
	if bootDiskLinks != nil {
		isSystem = bootDiskLinks[strings.TrimRight(strings.TrimSpace(d.SelfLink), "/")] ||
			bootDiskLinks[normalizeGCPSelfLinkKey(d.SelfLink)]
	}
	return CloudDisk{
		ExternalID:   d.GetGlobalId(),
		RegionID:     regionID,
		ZoneID:       lastPathSegment(d.Zone),
		Name:         d.Name,
		Status:       normalizeDiskStatus(d.GetStatus()),
		DiskType:     lastPathSegment(d.Type),
		SizeGB:       d.SizeGB,
		IsSystem:     isSystem,
		AttachStatus: attachStatus,
		VMExternalID: vmID,
		IOPS:         d.ProvisionedIops,
		Tags:         googleTagsMap(&d.GoogleTags),
		Metadata: map[string]any{
			"self_link":    d.SelfLink,
			"users":        d.Users,
			"source_image": d.SourceImage,
		},
	}
}

func mapGoogleRegionDisk(
	regionID string,
	rd google.SRegionDisk,
	vmByDiskLink map[string]string,
	bootDiskLinks map[string]bool,
) CloudDisk {
	attachStatus := "available"
	vmID, attached := lookupSelfLinkMap(vmByDiskLink, rd.SelfLink)
	if attached && vmID != "" {
		attachStatus = "attached"
	}
	isSystem := false
	if bootDiskLinks != nil {
		isSystem = bootDiskLinks[strings.TrimRight(strings.TrimSpace(rd.SelfLink), "/")] ||
			bootDiskLinks[normalizeGCPSelfLinkKey(rd.SelfLink)]
	}
	return CloudDisk{
		ExternalID:   rd.Id,
		RegionID:     regionID,
		ZoneID:       lastPathSegment(rd.Zone),
		Name:         rd.Name,
		Status:       normalizeDiskStatus(rd.Status),
		DiskType:     lastPathSegment(rd.Type),
		SizeGB:       rd.SizeGB,
		IsSystem:     isSystem,
		AttachStatus: attachStatus,
		VMExternalID: vmID,
		Metadata: map[string]any{
			"self_link": rd.SelfLink,
			"regional":  true,
		},
	}
}

func (a *googleRegionAdapter) ListZones(ctx context.Context) ([]CloudZone, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	zones, err := a.region.GetZones(a.regionID, 0, "")
	if err != nil {
		return nil, err
	}
	out := make([]CloudZone, 0, len(zones))
	for _, z := range zones {
		status := "unavailable"
		if strings.EqualFold(z.Status, "UP") {
			status = "available"
		}
		out = append(out, CloudZone{
			ID:       z.Name,
			Name:     z.Name,
			RegionID: a.regionID,
			Status:   status,
		})
	}
	return out, nil
}

func (a *googleRegionAdapter) ListVpcsWithSubnets(ctx context.Context) ([]CloudVpc, []CloudSubnet, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	gvpcs, err := a.region.GetClient().GetGlobalNetworks(0, "")
	if err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	subs, err := a.region.GetVpcs()
	if err != nil {
		return nil, nil, err
	}

	netBySelfLink := make(map[string]string, len(gvpcs))
	outVpcs := make([]CloudVpc, 0, len(gvpcs))
	for i := range gvpcs {
		g := gvpcs[i]
		netBySelfLink[g.SelfLink] = g.GetGlobalId()
		outVpcs = append(outVpcs, CloudVpc{
			ExternalID: g.GetGlobalId(),
			RegionID:   a.regionID,
			Name:       g.Name,
			Status:     "available",
			Tags:       googleTagsMap(&g.GoogleTags),
			Metadata: map[string]any{
				"self_link": g.SelfLink,
			},
		})
	}

	outSubnets := make([]CloudSubnet, 0, len(subs))
	for i := range subs {
		s := subs[i]
		vpcID := netBySelfLink[s.Network]
		if vpcID == "" {
			vpcID = lastPathSegment(s.Network)
		}
		outSubnets = append(outSubnets, CloudSubnet{
			ExternalID:    s.GetGlobalId(),
			RegionID:      a.regionID,
			VpcExternalID: vpcID,
			Name:          s.Name,
			Status:        "available",
			CidrBlock:     s.IpCidrRange,
			Tags:          googleTagsMap(&s.GoogleTags),
			Metadata: map[string]any{
				"self_link":         s.SelfLink,
				"network_self_link": s.Network,
			},
		})
	}
	return outVpcs, outSubnets, nil
}

func (a *googleRegionAdapter) ListEips(ctx context.Context) ([]CloudEip, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	addrs, err := a.region.GetEips("", 0, "")
	if err != nil {
		return nil, err
	}
	out := make([]CloudEip, 0, len(addrs))
	for i := range addrs {
		addr := addrs[i]
		bindStatus := "unbound"
		if len(addr.Users) > 0 {
			bindStatus = "bound"
		}
		out = append(out, CloudEip{
			ExternalID:  addr.GetGlobalId(),
			RegionID:    a.regionID,
			Name:        addr.Name,
			Status:      normalizeEipStatus(addr.Status),
			IPAddress:   addr.Address,
			BillingType: "postpaid",
			BindStatus:  bindStatus,
			Tags:        googleTagsMap(&addr.GoogleTags),
			Metadata: map[string]any{
				"self_link":    addr.SelfLink,
				"users":        addr.Users,
				"network_tier": addr.NetworkTier,
			},
		})
	}
	return out, nil
}

func (a *googleRegionAdapter) ListSecurityGroups(ctx context.Context) ([]CloudSecGroup, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	gvpcs, err := a.region.GetClient().GetGlobalNetworks(0, "")
	if err != nil {
		return nil, err
	}
	netBySelfLink := make(map[string]string, len(gvpcs))
	for _, g := range gvpcs {
		netBySelfLink[g.SelfLink] = g.GetGlobalId()
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	firewalls, err := a.region.GetClient().GetFirewalls("", 0, "")
	if err != nil {
		return nil, err
	}

	type sgKey struct {
		vpcID string
		tag   string
	}
	grouped := make(map[sgKey]*CloudSecGroup)
	for i := range firewalls {
		fw := firewalls[i]
		if len(fw.TargetTags) == 0 {
			continue
		}
		vpcID := netBySelfLink[fw.Network]
		if vpcID == "" {
			vpcID = lastPathSegment(fw.Network)
		}
		rules := mapCloudmuxSecRule(&fw)
		for _, tag := range fw.TargetTags {
			if strings.TrimSpace(tag) == "" {
				continue
			}
			key := sgKey{vpcID: vpcID, tag: tag}
			sg, ok := grouped[key]
			if !ok {
				sg = &CloudSecGroup{
					ExternalID:    formatGCPSecGroupExternalID(vpcID, tag),
					RegionID:      a.regionID,
					VpcExternalID: vpcID,
					Name:          tag,
					Status:        "available",
					Rules:         []SecurityGroupRule{},
				}
				grouped[key] = sg
			}
			sg.Rules = append(sg.Rules, rules...)
		}
	}

	out := make([]CloudSecGroup, 0, len(grouped))
	for _, sg := range grouped {
		out = append(out, *sg)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].VpcExternalID != out[j].VpcExternalID {
			return out[i].VpcExternalID < out[j].VpcExternalID
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func (a *googleRegionAdapter) ListDisks(ctx context.Context) ([]CloudDisk, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	zones, err := a.region.GetZones(a.regionID, 0, "")
	if err != nil {
		return nil, err
	}

	vmBySelfLink := make(map[string]string)
	vmByDiskLink := make(map[string]string)
	bootDiskLinks := make(map[string]bool)
	zonalDisks := make([][]google.SDisk, len(zones))

	for idx, z := range zones {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		disks, err := a.region.GetDisks(z.Name, "", 0, "")
		if err != nil {
			return nil, err
		}
		zonalDisks[idx] = disks

		if instances, err := a.region.GetInstances(z.Name, 0, ""); err == nil {
			for i := range instances {
				inst := instances[i]
				vmID := inst.Id
				if vmID == "" {
					vmID = inst.GetGlobalId()
				}
				putGCPSelfLink(vmBySelfLink, inst.SelfLink, vmID)
				for _, ad := range inst.Disks {
					if ad.Source == "" {
						continue
					}
					putGCPSelfLink(vmByDiskLink, ad.Source, vmID)
					if ad.Boot {
						bootDiskLinks[strings.TrimRight(strings.TrimSpace(ad.Source), "/")] = true
						if norm := normalizeGCPSelfLinkKey(ad.Source); norm != "" {
							bootDiskLinks[norm] = true
						}
					}
				}
			}
		} else if IsThrottleError(err) {
			return nil, err
		}
	}

	var out []CloudDisk
	for _, disks := range zonalDisks {
		for i := range disks {
			out = append(out, mapGoogleDisk(a.regionID, disks[i], vmBySelfLink, bootDiskLinks))
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	regDisks, err := a.region.GetRegionDisks("", 0, "")
	if err != nil {
		return nil, err
	}
	for _, rd := range regDisks {
		out = append(out, mapGoogleRegionDisk(a.regionID, rd, vmByDiskLink, bootDiskLinks))
	}
	return out, nil
}

func (a *googleRegionAdapter) buildNetworkLookupMaps(ctx context.Context) (subBySelfLink, netBySelfLink map[string]string, err error) {
	subBySelfLink = make(map[string]string)
	if subs, subErr := a.region.GetVpcs(); subErr == nil {
		for _, s := range subs {
			putGCPSelfLink(subBySelfLink, s.SelfLink, s.GetGlobalId())
		}
	} else if IsThrottleError(subErr) {
		return nil, nil, subErr
	}

	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	netBySelfLink = make(map[string]string)
	if gvpcs, netErr := a.region.GetClient().GetGlobalNetworks(0, ""); netErr == nil {
		for _, g := range gvpcs {
			putGCPSelfLink(netBySelfLink, g.SelfLink, g.GetGlobalId())
		}
	} else if IsThrottleError(netErr) {
		return nil, nil, netErr
	}
	return subBySelfLink, netBySelfLink, nil
}

func (a *googleRegionAdapter) ListVMs(ctx context.Context) ([]CloudVM, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	zones, err := a.region.GetZones(a.regionID, 0, "")
	if err != nil {
		return nil, err
	}

	subBySelfLink, netBySelfLink, err := a.buildNetworkLookupMaps(ctx)
	if err != nil {
		return nil, err
	}

	// Build disk SelfLink -> numeric Disk ID map across zones + regional disks (O(zones), zero N+1).
	diskBySelfLink := make(map[string]string)
	for _, z := range zones {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if disks, dErr := a.region.GetDisks(z.Name, "", 0, ""); dErr == nil {
			for i := range disks {
				putGCPSelfLink(diskBySelfLink, disks[i].SelfLink, disks[i].GetGlobalId())
			}
		} else if IsThrottleError(dErr) {
			return nil, dErr
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if regDisks, rdErr := a.region.GetRegionDisks("", 0, ""); rdErr == nil {
		for _, rd := range regDisks {
			putGCPSelfLink(diskBySelfLink, rd.SelfLink, rd.Id)
		}
	} else if IsThrottleError(rdErr) {
		return nil, rdErr
	}

	var out []CloudVM
	for _, z := range zones {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		instances, err := a.region.GetInstances(z.Name, 0, "")
		if err != nil {
			return nil, err
		}
		mtMap := make(map[string]google.SMachineType)
		if len(instances) > 0 {
			if mts, err := a.region.GetMachineTypes(z.Name, 0, ""); err == nil {
				for _, mt := range mts {
					mtMap[z.Name+"/"+mt.Name] = mt
				}
			} else if IsThrottleError(err) {
				return nil, err
			}
		}
		for i := range instances {
			out = append(out, mapGoogleInstance(a.regionID, z.Name, instances[i], subBySelfLink, netBySelfLink, diskBySelfLink, mtMap))
		}
	}
	return out, nil
}

func (a *googleRegionAdapter) ListSnapshots(ctx context.Context) ([]CloudSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	snaps, err := a.region.GetSnapshots("", 0, "")
	if err != nil {
		return nil, err
	}
	out := make([]CloudSnapshot, 0)
	for i := range snaps {
		s := snaps[i]
		matchesRegion := len(s.StorageLocations) == 0
		for _, loc := range s.StorageLocations {
			if loc == a.regionID || strings.HasPrefix(a.regionID, loc) {
				matchesRegion = true
				break
			}
		}
		if !matchesRegion {
			continue
		}
		var createdAt *time.Time
		if !s.CreationTimestamp.IsZero() {
			t := s.CreationTimestamp
			createdAt = &t
		}
		out = append(out, CloudSnapshot{
			ExternalID:     s.GetGlobalId(),
			RegionID:       a.regionID,
			Name:           s.Name,
			Status:         normalizeSnapshotStatus(s.GetStatus()),
			DiskExternalID: s.SourceDiskId,
			SizeGB:         int(s.DiskSizeGb),
			CreatedAtCloud: createdAt,
			Tags:           googleTagsMap(&s.GoogleTags),
			Metadata: map[string]any{
				"self_link":   s.SelfLink,
				"source_disk": s.SourceDisk,
			},
		})
	}
	return out, nil
}

func (a *googleRegionAdapter) ListOwnImages(ctx context.Context) ([]CloudImage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	imgs, err := a.region.GetImages("", 0, "")
	if err != nil {
		return nil, err
	}
	out := make([]CloudImage, 0, len(imgs))
	for i := range imgs {
		img := imgs[i]
		if img.Deprecated.State == "OBSOLETE" || img.Deprecated.State == "DELETED" {
			continue
		}
		out = append(out, CloudImage{
			ExternalID:     img.GetGlobalId(),
			RegionID:       a.regionID,
			Name:           img.Name,
			Status:         "available",
			OSType:         strings.ToLower(string(img.GetOsType())),
			OSDistribution: img.GetOsDist(),
			OSVersion:      img.GetOsVersion(),
			OSArch:         img.GetOsArch(),
			SizeGB:         img.DiskSizeGb,
			OwnerType:      "self",
			Tags:           googleTagsMap(&img.GoogleTags),
			Metadata: map[string]any{
				"self_link": img.SelfLink,
			},
		})
	}
	return out, nil
}

func (a *googleRegionAdapter) ListSkus(ctx context.Context, zoneID string) ([]CloudSku, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var zoneNames []string
	if strings.TrimSpace(zoneID) != "" {
		zoneNames = []string{strings.TrimSpace(zoneID)}
	} else {
		zones, err := a.region.GetZones(a.regionID, 0, "")
		if err != nil {
			return nil, err
		}
		for _, z := range zones {
			if strings.EqualFold(z.Status, "UP") {
				zoneNames = append(zoneNames, z.Name)
			}
		}
	}

	var out []CloudSku
	for _, zName := range zoneNames {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		mts, err := a.region.GetMachineTypes(zName, 0, "")
		if err != nil {
			return nil, err
		}
		for _, mt := range mts {
			family := ""
			if dash := strings.Index(mt.Name, "-"); dash > 0 {
				family = mt.Name[:dash]
			}
			out = append(out, CloudSku{
				Name:               mt.Name,
				InstanceTypeFamily: family,
				RegionID:           a.regionID,
				ZoneID:             zName,
				VCPU:               mt.GuestCpus,
				MemoryMB:           mt.MemoryMb,
				CPUArch:            "x86_64",
				Status:             "available",
				Metadata: map[string]any{
					"is_shared_cpu": mt.IsSharedCpu,
				},
			})
		}
	}
	return out, nil
}

func (a *googleRegionAdapter) GetRegionPricing(ctx context.Context, skuName string) (RegionPricing, error) {
	if err := ctx.Err(); err != nil {
		return RegionPricing{}, err
	}

	var skus []CloudSku
	trimmedSKU := strings.TrimSpace(skuName)
	listSkus := a.listSkusFn
	if listSkus == nil && a.region != nil {
		listSkus = a.ListSkus
	}
	if trimmedSKU != "" {
		if parsed, ok := parseGCPMachineTypeSpec(trimmedSKU, a.regionID); ok {
			skus = []CloudSku{parsed}
		} else if listSkus != nil {
			var err error
			skus, err = listSkus(ctx, "")
			if err != nil {
				return RegionPricing{}, err
			}
		}
	} else if listSkus != nil {
		var err error
		skus, err = listSkus(ctx, "")
		if err != nil {
			return RegionPricing{}, err
		}
	}

	var (
		httpClient *http.Client
		err        error
	)
	if a.billingClientFn != nil {
		httpClient, err = a.billingClientFn(ctx)
	} else {
		httpClient, err = newGCPBillingHTTPClient(ctx, a.spec)
	}
	if err != nil {
		if errors.Is(err, errGCPBillingMissingCredentials) || isGCPAuthPermissionError(err) {
			return RegionPricing{
				Provider:          ProviderGoogle,
				RegionID:          a.regionID,
				Currency:          "USD",
				Source:            "gcp_billing_catalog",
				FetchedAt:         time.Now().UTC(),
				Partial:           true,
				Compute:           make(map[string]ComputeSkuPrice),
				Disks:             make(map[string]DiskTypePricing),
				PublicIPHourlyUSD: float64Ptr(defaultGCPPublicIPHourly),
			}, nil
		}
		return RegionPricing{}, err
	}

	return FetchGCPRegionPricing(ctx, httpClient, "", a.regionID, trimmedSKU, skus)
}

func (a *googleRegionAdapter) ListCuratedPublicImages(ctx context.Context) ([]CloudImage, error) {
	templates := CuratedCatalogForProvider(ProviderGoogle)
	out := make([]CloudImage, 0, len(templates))
	for _, tpl := range templates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if tpl.GCP == nil {
			continue
		}
		var img google.SImage
		extID := tpl.GCP.ImagePath
		name := tpl.DisplayName
		sizeGB := 0
		if err := a.region.GetBySelfId(tpl.GCP.ImagePath, &img); err == nil {
			if gid := img.GetGlobalId(); gid != "" {
				extID = gid
			}
			if img.Name != "" {
				name = img.Name
			}
			sizeGB = img.DiskSizeGb
		} else if IsThrottleError(err) {
			return nil, err
		} else if isNotFoundError(err) {
			continue
		}

		out = append(out, CloudImage{
			ExternalID:     extID,
			RegionID:       a.regionID,
			Name:           name,
			Status:         "available",
			OSType:         tpl.OSType,
			OSDistribution: tpl.OSDistribution,
			OSVersion:      tpl.OSVersion,
			OSArch:         tpl.OSArch,
			SizeGB:         sizeGB,
			OwnerType:      "public",
			CatalogKey:     tpl.Key,
		})
	}
	return out, nil
}

func normalizeGoogleSystemDisk(spec DiskSpec, osType string, imageDiskSizeGB int) DiskSpec {
	spec.DiskType = strings.TrimSpace(spec.DiskType)
	if spec.DiskType == "" {
		spec.DiskType = "pd-balanced"
	}
	isWindows := strings.EqualFold(strings.TrimSpace(osType), "windows")
	if spec.SizeGB <= 0 {
		if isWindows {
			spec.SizeGB = 50
		} else {
			spec.SizeGB = 20
		}
	}
	if isWindows && spec.SizeGB < 50 {
		spec.SizeGB = 50
	}
	if imageDiskSizeGB > spec.SizeGB {
		spec.SizeGB = imageDiskSizeGB
	}
	return spec
}

func (a *googleRegionAdapter) prepareGoogleSystemDisk(opts CreateVMOptions) DiskSpec {
	osType := strings.TrimSpace(opts.OSType)
	imageDiskSizeGB := 0

	getImg := a.getImageFn
	if getImg == nil && a.region != nil {
		getImg = a.region.GetImage
	}
	if getImg != nil && strings.TrimSpace(opts.ImageID) != "" {
		if img, err := getImg(strings.TrimSpace(opts.ImageID)); err == nil && img != nil {
			if img.DiskSizeGb > 0 {
				imageDiskSizeGB = img.DiskSizeGb
			}
			if osType == "" {
				osType = strings.ToLower(strings.TrimSpace(string(img.GetOsType())))
			}
		}
	}
	if osType == "" && strings.Contains(strings.ToLower(opts.ImageID), "windows") {
		osType = "windows"
	}
	return normalizeGoogleSystemDisk(opts.SystemDisk, osType, imageDiskSizeGB)
}

func (a *googleRegionAdapter) CreateVM(ctx context.Context, opts CreateVMOptions) (CloudVM, error) {
	if err := ctx.Err(); err != nil {
		return CloudVM{}, err
	}
	zoneID := strings.TrimSpace(opts.ZoneID)
	if zoneID == "" {
		zones, err := a.region.GetZones(a.regionID, 0, "")
		if err != nil || len(zones) == 0 {
			return CloudVM{}, fmt.Errorf("gcp determine zone: %w", err)
		}
		zoneID = zones[0].Name
	}

	subnetRef := strings.TrimSpace(opts.SubnetExternalID)
	if subnetRef != "" && !strings.HasPrefix(subnetRef, "projects/") && !strings.HasPrefix(subnetRef, "https://") {
		subs, err := a.region.GetVpcs()
		if err != nil {
			return CloudVM{}, err
		}
		for _, s := range subs {
			if s.Id == subnetRef || s.Name == subnetRef {
				subnetRef = s.SelfLink
				break
			}
		}
	}

	sysDisk := a.prepareGoogleSystemDisk(opts)
	dataDisks := make([]cloudprovider.SDiskInfo, 0, len(opts.DataDisks))
	for _, dd := range opts.DataDisks {
		dt := dd.DiskType
		if dt == "" {
			dt = "pd-balanced"
		}
		dataDisks = append(dataDisks, cloudprovider.SDiskInfo{
			StorageType: dt,
			SizeGB:      dd.SizeGB,
			Iops:        dd.IOPS,
			Throughput:  dd.ThroughputMbps,
			Name:        dd.Name,
		})
	}

	userData := opts.UserData
	if opts.Password != "" || opts.PublicKey != "" {
		var err error
		userData, err = buildGCPStartupScript(opts.OSType, opts.Account, opts.Password, opts.PublicKey, opts.UserData)
		if err != nil {
			return CloudVM{}, fmt.Errorf("build gcp startup script: %w", err)
		}
	}

	izone, err := a.region.GetIZoneById(fmt.Sprintf("%s/%s", a.region.GetGlobalId(), zoneID))
	if err != nil {
		return CloudVM{}, err
	}
	ihosts, err := izone.GetIHosts()
	if err != nil || len(ihosts) == 0 {
		return CloudVM{}, fmt.Errorf("gcp get host for zone %s: %w", zoneID, err)
	}

	sgTags := make([]string, 0, len(opts.SecurityGroupIDs))
	for _, id := range opts.SecurityGroupIDs {
		sgTags = appendUniqueString(sgTags, gcpSecGroupTag(id))
	}

	cfg := &cloudprovider.SManagedVMCreateConfig{
		Name:                opts.Name,
		NameEn:              opts.Name,
		Hostname:            opts.Hostname,
		ExternalImageId:     opts.ImageID,
		OsType:              opts.OSType,
		InstanceType:        opts.InstanceType,
		Cpu:                 opts.VCPU,
		MemoryMB:            opts.MemoryMB,
		ExternalNetworkId:   subnetRef,
		ExternalSecgroupIds: sgTags,
		Description:         opts.Description,
		SysDisk: cloudprovider.SDiskInfo{
			StorageType: sysDisk.DiskType,
			SizeGB:      sysDisk.SizeGB,
			Iops:        sysDisk.IOPS,
			Throughput:  sysDisk.ThroughputMbps,
			Name:        sysDisk.Name,
		},
		DataDisks: dataDisks,
		UserData:  userData,
		Tags:      opts.Tags,
	}

	ivm, err := ihosts[0].CreateVM(cfg)
	if err != nil {
		return CloudVM{}, err
	}

	if opts.AllocatePublicIP {
		eip, err := a.region.CreateEip(opts.Name+"-eip", "")
		if err != nil {
			return CloudVM{}, wrapPostCreateEIPFailure(ivm.GetGlobalId(), "create gcp eip", err, nil)
		}
		if err := a.region.AssociateInstanceEip(ivm.GetGlobalId(), eip.Address); err != nil {
			return CloudVM{}, wrapPostCreateEIPFailure(ivm.GetGlobalId(), "associate gcp eip "+eip.Address, err, func() error {
				return a.region.Delete(eip.SelfLink)
			})
		}
	}

	return a.GetVM(ctx, ivm.GetGlobalId())
}

func (a *googleRegionAdapter) GetVM(ctx context.Context, vmExternalID string) (CloudVM, error) {
	if err := ctx.Err(); err != nil {
		return CloudVM{}, err
	}
	inst, err := a.region.GetInstance(vmExternalID)
	if err != nil {
		return CloudVM{}, err
	}
	zoneID := lastPathSegment(inst.Zone)

	var subBySelfLink, netBySelfLink map[string]string
	if len(inst.NetworkInterfaces) > 0 {
		subBySelfLink, netBySelfLink, err = a.buildNetworkLookupMaps(ctx)
		if err != nil {
			return CloudVM{}, err
		}
	}

	diskBySelfLink := make(map[string]string)
	if len(inst.Disks) > 0 {
		if zoneID != "" {
			if disks, dErr := a.region.GetDisks(zoneID, "", 0, ""); dErr == nil {
				for i := range disks {
					putGCPSelfLink(diskBySelfLink, disks[i].SelfLink, disks[i].GetGlobalId())
				}
			} else if IsThrottleError(dErr) {
				return CloudVM{}, dErr
			}
		}
		missingDisk := false
		for _, d := range inst.Disks {
			if _, ok := lookupSelfLinkMap(diskBySelfLink, d.Source); !ok && d.Source != "" {
				missingDisk = true
				break
			}
		}
		if missingDisk {
			if regDisks, rdErr := a.region.GetRegionDisks("", 0, ""); rdErr == nil {
				for _, rd := range regDisks {
					putGCPSelfLink(diskBySelfLink, rd.SelfLink, rd.Id)
				}
			} else if IsThrottleError(rdErr) {
				return CloudVM{}, rdErr
			}
		}
	}

	mtMap := make(map[string]google.SMachineType)
	mtName := lastPathSegment(inst.MachineType)
	if cpu, _ := parseCustomGCPMachineType(mtName); cpu == 0 && mtName != "" && zoneID != "" {
		var mt google.SMachineType
		if inst.MachineType != "" && a.region.GetBySelfId(inst.MachineType, &mt) == nil && mt.Name != "" {
			mtMap[zoneID+"/"+mt.Name] = mt
		} else if mts, mtErr := a.region.GetMachineTypes(zoneID, 0, ""); mtErr == nil {
			for _, m := range mts {
				mtMap[zoneID+"/"+m.Name] = m
			}
		} else if IsThrottleError(mtErr) {
			return CloudVM{}, mtErr
		}
	}

	return mapGoogleInstance(a.regionID, zoneID, *inst, subBySelfLink, netBySelfLink, diskBySelfLink, mtMap), nil
}

func (a *googleRegionAdapter) StartVM(ctx context.Context, vmExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ivm, err := a.region.GetIVMById(vmExternalID)
	if err != nil {
		return err
	}
	return ivm.StartVM(ctx)
}

func (a *googleRegionAdapter) StopVM(ctx context.Context, vmExternalID string, opts StopVMOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ivm, err := a.region.GetIVMById(vmExternalID)
	if err != nil {
		return err
	}
	return ivm.StopVM(ctx, &cloudprovider.ServerStopOptions{
		IsForce:      opts.Force,
		StopCharging: opts.StopCharging,
	})
}

func (a *googleRegionAdapter) RebootVM(ctx context.Context, vmExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	inst, err := a.region.GetInstance(vmExternalID)
	if err != nil {
		return err
	}
	return a.region.ResetInstance(inst.SelfLink)
}

func (a *googleRegionAdapter) ChangeConfig(ctx context.Context, vmExternalID string, opts ChangeVMConfigOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ivm, err := a.region.GetIVMById(vmExternalID)
	if err != nil {
		return err
	}
	return ivm.ChangeConfig(ctx, &cloudprovider.SManagedVMChangeConfig{
		InstanceType: opts.InstanceType,
		Cpu:          opts.VCPU,
		MemoryMB:     opts.MemoryMB,
	})
}

func (a *googleRegionAdapter) RebuildRoot(ctx context.Context, vmExternalID string, opts RebuildRootOptions) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	ivm, err := a.region.GetIVMById(vmExternalID)
	if err != nil {
		return "", err
	}
	account := opts.Account
	if account == "" && (opts.Password != "" || opts.PublicKey != "") {
		account = "ubuntu"
	}
	if _, err := ivm.RebuildRoot(ctx, &cloudprovider.SManagedVMRebuildRootConfig{
		Account:     account,
		Password:    opts.Password,
		ImageId:     opts.ImageID,
		KeypairName: opts.KeypairName,
		PublicKey:   opts.PublicKey,
		SysSizeGB:   opts.SysSizeGB,
		OsType:      opts.OSType,
		UserData:    opts.UserData,
	}); err != nil {
		return "", err
	}
	return vmExternalID, nil
}

func (a *googleRegionAdapter) DeployVM(ctx context.Context, vmExternalID string, opts DeployVMOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ivm, err := a.region.GetIVMById(vmExternalID)
	if err != nil {
		return err
	}
	username := opts.Username
	if username == "" {
		username = "ubuntu"
	}
	return ivm.DeployVM(ctx, &cloudprovider.SInstanceDeployOptions{
		Username:      username,
		Password:      opts.Password,
		PublicKey:     opts.PublicKey,
		KeypairName:   opts.KeypairName,
		DeleteKeypair: opts.DeleteKeypair,
		UserData:      opts.UserData,
	})
}

func (a *googleRegionAdapter) UpdateVMName(ctx context.Context, vmExternalID string, name string) error {
	if ok, _ := CheckCapability(ProviderGoogle, "update_vm_name"); !ok {
		return NewCapabilityNotSupportedError(ProviderGoogle, "update_vm_name")
	}
	return NewCapabilityNotSupportedError(ProviderGoogle, "update_vm_name")
}

func (a *googleRegionAdapter) SetVMTags(ctx context.Context, vmExternalID string, tags map[string]string, replace bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ivm, err := a.region.GetIVMById(vmExternalID)
	if err != nil {
		return err
	}
	return ivm.SetTags(tags, replace)
}

func (a *googleRegionAdapter) SaveImage(ctx context.Context, vmExternalID string, opts SaveImageOptions) (CloudImage, error) {
	if err := ctx.Err(); err != nil {
		return CloudImage{}, err
	}
	ivm, err := a.region.GetIVMById(vmExternalID)
	if err != nil {
		return CloudImage{}, err
	}
	img, err := ivm.SaveImage(&cloudprovider.SaveImageOptions{
		Name:  opts.Name,
		Notes: opts.Notes,
	})
	if err != nil {
		return CloudImage{}, err
	}
	return CloudImage{
		ExternalID: img.GetGlobalId(),
		RegionID:   a.regionID,
		Name:       img.GetName(),
		Status:     "available",
		OSType:     strings.ToLower(string(img.GetOsType())),
		OSArch:     img.GetOsArch(),
		SizeGB:     img.GetMinOsDiskSizeGb(),
		OwnerType:  "self",
	}, nil
}

func matchGCPStaticAddressSelfLinks(inst google.SInstance, addrs []google.SAddress) []string {
	natIPs := make(map[string]struct{})
	for _, nic := range inst.NetworkInterfaces {
		for _, ac := range nic.AccessConfigs {
			if ip := strings.TrimSpace(ac.NatIP); ip != "" {
				natIPs[ip] = struct{}{}
			}
		}
	}
	instLink := strings.TrimRight(strings.TrimSpace(inst.SelfLink), "/")
	instNorm := normalizeGCPSelfLinkKey(instLink)

	var out []string
	for _, addr := range addrs {
		selfLink := strings.TrimSpace(addr.SelfLink)
		if selfLink == "" {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(addr.AddressType), "INTERNAL") {
			continue
		}
		matched := false
		if ip := strings.TrimSpace(addr.Address); ip != "" {
			if _, ok := natIPs[ip]; ok {
				matched = true
			}
		}
		if !matched && instLink != "" {
			for _, user := range addr.Users {
				u := strings.TrimRight(strings.TrimSpace(user), "/")
				if u == "" {
					continue
				}
				if u == instLink || (instNorm != "" && normalizeGCPSelfLinkKey(u) == instNorm) {
					matched = true
					break
				}
			}
		}
		if matched {
			out = appendUniqueString(out, selfLink)
		}
	}
	return out
}

func collectGCPInstanceRetainedDataDisks(inst google.SInstance) []string {
	var out []string
	for _, d := range inst.Disks {
		if d.Boot || d.AutoDelete {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(d.Type), "SCRATCH") {
			continue
		}
		out = appendUniqueString(out, d.Source)
	}
	return out
}

func executeGCPVMDeletion(
	ctx context.Context,
	vmExternalID string,
	inst google.SInstance,
	opts DeleteVMOptions,
	listEips func() ([]google.SAddress, error),
	deleteVM func(context.Context) error,
	deleteResource func(string) error,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	var staticAddressLinks []string
	if opts.DeletePublicIP && listEips != nil {
		addrs, err := listEips()
		if err != nil && !isNotFoundError(err) {
			return fmt.Errorf("gcp list regional addresses before deleting %s: %w", vmExternalID, err)
		}
		staticAddressLinks = matchGCPStaticAddressSelfLinks(inst, addrs)
	}

	var dataDiskRefs []string
	if opts.DeleteDataDisks {
		dataDiskRefs = collectGCPInstanceRetainedDataDisks(inst)
	}

	if deleteVM != nil {
		if err := deleteVM(ctx); err != nil && !isNotFoundError(err) {
			return err
		}
	}

	var cleanupErrs []error
	if opts.DeletePublicIP {
		for _, link := range staticAddressLinks {
			if err := ctx.Err(); err != nil {
				cleanupErrs = append(cleanupErrs, err)
				break
			}
			if err := deleteResource(link); err != nil && !isNotFoundError(err) {
				cleanupErrs = append(cleanupErrs, fmt.Errorf("release gcp static address %s: %w", link, err))
			}
		}
	}

	if opts.DeleteDataDisks {
		for _, diskRef := range dataDiskRefs {
			if err := ctx.Err(); err != nil {
				cleanupErrs = append(cleanupErrs, err)
				break
			}
			if err := deleteResource(diskRef); err != nil && !isNotFoundError(err) {
				cleanupErrs = append(cleanupErrs, fmt.Errorf("delete gcp data disk %s: %w", diskRef, err))
			}
		}
	}

	if len(cleanupErrs) > 0 {
		return fmt.Errorf("gcp vm %s deleted, cleanup failed: %w", vmExternalID, errors.Join(cleanupErrs...))
	}
	return nil
}

func (a *googleRegionAdapter) DeleteVM(ctx context.Context, vmExternalID string, opts DeleteVMOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	inst, err := a.region.GetInstance(vmExternalID)
	if err != nil {
		if isNotFoundError(err) {
			return nil
		}
		return err
	}

	return executeGCPVMDeletion(
		ctx,
		vmExternalID,
		*inst,
		opts,
		func() ([]google.SAddress, error) {
			return a.region.GetEips("", 0, "")
		},
		func(c context.Context) error {
			ivm, err := a.region.GetIVMById(vmExternalID)
			if err != nil {
				if isNotFoundError(err) {
					return nil
				}
				return err
			}
			return ivm.DeleteVM(c)
		},
		func(ref string) error {
			if strings.Contains(ref, "/") {
				return a.region.Delete(ref)
			}
			return a.DeleteDisk(ctx, ref)
		},
	)
}

func (a *googleRegionAdapter) CreateDisk(ctx context.Context, opts CreateDiskOptions) (CloudDisk, error) {
	if err := ctx.Err(); err != nil {
		return CloudDisk{}, err
	}
	diskType := opts.DiskType
	if diskType == "" {
		diskType = "pd-balanced"
	}
	d, err := a.region.CreateDisk(opts.ZoneID, diskType, &cloudprovider.DiskCreateConfig{
		Name:       opts.Name,
		SizeGb:     opts.SizeGB,
		Desc:       opts.Description,
		Iops:       opts.IOPS,
		Throughput: opts.ThroughputMbps,
		SnapshotId: opts.SnapshotID,
		ImageId:    opts.ImageID,
		Tags:       opts.Tags,
	})
	if err != nil {
		return CloudDisk{}, err
	}
	return mapGoogleDisk(a.regionID, *d, nil, nil), nil
}

func (a *googleRegionAdapter) AttachDisk(ctx context.Context, diskExternalID, vmExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ivm, err := a.region.GetIVMById(vmExternalID)
	if err != nil {
		return err
	}
	return ivm.AttachDisk(ctx, diskExternalID)
}

func (a *googleRegionAdapter) DetachDisk(ctx context.Context, diskExternalID, vmExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ivm, err := a.region.GetIVMById(vmExternalID)
	if err != nil {
		return err
	}
	return ivm.DetachDisk(ctx, diskExternalID)
}

func (a *googleRegionAdapter) ResizeDisk(ctx context.Context, diskExternalID string, newSizeGB int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	d, err := a.region.GetDisk(diskExternalID)
	if err != nil {
		return err
	}
	return a.region.ResizeDisk(d.SelfLink, newSizeGB)
}

func (a *googleRegionAdapter) DeleteDisk(ctx context.Context, diskExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	d, err := a.region.GetDisk(diskExternalID)
	if err != nil {
		return err
	}
	return a.region.Delete(d.SelfLink)
}

func (a *googleRegionAdapter) AllocateEIP(ctx context.Context, opts AllocateEIPOptions) (CloudEip, error) {
	if err := ctx.Err(); err != nil {
		return CloudEip{}, err
	}
	addr, err := a.region.CreateEip(opts.Name, "")
	if err != nil {
		return CloudEip{}, err
	}
	return CloudEip{
		ExternalID:  addr.GetGlobalId(),
		RegionID:    a.regionID,
		Name:        addr.Name,
		Status:      normalizeEipStatus(addr.Status),
		IPAddress:   addr.Address,
		BillingType: "postpaid",
		BindStatus:  "unbound",
		Tags:        googleTagsMap(&addr.GoogleTags),
		Metadata: map[string]any{
			"self_link": addr.SelfLink,
		},
	}, nil
}

func (a *googleRegionAdapter) AssociateEIP(ctx context.Context, eipExternalID, vmExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	addr, err := a.region.GetEip(eipExternalID)
	if err != nil {
		return err
	}
	return a.region.AssociateInstanceEip(vmExternalID, addr.Address)
}

func (a *googleRegionAdapter) DissociateEIP(ctx context.Context, eipExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	addr, err := a.region.GetEip(eipExternalID)
	if err != nil {
		return err
	}
	return addr.Dissociate()
}

func (a *googleRegionAdapter) ReleaseEIP(ctx context.Context, eipExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	addr, err := a.region.GetEip(eipExternalID)
	if err != nil {
		return err
	}
	return a.region.Delete(addr.SelfLink)
}

func (a *googleRegionAdapter) SetVMSecurityGroups(ctx context.Context, vmExternalID string, secGroupExternalIDs []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ivm, err := a.region.GetIVMById(vmExternalID)
	if err != nil {
		return err
	}
	tags := make([]string, 0, len(secGroupExternalIDs))
	for _, id := range secGroupExternalIDs {
		tags = appendUniqueString(tags, gcpSecGroupTag(id))
	}
	return ivm.SetSecurityGroups(tags)
}

func (a *googleRegionAdapter) SyncSecurityGroupRules(ctx context.Context, secGroupExternalID string, rules []SecurityGroupRule) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	targetVPC, targetTag := parseGCPSecGroupExternalID(secGroupExternalID)
	gvpcs, err := a.region.GetClient().GetGlobalNetworks(0, "")
	if err != nil {
		return err
	}
	var matches []cloudprovider.ICloudSecurityGroup
	for i := range gvpcs {
		if targetVPC != "" &&
			gvpcs[i].GetGlobalId() != targetVPC &&
			gvpcs[i].Name != targetVPC &&
			!strings.EqualFold(gvpcs[i].SelfLink, targetVPC) {
			continue
		}
		sgs, err := gvpcs[i].GetISecurityGroups()
		if err != nil {
			return err
		}
		for _, sg := range sgs {
			if sg.GetGlobalId() == targetTag || sg.GetName() == targetTag {
				if targetVPC != "" {
					return syncCloudmuxSecurityGroupRules(ctx, sg, rules, false)
				}
				matches = append(matches, sg)
			}
		}
	}
	if len(matches) == 1 {
		return syncCloudmuxSecurityGroupRules(ctx, matches[0], rules, false)
	}
	if len(matches) > 1 {
		return fmt.Errorf("gcp security group %q exists in multiple VPCs; qualify with <vpc_id>:<tag>", secGroupExternalID)
	}
	return fmt.Errorf("gcp security group %q: %w", secGroupExternalID, cloudprovider.ErrNotFound)
}

func normalizeGCPSnapshotName(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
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
		return "snap"
	}
	if out[0] < 'a' || out[0] > 'z' {
		out = "snap-" + out
	}
	if len(out) > 63 {
		out = strings.TrimRight(out[:63], "-")
	}
	if out == "" {
		return "snap"
	}
	return out
}

func (a *googleRegionAdapter) CreateSnapshot(ctx context.Context, opts CreateSnapshotOptions) (CloudSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return CloudSnapshot{}, err
	}
	disk, err := a.region.GetDisk(opts.DiskExternalID)
	if err != nil {
		return CloudSnapshot{}, err
	}
	snapName := normalizeGCPSnapshotName(opts.Name)
	s, err := a.region.CreateSnapshot(disk.SelfLink, snapName, opts.Description)
	if err != nil {
		return CloudSnapshot{}, err
	}
	var createdAt *time.Time
	if !s.CreationTimestamp.IsZero() {
		t := s.CreationTimestamp
		createdAt = &t
	}
	return CloudSnapshot{
		ExternalID:     s.GetGlobalId(),
		RegionID:       a.regionID,
		Name:           s.Name,
		Status:         normalizeSnapshotStatus(s.GetStatus()),
		DiskExternalID: s.SourceDiskId,
		SizeGB:         int(s.DiskSizeGb),
		CreatedAtCloud: createdAt,
		Tags:           googleTagsMap(&s.GoogleTags),
		Metadata: map[string]any{
			"self_link":   s.SelfLink,
			"source_disk": s.SourceDisk,
		},
	}, nil
}

func (a *googleRegionAdapter) DeleteSnapshot(ctx context.Context, snapshotExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	snap, err := a.region.GetSnapshot(snapshotExternalID)
	if err != nil {
		return err
	}
	return a.region.Delete(snap.SelfLink)
}

func (a *googleRegionAdapter) DeleteImage(ctx context.Context, imageExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	img, err := a.region.GetImage(imageExternalID)
	if err != nil {
		return err
	}
	return a.region.Delete(img.SelfLink)
}
