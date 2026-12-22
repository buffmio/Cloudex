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

import "context"

// AdapterFactory constructs authenticated ProviderAdapter instances from decrypted AccountSpec.
type AdapterFactory interface {
	Open(ctx context.Context, spec AccountSpec) (ProviderAdapter, error)
}

// ProviderAdapter exposes account-level cloud operations across regions and metrics.
type ProviderAdapter interface {
	VerifyAndListRegions(ctx context.Context) ([]CloudRegion, error)
	Region(regionID string) (RegionAdapter, error)
	GetMetrics(ctx context.Context, req MetricQuery) ([]MetricSeries, error)
}

// RegionAdapter exposes strictly region-level batch read interfaces (preventing
// per-VM GetIDisks/GetIEIP N+1 loops) plus explicit lifecycle/resource write actions.
type RegionAdapter interface {
	// Region-level batch reads (Wave 1-4 sync + on-demand metadata)
	ListZones(ctx context.Context) ([]CloudZone, error)
	ListVpcsWithSubnets(ctx context.Context) ([]CloudVpc, []CloudSubnet, error)
	ListEips(ctx context.Context) ([]CloudEip, error)
	ListSecurityGroups(ctx context.Context) ([]CloudSecGroup, error)
	ListDisks(ctx context.Context) ([]CloudDisk, error)
	ListVMs(ctx context.Context) ([]CloudVM, error)
	ListSnapshots(ctx context.Context) ([]CloudSnapshot, error)
	ListOwnImages(ctx context.Context) ([]CloudImage, error)
	ListSkus(ctx context.Context, zoneID string) ([]CloudSku, error)
	ListCuratedPublicImages(ctx context.Context) ([]CloudImage, error)
	GetRegionPricing(ctx context.Context, skuName string) (RegionPricing, error)

	// VM lifecycle & write operations
	CreateVM(ctx context.Context, opts CreateVMOptions) (CloudVM, error)
	GetVM(ctx context.Context, vmExternalID string) (CloudVM, error)
	StartVM(ctx context.Context, vmExternalID string) error
	StopVM(ctx context.Context, vmExternalID string, opts StopVMOptions) error
	RebootVM(ctx context.Context, vmExternalID string) error
	ChangeConfig(ctx context.Context, vmExternalID string, opts ChangeVMConfigOptions) error
	RebuildRoot(ctx context.Context, vmExternalID string, opts RebuildRootOptions) (string, error)
	DeployVM(ctx context.Context, vmExternalID string, opts DeployVMOptions) error
	UpdateVMName(ctx context.Context, vmExternalID string, name string) error
	SetVMTags(ctx context.Context, vmExternalID string, tags map[string]string, replace bool) error
	SaveImage(ctx context.Context, vmExternalID string, opts SaveImageOptions) (CloudImage, error)
	DeleteVM(ctx context.Context, vmExternalID string, opts DeleteVMOptions) error

	// Associated resource write operations
	CreateDisk(ctx context.Context, opts CreateDiskOptions) (CloudDisk, error)
	AttachDisk(ctx context.Context, diskExternalID, vmExternalID string) error
	DetachDisk(ctx context.Context, diskExternalID, vmExternalID string) error
	ResizeDisk(ctx context.Context, diskExternalID string, newSizeGB int) error
	DeleteDisk(ctx context.Context, diskExternalID string) error

	AllocateEIP(ctx context.Context, opts AllocateEIPOptions) (CloudEip, error)
	AssociateEIP(ctx context.Context, eipExternalID, vmExternalID string) error
	DissociateEIP(ctx context.Context, eipExternalID string) error
	ReleaseEIP(ctx context.Context, eipExternalID string) error

	SetVMSecurityGroups(ctx context.Context, vmExternalID string, secGroupExternalIDs []string) error
	SyncSecurityGroupRules(ctx context.Context, secGroupExternalID string, rules []SecurityGroupRule) error

	CreateSnapshot(ctx context.Context, opts CreateSnapshotOptions) (CloudSnapshot, error)
	DeleteSnapshot(ctx context.Context, snapshotExternalID string) error
	DeleteImage(ctx context.Context, imageExternalID string) error
}
