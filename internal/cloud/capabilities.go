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
	"errors"
	"fmt"
	"strings"
)

// ErrCapabilityNotSupported indicates an operation is unsupported by the target
// cloud provider according to Cloudex's cross-cloud capability matrix.
var ErrCapabilityNotSupported = errors.New("cloud capability not supported")

// CapabilityError provides provider, capability name, and user-facing reason
// while wrapping ErrCapabilityNotSupported for errors.Is checks.
type CapabilityError struct {
	Provider   Provider
	Capability string
	Reason     string
}

// Error returns a descriptive message including the provider, capability, and reason.
func (e *CapabilityError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("provider %s does not support %s: %s", e.Provider, e.Capability, e.Reason)
	}
	return fmt.Sprintf("provider %s does not support %s", e.Provider, e.Capability)
}

// Unwrap allows errors.Is(err, ErrCapabilityNotSupported) to match.
func (e *CapabilityError) Unwrap() error {
	return ErrCapabilityNotSupported
}

// NewCapabilityNotSupportedError builds a structured CapabilityError wrapping
// ErrCapabilityNotSupported with the matrix reason for the given provider/capability.
func NewCapabilityNotSupportedError(p Provider, capName string) error {
	_, reason := CheckCapability(p, capName)
	return &CapabilityError{
		Provider:   p,
		Capability: capName,
		Reason:     reason,
	}
}

// Capability represents whether a feature is supported by a cloud provider and
// the user-facing explanation when disabled.
type Capability struct {
	Supported bool   `json:"supported"`
	Reason    string `json:"reason,omitempty"`
}

// ProviderCapabilities defines the full Spec 5.4 cross-cloud capability set for a provider.
type ProviderCapabilities struct {
	Sync           Capability `json:"sync"`
	CreateVM       Capability `json:"create_vm"`
	StartStop      Capability `json:"start_stop"`
	ChangeConfig   Capability `json:"change_config"`
	RebuildRoot    Capability `json:"rebuild_root"`
	DeployVM       Capability `json:"deploy_vm"`
	UpdateVMName   Capability `json:"update_vm_name"`
	SetTags        Capability `json:"set_tags"`
	SaveImage      Capability `json:"save_image"`
	DeleteVM       Capability `json:"delete_vm"`
	Disks          Capability `json:"disks"`
	SecurityGroups Capability `json:"security_groups"`
	EIP            Capability `json:"eip"`
	Snapshots      Capability `json:"snapshots"`
	VNC            Capability `json:"vnc"`
	Metrics        Capability `json:"metrics"`
}

const vncDisabledReason = "原生 VNC 控制台已禁用，统一由内置 Web SSH 替代"

func baseSupportedCapabilities() ProviderCapabilities {
	supported := Capability{Supported: true}
	return ProviderCapabilities{
		Sync:           supported,
		CreateVM:       supported,
		StartStop:      supported,
		ChangeConfig:   supported,
		RebuildRoot:    supported,
		DeployVM:       supported,
		UpdateVMName:   supported,
		SetTags:        supported,
		SaveImage:      supported,
		DeleteVM:       supported,
		Disks:          supported,
		SecurityGroups: supported,
		EIP:            supported,
		Snapshots:      supported,
		VNC:            Capability{Supported: false, Reason: vncDisabledReason},
		Metrics:        supported,
	}
}

func buildCapabilityMatrix() map[Provider]ProviderCapabilities {
	awsCaps := baseSupportedCapabilities()
	awsCaps.DeployVM = Capability{
		Supported: false,
		Reason:    "AWS EC2 不支持在运行期通过云接口在线修改密码或注入公钥，请使用重装系统或 Web SSH",
	}

	azureCaps := baseSupportedCapabilities()
	azureCaps.UpdateVMName = Capability{
		Supported: false,
		Reason:    "Azure 虚拟机创建后不支持通过云接口修改云端实例名称",
	}

	gcpCaps := baseSupportedCapabilities()
	gcpCaps.UpdateVMName = Capability{
		Supported: false,
		Reason:    "GCP 虚拟机创建后不支持通过云接口修改云端实例名称",
	}

	return map[Provider]ProviderCapabilities{
		ProviderAWS:    awsCaps,
		ProviderAzure:  azureCaps,
		ProviderGoogle: gcpCaps,
	}
}

// CapabilityMatrix returns a copy of the Spec 5.4 capability matrix keyed by provider.
func CapabilityMatrix() map[Provider]ProviderCapabilities {
	return buildCapabilityMatrix()
}

// CheckCapability looks up whether p supports capName (accepting both PascalCase
// and snake_case capability names) and returns any user-facing restriction reason.
func CheckCapability(p Provider, capName string) (supported bool, reason string) {
	caps, ok := buildCapabilityMatrix()[p]
	if !ok {
		return false, fmt.Sprintf("不支持的云厂商: %s", p)
	}

	item, found := lookupCapabilityField(caps, capName)
	if !found {
		return false, fmt.Sprintf("未知能力项: %s", capName)
	}
	return item.Supported, item.Reason
}

func normalizeCapabilityKey(name string) string {
	s := strings.TrimSpace(strings.ToLower(name))
	s = strings.ReplaceAll(s, "_", "")
	s = strings.ReplaceAll(s, "-", "")
	return s
}

func lookupCapabilityField(caps ProviderCapabilities, capName string) (Capability, bool) {
	switch normalizeCapabilityKey(capName) {
	case "sync", "listvms":
		return caps.Sync, true
	case "createvm":
		return caps.CreateVM, true
	case "startstop", "startvm", "stopvm", "rebootvm":
		return caps.StartStop, true
	case "changeconfig":
		return caps.ChangeConfig, true
	case "rebuildroot":
		return caps.RebuildRoot, true
	case "deployvm":
		return caps.DeployVM, true
	case "updatevmname", "updatevm":
		return caps.UpdateVMName, true
	case "settags", "setvmtags":
		return caps.SetTags, true
	case "saveimage":
		return caps.SaveImage, true
	case "deletevm":
		return caps.DeleteVM, true
	case "disks", "disk":
		return caps.Disks, true
	case "securitygroups", "secgroups":
		return caps.SecurityGroups, true
	case "eip", "eips":
		return caps.EIP, true
	case "snapshots", "snapshot":
		return caps.Snapshots, true
	case "vnc", "getvncinfo":
		return caps.VNC, true
	case "metrics", "getmetrics":
		return caps.Metrics, true
	default:
		return Capability{}, false
	}
}
