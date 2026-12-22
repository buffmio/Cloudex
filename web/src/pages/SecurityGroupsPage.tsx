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

import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Search, Shield } from 'lucide-react';
import { useEffect, useMemo, useState } from 'react';
import { ProviderMark } from '../components/cloud/ProviderMark';
import { useOperationCenter } from '../components/layout/OperationTrackerBar';
import { PageBody, TopBar } from '../components/layout/TopBar';
import {
  buildResourceQueryString,
  CopyIdButton,
  extractErrorMessage,
  PaginationBar,
  ProviderFilterTabs,
  type AccountOption,
} from '../components/resources/ResourceShared';
import {
  hasPublicOpenRule,
  normalizeDirection,
  type SecurityGroupItem,
  SecurityGroupRuleDrawer,
  type SecurityGroupRuleItem,
} from '../components/resources/SecurityGroupRuleDrawer';
import { Button } from '../components/ui/Button';
import { EmptyState } from '../components/ui/EmptyState';
import { ErrorState } from '../components/ui/ErrorState';
import { Input } from '../components/ui/Input';
import { RefreshButton } from '../components/ui/RefreshButton';
import { Select } from '../components/ui/Select';
import { TableSkeleton } from '../components/ui/Skeleton';
import { StatusPill } from '../components/ui/StatusPill';
import { apiFetch, apiFetchWithMeta } from '../lib/api';
import { useAuth } from '../lib/auth';
import type { CloudProvider } from '../lib/capabilities';
import { formatDateTime, formatResourceId } from '../lib/format';
import { isImeComposing } from '../lib/keyboard';

export type { SecurityGroupItem, SecurityGroupRuleItem };

/**
 * Screen 09: Security Groups Inventory & Right-Side Rule Editor Drawer (Doop n1UdN7THRL).
 */
export function SecurityGroupsPage() {
  const { isLoading: authLoading, hasRole } = useAuth();
  const canWrite = hasRole('admin', 'operator');
  const queryClient = useQueryClient();
  const { notify } = useOperationCenter();

  const [provider, setProvider] = useState<'' | CloudProvider>('');
  const [accountId, setAccountId] = useState('');
  const [qDraft, setQDraft] = useState('');
  const [q, setQ] = useState('');
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(20);
  const [selectedSg, setSelectedSg] = useState<SecurityGroupItem | null>(null);

  useEffect(() => {
    const timer = window.setTimeout(() => {
      const next = qDraft.trim();
      if (next !== q) {
        setQ(next);
        setPage(1);
      }
    }, 250);
    return () => window.clearTimeout(timer);
  }, [qDraft, q]);

  const queryString = useMemo(
    () =>
      buildResourceQueryString({
        provider,
        account_id: accountId,
        q,
        page,
        page_size: pageSize,
      }),
    [provider, accountId, q, page, pageSize],
  );

  const sgsQuery = useQuery({
    queryKey: ['security-groups', 'list', queryString],
    queryFn: () =>
      apiFetchWithMeta<SecurityGroupItem[]>(`/api/v1/security-groups?${queryString}`),
    enabled: !authLoading,
  });

  const accountsQuery = useQuery({
    queryKey: ['accounts', 'options'],
    queryFn: () => apiFetch<AccountOption[]>('/api/v1/accounts'),
    enabled: !authLoading,
  });

  const sgs = sgsQuery.data?.data ?? [];
  const meta = sgsQuery.data?.meta;
  const total = meta?.total ?? sgs.length;
  const totalPages = meta?.total_pages ?? (total > 0 ? Math.ceil(total / pageSize) : 0);
  const accounts = accountsQuery.data ?? [];
  const hasFilters = Boolean(provider || accountId || q || qDraft);

  const resetFilters = () => {
    setProvider('');
    setAccountId('');
    setQDraft('');
    setQ('');
    setPage(1);
  };

  return (
    <>
      <TopBar
        title="安全组"
        subtitle={`共 ${total} 个安全组`}
        actions={
          <RefreshButton
            isFetching={sgsQuery.isFetching}
            onRefresh={() => sgsQuery.refetch()}
          />
        }
      />

      <PageBody>
        <section
          aria-busy={authLoading || sgsQuery.isLoading || undefined}
          className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0"
        >
          <div className="px-4 py-3 border-b border-[var(--color-border)] flex flex-wrap items-center justify-between gap-3">
            <ProviderFilterTabs
              value={provider}
              onChange={(next) => {
                setProvider(next);
                setPage(1);
              }}
            />

            <div className="flex flex-wrap items-center gap-2">
              <Select
                ariaLabel="按云账号筛选"
                size="sm"
                value={accountId}
                onChange={(val) => {
                  setAccountId(val);
                  setPage(1);
                }}
                options={[
                  { value: '', label: '账号：全部' },
                  ...accounts.map((acc) => ({ value: acc.id, label: acc.name })),
                ]}
                className="min-w-[132px] max-w-[220px]"
              />

              <Input
                id="security-groups-search"
                name="security_groups_search"
                size="sm"
                leadingIcon={<Search size={14} strokeWidth={1.5} aria-hidden="true" />}
                wrapperClassName="w-[220px]"
                type="search"
                value={qDraft}
                onChange={(e) => setQDraft(e.target.value)}
                onKeyDown={(e) => {
                  if (isImeComposing(e)) return;
                  if (e.key === 'Enter') {
                    e.preventDefault();
                    setQ(qDraft.trim());
                    setPage(1);
                  }
                }}
                placeholder="搜索名称、ID 或描述"
                aria-label="搜索名称、ID 或描述"
              />

              {hasFilters && (
                <Button tone="ghost" size="sm" onClick={resetFilters}>
                  重置筛选
                </Button>
              )}
            </div>
          </div>

          {authLoading || sgsQuery.isLoading ? (
            <TableSkeleton rows={5} columns={6} />
          ) : sgsQuery.isError ? (
            <ErrorState
              variant="block"
              message={`加载安全组失败：${extractErrorMessage(sgsQuery.error, '请稍后重试')}`}
              onRetry={() => void sgsQuery.refetch()}
            />
          ) : sgs.length === 0 ? (
            <EmptyState
              icon={Shield}
              title={hasFilters ? '无匹配安全组' : '暂无安全组'}
              description={
                hasFilters
                  ? '没有符合当前筛选条件的安全组，可调整搜索词或重置筛选'
                  : '暂无已同步的安全组，请先在云账号页面执行同步'
              }
              action={
                hasFilters ? (
                  <Button tone="secondary" size="sm" onClick={resetFilters}>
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
              aria-label="安全组列表"
            >
              <table className="w-full border-collapse">
                <thead>
                  <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)] text-left text-[12px] font-medium text-[var(--color-ink-muted)]">
                    <th scope="col" className="py-2.5 px-3 whitespace-nowrap">安全组名称 / ID</th>
                    <th scope="col" className="py-2.5 px-3 whitespace-nowrap">云账号</th>
                    <th scope="col" className="py-2.5 px-3 whitespace-nowrap">规则数</th>
                    <th scope="col" className="py-2.5 px-3 whitespace-nowrap">描述</th>
                    <th scope="col" className="py-2.5 px-3 whitespace-nowrap">同步时间</th>
                    <th scope="col" className="py-2.5 px-3 text-right whitespace-nowrap">操作</th>
                  </tr>
                </thead>
                <tbody>
                  {sgs.map((sg) => {
                    const rules = sg.rules ?? [];
                    const inboundCount = rules.filter(
                      (r) => normalizeDirection(r.direction) === 'ingress',
                    ).length;
                    const outboundCount = rules.filter(
                      (r) => normalizeDirection(r.direction) === 'egress',
                    ).length;
                    const openPublic = hasPublicOpenRule(
                      rules.filter((r) => normalizeDirection(r.direction) === 'ingress'),
                    );
                    const accountLabel = sg.account_name || sg.account_id;
                    const regionVpcText = sg.vpc_external_id
                      ? `${sg.region_id} · ${formatResourceId(sg.vpc_external_id)}`
                      : sg.region_id;
                    const regionVpcTitle = sg.vpc_external_id
                      ? `${sg.region_id} · ${sg.vpc_external_id}`
                      : sg.region_id;
                    const selected = selectedSg?.id === sg.id;

                    return (
                      <tr
                        key={sg.id}
                        onClick={() => setSelectedSg(sg)}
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
                            selected ? 'shadow-[inset_3px_0_0_var(--color-accent)]' : '',
                          ].join(' ')}
                        >
                          <div className="max-w-[188px] xl:max-w-[232px]">
                            <div className="flex items-center gap-1.5 font-mono text-[13px] font-medium text-[var(--color-ink)]">
                              <button
                                type="button"
                                aria-haspopup="dialog"
                                aria-expanded={selected}
                                onClick={(e) => {
                                  e.stopPropagation();
                                  setSelectedSg(sg);
                                }}
                                className="text-left bg-transparent border-0 p-0 text-inherit font-inherit cursor-pointer rounded-[4px] hover:underline focus-visible:outline-2 focus-visible:outline-[var(--color-accent)] focus-visible:outline-offset-2 truncate min-w-0"
                                title={sg.name || sg.external_id}
                              >
                                {sg.name || formatResourceId(sg.external_id)}
                              </button>
                              <CopyIdButton value={sg.external_id} label="安全组 ID" />
                            </div>
                            <div
                              title={sg.external_id}
                              className="mt-0.5 font-mono text-[12px] tabular-nums text-[var(--color-ink-muted)] truncate"
                            >
                              {formatResourceId(sg.external_id)}
                            </div>
                          </div>
                        </td>

                        <td className="py-3 px-3 whitespace-nowrap align-middle">
                          <ProviderMark
                            provider={sg.provider}
                            label={accountLabel}
                            subtitle={regionVpcText}
                            subtitleTitle={regionVpcTitle}
                            subtitleClassName="font-mono"
                            className="max-w-[176px] xl:max-w-[220px]"
                          />
                        </td>

                        <td className="py-3 px-3 whitespace-nowrap align-middle">
                          <div className="font-mono text-[12px] tabular-nums text-[var(--color-ink)]">
                            入站 {inboundCount} · 出站 {outboundCount}
                          </div>
                          {openPublic && (
                            <div className="mt-1">
                              <StatusPill state="warning" label="含公网放通" />
                            </div>
                          )}
                        </td>

                        <td
                          title={sg.description || undefined}
                          className="py-3 px-3 text-[12px] text-[var(--color-ink-secondary)] max-w-[200px] xl:max-w-[260px] whitespace-normal break-words align-middle"
                        >
                          <div className="line-clamp-2">{sg.description || '—'}</div>
                        </td>

                        <td className="py-3 px-3 whitespace-nowrap align-middle font-mono text-[12px] tabular-nums text-[var(--color-ink-muted)]">
                          {formatDateTime(sg.synced_at)}
                        </td>

                        <td
                          className="py-3 px-3 text-right whitespace-nowrap align-middle"
                          onClick={(e) => e.stopPropagation()}
                        >
                          <Button
                            tone="secondary"
                            size="xs"
                            aria-haspopup="dialog"
                            aria-expanded={selected}
                            onClick={() => setSelectedSg(sg)}
                          >
                            {canWrite ? '编辑规则' : '查看规则'}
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
            total={total}
            unitLabel="个安全组"
            page={page}
            pageSize={pageSize}
            totalPages={totalPages}
            onPageChange={setPage}
            onPageSizeChange={(nextSize) => {
              setPageSize(nextSize);
              setPage(1);
            }}
          />
        </section>
      </PageBody>

      <SecurityGroupRuleDrawer
        sg={selectedSg}
        canWrite={canWrite}
        onClose={() => setSelectedSg(null)}
        onSaved={(updated) => {
          const name = updated.name || formatResourceId(updated.external_id);
          setSelectedSg(updated);
          notify({
            tone: 'success',
            title: '安全组规则已保存',
            message: `${name} · 共 ${updated.rules.length} 条`,
          });
          void queryClient.invalidateQueries({ queryKey: ['security-groups'] });
          void queryClient.invalidateQueries({ queryKey: ['security-group', updated.id] });
          void queryClient.invalidateQueries({ queryKey: ['vm'] });
        }}
      />
    </>
  );
}
