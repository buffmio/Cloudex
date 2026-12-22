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
	"maps"
	"slices"
	"strings"

	"github.com/oswald/cloudex/internal/cloud"
)

// AssociationResult contains cloned, locally cross-linked region resources produced
// without issuing any per-VM cloud API calls.
type AssociationResult struct {
	VMs            []cloud.CloudVM
	Disks          []cloud.CloudDisk
	Eips           []cloud.CloudEip
	SecurityGroups []cloud.CloudSecGroup
}

// AssociateRegionResources performs pure in-memory cross-linking between batch-fetched
// VMs, Disks, EIPs, and SecurityGroups across AWS, Azure, and GCP payload conventions.
func AssociateRegionResources(
	vms []cloud.CloudVM,
	disks []cloud.CloudDisk,
	eips []cloud.CloudEip,
	sgs []cloud.CloudSecGroup,
) AssociationResult {
	outVMs := make([]cloud.CloudVM, len(vms))
	for i := range vms {
		outVMs[i] = cloneCloudVM(vms[i])
	}
	outDisks := make([]cloud.CloudDisk, len(disks))
	for i := range disks {
		outDisks[i] = cloneCloudDisk(disks[i])
	}
	outEips := make([]cloud.CloudEip, len(eips))
	for i := range eips {
		outEips[i] = cloneCloudEip(eips[i])
	}
	outSGs := make([]cloud.CloudSecGroup, len(sgs))
	for i := range sgs {
		outSGs[i] = cloneCloudSecGroup(sgs[i])
	}

	vmIdxByID := make(map[string]int, len(outVMs))
	vmIdxByLowerID := make(map[string]int, len(outVMs))
	for i := range outVMs {
		if id := strings.TrimSpace(outVMs[i].ExternalID); id != "" {
			vmIdxByID[id] = i
			vmIdxByLowerID[strings.ToLower(id)] = i
		}
	}
	lookupVM := func(id string) (int, bool) {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			return 0, false
		}
		if idx, ok := vmIdxByID[trimmed]; ok {
			return idx, true
		}
		if idx, ok := vmIdxByLowerID[strings.ToLower(trimmed)]; ok {
			return idx, true
		}
		return 0, false
	}

	diskIdxByID := make(map[string]int, len(outDisks))
	diskIdxByLowerID := make(map[string]int, len(outDisks))
	diskIdxBySelfLink := make(map[string]int, len(outDisks))
	for i := range outDisks {
		if id := strings.TrimSpace(outDisks[i].ExternalID); id != "" {
			diskIdxByID[id] = i
			diskIdxByLowerID[strings.ToLower(id)] = i
		}
		if outDisks[i].Metadata != nil {
			if rawLink, ok := outDisks[i].Metadata["self_link"].(string); ok {
				trimmed := strings.TrimRight(strings.TrimSpace(rawLink), "/")
				if trimmed != "" {
					diskIdxBySelfLink[trimmed] = i
					if norm := normalizeSelfLinkSuffix(trimmed); norm != "" {
						diskIdxBySelfLink[norm] = i
					}
				}
			}
		}
	}
	lookupDisk := func(ref string) (int, bool) {
		trimmed := strings.TrimRight(strings.TrimSpace(ref), "/")
		if trimmed == "" {
			return 0, false
		}
		if idx, ok := diskIdxByID[trimmed]; ok {
			return idx, true
		}
		if idx, ok := diskIdxByLowerID[strings.ToLower(trimmed)]; ok {
			return idx, true
		}
		if idx, ok := diskIdxBySelfLink[trimmed]; ok {
			return idx, true
		}
		if norm := normalizeSelfLinkSuffix(trimmed); norm != "" {
			if idx, ok := diskIdxBySelfLink[norm]; ok {
				return idx, true
			}
		}
		return 0, false
	}

	eipIdxByID := make(map[string]int, len(outEips))
	eipIdxByLowerID := make(map[string]int, len(outEips))
	eipIdxByIP := make(map[string]int, len(outEips))
	for i := range outEips {
		if id := strings.TrimSpace(outEips[i].ExternalID); id != "" {
			eipIdxByID[id] = i
			eipIdxByLowerID[strings.ToLower(id)] = i
		}
		if ip := strings.TrimSpace(outEips[i].IPAddress); ip != "" {
			if _, exists := eipIdxByIP[ip]; !exists {
				eipIdxByIP[ip] = i
			}
		}
	}
	lookupEIP := func(id string) (int, bool) {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			return 0, false
		}
		if idx, ok := eipIdxByID[trimmed]; ok {
			return idx, true
		}
		if idx, ok := eipIdxByLowerID[strings.ToLower(trimmed)]; ok {
			return idx, true
		}
		return 0, false
	}

	sgIdxByID := make(map[string]int, len(outSGs))
	sgIdxByLowerID := make(map[string]int, len(outSGs))
	for i := range outSGs {
		if id := strings.TrimSpace(outSGs[i].ExternalID); id != "" {
			sgIdxByID[id] = i
			sgIdxByLowerID[strings.ToLower(id)] = i
		}
	}
	lookupSG := func(id string) (string, bool) {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			return "", false
		}
		if idx, ok := sgIdxByID[trimmed]; ok {
			return outSGs[idx].ExternalID, true
		}
		if idx, ok := sgIdxByLowerID[strings.ToLower(trimmed)]; ok {
			return outSGs[idx].ExternalID, true
		}
		return trimmed, false
	}

	// 1. Forward pass: VM.RawDiskIDs -> Disk.VMExternalID & canonical disk IDs; normalize SGs & IPs.
	for i := range outVMs {
		if len(outVMs[i].RawDiskIDs) > 0 {
			normDisks := make([]string, 0, len(outVMs[i].RawDiskIDs))
			for _, ref := range outVMs[i].RawDiskIDs {
				if dIdx, ok := lookupDisk(ref); ok {
					outDisks[dIdx].VMExternalID = outVMs[i].ExternalID
					outDisks[dIdx].AttachStatus = "attached"
					normDisks = appendUniqueTrimmed(normDisks, outDisks[dIdx].ExternalID)
				} else {
					normDisks = appendUniqueTrimmed(normDisks, ref)
				}
			}
			outVMs[i].RawDiskIDs = normDisks
		}

		if len(outVMs[i].RawSecGroupIDs) > 0 {
			normSGs := make([]string, 0, len(outVMs[i].RawSecGroupIDs))
			for _, sgRef := range outVMs[i].RawSecGroupIDs {
				canonical, _ := lookupSG(sgRef)
				normSGs = appendUniqueTrimmed(normSGs, canonical)
			}
			outVMs[i].RawSecGroupIDs = normSGs
		}

		outVMs[i].RawPrivateIPs = dedupStrings(outVMs[i].RawPrivateIPs)
		outVMs[i].RawPublicIPs = dedupStrings(outVMs[i].RawPublicIPs)
	}

	// 2. Reverse pass: Disk.VMExternalID -> VM.RawDiskIDs (normalizing Azure/GCP VM ID casing).
	for dIdx := range outDisks {
		if vmIdx, ok := lookupVM(outDisks[dIdx].VMExternalID); ok {
			outDisks[dIdx].VMExternalID = outVMs[vmIdx].ExternalID
			outDisks[dIdx].AttachStatus = "attached"
			outVMs[vmIdx].RawDiskIDs = appendUniqueTrimmed(outVMs[vmIdx].RawDiskIDs, outDisks[dIdx].ExternalID)
		}
	}

	// 3. EIP association: match via EIP.VMExternalID, VM.EipExternalID, or IPAddress.
	for eIdx := range outEips {
		if vmIdx, ok := lookupVM(outEips[eIdx].VMExternalID); ok {
			outEips[eIdx].VMExternalID = outVMs[vmIdx].ExternalID
			outEips[eIdx].BindStatus = "bound"
			if outVMs[vmIdx].EipExternalID == "" {
				outVMs[vmIdx].EipExternalID = outEips[eIdx].ExternalID
			}
			if ip := strings.TrimSpace(outEips[eIdx].IPAddress); ip != "" {
				outVMs[vmIdx].RawPublicIPs = appendUniqueTrimmed(outVMs[vmIdx].RawPublicIPs, ip)
			}
		}
	}

	for vmIdx := range outVMs {
		if outVMs[vmIdx].EipExternalID != "" {
			if eIdx, ok := lookupEIP(outVMs[vmIdx].EipExternalID); ok {
				outVMs[vmIdx].EipExternalID = outEips[eIdx].ExternalID
				if outEips[eIdx].VMExternalID == "" {
					outEips[eIdx].VMExternalID = outVMs[vmIdx].ExternalID
				}
				outEips[eIdx].BindStatus = "bound"
				if ip := strings.TrimSpace(outEips[eIdx].IPAddress); ip != "" {
					outVMs[vmIdx].RawPublicIPs = appendUniqueTrimmed(outVMs[vmIdx].RawPublicIPs, ip)
				}
			}
		}

		for _, pubIP := range outVMs[vmIdx].RawPublicIPs {
			if eIdx, ok := eipIdxByIP[strings.TrimSpace(pubIP)]; ok {
				if outVMs[vmIdx].EipExternalID == "" {
					outVMs[vmIdx].EipExternalID = outEips[eIdx].ExternalID
				}
				if outEips[eIdx].VMExternalID == "" {
					outEips[eIdx].VMExternalID = outVMs[vmIdx].ExternalID
					outEips[eIdx].BindStatus = "bound"
				}
			}
		}
	}

	return AssociationResult{
		VMs:            outVMs,
		Disks:          outDisks,
		Eips:           outEips,
		SecurityGroups: outSGs,
	}
}

func normalizeSelfLinkSuffix(link string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(link), "/")
	if idx := strings.Index(trimmed, "/projects/"); idx >= 0 {
		return trimmed[idx+1:]
	}
	return ""
}

func appendUniqueTrimmed(dst []string, val string) []string {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return dst
	}
	if slices.Contains(dst, trimmed) {
		return dst
	}
	return append(dst, trimmed)
}

func dedupStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		out = appendUniqueTrimmed(out, s)
	}
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	return maps.Clone(in)
}

func cloneAnyMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	return maps.Clone(in)
}

func cloneCloudVM(v cloud.CloudVM) cloud.CloudVM {
	v.RawDiskIDs = slices.Clone(v.RawDiskIDs)
	v.RawPrivateIPs = slices.Clone(v.RawPrivateIPs)
	v.RawPublicIPs = slices.Clone(v.RawPublicIPs)
	v.RawSecGroupIDs = slices.Clone(v.RawSecGroupIDs)
	v.Tags = cloneStringMap(v.Tags)
	v.Metadata = cloneAnyMap(v.Metadata)
	return v
}

func cloneCloudDisk(d cloud.CloudDisk) cloud.CloudDisk {
	d.Tags = cloneStringMap(d.Tags)
	d.Metadata = cloneAnyMap(d.Metadata)
	return d
}

func cloneCloudEip(e cloud.CloudEip) cloud.CloudEip {
	e.Tags = cloneStringMap(e.Tags)
	e.Metadata = cloneAnyMap(e.Metadata)
	return e
}

func cloneCloudSecGroup(s cloud.CloudSecGroup) cloud.CloudSecGroup {
	s.Rules = slices.Clone(s.Rules)
	s.Tags = cloneStringMap(s.Tags)
	s.Metadata = cloneAnyMap(s.Metadata)
	return s
}
