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
  Copy,
  Download,
  FileText,
  KeyRound,
  Plus,
  Search,
  Server,
  Upload,
  X,
} from 'lucide-react';
import { useEffect, useMemo, useRef, useState, type ChangeEvent, type FormEvent } from 'react';
import { useOperationCenter } from '../components/layout/OperationTrackerBar';
import { PageBody, TopBar } from '../components/layout/TopBar';
import { ConfirmActionModal, PaginationBar } from '../components/resources/ResourceShared';
import { Button } from '../components/ui/Button';
import { EmptyState } from '../components/ui/EmptyState';
import { ErrorState } from '../components/ui/ErrorState';
import { Input } from '../components/ui/Input';
import { RefreshButton } from '../components/ui/RefreshButton';
import { Select } from '../components/ui/Select';
import { TableSkeleton } from '../components/ui/Skeleton';
import { StatusPill } from '../components/ui/StatusPill';
import { ApiError, apiFetch, apiFetchWithMeta } from '../lib/api';
import { useAuth } from '../lib/auth';
import {
  formatAuditAction,
  formatDateTime,
  formatDurationMs,
  formatErrorDetail,
  formatResourceId,
  formatRoleLabel,
  formatTargetType,
  mapOperationStatus,
} from '../lib/format';
import { handleTabListKeyDown, isImeComposing, useDialogFocus } from '../lib/keyboard';

export interface AuditLogItem {
  id: string;
  user_id?: string | null;
  username: string;
  role: string;
  source_ip: string;
  action: string;
  target_type: string;
  target_id: string;
  params_summary: Record<string, unknown>;
  status: string;
  error_message?: string;
  duration_ms: number;
  created_at: string;
}

export interface SSHCredentialItem {
  id: string;
  name: string;
  username: string;
  auth_type: 'key' | 'password';
  scope: 'global' | 'group';
  group_name?: string;
  has_passphrase?: boolean;
  created_at?: string;
  updated_at?: string;
}

export interface BastionItem {
  id: string;
  name: string;
  host: string;
  port: number;
  username: string;
  ssh_credential_id?: string | null;
  ssh_credential_name?: string;
  scope: 'global' | 'group';
  group_name?: string;
  host_key_fingerprint: string;
  created_at: string;
  updated_at: string;
}

interface AccountGroupSource {
  id: string;
  group_name: string;
}

type VaultTab = 'audit' | 'credentials' | 'bastions';
export type VaultAuditSection = 'all' | 'vault' | 'audit';

export interface VaultAuditPageProps {
  section?: VaultAuditSection;
}

function errorMessage(err: unknown, fallback: string): string {
  if (err instanceof ApiError) return err.message;
  if (err instanceof Error && err.message) return err.message;
  return fallback;
}

function formatParamValue(value: unknown): string {
  if (Array.isArray(value)) {
    if (value.length === 0) return '[]';
    const allPrimitive = value.every(
      (item) => typeof item === 'string' || typeof item === 'number' || typeof item === 'boolean',
    );
    if (allPrimitive && value.length <= 3) {
      const joined = value
        .map((item) => (typeof item === 'string' ? formatResourceId(item) : String(item)))
        .join(', ');
      if (joined.length <= 40) {
        return `[${joined}]`;
      }
    }
    return `[${value.length} 项]`;
  }
  if (value !== null && typeof value === 'object') {
    const objEntries = Object.entries(value as Record<string, unknown>);
    if (objEntries.length === 0) return '{}';
    const allPrimitive = objEntries.every(
      ([, v]) => typeof v === 'string' || typeof v === 'number' || typeof v === 'boolean',
    );
    if (allPrimitive && objEntries.length <= 2) {
      const joined = objEntries.map(([k, v]) => `${k}:${String(v)}`).join(', ');
      if (joined.length <= 40) {
        return `{${joined}}`;
      }
    }
    return `{${objEntries.length} 项}`;
  }
  if (typeof value === 'string') {
    return formatResourceId(value);
  }
  return String(value);
}

function formatParamsSummary(params: Record<string, unknown> | undefined, errMsg?: string): string {
  if (errMsg) return errMsg;
  if (!params) return '—';
  const entries = Object.entries(params).filter(
    ([, val]) => val !== undefined && val !== null && val !== '',
  );
  if (entries.length === 0) return '—';

  const priorityOf = ([k, v]: [string, unknown]): number => {
    if (Array.isArray(v) || (v !== null && typeof v === 'object')) return 2;
    if (k.endsWith('_external_id') || k === 'external_id') return 1;
    return 0;
  };

  const ordered = [...entries].sort((a, b) => priorityOf(a) - priorityOf(b));
  const shown = ordered.slice(0, 4).map(([k, v]) => `${k}=${formatParamValue(v)}`);
  const remaining = ordered.length - shown.length;
  return remaining > 0 ? `${shown.join(', ')} (+${remaining})` : shown.join(', ');
}

/**
 * Screen 12: Admin-only Audit Logs, Encrypted SSH Credentials Vault, and Managed Bastions (Doop vnpVQq3LHK).
 */
export function VaultAuditPage({ section = 'all' }: VaultAuditPageProps = {}) {
  const { isLoading: authLoading, hasRole } = useAuth();
  const isAdmin = hasRole('admin');
  const queryClient = useQueryClient();
  const { notify } = useOperationCenter();

  const initialTab: VaultTab = section === 'vault' ? 'credentials' : 'audit';
  const [activeTab, setActiveTab] = useState<VaultTab>(initialTab);

  useEffect(() => {
    if (section === 'audit' && activeTab !== 'audit') {
      setActiveTab('audit');
    } else if (section === 'vault' && activeTab === 'audit') {
      setActiveTab('credentials');
    }
  }, [section, activeTab]);

  // Audit filter & pagination state
  const [userDraft, setUserDraft] = useState('');
  const [actionDraft, setActionDraft] = useState('');
  const [userFilter, setUserFilter] = useState('');
  const [actionFilter, setActionFilter] = useState('');
  const [targetTypeFilter, setTargetTypeFilter] = useState('');
  const [statusFilter, setStatusFilter] = useState('');
  const [fromFilter, setFromFilter] = useState('');
  const [toFilter, setToFilter] = useState('');
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(20);

  // Modals
  const [selectedAuditLog, setSelectedAuditLog] = useState<AuditLogItem | null>(null);
  const [credModal, setCredModal] = useState<{
    open: boolean;
    editing: SSHCredentialItem | null;
  }>({ open: false, editing: null });
  const [bastionModal, setBastionModal] = useState<{
    open: boolean;
    editing: BastionItem | null;
  }>({ open: false, editing: null });
  const [deleteCredTarget, setDeleteCredTarget] = useState<SSHCredentialItem | null>(null);
  const [deleteBastionTarget, setDeleteBastionTarget] = useState<BastionItem | null>(null);

  // Debounce text filters (user & action)
  useEffect(() => {
    const timer = window.setTimeout(() => {
      const nextUser = userDraft.trim();
      const nextAction = actionDraft.trim();
      if (nextUser !== userFilter || nextAction !== actionFilter) {
        setUserFilter(nextUser);
        setActionFilter(nextAction);
        setPage(1);
      }
    }, 250);
    return () => window.clearTimeout(timer);
  }, [userDraft, actionDraft, userFilter, actionFilter]);

  const auditQueryString = useMemo(() => {
    const p = new URLSearchParams();
    if (userFilter) p.set('user', userFilter);
    if (actionFilter) p.set('action', actionFilter);
    if (targetTypeFilter) p.set('target_type', targetTypeFilter);
    if (statusFilter) p.set('status', statusFilter);
    if (fromFilter) p.set('from', fromFilter);
    if (toFilter) p.set('to', toFilter);
    p.set('page', String(page));
    p.set('page_size', String(pageSize));
    return p.toString();
  }, [userFilter, actionFilter, targetTypeFilter, statusFilter, fromFilter, toFilter, page, pageSize]);

  const auditQuery = useQuery({
    queryKey: ['audit-logs', auditQueryString],
    queryFn: () => apiFetchWithMeta<AuditLogItem[]>(`/api/v1/audit-logs?${auditQueryString}`),
    enabled: !authLoading && isAdmin && section !== 'vault',
  });

  const credsQuery = useQuery({
    queryKey: ['ssh-credentials', 'vault'],
    queryFn: () => apiFetch<SSHCredentialItem[]>('/api/v1/ssh-credentials'),
    enabled: !authLoading && isAdmin && section !== 'audit',
  });

  const bastionsQuery = useQuery({
    queryKey: ['bastions', 'vault'],
    queryFn: () => apiFetch<BastionItem[]>('/api/v1/bastions'),
    enabled: !authLoading && isAdmin && section !== 'audit',
  });

  const accountsQuery = useQuery({
    queryKey: ['accounts', 'vault-groups'],
    queryFn: () => apiFetch<AccountGroupSource[]>('/api/v1/accounts'),
    enabled: !authLoading && isAdmin && section !== 'audit',
  });

  const auditLogs = auditQuery.data?.data ?? [];
  const auditMeta = auditQuery.data?.meta;
  const auditTotal = auditMeta?.total ?? auditLogs.length;
  const auditTotalPages =
    auditMeta?.total_pages ?? (auditTotal > 0 ? Math.ceil(auditTotal / pageSize) : 0);

  const credentials = credsQuery.data ?? [];
  const bastions = bastionsQuery.data ?? [];

  const knownGroups = useMemo(() => {
    const set = new Set<string>();
    for (const acc of accountsQuery.data ?? []) {
      if (acc.group_name) set.add(acc.group_name);
    }
    return Array.from(set).sort();
  }, [accountsQuery.data]);

  const deleteCredMutation = useMutation({
    mutationFn: (id: string) =>
      apiFetch<{ deleted: boolean }>(`/api/v1/ssh-credentials/${id}`, { method: 'DELETE' }),
    onSuccess: () => {
      const targetName = deleteCredTarget?.name;
      setDeleteCredTarget(null);
      notify({
        tone: 'success',
        title: 'SSH 凭据已删除',
        message: targetName || undefined,
      });
      void queryClient.invalidateQueries({ queryKey: ['ssh-credentials'] });
      void queryClient.invalidateQueries({ queryKey: ['bastions'] });
    },
    onError: () => {},
  });

  const deleteBastionMutation = useMutation({
    mutationFn: (id: string) =>
      apiFetch<{ deleted: boolean }>(`/api/v1/bastions/${id}`, { method: 'DELETE' }),
    onSuccess: () => {
      const targetName = deleteBastionTarget?.name;
      setDeleteBastionTarget(null);
      notify({
        tone: 'success',
        title: '跳板机已删除',
        message: targetName || undefined,
      });
      void queryClient.invalidateQueries({ queryKey: ['bastions'] });
    },
    onError: () => {},
  });

  const exportAuditLogs = () => {
    const blob = new Blob([JSON.stringify(auditLogs, null, 2)], { type: 'application/json' });
    const url = URL.createObjectURL(blob);
    const link = document.createElement('a');
    link.href = url;
    link.download = `cloudex-audit-logs-p${page}.json`;
    link.click();
    window.setTimeout(() => URL.revokeObjectURL(url), 1000);
  };

  const visibleTabs: readonly VaultTab[] =
    section === 'all' ? ['audit', 'credentials', 'bastions'] : ['credentials', 'bastions'];

  const pageTitle =
    section === 'audit' ? '审计日志' : section === 'vault' ? '密钥与跳板机' : '密钥与日志';
  const pageSubtitle =
    section === 'audit'
      ? `共 ${auditTotal} 条操作记录`
      : `${credentials.length} 个 SSH 密钥 / ${bastions.length} 台跳板机`;
  const hasAuditFilters = Boolean(
    userDraft || actionDraft || targetTypeFilter || statusFilter || fromFilter || toFilter,
  );
  const resetAuditFilters = () => {
    setUserDraft('');
    setActionDraft('');
    setUserFilter('');
    setActionFilter('');
    setTargetTypeFilter('');
    setStatusFilter('');
    setFromFilter('');
    setToFilter('');
    setPage(1);
  };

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
          <>
            {activeTab === 'audit' && (
              <Button
                tone="secondary"
                size="md"
                disabled={auditLogs.length === 0}
                onClick={exportAuditLogs}
              >
                <Download size={14} strokeWidth={1.5} aria-hidden="true" />
                <span>导出日志</span>
              </Button>
            )}
            <RefreshButton
              isFetching={
                activeTab === 'audit'
                  ? auditQuery.isFetching
                  : activeTab === 'credentials'
                    ? credsQuery.isFetching
                    : bastionsQuery.isFetching
              }
              onRefresh={() =>
                activeTab === 'audit'
                  ? auditQuery.refetch()
                  : activeTab === 'credentials'
                    ? credsQuery.refetch()
                    : bastionsQuery.refetch()
              }
            />
            {section !== 'audit' &&
              (activeTab === 'bastions' ? (
                <Button
                  tone="primary"
                  size="md"
                  onClick={() => setBastionModal({ open: true, editing: null })}
                >
                  <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
                  <span>添加跳板机</span>
                </Button>
              ) : (
                <Button
                  tone="primary"
                  size="md"
                  onClick={() => setCredModal({ open: true, editing: null })}
                >
                  <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
                  <span>添加密钥</span>
                </Button>
              ))}
          </>
        }
      />

      {/* Full-Bleed Sticky Secondary Tab Bar below TopBar */}
      {section !== 'audit' && (
        <div className="sticky top-14 z-10 bg-[var(--color-surface)] border-b border-[var(--color-border)] px-6 xl:px-8 shrink-0">
          <div
            role="tablist"
            aria-label="密钥与日志视图切换"
            className="w-full max-w-[1440px] mx-auto h-12 flex items-center gap-6"
          >
            {section === 'all' && (
              <button
                id="vault-tab-audit"
                type="button"
                role="tab"
                aria-selected={activeTab === 'audit'}
                aria-controls="vault-panel-audit"
                tabIndex={activeTab === 'audit' ? 0 : -1}
                onKeyDown={(e) => handleTabListKeyDown(e, visibleTabs, activeTab, setActiveTab)}
                onClick={() => setActiveTab('audit')}
                className={[
                  'relative h-12 inline-flex items-center gap-1.5 text-[13px] font-medium cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] whitespace-nowrap shrink-0',
                  activeTab === 'audit'
                    ? 'text-[var(--color-ink)] after:content-[""] after:absolute after:inset-x-0 after:bottom-0 after:border-b-2 after:border-[var(--color-ink)] forced-colors:after:border-[Highlight]'
                    : 'text-[var(--color-ink-secondary)] hover:text-[var(--color-ink)]',
                ].join(' ')}
              >
                <span>操作日志</span>
                <span
                  className={[
                    'font-mono text-[12px] font-medium tabular-nums leading-4',
                    activeTab === 'audit'
                      ? 'text-[var(--color-ink)]'
                      : 'text-[var(--color-ink-muted)]',
                  ].join(' ')}
                >
                  {auditTotal}
                </span>
              </button>
            )}

            <button
              id="vault-tab-credentials"
              type="button"
              role="tab"
              aria-selected={activeTab === 'credentials'}
              aria-controls="vault-panel-credentials"
              tabIndex={activeTab === 'credentials' ? 0 : -1}
              onKeyDown={(e) => handleTabListKeyDown(e, visibleTabs, activeTab, setActiveTab)}
              onClick={() => setActiveTab('credentials')}
              className={[
                'relative h-12 inline-flex items-center gap-1.5 text-[13px] font-medium cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] whitespace-nowrap shrink-0',
                activeTab === 'credentials'
                  ? 'text-[var(--color-ink)] after:content-[""] after:absolute after:inset-x-0 after:bottom-0 after:border-b-2 after:border-[var(--color-ink)] forced-colors:after:border-[Highlight]'
                  : 'text-[var(--color-ink-secondary)] hover:text-[var(--color-ink)]',
              ].join(' ')}
            >
              <span>SSH 密钥</span>
              <span
                className={[
                  'font-mono text-[12px] font-medium tabular-nums leading-4',
                  activeTab === 'credentials'
                    ? 'text-[var(--color-ink)]'
                    : 'text-[var(--color-ink-muted)]',
                ].join(' ')}
              >
                {credentials.length}
              </span>
            </button>

            <button
              id="vault-tab-bastions"
              type="button"
              role="tab"
              aria-selected={activeTab === 'bastions'}
              aria-controls="vault-panel-bastions"
              tabIndex={activeTab === 'bastions' ? 0 : -1}
              onKeyDown={(e) => handleTabListKeyDown(e, visibleTabs, activeTab, setActiveTab)}
              onClick={() => setActiveTab('bastions')}
              className={[
                'relative h-12 inline-flex items-center gap-1.5 text-[13px] font-medium cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] whitespace-nowrap shrink-0',
                activeTab === 'bastions'
                  ? 'text-[var(--color-ink)] after:content-[""] after:absolute after:inset-x-0 after:bottom-0 after:border-b-2 after:border-[var(--color-ink)] forced-colors:after:border-[Highlight]'
                  : 'text-[var(--color-ink-secondary)] hover:text-[var(--color-ink)]',
              ].join(' ')}
            >
              <span>跳板机</span>
              <span
                className={[
                  'font-mono text-[12px] font-medium tabular-nums leading-4',
                  activeTab === 'bastions'
                    ? 'text-[var(--color-ink)]'
                    : 'text-[var(--color-ink-muted)]',
                ].join(' ')}
              >
                {bastions.length}
              </span>
            </button>
          </div>
        </div>
      )}

      <PageBody>
        {/* Tab 1: 操作日志 */}
        {activeTab === 'audit' && (
          <section
            id="vault-panel-audit"
            role="tabpanel"
            aria-labelledby={section === 'all' ? 'vault-tab-audit' : undefined}
            aria-busy={authLoading || auditQuery.isFetching}
            className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0"
          >
            <div className="px-4 py-3 border-b border-[var(--color-border)] flex flex-wrap items-center justify-between gap-2.5">
              <div className="flex flex-wrap items-center gap-2">
                <Input
                  type="search"
                  size="sm"
                  leadingIcon={<Search size={14} strokeWidth={1.5} aria-hidden="true" />}
                  wrapperClassName="w-[160px]"
                  value={userDraft}
                  onChange={(e) => setUserDraft(e.target.value)}
                  onKeyDown={(e) => {
                    if (isImeComposing(e)) return;
                    if (e.key === 'Enter') {
                      e.preventDefault();
                      setUserFilter(userDraft.trim());
                      setPage(1);
                    }
                  }}
                  placeholder="成员用户名"
                  aria-label="成员筛选"
                />

                <Input
                  type="text"
                  size="sm"
                  value={actionDraft}
                  onChange={(e) => setActionDraft(e.target.value)}
                  onKeyDown={(e) => {
                    if (isImeComposing(e)) return;
                    if (e.key === 'Enter') {
                      e.preventDefault();
                      setActionFilter(actionDraft.trim());
                      setPage(1);
                    }
                  }}
                  placeholder="操作类型"
                  aria-label="操作类型筛选"
                  className="w-[192px] font-mono"
                />

                <Select
                  ariaLabel="资源类型筛选"
                  size="sm"
                  value={targetTypeFilter}
                  onChange={(val) => {
                    setTargetTypeFilter(val);
                    setPage(1);
                  }}
                  options={[
                    { value: '', label: '资源类型：全部' },
                    { value: 'vm', label: '云主机' },
                    { value: 'cloud_account', label: '云账号' },
                    { value: 'sync_task', label: '同步任务' },
                    { value: 'user', label: '成员' },
                    { value: 'ssh_credential', label: 'SSH 密钥' },
                    { value: 'bastion', label: '跳板机' },
                  ]}
                  className="min-w-[152px]"
                />

                <Select
                  ariaLabel="状态筛选"
                  size="sm"
                  value={statusFilter}
                  onChange={(val) => {
                    setStatusFilter(val);
                    setPage(1);
                  }}
                  options={[
                    { value: '', label: '状态：全部' },
                    { value: 'succeeded', label: '成功' },
                    { value: 'failed', label: '失败' },
                  ]}
                  className="min-w-[120px]"
                />
              </div>

              <div className="flex flex-wrap items-center gap-2">
                <label className="inline-flex items-center gap-1.5 text-[12px] text-[var(--color-ink-muted)]">
                  <span>起</span>
                  <Input
                    type="date"
                    size="sm"
                    aria-label="开始日期"
                    value={fromFilter}
                    onChange={(e) => {
                      setFromFilter(e.target.value);
                      setPage(1);
                    }}
                    className="font-mono tabular-nums"
                  />
                </label>
                <label className="inline-flex items-center gap-1.5 text-[12px] text-[var(--color-ink-muted)]">
                  <span>止</span>
                  <Input
                    type="date"
                    size="sm"
                    aria-label="结束日期"
                    value={toFilter}
                    onChange={(e) => {
                      setToFilter(e.target.value);
                      setPage(1);
                    }}
                    className="font-mono tabular-nums"
                  />
                </label>
                {hasAuditFilters && (
                  <Button tone="ghost" size="sm" onClick={resetAuditFilters}>
                    重置筛选
                  </Button>
                )}
              </div>
            </div>

            {authLoading || auditQuery.isLoading ? (
              <TableSkeleton rows={5} columns={6} />
            ) : auditQuery.isError ? (
              <ErrorState
                variant="block"
                message={`查询审计日志失败：${errorMessage(auditQuery.error, '请稍后重试')}`}
                onRetry={() => void auditQuery.refetch()}
              />
            ) : auditLogs.length === 0 ? (
              <EmptyState
                icon={FileText}
                title="暂无匹配记录"
                description={
                  hasAuditFilters
                    ? '没有符合当前筛选条件的操作记录，可调整条件或重置筛选'
                    : '执行控制台或云资源操作后将自动记录审计日志'
                }
                action={
                  hasAuditFilters ? (
                    <Button tone="secondary" size="sm" onClick={resetAuditFilters}>
                      重置筛选
                    </Button>
                  ) : undefined
                }
              />
            ) : (
              <div
                className="overflow-x-auto"
                tabIndex={0}
                role="region"
                aria-label="操作日志列表"
              >
                <table className="w-full border-collapse">
                  <thead>
                    <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)] text-left text-[12px] font-medium text-[var(--color-ink-muted)]">
                      <th scope="col" className="py-2.5 pl-4 pr-3 whitespace-nowrap">时间 / 来源 IP</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">成员</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">操作 / 资源对象</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">变更详情</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">状态</th>
                      <th scope="col" className="py-2.5 pl-3 pr-4 text-right whitespace-nowrap">操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {auditLogs.map((log) => {
                      const st = mapOperationStatus(log.status);
                      const summaryText = formatParamsSummary(log.params_summary, log.error_message);
                      const hasError = Boolean(log.error_message);
                      const actionLabel = formatAuditAction(log.action);
                      const targetTypeLabel = formatTargetType(log.target_type);
                      return (
                        <tr
                          key={log.id}
                          className="bg-[var(--color-surface)] border-b last:border-b-0 border-[var(--color-border)] hover:bg-[var(--color-surface-subtle)] transition-colors duration-150 ease-[var(--ease-out)]"
                        >
                          <td className="py-3 pl-4 pr-3 whitespace-nowrap align-middle font-mono tabular-nums">
                            <div className="text-[12px] text-[var(--color-ink)]">
                              {formatDateTime(log.created_at)}
                            </div>
                            <div className="mt-0.5 text-[12px] text-[var(--color-ink-muted)]">
                              {log.source_ip || '—'}
                            </div>
                          </td>
                          <td className="py-3 px-3 whitespace-nowrap align-middle">
                            <div
                              title={log.username || 'system'}
                              className="font-medium text-[13px] text-[var(--color-ink)]"
                            >
                              {log.username || 'system'}
                            </div>
                            {log.role && (
                              <div
                                title={log.role}
                                className="mt-0.5 text-[12px] text-[var(--color-ink-muted)]"
                              >
                                {formatRoleLabel(log.role)}
                              </div>
                            )}
                          </td>
                          <td className="py-3 px-3 whitespace-nowrap align-middle">
                            <div>
                              <span
                                title={log.action}
                                className="inline-flex items-center h-5 px-1.5 rounded-[4px] bg-[var(--color-surface-hover)] border border-[var(--color-border)] text-[11px] font-medium text-[var(--color-ink-secondary)]"
                              >
                                {actionLabel}
                              </span>
                            </div>
                            <div className="mt-1 font-mono text-[12px] text-[var(--color-ink-muted)]">
                              <span
                                className="block max-w-[180px] xl:max-w-[240px] truncate"
                                title={log.target_id || log.target_type}
                              >
                                {targetTypeLabel}
                                {log.target_id ? ` / ${formatResourceId(log.target_id)}` : ''}
                              </span>
                            </div>
                          </td>
                          <td
                            title={summaryText}
                            className="py-3 px-3 font-mono text-[12px] min-w-[140px] max-w-[260px] whitespace-normal align-middle"
                          >
                            {hasError ? (
                              <button
                                type="button"
                                onClick={() => setSelectedAuditLog(log)}
                                title={log.error_message}
                                className="text-left font-mono text-[12px] leading-[18px] text-[var(--color-status-danger)] hover:underline cursor-pointer line-clamp-2 [overflow-wrap:anywhere]"
                              >
                                {summaryText}
                              </button>
                            ) : (
                              <div className="leading-[18px] text-[var(--color-ink-secondary)] line-clamp-2 [overflow-wrap:anywhere]">
                                {summaryText}
                              </div>
                            )}
                          </td>
                          <td className="py-3 px-3 whitespace-nowrap align-middle">
                            <div className="inline-flex items-center gap-2">
                              <StatusPill state={st.state} label={st.label} />
                              <span
                                data-slot="audit-duration"
                                aria-hidden={!(log.duration_ms > 0) || undefined}
                                className="inline-block w-[48px] text-right font-mono text-[12px] text-[var(--color-ink-muted)] tabular-nums shrink-0"
                              >
                                {log.duration_ms > 0 ? formatDurationMs(log.duration_ms) : ''}
                              </span>
                            </div>
                          </td>
                          <td className="py-3 pl-3 pr-4 text-right whitespace-nowrap align-middle">
                            <Button
                              tone="secondary"
                              size="xs"
                              onClick={() => setSelectedAuditLog(log)}
                            >
                              详情
                            </Button>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}

            <PaginationBar
              total={auditTotal}
              unitLabel="条记录"
              page={page}
              pageSize={pageSize}
              totalPages={auditTotalPages}
              onPageChange={setPage}
              onPageSizeChange={(nextSize) => {
                setPageSize(nextSize);
                setPage(1);
              }}
            />
          </section>
        )}

        {/* Tab 2: SSH 密钥库 */}
        {activeTab === 'credentials' && (
          <section
            id="vault-panel-credentials"
            role="tabpanel"
            aria-labelledby={section !== 'audit' ? 'vault-tab-credentials' : undefined}
            aria-busy={authLoading || credsQuery.isFetching}
            className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0"
          >
            <div className="min-h-[48px] px-5 py-2 border-b border-[var(--color-border)] flex items-center justify-between">
              <h2 className="text-[14px] font-medium text-[var(--color-ink)]">
                托管 SSH 密钥与密码凭据
              </h2>
            </div>

            {authLoading || credsQuery.isLoading ? (
              <TableSkeleton rows={4} columns={6} />
            ) : credsQuery.isError ? (
              <ErrorState
                variant="block"
                message={`加载 SSH 凭据失败：${errorMessage(credsQuery.error, '请稍后重试')}`}
                onRetry={() => void credsQuery.refetch()}
              />
            ) : credentials.length === 0 ? (
              <EmptyState
                icon={KeyRound}
                title="暂无 SSH 凭据"
                description="添加加密存储的 SSH 私钥或登录密码凭据用于连接云主机或跳板机"
                action={
                  <Button
                    tone="primary"
                    size="sm"
                    onClick={() => setCredModal({ open: true, editing: null })}
                  >
                    <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
                    <span>新增凭据</span>
                  </Button>
                }
              />
            ) : (
              <div
                className="overflow-x-auto"
                tabIndex={0}
                role="region"
                aria-label="SSH 密钥凭据列表"
              >
                <table className="w-full border-collapse">
                  <thead>
                    <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)] text-left text-[12px] font-medium text-[var(--color-ink-muted)]">
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">凭据名称 / 用户名</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">认证方式</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">可见范围</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">密文保护</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">更新时间</th>
                      <th scope="col" className="py-2.5 px-3 text-right whitespace-nowrap">操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {credentials.map((cred) => (
                      <tr
                        key={cred.id}
                        className="bg-[var(--color-surface)] border-b last:border-b-0 border-[var(--color-border)] hover:bg-[var(--color-surface-subtle)] transition-colors duration-150 ease-[var(--ease-out)]"
                      >
                        <td className="py-3 px-3 whitespace-nowrap align-middle">
                          <div className="max-w-[180px] xl:max-w-[240px]">
                            <div
                              title={cred.name}
                              className="font-mono text-[13px] font-medium text-[var(--color-ink)] truncate"
                            >
                              {cred.name}
                            </div>
                            <div
                              title={cred.username}
                              className="mt-0.5 font-mono text-[11px] text-[var(--color-ink-muted)] truncate"
                            >
                              {cred.username}
                            </div>
                          </div>
                        </td>
                        <td className="py-3 px-3 whitespace-nowrap align-middle">
                          <span className="inline-flex items-center h-5 px-1.5 rounded-[4px] bg-[var(--color-surface-hover)] border border-[var(--color-border)] text-[11px] font-medium text-[var(--color-ink)]">
                            {cred.auth_type === 'key' ? 'SSH 私钥' : '登录密码'}
                          </span>
                        </td>
                        <td className="py-3 px-3 whitespace-nowrap align-middle">
                          {cred.scope === 'group' ? (
                            <span
                              title={`分组：${cred.group_name}`}
                              className="inline-flex items-center h-5 max-w-[144px] px-1.5 rounded-[4px] bg-[var(--color-surface-subtle)] border border-[var(--color-border)] font-mono text-[11px] text-[var(--color-ink)]"
                            >
                              <span className="truncate">分组：{cred.group_name}</span>
                            </span>
                          ) : (
                            <span className="inline-flex items-center h-5 px-1.5 rounded-[4px] bg-[var(--color-surface-hover)] border border-[var(--color-border)] text-[11px] text-[var(--color-ink-secondary)]">
                              全局可用
                            </span>
                          )}
                        </td>
                        <td className="py-3 px-3 whitespace-nowrap align-middle text-[12px] text-[var(--color-ink-muted)]">
                          {cred.auth_type === 'key'
                            ? cred.has_passphrase
                              ? '含口令'
                              : '无口令'
                            : '密码'}
                        </td>
                        <td className="py-3 px-3 whitespace-nowrap align-middle font-mono text-[12px] text-[var(--color-ink-muted)] tabular-nums">
                          {formatDateTime(cred.updated_at ?? cred.created_at)}
                        </td>
                        <td className="py-3 px-3 text-right whitespace-nowrap align-middle">
                          <div className="inline-flex items-center justify-end gap-1">
                            <Button
                              tone="secondary"
                              size="xs"
                              onClick={() => setCredModal({ open: true, editing: cred })}
                            >
                              编辑
                            </Button>
                            <Button
                              tone="danger"
                              size="xs"
                              onClick={() => {
                                deleteCredMutation.reset();
                                setDeleteCredTarget(cred);
                              }}
                            >
                              删除
                            </Button>
                          </div>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}

            <div className="px-4 py-3 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex items-center justify-between text-[12px] text-[var(--color-ink-muted)]">
              <span className="tabular-nums">共 {credentials.length} 个托管凭据</span>
            </div>
          </section>
        )}

        {/* Tab 3: 跳板机 */}
        {activeTab === 'bastions' && (
          <section
            id="vault-panel-bastions"
            role="tabpanel"
            aria-labelledby={section !== 'audit' ? 'vault-tab-bastions' : undefined}
            aria-busy={authLoading || bastionsQuery.isFetching}
            className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0"
          >
            <div className="min-h-[48px] px-5 py-2 border-b border-[var(--color-border)] flex items-center justify-between">
              <h2 className="text-[14px] font-medium text-[var(--color-ink)]">
                托管跳板机列表
              </h2>
            </div>

            {authLoading || bastionsQuery.isLoading ? (
              <TableSkeleton rows={4} columns={6} />
            ) : bastionsQuery.isError ? (
              <ErrorState
                variant="block"
                message={`加载跳板机列表失败：${errorMessage(bastionsQuery.error, '请稍后重试')}`}
                onRetry={() => void bastionsQuery.refetch()}
              />
            ) : bastions.length === 0 ? (
              <EmptyState
                icon={Server}
                title="暂无跳板机"
                description="配置托管跳板机并通过 SSH 凭据安全中转连接内网主机"
                action={
                  <Button
                    tone="primary"
                    size="sm"
                    onClick={() => setBastionModal({ open: true, editing: null })}
                  >
                    <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
                    <span>新增跳板机</span>
                  </Button>
                }
              />
            ) : (
              <div
                className="overflow-x-auto"
                tabIndex={0}
                role="region"
                aria-label="托管跳板机列表"
              >
                <table className="w-full border-collapse">
                  <thead>
                    <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)] text-left text-[12px] font-medium text-[var(--color-ink-muted)]">
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">跳板机名称</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">主机地址 / 用户名</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">关联 SSH 凭据</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">可见范围</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">主机指纹 (TOFU)</th>
                      <th scope="col" className="py-2.5 px-3 text-right whitespace-nowrap">操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {bastions.map((b) => (
                      <tr
                        key={b.id}
                        className="bg-[var(--color-surface)] border-b last:border-b-0 border-[var(--color-border)] hover:bg-[var(--color-surface-subtle)] transition-colors duration-150 ease-[var(--ease-out)]"
                      >
                        <td className="py-3 px-3 whitespace-nowrap align-middle">
                          <span
                            title={b.name}
                            className="block max-w-[144px] xl:max-w-[180px] truncate font-mono text-[13px] font-medium text-[var(--color-ink)]"
                          >
                            {b.name}
                          </span>
                        </td>
                        <td className="py-3 px-3 whitespace-nowrap align-middle font-mono tabular-nums">
                          <div className="max-w-[168px] xl:max-w-[220px]">
                            <div
                              title={`${b.host}:${b.port}`}
                              className="text-[12px] text-[var(--color-ink)] truncate"
                            >
                              {b.host}:{b.port}
                            </div>
                            <div className="mt-0.5 text-[11px] text-[var(--color-ink-muted)] truncate">
                              {b.username || '沿用凭据'}
                            </div>
                          </div>
                        </td>
                        <td className="py-3 px-3 whitespace-nowrap align-middle">
                          {b.ssh_credential_name ? (
                            <span
                              title={b.ssh_credential_name}
                              className="inline-flex items-center h-5 max-w-[144px] px-1.5 rounded-[4px] bg-[var(--color-status-info-bg)] border border-[var(--color-status-info-border)] font-mono text-[11px] font-medium text-[var(--color-status-info)] whitespace-nowrap"
                            >
                              <span className="truncate">{b.ssh_credential_name}</span>
                            </span>
                          ) : (
                            <span className="text-[12px] text-[var(--color-status-warning)]">
                              未绑定凭据
                            </span>
                          )}
                        </td>
                        <td className="py-3 px-3 whitespace-nowrap align-middle">
                          {b.scope === 'group' ? (
                            <span
                              title={`分组：${b.group_name}`}
                              className="inline-flex items-center h-5 max-w-[136px] px-1.5 rounded-[4px] bg-[var(--color-surface-subtle)] border border-[var(--color-border)] font-mono text-[11px] text-[var(--color-ink)]"
                            >
                              <span className="truncate">分组：{b.group_name}</span>
                            </span>
                          ) : (
                            <span className="inline-flex items-center h-5 px-1.5 rounded-[4px] bg-[var(--color-surface-hover)] border border-[var(--color-border)] text-[11px] text-[var(--color-ink-secondary)]">
                              全局可用
                            </span>
                          )}
                        </td>
                        <td
                          title={b.host_key_fingerprint || '首次连接确认'}
                          className="py-3 px-3 whitespace-nowrap align-middle font-mono text-[11px] text-[var(--color-ink-muted)]"
                        >
                          <span className="block max-w-[168px] xl:max-w-[220px] truncate">
                            {b.host_key_fingerprint || '首次连接确认'}
                          </span>
                        </td>
                        <td className="py-3 px-3 text-right whitespace-nowrap align-middle">
                          <div className="inline-flex items-center justify-end gap-1">
                            <Button
                              tone="secondary"
                              size="xs"
                              onClick={() => setBastionModal({ open: true, editing: b })}
                            >
                              编辑
                            </Button>
                            <Button
                              tone="danger"
                              size="xs"
                              onClick={() => {
                                deleteBastionMutation.reset();
                                setDeleteBastionTarget(b);
                              }}
                            >
                              删除
                            </Button>
                          </div>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}

            <div className="px-4 py-3 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex items-center justify-between text-[12px] text-[var(--color-ink-muted)]">
              <span className="tabular-nums">共 {bastions.length} 台托管跳板机</span>
            </div>
          </section>
        )}
      </PageBody>

      <AuditLogDetailModal
        log={selectedAuditLog}
        onClose={() => setSelectedAuditLog(null)}
      />

      <CredentialFormModal
        open={credModal.open}
        editing={credModal.editing}
        knownGroups={knownGroups}
        onClose={() => setCredModal({ open: false, editing: null })}
        onSaved={() => {
          setCredModal({ open: false, editing: null });
          notify({ tone: 'success', title: 'SSH 凭据已加密保存' });
          void queryClient.invalidateQueries({ queryKey: ['ssh-credentials'] });
          void queryClient.invalidateQueries({ queryKey: ['bastions'] });
        }}
      />

      <BastionFormModal
        open={bastionModal.open}
        editing={bastionModal.editing}
        credentials={credentials}
        knownGroups={knownGroups}
        onClose={() => setBastionModal({ open: false, editing: null })}
        onSaved={() => {
          setBastionModal({ open: false, editing: null });
          notify({ tone: 'success', title: '托管跳板机配置已保存' });
          void queryClient.invalidateQueries({ queryKey: ['bastions'] });
        }}
      />

      <ConfirmActionModal
        open={Boolean(deleteCredTarget)}
        title="删除 SSH 凭据"
        description={
          deleteCredTarget
            ? `确认删除 SSH 凭据「${deleteCredTarget.name}」？关联跳板机将解除绑定`
            : ''
        }
        confirmLabel="确认删除"
        isPending={deleteCredMutation.isPending}
        errorMessage={
          deleteCredMutation.isError
            ? errorMessage(deleteCredMutation.error, '删除 SSH 凭据失败')
            : null
        }
        onClose={() => {
          deleteCredMutation.reset();
          setDeleteCredTarget(null);
        }}
        onConfirm={() => {
          if (deleteCredMutation.isPending || !deleteCredTarget) return;
          deleteCredMutation.mutate(deleteCredTarget.id);
        }}
      />

      <ConfirmActionModal
        open={Boolean(deleteBastionTarget)}
        title="删除跳板机"
        description={
          deleteBastionTarget
            ? `确认删除跳板机「${deleteBastionTarget.name}」(${deleteBastionTarget.host}:${deleteBastionTarget.port})？`
            : ''
        }
        confirmLabel="确认删除"
        isPending={deleteBastionMutation.isPending}
        errorMessage={
          deleteBastionMutation.isError
            ? errorMessage(deleteBastionMutation.error, '删除跳板机失败')
            : null
        }
        onClose={() => {
          deleteBastionMutation.reset();
          setDeleteBastionTarget(null);
        }}
        onConfirm={() => {
          if (deleteBastionMutation.isPending || !deleteBastionTarget) return;
          deleteBastionMutation.mutate(deleteBastionTarget.id);
        }}
      />
    </>
  );
}

interface CredentialFormModalProps {
  open: boolean;
  editing: SSHCredentialItem | null;
  knownGroups: string[];
  onClose: () => void;
  onSaved: () => void;
}

function CredentialFormModal({
  open,
  editing,
  knownGroups,
  onClose,
  onSaved,
}: CredentialFormModalProps) {
  const isEdit = Boolean(editing);
  const [name, setName] = useState('');
  const [username, setUsername] = useState('');
  const [authType, setAuthType] = useState<'key' | 'password'>('key');
  const [secret, setSecret] = useState('');
  const [passphrase, setPassphrase] = useState('');
  const [clearPassphrase, setClearPassphrase] = useState(false);
  const [scope, setScope] = useState<'global' | 'group'>('global');
  const [groupName, setGroupName] = useState('');
  const [formError, setFormError] = useState<string | null>(null);
  const dialogRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!open) return;
    if (editing) {
      setName(editing.name);
      setUsername(editing.username);
      setAuthType(editing.auth_type);
      setScope(editing.scope);
      setGroupName(editing.group_name ?? '');
    } else {
      setName('');
      setUsername('');
      setAuthType('key');
      setScope('global');
      setGroupName('');
    }
    setSecret('');
    setPassphrase('');
    setClearPassphrase(false);
    setFormError(null);
  }, [open, editing]);

  const mutation = useMutation({
    mutationFn: () => {
      if (editing) {
        const body: Record<string, unknown> = {
          name: name.trim(),
          username: username.trim(),
          auth_type: authType,
          scope,
          group_name: scope === 'group' ? groupName.trim() : '',
        };
        if (secret) body.secret = secret;
        if (authType === 'key') {
          if (clearPassphrase) body.clear_passphrase = true;
          else if (passphrase) body.passphrase = passphrase;
        }
        return apiFetch<SSHCredentialItem>(`/api/v1/ssh-credentials/${editing.id}`, {
          method: 'PATCH',
          json: body,
        });
      }

      return apiFetch<SSHCredentialItem>('/api/v1/ssh-credentials', {
        method: 'POST',
        json: {
          name: name.trim(),
          username: username.trim(),
          auth_type: authType,
          secret,
          passphrase: authType === 'key' ? passphrase : '',
          scope,
          group_name: scope === 'group' ? groupName.trim() : '',
        },
      });
    },
    onSuccess: () => onSaved(),
    onError: (err) => setFormError(errorMessage(err, '保存 SSH 凭据失败')),
  });

  useDialogFocus(open, dialogRef, {
    onEscape: () => {
      if (!mutation.isPending) {
        onClose();
      }
    },
  });

  if (!open) return null;

  const authTypeChanged = isEdit && authType !== editing?.auth_type;
  const requireSecret = !isEdit || authTypeChanged;

  const isPending = mutation.isPending;

  const handleKeyFileUpload = async (e: ChangeEvent<HTMLInputElement>) => {
    if (isPending) return;
    const file = e.target.files?.[0];
    if (!file) return;
    if (file.size > 1024 * 1024) {
      setFormError('私钥文件大小不能超过 1 MB');
      e.target.value = '';
      return;
    }
    try {
      const text = await file.text();
      setSecret(text);
      setFormError(null);
    } catch {
      setFormError('读取私钥文件失败，请重试或直接粘贴私钥内容');
    } finally {
      e.target.value = '';
    }
  };

  const handleSubmit = (e: FormEvent) => {
    e.preventDefault();
    if (isPending) return;
    setFormError(null);
    if (!name.trim() || !username.trim()) {
      setFormError('凭据名称和登录用户名不能为空');
      return;
    }
    if (requireSecret && !secret) {
      setFormError(
        authTypeChanged
          ? authType === 'key'
            ? '切换认证类型为 SSH 私钥时必须提供新私钥内容'
            : '切换认证类型为登录密码时必须提供新登录密码'
          : authType === 'key'
            ? '请粘贴或上传 SSH 私钥'
            : '请输入登录密码',
      );
      return;
    }
    if (scope === 'group' && !groupName.trim()) {
      setFormError('分组范围必须指定分组名称');
      return;
    }
    mutation.mutate();
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-[var(--color-ink)]/35 px-4 py-6 overflow-hidden overscroll-contain"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget && !mutation.isPending) onClose();
      }}
    >
      <div
        ref={dialogRef}
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-label={isEdit ? '编辑 SSH 凭据' : '添加 SSH 凭据'}
        className="cloudex-overlay-enter w-full max-w-[540px] max-h-[90vh] max-h-[90dvh] flex flex-col rounded-[16px] bg-[var(--color-surface)] border border-[var(--color-border)] shadow-[var(--shadow-lg)] overflow-hidden"
      >
        <div className="px-6 py-4 border-b border-[var(--color-border)] flex items-center justify-between gap-3 shrink-0">
          <h2 className="text-[15px] font-semibold text-[var(--color-ink)]">
            {isEdit ? `编辑 SSH 凭据 · ${editing?.name}` : '添加 SSH 凭据'}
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
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>凭据名称</span>
              <Input
                type="text"
                size="sm"
                aria-label="凭据名称"
                disabled={isPending}
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="ops-ed25519-prod"
                className="font-mono font-normal"
              />
            </label>

            <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>登录用户名</span>
              <Input
                type="text"
                size="sm"
                aria-label="登录用户名"
                disabled={isPending}
                value={username}
                onChange={(e) => setUsername(e.target.value)}
                placeholder="ubuntu / root"
                className="font-mono font-normal"
              />
            </label>

            <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>认证类型</span>
              <Select
                ariaLabel="认证类型"
                size="sm"
                disabled={isPending}
                value={authType}
                onChange={(val) => setAuthType(val as 'key' | 'password')}
                options={[
                  { value: 'key', label: 'SSH 私钥' },
                  { value: 'password', label: '登录密码' },
                ]}
                className="w-full font-normal"
              />
            </label>

            <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>可见范围</span>
              <Select
                ariaLabel="可见范围"
                size="sm"
                disabled={isPending}
                value={scope}
                onChange={(val) => setScope(val as 'global' | 'group')}
                options={[
                  { value: 'global', label: '全局可用' },
                  { value: 'group', label: '指定分组' },
                ]}
                className="w-full font-normal"
              />
            </label>
          </div>

          {scope === 'group' && (
            <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>授权分组名称</span>
              <Input
                type="text"
                size="sm"
                aria-label="授权分组名称"
                list="vault-group-suggestions"
                disabled={isPending}
                value={groupName}
                onChange={(e) => setGroupName(e.target.value)}
                placeholder="prod"
                className="font-mono font-normal"
              />
              <datalist id="vault-group-suggestions">
                {knownGroups.map((g) => (
                  <option key={g} value={g} />
                ))}
              </datalist>
            </label>
          )}

          {authType === 'key' ? (
            <>
              <div className="flex flex-col gap-1.5">
                <div className="flex items-center justify-between">
                  <span className="text-[12px] font-medium text-[var(--color-ink)]">
                    {requireSecret
                      ? authTypeChanged
                        ? 'SSH 私钥 (PEM，切换类型必填)'
                        : 'SSH 私钥 (PEM)'
                      : '新私钥（留空保留原值）'}
                  </span>
                  <label
                    className={[
                      'inline-flex items-center gap-1.5 text-[12px] text-[var(--color-ink-secondary)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)]',
                      isPending ? 'opacity-50 pointer-events-none' : '',
                    ]
                      .filter(Boolean)
                      .join(' ')}
                  >
                    <Upload size={14} strokeWidth={1.5} aria-hidden="true" />
                    <span>读取密钥文件</span>
                    <input
                      type="file"
                      disabled={isPending}
                      onChange={(e) => void handleKeyFileUpload(e)}
                      className="sr-only"
                    />
                  </label>
                </div>
                <textarea
                  rows={4}
                  aria-label="SSH 私钥内容"
                  disabled={isPending}
                  value={secret}
                  onChange={(e) => setSecret(e.target.value)}
                  placeholder={
                    requireSecret
                      ? '-----BEGIN OPENSSH PRIVATE KEY-----'
                      : '留空保留现有加密私钥'
                  }
                  className="p-3 rounded-[8px] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-xs)] font-mono text-[12px] text-[var(--color-ink)] placeholder:text-[var(--color-ink-muted)] transition-colors duration-150 ease-[var(--ease-out)] hover:border-[var(--color-border-strong)] focus:border-[var(--color-ink)] resize-y disabled:bg-[var(--color-surface-subtle)] disabled:text-[var(--color-ink-muted)] disabled:opacity-65"
                />
              </div>

              <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
                <span>私钥口令（可选）</span>
                <Input
                  type="password"
                  size="sm"
                  aria-label="私钥口令"
                  autoComplete="new-password"
                  value={passphrase}
                  disabled={clearPassphrase || isPending}
                  onChange={(e) => setPassphrase(e.target.value)}
                  placeholder={isEdit && !authTypeChanged ? '留空保持原口令' : '无口令可留空'}
                  className="font-mono font-normal"
                />
              </label>

              {isEdit && !authTypeChanged && editing?.has_passphrase && (
                <label className="inline-flex items-center gap-2 text-[12px] text-[var(--color-ink)] cursor-pointer">
                  <input
                    type="checkbox"
                    checked={clearPassphrase}
                    disabled={isPending}
                    onChange={(e) => setClearPassphrase(e.target.checked)}
                    className="h-4 w-4 rounded-[4px] accent-[var(--color-ink)]"
                  />
                  <span>清除已保存的私钥口令</span>
                </label>
              )}
            </>
          ) : (
            <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>
                {requireSecret
                  ? authTypeChanged
                    ? '新登录密码（切换类型必填）'
                    : '登录密码'
                  : '新密码（留空保留原值）'}
              </span>
              <Input
                type="password"
                size="sm"
                aria-label="凭据密码"
                autoComplete="new-password"
                disabled={isPending}
                value={secret}
                onChange={(e) => setSecret(e.target.value)}
                placeholder={requireSecret ? '输入 SSH 登录密码' : '留空保留现有加密密码'}
                className="font-mono font-normal"
              />
            </label>
          )}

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
              保存密钥
            </Button>
          </div>
        </form>
      </div>
    </div>
  );
}

interface BastionFormModalProps {
  open: boolean;
  editing: BastionItem | null;
  credentials: SSHCredentialItem[];
  knownGroups: string[];
  onClose: () => void;
  onSaved: () => void;
}

function BastionFormModal({
  open,
  editing,
  credentials,
  knownGroups,
  onClose,
  onSaved,
}: BastionFormModalProps) {
  const isEdit = Boolean(editing);
  const [name, setName] = useState('');
  const [host, setHost] = useState('');
  const [portText, setPortText] = useState('22');
  const [username, setUsername] = useState('');
  const [credentialId, setCredentialId] = useState('');
  const [scope, setScope] = useState<'global' | 'group'>('global');
  const [groupName, setGroupName] = useState('');
  const [fingerprint, setFingerprint] = useState('');
  const [formError, setFormError] = useState<string | null>(null);
  const dialogRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!open) return;
    if (editing) {
      setName(editing.name);
      setHost(editing.host);
      setPortText(String(editing.port || 22));
      setUsername(editing.username);
      setCredentialId(editing.ssh_credential_id ?? '');
      setScope(editing.scope);
      setGroupName(editing.group_name ?? '');
      setFingerprint(editing.host_key_fingerprint ?? '');
    } else {
      setName('');
      setHost('');
      setPortText('22');
      setUsername('');
      setCredentialId('');
      setScope('global');
      setGroupName('');
      setFingerprint('');
    }
    setFormError(null);
  }, [open, editing]);

  const mutation = useMutation({
    mutationFn: () => {
      const port = Number.parseInt(portText, 10) || 22;
      const body = {
        name: name.trim(),
        host: host.trim(),
        port,
        username: username.trim(),
        ssh_credential_id: credentialId ? credentialId : null,
        scope,
        group_name: scope === 'group' ? groupName.trim() : '',
        host_key_fingerprint: fingerprint.trim(),
      };
      if (editing) {
        return apiFetch<BastionItem>(`/api/v1/bastions/${editing.id}`, {
          method: 'PATCH',
          json: body,
        });
      }
      return apiFetch<BastionItem>('/api/v1/bastions', {
        method: 'POST',
        json: body,
      });
    },
    onSuccess: () => onSaved(),
    onError: (err) => setFormError(errorMessage(err, '保存跳板机失败')),
  });

  useDialogFocus(open, dialogRef, {
    onEscape: () => {
      if (!mutation.isPending) {
        onClose();
      }
    },
  });

  if (!open) return null;

  const isPending = mutation.isPending;

  const handleSubmit = (e: FormEvent) => {
    e.preventDefault();
    if (isPending) return;
    setFormError(null);
    if (!name.trim() || !host.trim()) {
      setFormError('跳板机名称和主机地址不能为空');
      return;
    }
    const parsedPort = Number.parseInt(portText, 10);
    if (!Number.isFinite(parsedPort) || parsedPort < 1 || parsedPort > 65535) {
      setFormError('端口必须为 1–65535 之间的整数');
      return;
    }
    if (scope === 'group' && !groupName.trim()) {
      setFormError('分组范围必须指定分组名称');
      return;
    }
    if (fingerprint.trim() && !fingerprint.trim().startsWith('SHA256:')) {
      setFormError('主机指纹须以 SHA256: 开头，或留空待首次连接 TOFU 确认');
      return;
    }
    mutation.mutate();
  };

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
        aria-label={isEdit ? '编辑跳板机' : '添加跳板机'}
        className="cloudex-overlay-enter w-full max-w-[540px] max-h-[90vh] max-h-[90dvh] flex flex-col rounded-[16px] bg-[var(--color-surface)] border border-[var(--color-border)] shadow-[var(--shadow-lg)] overflow-hidden"
      >
        <div className="px-6 py-4 border-b border-[var(--color-border)] flex items-center justify-between gap-3 shrink-0">
          <h2 className="text-[15px] font-semibold text-[var(--color-ink)]">
            {isEdit ? `编辑跳板机 · ${editing?.name}` : '添加跳板机'}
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
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <label className="sm:col-span-3 flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>跳板机名称</span>
              <Input
                type="text"
                size="sm"
                aria-label="跳板机名称"
                disabled={isPending}
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="hk-bastion-01"
                className="font-mono font-normal"
              />
            </label>

            <label className="sm:col-span-2 flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>主机地址（IP 或域名）</span>
              <Input
                type="text"
                size="sm"
                aria-label="主机地址"
                disabled={isPending}
                value={host}
                onChange={(e) => setHost(e.target.value)}
                placeholder="47.242.19.88"
                className="font-mono font-normal"
              />
            </label>

            <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>SSH 端口</span>
              <Input
                type="number"
                size="sm"
                aria-label="跳板机端口"
                disabled={isPending}
                min={1}
                max={65535}
                value={portText}
                onChange={(e) => setPortText(e.target.value)}
                className="font-mono font-normal tabular-nums"
              />
            </label>

            <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>默认用户名</span>
              <Input
                type="text"
                size="sm"
                aria-label="默认用户名"
                disabled={isPending}
                value={username}
                onChange={(e) => setUsername(e.target.value)}
                placeholder="留空沿用凭据"
                className="font-mono font-normal"
              />
            </label>

            <label className="sm:col-span-2 flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>关联 SSH 凭据</span>
              <Select
                ariaLabel="关联 SSH 凭据"
                size="sm"
                disabled={isPending}
                value={credentialId}
                onChange={setCredentialId}
                options={[
                  { value: '', label: '请选择关联凭据' },
                  ...credentials.map((c) => ({
                    value: c.id,
                    label: `${c.name} (${c.username})`,
                  })),
                ]}
                className="w-full font-normal"
              />
            </label>

            <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>可见范围</span>
              <Select
                ariaLabel="跳板机可见范围"
                size="sm"
                disabled={isPending}
                value={scope}
                onChange={(val) => setScope(val as 'global' | 'group')}
                options={[
                  { value: 'global', label: '全局可用' },
                  { value: 'group', label: '指定分组' },
                ]}
                className="w-full font-normal"
              />
            </label>

            {scope === 'group' && (
              <label className="sm:col-span-2 flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
                <span>授权分组名称</span>
                <Input
                  type="text"
                  size="sm"
                  aria-label="跳板机分组名称"
                  list="bastion-group-suggestions"
                  disabled={isPending}
                  value={groupName}
                  onChange={(e) => setGroupName(e.target.value)}
                  placeholder="prod"
                  className="font-mono font-normal"
                />
                <datalist id="bastion-group-suggestions">
                  {knownGroups.map((g) => (
                    <option key={g} value={g} />
                  ))}
                </datalist>
              </label>
            )}

            <label className="sm:col-span-3 flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>主机公钥指纹（SHA256，可选）</span>
              <Input
                type="text"
                size="sm"
                aria-label="主机公钥指纹"
                disabled={isPending}
                value={fingerprint}
                onChange={(e) => setFingerprint(e.target.value)}
                placeholder="SHA256:...（留空待首次确认）"
                className="font-mono font-normal"
              />
            </label>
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
              保存跳板机
            </Button>
          </div>
        </form>
      </div>
    </div>
  );
}

interface AuditLogDetailModalProps {
  log: AuditLogItem | null;
  onClose: () => void;
}

function AuditLogDetailModal({ log, onClose }: AuditLogDetailModalProps) {
  const [copiedKey, setCopiedKey] = useState<'target' | 'error' | 'params' | null>(null);
  const [copyStatus, setCopyStatus] = useState('');
  const dialogRef = useRef<HTMLDivElement>(null);
  const copyTimerRef = useRef<number | null>(null);

  useDialogFocus(Boolean(log), dialogRef, { onEscape: onClose });

  useEffect(() => {
    setCopiedKey(null);
    setCopyStatus('');
    return () => {
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
        copyTimerRef.current = null;
      }
    };
  }, [log]);

  if (!log) return null;

  const st = mapOperationStatus(log.status);
  const actionLabel = formatAuditAction(log.action);
  const targetTypeLabel = formatTargetType(log.target_type);
  const prettyParams = JSON.stringify(log.params_summary ?? {}, null, 2);
  const prettyError = formatErrorDetail(log.error_message);

  const copyText = async (key: 'target' | 'error' | 'params', text: string) => {
    if (copyTimerRef.current !== null) {
      window.clearTimeout(copyTimerRef.current);
      copyTimerRef.current = null;
    }
    try {
      if (!navigator.clipboard?.writeText) {
        throw new Error('Clipboard API unavailable');
      }
      await navigator.clipboard.writeText(text);
      setCopiedKey(key);
      setCopyStatus('已复制到剪贴板');
      copyTimerRef.current = window.setTimeout(() => {
        setCopiedKey((prev) => (prev === key ? null : prev));
        setCopyStatus('');
        copyTimerRef.current = null;
      }, 1800);
    } catch {
      setCopiedKey(null);
      setCopyStatus('复制失败，请手动复制');
      copyTimerRef.current = window.setTimeout(() => {
        setCopyStatus('');
        copyTimerRef.current = null;
      }, 2400);
    }
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-[var(--color-ink)]/35 px-4 py-6 overflow-hidden overscroll-contain"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div
        ref={dialogRef}
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-label="操作日志详情"
        className="cloudex-overlay-enter w-full max-w-[680px] max-h-[90vh] max-h-[90dvh] flex flex-col rounded-[16px] bg-[var(--color-surface)] border border-[var(--color-border)] shadow-[var(--shadow-lg)] overflow-hidden"
      >
        <div className="px-6 py-4 border-b border-[var(--color-border)] flex items-center justify-between gap-3 shrink-0">
          <div className="flex items-center gap-2.5 min-w-0">
            <h2 className="text-[15px] font-semibold text-[var(--color-ink)]">操作日志详情</h2>
            <span
              title={log.action}
              className="inline-flex items-center h-5 px-1.5 rounded-[4px] bg-[var(--color-surface-hover)] border border-[var(--color-border)] text-[11px] font-medium text-[var(--color-ink-secondary)] truncate"
            >
              {actionLabel}
            </span>
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label="关闭日志详情"
            className="w-7 h-7 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] shrink-0"
          >
            <X size={16} strokeWidth={1.5} aria-hidden="true" />
          </button>
        </div>

        <span role="status" aria-live="polite" className="sr-only">
          {copyStatus}
        </span>

        <div className="p-6 overflow-y-auto overscroll-contain flex flex-col gap-4">
          {/* Structured Metadata */}
          <dl className="grid grid-cols-1 sm:grid-cols-2 gap-3 rounded-[10px] border border-[var(--color-border)] bg-[var(--color-ground)] p-4 text-[12px]">
            <div className="flex flex-col gap-0.5">
              <dt className="text-[11px] text-[var(--color-ink-muted)]">时间</dt>
              <dd className="m-0 font-mono tabular-nums text-[var(--color-ink)]">
                {formatDateTime(log.created_at)}
              </dd>
            </div>
            <div className="flex flex-col gap-0.5">
              <dt className="text-[11px] text-[var(--color-ink-muted)]">执行人与角色</dt>
              <dd className="m-0 text-[var(--color-ink)] font-medium">
                {log.username || 'system'}
                {log.role && (
                  <span
                    title={log.role}
                    className="ml-1.5 text-[11px] font-normal text-[var(--color-ink-muted)]"
                  >
                    {formatRoleLabel(log.role)}
                  </span>
                )}
              </dd>
            </div>
            <div className="flex flex-col gap-0.5">
              <dt className="text-[11px] text-[var(--color-ink-muted)]">来源 IP</dt>
              <dd className="m-0 font-mono tabular-nums text-[var(--color-ink)]">
                {log.source_ip || '—'}
              </dd>
            </div>
            <div className="flex flex-col gap-0.5">
              <dt className="text-[11px] text-[var(--color-ink-muted)]">状态与耗时</dt>
              <dd className="m-0 flex items-center gap-2">
                <StatusPill state={st.state} label={st.label} />
                {log.duration_ms > 0 && (
                  <span className="font-mono text-[11px] tabular-nums text-[var(--color-ink-muted)]">
                    {formatDurationMs(log.duration_ms)}
                  </span>
                )}
              </dd>
            </div>
            <div className="flex flex-col gap-0.5">
              <dt className="text-[11px] text-[var(--color-ink-muted)]">操作</dt>
              <dd className="m-0 text-[var(--color-ink)]" title={log.action}>
                {actionLabel !== log.action ? `${actionLabel} (${log.action})` : log.action}
              </dd>
            </div>
            <div className="flex flex-col gap-0.5">
              <dt className="text-[11px] text-[var(--color-ink-muted)]">资源类型</dt>
              <dd className="m-0 text-[var(--color-ink)]" title={log.target_type || undefined}>
                {log.target_type ? targetTypeLabel : '—'}
              </dd>
            </div>
            <div className="sm:col-span-2 flex flex-col gap-1">
              <dt className="text-[11px] text-[var(--color-ink-muted)]">完整资源 ID</dt>
              <dd className="m-0 flex items-center justify-between gap-2 rounded-[8px] border border-[var(--color-border)] bg-[var(--color-surface)] px-2.5 py-1.5">
                <span className="font-mono text-[12px] text-[var(--color-ink)] break-all">
                  {log.target_id || '—'}
                </span>
                {log.target_id && (
                  <button
                    type="button"
                    onClick={() => void copyText('target', log.target_id)}
                    className="inline-flex items-center gap-1 h-6 px-2 rounded-[4px] text-[11px] text-[var(--color-ink-secondary)] hover:bg-[var(--color-surface-subtle)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] shrink-0"
                  >
                    {copiedKey === 'target' ? (
                      <>
                        <Check size={14} strokeWidth={1.5} aria-hidden="true" />
                        <span>已复制</span>
                      </>
                    ) : (
                      <>
                        <Copy size={14} strokeWidth={1.5} aria-hidden="true" />
                        <span>复制</span>
                      </>
                    )}
                  </button>
                )}
              </dd>
            </div>
          </dl>

          {/* Full Error Message */}
          {Boolean(log.error_message) && (
            <div className="flex flex-col gap-2">
              <div className="flex items-center justify-between gap-2">
                <span className="text-[12px] font-semibold text-[var(--color-status-danger)]">
                  错误信息
                </span>
                <Button
                  tone="secondary"
                  size="sm"
                  onClick={() => void copyText('error', log.error_message ?? '')}
                >
                  {copiedKey === 'error' ? (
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
              </div>
              <pre className="m-0 rounded-[8px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] p-3.5 whitespace-pre-wrap break-words font-mono text-[12px] leading-[18px] text-[var(--color-status-danger)] max-h-[260px] overflow-y-auto">
                {prettyError}
              </pre>
            </div>
          )}

          {/* Params Summary JSON */}
          <div className="flex flex-col gap-2">
            <div className="flex items-center justify-between gap-2">
              <span className="text-[12px] font-semibold text-[var(--color-ink)]">
                参数摘要
              </span>
              <Button
                tone="secondary"
                size="sm"
                onClick={() => void copyText('params', prettyParams)}
              >
                {copiedKey === 'params' ? (
                  <>
                    <Check size={14} strokeWidth={1.5} aria-hidden="true" />
                    <span>已复制</span>
                  </>
                ) : (
                  <>
                    <Copy size={14} strokeWidth={1.5} aria-hidden="true" />
                    <span>复制 JSON</span>
                  </>
                )}
              </Button>
            </div>
            <pre className="m-0 rounded-[8px] border border-[var(--color-border)] bg-[var(--color-ground)] p-3.5 whitespace-pre-wrap break-words font-mono text-[12px] leading-[18px] text-[var(--color-ink)] max-h-[240px] overflow-y-auto">
              {prettyParams}
            </pre>
          </div>
        </div>

        <div className="px-6 py-4 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex justify-end shrink-0">
          <Button tone="secondary" size="md" onClick={onClose}>
            关闭
          </Button>
        </div>
      </div>
    </div>
  );
}
