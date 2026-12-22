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
	"fmt"
	"time"
)

// Provider identifies one of Cloudex's supported public cloud vendors.
type Provider string

const (
	ProviderAWS    Provider = "aws"
	ProviderAzure  Provider = "azure"
	ProviderGoogle Provider = "google"
)

// Supported cloud environment names mapped to cloudmux URLs.
const (
	AWSEnvInternational = "InternationalCloud"
	AWSEnvChina         = "ChinaCloud"

	AzureEnvPublic       = "AzurePublicCloud"
	AzureEnvChina        = "AzureChinaCloud"
	AzureEnvUSGovernment = "AzureUSGovernmentCloud"
)

// Canonical VM metric series names shared across Cloudex monitor and adapters.
const (
	MetricCPUUsage      = "cpu_usage"
	MetricNetRxBps      = "net_rx_bps"
	MetricNetTxBps      = "net_tx_bps"
	MetricDiskReadBps   = "disk_read_bps"
	MetricDiskWriteBps  = "disk_write_bps"
	MetricDiskReadIOPS  = "disk_read_iops"
	MetricDiskWriteIOPS = "disk_write_iops"
	MetricMemUsage      = "mem_usage"
	MetricDiskUsage     = "disk_usage"
)

// ValidProviders returns all supported cloud providers in stable display order.
func ValidProviders() []Provider {
	return []Provider{ProviderAWS, ProviderAzure, ProviderGoogle}
}

// Valid reports whether p is a supported Cloudex cloud provider.
func (p Provider) Valid() bool {
	switch p {
	case ProviderAWS, ProviderAzure, ProviderGoogle:
		return true
	default:
		return false
	}
}

// CloudmuxVendor maps Cloudex's lowercase provider identifier to the exact
// vendor name registered by yunion.io/x/cloudmux.
func (p Provider) CloudmuxVendor() (string, error) {
	switch p {
	case ProviderAWS:
		return "Aws", nil
	case ProviderAzure:
		return "Azure", nil
	case ProviderGoogle:
		return "Google", nil
	default:
		return "", fmt.Errorf("unsupported cloud provider %q", p)
	}
}

// CoreMetricNames returns the 7 core VM metrics supported across AWS, Azure, and GCP.
func CoreMetricNames() []string {
	return []string{
		MetricCPUUsage,
		MetricNetRxBps,
		MetricNetTxBps,
		MetricDiskReadBps,
		MetricDiskWriteBps,
		MetricDiskReadIOPS,
		MetricDiskWriteIOPS,
	}
}

// AccountSpec holds decrypted cloud account credentials and connection settings.
type AccountSpec struct {
	ID       string   `json:"id,omitempty"`
	Name     string   `json:"name,omitempty"`
	Provider Provider `json:"provider"`
	CloudEnv string   `json:"cloud_env,omitempty"`
	ProxyURL string   `json:"proxy_url,omitempty"`

	// AWS credentials
	AccessKeyID     string `json:"access_key_id,omitempty"`
	SecretAccessKey string `json:"secret_access_key,omitempty"`
	AccountID       string `json:"account_id,omitempty"`
	AssumeRoleName  string `json:"assume_role_name,omitempty"`

	// Azure credentials
	TenantID       string `json:"tenant_id,omitempty"`
	SubscriptionID string `json:"subscription_id,omitempty"`
	ClientID       string `json:"client_id,omitempty"`
	ClientSecret   string `json:"client_secret,omitempty"`

	// GCP Service Account credentials
	ProjectID    string `json:"project_id,omitempty"`
	ClientEmail  string `json:"client_email,omitempty"`
	PrivateKeyID string `json:"private_key_id,omitempty"`
	PrivateKey   string `json:"private_key,omitempty"`
}

// CloudRegion represents a cloud provider region.
type CloudRegion struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// CloudZone represents an availability zone within a region.
type CloudZone struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	RegionID string `json:"region_id"`
	Status   string `json:"status"`
}

// CloudVpc represents a virtual network / VPC within a region.
type CloudVpc struct {
	ExternalID string            `json:"external_id"`
	RegionID   string            `json:"region_id"`
	ZoneID     string            `json:"zone_id"`
	Name       string            `json:"name"`
	Status     string            `json:"status"`
	CidrBlock  string            `json:"cidr_block"`
	IsDefault  bool              `json:"is_default"`
	Tags       map[string]string `json:"tags,omitempty"`
	Metadata   map[string]any    `json:"metadata,omitempty"`
}

// CloudSubnet represents a subnet inside a VPC.
type CloudSubnet struct {
	ExternalID       string            `json:"external_id"`
	RegionID         string            `json:"region_id"`
	ZoneID           string            `json:"zone_id"`
	VpcExternalID    string            `json:"vpc_external_id"`
	Name             string            `json:"name"`
	Status           string            `json:"status"`
	CidrBlock        string            `json:"cidr_block"`
	AvailableIPCount int               `json:"available_ip_count"`
	IsDefault        bool              `json:"is_default"`
	Tags             map[string]string `json:"tags,omitempty"`
	Metadata         map[string]any    `json:"metadata,omitempty"`
}

// SecurityGroupRule represents a normalized ingress or egress firewall rule.
type SecurityGroupRule struct {
	ID          string `json:"id,omitempty"`
	Direction   string `json:"direction"`
	Action      string `json:"action"`
	Protocol    string `json:"protocol"`
	Ports       string `json:"ports"`
	CIDR        string `json:"cidr"`
	Priority    int    `json:"priority"`
	Description string `json:"description,omitempty"`
}

// CloudSecGroup represents a cloud security group and its rules.
type CloudSecGroup struct {
	ExternalID    string              `json:"external_id"`
	RegionID      string              `json:"region_id"`
	ZoneID        string              `json:"zone_id"`
	VpcExternalID string              `json:"vpc_external_id"`
	Name          string              `json:"name"`
	Status        string              `json:"status"`
	Description   string              `json:"description"`
	Rules         []SecurityGroupRule `json:"rules"`
	Tags          map[string]string   `json:"tags,omitempty"`
	Metadata      map[string]any      `json:"metadata,omitempty"`
}

// CloudDisk represents a block storage volume fetched at region level.
type CloudDisk struct {
	ExternalID         string            `json:"external_id"`
	RegionID           string            `json:"region_id"`
	ZoneID             string            `json:"zone_id"`
	Name               string            `json:"name"`
	Status             string            `json:"status"`
	DiskType           string            `json:"disk_type"`
	SizeGB             int               `json:"size_gb"`
	IsSystem           bool              `json:"is_system"`
	AttachStatus       string            `json:"attach_status"`
	VMExternalID       string            `json:"vm_external_id"`
	DeleteWithInstance bool              `json:"delete_with_instance"`
	IOPS               int               `json:"iops"`
	ThroughputMbps     int               `json:"throughput_mbps"`
	Tags               map[string]string `json:"tags,omitempty"`
	Metadata           map[string]any    `json:"metadata,omitempty"`
}

// CloudEip represents an elastic/static public IP address.
type CloudEip struct {
	ExternalID    string            `json:"external_id"`
	RegionID      string            `json:"region_id"`
	ZoneID        string            `json:"zone_id"`
	Name          string            `json:"name"`
	Status        string            `json:"status"`
	IPAddress     string            `json:"ip_address"`
	BandwidthMbps int               `json:"bandwidth_mbps"`
	BillingType   string            `json:"billing_type"`
	BindStatus    string            `json:"bind_status"`
	VMExternalID  string            `json:"vm_external_id"`
	Tags          map[string]string `json:"tags,omitempty"`
	Metadata      map[string]any    `json:"metadata,omitempty"`
}

// CloudVM represents a virtual machine returned from a region-level batch list.
// Raw* slices hold inline references from the VM list payload for local in-memory
// association in syncer without issuing N+1 GetIDisks/GetIEIP calls.
type CloudVM struct {
	ExternalID       string            `json:"external_id"`
	RegionID         string            `json:"region_id"`
	ZoneID           string            `json:"zone_id"`
	Name             string            `json:"name"`
	Status           string            `json:"status"`
	PowerState       string            `json:"power_state"`
	InstanceType     string            `json:"instance_type"`
	VCPU             int               `json:"vcpu"`
	MemoryMB         int               `json:"memory_mb"`
	OSType           string            `json:"os_type"`
	OSName           string            `json:"os_name"`
	ImageID          string            `json:"image_id"`
	VpcExternalID    string            `json:"vpc_external_id"`
	SubnetExternalID string            `json:"subnet_external_id"`
	EipExternalID    string            `json:"eip_external_id"`
	BillingType      string            `json:"billing_type"`
	LaunchedAt       *time.Time        `json:"launched_at,omitempty"`
	RawDiskIDs       []string          `json:"raw_disk_ids,omitempty"`
	RawPrivateIPs    []string          `json:"raw_private_ips,omitempty"`
	RawPublicIPs     []string          `json:"raw_public_ips,omitempty"`
	RawSecGroupIDs   []string          `json:"raw_sec_group_ids,omitempty"`
	Tags             map[string]string `json:"tags,omitempty"`
	Metadata         map[string]any    `json:"metadata,omitempty"`
}

// CloudSnapshot represents a disk snapshot.
type CloudSnapshot struct {
	ExternalID     string            `json:"external_id"`
	RegionID       string            `json:"region_id"`
	ZoneID         string            `json:"zone_id"`
	Name           string            `json:"name"`
	Status         string            `json:"status"`
	DiskExternalID string            `json:"disk_external_id"`
	SizeGB         int               `json:"size_gb"`
	CreatedAtCloud *time.Time        `json:"created_at_cloud,omitempty"`
	Tags           map[string]string `json:"tags,omitempty"`
	Metadata       map[string]any    `json:"metadata,omitempty"`
}

// CloudImage represents an account custom image or resolved curated public image.
type CloudImage struct {
	ExternalID     string            `json:"external_id"`
	RegionID       string            `json:"region_id"`
	ZoneID         string            `json:"zone_id"`
	Name           string            `json:"name"`
	Status         string            `json:"status"`
	OSType         string            `json:"os_type"`
	OSDistribution string            `json:"os_distribution,omitempty"`
	OSVersion      string            `json:"os_version,omitempty"`
	OSArch         string            `json:"os_arch"`
	SizeGB         int               `json:"size_gb"`
	OwnerType      string            `json:"owner_type"`
	CatalogKey     string            `json:"catalog_key,omitempty"`
	Tags           map[string]string `json:"tags,omitempty"`
	Metadata       map[string]any    `json:"metadata,omitempty"`
}

// CloudSku represents an available VM instance type / machine type in a region/zone.
type CloudSku struct {
	Name               string         `json:"name"`
	InstanceTypeFamily string         `json:"instance_type_family,omitempty"`
	RegionID           string         `json:"region_id"`
	ZoneID             string         `json:"zone_id,omitempty"`
	VCPU               int            `json:"vcpu"`
	MemoryMB           int            `json:"memory_mb"`
	CPUArch            string         `json:"cpu_arch,omitempty"`
	Status             string         `json:"status"`
	Metadata           map[string]any `json:"metadata,omitempty"`
}

// MetricQuery specifies parameters for on-demand VM metric retrieval.
type MetricQuery struct {
	RegionID                 string    `json:"region_id"`
	VMExternalID             string    `json:"vm_external_id"`
	StartTime                time.Time `json:"start_time"`
	EndTime                  time.Time `json:"end_time"`
	IntervalSeconds          int       `json:"interval_seconds,omitempty"`
	OSType                   string    `json:"os_type,omitempty"`
	MetricNames              []string  `json:"metric_names,omitempty"`
	IncludeAzureAgentMetrics bool      `json:"include_azure_agent_metrics,omitempty"`
}

// MetricPoint is a single timestamped metric sample.
type MetricPoint struct {
	Timestamp time.Time         `json:"timestamp"`
	Value     float64           `json:"value"`
	Tags      map[string]string `json:"tags,omitempty"`
}

// MetricSeries is a named time-series of VM performance samples.
type MetricSeries struct {
	Name   string        `json:"name"`
	Unit   string        `json:"unit"`
	Points []MetricPoint `json:"points"`
}

// ComputeSkuPrice holds hourly on-demand USD rates for a VM SKU by OS type.
type ComputeSkuPrice struct {
	LinuxHourlyUSD   *float64 `json:"linux_hourly_usd,omitempty"`
	WindowsHourlyUSD *float64 `json:"windows_hourly_usd,omitempty"`
}

// DiskTierPrice represents a fixed monthly USD tier for tiered managed disks (Azure).
type DiskTierPrice struct {
	Name       string  `json:"name"`
	MaxSizeGB  int     `json:"max_size_gb"`
	MonthlyUSD float64 `json:"monthly_usd"`
}

// DiskTypePricing describes USD pricing for a disk type in either per-GiB or tiered mode.
type DiskTypePricing struct {
	// Mode: "per_gb_month" (AWS/GCP) or "tier_month" (Azure Managed Disks)
	Mode               string          `json:"mode"`
	MonthlyPerGBUSD    *float64        `json:"monthly_per_gb_usd,omitempty"`
	IopsMonthlyPerUnit *float64        `json:"iops_monthly_per_unit_usd,omitempty"`
	FreeIopsBaseline   int             `json:"free_iops_baseline,omitempty"`
	Tiers              []DiskTierPrice `json:"tiers,omitempty"`
}

// RegionPricing holds compact USD on-demand pricing maps for VM creation estimation.
type RegionPricing struct {
	Provider          Provider                   `json:"provider"`
	RegionID          string                     `json:"region_id"`
	Currency          string                     `json:"currency"`
	Source            string                     `json:"source"`
	FetchedAt         time.Time                  `json:"fetched_at"`
	Partial           bool                       `json:"partial,omitempty"`
	Compute           map[string]ComputeSkuPrice `json:"compute"`
	Disks             map[string]DiskTypePricing `json:"disks"`
	PublicIPHourlyUSD *float64                   `json:"public_ip_hourly_usd,omitempty"`
}

// DiskSpec configures a system or data disk during VM creation.
type DiskSpec struct {
	DiskType       string `json:"disk_type,omitempty"`
	SizeGB         int    `json:"size_gb"`
	IOPS           int    `json:"iops,omitempty"`
	ThroughputMbps int    `json:"throughput_mbps,omitempty"`
	Name           string `json:"name,omitempty"`
}

// CreateVMOptions holds cross-cloud parameters for provisioning a new VM.
type CreateVMOptions struct {
	Name                   string            `json:"name"`
	Hostname               string            `json:"hostname,omitempty"`
	ZoneID                 string            `json:"zone_id"`
	InstanceType           string            `json:"instance_type"`
	VCPU                   int               `json:"vcpu,omitempty"`
	MemoryMB               int               `json:"memory_mb,omitempty"`
	ImageID                string            `json:"image_id"`
	OSType                 string            `json:"os_type,omitempty"`
	VpcExternalID          string            `json:"vpc_external_id,omitempty"`
	SubnetExternalID       string            `json:"subnet_external_id"`
	SecurityGroupIDs       []string          `json:"security_group_ids,omitempty"`
	AllocatePublicIP       bool              `json:"allocate_public_ip,omitempty"`
	PublicIPBandwidthMbps  int               `json:"public_ip_bandwidth_mbps,omitempty"`
	SystemDisk             DiskSpec          `json:"system_disk"`
	DataDisks              []DiskSpec        `json:"data_disks,omitempty"`
	Account                string            `json:"account,omitempty"`
	Password               string            `json:"password,omitempty"`
	PublicKey              string            `json:"public_key,omitempty"`
	KeypairName            string            `json:"keypair_name,omitempty"`
	UserData               string            `json:"user_data,omitempty"`
	ProjectID              string            `json:"project_id,omitempty"`
	DedicatedResourceGroup bool              `json:"dedicated_resource_group,omitempty"`
	Description            string            `json:"description,omitempty"`
	Tags                   map[string]string `json:"tags,omitempty"`
}

// DeleteVMOptions controls whether associated resources (public IP, data disks,
// or Azure dedicated resource group) are deleted alongside the VM.
type DeleteVMOptions struct {
	DeletePublicIP      bool `json:"delete_public_ip"`
	DeleteDataDisks     bool `json:"delete_data_disks"`
	DeleteResourceGroup bool `json:"delete_resource_group"`
}

// StopVMOptions controls graceful vs forced VM shutdown and billing mode.
type StopVMOptions struct {
	Force        bool `json:"force"`
	StopCharging bool `json:"stop_charging"`
}

// ChangeVMConfigOptions specifies the target SKU or vCPU/RAM dimensions for resizing a VM.
type ChangeVMConfigOptions struct {
	InstanceType string `json:"instance_type"`
	VCPU         int    `json:"vcpu,omitempty"`
	MemoryMB     int    `json:"memory_mb,omitempty"`
}

// RebuildRootOptions holds parameters for reinstalling a VM's OS disk.
type RebuildRootOptions struct {
	ImageID     string `json:"image_id"`
	OSType      string `json:"os_type,omitempty"`
	Account     string `json:"account,omitempty"`
	Password    string `json:"password,omitempty"`
	PublicKey   string `json:"public_key,omitempty"`
	KeypairName string `json:"keypair_name,omitempty"`
	SysSizeGB   int    `json:"sys_size_gb,omitempty"`
	UserData    string `json:"user_data,omitempty"`
}

// DeployVMOptions holds parameters for online password reset or SSH key injection.
type DeployVMOptions struct {
	Username      string `json:"username,omitempty"`
	Password      string `json:"password,omitempty"`
	PublicKey     string `json:"public_key,omitempty"`
	KeypairName   string `json:"keypair_name,omitempty"`
	DeleteKeypair bool   `json:"delete_keypair,omitempty"`
	UserData      string `json:"user_data,omitempty"`
}

// SaveImageOptions holds parameters for capturing a custom image from a VM.
type SaveImageOptions struct {
	Name  string `json:"name"`
	Notes string `json:"notes,omitempty"`
}

// CreateDiskOptions holds parameters for creating an independent cloud disk.
type CreateDiskOptions struct {
	ZoneID         string            `json:"zone_id"`
	Name           string            `json:"name"`
	DiskType       string            `json:"disk_type,omitempty"`
	SizeGB         int               `json:"size_gb"`
	IOPS           int               `json:"iops,omitempty"`
	ThroughputMbps int               `json:"throughput_mbps,omitempty"`
	SnapshotID     string            `json:"snapshot_id,omitempty"`
	ImageID        string            `json:"image_id,omitempty"`
	ProjectID      string            `json:"project_id,omitempty"`
	Description    string            `json:"description,omitempty"`
	Tags           map[string]string `json:"tags,omitempty"`
}

// AllocateEIPOptions holds parameters for allocating a new elastic/static public IP.
type AllocateEIPOptions struct {
	Name          string            `json:"name,omitempty"`
	BandwidthMbps int               `json:"bandwidth_mbps,omitempty"`
	ChargeType    string            `json:"charge_type,omitempty"`
	ProjectID     string            `json:"project_id,omitempty"`
	Tags          map[string]string `json:"tags,omitempty"`
}

// CreateSnapshotOptions holds parameters for creating a disk snapshot.
type CreateSnapshotOptions struct {
	DiskExternalID string            `json:"disk_external_id"`
	Name           string            `json:"name"`
	Description    string            `json:"description,omitempty"`
	Tags           map[string]string `json:"tags,omitempty"`
}
