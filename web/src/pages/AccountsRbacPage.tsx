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
  Check,
  ChevronDown,
  ChevronRight,
  Cloud,
  Compass,
  Plus,
  RefreshCw,
  Search,
  Upload,
  Users,
  X,
} from 'lucide-react';
import { useEffect, useId, useMemo, useRef, useState, type ChangeEvent, type FormEvent } from 'react';
import { ProviderMark } from '../components/cloud/ProviderMark';
import { useOperationCenter } from '../components/layout/OperationTrackerBar';
import { PageBody, TopBar } from '../components/layout/TopBar';
import { ConfirmActionModal } from '../components/resources/ResourceShared';
import { Button } from '../components/ui/Button';
import { EmptyState } from '../components/ui/EmptyState';
import { ErrorState } from '../components/ui/ErrorState';
import { Input } from '../components/ui/Input';
import { PasswordRuleList } from '../components/ui/PasswordRuleList';
import { RefreshButton } from '../components/ui/RefreshButton';
import { Select } from '../components/ui/Select';
import { TableSkeleton } from '../components/ui/Skeleton';
import { StatusPill } from '../components/ui/StatusPill';
import { ApiError, apiFetch } from '../lib/api';
import { useAuth, type UserRole } from '../lib/auth';
import type { CloudProvider } from '../lib/capabilities';
import {
  formatDateTime,
  formatRelativeTime,
  formatRoleLabel,
  mapAccountHealth,
  mapOperationStatus,
} from '../lib/format';
import { handleTabListKeyDown, isImeComposing, useDialogFocus } from '../lib/keyboard';
import { validatePanelPassword } from '../lib/password';

export interface CloudAccountItem {
  id: string;
  name: string;
  provider: CloudProvider;
  cloud_env: string;
  credential_hint: string;
  proxy_url: string;
  group_name: string;
  sync_interval_minutes: number;
  health_status: string;
  last_sync_at?: string | null;
  last_error: string;
  backoff_until?: string | null;
  region_count: number;
  enabled_region_count: number;
  created_at: string;
  updated_at: string;
}

export interface AccountRegionItem {
  id: string;
  account_id: string;
  region_id: string;
  region_name: string;
  enabled: boolean;
  last_sync_at?: string | null;
  vm_count: number;
}

export interface ProbeRegionItem {
  region_id: string;
  region_name: string;
  enabled: boolean;
  vm_count: number;
  recommended: boolean;
  error?: string;
}

export interface ProbeRegionsResponse {
  account_id: string;
  probed_count: number;
  recommended_region_ids: string[];
  regions: ProbeRegionItem[];
}

export interface ResourceDiffStats {
  created?: number;
  updated?: number;
  deleted?: number;
}

export interface SyncTaskStats {
  zones?: number;
  vpcs?: ResourceDiffStats;
  subnets?: ResourceDiffStats;
  eips?: ResourceDiffStats;
  security_groups?: ResourceDiffStats;
  disks?: ResourceDiffStats;
  vms?: ResourceDiffStats;
  snapshots?: ResourceDiffStats;
  images?: ResourceDiffStats;
  duration_ms?: number;
  regions_total?: number;
  regions_done?: number;
  regions_failed?: number;
}

export interface SyncTaskNode {
  id: string;
  parent_id?: string | null;
  account_id: string;
  account_name?: string;
  provider?: CloudProvider;
  region_id: string;
  trigger_source: string;
  status: string;
  stats: SyncTaskStats;
  error_message: string;
  started_at: string;
  finished_at?: string | null;
  children: SyncTaskNode[];
}

export interface UserGrantsView {
  user_id: string;
  account_ids: string[];
  group_names: string[];
}

export interface UserItem {
  id: string;
  username: string;
  display_name: string;
  role: UserRole;
  enabled: boolean;
  grants?: UserGrantsView;
  created_at: string;
  updated_at: string;
}

type PageTab = 'accounts' | 'members';
const ACCOUNT_TABS: readonly PageTab[] = ['accounts', 'members'];
export type AccountsRbacSection = 'all' | 'accounts' | 'members';

export interface AccountsRbacPageProps {
  section?: AccountsRbacSection;
}

export interface DiscoveredAzureSubscription {
  subscription_id: string;
  display_name: string;
  state: string;
  tenant_id?: string;
}

const ROLE_LABELS: Record<UserRole, string> = {
  admin: '管理员',
  operator: '运维人员',
  viewer: '只读访客',
};

function roleBadgeClass(role: UserRole): string {
  switch (role) {
    case 'admin':
      return 'bg-[var(--color-surface-subtle)] border-[var(--color-border-strong)] text-[var(--color-ink)]';
    case 'operator':
      return 'bg-[var(--color-surface-subtle)] border-[var(--color-border)] text-[var(--color-ink-secondary)]';
    case 'viewer':
    default:
      return 'bg-[var(--color-ground)] border-[var(--color-border)] text-[var(--color-ink-muted)]';
  }
}

function formatSyncTriggerSource(source?: string): string {
  switch (source) {
    case 'manual':
      return '手动触发';
    case 'post_op':
      return '操作后同步';
    case 'post_delete':
      return '删除后同步';
    default:
      return '定时调度';
  }
}

function cloudEnvDisplay(provider: CloudProvider, env: string): string {
  if (provider === 'google') return '全球';
  if (env.toLowerCase().includes('china')) return '中国区';
  if (env.toLowerCase().includes('usgov')) return '美国政府云';
  return '国际区';
}

function defaultCloudEnvForProvider(provider: CloudProvider): string {
  switch (provider) {
    case 'aws':
      return 'InternationalCloud';
    case 'azure':
      return 'AzurePublicCloud';
    case 'google':
      return '';
  }
}

function isTaskActive(status?: string): boolean {
  const s = (status ?? '').trim().toLowerCase();
  return s === 'pending' || s === 'running';
}

function formatSyncStats(stats?: SyncTaskStats): string {
  if (!stats) return '';
  const parts: string[] = [];

  if (typeof stats.regions_total === 'number' && stats.regions_total > 0) {
    const done = stats.regions_done ?? 0;
    const failed = stats.regions_failed ?? 0;
    parts.push(
      failed > 0
        ? `区域 ${done}/${stats.regions_total} (失败 ${failed})`
        : `区域 ${done}/${stats.regions_total}`,
    );
  }

  if (stats.vms) {
    const created = stats.vms.created ?? 0;
    const updated = stats.vms.updated ?? 0;
    const deleted = stats.vms.deleted ?? 0;
    if (created > 0 || updated > 0 || deleted > 0 || typeof stats.duration_ms === 'number') {
      parts.push(`VM 新增 ${created} · 更新 ${updated} · 删除 ${deleted}`);
    }
  }

  if (typeof stats.duration_ms === 'number' && stats.duration_ms > 0) {
    parts.push(`${(stats.duration_ms / 1000).toFixed(1)}s`);
  }

  return parts.join(' · ');
}

function errorMessage(err: unknown, fallback: string): string {
  if (err instanceof ApiError) return err.message;
  if (err instanceof Error && err.message) return err.message;
  return fallback;
}

/**
 * Screen 06: Multi-Cloud Accounts, Active Region Probing, 2-level Sync Task Tree, and User RBAC Grants (Doop 7O1wYq6VpN).
 */
export function AccountsRbacPage({ section = 'all' }: AccountsRbacPageProps = {}) {
  const { isLoading: authLoading, hasRole, user: currentUser } = useAuth();
  const isAdmin = hasRole('admin');
  const queryClient = useQueryClient();
  const { syncTasks: globalSyncTasks, notify } = useOperationCenter();

  const [activeTab, setActiveTab] = useState<PageTab>(section === 'members' ? 'members' : 'accounts');

  useEffect(() => {
    if (section === 'accounts' && activeTab !== 'accounts') {
      setActiveTab('accounts');
    } else if (section === 'members' && activeTab !== 'members') {
      setActiveTab('members');
    }
  }, [section, activeTab]);
  const [configAccountId, setConfigAccountId] = useState<string | null>(null);
  const [syncSectionOpen, setSyncSectionOpen] = useState(false);
  const [expandedTaskIds, setExpandedTaskIds] = useState<Record<string, boolean>>({});
  const syncSectionBodyId = useId();
  const prevActiveSyncCountRef = useRef(0);
  const [pendingSyncAccountIds, setPendingSyncAccountIds] = useState<Set<string>>(() => new Set());
  const pendingSyncAccountIdsRef = useRef<Set<string>>(new Set());
  const [cancellingTaskIds, setCancellingTaskIds] = useState<Set<string>>(() => new Set());
  const cancellingTaskIdsRef = useRef<Set<string>>(new Set());
  const [togglingUserIds, setTogglingUserIds] = useState<Set<string>>(() => new Set());
  const togglingUserIdsRef = useRef<Set<string>>(new Set());

  // Modals
  const [accountModal, setAccountModal] = useState<{
    open: boolean;
    editing: CloudAccountItem | null;
  }>({ open: false, editing: null });
  const [userModal, setUserModal] = useState<{
    open: boolean;
    editing: UserItem | null;
  }>({ open: false, editing: null });
  const [grantsUser, setGrantsUser] = useState<UserItem | null>(null);
  const [deleteAccountTarget, setDeleteAccountTarget] = useState<CloudAccountItem | null>(null);
  const [deleteUserTarget, setDeleteUserTarget] = useState<UserItem | null>(null);

  const accountsQuery = useQuery({
    queryKey: ['accounts', 'admin-page'],
    queryFn: () => apiFetch<CloudAccountItem[]>('/api/v1/accounts'),
    enabled: !authLoading && isAdmin,
  });

  const usersQuery = useQuery({
    queryKey: ['users', 'admin-page'],
    queryFn: () => apiFetch<UserItem[]>('/api/v1/users'),
    enabled: !authLoading && isAdmin,
  });

  const syncTasksQuery = useQuery({
    queryKey: ['sync-tasks', 'tree'],
    queryFn: () => apiFetch<SyncTaskNode[]>('/api/v1/sync-tasks?limit=20'),
    enabled: !authLoading && isAdmin && activeTab === 'accounts',
    refetchInterval: (query) => {
      if (query.state.status === 'error') return false;
      const list = query.state.data ?? [];
      const hasActive = list.some(
        (root) => isTaskActive(root.status) || root.children.some((c) => isTaskActive(c.status)),
      );
      return hasActive ? 3000 : false;
    },
  });

  const accounts = useMemo(() => accountsQuery.data ?? [], [accountsQuery.data]);
  const users = useMemo(() => usersQuery.data ?? [], [usersQuery.data]);
  const syncTasks = useMemo(() => syncTasksQuery.data ?? [], [syncTasksQuery.data]);

  useEffect(() => {
    if (activeTab !== 'accounts' && configAccountId !== null) {
      setConfigAccountId(null);
    }
  }, [activeTab, configAccountId]);

  useEffect(() => {
    if (!configAccountId || accountsQuery.isLoading) return;
    if (!accounts.some((a) => a.id === configAccountId)) {
      setConfigAccountId(null);
    }
  }, [accounts, accountsQuery.isLoading, configAccountId]);

  const configAccount = useMemo(
    () => (configAccountId ? accounts.find((a) => a.id === configAccountId) ?? null : null),
    [accounts, configAccountId],
  );

  const syncMutation = useMutation({
    mutationFn: ({
      accountId,
      regionId,
    }: {
      accountId: string;
      regionId?: string;
      silent?: boolean;
    }) =>
      apiFetch<{ task_id: string }>(`/api/v1/accounts/${accountId}/sync`, {
        method: 'POST',
        json: regionId ? { region_id: regionId } : {},
      }),
    onSuccess: (_res, vars) => {
      if (!vars.silent) {
        notify({
          tone: 'info',
          title: vars.regionId ? `已触发区域 ${vars.regionId} 同步` : '已触发全账号资源同步',
        });
      }
      void queryClient.invalidateQueries({ queryKey: ['sync-tasks'] });
      void queryClient.invalidateQueries({ queryKey: ['accounts'] });
    },
    onError: (err) => {
      const msg = errorMessage(err, '触发同步失败');
      notify({ tone: 'danger', title: '触发同步失败', message: msg });
      if (err instanceof ApiError && err.code === 'OPERATION_IN_PROGRESS') {
        void queryClient.invalidateQueries({ queryKey: ['sync-tasks'] });
      }
    },
    onSettled: (_res, _err, vars) => {
      pendingSyncAccountIdsRef.current.delete(vars.accountId);
      setPendingSyncAccountIds((prev) => {
        if (!prev.has(vars.accountId)) return prev;
        const next = new Set(prev);
        next.delete(vars.accountId);
        return next;
      });
    },
  });

  const activeSyncAccountIds = useMemo(() => {
    const ids = new Set<string>();
    for (const task of [...syncTasks, ...globalSyncTasks]) {
      if (isTaskActive(task.status) && task.account_id) {
        ids.add(task.account_id);
      }
      for (const child of task.children ?? []) {
        if (isTaskActive(child.status) && (child.account_id || task.account_id)) {
          ids.add(child.account_id || task.account_id);
        }
      }
    }
    return ids;
  }, [syncTasks, globalSyncTasks]);

  const isAccountSyncing = (accountId: string) =>
    pendingSyncAccountIds.has(accountId) || activeSyncAccountIds.has(accountId);

  const triggerAccountSync = (accountId: string) => {
    if (pendingSyncAccountIdsRef.current.has(accountId) || isAccountSyncing(accountId)) {
      return;
    }
    pendingSyncAccountIdsRef.current.add(accountId);
    setPendingSyncAccountIds((prev) => {
      const next = new Set(prev);
      next.add(accountId);
      return next;
    });
    syncMutation.mutate({ accountId });
  };

  const cancelTaskMutation = useMutation({
    mutationFn: (taskId: string) =>
      apiFetch<{ task_id: string; canceled: boolean }>(`/api/v1/sync-tasks/${taskId}/cancel`, {
        method: 'POST',
        json: {},
      }),
    onSuccess: () => {
      notify({ tone: 'info', title: '已请求取消同步任务' });
      void queryClient.invalidateQueries({ queryKey: ['sync-tasks'] });
    },
    onError: (err) => {
      const msg = errorMessage(err, '取消任务失败');
      notify({ tone: 'danger', title: '取消同步任务失败', message: msg });
    },
    onSettled: (_res, _err, taskId) => {
      cancellingTaskIdsRef.current.delete(taskId);
      setCancellingTaskIds((prev) => {
        if (!prev.has(taskId)) return prev;
        const next = new Set(prev);
        next.delete(taskId);
        return next;
      });
    },
  });

  const triggerCancelTask = (taskId: string) => {
    if (cancellingTaskIdsRef.current.has(taskId)) return;
    cancellingTaskIdsRef.current.add(taskId);
    setCancellingTaskIds((prev) => {
      const next = new Set(prev);
      next.add(taskId);
      return next;
    });
    cancelTaskMutation.mutate(taskId);
  };

  const deleteAccountMutation = useMutation({
    mutationFn: (accountId: string) =>
      apiFetch<{ deleted: boolean }>(`/api/v1/accounts/${accountId}`, {
        method: 'DELETE',
      }),
    onSuccess: (_res, deletedAccountId) => {
      setDeleteAccountTarget(null);
      setConfigAccountId((prev) => (prev === deletedAccountId ? null : prev));
      notify({ tone: 'success', title: '云账号已删除' });
      void queryClient.invalidateQueries({ queryKey: ['accounts'] });
      void queryClient.invalidateQueries({ queryKey: ['sync-tasks'] });
      void queryClient.invalidateQueries({ queryKey: ['vms'] });
      void queryClient.invalidateQueries({ queryKey: ['disks'] });
      void queryClient.invalidateQueries({ queryKey: ['eips'] });
      void queryClient.invalidateQueries({ queryKey: ['security-groups'] });
      void queryClient.invalidateQueries({ queryKey: ['snapshots'] });
      void queryClient.invalidateQueries({ queryKey: ['images'] });
      void queryClient.invalidateQueries({ queryKey: ['vpcs'] });
      void queryClient.invalidateQueries({ queryKey: ['dashboard'] });
    },
    onError: () => {},
  });

  const toggleUserEnabledMutation = useMutation({
    mutationFn: ({ userId, enabled }: { userId: string; enabled: boolean }) =>
      apiFetch<UserItem>(`/api/v1/users/${userId}`, {
        method: 'PATCH',
        json: { enabled },
      }),
    onSuccess: (_res, vars) => {
      notify({
        tone: 'success',
        title: vars.enabled ? '成员已启用' : '成员已禁用',
      });
      void queryClient.invalidateQueries({ queryKey: ['users'] });
    },
    onError: (err) => {
      const msg = errorMessage(err, '更新成员状态失败');
      notify({ tone: 'danger', title: '更新成员状态失败', message: msg });
    },
    onSettled: (_res, _err, vars) => {
      togglingUserIdsRef.current.delete(vars.userId);
      setTogglingUserIds((prev) => {
        if (!prev.has(vars.userId)) return prev;
        const next = new Set(prev);
        next.delete(vars.userId);
        return next;
      });
    },
  });

  const triggerToggleUserEnabled = (target: UserItem) => {
    if (togglingUserIdsRef.current.has(target.id)) return;
    togglingUserIdsRef.current.add(target.id);
    setTogglingUserIds((prev) => {
      const next = new Set(prev);
      next.add(target.id);
      return next;
    });
    toggleUserEnabledMutation.mutate({
      userId: target.id,
      enabled: !target.enabled,
    });
  };

  const deleteUserMutation = useMutation({
    mutationFn: (userId: string) =>
      apiFetch<{ deleted: boolean }>(`/api/v1/users/${userId}`, {
        method: 'DELETE',
      }),
    onSuccess: () => {
      setDeleteUserTarget(null);
      notify({ tone: 'success', title: '成员已删除' });
      void queryClient.invalidateQueries({ queryKey: ['users'] });
    },
    onError: () => {},
  });

  const activeSyncCount = useMemo(
    () =>
      syncTasks.filter(
        (t) => isTaskActive(t.status) || t.children.some((c) => isTaskActive(c.status)),
      ).length,
    [syncTasks],
  );

  useEffect(() => {
    if (activeSyncCount > 0 && prevActiveSyncCountRef.current === 0) {
      setSyncSectionOpen(true);
    }
    prevActiveSyncCountRef.current = activeSyncCount;
  }, [activeSyncCount]);

  const accountNameMap = useMemo(() => {
    const map = new Map<string, string>();
    for (const acc of accounts) {
      map.set(acc.id, acc.name);
    }
    return map;
  }, [accounts]);

  const knownGroupNames = useMemo(() => {
    const set = new Set<string>();
    for (const acc of accounts) {
      if (acc.group_name) set.add(acc.group_name);
    }
    return Array.from(set).sort();
  }, [accounts]);

  const pageTitle =
    section === 'accounts' ? '云账号' : section === 'members' ? '成员与权限' : '账号与成员';
  const pageSubtitle =
    section === 'accounts'
      ? `${accounts.length} 个云账号`
      : section === 'members'
        ? `${users.length} 名控制台成员`
        : `${accounts.length} 个云账号 / ${users.length} 名成员`;

  if (!authLoading && !isAdmin) {
    return (
      <>
        <TopBar title={pageTitle} subtitle="仅管理员可访问" />
        <PageBody>
          <div
            role="alert"
            className="rounded-[12px] border border-[var(--color-status-danger-border)] bg-[var(--color-surface)] p-6 shadow-[var(--shadow-xs)] text-[13px] text-[var(--color-status-danger)]"
          >
            仅管理员可访问
          </div>
        </PageBody>
      </>
    );
  }

  return (
    <>
      <TopBar
        title={pageTitle}
        subtitle={pageSubtitle}
        actions={
          activeTab === 'accounts' ? (
            <>
              <RefreshButton
                ariaLabel="刷新云账号列表"
                isFetching={accountsQuery.isFetching}
                onRefresh={() => accountsQuery.refetch()}
              />
              <Button
                tone="primary"
                size="md"
                onClick={() => setAccountModal({ open: true, editing: null })}
              >
                <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
                <span>添加账号</span>
              </Button>
            </>
          ) : (
            <>
              <RefreshButton
                ariaLabel="刷新成员列表"
                isFetching={usersQuery.isFetching}
                onRefresh={() => usersQuery.refetch()}
              />
              <Button
                tone="primary"
                size="md"
                onClick={() => setUserModal({ open: true, editing: null })}
              >
                <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
                <span>添加成员</span>
              </Button>
            </>
          )
        }
      />

      {/* Full-Bleed Sticky Secondary Tab Bar below TopBar (only shown in combined view) */}
      {section === 'all' && (
        <div className="sticky top-14 z-10 bg-[var(--color-surface)] border-b border-[var(--color-border)] px-6 xl:px-8 shrink-0">
          <div
            role="tablist"
            aria-label="账号与成员页面视图"
            className="w-full max-w-[1440px] mx-auto h-12 flex items-center gap-6"
          >
            <button
              id="accounts-tab-accounts"
              type="button"
              role="tab"
              aria-selected={activeTab === 'accounts'}
              aria-controls="accounts-panel-accounts"
              tabIndex={activeTab === 'accounts' ? 0 : -1}
              onKeyDown={(e) => handleTabListKeyDown(e, ACCOUNT_TABS, activeTab, setActiveTab)}
              onClick={() => setActiveTab('accounts')}
              className={[
                'relative h-12 inline-flex items-center gap-1.5 text-[13px] font-medium cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] whitespace-nowrap shrink-0',
                activeTab === 'accounts'
                  ? 'text-[var(--color-ink)] after:content-[""] after:absolute after:inset-x-0 after:bottom-0 after:border-b-2 after:border-[var(--color-ink)] forced-colors:after:border-[Highlight]'
                  : 'text-[var(--color-ink-secondary)] hover:text-[var(--color-ink)]',
              ].join(' ')}
            >
              <span>云账号</span>
              <span
                className={[
                  'font-mono text-[12px] font-medium tabular-nums leading-4',
                  activeTab === 'accounts'
                    ? 'text-[var(--color-ink)]'
                    : 'text-[var(--color-ink-muted)]',
                ].join(' ')}
              >
                {accounts.length}
              </span>
            </button>

            <button
              id="accounts-tab-members"
              type="button"
              role="tab"
              aria-selected={activeTab === 'members'}
              aria-controls="accounts-panel-members"
              tabIndex={activeTab === 'members' ? 0 : -1}
              onKeyDown={(e) => handleTabListKeyDown(e, ACCOUNT_TABS, activeTab, setActiveTab)}
              onClick={() => setActiveTab('members')}
              className={[
                'relative h-12 inline-flex items-center gap-1.5 text-[13px] font-medium cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] whitespace-nowrap shrink-0',
                activeTab === 'members'
                  ? 'text-[var(--color-ink)] after:content-[""] after:absolute after:inset-x-0 after:bottom-0 after:border-b-2 after:border-[var(--color-ink)] forced-colors:after:border-[Highlight]'
                  : 'text-[var(--color-ink-secondary)] hover:text-[var(--color-ink)]',
              ].join(' ')}
            >
              <span>成员与权限</span>
              <span
                className={[
                  'font-mono text-[12px] font-medium tabular-nums leading-4',
                  activeTab === 'members'
                    ? 'text-[var(--color-ink)]'
                    : 'text-[var(--color-ink-muted)]',
                ].join(' ')}
              >
                {users.length}
              </span>
            </button>
          </div>
        </div>
      )}

      <PageBody>
        {activeTab === 'accounts' ? (
          <div
            id="accounts-panel-accounts"
            role="tabpanel"
            aria-labelledby={section === 'all' ? 'accounts-tab-accounts' : undefined}
            className="flex flex-col gap-5 min-w-0"
          >
            {/* Full-width Cloud Accounts Table */}
            <section
              aria-busy={authLoading || accountsQuery.isFetching}
              className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0"
            >
              <div className="min-h-[48px] px-5 py-2 border-b border-[var(--color-border)] flex flex-wrap items-center justify-between gap-2">
                <h2 className="text-[14px] font-medium text-[var(--color-ink)]">已接入云账号</h2>
                <span className="text-[12px] text-[var(--color-ink-muted)] tabular-nums">
                  {accounts.length} 个账号
                </span>
              </div>

              {authLoading || accountsQuery.isLoading ? (
                <TableSkeleton rows={4} columns={5} />
              ) : accountsQuery.isError ? (
                <ErrorState
                  variant="block"
                  message={`加载云账号失败：${errorMessage(accountsQuery.error, '请稍后重试')}`}
                  onRetry={() => void accountsQuery.refetch()}
                />
              ) : accounts.length === 0 ? (
                <EmptyState
                  icon={Cloud}
                  title="暂无云账号"
                  description="接入 AWS、Azure 或 GCP 云账号以同步云主机与资源"
                  action={
                    <Button
                      tone="primary"
                      size="sm"
                      onClick={() => setAccountModal({ open: true, editing: null })}
                    >
                      <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
                      <span>接入云账号</span>
                    </Button>
                  }
                />
              ) : (
                <div
                  className="overflow-x-auto"
                  tabIndex={0}
                  role="region"
                  aria-label="已接入云账号列表"
                >
                  <table className="w-full border-collapse">
                    <thead>
                      <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)] text-left text-[12px] font-medium text-[var(--color-ink-muted)]">
                        <th scope="col" className="py-2.5 px-3 whitespace-nowrap">账号</th>
                        <th scope="col" className="py-2.5 px-3 whitespace-nowrap">接入方式 / 分组</th>
                        <th scope="col" className="py-2.5 px-3 whitespace-nowrap">同步区域</th>
                        <th scope="col" className="py-2.5 px-3 whitespace-nowrap">状态</th>
                        <th scope="col" className="py-2.5 px-3 text-right whitespace-nowrap">操作</th>
                      </tr>
                    </thead>
                    <tbody>
                      {accounts.map((acc) => {
                        const selected = acc.id === configAccountId;
                        const health = mapAccountHealth(acc.health_status);
                        return (
                          <tr
                            key={acc.id}
                            onClick={() => setConfigAccountId(acc.id)}
                            className={[
                              'border-b last:border-b-0 border-[var(--color-border)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)]',
                              selected
                                ? 'bg-[var(--color-surface-selected)]'
                                : 'bg-[var(--color-surface)] hover:bg-[var(--color-surface-subtle)]',
                            ].join(' ')}
                          >
                            <td
                              className={[
                                'py-3 px-3 whitespace-nowrap align-middle',
                                selected ? 'shadow-[inset_3px_0_0_var(--color-ink)]' : '',
                              ].join(' ')}
                            >
                              <button
                                type="button"
                                aria-label={acc.name}
                                aria-haspopup="dialog"
                                aria-expanded={selected}
                                title={acc.name}
                                onClick={(e) => {
                                  e.stopPropagation();
                                  setConfigAccountId(acc.id);
                                }}
                                className="text-left bg-transparent border-0 p-0 cursor-pointer rounded-[4px] focus-visible:outline-2 focus-visible:outline-[var(--color-ink)] focus-visible:outline-offset-2 max-w-full"
                              >
                                <ProviderMark
                                  provider={acc.provider}
                                  label={acc.name}
                                  subtitle={acc.credential_hint || '—'}
                                  subtitleTitle={acc.credential_hint || undefined}
                                  subtitleClassName="font-mono text-[11px] leading-4"
                                  className="max-w-[180px] xl:max-w-[240px]"
                                />
                              </button>
                            </td>
                            <td className="py-3 px-3 whitespace-nowrap align-middle">
                              <div className="flex items-center gap-1.5 font-mono text-[11px] text-[var(--color-ink-muted)]">
                                <span>{cloudEnvDisplay(acc.provider, acc.cloud_env)}</span>
                                <span aria-hidden="true">·</span>
                                <span>{acc.proxy_url ? '代理' : '直连'}</span>
                                <span aria-hidden="true">·</span>
                                <span className="tabular-nums">
                                  {acc.sync_interval_minutes === 0
                                    ? '仅手动'
                                    : `${acc.sync_interval_minutes}m`}
                                </span>
                              </div>
                              {acc.group_name && (
                                <div className="mt-1">
                                  <span
                                    title={acc.group_name}
                                    className="inline-flex items-center h-5 max-w-[160px] px-1.5 rounded-[4px] bg-[var(--color-surface-subtle)] border border-[var(--color-border)] font-mono text-[11px] text-[var(--color-ink-secondary)] whitespace-nowrap"
                                  >
                                    <span className="truncate">{acc.group_name}</span>
                                  </span>
                                </div>
                              )}
                            </td>
                            <td className="py-3 px-3 whitespace-nowrap align-middle font-mono text-[12px] tabular-nums text-[var(--color-ink-secondary)]">
                              {acc.region_count > 0
                                ? `${acc.enabled_region_count} / ${acc.region_count}`
                                : '待发现'}
                            </td>
                            <td className="py-3 px-3 whitespace-nowrap align-middle">
                              <StatusPill state={health.state} label={health.label} />
                              {acc.last_sync_at && (
                                <div className="mt-0.5 font-mono text-[11px] tabular-nums text-[var(--color-ink-muted)]">
                                  {formatRelativeTime(acc.last_sync_at)}
                                </div>
                              )}
                            </td>
                            <td
                              className="py-3 px-3 text-right whitespace-nowrap align-middle"
                              onClick={(e) => e.stopPropagation()}
                            >
                              <div className="inline-flex items-center justify-end gap-1">
                                <Button
                                  tone="secondary"
                                  size="xs"
                                  aria-haspopup="dialog"
                                  aria-expanded={selected}
                                  onClick={() => setConfigAccountId(acc.id)}
                                >
                                  区域配置
                                </Button>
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
                                      {isSyncing ? '同步中…' : '立即同步'}
                                    </Button>
                                  );
                                })()}
                                <Button
                                  tone="ghost"
                                  size="xs"
                                  aria-label={`编辑账号 ${acc.name}`}
                                  onClick={() => setAccountModal({ open: true, editing: acc })}
                                >
                                  编辑
                                </Button>
                                <Button
                                  tone="danger"
                                  size="xs"
                                  aria-label={`删除账号 ${acc.name}`}
                                  onClick={() => {
                                    deleteAccountMutation.reset();
                                    setDeleteAccountTarget(acc);
                                  }}
                                >
                                  删除
                                </Button>
                              </div>
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
              )}
            </section>

            {/* Collapsible 2-Level Account -> Region Sync Task Tree */}
            <section
              aria-busy={syncTasksQuery.isFetching}
              className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0"
            >
              <div
                className={[
                  'min-h-[48px] px-5 py-2 flex items-center justify-between gap-3',
                  syncSectionOpen ? 'border-b border-[var(--color-border)]' : '',
                ].join(' ')}
              >
                <div className="flex items-center gap-2 min-w-0">
                  <h2 className="text-[14px] font-medium text-[var(--color-ink)]">
                    近期同步任务
                  </h2>
                  <span className="font-mono text-[11px] tabular-nums text-[var(--color-ink-muted)]">
                    {activeSyncCount > 0
                      ? `${activeSyncCount} 项进行中 · 共 ${syncTasks.length} 条`
                      : `共 ${syncTasks.length} 条`}
                  </span>
                </div>
                <div className="flex items-center gap-1.5 shrink-0">
                  <Button
                    tone="ghost"
                    size="xs"
                    aria-expanded={syncSectionOpen}
                    aria-controls={syncSectionBodyId}
                    onClick={() => setSyncSectionOpen((prev) => !prev)}
                  >
                    {syncSectionOpen ? (
                      <ChevronDown size={14} strokeWidth={1.5} aria-hidden="true" />
                    ) : (
                      <ChevronRight size={14} strokeWidth={1.5} aria-hidden="true" />
                    )}
                    <span>{syncSectionOpen ? '收起' : '展开'}</span>
                  </Button>
                  <RefreshButton
                    tone="ghost"
                    size="sm"
                    ariaLabel="刷新同步任务"
                    isFetching={syncTasksQuery.isFetching}
                    onRefresh={() => syncTasksQuery.refetch()}
                  />
                </div>
              </div>

              {syncSectionOpen && (
                <div id={syncSectionBodyId}>
                  {syncTasksQuery.isLoading ? (
                    <TableSkeleton rows={3} columns={4} />
                  ) : syncTasksQuery.isError ? (
                    <ErrorState
                      variant="block"
                      message={`加载同步任务失败：${errorMessage(syncTasksQuery.error, '请稍后重试')}`}
                      onRetry={() => void syncTasksQuery.refetch()}
                    />
                  ) : syncTasks.length === 0 ? (
                    <EmptyState
                      compact
                      icon={RefreshCw}
                      title="暂无近期同步任务记录"
                      description="触发账号同步后将在此显示最近的任务进度"
                    />
                  ) : (
                    <div className="max-h-[380px] overflow-y-auto overscroll-contain divide-y divide-[var(--color-border)]">
                      {syncTasks.map((root, idx) => {
                        const rootStatus = mapOperationStatus(root.status);
                        const active = isTaskActive(root.status);
                        const hasChildren = root.children.length > 0;
                        const expanded = expandedTaskIds[root.id] ?? (active || idx === 0);

                        return (
                          <div key={root.id} className="px-4 py-3 flex flex-col gap-2">
                            <div className="flex items-center justify-between gap-3">
                              <div className="flex items-center gap-2 min-w-0">
                                {hasChildren ? (
                                  <button
                                    type="button"
                                    aria-expanded={expanded}
                                    aria-label={expanded ? '收起区域子任务' : '展开区域子任务'}
                                    onClick={() =>
                                      setExpandedTaskIds((prev) => ({
                                        ...prev,
                                        [root.id]: !expanded,
                                      }))
                                    }
                                    className="w-5 h-5 rounded-[4px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-subtle)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] shrink-0"
                                  >
                                    {expanded ? (
                                      <ChevronDown size={14} strokeWidth={1.5} aria-hidden="true" />
                                    ) : (
                                      <ChevronRight size={14} strokeWidth={1.5} aria-hidden="true" />
                                    )}
                                  </button>
                                ) : (
                                  <span className="w-5 shrink-0" />
                                )}

                                <div className="min-w-0">
                                  <div className="flex items-center gap-2">
                                    {root.provider ? (
                                      <ProviderMark
                                        provider={root.provider}
                                        label={
                                          root.account_name ||
                                          accountNameMap.get(root.account_id) ||
                                          root.account_id
                                        }
                                      />
                                    ) : (
                                      <span className="font-medium text-[13px] text-[var(--color-ink)]">
                                        {root.account_name ||
                                          accountNameMap.get(root.account_id) ||
                                          root.account_id}
                                      </span>
                                    )}
                                    <span className="font-mono text-[11px] text-[var(--color-ink-muted)]">
                                      {root.region_id ? `/ ${root.region_id}` : '/ 全账号同步'}
                                    </span>
                                  </div>
                                  <div className="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[11px] text-[var(--color-ink-muted)] font-mono tabular-nums">
                                    <span>{formatSyncTriggerSource(root.trigger_source)}</span>
                                    <span>·</span>
                                    <span>{formatRelativeTime(root.started_at)}</span>
                                    {formatSyncStats(root.stats) && (
                                      <>
                                        <span>·</span>
                                        <span>{formatSyncStats(root.stats)}</span>
                                      </>
                                    )}
                                  </div>
                                  {root.error_message && (
                                    <div className="mt-0.5 text-[11px] text-[var(--color-status-danger)] break-words">
                                      {root.error_message}
                                    </div>
                                  )}
                                </div>
                              </div>

                              <div className="flex items-center gap-2 shrink-0">
                                <StatusPill state={rootStatus.state} label={rootStatus.label} />
                                {active && (
                                  <Button
                                    tone="secondary"
                                    size="xs"
                                    loading={cancellingTaskIds.has(root.id)}
                                    disabled={cancellingTaskIds.has(root.id)}
                                    onClick={() => triggerCancelTask(root.id)}
                                  >
                                    取消
                                  </Button>
                                )}
                              </div>
                            </div>

                            {hasChildren && expanded && (
                              <div className="pl-7 flex flex-col gap-1.5 border-l border-[var(--color-border)] ml-2.5">
                                {root.children.map((child) => {
                                  const childStatus = mapOperationStatus(child.status);
                                  const childActive = isTaskActive(child.status);
                                  return (
                                    <div
                                      key={child.id}
                                      className="rounded-[8px] bg-[var(--color-ground)] border border-[var(--color-border)] px-3 py-1.5 flex items-center justify-between gap-2 text-[12px]"
                                    >
                                      <div className="min-w-0">
                                        <span className="font-mono font-medium text-[var(--color-ink)]">
                                          {child.region_id}
                                        </span>
                                        {formatSyncStats(child.stats) && (
                                          <span className="ml-2 font-mono text-[11px] tabular-nums text-[var(--color-ink-muted)]">
                                            {formatSyncStats(child.stats)}
                                          </span>
                                        )}
                                        {child.error_message && (
                                          <span className="ml-2 text-[11px] text-[var(--color-status-danger)] break-words">
                                            {child.error_message}
                                          </span>
                                        )}
                                      </div>
                                      <div className="flex items-center gap-2 shrink-0">
                                        <StatusPill
                                          state={childStatus.state}
                                          label={childStatus.label}
                                        />
                                        {childActive && (
                                          <Button
                                            tone="secondary"
                                            size="xs"
                                            loading={cancellingTaskIds.has(child.id)}
                                            disabled={cancellingTaskIds.has(child.id)}
                                            onClick={() => triggerCancelTask(child.id)}
                                          >
                                            取消
                                          </Button>
                                        )}
                                      </div>
                                    </div>
                                  );
                                })}
                              </div>
                            )}
                          </div>
                        );
                      })}
                    </div>
                  )}
                </div>
              )}
            </section>
          </div>
        ) : (
          /* Tab 2: 成员与权限 (RBAC Users & Grants) */
          <section
            id="accounts-panel-members"
            role="tabpanel"
            aria-labelledby={section === 'all' ? 'accounts-tab-members' : undefined}
            aria-busy={authLoading || usersQuery.isFetching}
            className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0"
          >
            <div className="min-h-[48px] px-5 py-2.5 border-b border-[var(--color-border)] flex flex-wrap items-center justify-between gap-3">
              <div>
                <h2 className="text-[14px] font-medium text-[var(--color-ink)]">控制台成员与授权</h2>
                <p className="mt-0.5 text-[12px] text-[var(--color-ink-muted)]">
                  运维人员与只读访客仅可访问已授权资源
                </p>
              </div>
              <span className="text-[12px] text-[var(--color-ink-muted)] tabular-nums">
                {users.length} 名成员
              </span>
            </div>

            {authLoading || usersQuery.isLoading ? (
              <TableSkeleton rows={4} columns={5} />
            ) : usersQuery.isError ? (
              <ErrorState
                variant="block"
                message={`加载成员列表失败：${errorMessage(usersQuery.error, '请稍后重试')}`}
                onRetry={() => void usersQuery.refetch()}
              />
            ) : users.length === 0 ? (
              <EmptyState
                icon={Users}
                title="暂无其他控制台成员"
                description="可添加运维人员或只读访客并配置云账号授权范围"
                action={
                  <Button
                    tone="primary"
                    size="sm"
                    onClick={() => setUserModal({ open: true, editing: null })}
                  >
                    <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
                    <span>添加成员</span>
                  </Button>
                }
              />
            ) : (
              <div
                className="overflow-x-auto"
                tabIndex={0}
                role="region"
                aria-label="控制台成员列表"
              >
                <table className="w-full border-collapse">
                  <thead>
                    <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)] text-left text-[12px] font-medium text-[var(--color-ink-muted)]">
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">用户名 / 显示名</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">角色 / 状态</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">授权范围</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">创建时间</th>
                      <th scope="col" className="py-2.5 px-3 text-right whitespace-nowrap">操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {users.map((u) => {
                      const isSelf = currentUser?.user_id === u.id;
                      const isToggling = togglingUserIds.has(u.id);
                      const accGrantCount = u.grants?.account_ids?.length ?? 0;
                      const grpGrantNames = u.grants?.group_names ?? [];
                      return (
                        <tr
                          key={u.id}
                          className="bg-[var(--color-surface)] border-b last:border-b-0 border-[var(--color-border)] hover:bg-[var(--color-surface-subtle)] transition-colors duration-150 ease-[var(--ease-out)]"
                        >
                          <td className="py-3 px-3 whitespace-nowrap align-middle">
                            <div className="max-w-[160px] xl:max-w-[200px]">
                              <div
                                title={u.display_name || u.username}
                                className="font-medium text-[13px] text-[var(--color-ink)] truncate"
                              >
                                {u.display_name || u.username}
                              </div>
                              <div
                                title={`@${u.username}`}
                                className="font-mono text-[11px] text-[var(--color-ink-muted)] truncate"
                              >
                                @{u.username}
                              </div>
                            </div>
                          </td>
                          <td className="py-3 px-3 whitespace-nowrap align-middle">
                            <div>
                              <span
                                className={[
                                  'inline-flex items-center h-5 px-2 rounded-[4px] border text-[11px] font-medium',
                                  roleBadgeClass(u.role),
                                ].join(' ')}
                              >
                                {ROLE_LABELS[u.role] ?? formatRoleLabel(u.role)}
                              </span>
                            </div>
                            <div className="mt-1">
                              <StatusPill
                                state={u.enabled ? 'running' : 'stopped'}
                                label={u.enabled ? '已启用' : '已禁用'}
                              />
                            </div>
                          </td>
                          <td className="py-3 px-3 align-middle">
                            {u.role === 'admin' ? (
                              <span className="text-[12px] text-[var(--color-ink-secondary)]">
                                全部云账号与密钥库
                              </span>
                            ) : accGrantCount === 0 && grpGrantNames.length === 0 ? (
                              <span className="text-[12px] text-[var(--color-ink-muted)]">
                                未授权任何账号或分组
                              </span>
                            ) : (
                              <div className="flex items-center gap-1 flex-wrap">
                                {(u.grants?.account_ids ?? []).map((aid) => (
                                  <span
                                    key={aid}
                                    className="inline-flex items-center h-5 px-1.5 rounded-[4px] bg-[var(--color-surface-subtle)] border border-[var(--color-border)] font-mono text-[11px] text-[var(--color-ink-secondary)]"
                                  >
                                    {accountNameMap.get(aid) ?? aid.slice(0, 8)}
                                  </span>
                                ))}
                                {grpGrantNames.map((g) => (
                                  <span
                                    key={`g-${g}`}
                                    className="inline-flex items-center h-5 px-1.5 rounded-[4px] bg-[var(--color-surface-subtle)] border border-[var(--color-border)] font-mono text-[11px] text-[var(--color-ink)]"
                                  >
                                    组:{g}
                                  </span>
                                ))}
                              </div>
                            )}
                          </td>
                          <td className="py-3 px-3 whitespace-nowrap align-middle font-mono text-[12px] text-[var(--color-ink-muted)] tabular-nums">
                            {formatDateTime(u.created_at)}
                          </td>
                          <td className="py-3 px-3 text-right whitespace-nowrap align-middle">
                            <div className="inline-flex items-center justify-end gap-1">
                              <Button
                                tone="secondary"
                                size="xs"
                                disabled={u.role === 'admin'}
                                title={u.role === 'admin' ? '管理员默认拥有全部权限' : undefined}
                                onClick={() => setGrantsUser(u)}
                              >
                                授权
                              </Button>
                              <Button
                                tone="ghost"
                                size="xs"
                                onClick={() => setUserModal({ open: true, editing: u })}
                              >
                                编辑
                              </Button>
                              <Button
                                tone="ghost"
                                size="xs"
                                loading={isToggling}
                                disabled={isSelf || isToggling}
                                onClick={() => triggerToggleUserEnabled(u)}
                              >
                                {u.enabled ? '禁用' : '启用'}
                              </Button>
                              <Button
                                tone="danger"
                                size="xs"
                                disabled={isSelf}
                                aria-label={`删除成员 ${u.username}`}
                                onClick={() => {
                                  deleteUserMutation.reset();
                                  setDeleteUserTarget(u);
                                }}
                              >
                                删除
                              </Button>
                            </div>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}
          </section>
        )}
      </PageBody>

      <AccountConfigDrawer
        account={configAccount}
        onClose={() => setConfigAccountId(null)}
        onEditAccount={(acc) => setAccountModal({ open: true, editing: acc })}
        onTriggerSilentSync={(accountId) => syncMutation.mutate({ accountId, silent: true })}
      />

      <AccountFormModal
        open={accountModal.open}
        editing={accountModal.editing}
        onClose={() => setAccountModal({ open: false, editing: null })}
        onSaved={(savedAcc, isCreate) => {
          setAccountModal({ open: false, editing: null });
          notify({
            tone: 'success',
            title: isCreate ? '云账号已接入' : '云账号配置已更新',
            message: isCreate
              ? `${savedAcc.name} · 已发现 ${savedAcc.region_count} 个区域`
              : savedAcc.name,
          });
          void queryClient.invalidateQueries({ queryKey: ['accounts'] });
          void queryClient.invalidateQueries({ queryKey: ['accounts', savedAcc.id, 'regions'] });
        }}
      />

      <UserFormModal
        open={userModal.open}
        editing={userModal.editing}
        isSelf={Boolean(userModal.editing && currentUser?.user_id === userModal.editing.id)}
        onClose={() => setUserModal({ open: false, editing: null })}
        onSaved={() => {
          setUserModal({ open: false, editing: null });
          notify({ tone: 'success', title: '成员信息已保存' });
          void queryClient.invalidateQueries({ queryKey: ['users'] });
        }}
      />

      <UserGrantsModal
        user={grantsUser}
        accounts={accounts}
        knownGroups={knownGroupNames}
        onClose={() => setGrantsUser(null)}
        onSaved={() => {
          setGrantsUser(null);
          notify({ tone: 'success', title: '成员权限范围已更新' });
          void queryClient.invalidateQueries({ queryKey: ['users'] });
        }}
      />

      <ConfirmActionModal
        open={Boolean(deleteAccountTarget)}
        title="删除云账号"
        description={
          deleteAccountTarget
            ? `确认删除云账号「${deleteAccountTarget.name}」？仅移除本地配置，不影响云端资源`
            : ''
        }
        confirmLabel="确认删除"
        isPending={deleteAccountMutation.isPending}
        errorMessage={
          deleteAccountMutation.isError
            ? errorMessage(deleteAccountMutation.error, '删除云账号失败')
            : null
        }
        onClose={() => {
          deleteAccountMutation.reset();
          setDeleteAccountTarget(null);
        }}
        onConfirm={() => {
          if (deleteAccountMutation.isPending || !deleteAccountTarget) return;
          deleteAccountMutation.mutate(deleteAccountTarget.id);
        }}
      />

      <ConfirmActionModal
        open={Boolean(deleteUserTarget)}
        title="删除成员"
        description={
          deleteUserTarget
            ? `确认删除成员「${deleteUserTarget.username}」？`
            : ''
        }
        confirmLabel="确认删除"
        isPending={deleteUserMutation.isPending}
        errorMessage={
          deleteUserMutation.isError
            ? errorMessage(deleteUserMutation.error, '删除成员失败')
            : null
        }
        onClose={() => {
          deleteUserMutation.reset();
          setDeleteUserTarget(null);
        }}
        onConfirm={() => {
          if (deleteUserMutation.isPending || !deleteUserTarget) return;
          deleteUserMutation.mutate(deleteUserTarget.id);
        }}
      />
    </>
  );
}

interface AccountConfigDrawerProps {
  account: CloudAccountItem | null;
  onClose: () => void;
  onEditAccount: (account: CloudAccountItem) => void;
  onTriggerSilentSync: (accountId: string) => void;
}

/**
 * Right slide-over drawer for per-account active region probing, region toggle
 * management with unsaved-draft close protection, and proxy/interval summary.
 */
function AccountConfigDrawer({
  account,
  onClose,
  onEditAccount,
  onTriggerSilentSync,
}: AccountConfigDrawerProps) {
  const queryClient = useQueryClient();
  const { notify } = useOperationCenter();
  const drawerRef = useRef<HTMLDivElement>(null);
  const titleId = useId();
  const dirtyNoticeId = useId();

  const accountId = account?.id ?? null;
  const accountIdRef = useRef<string | null>(accountId);
  accountIdRef.current = accountId;
  const hydratedAccountIdRef = useRef<string | null>(null);
  const prevAccountIdRef = useRef<string | null>(null);

  const [draftEnabledRegions, setDraftEnabledRegions] = useState<Set<string>>(() => new Set());
  const [baselineEnabledRegions, setBaselineEnabledRegions] = useState<Set<string>>(
    () => new Set(),
  );
  const baselineEnabledRegionsRef = useRef(baselineEnabledRegions);
  baselineEnabledRegionsRef.current = baselineEnabledRegions;

  const [probeResult, setProbeResult] = useState<ProbeRegionsResponse | null>(null);
  const [regionQuery, setRegionQuery] = useState('');
  const [enabledRegionsOnly, setEnabledRegionsOnly] = useState(false);
  const [dirtyCloseNotice, setDirtyCloseNotice] = useState(false);
  const [probingAccountIds, setProbingAccountIds] = useState<Set<string>>(() => new Set());
  const probingAccountIdsRef = useRef<Set<string>>(new Set());
  const [savingRegionAccountIds, setSavingRegionAccountIds] = useState<Set<string>>(() => new Set());
  const savingRegionAccountIdsRef = useRef<Set<string>>(new Set());

  const regionsQuery = useQuery({
    queryKey: ['accounts', accountId ?? '', 'regions'],
    queryFn: () => apiFetch<AccountRegionItem[]>(`/api/v1/accounts/${accountId}/regions`),
    enabled: Boolean(accountId),
  });

  const regions = useMemo(() => regionsQuery.data ?? [], [regionsQuery.data]);

  const isRegionsDirty = useMemo(() => {
    if (!accountId || regionsQuery.isLoading || regions.length === 0) {
      return false;
    }
    if (draftEnabledRegions.size !== baselineEnabledRegions.size) {
      return true;
    }
    for (const id of draftEnabledRegions) {
      if (!baselineEnabledRegions.has(id)) {
        return true;
      }
    }
    return false;
  }, [accountId, regionsQuery.isLoading, regions.length, draftEnabledRegions, baselineEnabledRegions]);

  const isRegionsDirtyRef = useRef(isRegionsDirty);
  isRegionsDirtyRef.current = isRegionsDirty;

  useEffect(() => {
    const switchedAccount = prevAccountIdRef.current !== accountId;
    if (switchedAccount) {
      prevAccountIdRef.current = accountId;
      hydratedAccountIdRef.current = null;
      setRegionQuery('');
      setEnabledRegionsOnly(false);
      setDirtyCloseNotice(false);
      setProbeResult((prev) => (prev && accountId && prev.account_id === accountId ? prev : null));
    }

    if (!accountId) {
      setDraftEnabledRegions(new Set());
      setBaselineEnabledRegions(new Set());
      return;
    }

    if (regionsQuery.data === undefined) {
      if (switchedAccount) {
        setDraftEnabledRegions(new Set());
        setBaselineEnabledRegions(new Set());
      }
      return;
    }

    const serverSet = new Set<string>();
    for (const r of regionsQuery.data) {
      if (r.enabled) serverSet.add(r.region_id);
    }

    const initialHydrationForSession = hydratedAccountIdRef.current !== accountId;
    hydratedAccountIdRef.current = accountId;

    setBaselineEnabledRegions(serverSet);
    if (initialHydrationForSession || !isRegionsDirtyRef.current) {
      setDraftEnabledRegions(serverSet);
    }
  }, [accountId, regionsQuery.data]);

  useEffect(() => {
    if (!isRegionsDirty) {
      setDirtyCloseNotice(false);
    }
  }, [isRegionsDirty]);

  const probeMutation = useMutation({
    mutationFn: (targetAccountId: string) =>
      apiFetch<ProbeRegionsResponse>(`/api/v1/accounts/${targetAccountId}/probe-active-regions`, {
        method: 'POST',
        json: { auto_enable: true },
      }),
    onSuccess: (res, targetAccountId) => {
      if (accountIdRef.current === targetAccountId) {
        setProbeResult(res);
        const next = new Set(baselineEnabledRegionsRef.current);
        for (const item of res.regions ?? []) {
          if (item.enabled) next.add(item.region_id);
        }
        for (const rid of res.recommended_region_ids ?? []) {
          next.add(rid);
        }
        setBaselineEnabledRegions(next);
        setDraftEnabledRegions(next);
        setDirtyCloseNotice(false);
      }
      void queryClient.invalidateQueries({ queryKey: ['accounts', targetAccountId, 'regions'] });
      void queryClient.invalidateQueries({ queryKey: ['accounts'] });
      const activeCount = res.recommended_region_ids?.length ?? 0;
      if (activeCount > 0) {
        notify({
          tone: 'success',
          title: '已探测并启用活跃区域',
          message: `检查 ${res.probed_count} 个区域，已启用 ${activeCount} 个活跃区域并触发同步`,
        });
        onTriggerSilentSync(targetAccountId);
      } else {
        notify({
          tone: 'info',
          title: '探测完成',
          message: `共检查 ${res.probed_count} 个区域，暂未发现包含云主机的区域`,
        });
      }
    },
    onError: (err) => {
      const msg = errorMessage(err, '探测活跃区域失败');
      notify({ tone: 'danger', title: '探测活跃区域失败', message: msg });
    },
    onSettled: (_res, _err, targetAccountId) => {
      probingAccountIdsRef.current.delete(targetAccountId);
      setProbingAccountIds((prev) => {
        if (!prev.has(targetAccountId)) return prev;
        const next = new Set(prev);
        next.delete(targetAccountId);
        return next;
      });
    },
  });

  const saveRegionsMutation = useMutation({
    mutationFn: ({
      accountId: targetAccountId,
      enabledIds,
    }: {
      accountId: string;
      enabledIds: string[];
    }) =>
      apiFetch<AccountRegionItem[]>(`/api/v1/accounts/${targetAccountId}/regions`, {
        method: 'PUT',
        json: { enabled_region_ids: enabledIds },
      }),
    onSuccess: (_res, vars) => {
      if (accountIdRef.current === vars.accountId) {
        const savedSet = new Set(vars.enabledIds);
        setBaselineEnabledRegions(savedSet);
        setDraftEnabledRegions(savedSet);
        setDirtyCloseNotice(false);
      }
      notify({
        tone: 'success',
        title: '区域配置已保存',
        message: `共启用 ${vars.enabledIds.length} 个同步区域`,
      });
      void queryClient.invalidateQueries({ queryKey: ['accounts', vars.accountId, 'regions'] });
      void queryClient.invalidateQueries({ queryKey: ['accounts'] });
    },
    onError: (err) => {
      const msg = errorMessage(err, '保存区域配置失败');
      notify({ tone: 'danger', title: '保存区域配置失败', message: msg });
    },
    onSettled: (_res, _err, vars) => {
      savingRegionAccountIdsRef.current.delete(vars.accountId);
      setSavingRegionAccountIds((prev) => {
        if (!prev.has(vars.accountId)) return prev;
        const next = new Set(prev);
        next.delete(vars.accountId);
        return next;
      });
    },
  });

  const probeItemMap = useMemo(() => {
    const map = new Map<string, ProbeRegionItem>();
    if (probeResult && probeResult.account_id === accountId) {
      for (const item of probeResult.regions) {
        map.set(item.region_id, item);
      }
    }
    return map;
  }, [probeResult, accountId]);

  const sortedRegions = useMemo(() => {
    return [...regions].sort((a, b) => {
      const probeA = probeItemMap.get(a.region_id);
      const probeB = probeItemMap.get(b.region_id);
      const vmCountA = probeA ? probeA.vm_count : a.vm_count;
      const vmCountB = probeB ? probeB.vm_count : b.vm_count;
      const activeA = a.enabled || Boolean(probeA?.enabled);
      const activeB = b.enabled || Boolean(probeB?.enabled);
      const priorityA = activeA || vmCountA > 0;
      const priorityB = activeB || vmCountB > 0;
      if (priorityA !== priorityB) return priorityA ? -1 : 1;
      if (activeA !== activeB) return activeA ? -1 : 1;
      if (vmCountA !== vmCountB) return vmCountB - vmCountA;
      return a.region_id.localeCompare(b.region_id);
    });
  }, [regions, probeItemMap]);

  const filteredRegions = useMemo(() => {
    const keyword = regionQuery.trim().toLowerCase();
    return sortedRegions.filter((reg) => {
      if (enabledRegionsOnly && !draftEnabledRegions.has(reg.region_id)) {
        return false;
      }
      if (!keyword) return true;
      return (
        (reg.region_name || '').toLowerCase().includes(keyword) ||
        reg.region_id.toLowerCase().includes(keyword)
      );
    });
  }, [sortedRegions, regionQuery, enabledRegionsOnly, draftEnabledRegions]);

  const isSavingCurrentAccount = Boolean(accountId && savingRegionAccountIds.has(accountId));
  const isProbingCurrentAccount = Boolean(accountId && probingAccountIds.has(accountId));
  const isDrawerBusy = isSavingCurrentAccount || isProbingCurrentAccount;

  const triggerProbe = () => {
    if (
      !account ||
      probingAccountIdsRef.current.has(account.id) ||
      savingRegionAccountIdsRef.current.has(account.id)
    ) {
      return;
    }
    probingAccountIdsRef.current.add(account.id);
    setProbingAccountIds((prev) => {
      const next = new Set(prev);
      next.add(account.id);
      return next;
    });
    probeMutation.mutate(account.id);
  };

  const triggerSaveRegions = () => {
    if (
      !account ||
      savingRegionAccountIdsRef.current.has(account.id) ||
      probingAccountIdsRef.current.has(account.id)
    ) {
      return;
    }
    savingRegionAccountIdsRef.current.add(account.id);
    setSavingRegionAccountIds((prev) => {
      const next = new Set(prev);
      next.add(account.id);
      return next;
    });
    saveRegionsMutation.mutate({
      accountId: account.id,
      enabledIds: Array.from(draftEnabledRegions),
    });
  };

  const requestClose = () => {
    if (!account || isDrawerBusy) return;
    if (isRegionsDirty) {
      setDirtyCloseNotice(true);
      return;
    }
    onClose();
  };

  const forceClose = () => {
    if (isDrawerBusy) return;
    setDirtyCloseNotice(false);
    onClose();
  };

  useDialogFocus(Boolean(account), drawerRef, {
    onEscape: requestClose,
  });

  if (!account) return null;

  return (
    <div
      className="fixed inset-0 z-50 flex justify-end bg-[var(--color-ink)]/35 overflow-hidden overscroll-contain"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) {
          requestClose();
        }
      }}
    >
      <div
        ref={drawerRef}
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        aria-busy={regionsQuery.isFetching || isDrawerBusy}
        className="cloudex-overlay-enter w-full max-w-[560px] h-full bg-[var(--color-surface)] border-l border-[var(--color-border)] shadow-[var(--shadow-lg)] flex flex-col overflow-hidden overscroll-contain"
      >
        {/* Drawer Header */}
        <div className="px-6 py-4 border-b border-[var(--color-border)] flex items-start justify-between gap-3 shrink-0">
          <div className="min-w-0">
            <div className="flex items-center gap-2 min-w-0">
              <ProviderMark provider={account.provider} label="" className="shrink-0" />
              <h2
                id={titleId}
                className="text-[15px] font-semibold text-[var(--color-ink)] m-0 truncate"
                title={`${account.name} 配置`}
              >
                {account.name} 配置
              </h2>
            </div>
            <p className="mt-1 text-[12px] text-[var(--color-ink-muted)] tabular-nums m-0">
              已启用 {draftEnabledRegions.size} / {regions.length} 区域
            </p>
          </div>

          <button
            type="button"
            onClick={requestClose}
            disabled={isDrawerBusy}
            aria-label="关闭账号配置抽屉"
            className="w-7 h-7 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] disabled:opacity-50 disabled:cursor-not-allowed shrink-0"
          >
            <X size={16} strokeWidth={1.5} aria-hidden="true" />
          </button>
        </div>

        {/* Drawer Toolbar */}
        <div className="px-6 py-3 border-b border-[var(--color-border)] bg-[var(--color-ground)] flex flex-col gap-2.5 shrink-0">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <Button
              tone="secondary"
              size="sm"
              loading={isProbingCurrentAccount}
              disabled={isSavingCurrentAccount}
              onClick={triggerProbe}
            >
              <Compass size={14} strokeWidth={1.5} aria-hidden="true" />
              <span>探测并启用活跃区域</span>
            </Button>
            <RefreshButton
              tone="ghost"
              size="sm"
              ariaLabel="刷新区域列表"
              disabled={isDrawerBusy}
              isFetching={regionsQuery.isFetching}
              onRefresh={() => regionsQuery.refetch()}
            />
          </div>

          <div className="flex flex-wrap items-center justify-between gap-2">
            <Input
              type="search"
              size="sm"
              leadingIcon={<Search size={14} strokeWidth={1.5} aria-hidden="true" />}
              wrapperClassName="flex-1 min-w-[160px]"
              aria-label="搜索区域"
              value={regionQuery}
              onChange={(e) => setRegionQuery(e.target.value)}
              onKeyDown={(e) => {
                if (isImeComposing(e)) return;
                if (e.key === 'Enter') {
                  e.preventDefault();
                }
              }}
              placeholder="搜索区域名称或 ID"
            />

            <div className="flex items-center gap-3 shrink-0">
              <label className="inline-flex items-center gap-1.5 text-[12px] text-[var(--color-ink-secondary)] cursor-pointer select-none">
                <input
                  type="checkbox"
                  checked={enabledRegionsOnly}
                  onChange={(e) => setEnabledRegionsOnly(e.target.checked)}
                  className="h-3.5 w-3.5 rounded-[4px] border-[var(--color-border-strong)] accent-[var(--color-ink)] cursor-pointer"
                />
                <span>仅看已启用</span>
              </label>

              <div className="flex items-center gap-1.5 text-[11px]">
                <button
                  type="button"
                  disabled={isDrawerBusy || regionsQuery.isLoading || regions.length === 0}
                  onClick={() => setDraftEnabledRegions(new Set(regions.map((r) => r.region_id)))}
                  className="text-[var(--color-ink-secondary)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] disabled:opacity-45 disabled:cursor-not-allowed"
                >
                  全选
                </button>
                <span className="text-[var(--color-border-strong)]">/</span>
                <button
                  type="button"
                  disabled={isDrawerBusy || regionsQuery.isLoading || regions.length === 0}
                  onClick={() => setDraftEnabledRegions(new Set())}
                  className="text-[var(--color-ink-secondary)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] disabled:opacity-45 disabled:cursor-not-allowed"
                >
                  清空
                </button>
              </div>
            </div>
          </div>
        </div>

        {/* Drawer Body */}
        <div className="flex-1 min-h-0 flex flex-col gap-3.5 p-6">
          <div className="flex-1 min-h-0 overflow-y-auto overscroll-contain pr-0.5">
            {regionsQuery.isLoading ? (
              <TableSkeleton rows={4} columns={2} />
            ) : regionsQuery.isError ? (
              <ErrorState
                variant="inline"
                message={errorMessage(regionsQuery.error, '加载区域列表失败')}
                onRetry={() => void regionsQuery.refetch()}
              />
            ) : regions.length === 0 ? (
              <EmptyState
                compact
                icon={Compass}
                title="暂无区域数据"
                description="可点击上方「探测并启用活跃区域」自动发现"
              />
            ) : filteredRegions.length === 0 ? (
              <EmptyState
                compact
                icon={Search}
                title="没有匹配的区域"
                action={
                  <Button
                    tone="secondary"
                    size="sm"
                    onClick={() => {
                      setRegionQuery('');
                      setEnabledRegionsOnly(false);
                    }}
                  >
                    清除区域筛选
                  </Button>
                }
              />
            ) : (
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                {filteredRegions.map((reg) => {
                  const checked = draftEnabledRegions.has(reg.region_id);
                  const probed = probeItemMap.get(reg.region_id);
                  const vmCount = probed ? probed.vm_count : reg.vm_count;
                  const regDisplayName = reg.region_name || reg.region_id;
                  return (
                    <label
                      key={reg.region_id}
                      title={`${regDisplayName} (${reg.region_id})`}
                      className={[
                        'min-w-0 flex items-center justify-between gap-2 px-2.5 py-2 rounded-[8px] border cursor-pointer transition-colors duration-150 ease-[var(--ease-out)]',
                        checked
                          ? 'border-[var(--color-border-strong)] bg-[var(--color-surface-selected)]'
                          : 'border-[var(--color-border)] bg-[var(--color-surface)] hover:bg-[var(--color-surface-subtle)]',
                      ].join(' ')}
                    >
                      <span className="inline-flex items-center gap-2 min-w-0">
                        <input
                          type="checkbox"
                          checked={checked}
                          disabled={isDrawerBusy}
                          onChange={() => {
                            setDraftEnabledRegions((prev) => {
                              const next = new Set(prev);
                              if (next.has(reg.region_id)) {
                                next.delete(reg.region_id);
                              } else {
                                next.add(reg.region_id);
                              }
                              return next;
                            });
                          }}
                          className="h-3.5 w-3.5 rounded-[4px] accent-[var(--color-ink)] shrink-0"
                        />
                        <span className="min-w-0">
                          <span
                            title={regDisplayName}
                            className="block text-[12px] font-medium text-[var(--color-ink)] leading-4 truncate"
                          >
                            {regDisplayName}
                          </span>
                          <span
                            title={reg.region_id}
                            className="block font-mono text-[11px] text-[var(--color-ink-muted)] truncate"
                          >
                            {reg.region_id}
                          </span>
                        </span>
                      </span>
                      <span className="inline-flex items-center gap-1 shrink-0">
                        {probed?.recommended && (
                          <span className="px-1.5 py-0.5 rounded-[4px] border border-[var(--color-status-running-border)] bg-[var(--color-status-running-bg)] text-[var(--color-status-running)] text-[11px] font-medium">
                            活跃
                          </span>
                        )}
                        <span className="font-mono text-[12px] tabular-nums text-[var(--color-ink)] font-semibold">
                          {vmCount}
                        </span>
                      </span>
                    </label>
                  );
                })}
              </div>
            )}
          </div>

          <dl className="m-0 border-t border-[var(--color-border)] pt-2.5 flex flex-col gap-1 text-[12px] shrink-0">
            <div className="flex items-center justify-between gap-3 py-1 min-w-0">
              <dt className="text-[var(--color-ink-muted)] shrink-0">出口代理</dt>
              <dd
                title={account.proxy_url || '直连'}
                className="m-0 font-mono text-[12px] text-[var(--color-ink-secondary)] truncate min-w-0"
              >
                {account.proxy_url || '直连'}
              </dd>
            </div>
            <div className="flex items-center justify-between gap-3 py-1">
              <dt className="text-[var(--color-ink-muted)] shrink-0">同步间隔</dt>
              <dd className="m-0 font-mono text-[12px] text-[var(--color-ink)] tabular-nums">
                {account.sync_interval_minutes === 0
                  ? '仅手动'
                  : `${account.sync_interval_minutes} 分钟`}
              </dd>
            </div>
          </dl>

          {account.last_error && (
            <div className="shrink-0 max-h-24 overflow-y-auto overscroll-contain rounded-[8px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-3 py-2 text-[11px] text-[var(--color-status-danger)] break-all">
              最近错误：{account.last_error}
            </div>
          )}
        </div>

        {/* Unsaved Dirty Close Guard Notice (above footer so footer buttons never shift) */}
        {dirtyCloseNotice && isRegionsDirty && (
          <div
            role="status"
            aria-live="polite"
            className="px-6 py-2.5 border-t border-[var(--color-status-warning-border)] bg-[var(--color-status-warning-bg)] text-[12px] text-[var(--color-status-warning)] flex items-center justify-between gap-3 shrink-0"
          >
            <span id={dirtyNoticeId}>存在未保存修改</span>
            <Button
              tone="secondary"
              size="sm"
              aria-describedby={dirtyNoticeId}
              disabled={isDrawerBusy}
              onClick={forceClose}
              className="shrink-0"
            >
              放弃并关闭
            </Button>
          </div>
        )}

        {/* Drawer Footer */}
        <div className="px-6 py-4 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex items-center justify-between gap-2 shrink-0">
          <Button
            tone="secondary"
            size="md"
            disabled={isDrawerBusy}
            onClick={() => {
              if (!isDrawerBusy) onEditAccount(account);
            }}
          >
            编辑凭据/代理
          </Button>
          <Button
            tone="primary"
            size="md"
            disabled={isProbingCurrentAccount || regionsQuery.isLoading || regionsQuery.isError || regions.length === 0}
            loading={isSavingCurrentAccount}
            onClick={triggerSaveRegions}
          >
            <Check size={14} strokeWidth={1.5} aria-hidden="true" />
            <span>保存区域配置</span>
          </Button>
        </div>
      </div>
    </div>
  );
}

interface AccountFormModalProps {
  open: boolean;
  editing: CloudAccountItem | null;
  onClose: () => void;
  onSaved: (account: CloudAccountItem, isCreate: boolean) => void;
}

function AccountFormModal({ open, editing, onClose, onSaved }: AccountFormModalProps) {
  const isEdit = Boolean(editing);
  const [provider, setProvider] = useState<CloudProvider>('aws');
  const [name, setName] = useState('');
  const [cloudEnv, setCloudEnv] = useState('InternationalCloud');
  const [groupName, setGroupName] = useState('');
  const [proxyUrl, setProxyUrl] = useState('');
  const [proxyUrlDirty, setProxyUrlDirty] = useState(false);
  const [syncInterval, setSyncInterval] = useState('5');

  // AWS credentials
  const [awsAccessKeyId, setAwsAccessKeyId] = useState('');
  const [awsSecretAccessKey, setAwsSecretAccessKey] = useState('');
  const [awsAccountId, setAwsAccountId] = useState('');
  const [awsAssumeRoleName, setAwsAssumeRoleName] = useState('');

  // Azure credentials
  const [azureTenantId, setAzureTenantId] = useState('');
  const [azureSubscriptionId, setAzureSubscriptionId] = useState('');
  const [azureClientId, setAzureClientId] = useState('');
  const [azureClientSecret, setAzureClientSecret] = useState('');
  const [discoveredSubs, setDiscoveredSubs] = useState<DiscoveredAzureSubscription[]>([]);
  const [discoverInfo, setDiscoverInfo] = useState<string | null>(null);

  // GCP credentials
  const [gcpServiceAccountJson, setGcpServiceAccountJson] = useState('');
  const [gcpProjectId, setGcpProjectId] = useState('');
  const [gcpClientEmail, setGcpClientEmail] = useState('');
  const [gcpPrivateKeyId, setGcpPrivateKeyId] = useState('');
  const [gcpPrivateKey, setGcpPrivateKey] = useState('');

  const [jsonError, setJsonError] = useState<string | null>(null);
  const [testResult, setTestResult] = useState<{
    ok: boolean;
    hint: string;
    regionCount: number;
  } | null>(null);
  const [formError, setFormError] = useState<string | null>(null);
  const dialogRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!open) return;
    if (editing) {
      setProvider(editing.provider);
      setName(editing.name);
      setCloudEnv(editing.cloud_env || defaultCloudEnvForProvider(editing.provider));
      setGroupName(editing.group_name);
      setProxyUrl(editing.proxy_url);
      setProxyUrlDirty(false);
      setSyncInterval(String(editing.sync_interval_minutes ?? 5));
    } else {
      setProvider('aws');
      setName('');
      setCloudEnv('InternationalCloud');
      setGroupName('');
      setProxyUrl('');
      setProxyUrlDirty(false);
      setSyncInterval('5');
    }
    setAwsAccessKeyId('');
    setAwsSecretAccessKey('');
    setAwsAccountId('');
    setAwsAssumeRoleName('');
    setAzureTenantId('');
    setAzureSubscriptionId('');
    setAzureClientId('');
    setAzureClientSecret('');
    setDiscoveredSubs([]);
    setDiscoverInfo(null);
    setGcpServiceAccountJson('');
    setGcpProjectId('');
    setGcpClientEmail('');
    setGcpPrivateKeyId('');
    setGcpPrivateKey('');
    setJsonError(null);
    setTestResult(null);
    setFormError(null);
  }, [open, editing]);

  const applyServiceAccountJsonText = (raw: string) => {
    setGcpServiceAccountJson(raw);
    setJsonError(null);
    const trimmed = raw.trim();
    if (!trimmed) return;
    try {
      const parsed = JSON.parse(trimmed) as Record<string, unknown>;
      if (typeof parsed.project_id === 'string') setGcpProjectId(parsed.project_id);
      if (typeof parsed.client_email === 'string') setGcpClientEmail(parsed.client_email);
      if (typeof parsed.private_key_id === 'string') setGcpPrivateKeyId(parsed.private_key_id);
      if (typeof parsed.private_key === 'string') setGcpPrivateKey(parsed.private_key);
    } catch {
      setJsonError('Service Account JSON 格式无效，请检查 JSON 语法');
    }
  };

  const handleJsonFileUpload = async (event: ChangeEvent<HTMLInputElement>) => {
    const file = event.target.files?.[0];
    if (!file) return;
    if (file.size > 1024 * 1024) {
      setJsonError('Service Account JSON 文件大小不能超过 1 MB');
      event.target.value = '';
      return;
    }
    try {
      const text = await file.text();
      applyServiceAccountJsonText(text);
    } catch {
      setJsonError('读取 JSON 文件失败，请检查文件权限或直接粘贴内容');
    } finally {
      event.target.value = '';
    }
  };

  const buildCredentials = (): Record<string, unknown> | undefined => {
    if (provider === 'aws') {
      const hasAny =
        awsAccessKeyId.trim() ||
        awsSecretAccessKey.trim() ||
        awsAccountId.trim() ||
        awsAssumeRoleName.trim();
      if (isEdit && !hasAny) return undefined;
      return {
        access_key_id: awsAccessKeyId.trim(),
        secret_access_key: awsSecretAccessKey.trim(),
        account_id: awsAccountId.trim(),
        assume_role_name: awsAssumeRoleName.trim(),
      };
    }
    if (provider === 'azure') {
      const hasAny =
        azureTenantId.trim() ||
        azureSubscriptionId.trim() ||
        azureClientId.trim() ||
        azureClientSecret.trim();
      if (isEdit && !hasAny) return undefined;
      return {
        tenant_id: azureTenantId.trim(),
        subscription_id: azureSubscriptionId.trim(),
        client_id: azureClientId.trim(),
        client_secret: azureClientSecret.trim(),
      };
    }
    const hasAnyGcp =
      gcpServiceAccountJson.trim() ||
      gcpProjectId.trim() ||
      gcpClientEmail.trim() ||
      gcpPrivateKeyId.trim() ||
      gcpPrivateKey.trim();
    if (isEdit && !hasAnyGcp) return undefined;
    const creds: Record<string, unknown> = {
      project_id: gcpProjectId.trim(),
      client_email: gcpClientEmail.trim(),
      private_key_id: gcpPrivateKeyId.trim(),
      private_key: gcpPrivateKey,
    };
    if (gcpServiceAccountJson.trim()) {
      creds.service_account_json = gcpServiceAccountJson.trim();
    }
    return creds;
  };

  const discoverSubsMutation = useMutation({
    mutationFn: () => {
      const body: Record<string, unknown> = {
        cloud_env: cloudEnv,
        tenant_id: azureTenantId.trim(),
        client_id: azureClientId.trim(),
        client_secret: azureClientSecret.trim(),
      };
      if (!isEdit || proxyUrlDirty) {
        body.proxy_url = proxyUrl.trim();
      }
      return apiFetch<{
        cloud_env: string;
        subscriptions: DiscoveredAzureSubscription[];
      }>('/api/v1/accounts/discover-azure-subscriptions', {
        method: 'POST',
        json: body,
      });
    },
    onSuccess: (res) => {
      const list = res.subscriptions ?? [];
      setDiscoveredSubs(list);
      setFormError(null);
      if (list.length === 0) {
        setDiscoverInfo('未发现可用订阅，请检查 Service Principal 权限');
        return;
      }
      setDiscoverInfo(`已发现 ${list.length} 个订阅`);
      if (!azureSubscriptionId.trim()) {
        const first = list[0];
        setAzureSubscriptionId(first.subscription_id);
        if (!name.trim() && first.display_name) {
          setName(first.display_name);
        }
      }
    },
    onError: (err) => {
      setDiscoveredSubs([]);
      setDiscoverInfo(null);
      setFormError(errorMessage(err, '自动发现 Azure 订阅失败'));
    },
  });

  const testMutation = useMutation({
    mutationFn: () => {
      const credentials = buildCredentials();
      const body: Record<string, unknown> = {
        name: name.trim() || `${provider}-test`,
        provider,
        cloud_env: cloudEnv,
        credentials,
      };
      if (!isEdit || proxyUrlDirty) {
        body.proxy_url = proxyUrl.trim();
      }
      return apiFetch<{
        ok: boolean;
        credential_hint: string;
        regions: Array<{ id: string; name: string }>;
      }>('/api/v1/accounts/test-connection', {
        method: 'POST',
        json: body,
      });
    },
    onSuccess: (res) => {
      setFormError(null);
      setTestResult({
        ok: res.ok,
        hint: res.credential_hint,
        regionCount: res.regions?.length ?? 0,
      });
    },
    onError: (err) => {
      setTestResult(null);
      setFormError(errorMessage(err, '连接测试失败'));
    },
  });

  const saveMutation = useMutation({
    mutationFn: () => {
      const parsedInterval = Number.parseInt(syncInterval, 10);
      const interval = Number.isFinite(parsedInterval) && parsedInterval >= 0 ? parsedInterval : 5;
      const credentials = buildCredentials();

      if (editing) {
        const body: Record<string, unknown> = {
          name: name.trim(),
          cloud_env: cloudEnv,
          group_name: groupName.trim(),
          sync_interval_minutes: interval,
        };
        if (proxyUrlDirty) {
          body.proxy_url = proxyUrl.trim();
        }
        if (credentials) {
          body.credentials = credentials;
        }
        return apiFetch<CloudAccountItem>(`/api/v1/accounts/${editing.id}`, {
          method: 'PATCH',
          json: body,
        });
      }

      return apiFetch<CloudAccountItem>('/api/v1/accounts', {
        method: 'POST',
        json: {
          name: name.trim(),
          provider,
          cloud_env: cloudEnv,
          group_name: groupName.trim(),
          proxy_url: proxyUrl.trim(),
          sync_interval_minutes: interval,
          credentials,
        },
      });
    },
    onSuccess: (acc) => {
      onSaved(acc, !editing);
    },
    onError: (err) => {
      setFormError(errorMessage(err, '保存云账号失败'));
    },
  });

  const isAnyPending =
    discoverSubsMutation.isPending || testMutation.isPending || saveMutation.isPending;

  useDialogFocus(open, dialogRef, {
    onEscape: () => {
      if (!isAnyPending) {
        onClose();
      }
    },
  });

  if (!open) return null;

  const handleSubmit = (event: FormEvent) => {
    event.preventDefault();
    if (isAnyPending) return;
    setFormError(null);
    if (!name.trim()) {
      setFormError('请填写云账号名称');
      return;
    }
    if (jsonError) {
      setFormError(jsonError);
      return;
    }
    saveMutation.mutate();
  };

  return (
    <div
      className="fixed inset-0 z-[60] flex items-center justify-center bg-[var(--color-ink)]/35 px-4 py-6 overflow-hidden overscroll-contain"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget && !isAnyPending) onClose();
      }}
    >
      <div
        ref={dialogRef}
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-label={isEdit ? '编辑云账号' : '添加云账号'}
        className="cloudex-overlay-enter w-full max-w-[620px] max-h-[90vh] max-h-[90dvh] flex flex-col rounded-[16px] bg-[var(--color-surface)] border border-[var(--color-border)] shadow-[var(--shadow-lg)] overflow-hidden"
      >
        <div className="px-6 py-4 border-b border-[var(--color-border)] flex items-center justify-between gap-3 shrink-0">
          <h2 className="text-[15px] font-semibold text-[var(--color-ink)]">
            {isEdit ? `编辑云账号 · ${editing?.name}` : '添加云账号'}
          </h2>
          <button
            type="button"
            onClick={() => {
              if (!isAnyPending) onClose();
            }}
            disabled={isAnyPending}
            aria-label="关闭弹窗"
            className="w-7 h-7 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] disabled:opacity-50 disabled:cursor-not-allowed"
          >
            <X size={16} strokeWidth={1.5} aria-hidden="true" />
          </button>
        </div>

        <form onSubmit={handleSubmit} className="flex flex-col flex-1 min-h-0">
          <div className="p-6 overflow-y-auto overscroll-contain flex-1 min-h-0 flex flex-col gap-4">
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>云厂商</span>
              <Select
                ariaLabel="云厂商"
                size="sm"
                value={provider}
                disabled={isEdit || isAnyPending}
                onChange={(val) => {
                  const next = val as CloudProvider;
                  setProvider(next);
                  setCloudEnv(defaultCloudEnvForProvider(next));
                  setTestResult(null);
                  setFormError(null);
                }}
                options={[
                  { value: 'aws', label: 'AWS' },
                  { value: 'azure', label: 'Azure' },
                  { value: 'google', label: 'GCP (Google Cloud)' },
                ]}
                className="w-full font-normal"
              />
            </label>

            <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>账号名称</span>
              <Input
                type="text"
                size="sm"
                aria-label="账号名称"
                disabled={isAnyPending}
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="aws-prod-sg"
                className="font-normal"
              />
            </label>

            {provider !== 'google' && (
              <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
                <span>云环境</span>
                <Select
                  ariaLabel="云环境"
                  size="sm"
                  disabled={isAnyPending}
                  value={cloudEnv}
                  onChange={setCloudEnv}
                  options={
                    provider === 'aws'
                      ? [
                          { value: 'InternationalCloud', label: '国际区' },
                          { value: 'ChinaCloud', label: '中国区' },
                        ]
                      : [
                          { value: 'AzurePublicCloud', label: '国际区' },
                          { value: 'AzureChinaCloud', label: '中国区' },
                          {
                            value: 'AzureUSGovernmentCloud',
                            label: '美国政府云',
                          },
                        ]
                  }
                  className="w-full font-normal"
                />
              </label>
            )}

            <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>分组名称</span>
              <Input
                type="text"
                size="sm"
                aria-label="分组名称"
                disabled={isAnyPending}
                value={groupName}
                onChange={(e) => setGroupName(e.target.value)}
                placeholder="prod / staging"
                className="font-mono font-normal"
              />
            </label>

            <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>代理地址（可选）</span>
              <Input
                type="text"
                size="sm"
                aria-label="代理地址"
                disabled={isAnyPending}
                value={proxyUrl}
                onChange={(e) => {
                  setProxyUrl(e.target.value);
                  setProxyUrlDirty(true);
                }}
                placeholder="socks5://127.0.0.1:10808 或 http://..."
                className="font-mono font-normal"
              />
              {isEdit && !proxyUrlDirty && Boolean(editing?.proxy_url) && (
                <span className="text-[11px] font-normal text-[var(--color-ink-muted)]">
                  未修改将保留原代理密码
                </span>
              )}
            </label>

            <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>定时同步间隔（分钟）</span>
              <Input
                type="number"
                size="sm"
                aria-label="定时同步间隔"
                disabled={isAnyPending}
                min={0}
                value={syncInterval}
                onChange={(e) => setSyncInterval(e.target.value)}
                className="font-mono font-normal tabular-nums"
              />
            </label>
          </div>

          <div className="rounded-[10px] border border-[var(--color-border)] bg-[var(--color-ground)] p-4 flex flex-col gap-3">
            <div className="flex items-center justify-between">
              <span className="text-[12px] font-semibold text-[var(--color-ink)]">
                {provider === 'aws'
                  ? 'AWS IAM 凭据'
                  : provider === 'azure'
                    ? 'Azure Service Principal 凭据'
                    : 'GCP Service Account 凭据'}
              </span>
              {isEdit && (
                <span className="text-[11px] text-[var(--color-ink-muted)]">
                  留空则保留现有加密凭据
                </span>
              )}
            </div>

            {provider === 'aws' && (
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
                  <span>Access Key ID</span>
                  <Input
                    type="text"
                    size="sm"
                    disabled={isAnyPending}
                    value={awsAccessKeyId}
                    onChange={(e) => setAwsAccessKeyId(e.target.value)}
                    placeholder="AKIA..."
                    className="font-mono font-normal"
                  />
                </label>
                <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
                  <span>Secret Access Key</span>
                  <Input
                    type="password"
                    size="sm"
                    autoComplete="new-password"
                    disabled={isAnyPending}
                    value={awsSecretAccessKey}
                    onChange={(e) => setAwsSecretAccessKey(e.target.value)}
                    className="font-mono font-normal"
                  />
                </label>
                <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
                  <span>AWS Account ID（可选）</span>
                  <Input
                    type="text"
                    size="sm"
                    disabled={isAnyPending}
                    value={awsAccountId}
                    onChange={(e) => setAwsAccountId(e.target.value)}
                    placeholder="123456789012"
                    className="font-mono font-normal tabular-nums"
                  />
                </label>
                <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
                  <span>Assume Role Name（可选）</span>
                  <Input
                    type="text"
                    size="sm"
                    disabled={isAnyPending}
                    value={awsAssumeRoleName}
                    onChange={(e) => setAwsAssumeRoleName(e.target.value)}
                    placeholder="CloudexReadWriteRole"
                    className="font-mono font-normal"
                  />
                </label>
              </div>
            )}

            {provider === 'azure' && (
              <div className="flex flex-col gap-3">
                <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                  <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
                    <span>Tenant ID</span>
                    <Input
                      type="text"
                      size="sm"
                      aria-label="Tenant ID"
                      disabled={isAnyPending}
                      value={azureTenantId}
                      onChange={(e) => setAzureTenantId(e.target.value)}
                      className="font-mono font-normal"
                    />
                  </label>
                  <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
                    <span>Client ID</span>
                    <Input
                      type="text"
                      size="sm"
                      aria-label="Client ID"
                      disabled={isAnyPending}
                      value={azureClientId}
                      onChange={(e) => setAzureClientId(e.target.value)}
                      className="font-mono font-normal"
                    />
                  </label>
                  <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
                    <span>Client Secret</span>
                    <Input
                      type="password"
                      size="sm"
                      aria-label="Client Secret"
                      autoComplete="new-password"
                      disabled={isAnyPending}
                      value={azureClientSecret}
                      onChange={(e) => setAzureClientSecret(e.target.value)}
                      className="font-mono font-normal"
                    />
                  </label>
                  <div className="flex flex-col gap-1">
                    <div className="flex items-center justify-between gap-2">
                      <span className="text-[12px] font-medium text-[var(--color-ink)]">
                        Subscription ID
                      </span>
                      <button
                        type="button"
                        disabled={
                          isAnyPending ||
                          !azureTenantId.trim() ||
                          !azureClientId.trim() ||
                          !azureClientSecret.trim()
                        }
                        onClick={() => {
                          if (isAnyPending) return;
                          discoverSubsMutation.mutate();
                        }}
                        className="inline-flex items-center gap-1 text-[11px] font-medium text-[var(--color-ink)] hover:underline disabled:opacity-45 disabled:no-underline cursor-pointer disabled:cursor-not-allowed"
                      >
                        <Compass size={14} strokeWidth={1.5} aria-hidden="true" />
                        <span>
                          {discoverSubsMutation.isPending ? '正在发现…' : '自动发现订阅'}
                        </span>
                      </button>
                    </div>
                    <Input
                      type="text"
                      size="sm"
                      aria-label="Subscription ID"
                      disabled={isAnyPending}
                      value={azureSubscriptionId}
                      onChange={(e) => setAzureSubscriptionId(e.target.value)}
                      placeholder="Subscription ID"
                      className="font-mono font-normal"
                    />
                  </div>
                </div>

                {discoverInfo && (
                  <div className="text-[11px] text-[var(--color-ink-secondary)]">
                    {discoverInfo}
                  </div>
                )}

                {discoveredSubs.length > 0 && (
                  <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
                    <span>已发现的 Azure 订阅</span>
                    <Select
                      ariaLabel="已发现的 Azure 订阅"
                      size="sm"
                      mono
                      disabled={isAnyPending}
                      value={azureSubscriptionId}
                      onChange={(subId) => {
                        setAzureSubscriptionId(subId);
                        const matched = discoveredSubs.find((s) => s.subscription_id === subId);
                        if (matched && !name.trim()) {
                          setName(matched.display_name);
                        }
                      }}
                      options={discoveredSubs.map((sub) => ({
                        value: sub.subscription_id,
                        label: `${sub.display_name} (${sub.subscription_id})`,
                        description: sub.state ? `状态：${sub.state}` : undefined,
                      }))}
                      className="w-full font-normal"
                    />
                  </label>
                )}
              </div>
            )}

            {provider === 'google' && (
              <div className="flex flex-col gap-3">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-[12px] font-medium text-[var(--color-ink)]">
                    Service Account JSON
                  </span>
                  <label
                    className={[
                      'inline-flex items-center gap-1.5 h-7 px-2.5 rounded-[6px] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-xs)] text-[12px] font-medium text-[var(--color-ink)] hover:bg-[var(--color-surface-subtle)] hover:border-[var(--color-border-strong)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)]',
                      isAnyPending ? 'opacity-50 pointer-events-none' : '',
                    ]
                      .filter(Boolean)
                      .join(' ')}
                  >
                    <Upload size={14} strokeWidth={1.5} aria-hidden="true" />
                    <span>上传 JSON 文件</span>
                    <input
                      type="file"
                      accept=".json,application/json"
                      aria-label="上传 JSON 文件"
                      disabled={isAnyPending}
                      onChange={(e) => {
                        if (isAnyPending) return;
                        void handleJsonFileUpload(e);
                      }}
                      className="sr-only"
                    />
                  </label>
                </div>

                <textarea
                  rows={4}
                  aria-label="Service Account JSON"
                  disabled={isAnyPending}
                  value={gcpServiceAccountJson}
                  onChange={(e) => applyServiceAccountJsonText(e.target.value)}
                  placeholder='{"type":"service_account","project_id":"...","client_email":"...","private_key_id":"...","private_key":"-----BEGIN PRIVATE KEY-----..."}'
                  className="p-3 rounded-[8px] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-xs)] font-mono text-[12px] text-[var(--color-ink)] placeholder:text-[var(--color-ink-muted)] transition-colors duration-150 ease-[var(--ease-out)] hover:border-[var(--color-border-strong)] focus:border-[var(--color-ink)] resize-y disabled:bg-[var(--color-surface-subtle)] disabled:text-[var(--color-ink-muted)] disabled:opacity-65"
                />

                <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                  <label className="flex flex-col gap-1 text-[11px] font-medium text-[var(--color-ink-secondary)]">
                    <span>Project ID</span>
                    <Input
                      type="text"
                      size="sm"
                      disabled={isAnyPending}
                      value={gcpProjectId}
                      onChange={(e) => setGcpProjectId(e.target.value)}
                      className="font-mono font-normal"
                    />
                  </label>
                  <label className="flex flex-col gap-1 text-[11px] font-medium text-[var(--color-ink-secondary)]">
                    <span>Client Email</span>
                    <Input
                      type="text"
                      size="sm"
                      disabled={isAnyPending}
                      value={gcpClientEmail}
                      onChange={(e) => setGcpClientEmail(e.target.value)}
                      className="font-mono font-normal"
                    />
                  </label>
                  <label className="flex flex-col gap-1 text-[11px] font-medium text-[var(--color-ink-secondary)]">
                    <span>Private Key ID</span>
                    <Input
                      type="text"
                      size="sm"
                      disabled={isAnyPending}
                      value={gcpPrivateKeyId}
                      onChange={(e) => setGcpPrivateKeyId(e.target.value)}
                      className="font-mono font-normal"
                    />
                  </label>
                  <label className="flex flex-col gap-1 text-[11px] font-medium text-[var(--color-ink-secondary)]">
                    <span>Private Key</span>
                    <Input
                      type="password"
                      size="sm"
                      autoComplete="new-password"
                      disabled={isAnyPending}
                      value={gcpPrivateKey}
                      onChange={(e) => setGcpPrivateKey(e.target.value)}
                      className="font-mono font-normal"
                    />
                  </label>
                </div>
              </div>
            )}
          </div>

          {testResult && (
            <div
              role="status"
              className="rounded-[8px] border border-[var(--color-status-running-border)] bg-[var(--color-status-running-bg)] px-3 py-2 text-[12px] text-[var(--color-status-running)]"
            >
              连接测试通过（{testResult.hint}），已发现 {testResult.regionCount} 个可用区域
            </div>
          )}

          {(jsonError || formError) && (
            <div
              role="alert"
              className="rounded-[8px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-3 py-2 text-[12px] text-[var(--color-status-danger)]"
            >
              {jsonError || formError}
            </div>
          )}
          </div>

          <div className="px-6 py-4 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex items-center justify-between gap-2 shrink-0">
            <Button
              tone="secondary"
              size="md"
              loading={testMutation.isPending}
              disabled={
                discoverSubsMutation.isPending ||
                saveMutation.isPending ||
                Boolean(isEdit && !buildCredentials())
              }
              onClick={() => {
                if (isAnyPending) return;
                setFormError(null);
                testMutation.mutate();
              }}
            >
              测试连接
            </Button>

            <div className="flex items-center gap-2">
              <Button
                tone="secondary"
                size="md"
                onClick={() => {
                  if (!isAnyPending) onClose();
                }}
                disabled={isAnyPending}
              >
                取消
              </Button>
              <Button
                type="submit"
                tone="primary"
                size="md"
                loading={saveMutation.isPending}
                disabled={discoverSubsMutation.isPending || testMutation.isPending}
              >
                {isEdit ? '保存修改' : '确认接入'}
              </Button>
            </div>
          </div>
        </form>
      </div>
    </div>
  );
}

interface UserFormModalProps {
  open: boolean;
  editing: UserItem | null;
  isSelf: boolean;
  onClose: () => void;
  onSaved: () => void;
}

function UserFormModal({ open, editing, isSelf, onClose, onSaved }: UserFormModalProps) {
  const isEdit = Boolean(editing);
  const [username, setUsername] = useState('');
  const [displayName, setDisplayName] = useState('');
  const [role, setRole] = useState<UserRole>('operator');
  const [password, setPassword] = useState('');
  const [confirmPassword, setConfirmPassword] = useState('');
  const [showPassword, setShowPassword] = useState(false);
  const [enabled, setEnabled] = useState(true);
  const [formError, setFormError] = useState<string | null>(null);
  const dialogRef = useRef<HTMLDivElement>(null);
  const passwordInputId = useId();
  const confirmPasswordErrorId = useId();

  useEffect(() => {
    if (!open) return;
    if (editing) {
      setUsername(editing.username);
      setDisplayName(editing.display_name);
      setRole(editing.role);
      setEnabled(editing.enabled);
    } else {
      setUsername('');
      setDisplayName('');
      setRole('operator');
      setEnabled(true);
    }
    setPassword('');
    setConfirmPassword('');
    setShowPassword(false);
    setFormError(null);
  }, [open, editing]);

  const mutation = useMutation({
    mutationFn: () => {
      if (editing) {
        const body: Record<string, unknown> = {
          display_name: displayName.trim(),
          role,
          enabled,
        };
        if (password) body.password = password;
        return apiFetch<UserItem>(`/api/v1/users/${editing.id}`, {
          method: 'PATCH',
          json: body,
        });
      }
      return apiFetch<UserItem>('/api/v1/users', {
        method: 'POST',
        json: {
          username: username.trim(),
          display_name: displayName.trim() || username.trim(),
          role,
          password,
          enabled,
        },
      });
    },
    onSuccess: () => onSaved(),
    onError: (err) => setFormError(errorMessage(err, '保存成员失败')),
  });

  useDialogFocus(open, dialogRef, {
    onEscape: () => {
      if (!mutation.isPending) {
        onClose();
      }
    },
  });

  if (!open) return null;

  const handleSubmit = (e: FormEvent) => {
    e.preventDefault();
    if (mutation.isPending) return;
    setFormError(null);
    if (!isEdit && (!username.trim() || /\s/.test(username.trim()))) {
      setFormError('请填写不含空格的用户名');
      return;
    }
    if (!isEdit && !password) {
      setFormError('请设置初始登录密码');
      return;
    }
    if (!isEdit || password || confirmPassword) {
      const pwCheck = validatePanelPassword(password);
      if (!pwCheck.valid) {
        setFormError(pwCheck.message ?? '密码不符合安全格式要求');
        return;
      }
      if (password !== confirmPassword) {
        setFormError('两次输入的登录密码不一致，请核对后重试');
        return;
      }
    }
    mutation.mutate();
  };

  const isPending = mutation.isPending;
  const pwCheck = validatePanelPassword(password);
  const pwMatch = Boolean(password) && password === confirmPassword;
  const confirmMismatch = confirmPassword.length > 0 && !pwMatch;

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-[var(--color-ink)]/35 px-4 py-6 overflow-hidden overscroll-contain"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget && !isPending) onClose();
      }}
    >
      <div
        ref={dialogRef}
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-label={isEdit ? '编辑成员' : '添加成员'}
        className="cloudex-overlay-enter w-full max-w-[460px] max-h-[90vh] max-h-[90dvh] flex flex-col rounded-[16px] bg-[var(--color-surface)] border border-[var(--color-border)] shadow-[var(--shadow-lg)] overflow-hidden"
      >
        <div className="px-6 py-4 border-b border-[var(--color-border)] flex items-center justify-between gap-3 shrink-0">
          <h2 className="text-[15px] font-semibold text-[var(--color-ink)]">
            {isEdit ? `编辑成员 · ${editing?.username}` : '添加控制台成员'}
          </h2>
          <button
            type="button"
            onClick={() => {
              if (!isPending) onClose();
            }}
            disabled={isPending}
            aria-label="关闭弹窗"
            className="w-7 h-7 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] disabled:opacity-50"
          >
            <X size={16} strokeWidth={1.5} aria-hidden="true" />
          </button>
        </div>

        <form onSubmit={handleSubmit} className="flex flex-col flex-1 min-h-0">
          <div className="p-6 overflow-y-auto overscroll-contain flex-1 min-h-0 flex flex-col gap-4">
          <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
            <span>用户名</span>
            <Input
              type="text"
              size="sm"
              aria-label="用户名"
              disabled={isEdit || isPending}
              value={username}
              onChange={(e) => setUsername(e.target.value)}
              placeholder="ops-alice"
              className="font-mono font-normal"
            />
          </label>

          <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
            <span>显示名称</span>
            <Input
              type="text"
              size="sm"
              aria-label="显示名称"
              disabled={isPending}
              value={displayName}
              onChange={(e) => setDisplayName(e.target.value)}
              placeholder="Alice"
              className="font-normal"
            />
          </label>

          <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
            <span>角色</span>
            <Select
              ariaLabel="角色"
              size="sm"
              value={role}
              disabled={isSelf || isPending}
              onChange={(val) => setRole(val as UserRole)}
              options={[
                { value: 'admin', label: '管理员' },
                { value: 'operator', label: '运维人员' },
                { value: 'viewer', label: '只读访客' },
              ]}
              className="w-full font-normal"
            />
          </label>

          <div className="flex flex-col gap-2">
            <div className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <label htmlFor={passwordInputId}>
                {isEdit ? '重置密码（留空不修改）' : '登录密码'}
              </label>
              <div className="relative flex items-center">
                <Input
                  id={passwordInputId}
                  type={showPassword ? 'text' : 'password'}
                  size="sm"
                  aria-label="登录密码"
                  autoComplete="new-password"
                  disabled={isPending}
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  className="w-full pr-12 font-mono font-normal"
                />
                <button
                  type="button"
                  disabled={isPending}
                  aria-label={showPassword ? '隐藏密码' : '显示密码'}
                  aria-pressed={showPassword}
                  onClick={() => setShowPassword((prev) => !prev)}
                  className="absolute right-2 px-1 rounded-[4px] text-[11px] font-normal text-[var(--color-ink-muted)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] disabled:opacity-50"
                >
                  {showPassword ? '隐藏' : '显示'}
                </button>
              </div>
            </div>

            <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>{isEdit ? '确认重置密码' : '确认登录密码'}</span>
              <Input
                type={showPassword ? 'text' : 'password'}
                size="sm"
                aria-label="确认登录密码"
                aria-invalid={confirmMismatch || undefined}
                aria-describedby={confirmMismatch ? confirmPasswordErrorId : undefined}
                autoComplete="new-password"
                disabled={isPending}
                value={confirmPassword}
                onChange={(e) => setConfirmPassword(e.target.value)}
                placeholder={isEdit ? '修改密码时必填' : '再次输入密码'}
                className="font-mono font-normal"
              />
            </label>

            {confirmMismatch && (
              <div
                id={confirmPasswordErrorId}
                className="text-[11px] text-[var(--color-status-danger)]"
              >
                两次输入的登录密码不一致
              </div>
            )}

            <PasswordRuleList
              rules={[
                { key: 'length', satisfied: pwCheck.lengthOk, label: '长度 8–128 位' },
                {
                  key: 'categories',
                  satisfied: pwCheck.categoriesOk,
                  label: '包含大写字母、小写字母、数字、特殊字符中至少 3 类',
                },
                { key: 'match', satisfied: pwMatch, label: '两次密码输入一致' },
              ]}
            />
          </div>

          <label className="inline-flex items-center gap-2 text-[12px] text-[var(--color-ink)] cursor-pointer">
            <input
              type="checkbox"
              checked={enabled}
              disabled={isSelf || isPending}
              onChange={(e) => setEnabled(e.target.checked)}
              className="h-4 w-4 rounded-[4px] accent-[var(--color-ink)]"
            />
            <span>启用账号</span>
          </label>

          {formError && (
            <div
              role="alert"
              className="rounded-[8px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-3 py-2 text-[12px] text-[var(--color-status-danger)]"
            >
              {formError}
            </div>
          )}
          </div>

          <div className="px-6 py-4 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex items-center justify-end gap-2 shrink-0">
            <Button
              tone="secondary"
              size="md"
              onClick={() => {
                if (!isPending) onClose();
              }}
              disabled={isPending}
            >
              取消
            </Button>
            <Button type="submit" tone="primary" size="md" loading={isPending}>
              保存成员
            </Button>
          </div>
        </form>
      </div>
    </div>
  );
}

interface UserGrantsModalProps {
  user: UserItem | null;
  accounts: CloudAccountItem[];
  knownGroups: string[];
  onClose: () => void;
  onSaved: () => void;
}

function UserGrantsModal({ user, accounts, knownGroups, onClose, onSaved }: UserGrantsModalProps) {
  const [selectedAccounts, setSelectedAccounts] = useState<Set<string>>(() => new Set());
  const [selectedGroups, setSelectedGroups] = useState<Set<string>>(() => new Set());
  const [customGroup, setCustomGroup] = useState('');
  const [formError, setFormError] = useState<string | null>(null);
  const dialogRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!user) return;
    setSelectedAccounts(new Set(user.grants?.account_ids ?? []));
    setSelectedGroups(new Set(user.grants?.group_names ?? []));
    setCustomGroup('');
    setFormError(null);
  }, [user]);

  const mutation = useMutation({
    mutationFn: () =>
      apiFetch<UserGrantsView>(`/api/v1/users/${user!.id}/grants`, {
        method: 'PUT',
        json: {
          account_ids: Array.from(selectedAccounts),
          group_names: Array.from(selectedGroups),
        },
      }),
    onSuccess: () => onSaved(),
    onError: (err) => setFormError(errorMessage(err, '保存授权失败')),
  });

  useDialogFocus(Boolean(user), dialogRef, {
    onEscape: () => {
      if (!mutation.isPending) {
        onClose();
      }
    },
  });

  const isPending = mutation.isPending;

  const handleSubmit = (e: FormEvent) => {
    e.preventDefault();
    if (isPending) return;
    setFormError(null);
    mutation.mutate();
  };

  if (!user) return null;

  const allGroups = Array.from(new Set([...knownGroups, ...Array.from(selectedGroups)])).sort();

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-[var(--color-ink)]/35 px-4 py-6 overflow-hidden overscroll-contain"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget && !isPending) onClose();
      }}
    >
      <div
        ref={dialogRef}
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-label={`配置权限范围 · ${user.username}`}
        className="cloudex-overlay-enter w-full max-w-[520px] max-h-[90vh] max-h-[90dvh] flex flex-col rounded-[16px] bg-[var(--color-surface)] border border-[var(--color-border)] shadow-[var(--shadow-lg)] overflow-hidden"
      >
        <div className="px-6 py-4 border-b border-[var(--color-border)] flex items-center justify-between gap-3 shrink-0">
          <div>
            <h2 className="text-[15px] font-semibold text-[var(--color-ink)]">
              配置权限范围 · {user.display_name || user.username}
            </h2>
            <p className="mt-0.5 text-[12px] text-[var(--color-ink-muted)]">
              角色：{ROLE_LABELS[user.role] ?? formatRoleLabel(user.role)}
            </p>
          </div>
          <button
            type="button"
            onClick={() => {
              if (!isPending) onClose();
            }}
            disabled={isPending}
            aria-label="关闭弹窗"
            className="w-7 h-7 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] disabled:opacity-50"
          >
            <X size={16} strokeWidth={1.5} aria-hidden="true" />
          </button>
        </div>

        <form onSubmit={handleSubmit} className="flex flex-col flex-1 min-h-0">
          <div className="p-6 overflow-y-auto overscroll-contain flex-1 min-h-0 flex flex-col gap-4">
          <div className="flex flex-col gap-2">
            <span className="text-[12px] font-medium text-[var(--color-ink)]">
              按云账号授权
            </span>
            <div className="max-h-[180px] overflow-y-auto rounded-[10px] border border-[var(--color-border)] divide-y divide-[var(--color-border)]">
              {accounts.map((acc) => {
                const checked = selectedAccounts.has(acc.id);
                return (
                  <label
                    key={acc.id}
                    className="px-3 py-2 flex items-center justify-between gap-2 text-[12px] cursor-pointer hover:bg-[var(--color-surface-subtle)] transition-colors duration-150 ease-[var(--ease-out)]"
                  >
                    <span className="inline-flex items-center gap-2">
                      <input
                        type="checkbox"
                        checked={checked}
                        disabled={isPending}
                        onChange={() =>
                          setSelectedAccounts((prev) => {
                            const next = new Set(prev);
                            if (next.has(acc.id)) next.delete(acc.id);
                            else next.add(acc.id);
                            return next;
                          })
                        }
                        className="h-4 w-4 rounded-[4px] accent-[var(--color-ink)]"
                      />
                      <ProviderMark provider={acc.provider} label={acc.name} />
                    </span>
                    {acc.group_name && (
                      <span className="font-mono text-[11px] text-[var(--color-ink-muted)]">
                        {acc.group_name}
                      </span>
                    )}
                  </label>
                );
              })}
            </div>
          </div>

          <div className="flex flex-col gap-2">
            <span className="text-[12px] font-medium text-[var(--color-ink)]">
              按分组授权
            </span>
            <div className="flex flex-wrap gap-2">
              {allGroups.map((grp) => {
                const checked = selectedGroups.has(grp);
                return (
                  <label
                    key={grp}
                    className={[
                      'inline-flex items-center gap-1.5 px-2.5 py-1 rounded-[6px] border text-[12px] font-mono cursor-pointer transition-colors duration-150 ease-[var(--ease-out)]',
                      checked
                        ? 'border-[var(--color-accent)] bg-[var(--color-surface-selected)] text-[var(--color-ink)]'
                        : 'border-[var(--color-border)] bg-[var(--color-surface)] text-[var(--color-ink-secondary)] hover:bg-[var(--color-surface-subtle)]',
                    ].join(' ')}
                  >
                    <input
                      type="checkbox"
                      checked={checked}
                      disabled={isPending}
                      onChange={() =>
                        setSelectedGroups((prev) => {
                          const next = new Set(prev);
                          if (next.has(grp)) next.delete(grp);
                          else next.add(grp);
                          return next;
                        })
                      }
                      className="h-3.5 w-3.5 rounded-[4px] accent-[var(--color-ink)]"
                    />
                    <span>{grp}</span>
                  </label>
                );
              })}
            </div>

            <div className="flex items-center gap-2 mt-1">
              <Input
                type="text"
                size="sm"
                disabled={isPending}
                value={customGroup}
                onChange={(e) => setCustomGroup(e.target.value)}
                onKeyDown={(e) => {
                  if (isImeComposing(e)) return;
                  if (e.key === 'Enter') {
                    e.preventDefault();
                    if (isPending) return;
                    const trimmed = customGroup.trim();
                    if (!trimmed) return;
                    setSelectedGroups((prev) => new Set(prev).add(trimmed));
                    setCustomGroup('');
                  }
                }}
                placeholder="追加自定义分组名"
                className="flex-1 font-mono"
              />
              <Button
                tone="secondary"
                size="sm"
                disabled={isPending}
                onClick={() => {
                  if (isPending) return;
                  const trimmed = customGroup.trim();
                  if (!trimmed) return;
                  setSelectedGroups((prev) => new Set(prev).add(trimmed));
                  setCustomGroup('');
                }}
              >
                添加分组
              </Button>
            </div>
          </div>

          {formError && (
            <div
              role="alert"
              className="rounded-[8px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-3 py-2 text-[12px] text-[var(--color-status-danger)]"
            >
              {formError}
            </div>
          )}
          </div>

          <div className="px-6 py-4 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex items-center justify-end gap-2 shrink-0">
            <Button
              tone="secondary"
              size="md"
              onClick={() => {
                if (!isPending) onClose();
              }}
              disabled={isPending}
            >
              取消
            </Button>
            <Button type="submit" tone="primary" size="md" loading={isPending}>
              保存授权
            </Button>
          </div>
        </form>
      </div>
    </div>
  );
}
