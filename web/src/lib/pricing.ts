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

import type { CloudProvider } from './capabilities';

export const HOURS_PER_MONTH = 730;

/** Hourly on-demand USD rates for a VM SKU keyed by OS type. */
export interface ComputeSkuPrice {
  linux_hourly_usd?: number;
  windows_hourly_usd?: number;
}

/** Fixed monthly USD tier for tiered managed disks (e.g. Azure Managed Disks). */
export interface DiskTierPrice {
  name: string;
  max_size_gb: number;
  monthly_usd: number;
}

/** USD pricing definition for a disk type in per-GiB or tiered mode. */
export interface DiskTypePricing {
  mode: 'per_gb_month' | 'tier_month';
  monthly_per_gb_usd?: number;
  iops_monthly_per_unit_usd?: number;
  free_iops_baseline?: number;
  tiers?: DiskTierPrice[];
}

/** Compact region USD pricing catalog returned by `/api/v1/metadata/pricing`. */
export interface RegionPricing {
  provider: CloudProvider;
  region_id: string;
  currency: string;
  source: string;
  fetched_at: string;
  partial?: boolean;
  compute: Record<string, ComputeSkuPrice>;
  disks: Record<string, DiskTypePricing>;
  public_ip_hourly_usd?: number;
}

/** Input specification for estimating a single disk's monthly USD cost. */
export interface DiskCostInput {
  diskType: string;
  sizeGb: number;
  iops?: number;
}

/** Estimated monthly USD cost breakdown for a single disk. */
export interface DiskCostBreakdown {
  diskType: string;
  sizeGb: number;
  monthlyUsd: number | null;
  matchedTier?: string;
}

/** Inputs required to estimate the total hourly and monthly USD cost of a VM. */
export interface VmCostEstimateInput {
  pricing: RegionPricing | undefined;
  skuName: string;
  osType?: string;
  systemDisk: DiskCostInput;
  dataDisks?: DiskCostInput[];
  allocatePublicIp?: boolean;
}

/** Structured USD cost estimate breakdown for a VM configuration. */
export interface VmCostEstimate {
  computeHourlyUsd: number | null;
  computeMonthlyUsd: number | null;
  systemDisk: DiskCostBreakdown;
  dataDisks: DiskCostBreakdown[];
  dataDisksMonthlyUsd: number | null;
  publicIpHourlyUsd: number | null;
  publicIpMonthlyUsd: number | null;
  totalHourlyUsd: number | null;
  totalMonthlyUsd: number | null;
  hasMissingItems: boolean;
  missingLabels: string[];
}

const USD_TWO_DECIMALS = new Intl.NumberFormat('en-US', {
  minimumFractionDigits: 2,
  maximumFractionDigits: 2,
});

function isValidNonNegative(value: unknown): value is number {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0;
}

function lookupCaseInsensitive<T>(
  map: Record<string, T> | undefined,
  rawKey: string,
): T | undefined {
  if (!map || !rawKey) return undefined;
  if (Object.prototype.hasOwnProperty.call(map, rawKey)) {
    return map[rawKey];
  }
  const trimmed = rawKey.trim();
  if (!trimmed) return undefined;
  if (trimmed !== rawKey && Object.prototype.hasOwnProperty.call(map, trimmed)) {
    return map[trimmed];
  }
  const lower = trimmed.toLowerCase();
  for (const [key, value] of Object.entries(map)) {
    if (key.trim().toLowerCase() === lower) {
      return value;
    }
  }
  return undefined;
}

/**
 * Resolves the on-demand hourly USD rate for a compute SKU and OS type,
 * falling back to case-insensitive SKU matching when exact key lookup misses.
 */
export function resolveComputeHourlyUsd(
  pricing: RegionPricing | undefined,
  skuName: string,
  osType?: string,
): number | null {
  const skuPrice = lookupCaseInsensitive(pricing?.compute, skuName);
  if (!skuPrice) return null;

  const isWindows = (osType ?? '').trim().toLowerCase().includes('windows');
  const rate = isWindows ? skuPrice.windows_hourly_usd : skuPrice.linux_hourly_usd;
  return isValidNonNegative(rate) ? rate : null;
}

/**
 * Estimates the monthly USD cost of a disk in either `tier_month` (Azure)
 * or `per_gb_month` (AWS/GCP) mode.
 */
export function estimateDiskMonthlyUsd(
  pricing: RegionPricing | undefined,
  diskType: string,
  sizeGb: number,
  customIops?: number,
): { monthlyUsd: number | null; matchedTier?: string } {
  if (!pricing || !Number.isFinite(sizeGb) || sizeGb <= 0) {
    return { monthlyUsd: null };
  }
  const diskPricing = lookupCaseInsensitive(pricing.disks, diskType);
  if (!diskPricing) {
    return { monthlyUsd: null };
  }

  if (diskPricing.mode === 'tier_month') {
    const validTiers = (diskPricing.tiers ?? [])
      .filter(
        (tier) =>
          isValidNonNegative(tier.max_size_gb) &&
          tier.max_size_gb > 0 &&
          isValidNonNegative(tier.monthly_usd),
      )
      .sort((a, b) => a.max_size_gb - b.max_size_gb);

    const matched = validTiers.find((tier) => tier.max_size_gb >= sizeGb);
    if (!matched) {
      return { monthlyUsd: null };
    }
    return { monthlyUsd: matched.monthly_usd, matchedTier: matched.name };
  }

  if (diskPricing.mode === 'per_gb_month') {
    if (!isValidNonNegative(diskPricing.monthly_per_gb_usd)) {
      return { monthlyUsd: null };
    }
    let monthlyUsd = sizeGb * diskPricing.monthly_per_gb_usd;
    const effectiveIops = isValidNonNegative(customIops) ? customIops : 0;
    const freeBaseline = isValidNonNegative(diskPricing.free_iops_baseline)
      ? diskPricing.free_iops_baseline
      : 0;
    const billableIops = Math.max(0, effectiveIops - freeBaseline);
    if (billableIops > 0 && isValidNonNegative(diskPricing.iops_monthly_per_unit_usd)) {
      monthlyUsd += billableIops * diskPricing.iops_monthly_per_unit_usd;
    }
    return isValidNonNegative(monthlyUsd) ? { monthlyUsd } : { monthlyUsd: null };
  }

  return { monthlyUsd: null };
}

function buildDiskBreakdown(
  pricing: RegionPricing | undefined,
  disk: DiskCostInput,
): DiskCostBreakdown {
  const result = estimateDiskMonthlyUsd(pricing, disk.diskType, disk.sizeGb, disk.iops);
  return {
    diskType: disk.diskType,
    sizeGb: disk.sizeGb,
    monthlyUsd: result.monthlyUsd,
    ...(result.matchedTier ? { matchedTier: result.matchedTier } : {}),
  };
}

/**
 * Estimates total hourly and monthly USD costs for a VM configuration,
 * tracking missing quotes without blocking partial totals.
 */
export function estimateVmCost(input: VmCostEstimateInput): VmCostEstimate {
  const missingLabels: string[] = [];
  let pricedCount = 0;
  let monthlySum = 0;
  let hourlySum = 0;

  const computeHourlyUsd = resolveComputeHourlyUsd(input.pricing, input.skuName, input.osType);
  const computeMonthlyUsd =
    computeHourlyUsd !== null ? computeHourlyUsd * HOURS_PER_MONTH : null;
  if (computeHourlyUsd !== null && computeMonthlyUsd !== null) {
    pricedCount += 1;
    hourlySum += computeHourlyUsd;
    monthlySum += computeMonthlyUsd;
  } else {
    missingLabels.push('计算规格');
  }

  const systemDisk = buildDiskBreakdown(input.pricing, input.systemDisk);
  if (systemDisk.monthlyUsd !== null) {
    pricedCount += 1;
    monthlySum += systemDisk.monthlyUsd;
    hourlySum += systemDisk.monthlyUsd / HOURS_PER_MONTH;
  } else {
    missingLabels.push('系统盘');
  }

  const rawDataDisks = input.dataDisks ?? [];
  const dataDisks: DiskCostBreakdown[] = [];
  let pricedDataDiskSum = 0;
  let hasPricedDataDisk = false;

  rawDataDisks.forEach((disk, index) => {
    const breakdown = buildDiskBreakdown(input.pricing, disk);
    dataDisks.push(breakdown);
    if (breakdown.monthlyUsd !== null) {
      pricedCount += 1;
      hasPricedDataDisk = true;
      pricedDataDiskSum += breakdown.monthlyUsd;
      monthlySum += breakdown.monthlyUsd;
      hourlySum += breakdown.monthlyUsd / HOURS_PER_MONTH;
    } else {
      missingLabels.push(rawDataDisks.length === 1 ? '数据盘' : `数据盘 ${index + 1}`);
    }
  });

  const dataDisksMonthlyUsd =
    rawDataDisks.length === 0 ? 0 : hasPricedDataDisk ? pricedDataDiskSum : null;

  let publicIpHourlyUsd: number | null = 0;
  let publicIpMonthlyUsd: number | null = 0;
  if (input.allocatePublicIp) {
    const rawIpHourly = input.pricing?.public_ip_hourly_usd;
    if (isValidNonNegative(rawIpHourly)) {
      publicIpHourlyUsd = rawIpHourly;
      publicIpMonthlyUsd = rawIpHourly * HOURS_PER_MONTH;
      pricedCount += 1;
      hourlySum += publicIpHourlyUsd;
      monthlySum += publicIpMonthlyUsd;
    } else {
      publicIpHourlyUsd = null;
      publicIpMonthlyUsd = null;
      missingLabels.push('公网 IP');
    }
  }

  return {
    computeHourlyUsd,
    computeMonthlyUsd,
    systemDisk,
    dataDisks,
    dataDisksMonthlyUsd,
    publicIpHourlyUsd,
    publicIpMonthlyUsd,
    totalHourlyUsd: pricedCount > 0 ? hourlySum : null,
    totalMonthlyUsd: pricedCount > 0 ? monthlySum : null,
    hasMissingItems: missingLabels.length > 0,
    missingLabels,
  };
}

/** Formats an hourly USD rate (e.g. `$0.0123/时`, `$1.25/时`, `—`). */
export function formatUsdHourly(hourlyUsd: number | null): string {
  if (!isValidNonNegative(hourlyUsd)) {
    return '—';
  }
  const normalized = hourlyUsd === 0 ? 0 : hourlyUsd;
  if (normalized === 0 || normalized >= 1) {
    return `$${USD_TWO_DECIMALS.format(normalized)}/时`;
  }
  return `$${normalized.toFixed(4)}/时`;
}

/** Formats a monthly USD amount (e.g. `$8.98/月`, `$0.00/月`, `—`). */
export function formatUsdMonthly(monthlyUsd: number | null): string {
  if (!isValidNonNegative(monthlyUsd)) {
    return '—';
  }
  const normalized = monthlyUsd === 0 ? 0 : monthlyUsd;
  return `$${USD_TWO_DECIMALS.format(normalized)}/月`;
}
