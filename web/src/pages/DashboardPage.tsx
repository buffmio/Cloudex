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
import { Activity, Check, CheckCircle2, Cloud, Copy, Plus, X } from 'lucide-react';
import { useEffect, useId, useMemo, useRef, useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { ProviderMark } from '../components/cloud/ProviderMark';
import { KpiBlock } from '../components/dashboard/KpiBlock';
import { useOperationCenter } from '../components/layout/OperationTrackerBar';
import { PageBody, TopBar } from '../components/layout/TopBar';
import { Button } from '../components/ui/Button';
import { EmptyState } from '../components/ui/EmptyState';
import { ErrorState } from '../components/ui/ErrorState';
import { RefreshButton } from '../components/ui/RefreshButton';
import { SegmentedControl, type SegmentedOption } from '../components/ui/SegmentedControl';
import { KpiSkeleton, TableSkeleton } from '../components/ui/Skeleton';
import { StatusPill } from '../components/ui/StatusPill';
import { ApiError, apiFetch } from '../lib/api';
import { useAuth } from '../lib/auth';
import type { CloudProvider } from '../lib/capabilities';
import {
  formatActionLabel,
  formatAuditAction,
  formatDateTime,
  formatDurationMs,
  formatErrorDetail,
  formatRelativeTime,
  formatResourceId,
  formatTargetType,
  mapAccountHealth,
  mapOperationStatus,
} from '../lib/format';
import { useDialogFocus } from '../lib/keyboard';

export interface DashboardVMStats {
  total: number;
  running: number;
  stopped: number;
  other: number;
}

export interface ProviderDistribution {
  provider: CloudProvider;
  total: number;
  running: number;
  stopped: number;
}

export interface RegionDistribution {
  provider: CloudProvider;
  region_id: string;
  total: number;
  running: number;
  stopped: number;
}

export interface DashboardAccountHealth {
  id: string;
  name: string;
  provider: CloudProvider;
  cloud_env: string;
  group_name: string;
  health_status: string;
  last_sync_at?: string | null;
  last_error: string;
  backoff_until?: string | null;
  sync_interval_minutes: number;
  enabled_region_count: number;
  last_sync_duration_ms?: number | null;
}

export interface DashboardVMOperation {
  id: string;
  account_id: string;
  region_id: string;
  vm_instance_id?: string | null;
  vm_name?: string;
  vm_external_id?: string;
  action: string;
  status: string;
  error_message?: string;
  initiated_by?: string | null;
  username?: string;
  started_at: string;
  finished_at?: string | null;
}

export interface DashboardAuditItem {
  id: string;
  user_id?: string | null;
  username: string;
  role: string;
  action: string;
  target_type: string;
  target_id: string;
  status: string;
  error_message?: string;
  duration_ms: number;
  created_at: string;
}

export interface DashboardAttentionItem {
  item_key?: string;
  kind: string;
  severity: string;
  title: string;
  detail?: string;
  account_id?: string;
}

export interface DashboardSummary {
  vm_stats: DashboardVMStats;
  by_provider: ProviderDistribution[];
  by_region: RegionDistribution[];
  accounts: DashboardAccountHealth[];
  recent_operations: DashboardVMOperation[];
  recent_audits: DashboardAuditItem[];
  attention_items: DashboardAttentionItem[];
}

interface ActionableAttentionRow {
  key: string;
  dismissKey: string;
  kind: string;
  severity: 'warning' | 'danger';
  title: string;
  detail?: string;
  accountId?: string;
  href: string;
  linkLabel: string;
}

function readDismissedAttention(storageKey: string): Set<string> {
  try {
    const raw = window.localStorage.getItem(storageKey);
    if (!raw) return new Set();
    const parsed: unknown = JSON.parse(raw);
    if (Array.isArray(parsed)) {
      return new Set(parsed.filter((item): item is string => typeof item === 'string'));
    }
  } catch {
    // Ignore malformed storage entries
  }
  return new Set();
}

function writeDismissedAttention(storageKey: string, keys: Set<string>): void {
  try {
    window.localStorage.setItem(storageKey, JSON.stringify(Array.from(keys)));
  } catch {
    // Ignore storage quota / private mode failures
  }
}

interface ActivityEntry {
  key: string;
  source: 'vm' | 'audit';
  timestamp: string;
  actor: string;
  actionLabel: string;
  actionCode?: string;
  targetLabel: string;
  targetTitle?: string;
  targetHref?: string;
  status: string;
  durationText?: string;
  errorMessage?: string;
}

const PROVIDER_BAR_CLASSES: Record<CloudProvider, string> = {
  aws: 'bg-[var(--color-provider-aws)]',
  azure: 'bg-[var(--color-provider-azure)]',
  google: 'bg-[var(--color-provider-gcp-blue)]',
};

const ACTIVITY_TABS: ReadonlyArray<SegmentedOption<'all' | 'vm' | 'audit'>> = [
  { value: 'all', label: '全部' },
  { value: 'vm', label: '主机操作' },
  { value: 'audit', label: '审计日志' },
];
const MAX_DASHBOARD_ACTIVITIES = 6;

const EMPTY_SUMMARY: DashboardSummary = {
  vm_stats: { total: 0, running: 0, stopped: 0, other: 0 },
  by_provider: [
    { provider: 'aws', total: 0, running: 0, stopped: 0 },
    { provider: 'azure', total: 0, running: 0, stopped: 0 },
    { provider: 'google', total: 0, running: 0, stopped: 0 },
  ],
  by_region: [],
  accounts: [],
  recent_operations: [],
  recent_audits: [],
  attention_items: [],
};

function isSyncStatusActive(status?: string): boolean {
  const s = (status ?? '').trim().toLowerCase();
  return s === 'pending' || s === 'running';
}

function accountHealthSortRank(status?: string): number {
  const s = (status ?? '').trim().toLowerCase();
  if (s === 'error') return 0;
  if (s === 'throttled') return 1;
  if (s !== 'healthy') return 2;
  return 3;
}

/**
 * Screen 01: Multi-cloud Operations Overview Dashboard (Doop liKZrAuv5N).
 */
export function DashboardPage() {
  const { user, isLoading: authLoading, hasRole } = useAuth();
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const canWrite = hasRole('admin', 'operator');
  const isAdmin = hasRole('admin');
  const { syncTasks, notify } = useOperationCenter();

  const attentionStorageKey = `cloudex_dismissed_attention:${user?.user_id ?? 'anon'}`;
  const [dismissedKeys, setDismissedKeys] = useState<Set<string>>(() =>
    readDismissedAttention(attentionStorageKey),
  );
  const [activityTab, setActivityTab] = useState<'all' | 'vm' | 'audit'>('all');
  const [syncingAccountIds, setSyncingAccountIds] = useState<Set<string>>(() => new Set());
  const syncingAccountIdsRef = useRef<Set<string>>(new Set());
  const [errorModalEntry, setErrorModalEntry] = useState<ActivityEntry | null>(null);
  const [copiedError, setCopiedError] = useState(false);
  const [copyStatusText, setCopyStatusText] = useState('');
  const errorModalRef = useRef<HTMLDivElement>(null);
  const copyTimerRef = useRef<number | null>(null);
  const errorModalTitleId = useId();

  useEffect(() => {
    setDismissedKeys(readDismissedAttention(attentionStorageKey));
  }, [attentionStorageKey]);

  useEffect(() => {
    setCopiedError(false);
    setCopyStatusText('');
    if (copyTimerRef.current !== null) {
      window.clearTimeout(copyTimerRef.current);
      copyTimerRef.current = null;
    }
  }, [errorModalEntry]);

  useEffect(() => {
    return () => {
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
    };
  }, []);

  useDialogFocus(Boolean(errorModalEntry), errorModalRef, {
    onEscape: () => setErrorModalEntry(null),
  });

  const handleCopyError = async () => {
    if (!errorModalEntry?.errorMessage) return;
    if (copyTimerRef.current !== null) {
      window.clearTimeout(copyTimerRef.current);
      copyTimerRef.current = null;
    }
    try {
      if (!navigator.clipboard?.writeText) {
        throw new Error('clipboard unavailable');
      }
      await navigator.clipboard.writeText(errorModalEntry.errorMessage);
      setCopiedError(true);
      setCopyStatusText('已复制');
      copyTimerRef.current = window.setTimeout(() => {
        setCopiedError(false);
        setCopyStatusText('');
        copyTimerRef.current = null;
      }, 1800);
    } catch {
      setCopiedError(false);
      setCopyStatusText('复制失败');
    }
  };

  const summaryQuery = useQuery({
    queryKey: ['dashboard', 'summary'],
    queryFn: () => apiFetch<DashboardSummary>('/api/v1/dashboard/summary'),
    enabled: !authLoading,
  });

  const syncMutation = useMutation({
    onMutate: (accountId: string) => {
      syncingAccountIdsRef.current.add(accountId);
      setSyncingAccountIds((prev) => {
        const next = new Set(prev);
        next.add(accountId);
        return next;
      });
    },
    mutationFn: async (accountId: string) =>
      apiFetch<{ task_id: string; account_id: string; status: string }>(
        `/api/v1/accounts/${accountId}/sync`,
        {
          method: 'POST',
          json: {},
        },
      ),
    onSuccess: (res, accountId) => {
      const acc = summaryQuery.data?.accounts.find((item) => item.id === accountId);
      notify({
        tone: 'success',
        title: '已触发同步',
        message: `${acc?.name ?? accountId} (${res.task_id})`,
      });
      void queryClient.invalidateQueries({ queryKey: ['dashboard', 'summary'] });
      void queryClient.invalidateQueries({ queryKey: ['sync-tasks'] });
      void queryClient.invalidateQueries({ queryKey: ['accounts'] });
    },
    onError: (err) => {
      const msg = err instanceof ApiError ? err.message : '触发同步失败';
      notify({
        tone: 'danger',
        title: '触发同步失败',
        message: msg,
      });
      if (err instanceof ApiError && err.code === 'OPERATION_IN_PROGRESS') {
        void queryClient.invalidateQueries({ queryKey: ['sync-tasks'] });
      }
    },
    onSettled: (_data, _err, accountId) => {
      syncingAccountIdsRef.current.delete(accountId);
      setSyncingAccountIds((prev) => {
        if (!prev.has(accountId)) return prev;
        const next = new Set(prev);
        next.delete(accountId);
        return next;
      });
    },
  });

  const activeSyncAccountIds = useMemo(() => {
    const ids = new Set<string>();
    for (const task of syncTasks) {
      if (isSyncStatusActive(task.status) && task.account_id) {
        ids.add(task.account_id);
      }
      for (const child of task.children ?? []) {
        if (isSyncStatusActive(child.status) && (child.account_id || task.account_id)) {
          ids.add(child.account_id || task.account_id);
        }
      }
    }
    return ids;
  }, [syncTasks]);

  const isAccountSyncing = (accountId: string) =>
    syncingAccountIds.has(accountId) || activeSyncAccountIds.has(accountId);

  const triggerAccountSync = (accountId: string) => {
    if (syncingAccountIdsRef.current.has(accountId) || isAccountSyncing(accountId)) {
      return;
    }
    syncMutation.mutate(accountId);
  };

  const summary = summaryQuery.data ?? EMPTY_SUMMARY;

  const latestSyncAt = useMemo(() => {
    let latest: string | null = null;
    let latestTs = 0;
    for (const acc of summary.accounts) {
      if (!acc.last_sync_at) continue;
      const ts = Date.parse(acc.last_sync_at);
      if (!Number.isNaN(ts) && ts > latestTs) {
        latestTs = ts;
        latest = acc.last_sync_at;
      }
    }
    return latest;
  }, [summary.accounts]);

  const healthyAccountCount = useMemo(
    () => summary.accounts.filter((acc) => acc.health_status === 'healthy').length,
    [summary.accounts],
  );

  const totalEnabledRegions = useMemo(
    () => summary.accounts.reduce((sum, acc) => sum + acc.enabled_region_count, 0),
    [summary.accounts],
  );

  const sortedAccounts = useMemo(
    () =>
      summary.accounts
        .map((acc, index) => ({ acc, index }))
        .sort((a, b) => {
          const rankDiff =
            accountHealthSortRank(a.acc.health_status) -
            accountHealthSortRank(b.acc.health_status);
          return rankDiff !== 0 ? rankDiff : a.index - b.index;
        })
        .map((item) => item.acc),
    [summary.accounts],
  );

  const runningPct =
    summary.vm_stats.total > 0
      ? Math.round((summary.vm_stats.running / summary.vm_stats.total) * 100)
      : 0;

  const attentionList = useMemo<ActionableAttentionRow[]>(() => {
    const rows: ActionableAttentionRow[] = summary.attention_items.map((item, idx) => {
      let href = '/instances';
      let linkLabel = '查看详情';
      if (item.kind === 'account_throttled' || item.kind === 'account_error') {
        href = item.account_id ? `/instances?account_id=${item.account_id}` : '/instances';
        linkLabel = '查看主机';
      } else if (item.kind === 'no_enabled_regions') {
        href = isAdmin ? '/accounts' : '/instances';
        linkLabel = isAdmin ? '配置区域' : '查看主机';
      } else if (item.kind === 'operation_failed') {
        href = isAdmin ? '/audit-logs' : '/instances';
        linkLabel = isAdmin ? '查看日志' : '查看主机';
      }

      const rowKey = `${item.kind}-${item.account_id ?? idx}`;
      const stableBase = item.item_key || rowKey;
      return {
        key: rowKey,
        dismissKey: `${stableBase}|${item.title}|${item.detail ?? ''}`,
        kind: item.kind,
        severity: item.severity === 'danger' ? 'danger' : 'warning',
        title: item.title,
        detail: item.detail,
        accountId: item.account_id,
        href,
        linkLabel,
      };
    });

    if (summary.vm_stats.other > 0) {
      const title = `${summary.vm_stats.other} 台云主机状态异常或变更中`;
      const detail = '检查实例或任务状态';
      rows.push({
        key: 'vm-other-state',
        dismissKey: `vm-other-state|${title}|${detail}`,
        kind: 'vm_other',
        severity: 'danger',
        title,
        detail,
        href: '/instances',
        linkLabel: '查看主机',
      });
    }

    if (summary.vm_stats.stopped > 0) {
      const title = `${summary.vm_stats.stopped} 台云主机已关机`;
      const detail = '按需开机或清理';
      rows.push({
        key: 'vm-stopped-state',
        dismissKey: `vm-stopped-state|${title}|${detail}`,
        kind: 'vm_stopped',
        severity: 'warning',
        title,
        detail,
        href: '/instances?status=stopped',
        linkLabel: '查看已关机',
      });
    }

    return rows;
  }, [summary.attention_items, summary.vm_stats.other, summary.vm_stats.stopped, isAdmin]);

  const visibleAttentionList = useMemo(
    () => attentionList.filter((item) => !dismissedKeys.has(item.dismissKey)),
    [attentionList, dismissedKeys],
  );

  const dismissAttentionItem = (dismissKey: string) => {
    setDismissedKeys((prev) => {
      const next = new Set(prev);
      next.add(dismissKey);
      writeDismissedAttention(attentionStorageKey, next);
      return next;
    });
  };

  const dismissAllAttention = () => {
    setDismissedKeys((prev) => {
      const next = new Set(prev);
      for (const item of attentionList) {
        next.add(item.dismissKey);
      }
      writeDismissedAttention(attentionStorageKey, next);
      return next;
    });
  };

  const accountNameById = useMemo(() => {
    const map = new Map<string, string>();
    for (const acc of summary.accounts) {
      if (acc.id && acc.name) {
        map.set(acc.id, acc.name);
      }
    }
    return map;
  }, [summary.accounts]);

  const activities = useMemo<ActivityEntry[]>(() => {
    const vmOps: ActivityEntry[] = summary.recent_operations.map((op) => ({
      key: `vm-${op.id}`,
      source: 'vm',
      timestamp: op.started_at,
      actor: op.username || '系统',
      actionLabel: formatActionLabel(op.action),
      targetLabel: op.vm_name || formatResourceId(op.vm_external_id) || op.region_id,
      targetTitle: op.vm_name || op.vm_external_id || op.region_id,
      targetHref: op.vm_instance_id ? `/instances/${op.vm_instance_id}` : undefined,
      status: op.status,
      errorMessage: op.error_message,
    }));

    const audits: ActivityEntry[] = summary.recent_audits.map((aud) => {
      const targetTypeLabel = formatTargetType(aud.target_type);
      const targetTypeKey = aud.target_type.trim().toLowerCase();
      const isAccountTarget = targetTypeKey === 'cloud_account' || targetTypeKey === 'account';
      const resolvedTargetName =
        isAccountTarget && aud.target_id ? accountNameById.get(aud.target_id) : undefined;
      const displayTargetId = resolvedTargetName ?? formatResourceId(aud.target_id);
      return {
        key: `audit-${aud.id}`,
        source: 'audit',
        timestamp: aud.created_at,
        actor: aud.username || '系统',
        actionLabel: formatAuditAction(aud.action),
        actionCode: aud.action,
        targetLabel: aud.target_id
          ? `${targetTypeLabel} · ${displayTargetId}`
          : targetTypeLabel,
        targetTitle: aud.target_id || targetTypeLabel,
        status: aud.status,
        durationText: formatDurationMs(aud.duration_ms),
        errorMessage: aud.error_message,
      };
    });

    const merged =
      activityTab === 'vm'
        ? vmOps
        : activityTab === 'audit'
          ? audits
          : [...vmOps, ...audits].sort(
              (a, b) => Date.parse(b.timestamp) - Date.parse(a.timestamp),
            );

    return merged.slice(0, MAX_DASHBOARD_ACTIVITIES);
  }, [summary.recent_operations, summary.recent_audits, accountNameById, activityTab]);

  const issueAccountsCount = summary.accounts.filter(
    (acc) => acc.health_status === 'throttled' || acc.health_status === 'error',
  ).length;

  const attentionSummaryDetail = useMemo(() => {
    const parts: string[] = [];
    const hasOtherVmItem = visibleAttentionList.some((item) => item.kind === 'vm_other');
    const hasStoppedItem = visibleAttentionList.some((item) => item.kind === 'vm_stopped');
    const visibleAccountIssues = visibleAttentionList.filter(
      (item) => item.kind === 'account_throttled' || item.kind === 'account_error',
    ).length;
    const visibleFailedOps = visibleAttentionList.filter(
      (item) => item.kind === 'operation_failed',
    ).length;
    const visibleNoRegionAccounts = visibleAttentionList.filter(
      (item) => item.kind === 'no_enabled_regions',
    ).length;

    if (hasOtherVmItem && summary.vm_stats.other > 0) {
      parts.push(`异常主机 ${summary.vm_stats.other}`);
    }
    if (hasStoppedItem && summary.vm_stats.stopped > 0) {
      parts.push(`已关机主机 ${summary.vm_stats.stopped}`);
    }
    if (visibleAccountIssues > 0) {
      parts.push(`异常账号 ${visibleAccountIssues}`);
    } else if (hasStoppedItem || hasOtherVmItem) {
      parts.push(`异常账号 ${issueAccountsCount}`);
    }
    if (visibleFailedOps > 0) {
      parts.push(`失败操作 ${visibleFailedOps}`);
    }
    if (visibleNoRegionAccounts > 0) {
      parts.push(`待配区域 ${visibleNoRegionAccounts}`);
    }
    if (parts.length === 0) {
      return `待处理事项 ${visibleAttentionList.length}`;
    }
    return parts.join(' · ');
  }, [
    visibleAttentionList,
    summary.vm_stats.other,
    summary.vm_stats.stopped,
    issueAccountsCount,
  ]);

  const hasDangerAttention = visibleAttentionList.some((item) => item.severity === 'danger');
  const isInitialLoading = authLoading || summaryQuery.isLoading;
  const errorMessage = `加载总览数据失败：${
    summaryQuery.error instanceof ApiError ? summaryQuery.error.message : '服务异常'
  }`;

  return (
    <>
      <TopBar
        title="总览"
        subtitle={latestSyncAt ? `上次同步 ${formatRelativeTime(latestSyncAt)}` : undefined}
        actions={
          <>
            <RefreshButton
              onRefresh={() => summaryQuery.refetch()}
              isFetching={summaryQuery.isFetching}
            />
            {canWrite && (
              <Button tone="primary" size="md" onClick={() => navigate('/instances/create')}>
                <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
                <span>新建云主机</span>
              </Button>
            )}
          </>
        }
      />

      <PageBody>
        {summaryQuery.isError && !summaryQuery.data ? (
          <section className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden">
            <ErrorState
              variant="block"
              message={errorMessage}
              onRetry={() => void summaryQuery.refetch()}
            />
          </section>
        ) : (
          <div className="flex flex-col gap-4">
            {summaryQuery.isError && (
              <ErrorState
                variant="inline"
                message={errorMessage}
                onRetry={() => void summaryQuery.refetch()}
              />
            )}

            {/* Row 1: 4 Equal KPI Blocks */}
            {isInitialLoading ? (
              <KpiSkeleton count={4} />
            ) : (
              <div className="grid grid-cols-1 sm:grid-cols-2 xl:grid-cols-4 gap-4 shrink-0">
                <KpiBlock
                  label="纳管云主机"
                  value={summary.vm_stats.total}
                  detail={`运行中 ${summary.vm_stats.running} · 已关机 ${summary.vm_stats.stopped}${
                    summary.vm_stats.other > 0 ? ` · 其他 ${summary.vm_stats.other}` : ''
                  }`}
                />
                <KpiBlock
                  label="运行中实例"
                  value={summary.vm_stats.running}
                  detail={`运行率 ${runningPct}% · 分布于 ${summary.by_region.length} 个区域`}
                />
                <KpiBlock
                  label="云账号接入"
                  value={summary.accounts.length}
                  detail={`健康 ${healthyAccountCount} · 已启用 ${totalEnabledRegions} 个区域`}
                />
                {visibleAttentionList.length > 0 ? (
                  <KpiBlock
                    label="需关注事项"
                    value={visibleAttentionList.length}
                    detail={attentionSummaryDetail}
                    valueClassName={
                      hasDangerAttention
                        ? 'text-[var(--color-status-danger)]'
                        : 'text-[var(--color-status-warning)]'
                    }
                    detailClassName={
                      issueAccountsCount > 0
                        ? hasDangerAttention
                          ? 'text-[var(--color-status-danger)]'
                          : 'text-[var(--color-status-warning)]'
                        : undefined
                    }
                  />
                ) : (
                  <KpiBlock
                    label="需关注事项"
                    value={0}
                    detail="账号与主机均正常"
                  />
                )}
              </div>
            )}

            {/* Row 2: Full-Width Actionable Attention Strip */}
            <section
              aria-busy={isInitialLoading || undefined}
              className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0"
            >
              <div className="min-h-[48px] px-5 py-3 border-b border-[var(--color-border)] flex flex-wrap items-center justify-between gap-3">
                <div className="flex items-center gap-2.5">
                  <h2 className="text-[14px] font-medium text-[var(--color-ink)]">需关注事项</h2>
                  <span className="text-[12px] text-[var(--color-ink-muted)] tabular-nums">
                    {visibleAttentionList.length} 项
                  </span>
                </div>
                {!isInitialLoading && visibleAttentionList.length > 0 && (
                  <Button tone="ghost" size="xs" onClick={dismissAllAttention}>
                    全部消除
                  </Button>
                )}
              </div>

              {isInitialLoading ? (
                <div
                  role="status"
                  aria-busy="true"
                  aria-label="加载中…"
                  className="px-5 py-3.5 flex items-center gap-3"
                >
                  <span className="sr-only">加载中…</span>
                  <div className="h-4 w-1/3 bg-[var(--color-surface-subtle)] rounded-[4px]" />
                  <div className="h-4 w-1/4 bg-[var(--color-surface-subtle)] rounded-[4px]" />
                </div>
              ) : visibleAttentionList.length === 0 ? (
                <div className="px-5 py-3.5 flex flex-wrap items-center justify-between gap-3">
                  <div className="flex items-center gap-2.5 min-w-0">
                    <CheckCircle2
                      size={16}
                      strokeWidth={1.5}
                      aria-hidden="true"
                      className="text-[var(--color-status-running-dot)] shrink-0"
                    />
                    <span className="text-[13px] font-medium text-[var(--color-ink)]">
                      账号与主机均正常
                    </span>
                    <span className="text-[12px] text-[var(--color-ink-muted)]">
                      所有纳管云账号与实例运行稳定
                    </span>
                  </div>
                  <Link
                    to="/instances"
                    className="inline-flex items-center justify-center h-7 px-2.5 rounded-[6px] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-xs)] text-[12px] font-medium text-[var(--color-ink)] hover:bg-[var(--color-surface-subtle)] hover:border-[var(--color-border-strong)] no-underline transition-colors duration-150 ease-[var(--ease-out)] shrink-0"
                  >
                    查看主机
                  </Link>
                </div>
              ) : (
                <div className="flex flex-col">
                  {visibleAttentionList.map((item) => (
                    <div
                      key={item.key}
                      className="px-5 py-3 border-b last:border-b-0 border-[var(--color-border)] flex flex-wrap items-center justify-between gap-x-4 gap-y-2"
                    >
                      <div className="flex flex-wrap items-center gap-x-2.5 gap-y-0.5 min-w-0 flex-1">
                        <span
                          aria-hidden="true"
                          className={[
                            'w-2 h-2 rounded-full shrink-0',
                            item.severity === 'danger'
                              ? 'bg-[var(--color-status-danger-dot)]'
                              : 'bg-[var(--color-status-warning-dot)]',
                          ].join(' ')}
                        />
                        <span className="text-[13px] font-medium text-[var(--color-ink)] leading-5">
                          {item.title}
                        </span>
                        {item.detail && (
                          <span className="text-[12px] font-mono text-[var(--color-ink-muted)] break-all">
                            {item.detail}
                          </span>
                        )}
                      </div>

                      <div className="flex items-center gap-2 shrink-0 ml-auto">
                        {canWrite &&
                          item.accountId &&
                          (item.kind === 'account_throttled' || item.kind === 'account_error') &&
                          (() => {
                            const isSyncing = isAccountSyncing(item.accountId);
                            return (
                              <Button
                                tone="ghost"
                                size="xs"
                                loading={isSyncing}
                                disabled={isSyncing}
                                onClick={() => triggerAccountSync(item.accountId!)}
                              >
                                {isSyncing ? '同步中…' : '重试'}
                              </Button>
                            );
                          })()}
                        <Link
                          to={item.href}
                          className="text-[12px] font-medium text-[var(--color-ink)] hover:underline no-underline whitespace-nowrap"
                        >
                          {item.linkLabel}
                        </Link>
                        <button
                          type="button"
                          aria-label="忽略此事项"
                          title="忽略此事项"
                          onClick={() => dismissAttentionItem(item.dismissKey)}
                          className="w-6 h-6 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)]"
                        >
                          <X size={14} strokeWidth={1.5} aria-hidden="true" />
                        </button>
                      </div>
                    </div>
                  ))}
                </div>
              )}
            </section>

            {/* Row 3: Aligned 7:5 Operational Status Row (Accounts Health + Provider Distribution) */}
            <div className="grid grid-cols-1 lg:grid-cols-12 gap-4 items-stretch">
              {/* Left 7-col: Cloud Accounts Sync Health */}
              <section
                aria-busy={isInitialLoading || undefined}
                className="lg:col-span-7 h-full flex flex-col bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0 min-w-0"
              >
                <div className="min-h-[48px] px-5 py-3 border-b border-[var(--color-border)] flex flex-wrap items-center justify-between gap-3 shrink-0">
                  <h2 className="text-[14px] font-medium text-[var(--color-ink)]">
                    云账号同步健康
                  </h2>
                  <div className="flex items-center gap-3">
                    <span className="text-[12px] text-[var(--color-ink-muted)] tabular-nums">
                      {summary.accounts.length} 个账号
                    </span>
                    {isAdmin && (
                      <Link
                        to="/accounts"
                        className="text-[12px] font-medium text-[var(--color-ink)] hover:underline no-underline"
                      >
                        管理账号
                      </Link>
                    )}
                  </div>
                </div>

                {isInitialLoading ? (
                  <TableSkeleton rows={3} columns={canWrite ? 4 : 3} />
                ) : summary.accounts.length === 0 ? (
                  <div className="flex-1 flex items-center justify-center">
                    <EmptyState
                      compact
                      icon={Cloud}
                      title="暂无云账号"
                      description={
                        isAdmin ? '接入云账号后即可自动同步多云实例与资源' : '请联系管理员接入云账号'
                      }
                      action={
                        isAdmin ? (
                          <Button tone="secondary" size="sm" onClick={() => navigate('/accounts')}>
                            接入云账号
                          </Button>
                        ) : undefined
                      }
                    />
                  </div>
                ) : (
                  <div
                    className="overflow-auto max-h-[320px] flex-1"
                    tabIndex={0}
                    role="region"
                    aria-label="云账号同步健康列表"
                  >
                    <table className="w-full border-separate border-spacing-0">
                      <thead>
                        <tr className="text-left text-[12px] font-medium text-[var(--color-ink-muted)]">
                          <th
                            scope="col"
                            className="sticky top-0 z-10 bg-[var(--color-ground)] border-b border-[var(--color-border)] py-2.5 px-3 whitespace-nowrap"
                          >
                            账号名称
                          </th>
                          <th
                            scope="col"
                            className="sticky top-0 z-10 bg-[var(--color-ground)] border-b border-[var(--color-border)] py-2.5 px-3 whitespace-nowrap"
                          >
                            健康状态
                          </th>
                          <th
                            scope="col"
                            className="sticky top-0 z-10 bg-[var(--color-ground)] border-b border-[var(--color-border)] py-2.5 px-3 whitespace-nowrap"
                          >
                            最近同步 / 耗时
                          </th>
                          {canWrite && (
                            <th
                              scope="col"
                              className="sticky top-0 z-10 bg-[var(--color-ground)] border-b border-[var(--color-border)] py-2.5 px-3 text-right whitespace-nowrap"
                            >
                              操作
                            </th>
                          )}
                        </tr>
                      </thead>
                      <tbody>
                        {sortedAccounts.map((acc) => {
                          const health = mapAccountHealth(acc.health_status);
                          const durationStr = formatDurationMs(acc.last_sync_duration_ms);
                          const accountSubline = `${acc.enabled_region_count} 个区域${
                            acc.group_name ? ` · ${acc.group_name}` : ''
                          }`;
                          return (
                            <tr
                              key={acc.id}
                              className="group hover:bg-[var(--color-surface-subtle)] transition-colors duration-150 ease-[var(--ease-out)]"
                            >
                              <td className="py-3 px-3 whitespace-nowrap border-b border-[var(--color-border)] group-last:border-b-0">
                                <ProviderMark
                                  provider={acc.provider}
                                  label={acc.name}
                                  subtitle={accountSubline}
                                  className="max-w-[168px] xl:max-w-[200px]"
                                />
                              </td>
                              <td className="py-3 px-3 whitespace-nowrap border-b border-[var(--color-border)] group-last:border-b-0">
                                <StatusPill state={health.state} label={health.label} />
                              </td>
                              <td className="py-3 px-3 whitespace-nowrap border-b border-[var(--color-border)] group-last:border-b-0">
                                <div className="flex items-center gap-1.5 font-mono text-[12px] tabular-nums text-[var(--color-ink-secondary)]">
                                  <span>{formatRelativeTime(acc.last_sync_at)}</span>
                                  {durationStr && (
                                    <span className="text-[var(--color-ink-muted)]">
                                      {durationStr}
                                    </span>
                                  )}
                                </div>
                                {acc.last_error && (
                                  <div
                                    title={acc.last_error}
                                    className="mt-0.5 max-w-[180px] xl:max-w-[220px] whitespace-normal break-words line-clamp-2 text-[12px] text-[var(--color-status-danger)]"
                                  >
                                    {acc.last_error}
                                  </div>
                                )}
                              </td>
                              {canWrite && (
                                <td className="py-3 px-3 text-right whitespace-nowrap border-b border-[var(--color-border)] group-last:border-b-0">
                                  {(() => {
                                    const isSyncing = isAccountSyncing(acc.id);
                                    return (
                                      <Button
                                        tone="secondary"
                                        size="xs"
                                        loading={isSyncing}
                                        disabled={isSyncing}
                                        onClick={() => triggerAccountSync(acc.id)}
                                      >
                                        {isSyncing ? '同步中' : '同步'}
                                      </Button>
                                    );
                                  })()}
                                </td>
                              )}
                            </tr>
                          );
                        })}
                      </tbody>
                    </table>
                  </div>
                )}
              </section>

              {/* Right 5-col: Cloud Provider Distribution */}
              <section
                aria-busy={isInitialLoading || undefined}
                className="lg:col-span-5 h-full flex flex-col bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0 min-w-0"
              >
                <div className="min-h-[48px] px-5 py-3 border-b border-[var(--color-border)] flex flex-wrap items-center justify-between gap-3 shrink-0">
                  <h2 className="text-[14px] font-medium text-[var(--color-ink)]">云厂商分布</h2>
                  <span className="text-[12px] text-[var(--color-ink-muted)] tabular-nums">
                    {summary.vm_stats.running} / {summary.vm_stats.total} 运行中
                  </span>
                </div>

                {isInitialLoading ? (
                  <div
                    role="status"
                    aria-busy="true"
                    aria-label="加载中…"
                    className="p-5 flex flex-col gap-4 flex-1"
                  >
                    <span className="sr-only">加载中…</span>
                    <div className="h-4 w-full bg-[var(--color-surface-subtle)] rounded-[4px]" />
                    <div className="h-4 w-full bg-[var(--color-surface-subtle)] rounded-[4px]" />
                    <div className="h-4 w-full bg-[var(--color-surface-subtle)] rounded-[4px]" />
                  </div>
                ) : (
                  <div className="p-5 flex flex-col gap-4 flex-1">
                    {summary.by_provider.map((dist) => {
                      const pct = dist.total > 0 ? Math.round((dist.running / dist.total) * 100) : 0;
                      const clampedPct = Math.min(100, Math.max(0, pct));
                      const regions = summary.by_region.filter((r) => r.provider === dist.provider);
                      return (
                        <div
                          key={dist.provider}
                          data-provider-row={dist.provider}
                          className={[
                            'flex flex-col gap-2',
                            dist.total === 0 ? 'opacity-55' : '',
                          ]
                            .filter(Boolean)
                            .join(' ')}
                        >
                          <div className="flex items-center justify-between gap-2">
                            <ProviderMark provider={dist.provider} />
                            <Link
                              to={`/instances?provider=${dist.provider}`}
                              className="font-mono text-[12px] tabular-nums text-[var(--color-ink)] hover:underline no-underline"
                            >
                              <span className="font-semibold">{dist.running}</span>{' '}
                              <span className="text-[var(--color-ink-muted)]">/ {dist.total}</span>
                            </Link>
                          </div>

                          <div className="h-1.5 rounded-[4px] bg-[var(--color-surface-subtle)] overflow-hidden">
                            <div
                              data-provider-bar={dist.provider}
                              className={[
                                'h-full w-full rounded-[4px] opacity-75 origin-left transition-transform duration-300 ease-[var(--ease-out)] motion-reduce:transition-none',
                                PROVIDER_BAR_CLASSES[dist.provider],
                              ].join(' ')}
                              style={{ transform: `scaleX(${clampedPct / 100})` }}
                            />
                          </div>

                          {regions.length > 0 && (
                            <div className="flex flex-wrap gap-1.5">
                              {regions.map((region) => (
                                <Link
                                  key={`${region.provider}-${region.region_id}`}
                                  to={`/instances?provider=${region.provider}&region_id=${encodeURIComponent(region.region_id)}`}
                                  className="inline-flex items-center px-2 py-0.5 leading-4 rounded-[6px] bg-[var(--color-surface-subtle)] border border-[var(--color-border)] font-mono text-[11px] tabular-nums whitespace-nowrap text-[var(--color-ink-secondary)] hover:border-[var(--color-border-strong)] hover:text-[var(--color-ink)] no-underline transition-colors duration-150 ease-[var(--ease-out)]"
                                >
                                  {region.region_id} ({region.total})
                                </Link>
                              ))}
                            </div>
                          )}
                        </div>
                      );
                    })}
                  </div>
                )}
              </section>
            </div>

            {/* Row 4: Full-Width Recent Operations / Audit Activity Feed */}
            <section
              aria-busy={isInitialLoading || undefined}
              className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0"
            >
              <div className="min-h-[48px] px-5 py-2 border-b border-[var(--color-border)] flex flex-wrap items-center justify-between gap-3">
                <h2 className="text-[14px] font-medium text-[var(--color-ink)]">
                  最近操作与审计动态
                </h2>
                <div className="flex flex-wrap items-center gap-3">
                  <SegmentedControl
                    ariaLabel="动态类型筛选"
                    value={activityTab}
                    onChange={setActivityTab}
                    options={ACTIVITY_TABS}
                  />
                  {isAdmin && (
                    <Link
                      to="/audit-logs"
                      className="text-[12px] font-medium text-[var(--color-ink)] hover:underline no-underline"
                    >
                      全部日志
                    </Link>
                  )}
                </div>
              </div>

              {isInitialLoading ? (
                <TableSkeleton rows={4} columns={5} />
              ) : activities.length === 0 ? (
                <EmptyState
                  compact
                  icon={Activity}
                  title="暂无动态记录"
                  description={
                    activityTab === 'all'
                      ? '执行云主机或控制台操作后将在此展示最新动态'
                      : '当前筛选分类下暂无动态记录'
                  }
                  action={
                    activityTab !== 'all' ? (
                      <Button tone="secondary" size="sm" onClick={() => setActivityTab('all')}>
                        查看全部动态
                      </Button>
                    ) : (
                      <Button tone="secondary" size="sm" onClick={() => navigate('/instances')}>
                        查看主机
                      </Button>
                    )
                  }
                />
              ) : (
                <div
                  className="overflow-x-auto"
                  tabIndex={0}
                  role="region"
                  aria-label="最近操作与审计动态列表"
                >
                  <table className="w-full border-collapse">
                    <thead>
                      <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)] text-left text-[12px] font-medium text-[var(--color-ink-muted)]">
                        <th scope="col" className="py-2.5 px-3 whitespace-nowrap">时间 / 执行人</th>
                        <th scope="col" className="py-2.5 px-3 whitespace-nowrap">操作</th>
                        <th scope="col" className="py-2.5 px-3 whitespace-nowrap">目标对象</th>
                        <th scope="col" className="py-2.5 px-3 whitespace-nowrap">状态</th>
                        <th scope="col" className="py-2.5 px-3 text-right whitespace-nowrap">耗时</th>
                      </tr>
                    </thead>
                    <tbody>
                      {activities.map((entry) => {
                        const statusDisplay = mapOperationStatus(entry.status);
                        return (
                          <tr
                            key={entry.key}
                            className="border-b last:border-b-0 border-[var(--color-border)] hover:bg-[var(--color-surface-subtle)] transition-colors duration-150 ease-[var(--ease-out)]"
                          >
                            <td className="py-3 px-3 whitespace-nowrap">
                              <div className="font-mono text-[12px] leading-4 tabular-nums text-[var(--color-ink-muted)]">
                                {formatDateTime(entry.timestamp)}
                              </div>
                              <div
                                title={entry.actor}
                                className="mt-0.5 max-w-[140px] truncate text-[12px] leading-4 text-[var(--color-ink)]"
                              >
                                {entry.actor}
                              </div>
                            </td>
                            <td className="py-3 px-3 whitespace-nowrap">
                              <span
                                title={entry.actionCode}
                                className="text-[13px] leading-4 text-[var(--color-ink)]"
                              >
                                {entry.actionLabel}
                              </span>
                            </td>
                            <td className="py-3 px-3 whitespace-nowrap">
                              {entry.targetHref ? (
                                <Link
                                  to={entry.targetHref}
                                  title={entry.targetTitle ?? entry.targetLabel}
                                  className="font-mono text-[12px] leading-4 font-medium text-[var(--color-ink)] hover:underline no-underline block max-w-[220px] xl:max-w-[320px] truncate"
                                >
                                  {entry.targetLabel}
                                </Link>
                              ) : (
                                <span
                                  title={entry.targetTitle ?? entry.targetLabel}
                                  className="font-mono text-[12px] leading-4 text-[var(--color-ink-secondary)] block max-w-[220px] xl:max-w-[320px] truncate"
                                >
                                  {entry.targetLabel}
                                </span>
                              )}
                            </td>
                            <td className="py-3 px-3 whitespace-nowrap align-middle">
                              <div className="flex items-center justify-between gap-2">
                                <StatusPill
                                  state={statusDisplay.state}
                                  label={statusDisplay.label}
                                />
                                {entry.status.toLowerCase() === 'failed' && entry.errorMessage && (
                                  <Button
                                    tone="danger"
                                    size="xs"
                                    onClick={() => setErrorModalEntry(entry)}
                                  >
                                    查看报错
                                  </Button>
                                )}
                              </div>
                            </td>
                            <td
                              data-slot="activity-duration"
                              className="py-3 px-3 text-right whitespace-nowrap align-middle font-mono text-[12px] tabular-nums text-[var(--color-ink-muted)]"
                            >
                              {entry.durationText || '—'}
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
              )}
            </section>
          </div>
        )}
      </PageBody>

      {errorModalEntry && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center bg-[var(--color-ink)]/35 px-4 py-6 overflow-hidden overscroll-contain"
          onMouseDown={(e) => {
            if (e.target === e.currentTarget) setErrorModalEntry(null);
          }}
        >
          <div
            ref={errorModalRef}
            tabIndex={-1}
            role="dialog"
            aria-modal="true"
            aria-labelledby={errorModalTitleId}
            className="cloudex-overlay-enter w-full max-w-[600px] max-h-[90vh] max-h-[90dvh] flex flex-col rounded-[16px] bg-[var(--color-surface)] border border-[var(--color-border)] shadow-[var(--shadow-lg)] overflow-hidden overscroll-contain"
          >
            <div className="px-6 py-4 border-b border-[var(--color-border)] flex items-center justify-between gap-3 shrink-0">
              <div className="min-w-0">
                <h2 id={errorModalTitleId} className="text-[15px] font-semibold text-[var(--color-ink)]">
                  报错详情
                </h2>
                <p className="mt-0.5 text-[12px] text-[var(--color-ink-muted)] font-mono truncate">
                  {errorModalEntry.actionLabel} · {errorModalEntry.targetLabel} ·{' '}
                  {formatDateTime(errorModalEntry.timestamp)}
                </p>
              </div>
              <button
                type="button"
                aria-label="关闭报错详情弹窗"
                onClick={() => setErrorModalEntry(null)}
                className="w-7 h-7 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] shrink-0"
              >
                <X size={16} strokeWidth={1.5} aria-hidden="true" />
              </button>
            </div>

            <div className="p-6 overflow-y-auto overscroll-contain flex flex-col gap-3">
              <div className="flex items-center justify-between gap-2">
                <span className="text-[12px] font-medium text-[var(--color-status-danger)]">
                  错误详情
                </span>
                <div className="flex items-center gap-2">
                  <Button
                    tone="secondary"
                    size="sm"
                    onClick={() => void handleCopyError()}
                  >
                    {copiedError ? (
                      <>
                        <Check size={14} strokeWidth={1.5} aria-hidden="true" />
                        <span>已复制</span>
                      </>
                    ) : (
                      <>
                        <Copy size={14} strokeWidth={1.5} aria-hidden="true" />
                        <span>复制报错</span>
                      </>
                    )}
                  </Button>
                  <span role="status" aria-live="polite" className="sr-only">
                    {copyStatusText}
                  </span>
                </div>
              </div>
              <pre className="m-0 rounded-[8px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] p-3.5 whitespace-pre-wrap break-words font-mono text-[12px] leading-[18px] text-[var(--color-status-danger)] max-h-[360px] overflow-y-auto overscroll-contain">
                {formatErrorDetail(errorModalEntry.errorMessage)}
              </pre>
            </div>

            <div className="px-6 py-4 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex justify-end shrink-0">
              <Button tone="secondary" size="md" onClick={() => setErrorModalEntry(null)}>
                关闭
              </Button>
            </div>
          </div>
        </div>
      )}
    </>
  );
}
