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
	"net/http"
	"net/url"
	"strings"

	"yunion.io/x/cloudmux/pkg/cloudprovider"
	_ "yunion.io/x/cloudmux/pkg/multicloud/aws/provider"
	_ "yunion.io/x/cloudmux/pkg/multicloud/azure/provider"
	_ "yunion.io/x/cloudmux/pkg/multicloud/google/provider"
	"yunion.io/x/jsonutils"
)

// BuildProviderConfig translates a decrypted AccountSpec into a cloudmux
// ProviderConfig with selective vendor mapping, extra options, and ProxyFunc.
func BuildProviderConfig(spec AccountSpec) (cloudprovider.ProviderConfig, error) {
	vendor, err := spec.Provider.CloudmuxVendor()
	if err != nil {
		return cloudprovider.ProviderConfig{}, err
	}

	proxyFunc, err := parseProxyFunc(spec.ProxyURL)
	if err != nil {
		return cloudprovider.ProviderConfig{}, err
	}

	cfg := cloudprovider.ProviderConfig{
		Id:        strings.TrimSpace(spec.ID),
		Name:      strings.TrimSpace(spec.Name),
		Vendor:    vendor,
		ProxyFunc: proxyFunc,
	}

	switch spec.Provider {
	case ProviderAWS:
		if err := populateAWSProviderConfig(&cfg, spec); err != nil {
			return cloudprovider.ProviderConfig{}, err
		}
	case ProviderAzure:
		if err := populateAzureProviderConfig(&cfg, spec); err != nil {
			return cloudprovider.ProviderConfig{}, err
		}
	case ProviderGoogle:
		if err := populateGoogleProviderConfig(&cfg, spec); err != nil {
			return cloudprovider.ProviderConfig{}, err
		}
	default:
		return cloudprovider.ProviderConfig{}, fmt.Errorf("unsupported cloud provider %q", spec.Provider)
	}

	return cfg, nil
}

func populateAWSProviderConfig(cfg *cloudprovider.ProviderConfig, spec AccountSpec) error {
	accessKeyID := strings.TrimSpace(spec.AccessKeyID)
	secretAccessKey := strings.TrimSpace(spec.SecretAccessKey)
	if accessKeyID == "" {
		return errors.New("aws access_key_id is required")
	}
	if secretAccessKey == "" {
		return errors.New("aws secret_access_key is required")
	}

	cloudEnv := strings.TrimSpace(spec.CloudEnv)
	if cloudEnv == "" {
		cloudEnv = AWSEnvInternational
	}
	switch cloudEnv {
	case AWSEnvInternational, AWSEnvChina:
	default:
		return fmt.Errorf("invalid aws cloud_env %q: must be %q or %q", cloudEnv, AWSEnvInternational, AWSEnvChina)
	}

	account := accessKeyID
	if awsAccountID := strings.TrimSpace(spec.AccountID); awsAccountID != "" {
		account = accessKeyID + "/" + awsAccountID
	}

	cfg.URL = cloudEnv
	cfg.Account = account
	cfg.Secret = secretAccessKey

	if assumeRole := strings.TrimSpace(spec.AssumeRoleName); assumeRole != "" {
		dict := jsonutils.NewDict()
		dict.Set("aws_assume_role_name", jsonutils.NewString(assumeRole))
		cfg.Options = dict
	}
	return nil
}

func populateAzureProviderConfig(cfg *cloudprovider.ProviderConfig, spec AccountSpec) error {
	tenantID := strings.TrimSpace(spec.TenantID)
	subscriptionID := strings.TrimSpace(spec.SubscriptionID)
	clientID := strings.TrimSpace(spec.ClientID)
	clientSecret := strings.TrimSpace(spec.ClientSecret)

	if tenantID == "" {
		return errors.New("azure tenant_id is required")
	}
	if subscriptionID == "" {
		return errors.New("azure subscription_id is required")
	}
	if clientID == "" {
		return errors.New("azure client_id is required")
	}
	if clientSecret == "" {
		return errors.New("azure client_secret is required")
	}

	cloudEnv := strings.TrimSpace(spec.CloudEnv)
	if cloudEnv == "" {
		cloudEnv = AzureEnvPublic
	}
	switch cloudEnv {
	case AzureEnvPublic, AzureEnvChina, AzureEnvUSGovernment:
	default:
		return fmt.Errorf("invalid azure cloud_env %q: must be %q, %q, or %q",
			cloudEnv, AzureEnvPublic, AzureEnvChina, AzureEnvUSGovernment)
	}

	cfg.URL = cloudEnv
	cfg.Account = tenantID + "/" + subscriptionID
	cfg.Secret = clientID + "/" + clientSecret
	return nil
}

func populateGoogleProviderConfig(cfg *cloudprovider.ProviderConfig, spec AccountSpec) error {
	projectID := strings.TrimSpace(spec.ProjectID)
	clientEmail := strings.TrimSpace(spec.ClientEmail)
	privateKeyID := strings.TrimSpace(spec.PrivateKeyID)
	privateKey := strings.TrimSpace(spec.PrivateKey)

	if projectID == "" {
		return errors.New("gcp project_id is required")
	}
	if clientEmail == "" {
		return errors.New("gcp client_email is required")
	}
	if privateKeyID == "" {
		return errors.New("gcp private_key_id is required")
	}
	if privateKey == "" {
		return errors.New("gcp private_key is required")
	}

	cfg.URL = strings.TrimSpace(spec.CloudEnv)
	cfg.Account = projectID + "/" + clientEmail
	cfg.Secret = privateKeyID + "/" + spec.PrivateKey
	return nil
}

func parseProxyFunc(rawProxyURL string) (func(*http.Request) (*url.URL, error), error) {
	trimmed := strings.TrimSpace(rawProxyURL)
	if trimmed == "" {
		return nil, nil
	}

	parsed, err := url.Parse(trimmed)
	if err != nil {
		return nil, errors.New("invalid proxy_url")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, fmt.Errorf("invalid proxy_url scheme %q: must be http, https, socks5, or socks5h", parsed.Scheme)
	}
	if parsed.Host == "" {
		return nil, errors.New("invalid proxy_url: host is required")
	}

	return http.ProxyURL(parsed), nil
}
