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

import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  ArrowUpDown,
  Check,
  Info,
  Layers,
  Plus,
  RefreshCw,
  RotateCcw,
  Search,
  Server,
  Shield,
  Trash2,
} from 'lucide-react';
import { useEffect, useId, useMemo, useRef, useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { ProviderMark } from '../components/cloud/ProviderMark';
import { useOperationCenter } from '../components/layout/OperationTrackerBar';
import { PageBody, TopBar } from '../components/layout/TopBar';
import { Button } from '../components/ui/Button';
import { EmptyState } from '../components/ui/EmptyState';
import { Input } from '../components/ui/Input';
import { PasswordRuleList } from '../components/ui/PasswordRuleList';
import { SegmentedControl } from '../components/ui/SegmentedControl';
import { Select } from '../components/ui/Select';
import { TableSkeleton } from '../components/ui/Skeleton';
import type {
  CloudImageItem,
  CloudSkuItem,
  SSHCredentialOption,
  VMOperationAccepted,
  VMSecurityGroup,
} from '../components/vm/VmActionModals';
import { ApiError, apiFetch } from '../lib/api';
import { useAuth } from '../lib/auth';
import type { CloudProvider } from '../lib/capabilities';
import {
  extractAzureResourceGroup,
  formatMemoryGiB,
  formatOsType,
  formatRegionZone,
  formatResourceId,
} from '../lib/format';
import { validateVmPassword } from '../lib/password';
import {
  estimateVmCost,
  formatUsdHourly,
  formatUsdMonthly,
  HOURS_PER_MONTH,
  resolveComputeHourlyUsd,
  type RegionPricing,
} from '../lib/pricing';

interface AccountSummary {
  id: string;
  name: string;
  provider: CloudProvider;
  cloud_env: string;
  group_name: string;
  health_status: string;
}

interface AccountRegion {
  id: string;
  account_id: string;
  region_id: string;
  region_name: string;
  enabled: boolean;
  vm_count: number;
}

interface SubnetItem {
  id: string;
  external_id: string;
  vpc_external_id: string;
  zone_id: string;
  name: string;
  cidr_block: string;
  available_ip_count: number;
  is_default: boolean;
}

interface VPCItem {
  id: string;
  external_id: string;
  region_id: string;
  zone_id: string;
  name: string;
  cidr_block: string;
  is_default: boolean;
  metadata?: Record<string, unknown>;
  subnets: SubnetItem[];
}

interface DataDiskDraft {
  id: number;
  disk_type: string;
  size_gb: number;
  size_input: string;
  name: string;
}

interface TagDraft {
  id: number;
  key: string;
  value: string;
}

type WizardStep = 1 | 2 | 3 | 4 | 5;
type ImageSourceTab = 'public' | 'custom' | 'manual';
type AuthModeTab = 'credential' | 'public_key' | 'password';
type CpuFilter = 'all' | '1' | '2' | '4' | '8plus';
type AzureRgMode = 'dedicated' | 'existing';

const WIZARD_STEPS: Array<{ id: WizardStep; label: string }> = [
  { id: 1, label: '账号与区域' },
  { id: 2, label: '网络与安全' },
  { id: 3, label: '镜像与机型' },
  { id: 4, label: '存储磁盘' },
  { id: 5, label: '登录与标签' },
];

const SKU_PAGE_SIZE = 7;

export interface DiskTypeOption {
  value: string;
  label: string;
}

export function defaultDiskTypeForProvider(provider?: CloudProvider): string {
  switch (provider) {
    case 'azure':
      return 'StandardSSD_LRS';
    case 'google':
      return 'pd-balanced';
    case 'aws':
    default:
      return 'gp3';
  }
}

export function systemDiskOptionsForProvider(provider?: CloudProvider): DiskTypeOption[] {
  switch (provider) {
    case 'azure':
      return [
        { value: 'StandardSSD_LRS', label: 'StandardSSD_LRS · 标准 SSD（推荐）' },
        { value: 'Premium_LRS', label: 'Premium_LRS · 高级 SSD' },
        { value: 'Standard_LRS', label: 'Standard_LRS · 标准 HDD' },
      ];
    case 'google':
      return [
        { value: 'pd-balanced', label: 'pd-balanced · 平衡 SSD（推荐）' },
        { value: 'pd-ssd', label: 'pd-ssd · 高性能 SSD' },
        { value: 'pd-standard', label: 'pd-standard · 标准 HDD' },
        { value: 'hyperdisk-balanced', label: 'hyperdisk-balanced · Hyperdisk 平衡（C3/N4 机型）' },
      ];
    case 'aws':
    default:
      return [
        { value: 'gp3', label: 'gp3 · 通用 SSD（推荐）' },
        { value: 'gp2', label: 'gp2 · 通用 SSD（旧代）' },
        { value: 'io2', label: 'io2 · 预配置 IOPS SSD' },
      ];
  }
}

export function dataDiskOptionsForProvider(provider?: CloudProvider): DiskTypeOption[] {
  const base = systemDiskOptionsForProvider(provider);
  if (!provider || provider === 'aws') {
    return [...base, { value: 'st1', label: 'st1 · 吞吐优化 HDD（≥125 GiB）' }];
  }
  return base;
}

function isWindowsOs(osType?: string): boolean {
  return Boolean(osType && osType.trim().toLowerCase().includes('windows'));
}

function baseSystemDiskSizeGb(provider?: CloudProvider, osType?: string): number {
  const win = isWindowsOs(osType);
  switch (provider) {
    case 'azure':
      return win ? 128 : 30;
    case 'google':
      return win ? 50 : 20;
    case 'aws':
    default:
      return win ? 30 : 20;
  }
}

export function minSystemDiskSizeGb(
  provider?: CloudProvider,
  osType?: string,
  imageMinSizeGb = 0,
): number {
  const base = baseSystemDiskSizeGb(provider, osType);
  const imgFloor =
    Number.isFinite(imageMinSizeGb) && imageMinSizeGb > 0 ? Math.ceil(imageMinSizeGb) : 0;
  return Math.max(base, imgFloor);
}

export function defaultSystemDiskSizeGb(
  provider?: CloudProvider,
  osType?: string,
  imageMinSizeGb = 0,
): number {
  return minSystemDiskSizeGb(provider, osType, imageMinSizeGb);
}

export function defaultDataDiskSizeGb(provider?: CloudProvider): number {
  return provider === 'azure' ? 64 : 100;
}

export function minDataDiskSizeGb(diskType?: string): number {
  return diskType === 'st1' ? 125 : 10;
}

function normalizeDataDiskPayload(
  disk: DataDiskDraft,
  provider?: CloudProvider,
): { disk_type: string; size_gb: number; name?: string } {
  const diskType = disk.disk_type || defaultDiskTypeForProvider(provider);
  const parsedDataSize = Number.parseInt(disk.size_input, 10);
  const fallbackDataSize = defaultDataDiskSizeGb(provider);
  const rawSize =
    Number.isFinite(parsedDataSize) && parsedDataSize > 0
      ? parsedDataSize
      : Number.isFinite(disk.size_gb) && disk.size_gb > 0
        ? disk.size_gb
        : fallbackDataSize;
  return {
    disk_type: diskType,
    size_gb: Math.max(minDataDiskSizeGb(diskType), rawSize),
    ...(disk.name.trim() ? { name: disk.name.trim() } : {}),
  };
}

export function supportsCustomDiskIops(provider?: CloudProvider, diskType?: string): boolean {
  return provider === 'aws' && (diskType === 'gp3' || diskType === 'io2');
}

function cloudEnvLabel(env?: string): string {
  if (!env) return '国际区';
  if (env.toLowerCase().includes('china')) return '中国区';
  if (env.toLowerCase().includes('usgov')) return '美国政府云';
  return '国际区';
}

function extractItemResourceGroup(item: {
  external_id?: string;
  metadata?: Record<string, unknown>;
}): string {
  const metaRg =
    typeof item.metadata?.resource_group === 'string' ? item.metadata.resource_group.trim() : '';
  if (metaRg) return metaRg;
  return extractAzureResourceGroup(item.external_id);
}

function buildDedicatedAzureRgPreview(vmName: string): string {
  const trimmed = vmName.trim();
  if (!trimmed) return '';
  let seg = '';
  let prevDash = false;
  for (const ch of trimmed) {
    if (/[A-Za-z0-9_.\-()]/.test(ch)) {
      if (ch === '-') {
        if (prevDash || seg.length === 0) continue;
        prevDash = true;
      } else {
        prevDash = false;
      }
      seg += ch;
    } else if (!prevDash && seg.length > 0) {
      seg += '-';
      prevDash = true;
    }
  }
  seg = seg.replace(/^[-.]+|[-.]+$/g, '');
  if (!seg) return 'rg-vm';
  let full = `rg-${seg}`;
  if (full.length > 90) full = full.slice(0, 90);
  full = full.replace(/\.+$/, '');
  if (!full || full === 'rg-' || full === 'rg') return 'rg-vm';
  return full;
}

/**
 * Screen 04: 5-Step Cross-Cloud VM Provisioning Wizard with Live Sticky Config Summary (Doop KdEWxjk29m).
 */
export function CreateVmWizardPage() {
  const { isLoading: authLoading, hasRole } = useAuth();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const { notify } = useOperationCenter();
  const canWrite = hasRole('admin', 'operator');

  const [step, setStep] = useState<WizardStep>(1);
  const stepHeadingRef = useRef<HTMLHeadingElement | null>(null);
  const prevStepRef = useRef<WizardStep>(step);
  const passwordInputId = useId();
  const confirmPasswordInputId = useId();
  const confirmMismatchId = useId();
  const systemDiskTypeSelectId = useId();
  const systemDiskSizeInputId = useId();
  const systemDiskSizeHintId = useId();
  const systemDiskIopsInputId = useId();
  const submittingRef = useRef(false);

  useEffect(() => {
    if (prevStepRef.current !== step) {
      prevStepRef.current = step;
      stepHeadingRef.current?.focus();
    }
  }, [step]);

  // Step 1: Account, Region, Zone / Resource Group
  const [accountId, setAccountId] = useState('');
  const [regionId, setRegionId] = useState('');
  const [zoneId, setZoneId] = useState('');
  const [customZone, setCustomZone] = useState('');
  const [azureRgMode, setAzureRgMode] = useState<AzureRgMode>('dedicated');
  const [dedicatedAzureRgName, setDedicatedAzureRgName] = useState('');
  const [azureResourceGroup, setAzureResourceGroup] = useState('');
  const [customAzureRg, setCustomAzureRg] = useState('');

  // Step 2: Network & Security
  const [vpcExternalId, setVpcExternalId] = useState('');
  const [subnetExternalId, setSubnetExternalId] = useState('');
  const [securityGroupIds, setSecurityGroupIds] = useState<string[]>([]);
  const [allocatePublicIp, setAllocatePublicIp] = useState(true);

  // Step 3: Image & SKU
  const [imageSource, setImageSource] = useState<ImageSourceTab>('public');
  const [publicImageId, setPublicImageId] = useState('');
  const [publicImageLabel, setPublicImageLabel] = useState('');
  const [customImageId, setCustomImageId] = useState('');
  const [customImageLabel, setCustomImageLabel] = useState('');
  const [manualImageId, setManualImageId] = useState('');
  const [osType, setOsType] = useState('linux');
  const [imageRefreshTick, setImageRefreshTick] = useState(0);

  const imageId =
    imageSource === 'public'
      ? publicImageId
      : imageSource === 'custom'
        ? customImageId
        : manualImageId;
  const imageLabel =
    imageSource === 'public'
      ? publicImageLabel
      : imageSource === 'custom'
        ? customImageLabel
        : manualImageId;

  const [cpuFilter, setCpuFilter] = useState<CpuFilter>('all');
  const [skuSearch, setSkuSearch] = useState('');
  const [skuSortMode, setSkuSortMode] = useState<'default' | 'price_asc'>('default');
  const [skuPage, setSkuPage] = useState(1);
  const [skuRefreshTick, setSkuRefreshTick] = useState(0);
  const [selectedSkuName, setSelectedSkuName] = useState('');
  const [manualSkuMode, setManualSkuMode] = useState(false);
  const [manualSkuName, setManualSkuName] = useState('');
  const [manualVcpu, setManualVcpu] = useState('2');
  const [manualMemoryMb, setManualMemoryMb] = useState('4096');
  const chosenSku = manualSkuMode ? manualSkuName.trim() : selectedSkuName.trim();

  // Step 4: Storage Disks
  const [systemDiskType, setSystemDiskType] = useState('gp3');
  const [systemDiskSizeGb, setSystemDiskSizeGb] = useState(20);
  const [systemDiskSizeDraft, setSystemDiskSizeDraft] = useState('20');
  const [, setSystemDiskSizeTouched] = useState(false);
  const [systemDiskSizeClampedFrom, setSystemDiskSizeClampedFrom] = useState<number | null>(null);
  const [systemDiskIops, setSystemDiskIops] = useState('');
  const [dataDisks, setDataDisks] = useState<DataDiskDraft[]>([]);
  const [nextDiskDraftId, setNextDiskDraftId] = useState(1);

  const systemDiskSizeGbRef = useRef(20);
  const systemDiskSizeTouchedRef = useRef(false);

  // Step 5: Login, Name & Tags
  const [instanceName, setInstanceName] = useState('');
  const [hostname, setHostname] = useState('');
  const [description, setDescription] = useState('');
  const [authMode, setAuthMode] = useState<AuthModeTab>('credential');
  const [sshCredentialId, setSshCredentialId] = useState('');
  const [loginUsername, setLoginUsername] = useState('');
  const [publicKey, setPublicKey] = useState('');
  const [password, setPassword] = useState('');
  const [confirmPassword, setConfirmPassword] = useState('');
  const [confirmPasswordTouched, setConfirmPasswordTouched] = useState(false);
  const [showPassword, setShowPassword] = useState(false);
  const [tagRows, setTagRows] = useState<TagDraft[]>([{ id: 1, key: '', value: '' }]);
  const [nextTagId, setNextTagId] = useState(2);

  // Submission error
  const [submitError, setSubmitError] = useState<string | null>(null);

  const accountsQuery = useQuery({
    queryKey: ['accounts', 'wizard'],
    queryFn: () => apiFetch<AccountSummary[]>('/api/v1/accounts'),
    enabled: !authLoading && canWrite,
  });

  const accounts = accountsQuery.data ?? [];
  const selectedAccount = useMemo(
    () => accounts.find((acc) => acc.id === accountId) ?? null,
    [accounts, accountId],
  );
  const provider = selectedAccount?.provider;

  // Auto-select first account on initial load
  useEffect(() => {
    if (!accountId && accounts.length > 0) {
      const first = accounts[0];
      setAccountId(first.id);
      setSystemDiskType(defaultDiskTypeForProvider(first.provider));
    }
  }, [accountId, accounts]);

  const regionsQuery = useQuery({
    queryKey: ['accounts', accountId, 'regions'],
    queryFn: () => apiFetch<AccountRegion[]>(`/api/v1/accounts/${accountId}/regions`),
    enabled: !authLoading && canWrite && Boolean(accountId),
  });

  const regions = regionsQuery.data ?? [];

  // Auto-select first enabled region when account changes or regions arrive
  useEffect(() => {
    if (regions.length === 0) {
      setRegionId('');
      return;
    }
    const stillValid = regions.some((r) => r.region_id === regionId);
    if (!stillValid) {
      const preferred = regions.find((r) => r.enabled) ?? regions[0];
      setRegionId(preferred.region_id);
    }
  }, [regions, regionId]);

  const vpcsQuery = useQuery({
    queryKey: ['vpcs', accountId, regionId],
    queryFn: () =>
      apiFetch<VPCItem[]>(
        `/api/v1/vpcs?account_id=${encodeURIComponent(accountId)}&region_id=${encodeURIComponent(regionId)}&page=1&page_size=100`,
      ),
    enabled: !authLoading && canWrite && Boolean(accountId && regionId),
  });

  const securityGroupsQuery = useQuery({
    queryKey: ['security-groups', accountId, regionId],
    queryFn: () =>
      apiFetch<VMSecurityGroup[]>(
        `/api/v1/security-groups?account_id=${encodeURIComponent(accountId)}&region_id=${encodeURIComponent(regionId)}&page=1&page_size=100`,
      ),
    enabled: !authLoading && canWrite && Boolean(accountId && regionId),
  });

  const vpcs = vpcsQuery.data ?? [];
  const securityGroups = securityGroupsQuery.data ?? [];

  const isAzureDedicated = provider === 'azure' && azureRgMode === 'dedicated';

  // Discover Azure Resource Groups from synced VPCs & Security Groups
  const azureResourceGroupOptions = useMemo(() => {
    if (provider !== 'azure') return [];
    const set = new Set<string>();
    for (const v of vpcs) {
      const rg = extractItemResourceGroup(v);
      if (rg) set.add(rg);
    }
    for (const sg of securityGroups) {
      const rg = extractItemResourceGroup(sg);
      if (rg) set.add(rg);
    }
    set.add('Default');
    return Array.from(set);
  }, [provider, vpcs, securityGroups]);

  useEffect(() => {
    if (provider !== 'azure') {
      setAzureResourceGroup('');
      return;
    }
    if (vpcsQuery.isLoading || securityGroupsQuery.isLoading) {
      return;
    }
    const nonDefaultOption = azureResourceGroupOptions.find((rg) => rg !== 'Default');
    if (
      !azureResourceGroup ||
      (azureResourceGroup === 'Default' && nonDefaultOption) ||
      (azureResourceGroup !== '__custom__' &&
        !azureResourceGroupOptions.includes(azureResourceGroup))
    ) {
      setAzureResourceGroup(nonDefaultOption ?? azureResourceGroupOptions[0] ?? 'Default');
    }
  }, [
    provider,
    vpcsQuery.isLoading,
    securityGroupsQuery.isLoading,
    azureResourceGroupOptions,
    azureResourceGroup,
  ]);

  const effectiveZoneId = zoneId === '__custom__' ? customZone.trim() : zoneId;
  const effectiveExistingResourceGroup =
    azureResourceGroup === '__custom__' ? customAzureRg.trim() : azureResourceGroup;

  // Filter VPCs & Security Groups by selected Azure resource group (and clear in dedicated mode)
  const availableVpcs = useMemo(() => {
    if (isAzureDedicated) return [];
    if (provider !== 'azure') return vpcs;
    const targetRg = effectiveExistingResourceGroup.trim().toLowerCase();
    if (!targetRg) return [];
    return vpcs.filter((v) => extractItemResourceGroup(v).toLowerCase() === targetRg);
  }, [isAzureDedicated, provider, vpcs, effectiveExistingResourceGroup]);

  const availableSecurityGroups = useMemo(() => {
    if (isAzureDedicated) return [];
    if (provider !== 'azure') return securityGroups;
    const targetRg = effectiveExistingResourceGroup.trim().toLowerCase();
    if (!targetRg) return [];
    return securityGroups.filter(
      (sg) => extractItemResourceGroup(sg).toLowerCase() === targetRg,
    );
  }, [isAzureDedicated, provider, securityGroups, effectiveExistingResourceGroup]);

  // Discover Zones from VPC subnets + sensible provider region defaults
  const zoneOptions = useMemo(() => {
    const discovered = new Set<string>();
    for (const vpc of vpcs) {
      for (const snet of vpc.subnets ?? []) {
        if (snet.zone_id) discovered.add(snet.zone_id);
      }
      if (vpc.zone_id) discovered.add(vpc.zone_id);
    }
    if (regionId) {
      if (provider === 'google') {
        discovered.add(`${regionId}-a`);
        discovered.add(`${regionId}-b`);
        discovered.add(`${regionId}-c`);
      } else if (provider === 'aws') {
        discovered.add(`${regionId}a`);
        discovered.add(`${regionId}b`);
        discovered.add(`${regionId}c`);
      } else if (provider === 'azure') {
        discovered.add('1');
        discovered.add('2');
        discovered.add('3');
      }
    }
    return Array.from(discovered);
  }, [vpcs, regionId, provider]);

  // Auto-select initial zone for GCP/AWS (waiting for VPCs to settle so subnet zones take priority)
  useEffect(() => {
    if (!regionId) {
      setZoneId('');
      return;
    }
    if (provider === 'azure' || vpcsQuery.isLoading) {
      return;
    }
    if (!zoneId || (zoneId !== '__custom__' && !zoneOptions.includes(zoneId))) {
      const subnetZone = vpcs.flatMap((v) => v.subnets ?? []).find((s) => s.zone_id)?.zone_id;
      setZoneId(subnetZone ?? zoneOptions[0] ?? '');
    }
  }, [regionId, provider, vpcsQuery.isLoading, zoneOptions, zoneId, vpcs]);

  // Auto-select VPC & Subnet (never borrow cross-RG VNets in Azure dedicated mode)
  const selectedVpc = useMemo(
    () => availableVpcs.find((v) => v.external_id === vpcExternalId) ?? null,
    [availableVpcs, vpcExternalId],
  );

  useEffect(() => {
    if (isAzureDedicated || availableVpcs.length === 0) {
      setVpcExternalId('');
      setSubnetExternalId('');
      return;
    }
    if (!availableVpcs.some((v) => v.external_id === vpcExternalId)) {
      const preferred = availableVpcs.find((v) => v.is_default) ?? availableVpcs[0];
      setVpcExternalId(preferred.external_id);
    }
  }, [isAzureDedicated, availableVpcs, vpcExternalId]);

  const subnetOptions = useMemo(() => selectedVpc?.subnets ?? [], [selectedVpc]);

  useEffect(() => {
    if (isAzureDedicated || subnetOptions.length === 0) {
      setSubnetExternalId('');
      return;
    }
    if (!subnetOptions.some((s) => s.external_id === subnetExternalId)) {
      const zoneMatched = zoneId ? subnetOptions.find((s) => s.zone_id === zoneId) : undefined;
      const preferred = zoneMatched ?? subnetOptions.find((s) => s.is_default) ?? subnetOptions[0];
      setSubnetExternalId(preferred.external_id);
    }
  }, [isAzureDedicated, subnetOptions, subnetExternalId, zoneId]);

  useEffect(() => {
    if (isAzureDedicated) {
      setSecurityGroupIds((prev) => (prev.length > 0 ? [] : prev));
      return;
    }
    if (provider === 'azure') {
      const allowed = new Set(availableSecurityGroups.map((sg) => sg.external_id));
      setSecurityGroupIds((prev) => {
        const filtered = prev.filter((sgId) => allowed.has(sgId));
        return filtered.length === prev.length ? prev : filtered;
      });
    }
  }, [isAzureDedicated, provider, availableSecurityGroups]);

  const handleAzureRgModeChange = (nextMode: AzureRgMode) => {
    setAzureRgMode(nextMode);
    if (nextMode === 'dedicated') {
      setVpcExternalId('');
      setSubnetExternalId('');
      setSecurityGroupIds([]);
    }
  };

  // Step 3 Metadata queries
  const publicImagesQuery = useQuery({
    queryKey: ['metadata', 'public-images', accountId, regionId, imageRefreshTick],
    queryFn: () => {
      const params = new URLSearchParams({ account_id: accountId, region_id: regionId });
      if (imageRefreshTick > 0) params.set('force_refresh', 'true');
      return apiFetch<CloudImageItem[]>(`/api/v1/metadata/public-images?${params.toString()}`);
    },
    enabled: !authLoading && canWrite && Boolean(accountId && regionId) && step >= 3,
  });

  const ownImagesQuery = useQuery({
    queryKey: ['images', 'wizard', 'self', accountId, regionId],
    queryFn: () =>
      apiFetch<CloudImageItem[]>(
        `/api/v1/images?account_id=${encodeURIComponent(accountId)}&region_id=${encodeURIComponent(regionId)}&owner_type=self&page=1&page_size=100`,
      ),
    enabled:
      !authLoading &&
      canWrite &&
      Boolean(accountId && regionId) &&
      step >= 3 &&
      imageSource === 'custom',
  });

  const skusQuery = useQuery({
    queryKey: [
      'metadata',
      'skus',
      accountId,
      regionId,
      provider === 'google' ? effectiveZoneId : '',
      skuRefreshTick,
    ],
    queryFn: () => {
      const params = new URLSearchParams({ account_id: accountId, region_id: regionId });
      if (provider === 'google' && effectiveZoneId) {
        params.set('zone_id', effectiveZoneId);
      }
      if (skuRefreshTick > 0) {
        params.set('force_refresh', 'true');
      }
      return apiFetch<CloudSkuItem[]>(`/api/v1/metadata/skus?${params.toString()}`);
    },
    enabled:
      !authLoading &&
      canWrite &&
      Boolean(accountId && regionId) &&
      (provider !== 'google' || Boolean(effectiveZoneId)) &&
      step >= 3,
  });

  const regionPricingQuery = useQuery({
    queryKey: ['metadata', 'pricing', accountId, regionId],
    queryFn: () => {
      const params = new URLSearchParams({ account_id: accountId, region_id: regionId });
      return apiFetch<RegionPricing>(`/api/v1/metadata/pricing?${params.toString()}`);
    },
    enabled: !authLoading && canWrite && Boolean(accountId && regionId),
    staleTime: 10 * 60_000,
    retry: false,
  });

  const singleSkuPricingQuery = useQuery({
    queryKey: ['metadata', 'pricing', accountId, regionId, 'sku', chosenSku],
    queryFn: () => {
      const params = new URLSearchParams({
        account_id: accountId,
        region_id: regionId,
        sku_name: chosenSku,
      });
      return apiFetch<RegionPricing>(`/api/v1/metadata/pricing?${params.toString()}`);
    },
    enabled:
      !authLoading &&
      canWrite &&
      Boolean(accountId && regionId && chosenSku) &&
      !regionPricingQuery.data,
    staleTime: 10 * 60_000,
    retry: false,
  });

  const effectivePricing = regionPricingQuery.data ?? singleSkuPricingQuery.data;

  const credsQuery = useQuery({
    queryKey: ['ssh-credentials', 'selectable'],
    queryFn: () => apiFetch<SSHCredentialOption[]>('/api/v1/ssh-credentials?selectable=true'),
    enabled: !authLoading && canWrite && step >= 5,
  });

  // Auto-select first official image if none chosen yet
  useEffect(() => {
    const list = publicImagesQuery.data ?? [];
    if (imageSource === 'public' && !publicImageId && list.length > 0) {
      setPublicImageId(list[0].external_id);
      setPublicImageLabel(list[0].name);
      if (list[0].os_type) setOsType(list[0].os_type);
    }
  }, [publicImagesQuery.data, imageSource, publicImageId]);

  const selectedImageObj = useMemo(() => {
    if (imageSource === 'public') {
      return (publicImagesQuery.data ?? []).find((img) => img.external_id === publicImageId) ?? null;
    }
    if (imageSource === 'custom') {
      return (ownImagesQuery.data ?? []).find((img) => img.external_id === customImageId) ?? null;
    }
    return null;
  }, [imageSource, publicImagesQuery.data, publicImageId, ownImagesQuery.data, customImageId]);

  const currentImageMinSizeGb =
    selectedImageObj && Number.isFinite(selectedImageObj.size_gb) && selectedImageObj.size_gb > 0
      ? selectedImageObj.size_gb
      : 0;

  const effectiveMinSystemDiskSize = minSystemDiskSizeGb(provider, osType, currentImageMinSizeGb);
  const recommendedSystemDiskSize = defaultSystemDiskSizeGb(
    provider,
    osType,
    currentImageMinSizeGb,
  );

  // Sync or clamp system disk size whenever cloud provider, OS, or image minimum changes
  useEffect(() => {
    const nextMin = minSystemDiskSizeGb(provider, osType, currentImageMinSizeGb);
    const nextDefault = defaultSystemDiskSizeGb(provider, osType, currentImageMinSizeGb);

    if (!systemDiskSizeTouchedRef.current) {
      systemDiskSizeGbRef.current = nextDefault;
      setSystemDiskSizeGb(nextDefault);
      setSystemDiskSizeDraft(String(nextDefault));
      setSystemDiskSizeClampedFrom(null);
      return;
    }

    const curr = systemDiskSizeGbRef.current;
    if (!Number.isFinite(curr) || curr < nextMin) {
      systemDiskSizeGbRef.current = nextMin;
      setSystemDiskSizeGb(nextMin);
      setSystemDiskSizeDraft(String(nextMin));
      setSystemDiskSizeClampedFrom(Number.isFinite(curr) && curr > 0 ? curr : null);
    } else {
      setSystemDiskSizeClampedFrom(null);
    }
  }, [provider, osType, currentImageMinSizeGb]);

  const filteredSkus = useMemo(() => {
    const list = skusQuery.data ?? [];
    const q = skuSearch.trim().toLowerCase();
    const matched = list.filter((sku) => {
      if (cpuFilter === '1' && sku.vcpu !== 1) return false;
      if (cpuFilter === '2' && sku.vcpu !== 2) return false;
      if (cpuFilter === '4' && sku.vcpu !== 4) return false;
      if (cpuFilter === '8plus' && sku.vcpu < 8) return false;
      if (q && !sku.name.toLowerCase().includes(q)) return false;
      return true;
    });
    if (skuSortMode !== 'price_asc' || !effectivePricing) {
      return matched;
    }
    // Sort ascending by current-OS USD hourly price; unpriced SKUs go last.
    return [...matched].sort((a, b) => {
      const priceA = resolveComputeHourlyUsd(effectivePricing, a.name, osType);
      const priceB = resolveComputeHourlyUsd(effectivePricing, b.name, osType);
      if (priceA === null && priceB === null) return 0;
      if (priceA === null) return 1;
      if (priceB === null) return -1;
      return priceA - priceB;
    });
  }, [skusQuery.data, cpuFilter, skuSearch, skuSortMode, effectivePricing, osType]);

  const totalSkuPages = Math.max(1, Math.ceil(filteredSkus.length / SKU_PAGE_SIZE));
  const clampedSkuPage = Math.min(skuPage, totalSkuPages);
  const pagedSkus = useMemo(() => {
    const start = (clampedSkuPage - 1) * SKU_PAGE_SIZE;
    return filteredSkus.slice(start, start + SKU_PAGE_SIZE);
  }, [filteredSkus, clampedSkuPage]);

  const selectedSkuObj = useMemo(
    () => (skusQuery.data ?? []).find((s) => s.name === selectedSkuName) ?? null,
    [skusQuery.data, selectedSkuName],
  );

  const effectiveSystemDiskType = systemDiskType || defaultDiskTypeForProvider(provider);
  const parsedSystemDiskDraft = Number.parseInt(systemDiskSizeDraft, 10);
  const effectiveSystemDiskSize =
    Number.isFinite(parsedSystemDiskDraft) && parsedSystemDiskDraft > 0
      ? parsedSystemDiskDraft
      : systemDiskSizeGb;
  const parsedSystemDiskIops = supportsCustomDiskIops(provider, effectiveSystemDiskType)
    ? Number.parseInt(systemDiskIops, 10)
    : Number.NaN;
  const effectiveSystemDiskIops =
    Number.isFinite(parsedSystemDiskIops) && parsedSystemDiskIops > 0
      ? parsedSystemDiskIops
      : undefined;

  const effectiveDataDiskCosts = useMemo(
    () =>
      dataDisks.map((d) => {
        const normalized = normalizeDataDiskPayload(d, provider);
        return {
          diskType: normalized.disk_type,
          sizeGb: normalized.size_gb,
        };
      }),
    [dataDisks, provider],
  );

  const costEstimate = useMemo(
    () =>
      estimateVmCost({
        pricing: effectivePricing,
        skuName: chosenSku,
        osType,
        systemDisk: {
          diskType: effectiveSystemDiskType,
          sizeGb: effectiveSystemDiskSize,
          ...(effectiveSystemDiskIops !== undefined ? { iops: effectiveSystemDiskIops } : {}),
        },
        dataDisks: effectiveDataDiskCosts,
        allocatePublicIp,
      }),
    [
      effectivePricing,
      chosenSku,
      osType,
      effectiveSystemDiskType,
      effectiveSystemDiskSize,
      effectiveSystemDiskIops,
      effectiveDataDiskCosts,
      allocatePublicIp,
    ],
  );

  const isSummaryPricingLoading =
    Boolean(accountId && regionId) &&
    !effectivePricing &&
    (regionPricingQuery.isLoading || (Boolean(chosenSku) && singleSkuPricingQuery.isLoading));

  const createMutation = useMutation({
    mutationFn: (payload: Record<string, unknown>) =>
      apiFetch<VMOperationAccepted>('/api/v1/vms', {
        method: 'POST',
        json: payload,
      }),
    onSuccess: (res) => {
      setSubmitError(null);
      notify({
        tone: 'info',
        title: '已提交创建云主机任务',
        message: `${instanceName.trim()} (${regionId})`,
      });
      void queryClient.invalidateQueries({ queryKey: ['operations', 'global'] });
      void queryClient.invalidateQueries({ queryKey: ['vms'] });
      void queryClient.invalidateQueries({ queryKey: ['dashboard', 'summary'] });
      navigate('/instances', {
        state: {
          createdOperation: {
            operationId: res.operation_id,
            vmName: instanceName.trim(),
            regionId,
          },
        },
      });
    },
    onError: (err) => {
      const msg =
        err instanceof ApiError
          ? err.message
          : err instanceof Error
            ? err.message
            : '提交创建请求失败';
      setSubmitError(msg);
      notify({
        tone: 'danger',
        title: '创建云主机提交失败',
        message: msg,
      });
    },
    onSettled: () => {
      submittingRef.current = false;
    },
  });

  const handleAccountChange = (newAccountId: string) => {
    const nextAcc = accounts.find((a) => a.id === newAccountId);
    setAccountId(newAccountId);
    setRegionId('');
    setZoneId('');
    setCustomZone('');
    setAzureRgMode('dedicated');
    setDedicatedAzureRgName('');
    setAzureResourceGroup('');
    setCustomAzureRg('');
    setVpcExternalId('');
    setSubnetExternalId('');
    setSecurityGroupIds([]);
    setPublicImageId('');
    setPublicImageLabel('');
    setCustomImageId('');
    setCustomImageLabel('');
    setManualImageId('');
    setOsType('linux');
    setSelectedSkuName('');
    setSkuPage(1);
    setSkuSearch('');
    setCpuFilter('all');
    setSkuSortMode('default');
    setSystemDiskType(defaultDiskTypeForProvider(nextAcc?.provider));
    setSystemDiskIops('');
    setDataDisks([]);
    setSubmitError(null);
  };

  const handleReset = () => {
    if (createMutation.isPending || submittingRef.current) return;
    const resetSize = defaultSystemDiskSizeGb(provider, 'linux', 0);
    setStep(1);
    setZoneId('');
    setCustomZone('');
    setAzureRgMode('dedicated');
    setDedicatedAzureRgName('');
    setAzureResourceGroup('');
    setCustomAzureRg('');
    setVpcExternalId('');
    setSubnetExternalId('');
    setSecurityGroupIds([]);
    setAllocatePublicIp(true);
    setImageSource('public');
    setPublicImageId('');
    setPublicImageLabel('');
    setCustomImageId('');
    setCustomImageLabel('');
    setManualImageId('');
    setOsType('linux');
    setSelectedSkuName('');
    setSkuSortMode('default');
    setManualSkuMode(false);
    setManualSkuName('');
    setSystemDiskType(defaultDiskTypeForProvider(provider));
    systemDiskSizeTouchedRef.current = false;
    setSystemDiskSizeTouched(false);
    systemDiskSizeGbRef.current = resetSize;
    setSystemDiskSizeGb(resetSize);
    setSystemDiskSizeDraft(String(resetSize));
    setSystemDiskSizeClampedFrom(null);
    setSystemDiskIops('');
    setDataDisks([]);
    setInstanceName('');
    setHostname('');
    setDescription('');
    setSshCredentialId('');
    setLoginUsername('');
    setPublicKey('');
    setPassword('');
    setConfirmPassword('');
    setConfirmPasswordTouched(false);
    setShowPassword(false);
    setTagRows([{ id: 1, key: '', value: '' }]);
    setNextTagId(2);
    setSubmitError(null);
  };

  const handleSubmitCreate = () => {
    if (createMutation.isPending || submittingRef.current) return;
    setSubmitError(null);
    if (!accountId || !regionId) {
      setSubmitError('请先在步骤 1 选择云账号和区域');
      setStep(1);
      return;
    }
    const chosenImageId = imageId.trim();
    if (!chosenImageId) {
      setSubmitError('请在步骤 3 选择或填写系统镜像');
      setStep(3);
      return;
    }
    const chosenSku = manualSkuMode ? manualSkuName.trim() : selectedSkuName.trim();
    if (!chosenSku) {
      setSubmitError('请在步骤 3 选择或填写实例规格');
      setStep(3);
      return;
    }
    if (!instanceName.trim()) {
      setSubmitError('请在步骤 5 填写实例名称');
      setStep(5);
      return;
    }
    if (authMode === 'password') {
      if (!password) {
        setSubmitError('请在步骤 5 设置实例初始密码');
        setStep(5);
        return;
      }
      const pwCheck = validateVmPassword(password);
      if (!pwCheck.valid) {
        setSubmitError(pwCheck.message ?? '实例初始密码不符合复杂度要求');
        setStep(5);
        return;
      }
      if (password !== confirmPassword) {
        setConfirmPasswordTouched(true);
        setSubmitError('两次输入的密码不一致');
        setStep(5);
        return;
      }
    }

    const tags: Record<string, string> = {};
    for (const row of tagRows) {
      const k = row.key.trim();
      const v = row.value.trim();
      if (!k && !v) continue;
      if (!k) {
        setSubmitError('标签键不能为空');
        return;
      }
      tags[k] = v;
    }

    const parsedSysSize = Number.parseInt(systemDiskSizeDraft, 10);
    const effectiveSysType = systemDiskType || defaultDiskTypeForProvider(provider);
    const effectiveSysSize = Math.max(
      effectiveMinSystemDiskSize,
      Number.isFinite(parsedSysSize) && parsedSysSize > 0
        ? parsedSysSize
        : recommendedSystemDiskSize,
    );
    const sysDisk: Record<string, unknown> = {
      disk_type: effectiveSysType,
      size_gb: effectiveSysSize,
    };
    if (supportsCustomDiskIops(provider, effectiveSysType)) {
      const parsedIops = Number.parseInt(systemDiskIops, 10);
      if (Number.isFinite(parsedIops) && parsedIops > 0) {
        sysDisk.iops = parsedIops;
      }
    }

    const payload: Record<string, unknown> = {
      account_id: accountId,
      region_id: regionId,
      name: instanceName.trim(),
      instance_type: chosenSku,
      image_id: chosenImageId,
      os_type: osType,
      allocate_public_ip: allocatePublicIp,
      system_disk: sysDisk,
    };

    if (effectiveZoneId) payload.zone_id = effectiveZoneId;
    if (hostname.trim()) payload.hostname = hostname.trim();
    if (description.trim()) payload.description = description.trim();
    if (provider === 'azure') {
      payload.dedicated_resource_group = azureRgMode === 'dedicated';
      if (azureRgMode === 'dedicated') {
        if (dedicatedAzureRgName.trim()) {
          payload.project_id = dedicatedAzureRgName.trim();
        }
      } else if (effectiveExistingResourceGroup) {
        payload.project_id = effectiveExistingResourceGroup;
      }
    }
    if (!isAzureDedicated) {
      if (vpcExternalId) payload.vpc_external_id = vpcExternalId;
      if (subnetExternalId) payload.subnet_external_id = subnetExternalId;
      if (securityGroupIds.length > 0) payload.security_group_ids = securityGroupIds;
    }

    if (manualSkuMode) {
      const vc = Number.parseInt(manualVcpu, 10);
      const mem = Number.parseInt(manualMemoryMb, 10);
      if (Number.isFinite(vc) && vc > 0) payload.vcpu = vc;
      if (Number.isFinite(mem) && mem > 0) payload.memory_mb = mem;
    } else if (selectedSkuObj) {
      payload.vcpu = selectedSkuObj.vcpu;
      payload.memory_mb = selectedSkuObj.memory_mb;
    }

    if (dataDisks.length > 0) {
      payload.data_disks = dataDisks.map((d) => normalizeDataDiskPayload(d, provider));
    }

    if (loginUsername.trim()) payload.account = loginUsername.trim();
    if (authMode === 'credential' && sshCredentialId) {
      payload.ssh_credential_id = sshCredentialId;
    } else if (authMode === 'public_key' && publicKey.trim()) {
      payload.public_key = publicKey.trim();
    } else if (authMode === 'password' && password) {
      payload.password = password;
    }

    if (Object.keys(tags).length > 0) {
      payload.tags = tags;
    }

    submittingRef.current = true;
    createMutation.mutate(payload);
  };

  if (!authLoading && !canWrite) {
    return (
      <>
        <TopBar title="新建云主机" subtitle="权限受限" backTo="/instances" backLabel="云主机" />
        <PageBody>
          <div
            role="alert"
            className="rounded-[12px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] p-6 text-[13px] text-[var(--color-status-danger)] flex items-center justify-between gap-4"
          >
            <span>当前为只读权限，无法创建云主机</span>
            <Link to="/instances" className="text-[12px] font-medium text-[var(--color-ink)] underline">
              返回云主机列表
            </Link>
          </div>
        </PageBody>
      </>
    );
  }

  const chosenSkuDisplay = chosenSku;
  const keyCredentials = (credsQuery.data ?? []).filter((c) => c.auth_type === 'key');
  const chosenCred = keyCredentials.find((c) => c.id === sshCredentialId);
  const loginSummary =
    authMode === 'credential'
      ? chosenCred
        ? `托管密钥：${chosenCred.name}`
        : '未选择托管凭据'
      : authMode === 'public_key'
        ? publicKey.trim()
          ? '自定义 SSH 公钥'
          : '未填写公钥'
        : password
          ? '自定义密码'
          : '未设置密码';
  const hasLoginSummary =
    authMode === 'credential'
      ? Boolean(chosenCred)
      : authMode === 'public_key'
        ? Boolean(publicKey.trim())
        : Boolean(password);
  const hasAccountSummary = Boolean(selectedAccount?.name);
  const hasRegionZoneSummary = Boolean(regionId || effectiveZoneId);
  const hasImageSummary = Boolean(imageLabel || formatResourceId(imageId));
  const hasSkuSummary = Boolean(chosenSkuDisplay);
  const hasDiskSummary = Boolean(selectedAccount);
  const hasInstanceNameSummary = Boolean(instanceName.trim());

  const sgSummaryNames = securityGroupIds.map((sgExt) => {
    const found = securityGroups.find((s) => s.external_id === sgExt);
    return found?.name || formatResourceId(sgExt);
  });

  const dedicatedRgPreviewName =
    dedicatedAzureRgName.trim() || buildDedicatedAzureRgPreview(instanceName);

  const azureRgSummaryText =
    azureRgMode === 'dedicated'
      ? dedicatedAzureRgName.trim()
        ? dedicatedAzureRgName.trim()
        : dedicatedRgPreviewName
          ? `自动生成 (${dedicatedRgPreviewName})`
          : '自动生成 (rg-<主机名>)'
      : effectiveExistingResourceGroup || 'Default';

  const vmPwCheck = validateVmPassword(password);
  const vmPwMatch = Boolean(password) && password === confirmPassword;
  const showPasswordMismatch = confirmPasswordTouched && confirmPassword.length > 0 && !vmPwMatch;

  const showSystemDiskIops = supportsCustomDiskIops(provider, systemDiskType);
  const baseSystemDiskGb = baseSystemDiskSizeGb(provider, osType);
  const systemDiskSizeHintText = `默认 ${baseSystemDiskGb} GiB，最小 ${effectiveMinSystemDiskSize} GiB`;
  const skuScopeLabel = effectiveZoneId || regionId;
  const summaryDiskText = selectedAccount
    ? `${systemDiskSizeGb} GiB ${systemDiskType}${dataDisks.length > 0 ? ` + ${dataDisks.length} 数据盘` : ''}`
    : '—';

  const mobileStepFooter = (
    <div className="xl:hidden px-4 py-3 border-t border-[var(--color-border)] bg-[var(--color-ground)] grid grid-cols-2 gap-2">
      <Button
        tone="secondary"
        size="md"
        aria-label="返回上一步"
        disabled={step === 1 || createMutation.isPending}
        onClick={() => setStep((s) => Math.max(1, s - 1) as WizardStep)}
      >
        上一步
      </Button>
      {step < 5 ? (
        <Button
          tone="primary"
          size="md"
          aria-label="继续下一步"
          disabled={createMutation.isPending}
          onClick={() => setStep((s) => Math.min(5, s + 1) as WizardStep)}
        >
          下一步
        </Button>
      ) : (
        <Button
          tone="primary"
          size="md"
          loading={createMutation.isPending}
          onClick={handleSubmitCreate}
        >
          立即创建
        </Button>
      )}
    </div>
  );

  const handleImageSourceChange = (nextTab: ImageSourceTab) => {
    setImageSource(nextTab);
    if (nextTab === 'public' && publicImageId) {
      const found = (publicImagesQuery.data ?? []).find((img) => img.external_id === publicImageId);
      if (found?.os_type) setOsType(found.os_type);
    } else if (nextTab === 'custom' && customImageId) {
      const found = (ownImagesQuery.data ?? []).find((img) => img.external_id === customImageId);
      if (found?.os_type) setOsType(found.os_type);
    }
  };

  return (
    <>
      <TopBar
        title="新建云主机"
        subtitle={
          selectedAccount
            ? `${selectedAccount.name} / ${regionId || '待选区域'}`
            : '跨云创建向导'
        }
        backTo="/instances"
        backLabel="云主机"
        actions={
          <Button
            tone="secondary"
            size="md"
            disabled={createMutation.isPending}
            onClick={handleReset}
          >
            <RotateCcw size={14} strokeWidth={1.5} aria-hidden="true" />
            <span>重置</span>
          </Button>
        }
      />

      {/* Full-Bleed Sticky 5-Step Progress Bar */}
      <nav
        aria-label="创建向导步骤"
        className="sticky top-14 z-10 h-12 bg-[var(--color-surface)] border-b border-[var(--color-border)] px-6 xl:px-8 shrink-0"
      >
        <div className="w-full max-w-[1440px] mx-auto h-full flex items-center gap-3 overflow-x-auto">
          {WIZARD_STEPS.map((item, idx) => {
            const isDone = item.id < step;
            const isActive = item.id === step;
            return (
              <div key={item.id} className="flex items-center gap-3 flex-1 last:flex-none min-w-fit">
                <button
                  type="button"
                  disabled={createMutation.isPending}
                  aria-current={isActive ? 'step' : undefined}
                  onClick={() => setStep(item.id)}
                  className={[
                    'inline-flex items-center gap-2 text-[12px] whitespace-nowrap',
                    createMutation.isPending ? 'cursor-not-allowed opacity-60' : 'cursor-pointer',
                    isActive
                      ? 'text-[var(--color-ink)] font-semibold'
                      : isDone
                        ? 'text-[var(--color-status-running)] font-medium'
                        : 'text-[var(--color-ink-muted)]',
                  ].join(' ')}
                >
                  <span
                    className={[
                      'w-6 h-6 rounded-full border inline-flex items-center justify-center font-mono text-[11px] tabular-nums transition-colors duration-150 ease-[var(--ease-out)] shrink-0',
                      isDone
                        ? 'bg-[var(--color-status-running-bg)] border-[var(--color-status-running-dot)] text-[var(--color-status-running)]'
                        : isActive
                          ? 'bg-[var(--color-accent)] border-[var(--color-accent)] text-[var(--color-accent-ink)] font-semibold'
                          : 'bg-[var(--color-surface)] border-[var(--color-border-strong)] text-[var(--color-ink-muted)]',
                    ].join(' ')}
                  >
                    {isDone ? <Check size={14} strokeWidth={1.5} aria-hidden="true" /> : item.id}
                  </span>
                  <span>{item.label}</span>
                </button>
                {idx < WIZARD_STEPS.length - 1 && (
                  <div
                    aria-hidden="true"
                    className={[
                      'flex-1 h-px min-w-[20px] transition-colors duration-150 ease-[var(--ease-out)]',
                      isDone ? 'bg-[var(--color-status-running-dot)]' : 'bg-[var(--color-border)]',
                    ].join(' ')}
                  />
                )}
              </div>
            );
          })}
        </div>
      </nav>

      {/* Main Content Grid: Left Steps + Sticky Right Summary Card */}
      <PageBody>
        <div className="grid grid-cols-1 xl:grid-cols-[minmax(0,1fr)_300px] gap-5 items-start">
          <div className="flex flex-col gap-5 min-w-0">
            {/* STEP 1: Account, Region, Zone / Resource Group */}
            {step === 1 && (
              <section className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0">
                <div className="min-h-[48px] px-4 py-2 border-b border-[var(--color-border)] flex items-center justify-between gap-2">
                  <h2
                    ref={stepHeadingRef}
                    tabIndex={-1}
                    className="text-[14px] font-medium text-[var(--color-ink)] focus:outline-none"
                  >
                    账号与区域
                  </h2>
                  {selectedAccount && (
                    <ProviderMark provider={selectedAccount.provider} label={selectedAccount.name} />
                  )}
                </div>

                <div className="p-4 grid grid-cols-1 md:grid-cols-2 gap-4">
                  <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)] min-w-0">
                    <span>云账号</span>
                    <Select
                      ariaLabel="云账号"
                      size="md"
                      value={accountId}
                      onChange={handleAccountChange}
                      placeholder={accountsQuery.isLoading ? '加载中…' : '暂无可用云账号'}
                      options={accounts.map((acc) => ({
                        value: acc.id,
                        label: `${acc.name} (${acc.provider.toUpperCase()} · ${cloudEnvLabel(acc.cloud_env)})`,
                      }))}
                      className="w-full font-normal"
                    />
                  </label>

                  <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)] min-w-0">
                    <span>目标区域 (Region)</span>
                    <Select
                      ariaLabel="目标区域"
                      size="md"
                      mono
                      value={regionId}
                      onChange={(nextRegion) => {
                        setRegionId(nextRegion);
                        setZoneId('');
                        setCustomZone('');
                        setDedicatedAzureRgName('');
                        setAzureResourceGroup('');
                        setCustomAzureRg('');
                        setVpcExternalId('');
                        setSubnetExternalId('');
                        setSecurityGroupIds([]);
                        setPublicImageId('');
                        setPublicImageLabel('');
                        setCustomImageId('');
                        setCustomImageLabel('');
                        setManualImageId('');
                        setOsType('linux');
                        setSelectedSkuName('');
                        setSkuPage(1);
                        setSkuSearch('');
                        setCpuFilter('all');
                        setSkuSortMode('default');
                      }}
                      placeholder={regionsQuery.isLoading ? '加载中…' : '暂无区域数据'}
                      options={regions.map((reg) => ({
                        value: reg.region_id,
                        label: `${reg.region_id}${reg.region_name ? ` (${reg.region_name})` : ''}${reg.enabled ? ' [已启用同步]' : ''}`,
                      }))}
                      className="w-full font-normal"
                    />
                  </label>

                  {provider === 'azure' ? (
                    <>
                      <div className="md:col-span-2 flex flex-col gap-2">
                        <span className="text-[12px] font-medium text-[var(--color-ink)]">
                          资源组模式 (Resource Group)
                        </span>
                        <div
                          role="radiogroup"
                          aria-label="Azure 资源组模式"
                          className="grid grid-cols-1 md:grid-cols-2 gap-2.5"
                        >
                          <label
                            className={[
                              'rounded-[8px] border p-3 flex items-start gap-2.5 cursor-pointer transition-colors duration-150 ease-[var(--ease-out)]',
                              azureRgMode === 'dedicated'
                                ? 'border-[var(--color-ink)] bg-[var(--color-surface-selected)]'
                                : 'border-[var(--color-border)] bg-[var(--color-surface)] hover:bg-[var(--color-ground)]',
                            ].join(' ')}
                          >
                            <input
                              id="wizard-azure-rg-mode-dedicated"
                              type="radio"
                              name="azure-rg-mode"
                              value="dedicated"
                              checked={azureRgMode === 'dedicated'}
                              onChange={() => handleAzureRgModeChange('dedicated')}
                              className="mt-0.5 h-4 w-4 accent-[var(--color-ink)] shrink-0"
                            />
                            <div className="min-w-0 flex flex-col gap-0.5">
                              <span className="text-[12px] font-semibold text-[var(--color-ink)]">
                                新建专属资源组（推荐）
                              </span>
                              <span className="text-[11px] text-[var(--color-ink-secondary)] leading-relaxed">
                                独立 VNet 与安全组，删机时可一并清理
                              </span>
                            </div>
                          </label>

                          <label
                            className={[
                              'rounded-[8px] border p-3 flex items-start gap-2.5 cursor-pointer transition-colors duration-150 ease-[var(--ease-out)]',
                              azureRgMode === 'existing'
                                ? 'border-[var(--color-ink)] bg-[var(--color-surface-selected)]'
                                : 'border-[var(--color-border)] bg-[var(--color-surface)] hover:bg-[var(--color-ground)]',
                            ].join(' ')}
                          >
                            <input
                              id="wizard-azure-rg-mode-existing"
                              type="radio"
                              name="azure-rg-mode"
                              value="existing"
                              checked={azureRgMode === 'existing'}
                              onChange={() => handleAzureRgModeChange('existing')}
                              className="mt-0.5 h-4 w-4 accent-[var(--color-ink)] shrink-0"
                            />
                            <div className="min-w-0 flex flex-col gap-0.5">
                              <span className="text-[12px] font-semibold text-[var(--color-ink)]">
                                使用已有资源组
                              </span>
                              <span className="text-[11px] text-[var(--color-ink-secondary)] leading-relaxed">
                                复用组内 VNet 与安全组，支持内网互通
                              </span>
                            </div>
                          </label>
                        </div>
                      </div>

                      {azureRgMode === 'dedicated' ? (
                        <>
                          <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)] min-w-0">
                            <span>专属资源组名称（可选）</span>
                            <Input
                              id="wizard-dedicated-azure-rg"
                              name="dedicated_azure_rg"
                              size="md"
                              type="text"
                              aria-label="专属资源组名称"
                              value={dedicatedAzureRgName}
                              onChange={(e) => setDedicatedAzureRgName(e.target.value)}
                              placeholder={
                                dedicatedRgPreviewName
                                  ? `默认 ${dedicatedRgPreviewName}`
                                  : '默认 rg-<主机名>'
                              }
                              className="font-mono font-normal w-full"
                            />
                          </label>

                          <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)] min-w-0">
                            <span>可用区 (Availability Zone，可选)</span>
                            <Select
                              ariaLabel="可用区"
                              size="md"
                              mono
                              value={zoneId}
                              onChange={setZoneId}
                              options={[
                                { value: '', label: '不指定（区域默认）' },
                                ...zoneOptions.map((z) => ({ value: z, label: `Zone ${z}` })),
                              ]}
                              className="w-full font-normal"
                            />
                          </label>
                        </>
                      ) : (
                        <>
                          <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)] min-w-0">
                            <span>资源组 (Resource Group)</span>
                            <Select
                              ariaLabel="资源组 (Resource Group)"
                              size="md"
                              mono
                              value={azureResourceGroup}
                              onChange={setAzureResourceGroup}
                              options={[
                                ...azureResourceGroupOptions.map((rg) => ({ value: rg, label: rg })),
                                { value: '__custom__', label: '手动输入' },
                              ]}
                              className="w-full font-normal"
                            />
                          </label>

                          {azureResourceGroup === '__custom__' ? (
                            <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)] min-w-0">
                              <span>自定义资源组名称</span>
                              <Input
                                id="wizard-custom-azure-rg"
                                name="custom_azure_rg"
                                size="md"
                                type="text"
                                value={customAzureRg}
                                onChange={(e) => setCustomAzureRg(e.target.value)}
                                placeholder="例如 rg-prod-hk"
                                className="font-mono font-normal w-full"
                              />
                            </label>
                          ) : (
                            <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)] min-w-0">
                              <span>可用区 (Availability Zone，可选)</span>
                              <Select
                                ariaLabel="可用区"
                                size="md"
                                mono
                                value={zoneId}
                                onChange={setZoneId}
                                options={[
                                  { value: '', label: '不指定（区域默认）' },
                                  ...zoneOptions.map((z) => ({ value: z, label: `Zone ${z}` })),
                                ]}
                                className="w-full font-normal"
                              />
                            </label>
                          )}
                        </>
                      )}
                    </>
                  ) : (
                    <>
                      <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)] min-w-0">
                        <span>可用区 (Zone){provider === 'google' ? ' · 决定可选机型' : ''}</span>
                        <Select
                          ariaLabel="可用区"
                          size="md"
                          mono
                          value={zoneId}
                          onChange={(nextZone) => {
                            setZoneId(nextZone);
                            if (provider === 'google') {
                              setSelectedSkuName('');
                              setSkuPage(1);
                            }
                          }}
                          options={[
                            ...zoneOptions.map((z) => ({ value: z, label: z })),
                            { value: '__custom__', label: '手填可用区' },
                          ]}
                          className="w-full font-normal"
                        />
                      </label>

                      {zoneId === '__custom__' && (
                        <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)] min-w-0">
                          <span>自定义可用区 ID</span>
                          <Input
                            id="wizard-custom-zone"
                            name="custom_zone"
                            size="md"
                            type="text"
                            value={customZone}
                            onChange={(e) => setCustomZone(e.target.value)}
                            placeholder={provider === 'google' ? '例如 asia-east1-c' : '例如 ap-southeast-1c'}
                            className="font-mono font-normal w-full"
                          />
                        </label>
                      )}
                    </>
                  )}
                </div>

                {mobileStepFooter}
              </section>
            )}

            {/* STEP 2: Network & Security */}
            {step === 2 && (
              <section className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0">
                <div className="min-h-[48px] px-4 py-2 border-b border-[var(--color-border)] flex items-center justify-between gap-2">
                  <h2
                    ref={stepHeadingRef}
                    tabIndex={-1}
                    className="text-[14px] font-medium text-[var(--color-ink)] focus:outline-none"
                  >
                    网络与安全
                  </h2>
                  {regionId && (
                    <span className="font-mono text-[12px] text-[var(--color-ink-muted)] truncate">
                      {regionId}
                    </span>
                  )}
                </div>

                <div className="p-4 flex flex-col gap-4">
                  {isAzureDedicated ? (
                    <div
                      role="note"
                      className="rounded-[8px] border border-[var(--color-border)] bg-[var(--color-surface-subtle)] px-3.5 py-3 text-[12px] text-[var(--color-ink)] flex items-start gap-2.5"
                    >
                      <Info
                        size={14}
                        strokeWidth={1.5}
                        aria-hidden="true"
                        className="mt-0.5 shrink-0 text-[var(--color-ink)]"
                      />
                      <div className="min-w-0 flex flex-col gap-1">
                        <span>
                          {`专属资源组 ${azureRgSummaryText} 将自动创建独立 VNet 与安全组`}
                        </span>
                        {allocatePublicIp && (
                          <span className="text-[var(--color-ink-secondary)]">
                            未选安全组时自动创建默认 NSG（放行 22 / 3389）
                          </span>
                        )}
                      </div>
                    </div>
                  ) : (
                    <>
                      <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
                        <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)] min-w-0">
                          <span>所属 VPC 网络</span>
                          <Select
                            ariaLabel="所属 VPC 网络"
                            size="md"
                            mono
                            value={vpcExternalId}
                            onChange={(nextVpc) => {
                              setVpcExternalId(nextVpc);
                              setSubnetExternalId('');
                            }}
                            placeholder={
                              provider === 'azure'
                                ? '暂无已同步 VNet（创建时自动新建）'
                                : '暂无已同步 VPC'
                            }
                            options={availableVpcs.map((vpc) => ({
                              value: vpc.external_id,
                              label: `${vpc.name || formatResourceId(vpc.external_id)} (${vpc.cidr_block})`,
                              description: vpc.name ? formatResourceId(vpc.external_id) : undefined,
                            }))}
                            className="w-full font-normal"
                          />
                        </label>

                        <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)] min-w-0">
                          <span>子网 (Subnet)</span>
                          <Select
                            ariaLabel="子网"
                            size="md"
                            mono
                            value={subnetExternalId}
                            onChange={setSubnetExternalId}
                            placeholder={
                              provider === 'azure'
                                ? '暂无已同步子网（创建时自动新建）'
                                : '暂无可用子网（云端默认）'
                            }
                            options={subnetOptions.map((snet) => {
                              const showZone =
                                Boolean(snet.zone_id) &&
                                snet.zone_id.trim().toLowerCase() !== regionId.trim().toLowerCase();
                              return {
                                value: snet.external_id,
                                label: `${snet.name || formatResourceId(snet.external_id)} (${snet.cidr_block}${showZone ? ` · ${snet.zone_id}` : ''})`,
                                description: snet.name ? formatResourceId(snet.external_id) : undefined,
                              };
                            })}
                            className="w-full font-normal"
                          />
                        </label>
                      </div>

                      <div className="flex flex-col gap-2">
                        <div className="flex items-center justify-between gap-2">
                          <span className="text-[12px] font-medium text-[var(--color-ink)]">
                            安全组{provider === 'azure' ? '（Azure 限选 1 个同资源组 NSG）' : ''}
                          </span>
                          <span className="text-[11px] font-mono tabular-nums text-[var(--color-ink-muted)] shrink-0">
                            已选 {securityGroupIds.length} 个
                          </span>
                        </div>

                        {availableSecurityGroups.length === 0 ? (
                          <div className="rounded-[8px] border border-[var(--color-border)] bg-[var(--color-ground)]">
                            <EmptyState
                              compact
                              icon={Shield}
                              title={
                                provider === 'azure'
                                  ? `资源组 ${effectiveExistingResourceGroup || '当前'} 暂无安全组`
                                  : '当前区域暂无已同步安全组'
                              }
                              description={
                                allocatePublicIp
                                  ? provider === 'azure'
                                    ? '未选安全组时自动创建默认 NSG（放行 22 / 3389）'
                                    : '未选安全组时使用云端默认组，需确保放行 22 / 3389'
                                  : provider === 'azure'
                                    ? '创建时将自动新建默认安全组'
                                    : '创建时将使用云端默认安全组'
                              }
                            />
                          </div>
                        ) : (
                          <>
                            <div className="grid grid-cols-1 md:grid-cols-2 gap-2 max-h-[192px] overflow-y-auto overscroll-contain p-1 -m-1">
                              {availableSecurityGroups.map((sg) => {
                                const checked = securityGroupIds.includes(sg.external_id);
                                return (
                                  <label
                                    key={sg.id}
                                    className={[
                                      'rounded-[8px] border px-3 py-2 flex items-start gap-2.5 text-[12px] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] min-w-0',
                                      checked
                                        ? 'border-[var(--color-ink)] bg-[var(--color-surface-selected)]'
                                        : 'border-[var(--color-border)] hover:bg-[var(--color-ground)]',
                                    ].join(' ')}
                                  >
                                    <input
                                      id={`wizard-sg-${sg.id}`}
                                      name="security_group_ids"
                                      type="checkbox"
                                      checked={checked}
                                      onChange={(e) => {
                                        if (provider === 'azure') {
                                          setSecurityGroupIds(e.target.checked ? [sg.external_id] : []);
                                        } else {
                                          setSecurityGroupIds((prev) =>
                                            e.target.checked
                                              ? [...prev, sg.external_id]
                                              : prev.filter((item) => item !== sg.external_id),
                                          );
                                        }
                                      }}
                                      className="mt-0.5 h-4 w-4 rounded-[4px] accent-[var(--color-ink)] shrink-0"
                                    />
                                    <div className="min-w-0 flex-1">
                                      <div
                                        className="font-mono font-medium text-[var(--color-ink)] truncate"
                                        title={sg.name || sg.external_id}
                                      >
                                        {sg.name || formatResourceId(sg.external_id)}
                                      </div>
                                      <div
                                        className="font-mono text-[11px] text-[var(--color-ink-muted)] truncate"
                                        title={sg.external_id}
                                      >
                                        {formatResourceId(sg.external_id)}
                                      </div>
                                    </div>
                                  </label>
                                );
                              })}
                            </div>

                            {allocatePublicIp && securityGroupIds.length === 0 && (
                              <div
                                role="note"
                                className="rounded-[8px] border border-[var(--color-border)] bg-[var(--color-surface-subtle)] px-3 py-2 text-[12px] text-[var(--color-ink-secondary)] flex items-start gap-2"
                              >
                                <Info
                                  size={14}
                                  strokeWidth={1.5}
                                  aria-hidden="true"
                                  className="mt-0.5 shrink-0 text-[var(--color-ink-muted)]"
                                />
                                <span>
                                  {provider === 'azure'
                                    ? '未选安全组时自动创建默认 NSG（放行 22 / 3389）'
                                    : '未选安全组时使用云端默认组，需确保放行 22 / 3389'}
                                </span>
                              </div>
                            )}
                          </>
                        )}
                      </div>
                    </>
                  )}

                  <div className="rounded-[8px] border border-[var(--color-border)] bg-[var(--color-ground)] p-3 flex flex-col gap-1.5">
                    <label className="flex items-center gap-2 text-[12px] font-medium text-[var(--color-ink)] cursor-pointer">
                      <input
                        id="wizard-allocate-public-ip"
                        name="allocate_public_ip"
                        type="checkbox"
                        checked={allocatePublicIp}
                        onChange={(e) => setAllocatePublicIp(e.target.checked)}
                        className="h-4 w-4 rounded-[4px] accent-[var(--color-ink)]"
                      />
                      <span>分配弹性公网 IP</span>
                    </label>

                    {allocatePublicIp && (
                      <p className="m-0 pl-6 text-[12px] leading-[18px] text-[var(--color-ink-secondary)]">
                        按出站流量计费，带宽随机型规格
                      </p>
                    )}
                  </div>
                </div>

                {mobileStepFooter}
              </section>
            )}

            {/* STEP 3: Image (3 Sources) & Instance Type Radio Table */}
            {step === 3 && (
              <>
                <section className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0">
                  <div className="min-h-[48px] px-4 py-2 border-b border-[var(--color-border)] flex flex-wrap items-center justify-between gap-2">
                    <h2
                      ref={stepHeadingRef}
                      tabIndex={-1}
                      className="text-[14px] font-medium text-[var(--color-ink)] focus:outline-none"
                    >
                      系统镜像
                    </h2>
                    <div className="flex flex-wrap items-center gap-2">
                      <SegmentedControl
                        ariaLabel="镜像来源"
                        value={imageSource}
                        onChange={handleImageSourceChange}
                        options={[
                          { value: 'public', label: '官方镜像' },
                          { value: 'custom', label: '自有镜像' },
                          { value: 'manual', label: '手填镜像 ID' },
                        ]}
                      />

                      {imageSource === 'public' && (
                        <Button
                          tone="secondary"
                          size="sm"
                          loading={publicImagesQuery.isFetching}
                          onClick={() => setImageRefreshTick((n) => n + 1)}
                        >
                          <RefreshCw size={14} strokeWidth={1.5} aria-hidden="true" />
                          <span>刷新缓存</span>
                        </Button>
                      )}
                    </div>
                  </div>

                  <div className="p-4 flex flex-col gap-3">
                    {imageSource === 'public' && (
                      <div className="grid grid-cols-1 sm:grid-cols-2 2xl:grid-cols-3 gap-2.5">
                        {publicImagesQuery.isLoading ? (
                          <div className="col-span-full rounded-[8px] border border-[var(--color-border)] overflow-hidden">
                            <TableSkeleton rows={3} columns={3} />
                          </div>
                        ) : (publicImagesQuery.data ?? []).length === 0 ? (
                          <div className="col-span-full rounded-[8px] border border-[var(--color-border)] bg-[var(--color-ground)]">
                            <EmptyState compact icon={Layers} title="暂无官方镜像" />
                          </div>
                        ) : (
                          (publicImagesQuery.data ?? []).map((img) => {
                            const selected = imageId === img.external_id;
                            return (
                              <button
                                key={img.external_id}
                                type="button"
                                onClick={() => {
                                  setPublicImageId(img.external_id);
                                  setPublicImageLabel(img.name);
                                  if (img.os_type) setOsType(img.os_type);
                                }}
                                className={[
                                  'p-3 rounded-[8px] border text-left cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] min-w-0',
                                  selected
                                    ? 'border-[var(--color-ink)] bg-[var(--color-surface-selected)]'
                                    : 'border-[var(--color-border)] bg-[var(--color-surface)] hover:bg-[var(--color-ground)]',
                                ].join(' ')}
                              >
                                <div
                                  className="text-[13px] font-semibold text-[var(--color-ink)] line-clamp-2 leading-snug"
                                  title={img.name}
                                >
                                  {img.name}
                                </div>
                                <div className="mt-1 font-mono text-[12px] text-[var(--color-ink-muted)] truncate">
                                  {img.os_arch} · {formatOsType(img.os_type)}
                                </div>
                              </button>
                            );
                          })
                        )}
                      </div>
                    )}

                    {imageSource === 'custom' && (
                      <div className="max-h-[200px] overflow-y-auto rounded-[8px] border border-[var(--color-border)] divide-y divide-[var(--color-border)]">
                        {ownImagesQuery.isLoading ? (
                          <TableSkeleton rows={3} columns={2} />
                        ) : (ownImagesQuery.data ?? []).length === 0 ? (
                          <EmptyState compact icon={Layers} title="当前区域暂无自有镜像" />
                        ) : (
                          (ownImagesQuery.data ?? []).map((img) => {
                            const selected = imageId === img.external_id;
                            return (
                              <button
                                key={img.external_id}
                                type="button"
                                onClick={() => {
                                  setCustomImageId(img.external_id);
                                  setCustomImageLabel(img.name);
                                  if (img.os_type) setOsType(img.os_type);
                                }}
                                className={[
                                  'w-full px-3 py-2.5 text-left flex items-center justify-between gap-3 cursor-pointer text-[12px] min-w-0 transition-colors duration-150 ease-[var(--ease-out)] focus-visible:outline-offset-[-2px]',
                                  selected
                                    ? 'bg-[var(--color-surface-selected)] font-medium shadow-[inset_3px_0_0_var(--color-ink)]'
                                    : 'hover:bg-[var(--color-ground)]',
                                ].join(' ')}
                              >
                                <span
                                  className="text-[var(--color-ink)] min-w-0 break-words"
                                  title={`${img.name} (${formatOsType(img.os_type)} · ${img.size_gb} GiB)`}
                                >
                                  {img.name}{' '}
                                  <span className="font-mono text-[11px] text-[var(--color-ink-muted)]">
                                    ({formatOsType(img.os_type)} · {img.size_gb} GiB)
                                  </span>
                                </span>
                                <span
                                  className="font-mono text-[11px] text-[var(--color-ink-muted)] shrink-0 whitespace-nowrap"
                                  title={img.external_id}
                                >
                                  {formatResourceId(img.external_id)}
                                </span>
                              </button>
                            );
                          })
                        )}
                      </div>
                    )}

                    {imageSource === 'manual' && (
                      <div className="grid grid-cols-1 md:grid-cols-[minmax(0,1fr)_160px] gap-3">
                        <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)] min-w-0">
                          <span>自定义镜像 ID</span>
                          <Input
                            id="wizard-manual-image-id"
                            name="manual_image_id"
                            size="md"
                            type="text"
                            aria-label="自定义镜像 ID"
                            value={manualImageId}
                            onChange={(e) => {
                              setManualImageId(e.target.value);
                            }}
                            placeholder="AMI ID / Azure URN / GCP 镜像路径"
                            className="font-mono font-normal w-full"
                          />
                        </label>
                        <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)] min-w-0">
                          <span>操作系统类型</span>
                          <Select
                            ariaLabel="操作系统类型"
                            size="md"
                            value={osType}
                            onChange={setOsType}
                            options={[
                              { value: 'linux', label: 'Linux' },
                              { value: 'windows', label: 'Windows' },
                            ]}
                            className="w-full font-normal"
                          />
                        </label>
                      </div>
                    )}

                    <div className="px-3 py-2 rounded-[8px] bg-[var(--color-ground)] border border-[var(--color-border)] flex items-center justify-between gap-3 text-[12px]">
                      <span className="text-[var(--color-ink-muted)] shrink-0 whitespace-nowrap">
                        已选镜像 ID
                      </span>
                      <span
                        className="font-mono text-[var(--color-ink)] truncate min-w-0"
                        title={imageId}
                      >
                        {formatResourceId(imageId) || '尚未选择'}
                      </span>
                    </div>
                  </div>
                </section>

                {/* SKU Selection Radio Table */}
                <section className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0">
                  <div className="min-h-[48px] px-4 py-2 border-b border-[var(--color-border)] flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-2.5">
                      <h2 className="text-[14px] font-medium text-[var(--color-ink)]">实例规格</h2>
                      {provider === 'google' && (
                        <div className="flex items-center gap-1.5">
                          <Select
                            ariaLabel="机型可用区"
                            size="sm"
                            mono
                            value={zoneId}
                            onChange={(nextZone) => {
                              setZoneId(nextZone);
                              setSelectedSkuName('');
                              setSkuPage(1);
                            }}
                            options={[
                              ...zoneOptions.map((z) => ({ value: z, label: z })),
                              { value: '__custom__', label: '手填可用区' },
                            ]}
                            className="min-w-[140px]"
                          />
                          {zoneId === '__custom__' && (
                            <Input
                              id="wizard-sku-custom-zone"
                              name="sku_custom_zone"
                              size="sm"
                              type="text"
                              aria-label="机型自定义可用区"
                              value={customZone}
                              onChange={(e) => {
                                setCustomZone(e.target.value);
                                setSelectedSkuName('');
                                setSkuPage(1);
                              }}
                              placeholder="例如 asia-east1-c"
                              className="w-32 font-mono"
                            />
                          )}
                        </div>
                      )}
                    </div>

                    <div className="flex flex-wrap items-center gap-2">
                      <SegmentedControl<'all' | '1' | '2' | '4' | '8plus'>
                        ariaLabel="按 CPU 核数筛选"
                        value={cpuFilter}
                        onChange={(next) => {
                          setCpuFilter(next);
                          setSkuPage(1);
                        }}
                        itemClassName="px-2"
                        options={[
                          { value: 'all', label: '全部' },
                          { value: '1', label: '1C' },
                          { value: '2', label: '2C' },
                          { value: '4', label: '4C' },
                          { value: '8plus', label: '8C+' },
                        ]}
                      />

                      <Input
                        id="wizard-sku-search"
                        name="sku_search"
                        size="sm"
                        leadingIcon={<Search size={14} strokeWidth={1.5} aria-hidden="true" />}
                        wrapperClassName="w-[160px]"
                        type="search"
                        value={skuSearch}
                        onChange={(e) => {
                          setSkuSearch(e.target.value);
                          setSkuPage(1);
                        }}
                        placeholder="搜索机型"
                        aria-label="搜索机型"
                        className="font-mono"
                      />

                      <Button
                        tone="secondary"
                        size="sm"
                        aria-pressed={skuSortMode === 'price_asc'}
                        disabled={!regionPricingQuery.data || manualSkuMode}
                        onClick={() => {
                          setSkuSortMode((prev) => (prev === 'price_asc' ? 'default' : 'price_asc'));
                          setSkuPage(1);
                        }}
                        className="aria-[pressed=true]:border-[var(--color-ink)] aria-[pressed=true]:bg-[var(--color-surface-selected)] aria-[pressed=true]:text-[var(--color-ink)]"
                      >
                        <ArrowUpDown size={14} strokeWidth={1.5} aria-hidden="true" />
                        <span>按价格排序</span>
                      </Button>

                      <Button
                        tone="secondary"
                        size="sm"
                        loading={skusQuery.isFetching}
                        onClick={() => setSkuRefreshTick((n) => n + 1)}
                      >
                        <RefreshCw size={14} strokeWidth={1.5} aria-hidden="true" />
                        <span>刷新</span>
                      </Button>

                      <Button
                        tone="ghost"
                        size="sm"
                        onClick={() => setManualSkuMode((v) => !v)}
                      >
                        {manualSkuMode ? '返回目录选择' : '手填规格'}
                      </Button>
                    </div>
                  </div>

                  {manualSkuMode ? (
                    <div className="p-4 grid grid-cols-1 sm:grid-cols-3 gap-3">
                      <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)] min-w-0">
                        <span>机型名称</span>
                        <Input
                          id="wizard-manual-sku-name"
                          name="manual_sku_name"
                          size="md"
                          type="text"
                          value={manualSkuName}
                          onChange={(e) => setManualSkuName(e.target.value)}
                          placeholder="如 custom-4-8192 / c7i.xlarge"
                          className="font-mono font-normal w-full"
                        />
                      </label>
                      <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)] min-w-0">
                        <span>vCPU 核数</span>
                        <Input
                          id="wizard-manual-vcpu"
                          name="manual_vcpu"
                          size="md"
                          type="number"
                          min={1}
                          value={manualVcpu}
                          onChange={(e) => setManualVcpu(e.target.value)}
                          className="font-mono font-normal tabular-nums w-full"
                        />
                      </label>
                      <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)] min-w-0">
                        <span>内存 (MiB)</span>
                        <Input
                          id="wizard-manual-memory-mb"
                          name="manual_memory_mb"
                          size="md"
                          type="number"
                          min={512}
                          step={512}
                          value={manualMemoryMb}
                          onChange={(e) => setManualMemoryMb(e.target.value)}
                          className="font-mono font-normal tabular-nums w-full"
                        />
                      </label>
                    </div>
                  ) : (
                    <>
                      {skusQuery.isLoading ? (
                        <TableSkeleton rows={5} columns={6} />
                      ) : pagedSkus.length === 0 ? (
                        <EmptyState
                          compact
                          icon={Server}
                          title="无匹配机型"
                          description={
                            skuSearch.trim() || cpuFilter !== 'all'
                              ? '可调整核数筛选或搜索关键词'
                              : '当前区域暂无可用机型目录，可点击右上角「手填规格」'
                          }
                        />
                      ) : (
                        <div
                          className="overflow-x-auto"
                          tabIndex={0}
                          role="region"
                          aria-label="实例规格列表"
                        >
                          <table className="w-full border-collapse">
                            <caption className="sr-only">实例规格与参考单价</caption>
                            <thead>
                              <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)] text-left text-[12px] font-medium text-[var(--color-ink-muted)]">
                                <th scope="col" className="py-2.5 pl-3 pr-1.5 w-8">
                                  <span className="sr-only">选择</span>
                                </th>
                                <th scope="col" className="py-2.5 px-2.5 whitespace-nowrap">机型</th>
                                <th scope="col" className="py-2.5 px-2.5 whitespace-nowrap">计算规格</th>
                                <th scope="col" className="py-2.5 px-2.5 whitespace-nowrap">系列 / 架构</th>
                                <th scope="col" className="py-2.5 px-2.5 whitespace-nowrap">可用区</th>
                                <th
                                  scope="col"
                                  aria-sort={skuSortMode === 'price_asc' ? 'ascending' : undefined}
                                  className="py-2.5 pl-2.5 pr-3 text-right whitespace-nowrap"
                                >
                                  参考单价 (USD)
                                </th>
                              </tr>
                            </thead>
                            <tbody>
                              {pagedSkus.map((sku) => {
                                const selected = selectedSkuName === sku.name;
                                const hourlyUsd = resolveComputeHourlyUsd(
                                  effectivePricing,
                                  sku.name,
                                  osType,
                                );
                                const isCellPriceLoading =
                                  hourlyUsd === null &&
                                  Boolean(accountId && regionId) &&
                                  regionPricingQuery.isLoading;
                                return (
                                  <tr
                                    key={`${sku.name}-${sku.zone_id ?? ''}`}
                                    onClick={() => setSelectedSkuName(sku.name)}
                                    className={[
                                      'border-b last:border-b-0 border-[var(--color-border)] text-[13px] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)]',
                                      selected
                                        ? 'bg-[var(--color-surface-selected)] shadow-[inset_3px_0_0_var(--color-ink)]'
                                        : 'hover:bg-[var(--color-surface-subtle)]',
                                    ].join(' ')}
                                  >
                                    <td className="py-3 pl-3 pr-1.5">
                                      <input
                                        id={`wizard-sku-${sku.name}-${sku.zone_id ?? 'region'}`}
                                        type="radio"
                                        name="wizard-sku"
                                        aria-label={`选择机型 ${sku.name}`}
                                        checked={selected}
                                        onChange={() => setSelectedSkuName(sku.name)}
                                        className="h-4 w-4 accent-[var(--color-ink)] cursor-pointer"
                                      />
                                    </td>
                                    <td
                                      className="py-3 px-2.5 font-mono font-medium text-[var(--color-ink)] whitespace-nowrap"
                                      title={sku.name}
                                    >
                                      <span className="block max-w-[152px] 2xl:max-w-[200px] truncate">
                                        {sku.name}
                                      </span>
                                    </td>
                                    <td className="py-3 px-2.5 font-mono tabular-nums whitespace-nowrap">
                                      {sku.vcpu} vCPU / {formatMemoryGiB(sku.memory_mb)}
                                    </td>
                                    <td
                                      className="py-3 px-2.5 text-[var(--color-ink-muted)] font-mono text-[12px] whitespace-nowrap"
                                      title={`${sku.instance_type_family || '—'} · ${sku.cpu_arch || 'x86_64'}`}
                                    >
                                      <span className="block max-w-[136px] 2xl:max-w-[180px] truncate">
                                        {sku.instance_type_family || '—'} · {sku.cpu_arch || 'x86_64'}
                                      </span>
                                    </td>
                                    <td
                                      className="py-3 px-2.5 text-[var(--color-ink-muted)] font-mono text-[12px] whitespace-nowrap"
                                      title={sku.zone_id || '区域级'}
                                    >
                                      <span className="block max-w-[96px] 2xl:max-w-[128px] truncate">
                                        {sku.zone_id || '区域级'}
                                      </span>
                                    </td>
                                    <td
                                      aria-busy={isCellPriceLoading || undefined}
                                      className="py-3 pl-2.5 pr-3 text-right font-mono tabular-nums whitespace-nowrap"
                                    >
                                      {hourlyUsd !== null ? (
                                        <div className="inline-flex flex-col items-end leading-tight">
                                          <span className="text-[13px] font-medium text-[var(--color-ink)]">
                                            {formatUsdHourly(hourlyUsd)}
                                          </span>
                                          <span className="text-[11px] text-[var(--color-ink-muted)] mt-0.5">
                                            约 {formatUsdMonthly(hourlyUsd * HOURS_PER_MONTH)}
                                          </span>
                                        </div>
                                      ) : isCellPriceLoading ? (
                                        <div
                                          aria-hidden="true"
                                          className="inline-flex flex-col items-end gap-1"
                                        >
                                          <span className="block h-3.5 w-16 rounded-[4px] bg-[var(--color-surface-subtle)]" />
                                          <span className="block h-3 w-12 rounded-[4px] bg-[var(--color-surface-subtle)]" />
                                        </div>
                                      ) : (
                                        <span className="text-[var(--color-ink-muted)]">—</span>
                                      )}
                                    </td>
                                  </tr>
                                );
                              })}
                            </tbody>
                          </table>
                        </div>
                      )}

                      <div className="px-4 py-3 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex flex-wrap items-center justify-between gap-3 text-[12px] text-[var(--color-ink-muted)]">
                        <span className="tabular-nums">
                          共 {filteredSkus.length} 款机型{skuScopeLabel ? ` (${skuScopeLabel})` : ''}
                        </span>
                        <div className="flex items-center gap-2">
                          <Button
                            tone="secondary"
                            size="sm"
                            disabled={clampedSkuPage <= 1}
                            onClick={() => setSkuPage((p) => Math.max(1, p - 1))}
                          >
                            上一页
                          </Button>
                          <span className="font-mono text-[12px] tabular-nums text-[var(--color-ink)] px-1">
                            {clampedSkuPage} / {totalSkuPages}
                          </span>
                          <Button
                            tone="secondary"
                            size="sm"
                            disabled={clampedSkuPage >= totalSkuPages}
                            onClick={() => setSkuPage((p) => Math.min(totalSkuPages, p + 1))}
                          >
                            下一页
                          </Button>
                        </div>
                      </div>
                    </>
                  )}

                  {mobileStepFooter}
                </section>
              </>
            )}

            {/* STEP 4: Storage Disks */}
            {step === 4 && (
              <section className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0">
                <div className="min-h-[48px] px-4 py-2 border-b border-[var(--color-border)] flex items-center justify-between gap-2">
                  <h2
                    ref={stepHeadingRef}
                    tabIndex={-1}
                    className="text-[14px] font-medium text-[var(--color-ink)] focus:outline-none"
                  >
                    存储磁盘
                  </h2>
                  <Button
                    tone="secondary"
                    size="sm"
                    onClick={() => {
                      const initialSize = defaultDataDiskSizeGb(provider);
                      setDataDisks((prev) => [
                        ...prev,
                        {
                          id: nextDiskDraftId,
                          disk_type: defaultDiskTypeForProvider(provider),
                          size_gb: initialSize,
                          size_input: String(initialSize),
                          name: '',
                        },
                      ]);
                      setNextDiskDraftId((id) => id + 1);
                    }}
                  >
                    <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
                    <span>添加数据盘</span>
                  </Button>
                </div>

                <div className="p-4 flex flex-col gap-5">
                  <div className="flex flex-col gap-3">
                    <div className="text-[12px] font-medium text-[var(--color-ink)]">系统盘配置</div>
                    <div
                      className={[
                        'grid grid-cols-1 gap-3 items-start',
                        showSystemDiskIops ? 'sm:grid-cols-3' : 'sm:grid-cols-2',
                      ].join(' ')}
                    >
                      <div className="flex flex-col gap-1.5 text-[12px] text-[var(--color-ink-secondary)] min-w-0">
                        <label htmlFor={systemDiskTypeSelectId}>磁盘类型</label>
                        <Select
                          id={systemDiskTypeSelectId}
                          ariaLabel="系统盘类型"
                          size="md"
                          mono
                          value={systemDiskType}
                          onChange={(nextType) => {
                            setSystemDiskType(nextType);
                            if (!supportsCustomDiskIops(provider, nextType)) {
                              setSystemDiskIops('');
                            }
                          }}
                          options={systemDiskOptionsForProvider(provider)}
                          className="w-full"
                        />
                      </div>

                      <div className="flex flex-col gap-1.5 text-[12px] text-[var(--color-ink-secondary)] min-w-0">
                        <label htmlFor={systemDiskSizeInputId}>容量 (GiB)</label>
                        <Input
                          id={systemDiskSizeInputId}
                          name="system_disk_size_gb"
                          size="md"
                          type="number"
                          min={effectiveMinSystemDiskSize}
                          value={systemDiskSizeDraft}
                          aria-describedby={systemDiskSizeHintId}
                          onChange={(e) => {
                            const raw = e.target.value;
                            systemDiskSizeTouchedRef.current = true;
                            setSystemDiskSizeTouched(true);
                            setSystemDiskSizeDraft(raw);
                            setSystemDiskSizeClampedFrom(null);
                            const parsed = Number.parseInt(raw, 10);
                            if (Number.isFinite(parsed) && parsed > 0) {
                              systemDiskSizeGbRef.current = parsed;
                              setSystemDiskSizeGb(parsed);
                            }
                          }}
                          onBlur={() => {
                            const parsed = Number.parseInt(systemDiskSizeDraft, 10);
                            if (!Number.isFinite(parsed) || parsed <= 0) {
                              systemDiskSizeGbRef.current = recommendedSystemDiskSize;
                              setSystemDiskSizeGb(recommendedSystemDiskSize);
                              setSystemDiskSizeDraft(String(recommendedSystemDiskSize));
                              setSystemDiskSizeClampedFrom(null);
                              return;
                            }
                            if (parsed < effectiveMinSystemDiskSize) {
                              systemDiskSizeGbRef.current = effectiveMinSystemDiskSize;
                              setSystemDiskSizeGb(effectiveMinSystemDiskSize);
                              setSystemDiskSizeDraft(String(effectiveMinSystemDiskSize));
                              setSystemDiskSizeClampedFrom(parsed);
                              return;
                            }
                            systemDiskSizeGbRef.current = parsed;
                            setSystemDiskSizeGb(parsed);
                            setSystemDiskSizeDraft(String(parsed));
                            setSystemDiskSizeClampedFrom(null);
                          }}
                          className="font-mono tabular-nums w-full"
                        />
                        <p
                          id={systemDiskSizeHintId}
                          className="m-0 text-[11px] leading-[16px] tabular-nums text-[var(--color-ink-muted)]"
                        >
                          {systemDiskSizeHintText}
                          {systemDiskSizeClampedFrom !== null
                            ? `（已调整为最小 ${effectiveMinSystemDiskSize} GiB）`
                            : ''}
                        </p>
                      </div>

                      {showSystemDiskIops && (
                        <div className="flex flex-col gap-1.5 text-[12px] text-[var(--color-ink-secondary)] min-w-0">
                          <label htmlFor={systemDiskIopsInputId}>预配置 IOPS（可选）</label>
                          <Input
                            id={systemDiskIopsInputId}
                            name="system_disk_iops"
                            size="md"
                            type="number"
                            min={100}
                            value={systemDiskIops}
                            onChange={(e) => setSystemDiskIops(e.target.value)}
                            placeholder="默认"
                            className="font-mono tabular-nums w-full"
                          />
                        </div>
                      )}
                    </div>
                  </div>

                  {dataDisks.length > 0 && (
                    <div className="flex flex-col gap-2">
                      <div className="text-[12px] font-medium tabular-nums text-[var(--color-ink)]">
                        附加数据盘 ({dataDisks.length})
                      </div>
                      {dataDisks.map((dd, idx) => {
                        const minDataSize = minDataDiskSizeGb(dd.disk_type);
                        const dataSizeHintId = `data-disk-size-hint-${dd.id}`;
                        return (
                          <div
                            key={dd.id}
                            className="rounded-[8px] border border-[var(--color-border)] bg-[var(--color-ground)] p-3 flex flex-col gap-1.5"
                          >
                            <div className="grid grid-cols-1 sm:grid-cols-[minmax(0,1fr)_110px_minmax(0,1fr)_auto] gap-2.5 items-end">
                              <div className="flex flex-col gap-1 text-[11px] text-[var(--color-ink-muted)] min-w-0">
                                <span aria-hidden="true">类型</span>
                                <Select
                                  ariaLabel={`数据盘 ${idx + 1} 类型`}
                                  size="sm"
                                  mono
                                  value={dd.disk_type}
                                  onChange={(nextType) =>
                                    setDataDisks((prev) =>
                                      prev.map((item) => {
                                        if (item.id !== dd.id) return item;
                                        const nextMin = minDataDiskSizeGb(nextType);
                                        const currentValid =
                                          Number.isFinite(item.size_gb) && item.size_gb > 0
                                            ? item.size_gb
                                            : defaultDataDiskSizeGb(provider);
                                        const nextSize = Math.max(nextMin, currentValid);
                                        return {
                                          ...item,
                                          disk_type: nextType,
                                          size_gb: nextSize,
                                          size_input: String(nextSize),
                                        };
                                      }),
                                    )
                                  }
                                  options={dataDiskOptionsForProvider(provider)}
                                  className="w-full"
                                />
                              </div>

                              <div className="flex flex-col gap-1 text-[11px] text-[var(--color-ink-muted)] min-w-0">
                                <span aria-hidden="true">容量 (GiB)</span>
                                <Input
                                  id={`wizard-data-disk-size-${dd.id}`}
                                  name={`data_disk_size_${dd.id}`}
                                  size="sm"
                                  type="number"
                                  min={minDataSize}
                                  aria-label={`数据盘 ${idx + 1} 容量`}
                                  aria-describedby={dd.disk_type === 'st1' ? dataSizeHintId : undefined}
                                  value={dd.size_input}
                                  onChange={(e) => {
                                    const raw = e.target.value;
                                    const parsed = Number.parseInt(raw, 10);
                                    setDataDisks((prev) =>
                                      prev.map((item) =>
                                        item.id === dd.id
                                          ? {
                                              ...item,
                                              size_input: raw,
                                              ...(Number.isFinite(parsed) && parsed > 0
                                                ? { size_gb: parsed }
                                                : {}),
                                            }
                                          : item,
                                      ),
                                    );
                                  }}
                                  onBlur={() => {
                                    const parsed = Number.parseInt(dd.size_input, 10);
                                    const fallback = defaultDataDiskSizeGb(provider);
                                    const nextSize = Math.max(
                                      minDataSize,
                                      Number.isFinite(parsed) && parsed > 0 ? parsed : fallback,
                                    );
                                    setDataDisks((prev) =>
                                      prev.map((item) =>
                                        item.id === dd.id
                                          ? {
                                              ...item,
                                              size_gb: nextSize,
                                              size_input: String(nextSize),
                                            }
                                          : item,
                                      ),
                                    );
                                  }}
                                  className="font-mono tabular-nums w-full"
                                />
                              </div>

                              <label className="flex flex-col gap-1 text-[11px] text-[var(--color-ink-muted)] min-w-0">
                                <span>盘名称（可选）</span>
                                <Input
                                  id={`wizard-data-disk-name-${dd.id}`}
                                  name={`data_disk_name_${dd.id}`}
                                  size="sm"
                                  type="text"
                                  value={dd.name}
                                  onChange={(e) =>
                                    setDataDisks((prev) =>
                                      prev.map((item) =>
                                        item.id === dd.id ? { ...item, name: e.target.value } : item,
                                      ),
                                    )
                                  }
                                  placeholder={`data-${idx + 1}`}
                                  className="font-mono w-full"
                                />
                              </label>

                              <Button
                                tone="ghost"
                                size="sm"
                                onClick={() => setDataDisks((prev) => prev.filter((d) => d.id !== dd.id))}
                                aria-label={`移除数据盘 ${idx + 1}`}
                                className="w-8 px-0 text-[var(--color-ink-muted)] hover:text-[var(--color-status-danger)] shrink-0"
                              >
                                <Trash2 size={14} strokeWidth={1.5} aria-hidden="true" />
                              </Button>
                            </div>
                            {dd.disk_type === 'st1' && (
                              <p
                                id={dataSizeHintId}
                                className="m-0 text-[11px] leading-[16px] text-[var(--color-ink-muted)]"
                              >
                                最小容量 125 GiB
                              </p>
                            )}
                          </div>
                        );
                      })}
                    </div>
                  )}
                </div>

                {mobileStepFooter}
              </section>
            )}

            {/* STEP 5: Login Credentials, Name & Tags */}
            {step === 5 && (
              <section className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0">
                <div className="min-h-[48px] px-4 py-2 border-b border-[var(--color-border)] flex items-center">
                  <h2
                    ref={stepHeadingRef}
                    tabIndex={-1}
                    className="text-[14px] font-medium text-[var(--color-ink)] focus:outline-none"
                  >
                    登录与标签
                  </h2>
                </div>

                <div className="p-4 flex flex-col gap-5">
                  <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
                    <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)] min-w-0">
                      <span className="inline-flex items-center gap-1.5">
                        <span>实例名称</span>
                        <span className="text-[11px] font-normal text-[var(--color-ink-muted)]">
                          必填
                        </span>
                      </span>
                      <Input
                        id="wizard-instance-name"
                        name="instance_name"
                        size="md"
                        required
                        type="text"
                        aria-label="实例名称"
                        value={instanceName}
                        onChange={(e) => setInstanceName(e.target.value)}
                        placeholder="例如 api-edge-sg-02"
                        className="font-mono font-normal w-full"
                      />
                    </label>

                    <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)] min-w-0">
                      <span>主机名 Hostname（可选）</span>
                      <Input
                        id="wizard-hostname"
                        name="hostname"
                        size="md"
                        type="text"
                        value={hostname}
                        onChange={(e) => setHostname(e.target.value)}
                        placeholder="默认与实例名称一致"
                        className="font-mono font-normal w-full"
                      />
                    </label>
                  </div>

                  {/* Login credentials */}
                  <div className="flex flex-col gap-3 rounded-[8px] border border-[var(--color-border)] bg-[var(--color-ground)] p-4">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="text-[12px] font-medium text-[var(--color-ink)]">登录认证方式</span>
                      <SegmentedControl<'credential' | 'public_key' | 'password'>
                        ariaLabel="登录认证方式"
                        value={authMode}
                        onChange={(next) => {
                          setAuthMode(next);
                          setConfirmPassword('');
                          setConfirmPasswordTouched(false);
                          setShowPassword(false);
                        }}
                        options={[
                          { value: 'credential', label: '托管 SSH 凭据' },
                          { value: 'public_key', label: '粘贴公钥' },
                          { value: 'password', label: '设置密码' },
                        ]}
                      />
                    </div>

                    <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
                      {authMode === 'credential' && (
                        <label className="flex flex-col gap-1.5 text-[12px] text-[var(--color-ink-secondary)] min-w-0">
                          <span>托管 SSH 凭据</span>
                          <Select
                            ariaLabel="托管 SSH 凭据"
                            size="md"
                            value={sshCredentialId}
                            onChange={setSshCredentialId}
                            options={[
                              { value: '', label: '选择托管凭据' },
                              ...keyCredentials.map((c) => ({
                                value: c.id,
                                label: `${c.name} (${c.username} · ${c.auth_type})`,
                              })),
                            ]}
                            className="w-full"
                          />
                        </label>
                      )}

                      <label className="flex flex-col gap-1.5 text-[12px] text-[var(--color-ink-secondary)] min-w-0">
                        <span>初始登录用户名（可选）</span>
                        <Input
                          id="wizard-login-username"
                          name="login_username"
                          size="md"
                          type="text"
                          value={loginUsername}
                          onChange={(e) => setLoginUsername(e.target.value)}
                          placeholder="留空沿用凭据或镜像默认"
                          className="font-mono w-full"
                        />
                      </label>
                    </div>

                    {authMode === 'public_key' && (
                      <textarea
                        id="wizard-public-key"
                        name="public_key"
                        rows={3}
                        aria-label="SSH 公钥"
                        value={publicKey}
                        onChange={(e) => setPublicKey(e.target.value)}
                        placeholder="ssh-ed25519 AAAA..."
                        className="p-2.5 rounded-[8px] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-xs)] font-mono text-[13px] text-[var(--color-ink)] placeholder:text-[var(--color-ink-muted)] hover:border-[var(--color-border-strong)] focus:border-[var(--color-ink)] min-w-0 w-full transition-colors duration-150 ease-[var(--ease-out)]"
                      />
                    )}

                    {authMode === 'password' && (
                      <div className="flex flex-col gap-2.5">
                        <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
                          <div className="flex flex-col gap-1.5 text-[12px] text-[var(--color-ink-secondary)] min-w-0">
                            <label htmlFor={passwordInputId}>实例初始密码</label>
                            <div className="relative flex items-center">
                              <Input
                                id={passwordInputId}
                                name="password"
                                size="md"
                                type={showPassword ? 'text' : 'password'}
                                autoComplete="new-password"
                                value={password}
                                onChange={(e) => setPassword(e.target.value)}
                                placeholder="输入密码"
                                className="w-full pr-11 font-mono"
                              />
                              <button
                                type="button"
                                onClick={() => setShowPassword((prev) => !prev)}
                                aria-label={showPassword ? '隐藏密码' : '显示密码'}
                                aria-pressed={showPassword}
                                className="absolute right-2.5 px-1 rounded-[4px] text-[11px] text-[var(--color-ink-muted)] hover:text-[var(--color-ink)] cursor-pointer"
                              >
                                {showPassword ? '隐藏' : '显示'}
                              </button>
                            </div>
                          </div>

                          <div className="flex flex-col gap-1.5 text-[12px] text-[var(--color-ink-secondary)] min-w-0">
                            <label htmlFor={confirmPasswordInputId}>确认登录密码</label>
                            <Input
                              id={confirmPasswordInputId}
                              name="confirm_password"
                              size="md"
                              type={showPassword ? 'text' : 'password'}
                              autoComplete="new-password"
                              aria-invalid={showPasswordMismatch || undefined}
                              aria-describedby={showPasswordMismatch ? confirmMismatchId : undefined}
                              value={confirmPassword}
                              onChange={(e) => setConfirmPassword(e.target.value)}
                              onBlur={() => setConfirmPasswordTouched(true)}
                              placeholder="再次输入密码"
                              className="font-mono w-full"
                            />
                          </div>
                        </div>

                        {showPasswordMismatch && (
                          <div
                            id={confirmMismatchId}
                            className="text-[11px] text-[var(--color-status-danger)]"
                          >
                            两次输入的登录密码不一致
                          </div>
                        )}

                        <PasswordRuleList
                          layout="row"
                          rules={[
                            { key: 'length', satisfied: vmPwCheck.lengthOk, label: '12–72 位' },
                            {
                              key: 'categories',
                              satisfied: vmPwCheck.categoriesOk,
                              label: '大/小写字母、数字、特殊字符中至少 3 类',
                            },
                            { key: 'match', satisfied: vmPwMatch, label: '两次密码输入一致' },
                          ]}
                        />
                      </div>
                    )}
                  </div>

                  {/* Tags */}
                  <div className="flex flex-col gap-2">
                    <div className="flex items-center justify-between gap-2">
                      <span className="text-[12px] font-medium text-[var(--color-ink)]">云端标签</span>
                      <Button
                        tone="ghost"
                        size="sm"
                        onClick={() => {
                          setTagRows((prev) => [...prev, { id: nextTagId, key: '', value: '' }]);
                          setNextTagId((id) => id + 1);
                        }}
                      >
                        <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
                        <span>添加标签</span>
                      </Button>
                    </div>

                    {tagRows.map((row, idx) => (
                      <div key={row.id} className="flex items-center gap-2 min-w-0">
                        <Input
                          id={`wizard-tag-key-${row.id}`}
                          name={`tag_key_${row.id}`}
                          size="sm"
                          type="text"
                          value={row.key}
                          onChange={(e) =>
                            setTagRows((prev) =>
                              prev.map((r) => (r.id === row.id ? { ...r, key: e.target.value } : r)),
                            )
                          }
                          placeholder="键（如 env）"
                          aria-label={`标签键 ${idx + 1}`}
                          className="flex-1 min-w-0 font-mono"
                        />
                        <span className="font-mono text-[12px] text-[var(--color-ink-muted)] shrink-0">
                          =
                        </span>
                        <Input
                          id={`wizard-tag-value-${row.id}`}
                          name={`tag_value_${row.id}`}
                          size="sm"
                          type="text"
                          value={row.value}
                          onChange={(e) =>
                            setTagRows((prev) =>
                              prev.map((r) => (r.id === row.id ? { ...r, value: e.target.value } : r)),
                            )
                          }
                          placeholder="值（如 prod）"
                          aria-label={`标签值 ${idx + 1}`}
                          className="flex-1 min-w-0 font-mono"
                        />
                        <Button
                          tone="ghost"
                          size="sm"
                          onClick={() =>
                            setTagRows((prev) =>
                              prev.length <= 1
                                ? [{ id: prev[0].id, key: '', value: '' }]
                                : prev.filter((r) => r.id !== row.id),
                            )
                          }
                          aria-label={`移除标签 ${idx + 1}`}
                          className="w-8 px-0 text-[var(--color-ink-muted)] hover:text-[var(--color-status-danger)] shrink-0"
                        >
                          <Trash2 size={14} strokeWidth={1.5} aria-hidden="true" />
                        </Button>
                      </div>
                    ))}
                  </div>

                  <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)] min-w-0">
                    <span>备注描述（可选）</span>
                    <Input
                      id="wizard-description"
                      name="description"
                      size="md"
                      type="text"
                      value={description}
                      onChange={(e) => setDescription(e.target.value)}
                      placeholder="实例用途说明"
                      className="font-normal w-full"
                    />
                  </label>
                </div>

                {mobileStepFooter}
              </section>
            )}
          </div>

          {/* Sticky Right Live Configuration Summary & Submit Card */}
          <aside
            aria-label="配置摘要"
            className="xl:sticky xl:top-6 xl:max-h-[calc(100dvh-96px)] flex flex-col bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0"
          >
            <div className="min-h-[48px] px-4 py-2 border-b border-[var(--color-border)] flex items-center justify-between gap-2 shrink-0">
              <h2 className="text-[14px] font-medium text-[var(--color-ink)]">配置摘要</h2>
              {selectedAccount && <ProviderMark provider={selectedAccount.provider} />}
            </div>

            <div className="px-4 py-1 divide-y divide-[var(--color-border)] text-[12px] flex-1 min-h-0 overflow-y-auto">
              <div className="py-1.5 flex items-center justify-between gap-3">
                <span className="text-[var(--color-ink-muted)] shrink-0 whitespace-nowrap">账号</span>
                <span
                  className={[
                    'font-mono truncate min-w-0 text-right',
                    hasAccountSummary
                      ? 'font-medium text-[var(--color-ink)]'
                      : 'font-normal text-[var(--color-ink-muted)]',
                  ].join(' ')}
                  title={selectedAccount?.name || '待选择账号'}
                >
                  {selectedAccount?.name || '待选择账号'}
                </span>
              </div>
              <div className="py-1.5 flex items-center justify-between gap-3">
                <span className="text-[var(--color-ink-muted)] shrink-0 whitespace-nowrap">
                  区域 / 可用区
                </span>
                <span
                  className={[
                    'font-mono truncate min-w-0 text-right',
                    hasRegionZoneSummary
                      ? 'font-medium text-[var(--color-ink)]'
                      : 'font-normal text-[var(--color-ink-muted)]',
                  ].join(' ')}
                  title={formatRegionZone(regionId, effectiveZoneId)}
                >
                  {formatRegionZone(regionId, effectiveZoneId)}
                </span>
              </div>
              {provider === 'azure' && (
                <div className="py-1.5 flex items-center justify-between gap-3">
                  <span className="text-[var(--color-ink-muted)] shrink-0 whitespace-nowrap">
                    资源组
                  </span>
                  <span
                    className="font-mono font-medium text-[var(--color-ink)] truncate min-w-0 text-right"
                    title={azureRgSummaryText}
                  >
                    {azureRgSummaryText}
                  </span>
                </div>
              )}
              <div className="py-1.5 flex items-center justify-between gap-3">
                <span className="text-[var(--color-ink-muted)] shrink-0 whitespace-nowrap">网络</span>
                <span
                  className="font-mono font-medium text-[var(--color-ink)] min-w-0 text-right truncate"
                  title={
                    isAzureDedicated
                      ? '专属组自动新建独立 VNet/子网'
                      : subnetExternalId
                        ? `${vpcExternalId || '默认'} / ${subnetExternalId}`
                        : vpcExternalId || '默认'
                  }
                >
                  {isAzureDedicated ? (
                    '专属组自动新建'
                  ) : (
                    <>
                      {selectedVpc?.name || formatResourceId(vpcExternalId) || '默认'}
                      {subnetExternalId ? ` / ${formatResourceId(subnetExternalId)}` : ''}
                    </>
                  )}
                </span>
              </div>
              <div className="py-1.5 flex items-center justify-between gap-3">
                <span className="text-[var(--color-ink-muted)] shrink-0 whitespace-nowrap">
                  安全组
                </span>
                <span
                  className="font-mono font-medium text-[var(--color-ink)] min-w-0 text-right truncate"
                  title={
                    isAzureDedicated
                      ? allocatePublicIp
                        ? '单机专属安全组（自动创建）'
                        : '自动创建'
                      : sgSummaryNames.length > 0
                        ? sgSummaryNames.join(', ')
                        : '默认'
                  }
                >
                  {isAzureDedicated
                    ? allocatePublicIp
                      ? '单机专属安全组'
                      : '自动创建'
                    : sgSummaryNames.length > 0
                      ? sgSummaryNames.join(', ')
                      : '默认'}
                </span>
              </div>
              <div className="py-1.5 flex items-center justify-between gap-3">
                <span className="text-[var(--color-ink-muted)] shrink-0 whitespace-nowrap">
                  公网 IP
                </span>
                <span
                  className="font-medium text-[var(--color-ink)] min-w-0 text-right truncate"
                  title={allocatePublicIp ? '自动分配' : '仅内网'}
                >
                  {allocatePublicIp ? '自动分配' : '仅内网'}
                </span>
              </div>
              <div className="py-1.5 flex items-center justify-between gap-3">
                <span className="text-[var(--color-ink-muted)] shrink-0 whitespace-nowrap">
                  系统镜像
                </span>
                <span
                  className={[
                    'font-mono min-w-0 text-right truncate',
                    hasImageSummary
                      ? 'font-medium text-[var(--color-ink)]'
                      : 'font-normal text-[var(--color-ink-muted)]',
                  ].join(' ')}
                  title={imageId || imageLabel || '未选择'}
                >
                  {imageLabel || formatResourceId(imageId) || '未选择'}
                </span>
              </div>
              <div className="py-1.5 flex items-center justify-between gap-3">
                <span className="text-[var(--color-ink-muted)] shrink-0 whitespace-nowrap">
                  实例规格
                </span>
                <span
                  className={[
                    'font-mono truncate min-w-0 text-right',
                    hasSkuSummary
                      ? 'font-medium text-[var(--color-ink)]'
                      : 'font-normal text-[var(--color-ink-muted)]',
                  ].join(' ')}
                  title={chosenSkuDisplay || '未选择'}
                >
                  {chosenSkuDisplay || '未选择'}
                </span>
              </div>
              <div className="py-1.5 flex items-center justify-between gap-3">
                <span className="text-[var(--color-ink-muted)] shrink-0 whitespace-nowrap">
                  存储磁盘
                </span>
                <span
                  className={[
                    'font-mono tabular-nums truncate min-w-0 text-right',
                    hasDiskSummary
                      ? 'font-medium text-[var(--color-ink)]'
                      : 'font-normal text-[var(--color-ink-muted)]',
                  ].join(' ')}
                  title={summaryDiskText}
                >
                  {summaryDiskText}
                </span>
              </div>
              <div className="py-1.5 flex items-center justify-between gap-3">
                <span className="text-[var(--color-ink-muted)] shrink-0 whitespace-nowrap">
                  实例名称
                </span>
                <span
                  className={[
                    'font-mono truncate min-w-0 text-right',
                    hasInstanceNameSummary
                      ? 'font-medium text-[var(--color-ink)]'
                      : 'font-normal text-[var(--color-ink-muted)]',
                  ].join(' ')}
                  title={instanceName.trim() || '未填写'}
                >
                  {instanceName.trim() || '未填写'}
                </span>
              </div>
              <div className="py-1.5 flex items-center justify-between gap-3">
                <span className="text-[var(--color-ink-muted)] shrink-0 whitespace-nowrap">
                  登录方式
                </span>
                <span
                  className={[
                    'truncate min-w-0 text-right',
                    hasLoginSummary
                      ? 'font-medium text-[var(--color-ink)]'
                      : 'font-normal text-[var(--color-ink-muted)]',
                  ].join(' ')}
                  title={loginSummary}
                >
                  {loginSummary}
                </span>
              </div>
            </div>

            <div className="px-4 py-3 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex flex-col gap-2.5 shrink-0">
              {selectedAccount && regionId ? (
                <div className="flex flex-col gap-1.5">
                  <div className="flex items-start justify-between gap-3">
                    <div className="flex flex-col gap-0.5 min-w-0">
                      <span className="text-[12px] font-medium text-[var(--color-ink)] leading-4">
                        预估总价 (USD)
                      </span>
                      <span className="text-[11px] text-[var(--color-ink-muted)] leading-3.5">
                        按量计费
                      </span>
                    </div>
                    {isSummaryPricingLoading ? (
                      <div
                        role="status"
                        aria-busy="true"
                        className="flex flex-col items-end gap-1"
                      >
                        <span className="sr-only">加载预估总价…</span>
                        <span
                          aria-hidden="true"
                          className="block h-4 w-24 rounded-[4px] bg-[var(--color-surface-subtle)]"
                        />
                        <span
                          aria-hidden="true"
                          className="block h-3 w-16 rounded-[4px] bg-[var(--color-surface-subtle)]"
                        />
                      </div>
                    ) : (
                      <div className="flex flex-col items-end font-mono tabular-nums leading-tight text-right">
                        <span className="text-[14px] font-semibold text-[var(--color-ink)]">
                          {costEstimate.totalMonthlyUsd !== null
                            ? `约 ${formatUsdMonthly(costEstimate.totalMonthlyUsd)}`
                            : '—'}
                        </span>
                        <span className="text-[11px] text-[var(--color-ink-muted)] mt-0.5">
                          {formatUsdHourly(costEstimate.totalHourlyUsd)}
                        </span>
                      </div>
                    )}
                  </div>

                  {!isSummaryPricingLoading && (
                    <div className="flex flex-col gap-0.5 text-[11px] leading-4 text-[var(--color-ink-secondary)]">
                      <div className="flex items-center justify-between gap-2">
                        <span className="truncate">
                          计算规格 ({isWindowsOs(osType) ? 'Windows' : 'Linux'})
                        </span>
                        <span className="font-mono tabular-nums text-[var(--color-ink)] shrink-0">
                          {costEstimate.computeMonthlyUsd !== null
                            ? formatUsdMonthly(costEstimate.computeMonthlyUsd)
                            : chosenSku
                              ? '—'
                              : '未选规格'}
                        </span>
                      </div>

                      <div className="flex items-center justify-between gap-2">
                        <span className="truncate">
                          系统盘 (
                          {costEstimate.systemDisk.matchedTier
                            ? `${costEstimate.systemDisk.matchedTier} · ${costEstimate.systemDisk.sizeGb} GiB`
                            : `${costEstimate.systemDisk.sizeGb} GiB`}
                          )
                        </span>
                        <span className="font-mono tabular-nums text-[var(--color-ink)] shrink-0">
                          {formatUsdMonthly(costEstimate.systemDisk.monthlyUsd)}
                        </span>
                      </div>

                      {costEstimate.dataDisks.length > 0 && (
                        <div className="flex items-center justify-between gap-2">
                          <span className="truncate">
                            {costEstimate.dataDisks.length === 1
                              ? `数据盘 (${
                                  costEstimate.dataDisks[0].matchedTier
                                    ? `${costEstimate.dataDisks[0].matchedTier} · ${costEstimate.dataDisks[0].sizeGb} GiB`
                                    : `${costEstimate.dataDisks[0].sizeGb} GiB`
                                })`
                              : `数据盘 (${costEstimate.dataDisks.length} 块)`}
                          </span>
                          <span className="font-mono tabular-nums text-[var(--color-ink)] shrink-0">
                            {formatUsdMonthly(costEstimate.dataDisksMonthlyUsd)}
                          </span>
                        </div>
                      )}

                      {allocatePublicIp && (
                        <div className="flex items-center justify-between gap-2">
                          <span className="truncate">公网 IP (IPv4)</span>
                          <span className="font-mono tabular-nums text-[var(--color-ink)] shrink-0">
                            {formatUsdMonthly(costEstimate.publicIpMonthlyUsd)}
                          </span>
                        </div>
                      )}
                    </div>
                  )}

                  {(() => {
                    const effectiveMissingLabels = chosenSku
                      ? costEstimate.missingLabels
                      : costEstimate.missingLabels.filter((label) => label !== '计算规格');
                    const showPartialNote =
                      !isSummaryPricingLoading &&
                      (effectiveMissingLabels.length > 0 || Boolean(effectivePricing?.partial));
                    if (!showPartialNote) return null;
                    return (
                      <div
                        role="note"
                        className="rounded-[6px] border border-[var(--color-border)] bg-[var(--color-surface)] px-2 py-1 text-[11px] leading-4 text-[var(--color-ink-secondary)] flex items-start gap-1.5"
                      >
                        <Info
                          size={14}
                          strokeWidth={1.5}
                          aria-hidden="true"
                          className="mt-0.5 shrink-0 text-[var(--color-ink-muted)]"
                        />
                        <span>
                          {effectiveMissingLabels.length > 0
                            ? `部分项暂无报价（${effectiveMissingLabels.join('、')}）`
                            : '部分项暂无报价'}
                        </span>
                      </div>
                    );
                  })()}

                  <p className="m-0 text-[11px] leading-4 text-[var(--color-ink-muted)]">
                    官方按量参考价，不含流量费与企业折扣
                  </p>
                </div>
              ) : (
                <div className="flex items-center justify-between text-[12px]">
                  <span className="text-[var(--color-ink-muted)]">计费方式</span>
                  <span className="font-semibold text-[var(--color-ink)]">按量计费</span>
                </div>
              )}

              {submitError && (
                <div
                  role="alert"
                  className="rounded-[6px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-2.5 py-2 text-[12px] text-[var(--color-status-danger)]"
                >
                  {submitError}
                </div>
              )}

              <div className="grid grid-cols-2 gap-2">
                <Button
                  tone="secondary"
                  disabled={step === 1 || createMutation.isPending}
                  onClick={() => setStep((s) => Math.max(1, s - 1) as WizardStep)}
                >
                  上一步
                </Button>
                {step < 5 ? (
                  <Button
                    tone="primary"
                    disabled={createMutation.isPending}
                    onClick={() => setStep((s) => Math.min(5, s + 1) as WizardStep)}
                  >
                    下一步
                  </Button>
                ) : (
                  <Button
                    tone="primary"
                    loading={createMutation.isPending}
                    onClick={handleSubmitCreate}
                  >
                    提交创建
                  </Button>
                )}
              </div>
            </div>
          </aside>
        </div>
      </PageBody>
    </>
  );
}
