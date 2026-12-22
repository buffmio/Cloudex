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
	"net/netip"
	"strings"
	"time"

	"yunion.io/x/cloudmux/pkg/cloudprovider"
	"yunion.io/x/cloudmux/pkg/multicloud/azure"
)

type azureRegionAdapter struct {
	region   *azure.SRegion
	regionID string
	spec     AccountSpec

	listInstancesFn     func() ([]azure.SInstance, error)
	listRestVMsFn       func(ctx context.Context, cfg AzureRestConfig) ([]azure.SInstance, error)
	fetchVMViewsZonesFn func(ctx context.Context, cfg AzureRestConfig, region string) (map[string]*azure.VirtualMachineInstanceView, map[string][]string, error)
	listNICsFn          func() ([]azure.SInstanceNic, error)
	listEipsFn          func() ([]azure.SEipAddress, error)
	listSizesFn         func() ([]azure.SVMSize, error)
	listSkusFn          func(ctx context.Context, cfg AzureRestConfig, region string) ([]CloudSku, error)
	getInstanceFn       func(vmExternalID string) (*azure.SInstance, error)
	getNICFn            func(nicID string) (*azure.SInstanceNic, error)
	getEipFn            func(eipID string) (*azure.SEipAddress, error)
	fetchVMZonesFn      func(ctx context.Context, cfg AzureRestConfig, armVMID string) ([]string, error)
	restConfigFn        func() AzureRestConfig
	createNICFn         func(resourceGroup, name, ip, subnetID, secgroupID string) (*azure.SInstanceNic, error)
}

var _ RegionAdapter = (*azureRegionAdapter)(nil)

func normalizeAzureResourceGroup(projectID string) string {
	trimmed := strings.TrimSpace(projectID)
	if trimmed == "" {
		return "Default"
	}
	lower := strings.ToLower(trimmed)
	if strings.Contains(lower, "/resourcegroups/") {
		parts := strings.Split(trimmed, "/")
		for i := range parts {
			if strings.EqualFold(parts[i], "resourceGroups") && i+1 < len(parts) && parts[i+1] != "" {
				return parts[i+1]
			}
		}
	}
	if strings.Contains(trimmed, "/") {
		parts := strings.Split(trimmed, "/")
		if len(parts) >= 2 && parts[len(parts)-1] != "" {
			return parts[len(parts)-1]
		}
	}
	return trimmed
}

func extractAzureVnetIDFromSubnetID(subnetID string) string {
	lower := strings.ToLower(subnetID)
	if idx := strings.Index(lower, "/subnets/"); idx > 0 {
		return lower[:idx]
	}
	return ""
}

func normalizeAzureImageIDForSDK(imageID string) (string, error) {
	trimmed := strings.TrimSpace(imageID)
	if trimmed == "" {
		return "", fmt.Errorf("image_id is required")
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "/subscriptions/") {
		return trimmed, nil
	}
	if strings.Contains(trimmed, ":") {
		return AzureURNToCloudmuxID(trimmed)
	}
	return trimmed, nil
}

func formatAzureZoneID(regionID string, zones []string) string {
	for _, z := range zones {
		trimmed := strings.TrimSpace(z)
		if trimmed == "" {
			continue
		}
		if regionID != "" && !strings.Contains(trimmed, "-") && !strings.EqualFold(trimmed, regionID) {
			return fmt.Sprintf("%s-%s", regionID, trimmed)
		}
		return trimmed
	}
	return ""
}

func formatAzureOSName(offer, sku string) string {
	offer = strings.TrimSpace(offer)
	sku = strings.TrimSpace(sku)
	if display := ResolveCuratedAzureOSName(offer, sku); display != "" {
		return display
	}
	if offer == "" {
		return sku
	}
	if sku == "" || strings.Contains(strings.ToLower(offer), strings.ToLower(sku)) {
		return offer
	}
	return fmt.Sprintf("%s (%s)", offer, sku)
}

func azureSubnetAvailableIPs(cidr string, usedIPs int) int {
	prefix, err := netip.ParsePrefix(strings.TrimSpace(cidr))
	if err != nil || !prefix.Addr().Is4() {
		return 0
	}
	bits := prefix.Bits()
	if bits < 8 || bits > 30 {
		return 0
	}
	total := 1 << uint(32-bits)
	// Azure reserves 5 IP addresses in every subnet (.0, .1, .2, .3, and broadcast).
	avail := total - 5 - usedIPs
	if avail < 0 {
		return 0
	}
	return avail
}

func mapAzureInstance(
	regionID string,
	inst azure.SInstance,
	nicMap map[string]azure.SInstanceNic,
	eipMap map[string]azure.SEipAddress,
	sizeMap map[string]azure.SVMSize,
) CloudVM {
	return mapAzureInstanceWithZones(regionID, inst, nil, nicMap, eipMap, sizeMap)
}

func mapAzureInstanceWithZones(
	regionID string,
	inst azure.SInstance,
	zones []string,
	nicMap map[string]azure.SInstanceNic,
	eipMap map[string]azure.SEipAddress,
	sizeMap map[string]azure.SVMSize,
) CloudVM {
	var rawDisks []string
	if inst.Properties.StorageProfile.OsDisk.ManagedDisk != nil {
		rawDisks = appendUniqueString(rawDisks, strings.ToLower(inst.Properties.StorageProfile.OsDisk.ManagedDisk.ID))
	} else if inst.Properties.StorageProfile.OsDisk.Vhd != nil {
		rawDisks = appendUniqueString(rawDisks, inst.Properties.StorageProfile.OsDisk.Vhd.Uri)
	}
	for _, dd := range inst.Properties.StorageProfile.DataDisks {
		if dd.ManagedDisk != nil {
			rawDisks = appendUniqueString(rawDisks, strings.ToLower(dd.ManagedDisk.ID))
		} else if dd.Vhd != nil {
			rawDisks = appendUniqueString(rawDisks, dd.Vhd.Uri)
		}
	}

	var privateIPs, publicIPs, secGroupIDs []string
	var vpcID, subnetID, eipID string

	for _, nicRef := range inst.Properties.NetworkProfile.NetworkInterfaces {
		nic, ok := nicMap[strings.ToLower(nicRef.ID)]
		if !ok {
			continue
		}
		if nic.Properties.NetworkSecurityGroup != nil && nic.Properties.NetworkSecurityGroup.ID != "" {
			secGroupIDs = appendUniqueString(secGroupIDs, strings.ToLower(nic.Properties.NetworkSecurityGroup.ID))
		}
		for _, ipCfg := range nic.Properties.IPConfigurations {
			privateIPs = appendUniqueString(privateIPs, ipCfg.Properties.PrivateIPAddress)
			if subnetID == "" && ipCfg.Properties.Subnet.ID != "" {
				subnetID = strings.ToLower(ipCfg.Properties.Subnet.ID)
				vpcID = extractAzureVnetIDFromSubnetID(subnetID)
			}
			if ipCfg.Properties.PublicIPAddress != nil && ipCfg.Properties.PublicIPAddress.ID != "" {
				pipID := strings.ToLower(ipCfg.Properties.PublicIPAddress.ID)
				if eipID == "" {
					eipID = pipID
				}
				if eip, found := eipMap[pipID]; found {
					publicIPs = appendUniqueString(publicIPs, eip.Properties.IPAddress)
				}
			}
		}
	}

	status := deriveAzureVMStatus(inst)
	osType := strings.ToLower(strings.TrimSpace(inst.Properties.StorageProfile.OsDisk.OsType))
	if osType == "" {
		osType = "linux"
	}

	imageID := ""
	imgRef := inst.Properties.StorageProfile.ImageReference
	if imgRef.ID != "" {
		imageID = strings.ToLower(imgRef.ID)
	} else if imgRef.Publisher != "" && imgRef.Offer != "" && imgRef.Sku != "" {
		ver := imgRef.Version
		if ver == "" {
			ver = "latest"
		}
		imageID = fmt.Sprintf("%s:%s:%s:%s", imgRef.Publisher, imgRef.Offer, imgRef.Sku, ver)
	}

	instType := inst.Properties.HardwareProfile.VMSize
	var vcpu, memMB int
	if sz, ok := sizeMap[strings.ToLower(strings.TrimSpace(instType))]; ok {
		vcpu = sz.NumberOfCores
		memMB = int(sz.MemoryInMB)
	} else if sz, ok := sizeMap[instType]; ok {
		vcpu = sz.NumberOfCores
		memMB = int(sz.MemoryInMB)
	}

	var launchedAt *time.Time
	if !inst.Properties.TimeCreated.IsZero() {
		t := inst.Properties.TimeCreated
		launchedAt = &t
	}

	metadata := map[string]any{
		"resource_group": normalizeAzureResourceGroup(inst.ID),
		"vm_id":          inst.Properties.VmId,
	}
	if powerState := extractAzurePowerState(inst); powerState != "" {
		metadata["azure_power_state"] = powerState
	}

	return CloudVM{
		ExternalID:       strings.ToLower(inst.ID),
		RegionID:         regionID,
		ZoneID:           formatAzureZoneID(regionID, zones),
		Name:             inst.Name,
		Status:           status,
		PowerState:       vmPowerStateFromStatus(status),
		InstanceType:     instType,
		VCPU:             vcpu,
		MemoryMB:         memMB,
		OSType:           osType,
		OSName:           formatAzureOSName(imgRef.Offer, imgRef.Sku),
		ImageID:          imageID,
		VpcExternalID:    vpcID,
		SubnetExternalID: subnetID,
		EipExternalID:    eipID,
		BillingType:      "postpaid",
		LaunchedAt:       launchedAt,
		RawDiskIDs:       rawDisks,
		RawPrivateIPs:    privateIPs,
		RawPublicIPs:     publicIPs,
		RawSecGroupIDs:   secGroupIDs,
		Tags:             inst.Tags,
		Metadata:         metadata,
	}
}

func extractAzurePowerState(inst azure.SInstance) string {
	if inst.Properties.InstanceView == nil {
		return ""
	}
	const prefix = "PowerState/"
	for _, st := range inst.Properties.InstanceView.Statuses {
		if len(st.Code) > len(prefix) && strings.EqualFold(st.Code[:len(prefix)], prefix) {
			if ps := strings.ToLower(strings.TrimSpace(st.Code[len(prefix):])); ps != "" {
				return ps
			}
		}
	}
	return ""
}

func deriveAzureVMStatus(inst azure.SInstance) string {
	if powerState := extractAzurePowerState(inst); powerState != "" {
		return normalizeVMStatus(powerState)
	}
	switch strings.ToLower(strings.TrimSpace(inst.Properties.ProvisioningState)) {
	case "creating", "updating":
		return "pending"
	case "deleting":
		return "deleting"
	case "failed":
		return "error"
	default:
		// Never infer "running" from ProvisioningState == "Succeeded": stopped/deallocated
		// VMs also report ProvisioningState == "Succeeded" when InstanceView is absent.
		return "unknown"
	}
}

func mergeAzureInstanceViews(instances []azure.SInstance, views map[string]*azure.VirtualMachineInstanceView) {
	if len(views) == 0 {
		return
	}
	for i := range instances {
		if instances[i].Properties.InstanceView != nil && len(instances[i].Properties.InstanceView.Statuses) > 0 {
			continue
		}
		if view, ok := views[strings.ToLower(strings.TrimSpace(instances[i].ID))]; ok && view != nil {
			instances[i].Properties.InstanceView = view
		}
	}
}

func (a *azureRegionAdapter) restConfig() AzureRestConfig {
	if a.restConfigFn != nil {
		return a.restConfigFn()
	}
	return AzureRestConfig{
		CloudEnv:       a.spec.CloudEnv,
		TenantID:       a.spec.TenantID,
		SubscriptionID: a.spec.SubscriptionID,
		ClientID:       a.spec.ClientID,
		ClientSecret:   a.spec.ClientSecret,
		ProxyURL:       a.spec.ProxyURL,
	}
}

func (a *azureRegionAdapter) hasRestCredentials() bool {
	return strings.TrimSpace(a.spec.TenantID) != "" &&
		strings.TrimSpace(a.spec.SubscriptionID) != "" &&
		strings.TrimSpace(a.spec.ClientID) != "" &&
		strings.TrimSpace(a.spec.ClientSecret) != ""
}

func (a *azureRegionAdapter) buildVMSizeMap(ctx context.Context, instances []azure.SInstance) (map[string]azure.SVMSize, error) {
	sizeMap := make(map[string]azure.SVMSize)
	listSizes := a.listSizesFn
	if listSizes == nil {
		listSizes = a.region.ListVmSizes
	}
	sizes, err := listSizes()
	if err != nil {
		if IsThrottleError(err) {
			return nil, err
		}
	} else {
		for _, sz := range sizes {
			sizeMap[strings.ToLower(strings.TrimSpace(sz.Name))] = sz
		}
	}

	missing := false
	for i := range instances {
		vmSize := strings.ToLower(strings.TrimSpace(instances[i].Properties.HardwareProfile.VMSize))
		if vmSize == "" {
			continue
		}
		if _, ok := sizeMap[vmSize]; !ok {
			missing = true
			break
		}
	}
	if missing && a.hasRestCredentials() {
		var (
			skus []CloudSku
			err  error
		)
		if a.listSkusFn != nil {
			skus, err = a.listSkusFn(ctx, a.restConfig(), a.regionID)
		} else {
			skus, err = a.ListSkus(ctx, a.regionID)
		}
		if err != nil {
			if IsThrottleError(err) {
				return nil, err
			}
		} else {
			for _, sku := range skus {
				key := strings.ToLower(strings.TrimSpace(sku.Name))
				if key == "" {
					continue
				}
				if _, ok := sizeMap[key]; !ok {
					sizeMap[key] = azure.SVMSize{
						Name:          sku.Name,
						NumberOfCores: sku.VCPU,
						MemoryInMB:    int32(sku.MemoryMB),
					}
				}
			}
		}
	}
	return sizeMap, nil
}

func mapAzureDisk(regionID string, d azure.SDisk) CloudDisk {
	attachStatus := "available"
	vmID := strings.ToLower(strings.TrimSpace(d.ManagedBy))
	if vmID != "" {
		attachStatus = "attached"
	}
	return CloudDisk{
		ExternalID:   strings.ToLower(d.ID),
		RegionID:     regionID,
		ZoneID:       formatAzureZoneID(regionID, d.Zones),
		Name:         d.GetName(),
		Status:       normalizeDiskStatus(d.GetStatus()),
		DiskType:     d.Sku.Name,
		SizeGB:       int(d.Properties.DiskSizeGB.Int32()),
		IsSystem:     len(d.Properties.OsType) > 0,
		AttachStatus: attachStatus,
		VMExternalID: vmID,
		Tags:         d.Tags,
		Metadata: map[string]any{
			"resource_group": normalizeAzureResourceGroup(d.ID),
			"disk_state":     d.Properties.DiskState,
		},
	}
}

func (a *azureRegionAdapter) ListZones(ctx context.Context) ([]CloudZone, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	name := a.region.DisplayName
	if strings.TrimSpace(name) == "" {
		name = a.regionID
	}
	return []CloudZone{{
		ID:       a.regionID,
		Name:     name,
		RegionID: a.regionID,
		Status:   "available",
	}}, nil
}

func (a *azureRegionAdapter) ListVpcsWithSubnets(ctx context.Context) ([]CloudVpc, []CloudSubnet, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	vpcs, err := a.region.ListVpcs()
	if err != nil {
		return nil, nil, err
	}
	subnetUsedIPs := make(map[string]int)
	if nics, nicErr := a.region.GetNetworkInterfaces(); nicErr == nil {
		for i := range nics {
			for _, ipCfg := range nics[i].Properties.IPConfigurations {
				sid := strings.ToLower(strings.TrimSpace(ipCfg.Properties.Subnet.ID))
				if sid != "" {
					subnetUsedIPs[sid]++
				}
			}
		}
	}
	outVpcs := make([]CloudVpc, 0, len(vpcs))
	var outSubnets []CloudSubnet
	for i := range vpcs {
		v := vpcs[i]
		vpcID := v.GetGlobalId()
		outVpcs = append(outVpcs, CloudVpc{
			ExternalID: vpcID,
			RegionID:   a.regionID,
			ZoneID:     "",
			Name:       v.Name,
			Status:     v.GetStatus(),
			CidrBlock:  v.GetCidrBlock(),
			IsDefault:  v.GetIsDefault(),
			Tags:       v.Tags,
			Metadata: map[string]any{
				"resource_group": normalizeAzureResourceGroup(v.ID),
			},
		})
		for j := range v.Properties.Subnets {
			s := v.Properties.Subnets[j]
			cidr := s.Properties.AddressPrefix
			if cidr == "" && len(s.Properties.AddressPrefixes) > 0 {
				cidr = s.Properties.AddressPrefixes[0]
			}
			subnetKey := strings.ToLower(s.ID)
			outSubnets = append(outSubnets, CloudSubnet{
				ExternalID:       subnetKey,
				RegionID:         a.regionID,
				ZoneID:           "",
				VpcExternalID:    vpcID,
				Name:             s.Name,
				Status:           "available",
				CidrBlock:        cidr,
				AvailableIPCount: azureSubnetAvailableIPs(cidr, subnetUsedIPs[subnetKey]),
				Tags:             s.Tags,
			})
		}
	}
	return outVpcs, outSubnets, nil
}

func (a *azureRegionAdapter) ListEips(ctx context.Context) ([]CloudEip, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ieips, err := a.region.GetIEips()
	if err != nil {
		return nil, err
	}
	pipToVM := make(map[string]string)
	pipToNIC := make(map[string]string)
	nicToVM := make(map[string]string)
	if nics, nicErr := a.region.GetNetworkInterfaces(); nicErr == nil {
		for i := range nics {
			nic := nics[i]
			nicKey := strings.ToLower(strings.TrimSpace(nic.ID))
			vmID := strings.ToLower(strings.TrimSpace(nic.Properties.VirtualMachine.ID))
			if nicKey != "" && vmID != "" {
				nicToVM[nicKey] = vmID
			}
			for _, ipCfg := range nic.Properties.IPConfigurations {
				if ipCfg.Properties.PublicIPAddress == nil {
					continue
				}
				pipKey := strings.ToLower(strings.TrimSpace(ipCfg.Properties.PublicIPAddress.ID))
				if pipKey == "" {
					continue
				}
				if nicKey != "" {
					pipToNIC[pipKey] = nicKey
				}
				if vmID != "" {
					pipToVM[pipKey] = vmID
				}
			}
		}
	} else if IsThrottleError(nicErr) {
		return nil, nicErr
	}

	out := make([]CloudEip, 0, len(ieips))
	for _, ie := range ieips {
		eipKey := strings.ToLower(strings.TrimSpace(ie.GetId()))
		if eipKey == "" {
			eipKey = strings.ToLower(strings.TrimSpace(ie.GetGlobalId()))
		}
		bindStatus := "unbound"
		var nicID, vmID string
		var tags map[string]string
		if azEip, ok := ie.(*azure.SEipAddress); ok {
			if azEip.Properties.IPConfiguration.ID != "" {
				bindStatus = "bound"
				nicID = strings.ToLower(strings.TrimSpace(azEip.GetAssociationExternalId()))
				if extractedNIC, ok := extractAzureNICIDFromIPConfigID(azEip.Properties.IPConfiguration.ID); ok {
					nicKey := strings.ToLower(extractedNIC)
					if nicID == "" {
						nicID = nicKey
					}
					if mappedVM := nicToVM[nicKey]; mappedVM != "" {
						vmID = mappedVM
					}
				}
			}
			tags = azEip.Tags
		}
		if vmID == "" {
			if mappedVM := pipToVM[eipKey]; mappedVM != "" {
				vmID = mappedVM
			}
		}
		if nicID == "" {
			if mappedNIC := pipToNIC[eipKey]; mappedNIC != "" {
				nicID = mappedNIC
			}
		}
		if vmID != "" || nicID != "" {
			bindStatus = "bound"
		}
		out = append(out, CloudEip{
			ExternalID:   ie.GetGlobalId(),
			RegionID:     a.regionID,
			ZoneID:       "",
			Name:         ie.GetName(),
			Status:       normalizeEipStatus(ie.GetStatus()),
			IPAddress:    ie.GetIpAddr(),
			BillingType:  "postpaid",
			BindStatus:   bindStatus,
			VMExternalID: vmID,
			Tags:         tags,
			Metadata: map[string]any{
				"nic_id":         nicID,
				"resource_group": normalizeAzureResourceGroup(ie.GetId()),
			},
		})
	}
	return out, nil
}

func (a *azureRegionAdapter) ListSecurityGroups(ctx context.Context) ([]CloudSecGroup, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sgs, err := a.region.GetISecurityGroups()
	if err != nil {
		return nil, err
	}
	out := make([]CloudSecGroup, 0, len(sgs))
	for _, isg := range sgs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var rules []SecurityGroupRule
		if a.hasRestCredentials() {
			nsgID := strings.TrimSpace(isg.GetId())
			if nsgID == "" {
				nsgID = strings.TrimSpace(isg.GetGlobalId())
			}
			rules, err = FetchAzureNSGRulesREST(ctx, a.restConfig(), nsgID)
			if err != nil {
				return nil, err
			}
		} else {
			rawRules, err := isg.GetRules()
			if err != nil {
				return nil, err
			}
			rules = make([]SecurityGroupRule, 0, len(rawRules))
			for _, rr := range rawRules {
				rules = append(rules, mapCloudmuxSecRule(rr)...)
			}
		}
		tags, _ := isg.GetTags()
		out = append(out, CloudSecGroup{
			ExternalID:  isg.GetGlobalId(),
			RegionID:    a.regionID,
			ZoneID:      a.regionID,
			Name:        isg.GetName(),
			Status:      "available",
			Description: isg.GetDescription(),
			Rules:       rules,
			Tags:        tags,
			Metadata: map[string]any{
				"resource_group": normalizeAzureResourceGroup(isg.GetId()),
			},
		})
	}
	return out, nil
}

func (a *azureRegionAdapter) ListDisks(ctx context.Context) ([]CloudDisk, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	disks, err := a.region.GetDisks()
	if err != nil {
		return nil, err
	}
	out := make([]CloudDisk, 0, len(disks))
	for i := range disks {
		out = append(out, mapAzureDisk(a.regionID, disks[i]))
	}
	return out, nil
}

func mergeAzureRegionRESTInstances(regionID string, sdkInstances, restVMs []azure.SInstance) []azure.SInstance {
	targetRegion := NormalizeAzureLocationKey(regionID)
	merged := make([]azure.SInstance, 0, len(sdkInstances)+len(restVMs))
	seen := make(map[string]int, len(sdkInstances))

	for i := range sdkInstances {
		key := strings.ToLower(strings.TrimSpace(sdkInstances[i].ID))
		if key != "" {
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = len(merged)
		}
		merged = append(merged, sdkInstances[i])
	}

	if targetRegion == "" {
		return merged
	}
	for i := range restVMs {
		if NormalizeAzureLocationKey(restVMs[i].Location) != targetRegion {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(restVMs[i].ID))
		if key == "" {
			continue
		}
		if idx, exists := seen[key]; exists {
			if (merged[idx].Properties.InstanceView == nil || len(merged[idx].Properties.InstanceView.Statuses) == 0) &&
				restVMs[i].Properties.InstanceView != nil && len(restVMs[i].Properties.InstanceView.Statuses) > 0 {
				merged[idx].Properties.InstanceView = restVMs[i].Properties.InstanceView
			}
			continue
		}
		seen[key] = len(merged)
		merged = append(merged, restVMs[i])
	}
	return merged
}

func (a *azureRegionAdapter) ListVMs(ctx context.Context) ([]CloudVM, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	listInstances := a.listInstancesFn
	if listInstances == nil {
		listInstances = a.region.GetInstances
	}
	sdkInstances, err := listInstances()
	if err != nil {
		return nil, err
	}
	instances := sdkInstances
	if a.hasRestCredentials() {
		listRestVMs := a.listRestVMsFn
		if listRestVMs == nil {
			listRestVMs = ListAzureSubscriptionVMsREST
		}
		restVMs, err := listRestVMs(ctx, a.restConfig())
		if err != nil {
			return nil, err
		}
		instances = mergeAzureRegionRESTInstances(a.regionID, sdkInstances, restVMs)
	}
	var zoneMap map[string][]string
	if len(instances) > 0 && a.hasRestCredentials() {
		fetchViews := a.fetchVMViewsZonesFn
		if fetchViews == nil {
			fetchViews = FetchAzureRegionVMViewsAndZones
		}
		views, zMap, err := fetchViews(ctx, a.restConfig(), a.regionID)
		if err != nil {
			return nil, err
		}
		mergeAzureInstanceViews(instances, views)
		zoneMap = zMap
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	listNICs := a.listNICsFn
	if listNICs == nil {
		listNICs = a.region.GetNetworkInterfaces
	}
	nics, err := listNICs()
	if err != nil {
		return nil, err
	}
	nicMap := make(map[string]azure.SInstanceNic, len(nics))
	for i := range nics {
		nicMap[strings.ToLower(nics[i].ID)] = nics[i]
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	listEips := a.listEipsFn
	if listEips == nil {
		listEips = a.region.GetEips
	}
	eips, err := listEips()
	if err != nil {
		return nil, err
	}
	eipMap := make(map[string]azure.SEipAddress, len(eips))
	for i := range eips {
		eipMap[strings.ToLower(eips[i].ID)] = eips[i]
	}

	sizeMap, err := a.buildVMSizeMap(ctx, instances)
	if err != nil {
		return nil, err
	}

	out := make([]CloudVM, 0, len(instances))
	for i := range instances {
		zones := zoneMap[strings.ToLower(instances[i].ID)]
		out = append(out, mapAzureInstanceWithZones(a.regionID, instances[i], zones, nicMap, eipMap, sizeMap))
	}
	return out, nil
}

func (a *azureRegionAdapter) ListSnapshots(ctx context.Context) ([]CloudSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	snaps, err := a.region.GetISnapshots()
	if err != nil {
		return nil, err
	}
	out := make([]CloudSnapshot, 0, len(snaps))
	for _, s := range snaps {
		tags, _ := s.GetTags()
		out = append(out, CloudSnapshot{
			ExternalID:     s.GetGlobalId(),
			RegionID:       a.regionID,
			ZoneID:         a.regionID,
			Name:           s.GetName(),
			Status:         normalizeSnapshotStatus(s.GetStatus()),
			DiskExternalID: strings.ToLower(s.GetDiskId()),
			SizeGB:         int(s.GetSizeMb() / 1024),
			Tags:           tags,
		})
	}
	return out, nil
}

func (a *azureRegionAdapter) ListOwnImages(ctx context.Context) ([]CloudImage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	imgs, err := a.region.GetImages(cloudprovider.ImageTypeCustomized)
	if err != nil {
		return nil, err
	}
	out := make([]CloudImage, 0, len(imgs))
	for i := range imgs {
		img := imgs[i]
		out = append(out, CloudImage{
			ExternalID: strings.ToLower(img.ID),
			RegionID:   a.regionID,
			ZoneID:     a.regionID,
			Name:       img.Name,
			Status:     "available",
			OSType:     strings.ToLower(string(img.GetOsType())),
			OSArch:     img.GetOsArch(),
			SizeGB:     img.GetMinOsDiskSizeGb(),
			OwnerType:  "self",
			Tags:       img.Tags,
		})
	}
	return out, nil
}

func (a *azureRegionAdapter) ListSkus(ctx context.Context, zoneID string) ([]CloudSku, error) {
	return FetchAzureRegionSkus(ctx, a.restConfig(), a.regionID)
}

func (a *azureRegionAdapter) GetRegionPricing(ctx context.Context, skuName string) (RegionPricing, error) {
	if err := ctx.Err(); err != nil {
		return RegionPricing{}, err
	}
	if strings.EqualFold(strings.TrimSpace(a.spec.CloudEnv), AzureEnvChina) {
		return RegionPricing{
			Provider:  ProviderAzure,
			RegionID:  a.regionID,
			Currency:  "USD",
			Source:    "azure_retail_prices",
			FetchedAt: time.Now().UTC(),
			Partial:   true,
			Compute:   make(map[string]ComputeSkuPrice),
			Disks:     make(map[string]DiskTypePricing),
		}, nil
	}
	httpClient, err := buildAzureRestHTTPClient(a.restConfig())
	if err != nil {
		return RegionPricing{}, err
	}
	return FetchAzureRegionPricing(ctx, httpClient, "", a.regionID, skuName)
}

func (a *azureRegionAdapter) ListCuratedPublicImages(ctx context.Context) ([]CloudImage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	templates := CuratedCatalogForProvider(ProviderAzure)
	if a.hasRestCredentials() {
		return ResolveAzureCuratedImages(ctx, a.restConfig(), a.regionID, templates)
	}
	out := make([]CloudImage, 0, len(templates))
	for _, tpl := range templates {
		if tpl.AzureURN == "" {
			continue
		}
		out = append(out, CloudImage{
			ExternalID:     tpl.AzureURN,
			RegionID:       a.regionID,
			ZoneID:         a.regionID,
			Name:           tpl.DisplayName,
			Status:         "available",
			OSType:         tpl.OSType,
			OSDistribution: tpl.OSDistribution,
			OSVersion:      tpl.OSVersion,
			OSArch:         tpl.OSArch,
			OwnerType:      "public",
			CatalogKey:     tpl.Key,
		})
	}
	return out, nil
}

func selectAzureSubnetFromVpcs(vpcs []azure.SVpc, regionID, rg, vpcExternalID string) string {
	targetRegion := normalizeAzureLocationKey(regionID)
	targetVPC := strings.TrimSpace(vpcExternalID)
	targetRG := strings.TrimSpace(rg)

	firstSubnetID := func(v azure.SVpc) string {
		for _, s := range v.Properties.Subnets {
			if id := strings.TrimSpace(s.ID); id != "" {
				return id
			}
		}
		return ""
	}

	inRegion := func(v azure.SVpc) bool {
		if targetRegion == "" || strings.TrimSpace(v.Location) == "" {
			return true
		}
		return normalizeAzureLocationKey(v.Location) == targetRegion
	}

	if targetVPC != "" {
		for _, v := range vpcs {
			if !inRegion(v) {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(v.ID), targetVPC) ||
				strings.EqualFold(strings.TrimSpace(v.GetGlobalId()), targetVPC) ||
				strings.EqualFold(strings.TrimSpace(v.Name), targetVPC) {
				if sid := firstSubnetID(v); sid != "" {
					return sid
				}
			}
		}
		return ""
	}

	// Match a VNet in the target resource group with at least one subnet.
	// Never borrow a VNet/subnet from another resource group.
	if targetRG != "" {
		for _, v := range vpcs {
			if !inRegion(v) {
				continue
			}
			if strings.EqualFold(normalizeAzureResourceGroup(v.ID), targetRG) {
				if sid := firstSubnetID(v); sid != "" {
					return sid
				}
			}
		}
	}

	return ""
}

func resolveAzureCreateVMRG(opts CreateVMOptions) (string, bool) {
	trimmedProject := strings.TrimSpace(opts.ProjectID)
	dedicated := opts.DedicatedResourceGroup || trimmedProject == ""
	if dedicated {
		if trimmedProject != "" {
			rawRG := trimmedProject
			if extracted := extractAzureResourceGroupFromARMID(trimmedProject); extracted != "" {
				rawRG = extracted
			}
			if cleaned := sanitizeAzureRGName(rawRG); cleaned != "" && !strings.EqualFold(cleaned, "Default") {
				return cleaned, true
			}
		}
		return BuildDedicatedAzureRGName(opts.Name), true
	}
	return normalizeAzureResourceGroup(trimmedProject), false
}

func (a *azureRegionAdapter) ensureAzureSubnetID(ctx context.Context, rg, vpcExternalID, subnetExternalID string) (string, error) {
	return a.ensureAzureSubnetIDForVM(ctx, rg, "", vpcExternalID, subnetExternalID, false, true)
}

func (a *azureRegionAdapter) ensureAzureSubnetIDForVM(
	ctx context.Context,
	rg string,
	vmName string,
	vpcExternalID string,
	subnetExternalID string,
	dedicated bool,
	ensureRG bool,
) (string, error) {
	subnetID := strings.TrimSpace(subnetExternalID)
	if subnetID != "" {
		if !strings.HasPrefix(strings.ToLower(subnetID), "/subscriptions/") {
			return "", fmt.Errorf("azure subnet_external_id must be a valid ARM resource ID, got %q", subnetID)
		}
		return subnetID, nil
	}

	vpcs, err := a.region.ListVpcs()
	if err != nil {
		return "", fmt.Errorf("azure list vpcs: %w", err)
	}
	if existing := selectAzureSubnetFromVpcs(vpcs, a.regionID, rg, vpcExternalID); existing != "" {
		return existing, nil
	}

	vnetName := buildAzureRGVNetName(rg)
	if dedicated {
		vnetName = buildAzureVMVNetName(vmName)
	}

	if a.hasRestCredentials() {
		cfg := a.restConfig()
		if ensureRG {
			if err := EnsureAzureResourceGroup(ctx, cfg, rg, a.regionID); err != nil {
				return "", err
			}
		}
		return EnsureAzureSubnetInRG(ctx, cfg, rg, a.regionID, vnetName)
	}

	ivpc, err := a.region.CreateIVpc(&cloudprovider.VpcCreateOptions{
		NAME: vnetName,
		CIDR: "10.0.0.0/16",
	})
	if err != nil {
		return "", fmt.Errorf("azure create default vnet: %w", err)
	}
	net, err := a.region.CreateNetwork(ivpc.GetId(), "default", "10.0.0.0/24", "Cloudex default subnet")
	if err != nil {
		return "", fmt.Errorf("azure create default subnet: %w", err)
	}
	return net.ID, nil
}

func (a *azureRegionAdapter) allocateAndAssociateAzureEIP(vmName, rg, vmID string) error {
	eip, err := a.region.AllocateEIP(buildAzurePublicIPName(vmName), rg)
	if err != nil {
		return wrapPostCreateEIPFailure(strings.ToLower(vmID), "allocate azure eip", err, nil)
	}
	if err := a.region.AssociateEip(eip.ID, vmID); err != nil {
		return wrapPostCreateEIPFailure(strings.ToLower(vmID), "associate azure eip "+eip.ID, err, func() error {
			return a.region.DeallocateEIP(eip.ID)
		})
	}
	return nil
}

func (a *azureRegionAdapter) CreateVM(ctx context.Context, opts CreateVMOptions) (CloudVM, error) {
	if err := ctx.Err(); err != nil {
		return CloudVM{}, err
	}
	imageID, err := normalizeAzureImageIDForSDK(opts.ImageID)
	if err != nil {
		return CloudVM{}, err
	}
	rg, dedicated := resolveAzureCreateVMRG(opts)

	if dedicated && a.hasRestCredentials() {
		rgTags := map[string]string{
			"cloudex_managed":      "true",
			"cloudex_dedicated_vm": strings.TrimSpace(opts.Name),
		}
		if err := EnsureAzureResourceGroupWithTags(ctx, a.restConfig(), rg, a.regionID, rgTags); err != nil {
			return CloudVM{}, err
		}
	}

	subnetID, err := a.ensureAzureSubnetIDForVM(ctx, rg, opts.Name, opts.VpcExternalID, opts.SubnetExternalID, dedicated, !dedicated)
	if err != nil {
		return CloudVM{}, err
	}

	secGroupIDs := opts.SecurityGroupIDs
	if (opts.AllocatePublicIP || dedicated) && len(secGroupIDs) == 0 && a.hasRestCredentials() {
		restCfg := a.restConfig()
		if !dedicated {
			if err := EnsureAzureResourceGroup(ctx, restCfg, rg, a.regionID); err != nil {
				return CloudVM{}, err
			}
		}
		nsgID, err := EnsureAzurePerVMNSG(ctx, restCfg, rg, a.regionID, opts.Name, opts.OSType)
		if err != nil {
			return CloudVM{}, err
		}
		secGroupIDs = []string{nsgID}
	}

	hostname := opts.Hostname
	if hostname == "" {
		hostname = opts.Name
	}
	sysType := opts.SystemDisk.DiskType
	if sysType == "" {
		sysType = "StandardSSD_LRS"
	}

	// Unified ARM REST path when REST credentials are configured so Marketplace `plan`
	// images, standard gallery images (Ubuntu/Debian/Windows), and custom ARM images all
	// consistently support opts.Account, Base64 CustomData, availability zones, NSG, and osDisk sizing.
	if a.hasRestCredentials() {
		cfg := a.restConfig()
		instType := strings.TrimSpace(opts.InstanceType)
		if instType == "" {
			resolved, err := a.resolveAzureInstanceType(ctx, opts.VCPU, opts.MemoryMB)
			if err != nil {
				return CloudVM{}, err
			}
			instType = resolved
		}

		req := AzureRESTVMCreateRequest{
			ResourceGroup: rg,
			Region:        a.regionID,
			ZoneID:        opts.ZoneID,
			Name:          opts.Name,
			Hostname:      hostname,
			InstanceType:  instType,
			OSType:        opts.OSType,
			SystemDisk: DiskSpec{
				DiskType: sysType,
				SizeGB:   opts.SystemDisk.SizeGB,
				Name:     opts.SystemDisk.Name,
			},
			DataDisks: opts.DataDisks,
			Account:   opts.Account,
			Password:  opts.Password,
			PublicKey: opts.PublicKey,
			UserData:  opts.UserData,
			Tags:      opts.Tags,
		}

		rawImageID := strings.TrimSpace(opts.ImageID)
		if strings.HasPrefix(strings.ToLower(rawImageID), "/subscriptions/") {
			req.ImageID = rawImageID
		} else {
			pub, offer, sku, ver, ok := ParseAzureImageURN(rawImageID)
			if !ok {
				return CloudVM{}, fmt.Errorf("invalid azure image_id %q: expected Publisher:Offer:Sku:Version or ARM resource ID", opts.ImageID)
			}
			plan, err := FetchAzureMarketplaceImagePlan(ctx, cfg, a.regionID, pub, offer, sku, ver)
			if err != nil {
				return CloudVM{}, err
			}
			if plan != nil {
				if err := EnsureAzureMarketplaceTermsAccepted(ctx, cfg, *plan); err != nil {
					return CloudVM{}, err
				}
			}
			req.ImagePublisher = pub
			req.ImageOffer = offer
			req.ImageSku = sku
			req.ImageVersion = ver
			req.Plan = plan
		}

		firstSG := ""
		if len(secGroupIDs) > 0 {
			firstSG = secGroupIDs[0]
		}
		createNIC := a.createNICFn
		if createNIC == nil {
			createNIC = a.region.CreateNetworkInterface
		}
		nic, err := createNIC(rg, buildAzureNICName(opts.Name), "", subnetID, firstSG)
		if err != nil {
			return CloudVM{}, fmt.Errorf("azure create network interface: %w", err)
		}
		req.NICID = nic.ID

		vmID, err := CreateAzureVMWithPlanREST(ctx, cfg, req)
		if err != nil {
			_ = a.region.DeleteNetworkInterface(nic.ID)
			return CloudVM{}, err
		}
		if opts.AllocatePublicIP {
			if err := a.allocateAndAssociateAzureEIP(opts.Name, rg, vmID); err != nil {
				return CloudVM{}, err
			}
		}
		return a.GetVM(ctx, vmID)
	}

	dataDisks := make([]cloudprovider.SDiskInfo, 0, len(opts.DataDisks))
	for i, dd := range opts.DataDisks {
		dt := dd.DiskType
		if dt == "" {
			dt = "StandardSSD_LRS"
		}
		ddName := strings.TrimSpace(dd.Name)
		if ddName == "" {
			ddName = buildAzureDataDiskName(opts.Name, i)
		}
		dataDisks = append(dataDisks, cloudprovider.SDiskInfo{
			StorageType: dt,
			SizeGB:      dd.SizeGB,
			Name:        ddName,
		})
	}

	izones, err := a.region.GetIZones()
	if err != nil || len(izones) == 0 {
		return CloudVM{}, fmt.Errorf("azure get zone: %w", err)
	}
	ihosts, err := izones[0].GetIHosts()
	if err != nil || len(ihosts) == 0 {
		return CloudVM{}, fmt.Errorf("azure get host: %w", err)
	}

	sysSizeGB := normalizeAzureSystemDiskSize(opts.SystemDisk.SizeGB, opts.OSType)
	sysDiskName := strings.TrimSpace(opts.SystemDisk.Name)
	if sysDiskName == "" {
		sysDiskName = buildAzureOSDiskName(opts.Name)
	}

	cfg := &cloudprovider.SManagedVMCreateConfig{
		Name:                opts.Name,
		NameEn:              opts.Name,
		Hostname:            hostname,
		ExternalImageId:     imageID,
		OsType:              opts.OSType,
		InstanceType:        opts.InstanceType,
		Cpu:                 opts.VCPU,
		MemoryMB:            opts.MemoryMB,
		ExternalNetworkId:   subnetID,
		ExternalVpcId:       opts.VpcExternalID,
		ExternalSecgroupIds: secGroupIDs,
		Description:         opts.Description,
		SysDisk: cloudprovider.SDiskInfo{
			StorageType: sysType,
			SizeGB:      sysSizeGB,
			Name:        sysDiskName,
		},
		DataDisks: dataDisks,
		Account:   opts.Account,
		Password:  opts.Password,
		PublicKey: opts.PublicKey,
		UserData:  opts.UserData,
		ProjectId: rg,
		Tags:      opts.Tags,
	}
	ivm, err := ihosts[0].CreateVM(cfg)
	if err != nil {
		return CloudVM{}, err
	}

	if opts.AllocatePublicIP {
		if err := a.allocateAndAssociateAzureEIP(opts.Name, rg, ivm.GetId()); err != nil {
			return CloudVM{}, err
		}
	}

	return a.GetVM(ctx, ivm.GetId())
}

func (a *azureRegionAdapter) GetVM(ctx context.Context, vmExternalID string) (CloudVM, error) {
	if err := ctx.Err(); err != nil {
		return CloudVM{}, err
	}
	getInst := a.getInstanceFn
	if getInst == nil {
		getInst = a.region.GetInstance
	}
	inst, err := getInst(vmExternalID)
	if err != nil {
		return CloudVM{}, err
	}
	nicMap := make(map[string]azure.SInstanceNic)
	eipMap := make(map[string]azure.SEipAddress)
	getNIC := a.getNICFn
	if getNIC == nil {
		getNIC = a.region.GetNetworkInterface
	}
	getEip := a.getEipFn
	if getEip == nil {
		getEip = a.region.GetEip
	}
	for _, nicRef := range inst.Properties.NetworkProfile.NetworkInterfaces {
		nic, err := getNIC(nicRef.ID)
		if err != nil {
			continue
		}
		nicMap[strings.ToLower(nic.ID)] = *nic
		for _, ipCfg := range nic.Properties.IPConfigurations {
			if ipCfg.Properties.PublicIPAddress != nil && ipCfg.Properties.PublicIPAddress.ID != "" {
				if eip, err := getEip(ipCfg.Properties.PublicIPAddress.ID); err == nil {
					eipMap[strings.ToLower(eip.ID)] = *eip
				}
			}
		}
	}
	sizeMap, err := a.buildVMSizeMap(ctx, []azure.SInstance{*inst})
	if err != nil {
		return CloudVM{}, err
	}
	var zones []string
	if a.hasRestCredentials() {
		fetchZones := a.fetchVMZonesFn
		if fetchZones == nil {
			fetchZones = FetchAzureVMZonesREST
		}
		if fetchedZones, zErr := fetchZones(ctx, a.restConfig(), inst.ID); zErr == nil {
			zones = fetchedZones
		}
	}
	return mapAzureInstanceWithZones(a.regionID, *inst, zones, nicMap, eipMap, sizeMap), nil
}

func (a *azureRegionAdapter) StartVM(ctx context.Context, vmExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.region.StartVM(vmExternalID)
}

func (a *azureRegionAdapter) StopVM(ctx context.Context, vmExternalID string, opts StopVMOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.region.StopVM(vmExternalID, opts.Force)
}

func (a *azureRegionAdapter) getHostVM(vmExternalID string) (cloudprovider.ICloudVM, error) {
	izones, err := a.region.GetIZones()
	if err != nil {
		return nil, fmt.Errorf("azure get zones: %w", err)
	}
	if len(izones) == 0 {
		return nil, fmt.Errorf("azure get zones: no zones available")
	}
	ihosts, err := izones[0].GetIHosts()
	if err != nil {
		return nil, fmt.Errorf("azure get hosts: %w", err)
	}
	if len(ihosts) == 0 {
		return nil, fmt.Errorf("azure get hosts: no hosts available")
	}
	return ihosts[0].GetIVMById(vmExternalID)
}

func (a *azureRegionAdapter) RebootVM(ctx context.Context, vmExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.hasRestCredentials() {
		return RestartAzureVMREST(ctx, a.restConfig(), vmExternalID)
	}
	if err := a.region.StopVM(vmExternalID, false); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.region.StartVM(vmExternalID)
}

func matchAzureSkuForSize(skus []CloudSku, regionID string, vcpu, memoryMB int) (string, error) {
	if vcpu <= 0 || memoryMB <= 0 {
		return "", fmt.Errorf("azure change_config requires instance_type or positive vcpu and memory_mb")
	}
	for _, sku := range skus {
		name := strings.TrimSpace(sku.Name)
		if name == "" {
			continue
		}
		if sku.VCPU == vcpu && sku.MemoryMB == memoryMB {
			return name, nil
		}
	}
	return "", fmt.Errorf("azure change_config: no available SKU matching %d vCPU and %d MB memory in region %s", vcpu, memoryMB, regionID)
}

func (a *azureRegionAdapter) resolveAzureInstanceType(ctx context.Context, vcpu, memoryMB int) (string, error) {
	if vcpu <= 0 || memoryMB <= 0 {
		return "", fmt.Errorf("azure change_config requires instance_type or positive vcpu and memory_mb")
	}
	skus, err := a.ListSkus(ctx, "")
	if err != nil {
		return "", fmt.Errorf("azure list skus for size resolution: %w", err)
	}
	return matchAzureSkuForSize(skus, a.regionID, vcpu, memoryMB)
}

func (a *azureRegionAdapter) ChangeConfig(ctx context.Context, vmExternalID string, opts ChangeVMConfigOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	instType := strings.TrimSpace(opts.InstanceType)
	if instType == "" {
		resolved, err := a.resolveAzureInstanceType(ctx, opts.VCPU, opts.MemoryMB)
		if err != nil {
			return err
		}
		instType = resolved
	}
	return a.region.ChangeConfig(vmExternalID, instType)
}

func (a *azureRegionAdapter) RebuildRoot(ctx context.Context, vmExternalID string, opts RebuildRootOptions) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if a.hasRestCredentials() {
		return RebuildAzureVMREST(ctx, a.restConfig(), a.regionID, vmExternalID, opts)
	}
	imageID, err := normalizeAzureImageIDForSDK(opts.ImageID)
	if err != nil {
		return "", err
	}
	ivm, err := a.getHostVM(vmExternalID)
	if err != nil {
		return "", err
	}
	if _, err := ivm.RebuildRoot(ctx, &cloudprovider.SManagedVMRebuildRootConfig{
		Account:     opts.Account,
		Password:    opts.Password,
		ImageId:     imageID,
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

func (a *azureRegionAdapter) DeployVM(ctx context.Context, vmExternalID string, opts DeployVMOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ivm, err := a.getHostVM(vmExternalID)
	if err != nil {
		return err
	}
	return ivm.DeployVM(ctx, &cloudprovider.SInstanceDeployOptions{
		Username:      opts.Username,
		Password:      opts.Password,
		PublicKey:     opts.PublicKey,
		KeypairName:   opts.KeypairName,
		DeleteKeypair: opts.DeleteKeypair,
		UserData:      opts.UserData,
	})
}

func (a *azureRegionAdapter) UpdateVMName(ctx context.Context, vmExternalID string, name string) error {
	if ok, _ := CheckCapability(ProviderAzure, "update_vm_name"); !ok {
		return NewCapabilityNotSupportedError(ProviderAzure, "update_vm_name")
	}
	return NewCapabilityNotSupportedError(ProviderAzure, "update_vm_name")
}

func (a *azureRegionAdapter) SetVMTags(ctx context.Context, vmExternalID string, tags map[string]string, replace bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ivm, err := a.getHostVM(vmExternalID)
	if err != nil {
		return err
	}
	return ivm.SetTags(tags, replace)
}

func (a *azureRegionAdapter) SaveImage(ctx context.Context, vmExternalID string, opts SaveImageOptions) (CloudImage, error) {
	if err := ctx.Err(); err != nil {
		return CloudImage{}, err
	}
	ivm, err := a.getHostVM(vmExternalID)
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
		ZoneID:     a.regionID,
		Name:       img.GetName(),
		Status:     "available",
		OSType:     strings.ToLower(string(img.GetOsType())),
		OSArch:     img.GetOsArch(),
		SizeGB:     img.GetMinOsDiskSizeGb(),
		OwnerType:  "self",
	}, nil
}

func (a *azureRegionAdapter) DeleteVM(ctx context.Context, vmExternalID string, opts DeleteVMOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.hasRestCredentials() {
		return DeleteAzureVMWithCleanupREST(ctx, a.restConfig(), vmExternalID, opts)
	}
	if opts.DeleteResourceGroup {
		return errors.New("azure delete_resource_group requires ARM REST credentials")
	}

	inst, err := a.region.GetInstance(vmExternalID)
	if err != nil {
		if isNotFoundError(err) {
			return nil
		}
		return err
	}

	var sysDiskID string
	if inst.Properties.StorageProfile.OsDisk.ManagedDisk != nil {
		sysDiskID = strings.TrimSpace(inst.Properties.StorageProfile.OsDisk.ManagedDisk.ID)
	}
	var dataDiskIDs []string
	for _, dd := range inst.Properties.StorageProfile.DataDisks {
		if dd.ManagedDisk != nil {
			dataDiskIDs = appendUniqueFoldString(dataDiskIDs, dd.ManagedDisk.ID)
		}
	}
	var nicIDs []string
	for _, nicRef := range inst.Properties.NetworkProfile.NetworkInterfaces {
		nicIDs = appendUniqueFoldString(nicIDs, nicRef.ID)
	}
	var pipIDs []string
	if opts.DeletePublicIP {
		for _, nicID := range nicIDs {
			if nic, nicErr := a.region.GetNetworkInterface(nicID); nicErr == nil && nic != nil {
				for _, ipCfg := range nic.Properties.IPConfigurations {
					if ipCfg.Properties.PublicIPAddress != nil {
						pipIDs = appendUniqueFoldString(pipIDs, ipCfg.Properties.PublicIPAddress.ID)
					}
				}
			}
		}
	}

	vmID := strings.TrimSpace(inst.ID)
	if vmID == "" {
		vmID = vmExternalID
	}
	if err := a.region.DeleteVM(vmID); err != nil && !isNotFoundError(err) {
		return err
	}

	var cleanupErrs []error
	for _, nicID := range nicIDs {
		if err := a.region.DeleteNetworkInterface(nicID); err != nil && !isNotFoundError(err) {
			cleanupErrs = append(cleanupErrs, fmt.Errorf("delete azure nic %s: %w", nicID, err))
		}
	}
	if opts.DeletePublicIP {
		for _, pipID := range pipIDs {
			if err := a.region.DeallocateEIP(pipID); err != nil && !isNotFoundError(err) {
				cleanupErrs = append(cleanupErrs, fmt.Errorf("delete azure public ip %s: %w", pipID, err))
			}
		}
	}
	if sysDiskID != "" {
		if err := a.region.DeleteDisk(sysDiskID); err != nil && !isNotFoundError(err) {
			cleanupErrs = append(cleanupErrs, fmt.Errorf("delete azure os disk %s: %w", sysDiskID, err))
		}
	}
	if opts.DeleteDataDisks {
		for _, ddID := range dataDiskIDs {
			if err := a.region.DeleteDisk(ddID); err != nil && !isNotFoundError(err) {
				cleanupErrs = append(cleanupErrs, fmt.Errorf("delete azure data disk %s: %w", ddID, err))
			}
		}
	}
	return errors.Join(cleanupErrs...)
}

func (a *azureRegionAdapter) CreateDisk(ctx context.Context, opts CreateDiskOptions) (CloudDisk, error) {
	if err := ctx.Err(); err != nil {
		return CloudDisk{}, err
	}
	diskType := opts.DiskType
	if diskType == "" {
		diskType = "StandardSSD_LRS"
	}
	d, err := a.region.CreateDisk(diskType, &cloudprovider.DiskCreateConfig{
		Name:       opts.Name,
		SizeGb:     opts.SizeGB,
		Desc:       opts.Description,
		ProjectId:  normalizeAzureResourceGroup(opts.ProjectID),
		SnapshotId: opts.SnapshotID,
		ImageId:    opts.ImageID,
		Tags:       opts.Tags,
	})
	if err != nil {
		return CloudDisk{}, err
	}
	return mapAzureDisk(a.regionID, *d), nil
}

func (a *azureRegionAdapter) AttachDisk(ctx context.Context, diskExternalID, vmExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.region.AttachDisk(vmExternalID, diskExternalID)
}

func (a *azureRegionAdapter) DetachDisk(ctx context.Context, diskExternalID, vmExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.region.DetachDisk(vmExternalID, diskExternalID)
}

func (a *azureRegionAdapter) ResizeDisk(ctx context.Context, diskExternalID string, newSizeGB int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.region.ResizeDisk(diskExternalID, int32(newSizeGB))
}

func (a *azureRegionAdapter) DeleteDisk(ctx context.Context, diskExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.region.DeleteDisk(diskExternalID)
}

func (a *azureRegionAdapter) AllocateEIP(ctx context.Context, opts AllocateEIPOptions) (CloudEip, error) {
	if err := ctx.Err(); err != nil {
		return CloudEip{}, err
	}
	eip, err := a.region.AllocateEIP(opts.Name, normalizeAzureResourceGroup(opts.ProjectID))
	if err != nil {
		return CloudEip{}, err
	}
	return CloudEip{
		ExternalID:  eip.GetGlobalId(),
		RegionID:    a.regionID,
		ZoneID:      a.regionID,
		Name:        eip.Name,
		Status:      normalizeEipStatus(eip.GetStatus()),
		IPAddress:   eip.GetIpAddr(),
		BillingType: "postpaid",
		BindStatus:  "unbound",
		Tags:        eip.Tags,
	}, nil
}

func (a *azureRegionAdapter) AssociateEIP(ctx context.Context, eipExternalID, vmExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.region.AssociateEip(eipExternalID, vmExternalID)
}

func (a *azureRegionAdapter) DissociateEIP(ctx context.Context, eipExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.hasRestCredentials() {
		return DissociateAzureEIPREST(ctx, a.restConfig(), eipExternalID)
	}
	eip, err := a.region.GetEip(eipExternalID)
	if err != nil {
		if isNotFoundError(err) {
			return nil
		}
		return err
	}
	if strings.TrimSpace(eip.Properties.IPConfiguration.ID) == "" {
		return nil
	}
	targetID := strings.TrimSpace(eip.ID)
	if targetID == "" {
		targetID = eipExternalID
	}
	return a.region.DissociateEip(targetID)
}

func (a *azureRegionAdapter) ReleaseEIP(ctx context.Context, eipExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.region.DeallocateEIP(eipExternalID)
}

func (a *azureRegionAdapter) SetVMSecurityGroups(ctx context.Context, vmExternalID string, secGroupExternalIDs []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(secGroupExternalIDs) != 1 {
		return fmt.Errorf("azure supports exactly 1 network security group per VM NIC, got %d", len(secGroupExternalIDs))
	}
	return a.region.SetSecurityGroup(vmExternalID, secGroupExternalIDs[0])
}

func (a *azureRegionAdapter) SyncSecurityGroupRules(ctx context.Context, secGroupExternalID string, rules []SecurityGroupRule) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.hasRestCredentials() {
		return SyncAzureNSGRulesREST(ctx, a.restConfig(), secGroupExternalID, rules)
	}
	sg, err := a.region.GetISecurityGroupById(secGroupExternalID)
	if err != nil {
		return err
	}
	return syncCloudmuxSecurityGroupRules(ctx, sg, rules, false)
}

func (a *azureRegionAdapter) CreateSnapshot(ctx context.Context, opts CreateSnapshotOptions) (CloudSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return CloudSnapshot{}, err
	}
	s, err := a.region.CreateSnapshot(opts.DiskExternalID, opts.Name, opts.Description)
	if err != nil {
		return CloudSnapshot{}, err
	}
	return CloudSnapshot{
		ExternalID:     s.GetGlobalId(),
		RegionID:       a.regionID,
		ZoneID:         a.regionID,
		Name:           s.Name,
		Status:         normalizeSnapshotStatus(s.GetStatus()),
		DiskExternalID: strings.ToLower(s.GetDiskId()),
		SizeGB:         int(s.GetSizeMb() / 1024),
		Tags:           s.Tags,
	}, nil
}

func (a *azureRegionAdapter) DeleteSnapshot(ctx context.Context, snapshotExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.region.DeleteSnapshot(snapshotExternalID)
}

func (a *azureRegionAdapter) DeleteImage(ctx context.Context, imageExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.region.DeleteImage(imageExternalID)
}
