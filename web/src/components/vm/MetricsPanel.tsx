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

import { useQuery } from '@tanstack/react-query';
import { RefreshCw } from 'lucide-react';
import { useId, useMemo, useState } from 'react';
import {
  Area,
  AreaChart,
  CartesianGrid,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts';
import { ApiError, apiFetch } from '../../lib/api';
import type { CloudProvider } from '../../lib/capabilities';
import { formatDateTime } from '../../lib/format';
import { Button } from '../ui/Button';
import { SegmentedControl } from '../ui/SegmentedControl';

export type MetricsWindow = '1h' | '6h' | '24h' | '7d';
export type MetricTabKey =
  | 'cpu'
  | 'network'
  | 'disk_throughput'
  | 'disk_iops'
  | 'mem'
  | 'disk_usage';

export interface MetricPoint {
  timestamp: string;
  value: number;
  tags?: Record<string, string>;
}

export interface MetricSeries {
  name: string;
  unit: string;
  points: MetricPoint[];
}

export interface VMMetricsResponse {
  vm_id: string;
  provider: CloudProvider;
  region_id: string;
  vm_external_id: string;
  window: MetricsWindow;
  start_time: string;
  end_time: string;
  interval_seconds: number;
  cached: boolean;
  fetched_at: string;
  series: MetricSeries[];
}

export interface MetricsPanelProps {
  vmId: string;
  provider?: CloudProvider;
  enabled?: boolean;
}

const WINDOWS: MetricsWindow[] = ['1h', '6h', '24h', '7d'];

const CHART_PRIMARY_COLOR = 'var(--color-chart-primary)';
const CHART_SECONDARY_COLOR = 'var(--color-chart-secondary)';

const CORE_METRIC_TABS: Array<{ id: MetricTabKey; label: string }> = [
  { id: 'cpu', label: 'CPU' },
  { id: 'network', label: '网络入出' },
  { id: 'disk_throughput', label: '磁盘吞吐' },
  { id: 'disk_iops', label: '磁盘 IOPS' },
];

function usageBarColor(percent: number, baseColor: string): string {
  if (percent >= 90) return 'var(--color-status-danger-dot)';
  if (percent >= 75) return 'var(--color-status-warning-dot)';
  return baseColor;
}

function formatBytesPerSec(bps: number): string {
  if (!Number.isFinite(bps) || bps < 0) return '—';
  if (bps < 1024) return `${bps.toFixed(0)} B/s`;
  if (bps < 1024 * 1024) return `${(bps / 1024).toFixed(1)} KB/s`;
  if (bps < 1024 * 1024 * 1024) return `${(bps / (1024 * 1024)).toFixed(1)} MB/s`;
  return `${(bps / (1024 * 1024 * 1024)).toFixed(2)} GB/s`;
}

function formatIopsValue(val: number, withUnit = true): string {
  if (!Number.isFinite(val) || val < 0) return '—';
  const formatted = Math.round(val).toLocaleString();
  return withUnit ? `${formatted} ops/s` : formatted;
}

function formatTimeTick(iso: string, windowRange: MetricsWindow): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return '';
  const pad = (n: number) => String(n).padStart(2, '0');
  if (windowRange === '7d') {
    return `${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:00`;
  }
  return `${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

function latestValue(series?: MetricSeries): number | null {
  if (!series || series.points.length === 0) return null;
  return series.points[series.points.length - 1].value;
}

function seriesStats(series?: MetricSeries): { peak: number | null; avg: number | null } {
  if (!series || series.points.length === 0) return { peak: null, avg: null };
  let max = -Infinity;
  let sum = 0;
  for (const pt of series.points) {
    if (pt.value > max) max = pt.value;
    sum += pt.value;
  }
  return { peak: max, avg: sum / series.points.length };
}

interface ChartRow {
  timestamp: string;
  timeLabel: string;
  primary: number | null;
  secondary?: number | null;
}

function mergeDualSeries(
  primarySeries: MetricSeries | undefined,
  secondarySeries: MetricSeries | undefined,
  windowRange: MetricsWindow,
): ChartRow[] {
  const map = new Map<string, ChartRow>();
  for (const pt of primarySeries?.points ?? []) {
    map.set(pt.timestamp, {
      timestamp: pt.timestamp,
      timeLabel: formatTimeTick(pt.timestamp, windowRange),
      primary: pt.value,
      secondary: null,
    });
  }
  for (const pt of secondarySeries?.points ?? []) {
    const existing = map.get(pt.timestamp);
    if (existing) {
      existing.secondary = pt.value;
    } else {
      map.set(pt.timestamp, {
        timestamp: pt.timestamp,
        timeLabel: formatTimeTick(pt.timestamp, windowRange),
        primary: null,
        secondary: pt.value,
      });
    }
  }
  return Array.from(map.values()).sort((a, b) => a.timestamp.localeCompare(b.timestamp));
}

interface MetricsTooltipPayloadItem {
  dataKey?: string | number;
  name?: string | number;
  value?: unknown;
}

interface MetricsTooltipContentProps {
  active?: boolean;
  label?: string | number;
  payload?: MetricsTooltipPayloadItem[];
  primaryName: string;
  secondaryName: string;
  primaryColor: string;
  formatVal: (v: number) => string;
}

function MetricsTooltipContent({
  active,
  label,
  payload,
  primaryName,
  secondaryName,
  primaryColor,
  formatVal,
}: MetricsTooltipContentProps) {
  if (!active || !payload || payload.length === 0) {
    return null;
  }

  return (
    <div className="rounded-[8px] bg-[var(--color-surface)] px-3 py-2 shadow-[var(--shadow-md)] border border-[var(--color-border)] font-sans text-[12px] tabular-nums text-[var(--color-ink)]">
      {label !== undefined && label !== '' && (
        <div className="text-[11px] font-mono text-[var(--color-ink-muted)] mb-1 tabular-nums">{label}</div>
      )}
      <div className="flex flex-col gap-1">
        {payload.map((entry, idx) => {
          const key = String(entry.dataKey ?? entry.name ?? idx);
          const isPrimary = key === 'primary';
          const seriesLabel = isPrimary ? primaryName : secondaryName || key;
          const num = typeof entry.value === 'number' ? entry.value : Number(entry.value);
          return (
            <div key={key} className="flex items-center justify-between gap-3 leading-4">
              <span className="inline-flex items-center gap-1.5 text-[var(--color-ink-secondary)] font-sans text-[12px]">
                {isPrimary ? (
                  <span
                    aria-hidden="true"
                    className="w-2.5 h-0.5 rounded-full shrink-0"
                    style={{ backgroundColor: primaryColor }}
                  />
                ) : (
                  <span
                    aria-hidden="true"
                    className="w-2.5 h-0 border-t-2 border-dashed shrink-0"
                    style={{ borderColor: CHART_SECONDARY_COLOR }}
                  />
                )}
                <span>{seriesLabel}</span>
              </span>
              <span className="font-medium text-[12px] text-[var(--color-ink)] tabular-nums">
                {Number.isFinite(num) ? formatVal(num) : '—'}
              </span>
            </div>
          );
        })}
      </div>
    </div>
  );
}

/**
 * On-demand cloud VM monitoring panel (Doop qRyUajQZBI).
 * Renders Vercel Analytics pure monochrome dual-series Recharts trend chart
 * (var(--color-chart-primary) solid / var(--color-chart-secondary) dashed, with threshold warning/danger escalation),
 * 3 compact live value bars, window selector (1h/6h/24h/7d), and optional Azure memory/disk bars.
 */
export function MetricsPanel({ vmId, provider, enabled = true }: MetricsPanelProps) {
  const [windowRange, setWindowRange] = useState<MetricsWindow>('1h');
  const [activeMetric, setActiveMetric] = useState<MetricTabKey>('cpu');
  const rawGradientId = useId();
  const areaGradientId = `cloudex-area-${rawGradientId.replace(/:/g, '')}`;

  const metricsQuery = useQuery({
    queryKey: ['vm-metrics', vmId, windowRange],
    queryFn: () =>
      apiFetch<VMMetricsResponse>(
        `/api/v1/vms/${encodeURIComponent(vmId)}/metrics?window=${windowRange}`,
      ),
    enabled: Boolean(vmId) && enabled,
    staleTime: 60_000,
  });

  const seriesMap = useMemo(() => {
    const map = new Map<string, MetricSeries>();
    for (const s of metricsQuery.data?.series ?? []) {
      map.set(s.name, s);
    }
    return map;
  }, [metricsQuery.data?.series]);

  const cpuSeries = seriesMap.get('cpu_usage');
  const netRxSeries = seriesMap.get('net_rx_bps');
  const netTxSeries = seriesMap.get('net_tx_bps');
  const diskReadBpsSeries = seriesMap.get('disk_read_bps');
  const diskWriteBpsSeries = seriesMap.get('disk_write_bps');
  const diskReadIopsSeries = seriesMap.get('disk_read_iops');
  const diskWriteIopsSeries = seriesMap.get('disk_write_iops');

  // Azure guest metrics are strictly rendered ONLY when non-empty points exist.
  const memSeries = useMemo(() => {
    const candidate = seriesMap.get('mem_usage');
    return candidate && candidate.points.length > 0 ? candidate : undefined;
  }, [seriesMap]);

  const diskUsageSeries = useMemo(() => {
    const candidate = seriesMap.get('disk_usage');
    return candidate && candidate.points.length > 0 ? candidate : undefined;
  }, [seriesMap]);

  const effectiveMetric: MetricTabKey =
    (activeMetric === 'mem' && !memSeries) || (activeMetric === 'disk_usage' && !diskUsageSeries)
      ? 'cpu'
      : activeMetric;

  const metricTabs = useMemo(() => {
    const tabs = [...CORE_METRIC_TABS];
    if (memSeries) {
      tabs.push({ id: 'mem', label: '内存' });
    }
    if (diskUsageSeries) {
      tabs.push({ id: 'disk_usage', label: '磁盘空间' });
    }
    return tabs;
  }, [memSeries, diskUsageSeries]);

  const activeConfig = useMemo(() => {
    switch (effectiveMetric) {
      case 'network':
        return {
          primaryName: '入站带宽',
          secondaryName: '出站带宽',
          rows: mergeDualSeries(netRxSeries, netTxSeries, windowRange),
          isDual: true,
          latestText:
            latestValue(netRxSeries) !== null || latestValue(netTxSeries) !== null
              ? `${formatBytesPerSec(latestValue(netRxSeries) ?? 0)} / ${formatBytesPerSec(latestValue(netTxSeries) ?? 0)}`
              : '—',
          metaText: `峰值入站 ${formatBytesPerSec(seriesStats(netRxSeries).peak ?? 0)} / 均值 ${formatBytesPerSec(seriesStats(netRxSeries).avg ?? 0)}`,
          formatVal: (v: number) => formatBytesPerSec(v),
          yDomain: ['auto', 'auto'] as [number | 'auto', number | 'auto'],
        };
      case 'disk_throughput':
        return {
          primaryName: '读吞吐',
          secondaryName: '写吞吐',
          rows: mergeDualSeries(diskReadBpsSeries, diskWriteBpsSeries, windowRange),
          isDual: true,
          latestText:
            latestValue(diskReadBpsSeries) !== null || latestValue(diskWriteBpsSeries) !== null
              ? `${formatBytesPerSec(latestValue(diskReadBpsSeries) ?? 0)} / ${formatBytesPerSec(latestValue(diskWriteBpsSeries) ?? 0)}`
              : '—',
          metaText: `峰值写 ${formatBytesPerSec(seriesStats(diskWriteBpsSeries).peak ?? 0)}`,
          formatVal: (v: number) => formatBytesPerSec(v),
          yDomain: ['auto', 'auto'] as [number | 'auto', number | 'auto'],
        };
      case 'disk_iops':
        return {
          primaryName: '读 IOPS',
          secondaryName: '写 IOPS',
          rows: mergeDualSeries(diskReadIopsSeries, diskWriteIopsSeries, windowRange),
          isDual: true,
          latestText:
            latestValue(diskReadIopsSeries) !== null || latestValue(diskWriteIopsSeries) !== null
              ? `${formatIopsValue(latestValue(diskReadIopsSeries) ?? 0, false)} / ${formatIopsValue(latestValue(diskWriteIopsSeries) ?? 0)}`
              : '—',
          metaText: `峰值写 ${formatIopsValue(seriesStats(diskWriteIopsSeries).peak ?? 0)}`,
          formatVal: (v: number) => formatIopsValue(v),
          yDomain: ['auto', 'auto'] as [number | 'auto', number | 'auto'],
        };
      case 'mem': {
        const stats = seriesStats(memSeries);
        const latest = latestValue(memSeries);
        return {
          primaryName: '内存使用率',
          secondaryName: '',
          rows: mergeDualSeries(memSeries, undefined, windowRange),
          isDual: false,
          latestText: latest !== null ? `${latest.toFixed(1)}%` : '—',
          metaText:
            stats.peak !== null && stats.avg !== null
              ? `峰值 ${stats.peak.toFixed(1)}% / 均值 ${stats.avg.toFixed(1)}%`
              : '暂无采样',
          formatVal: (v: number) => `${v.toFixed(1)}%`,
          yDomain: [0, 100] as [number, number],
        };
      }
      case 'disk_usage': {
        const stats = seriesStats(diskUsageSeries);
        const latest = latestValue(diskUsageSeries);
        return {
          primaryName: '磁盘使用率',
          secondaryName: '',
          rows: mergeDualSeries(diskUsageSeries, undefined, windowRange),
          isDual: false,
          latestText: latest !== null ? `${latest.toFixed(1)}%` : '—',
          metaText:
            stats.peak !== null && stats.avg !== null
              ? `峰值 ${stats.peak.toFixed(1)}% / 均值 ${stats.avg.toFixed(1)}%`
              : '暂无采样',
          formatVal: (v: number) => `${v.toFixed(1)}%`,
          yDomain: [0, 100] as [number, number],
        };
      }
      case 'cpu':
      default: {
        const stats = seriesStats(cpuSeries);
        const latest = latestValue(cpuSeries);
        return {
          primaryName: 'CPU 使用率',
          secondaryName: '',
          rows: mergeDualSeries(cpuSeries, undefined, windowRange),
          isDual: false,
          latestText: latest !== null ? `${latest.toFixed(1)}%` : '—',
          metaText:
            stats.peak !== null && stats.avg !== null
              ? `峰值 ${stats.peak.toFixed(1)}% / 均值 ${stats.avg.toFixed(1)}%`
              : '暂无采样',
          formatVal: (v: number) => `${v.toFixed(1)}%`,
          yDomain: [0, 100] as [number, number],
        };
      }
    }
  }, [
    effectiveMetric,
    cpuSeries,
    netRxSeries,
    netTxSeries,
    diskReadBpsSeries,
    diskWriteBpsSeries,
    diskReadIopsSeries,
    diskWriteIopsSeries,
    memSeries,
    diskUsageSeries,
    windowRange,
  ]);

  const netRxLatest = latestValue(netRxSeries);
  const netTxLatest = latestValue(netTxSeries);
  const diskReadLatest = latestValue(diskReadBpsSeries);
  const diskWriteLatest = latestValue(diskWriteBpsSeries);
  const readIopsLatest = latestValue(diskReadIopsSeries);
  const writeIopsLatest = latestValue(diskWriteIopsSeries);

  const hasAzureOptional = Boolean(memSeries || diskUsageSeries);
  const yAxisWidth =
    effectiveMetric === 'network' || effectiveMetric === 'disk_throughput'
      ? 76
      : effectiveMetric === 'disk_iops'
        ? 64
        : 48;
  const memLatest = latestValue(memSeries) ?? 0;
  const diskUsageLatest = latestValue(diskUsageSeries) ?? 0;
  const clampedMemPct = Math.min(100, Math.max(0, memLatest));
  const clampedDiskPct = Math.min(100, Math.max(0, diskUsageLatest));
  const activeUtilizationPct =
    effectiveMetric === 'cpu'
      ? latestValue(cpuSeries)
      : effectiveMetric === 'mem'
        ? latestValue(memSeries)
        : effectiveMetric === 'disk_usage'
          ? latestValue(diskUsageSeries)
          : null;
  const primaryStrokeColor =
    activeUtilizationPct !== null
      ? usageBarColor(activeUtilizationPct, CHART_PRIMARY_COLOR)
      : CHART_PRIMARY_COLOR;

  return (
    <section
      aria-label="实例性能监控"
      className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0 h-full flex flex-col [contain:layout_style]"
    >
      {/* Header Row 1: Title + Metric Tabs (Left) | Live/Cached + Time Window + Refresh (Right) */}
      <div className="min-h-[52px] px-5 py-2.5 border-b border-[var(--color-border)] flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2.5 min-w-0">
          <h2 className="text-[14px] font-medium text-[var(--color-ink)] shrink-0">监控</h2>

          <SegmentedControl<MetricTabKey>
            ariaLabel="监控指标切换"
            value={effectiveMetric}
            onChange={setActiveMetric}
            options={metricTabs.map((tab) => ({ value: tab.id, label: tab.label }))}
          />
        </div>

        <div className="flex flex-wrap items-center gap-2 shrink-0">
          {metricsQuery.data && (
            <span
              className="text-[12px] font-mono text-[var(--color-ink-muted)] tabular-nums"
              title={`采集时间：${formatDateTime(metricsQuery.data.fetched_at)}`}
            >
              {metricsQuery.data.cached ? '缓存' : '实时'}
            </span>
          )}

          <SegmentedControl<MetricsWindow>
            mode="group"
            ariaLabel="时间范围"
            value={windowRange}
            onChange={setWindowRange}
            itemClassName="font-mono px-2"
            options={WINDOWS.map((win) => ({ value: win, label: win }))}
          />

          <Button
            tone="ghost"
            size="sm"
            aria-label="刷新监控指标"
            loading={metricsQuery.isFetching}
            onClick={() => void metricsQuery.refetch()}
          >
            {!metricsQuery.isFetching && (
              <RefreshCw size={14} strokeWidth={1.5} aria-hidden="true" />
            )}
          </Button>
        </div>
      </div>

      {/* Header Row 2: Compact Metric Summary Bar (Current Value + Dual-Series Legend | Peak/Avg Meta) */}
      <div className="px-5 pt-3 pb-1 flex flex-wrap items-center justify-between gap-x-4 gap-y-1">
        <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1 min-w-0">
          <span className="font-sans text-[14px] font-semibold text-[var(--color-ink)] tabular-nums leading-5">
            {activeConfig.latestText}
          </span>
          {activeConfig.isDual && (
            <div className="inline-flex flex-wrap items-center gap-3 text-[12px] text-[var(--color-ink-secondary)]">
              <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
                <span
                  aria-hidden="true"
                  className="w-3 h-0.5 rounded-full shrink-0"
                  style={{ backgroundColor: primaryStrokeColor }}
                />
                <span>{activeConfig.primaryName}</span>
              </span>
              <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
                <span
                  aria-hidden="true"
                  className="w-3 h-0 border-t-2 border-dashed shrink-0"
                  style={{ borderColor: CHART_SECONDARY_COLOR }}
                />
                <span>{activeConfig.secondaryName}</span>
              </span>
            </div>
          )}
        </div>
        <span className="text-[12px] text-[var(--color-ink-muted)] tabular-nums shrink-0 max-w-full">
          {activeConfig.metaText}
        </span>
      </div>

      {/* Main Semantic Trend Chart */}
      <div
        data-testid="metrics-main-chart"
        data-stroke={primaryStrokeColor}
        data-secondary-stroke={activeConfig.isDual ? CHART_SECONDARY_COLOR : undefined}
        data-metric={effectiveMetric}
        aria-busy={metricsQuery.isLoading || undefined}
        className="px-5 pt-1.5 pb-3 flex-1 flex flex-col justify-center"
      >
        {metricsQuery.isLoading ? (
          <div className="h-[260px] flex items-center justify-center text-[12px] text-[var(--color-ink-muted)]">
            正在按需拉取云厂商监控指标…
          </div>
        ) : metricsQuery.isError ? (
          <div
            role="alert"
            className="h-[260px] flex flex-col items-center justify-center gap-2 text-[12px] text-[var(--color-status-danger)]"
          >
            <span>
              拉取监控指标失败：
              {metricsQuery.error instanceof ApiError
                ? metricsQuery.error.message
                : '请检查云账号权限或稍后重试'}
            </span>
            <Button tone="secondary" size="sm" onClick={() => void metricsQuery.refetch()}>
              重试
            </Button>
          </div>
        ) : activeConfig.rows.length === 0 ? (
          <div className="h-[260px] flex items-center justify-center text-[12px] text-[var(--color-ink-muted)]">
            当前时间窗口暂无可用监控采样点
          </div>
        ) : (
          <div className="h-[260px] w-full">
            <ResponsiveContainer width="100%" height={260} initialDimension={{ width: 640, height: 260 }}>
              <AreaChart
                data={activeConfig.rows}
                margin={{ top: 8, right: 24, left: 6, bottom: 0 }}
              >
                <defs>
                  <linearGradient id={areaGradientId} x1="0" y1="0" x2="0" y2="1">
                    <stop offset="0%" stopColor={primaryStrokeColor} stopOpacity={0.08} />
                    <stop offset="100%" stopColor={primaryStrokeColor} stopOpacity={0} />
                  </linearGradient>
                </defs>
                <CartesianGrid stroke="var(--color-border)" strokeDasharray="0" vertical={false} />
                <XAxis
                  dataKey="timeLabel"
                  stroke="var(--color-border)"
                  tickLine={false}
                  minTickGap={28}
                  padding={{ left: 6, right: 12 }}
                  tick={{ fill: 'var(--color-ink-muted)', fontSize: 12, fontFamily: 'var(--font-mono)' }}
                />
                <YAxis
                  domain={activeConfig.yDomain}
                  stroke="var(--color-border)"
                  tickLine={false}
                  axisLine={false}
                  width={yAxisWidth}
                  tickMargin={6}
                  tickFormatter={(value: number) =>
                    effectiveMetric === 'cpu' ||
                    effectiveMetric === 'mem' ||
                    effectiveMetric === 'disk_usage'
                      ? `${value}%`
                      : effectiveMetric === 'disk_iops'
                        ? formatIopsValue(value, false)
                        : formatBytesPerSec(value)
                  }
                  tick={{ fill: 'var(--color-ink-muted)', fontSize: 12, fontFamily: 'var(--font-mono)' }}
                />
                <Tooltip
                  cursor={{ stroke: 'var(--color-border-strong)', strokeDasharray: '3 3' }}
                  content={({ active, label, payload }) => (
                    <MetricsTooltipContent
                      active={active}
                      label={label}
                      payload={payload as MetricsTooltipPayloadItem[] | undefined}
                      primaryName={activeConfig.primaryName}
                      secondaryName={activeConfig.secondaryName}
                      primaryColor={primaryStrokeColor}
                      formatVal={activeConfig.formatVal}
                    />
                  )}
                />
                <Area
                  type="monotone"
                  dataKey="primary"
                  name="primary"
                  stroke={primaryStrokeColor}
                  strokeWidth={1.75}
                  fill={`url(#${areaGradientId})`}
                  dot={false}
                  activeDot={{
                    r: 3.5,
                    fill: primaryStrokeColor,
                    stroke: 'var(--color-surface)',
                    strokeWidth: 1.5,
                  }}
                  isAnimationActive={false}
                />
                {activeConfig.isDual && (
                  <Area
                    type="monotone"
                    dataKey="secondary"
                    name="secondary"
                    stroke={CHART_SECONDARY_COLOR}
                    strokeWidth={1.5}
                    strokeDasharray="4 3"
                    fill="none"
                    dot={false}
                    activeDot={{
                      r: 3.5,
                      fill: CHART_SECONDARY_COLOR,
                      stroke: 'var(--color-surface)',
                      strokeWidth: 1.5,
                    }}
                    isAnimationActive={false}
                  />
                )}
              </AreaChart>
            </ResponsiveContainer>
          </div>
        )}
      </div>

      {/* 3-Column Compact Live Value Bars */}
      <div
        role="region"
        aria-label="实时核心指标摘要"
        className="grid grid-cols-1 md:grid-cols-3 border-t border-[var(--color-border)]"
      >
        <button
          type="button"
          aria-pressed={effectiveMetric === 'network'}
          onClick={() => setActiveMetric('network')}
          className={[
            'px-4 py-3 text-left border-b md:border-b-0 md:border-r border-[var(--color-border)] flex flex-col gap-0.5 cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] hover:bg-[var(--color-ground)]',
            effectiveMetric === 'network'
              ? 'bg-[var(--color-surface-subtle)] forced-colors:outline forced-colors:outline-2 forced-colors:outline-[Highlight] forced-colors:-outline-offset-2'
              : '',
          ]
            .filter(Boolean)
            .join(' ')}
        >
          <span
            className={[
              'text-[12px]',
              effectiveMetric === 'network'
                ? 'text-[var(--color-ink)] font-medium'
                : 'text-[var(--color-ink-muted)]',
            ].join(' ')}
          >
            网络入 / 出
          </span>
          <span className="font-sans text-[12px] font-semibold text-[var(--color-ink)] tabular-nums">
            {netRxLatest !== null || netTxLatest !== null
              ? `${formatBytesPerSec(netRxLatest ?? 0)} / ${formatBytesPerSec(netTxLatest ?? 0)}`
              : '—'}
          </span>
          {effectiveMetric === 'network' ? (
            <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--color-ink-secondary)]">
              <span
                aria-hidden="true"
                className="w-1.5 h-1.5 rounded-full bg-[var(--color-ink)] shrink-0"
              />
              <span>当前图表</span>
            </span>
          ) : (
            <span className="text-[12px] text-[var(--color-ink-muted)] tabular-nums">
              峰值入 {formatBytesPerSec(seriesStats(netRxSeries).peak ?? 0)}
            </span>
          )}
        </button>

        <button
          type="button"
          aria-pressed={effectiveMetric === 'disk_throughput'}
          onClick={() => setActiveMetric('disk_throughput')}
          className={[
            'px-4 py-3 text-left border-b md:border-b-0 md:border-r border-[var(--color-border)] flex flex-col gap-0.5 cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] hover:bg-[var(--color-ground)]',
            effectiveMetric === 'disk_throughput'
              ? 'bg-[var(--color-surface-subtle)] forced-colors:outline forced-colors:outline-2 forced-colors:outline-[Highlight] forced-colors:-outline-offset-2'
              : '',
          ]
            .filter(Boolean)
            .join(' ')}
        >
          <span
            className={[
              'text-[12px]',
              effectiveMetric === 'disk_throughput'
                ? 'text-[var(--color-ink)] font-medium'
                : 'text-[var(--color-ink-muted)]',
            ].join(' ')}
          >
            磁盘吞吐
          </span>
          <span className="font-sans text-[12px] font-semibold text-[var(--color-ink)] tabular-nums">
            {diskReadLatest !== null || diskWriteLatest !== null
              ? `${formatBytesPerSec(diskReadLatest ?? 0)} / ${formatBytesPerSec(diskWriteLatest ?? 0)}`
              : '—'}
          </span>
          {effectiveMetric === 'disk_throughput' ? (
            <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--color-ink-secondary)]">
              <span
                aria-hidden="true"
                className="w-1.5 h-1.5 rounded-full bg-[var(--color-ink)] shrink-0"
              />
              <span>当前图表</span>
            </span>
          ) : (
            <span className="text-[12px] text-[var(--color-ink-muted)] tabular-nums">
              峰值写 {formatBytesPerSec(seriesStats(diskWriteBpsSeries).peak ?? 0)}
            </span>
          )}
        </button>

        <button
          type="button"
          aria-pressed={effectiveMetric === 'disk_iops'}
          onClick={() => setActiveMetric('disk_iops')}
          className={[
            'px-4 py-3 text-left flex flex-col gap-0.5 cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] hover:bg-[var(--color-ground)]',
            effectiveMetric === 'disk_iops'
              ? 'bg-[var(--color-surface-subtle)] forced-colors:outline forced-colors:outline-2 forced-colors:outline-[Highlight] forced-colors:-outline-offset-2'
              : '',
          ]
            .filter(Boolean)
            .join(' ')}
        >
          <span
            className={[
              'text-[12px]',
              effectiveMetric === 'disk_iops'
                ? 'text-[var(--color-ink)] font-medium'
                : 'text-[var(--color-ink-muted)]',
            ].join(' ')}
          >
            磁盘 IOPS
          </span>
          <span className="font-sans text-[12px] font-semibold text-[var(--color-ink)] tabular-nums">
            {readIopsLatest !== null || writeIopsLatest !== null
              ? `${formatIopsValue(readIopsLatest ?? 0, false)} / ${formatIopsValue(writeIopsLatest ?? 0)}`
              : '—'}
          </span>
          {effectiveMetric === 'disk_iops' ? (
            <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--color-ink-secondary)]">
              <span
                aria-hidden="true"
                className="w-1.5 h-1.5 rounded-full bg-[var(--color-ink)] shrink-0"
              />
              <span>当前图表</span>
            </span>
          ) : (
            <span className="text-[12px] text-[var(--color-ink-muted)] tabular-nums">
              峰值写 {formatIopsValue(seriesStats(diskWriteIopsSeries).peak ?? 0)}
            </span>
          )}
        </button>
      </div>

      {/* Azure Optional Guest Agent Metrics (Rendered ONLY when non-empty points exist) */}
      {(provider === 'azure' || hasAzureOptional) && hasAzureOptional && (
        <div
          className={[
            'grid border-t border-[var(--color-border)] bg-[var(--color-ground)]/50',
            memSeries && diskUsageSeries ? 'grid-cols-1 md:grid-cols-2' : 'grid-cols-1',
          ].join(' ')}
        >
          {memSeries && (
            <button
              type="button"
              aria-pressed={effectiveMetric === 'mem'}
              onClick={() => setActiveMetric('mem')}
              className={[
                'px-4 py-3 text-left flex flex-col gap-1.5 cursor-pointer hover:bg-[var(--color-ground)] transition-colors duration-150 ease-[var(--ease-out)]',
                diskUsageSeries ? 'md:border-r border-[var(--color-border)]' : '',
                effectiveMetric === 'mem' ? 'bg-[var(--color-surface-subtle)]' : '',
              ]
                .filter(Boolean)
                .join(' ')}
            >
              <div className="flex items-center justify-between gap-2">
                <span className="text-[12px] text-[var(--color-ink-muted)]">内存使用率</span>
                <span className="font-sans text-[12px] font-semibold text-[var(--color-ink)] tabular-nums">
                  {memLatest.toFixed(1)}%
                </span>
              </div>
              <div className="h-1.5 w-full rounded-[4px] bg-[var(--color-border)] overflow-hidden">
                <div
                  data-metric-bar="mem"
                  className="h-full w-full rounded-[4px] origin-left transition-transform duration-300 ease-[var(--ease-out)] motion-reduce:transition-none"
                  style={{
                    transform: `scaleX(${clampedMemPct / 100})`,
                    backgroundColor: usageBarColor(memLatest, CHART_PRIMARY_COLOR),
                  }}
                />
              </div>
            </button>
          )}

          {diskUsageSeries && (
            <button
              type="button"
              aria-pressed={effectiveMetric === 'disk_usage'}
              onClick={() => setActiveMetric('disk_usage')}
              className={[
                'px-4 py-3 text-left flex flex-col gap-1.5 cursor-pointer hover:bg-[var(--color-ground)] transition-colors duration-150 ease-[var(--ease-out)]',
                effectiveMetric === 'disk_usage' ? 'bg-[var(--color-surface-subtle)]' : '',
              ]
                .filter(Boolean)
                .join(' ')}
            >
              <div className="flex items-center justify-between gap-2">
                <span className="text-[12px] text-[var(--color-ink-muted)]">磁盘使用率</span>
                <span className="font-sans text-[12px] font-semibold text-[var(--color-ink)] tabular-nums">
                  {diskUsageLatest.toFixed(1)}%
                </span>
              </div>
              <div className="h-1.5 w-full rounded-[4px] bg-[var(--color-border)] overflow-hidden">
                <div
                  data-metric-bar="disk_usage"
                  className="h-full w-full rounded-[4px] origin-left transition-transform duration-300 ease-[var(--ease-out)] motion-reduce:transition-none"
                  style={{
                    transform: `scaleX(${clampedDiskPct / 100})`,
                    backgroundColor: usageBarColor(diskUsageLatest, CHART_PRIMARY_COLOR),
                  }}
                />
              </div>
            </button>
          )}
        </div>
      )}
    </section>
  );
}
