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
	"regexp"
	"strings"
)

// AWSImageFilter specifies official AMI owner IDs and name patterns used to
// resolve the latest official image in a target AWS region.
type AWSImageFilter struct {
	OwnerID      string `json:"owner_id"`
	ChinaOwnerID string `json:"china_owner_id,omitempty"`
	NamePattern  string `json:"name_pattern"`
}

// GCPImageSource specifies the public image project, family, and canonical path.
type GCPImageSource struct {
	Project   string `json:"project"`
	Family    string `json:"family"`
	ImagePath string `json:"image_path"`
}

// CuratedImageTemplate describes an official OS distribution entry in Cloudex's
// curated public image catalog.
type CuratedImageTemplate struct {
	Key               string          `json:"key"`
	DisplayName       string          `json:"display_name"`
	OSType            string          `json:"os_type"`
	OSDistribution    string          `json:"os_distribution"`
	OSVersion         string          `json:"os_version"`
	OSArch            string          `json:"os_arch"`
	Providers         []Provider      `json:"providers"`
	AWS               *AWSImageFilter `json:"aws,omitempty"`
	AzureURN          string          `json:"azure_urn,omitempty"`
	AzureFallbackURNs []string        `json:"azure_fallback_urns,omitempty"`
	GCP               *GCPImageSource `json:"gcp,omitempty"`
}

var (
	awsAMIIDRegex       = regexp.MustCompile(`^ami-[0-9a-f]{8,17}$`)
	azureURNSegment     = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	gcpImagePathRegex   = regexp.MustCompile(`^projects/[A-Za-z0-9._-]+/global/images/(?:family/)?[A-Za-z0-9._-]+$`)
	curatedImageCatalog = []CuratedImageTemplate{
		{
			Key:            "ubuntu-26.04-lts",
			DisplayName:    "Ubuntu 26.04 LTS",
			OSType:         "linux",
			OSDistribution: "Ubuntu",
			OSVersion:      "26.04 LTS",
			OSArch:         "x86_64",
			Providers:      []Provider{ProviderAWS, ProviderAzure, ProviderGoogle},
			AWS: &AWSImageFilter{
				OwnerID:      "099720109477",
				ChinaOwnerID: "837727238323",
				NamePattern:  "ubuntu/images/hvm-ssd-gp3/ubuntu-resolute-26.04-amd64-server-*",
			},
			AzureURN: "Canonical:ubuntu-26_04-lts:server:latest",
			GCP: &GCPImageSource{
				Project:   "ubuntu-os-cloud",
				Family:    "ubuntu-2604-lts-amd64",
				ImagePath: "projects/ubuntu-os-cloud/global/images/family/ubuntu-2604-lts-amd64",
			},
		},
		{
			Key:            "ubuntu-24.04-lts",
			DisplayName:    "Ubuntu 24.04 LTS",
			OSType:         "linux",
			OSDistribution: "Ubuntu",
			OSVersion:      "24.04 LTS",
			OSArch:         "x86_64",
			Providers:      []Provider{ProviderAWS, ProviderAzure, ProviderGoogle},
			AWS: &AWSImageFilter{
				OwnerID:      "099720109477",
				ChinaOwnerID: "837727238323",
				NamePattern:  "ubuntu/images/hvm-ssd-gp3/ubuntu-noble-24.04-amd64-server-*",
			},
			AzureURN: "Canonical:ubuntu-24_04-lts:server:latest",
			GCP: &GCPImageSource{
				Project:   "ubuntu-os-cloud",
				Family:    "ubuntu-2404-lts-amd64",
				ImagePath: "projects/ubuntu-os-cloud/global/images/family/ubuntu-2404-lts-amd64",
			},
		},
		{
			Key:            "ubuntu-22.04-lts",
			DisplayName:    "Ubuntu 22.04 LTS",
			OSType:         "linux",
			OSDistribution: "Ubuntu",
			OSVersion:      "22.04 LTS",
			OSArch:         "x86_64",
			Providers:      []Provider{ProviderAWS, ProviderAzure, ProviderGoogle},
			AWS: &AWSImageFilter{
				OwnerID:      "099720109477",
				ChinaOwnerID: "837727238323",
				NamePattern:  "ubuntu/images/hvm-ssd/ubuntu-jammy-22.04-amd64-server-*",
			},
			AzureURN: "Canonical:0001-com-ubuntu-server-jammy:22_04-lts-gen2:latest",
			GCP: &GCPImageSource{
				Project:   "ubuntu-os-cloud",
				Family:    "ubuntu-2204-lts",
				ImagePath: "projects/ubuntu-os-cloud/global/images/family/ubuntu-2204-lts",
			},
		},
		{
			Key:            "debian-13",
			DisplayName:    "Debian 13 (Trixie)",
			OSType:         "linux",
			OSDistribution: "Debian",
			OSVersion:      "13",
			OSArch:         "x86_64",
			Providers:      []Provider{ProviderAWS, ProviderAzure, ProviderGoogle},
			AWS: &AWSImageFilter{
				OwnerID:     "136693071363",
				NamePattern: "debian-13-amd64-*",
			},
			AzureURN: "Debian:debian-13:13-gen2:latest",
			GCP: &GCPImageSource{
				Project:   "debian-cloud",
				Family:    "debian-13",
				ImagePath: "projects/debian-cloud/global/images/family/debian-13",
			},
		},
		{
			Key:            "debian-12",
			DisplayName:    "Debian 12 (Bookworm)",
			OSType:         "linux",
			OSDistribution: "Debian",
			OSVersion:      "12",
			OSArch:         "x86_64",
			Providers:      []Provider{ProviderAWS, ProviderAzure, ProviderGoogle},
			AWS: &AWSImageFilter{
				OwnerID:     "136693071363",
				NamePattern: "debian-12-amd64-*",
			},
			AzureURN: "Debian:debian-12:12-gen2:latest",
			GCP: &GCPImageSource{
				Project:   "debian-cloud",
				Family:    "debian-12",
				ImagePath: "projects/debian-cloud/global/images/family/debian-12",
			},
		},
		{
			Key:            "rocky-10",
			DisplayName:    "Rocky Linux 10",
			OSType:         "linux",
			OSDistribution: "Rocky Linux",
			OSVersion:      "10",
			OSArch:         "x86_64",
			Providers:      []Provider{ProviderAWS, ProviderAzure, ProviderGoogle},
			AWS: &AWSImageFilter{
				OwnerID:     "792107900819",
				NamePattern: "Rocky-10-EC2-Base-10.*-x86_64*",
			},
			AzureURN: "resf:rockylinux-x86_64:10-base:latest",
			GCP: &GCPImageSource{
				Project:   "rocky-linux-cloud",
				Family:    "rocky-linux-10",
				ImagePath: "projects/rocky-linux-cloud/global/images/family/rocky-linux-10",
			},
		},
		{
			Key:            "rocky-9",
			DisplayName:    "Rocky Linux 9",
			OSType:         "linux",
			OSDistribution: "Rocky Linux",
			OSVersion:      "9",
			OSArch:         "x86_64",
			Providers:      []Provider{ProviderAWS, ProviderAzure, ProviderGoogle},
			AWS: &AWSImageFilter{
				OwnerID:     "792107900819",
				NamePattern: "Rocky-9-EC2-Base-9.*-x86_64*",
			},
			AzureURN: "resf:rockylinux-x86_64:9-base:latest",
			GCP: &GCPImageSource{
				Project:   "rocky-linux-cloud",
				Family:    "rocky-linux-9",
				ImagePath: "projects/rocky-linux-cloud/global/images/family/rocky-linux-9",
			},
		},
		{
			Key:            "almalinux-10",
			DisplayName:    "AlmaLinux 10",
			OSType:         "linux",
			OSDistribution: "AlmaLinux",
			OSVersion:      "10",
			OSArch:         "x86_64",
			Providers:      []Provider{ProviderAWS, ProviderAzure, ProviderGoogle},
			AWS: &AWSImageFilter{
				OwnerID:     "764336703387",
				NamePattern: "AlmaLinux OS 10*x86_64*",
			},
			AzureURN: "almalinux:almalinux-x86_64:10-gen2:latest",
			GCP: &GCPImageSource{
				Project:   "almalinux-cloud",
				Family:    "almalinux-10",
				ImagePath: "projects/almalinux-cloud/global/images/family/almalinux-10",
			},
		},
		{
			Key:            "almalinux-9",
			DisplayName:    "AlmaLinux 9",
			OSType:         "linux",
			OSDistribution: "AlmaLinux",
			OSVersion:      "9",
			OSArch:         "x86_64",
			Providers:      []Provider{ProviderAWS, ProviderAzure, ProviderGoogle},
			AWS: &AWSImageFilter{
				OwnerID:     "764336703387",
				NamePattern: "AlmaLinux OS 9*x86_64*",
			},
			AzureURN: "almalinux:almalinux-x86_64:9-gen2:latest",
			GCP: &GCPImageSource{
				Project:   "almalinux-cloud",
				Family:    "almalinux-9",
				ImagePath: "projects/almalinux-cloud/global/images/family/almalinux-9",
			},
		},
		{
			Key:            "amazon-linux-2023",
			DisplayName:    "Amazon Linux 2023",
			OSType:         "linux",
			OSDistribution: "Amazon Linux",
			OSVersion:      "2023",
			OSArch:         "x86_64",
			Providers:      []Provider{ProviderAWS},
			AWS: &AWSImageFilter{
				OwnerID:      "137112412989",
				ChinaOwnerID: "141808717104",
				NamePattern:  "al2023-ami-2023.*-kernel-*-x86_64",
			},
		},
		{
			Key:            "windows-server-2025",
			DisplayName:    "Windows Server 2025",
			OSType:         "windows",
			OSDistribution: "Windows Server",
			OSVersion:      "2025",
			OSArch:         "x86_64",
			Providers:      []Provider{ProviderAWS, ProviderAzure, ProviderGoogle},
			AWS: &AWSImageFilter{
				OwnerID:      "801119661308",
				ChinaOwnerID: "268252412894",
				NamePattern:  "Windows_Server-2025-English-Full-Base-*",
			},
			AzureURN: "MicrosoftWindowsServer:WindowsServer:2025-datacenter-g2:latest",
			GCP: &GCPImageSource{
				Project:   "windows-cloud",
				Family:    "windows-2025",
				ImagePath: "projects/windows-cloud/global/images/family/windows-2025",
			},
		},
		{
			Key:            "windows-server-2022",
			DisplayName:    "Windows Server 2022",
			OSType:         "windows",
			OSDistribution: "Windows Server",
			OSVersion:      "2022",
			OSArch:         "x86_64",
			Providers:      []Provider{ProviderAWS, ProviderAzure, ProviderGoogle},
			AWS: &AWSImageFilter{
				OwnerID:      "801119661308",
				ChinaOwnerID: "268252412894",
				NamePattern:  "Windows_Server-2022-English-Full-Base-*",
			},
			AzureURN: "MicrosoftWindowsServer:WindowsServer:2022-datacenter-g2:latest",
			GCP: &GCPImageSource{
				Project:   "windows-cloud",
				Family:    "windows-2022",
				ImagePath: "projects/windows-cloud/global/images/family/windows-2022",
			},
		},
	}
)

func cloneTemplate(src CuratedImageTemplate) CuratedImageTemplate {
	out := src
	out.Providers = append([]Provider(nil), src.Providers...)
	if len(src.AzureFallbackURNs) > 0 {
		out.AzureFallbackURNs = append([]string(nil), src.AzureFallbackURNs...)
	}
	if src.AWS != nil {
		awsCopy := *src.AWS
		out.AWS = &awsCopy
	}
	if src.GCP != nil {
		gcpCopy := *src.GCP
		out.GCP = &gcpCopy
	}
	return out
}

// AllCuratedImageTemplates returns defensive copies of all curated official image templates.
func AllCuratedImageTemplates() []CuratedImageTemplate {
	out := make([]CuratedImageTemplate, 0, len(curatedImageCatalog))
	for _, tpl := range curatedImageCatalog {
		out = append(out, cloneTemplate(tpl))
	}
	return out
}

// CuratedCatalogForProvider returns curated official image templates available for p.
func CuratedCatalogForProvider(p Provider) []CuratedImageTemplate {
	var out []CuratedImageTemplate
	for _, tpl := range curatedImageCatalog {
		for _, supported := range tpl.Providers {
			if supported == p {
				out = append(out, cloneTemplate(tpl))
				break
			}
		}
	}
	return out
}

// FindCuratedTemplate looks up a curated catalog entry by its canonical key.
func FindCuratedTemplate(key string) (CuratedImageTemplate, bool) {
	for _, tpl := range curatedImageCatalog {
		if tpl.Key == key {
			return cloneTemplate(tpl), true
		}
	}
	return CuratedImageTemplate{}, false
}

// ValidateManualImageID validates manually entered public image identifiers per provider:
//   - AWS: AMI ID (`ami-...`)
//   - Azure: Marketplace URN (`Publisher:Offer:Sku:Version`)
//   - GCP: Image path (`projects/.../global/images/...` or `projects/.../global/images/family/...`)
func ValidateManualImageID(p Provider, imageID string) error {
	trimmed := strings.TrimSpace(imageID)
	if trimmed == "" {
		return errors.New("image_id is required")
	}
	if trimmed != imageID {
		return errors.New("image_id must not have leading or trailing whitespace")
	}

	switch p {
	case ProviderAWS:
		if !awsAMIIDRegex.MatchString(imageID) {
			return fmt.Errorf("invalid AWS AMI ID %q: expected format ami-<hex>", imageID)
		}
		return nil
	case ProviderAzure:
		parts := strings.Split(imageID, ":")
		if len(parts) != 4 {
			return fmt.Errorf("invalid Azure image URN %q: expected Publisher:Offer:Sku:Version", imageID)
		}
		for _, part := range parts {
			if !azureURNSegment.MatchString(part) {
				return fmt.Errorf("invalid Azure image URN %q: empty or illegal characters in segment", imageID)
			}
		}
		return nil
	case ProviderGoogle:
		if !gcpImagePathRegex.MatchString(imageID) {
			return fmt.Errorf("invalid GCP image path %q: expected projects/<project>/global/images/<image>", imageID)
		}
		return nil
	default:
		return fmt.Errorf("unsupported cloud provider %q", p)
	}
}

// AzureURNToCloudmuxID validates an Azure URN (Publisher:Offer:Sku:Version) and
// converts it to cloudmux's slash-delimited offered image ID format.
func AzureURNToCloudmuxID(urn string) (string, error) {
	if err := ValidateManualImageID(ProviderAzure, urn); err != nil {
		return "", err
	}
	return strings.ReplaceAll(urn, ":", "/"), nil
}

// ResolveCuratedAzureOSName maps a known Azure marketplace offer/sku pair to
// Cloudex's canonical curated OS DisplayName (e.g. "Ubuntu 26.04 LTS", "Debian 13 (Trixie)").
// Returns "" when no curated image matches.
func ResolveCuratedAzureOSName(offer, sku string) string {
	offerNorm := strings.ToLower(strings.TrimSpace(offer))
	skuNorm := strings.ToLower(strings.TrimSpace(sku))
	if offerNorm == "" {
		return ""
	}

	var uniqueOfferMatch string
	offerMatchCount := 0

	for _, tpl := range curatedImageCatalog {
		urns := make([]string, 0, 1+len(tpl.AzureFallbackURNs))
		if tpl.AzureURN != "" {
			urns = append(urns, tpl.AzureURN)
		}
		urns = append(urns, tpl.AzureFallbackURNs...)

		matchedOfferForTpl := false
		for _, urn := range urns {
			parts := strings.Split(urn, ":")
			if len(parts) < 3 {
				continue
			}
			urnOffer := strings.ToLower(strings.TrimSpace(parts[1]))
			urnSku := strings.ToLower(strings.TrimSpace(parts[2]))
			if urnOffer != offerNorm {
				continue
			}
			matchedOfferForTpl = true
			if skuNorm != "" && (urnSku == skuNorm || strings.HasPrefix(skuNorm, strings.Split(urnSku, "-")[0]+"-")) {
				return tpl.DisplayName
			}
		}
		if matchedOfferForTpl {
			uniqueOfferMatch = tpl.DisplayName
			offerMatchCount++
		}
	}

	if offerMatchCount == 1 {
		return uniqueOfferMatch
	}
	return ""
}
