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
import { ChevronDown, ChevronRight, Globe, Network, Plus, Search } from 'lucide-react';
import { Fragment, useEffect, useId, useMemo, useRef, useState, type FormEvent } from 'react';
import { Link } from 'react-router-dom';
import { ProviderMark } from '../components/cloud/ProviderMark';
import { useOperationCenter } from '../components/layout/OperationTrackerBar';
import { PageBody, TopBar } from '../components/layout/TopBar';
import {
  buildResourceQueryString,
  ConfirmActionModal,
  CopyIdButton,
  extractErrorMessage,
  ModalDialog,
  PaginationBar,
  ProviderFilterTabs,
  type AccountOption,
  type AccountRegionOption,
  type VmOption,
} from '../components/resources/ResourceShared';
import { Button } from '../components/ui/Button';
import { EmptyState } from '../components/ui/EmptyState';
import { ErrorState } from '../components/ui/ErrorState';
import { Input } from '../components/ui/Input';
import { RefreshButton } from '../components/ui/RefreshButton';
import { Select } from '../components/ui/Select';
import { TableSkeleton } from '../components/ui/Skeleton';
import { StatusPill, type StatusState } from '../components/ui/StatusPill';
import { apiFetch, apiFetchWithMeta } from '../lib/api';
import { useAuth } from '../lib/auth';
import type { CloudProvider } from '../lib/capabilities';
import {
  formatResourceId,
  formatResourceLabelWithId,
  formatResourceNameAndId,
} from '../lib/format';
import { handleTabListKeyDown, isImeComposing } from '../lib/keyboard';

export interface EipItem {
  id: string;
  account_id: string;
  account_name?: string;
  group_name?: string;
  provider: CloudProvider;
  region_id: string;
  zone_id: string;
  external_id: string;
  name: string;
  status: string;
  ip_address: string;
  bandwidth_mbps: number;
  billing_type: string;
  bind_status: string;
  vm_external_id: string;
  vm_id?: string | null;
  vm_name?: string;
  tags: Record<string, string>;
  synced_at?: string | null;
}

export interface SubnetItem {
  id: string;
  account_id: string;
  provider: CloudProvider;
  region_id: string;
  zone_id: string;
  external_id: string;
  vpc_external_id: string;
  name: string;
  status: string;
  cidr_block: string;
  available_ip_count: number;
  is_default: boolean;
  vm_count: number;
  tags: Record<string, string>;
  synced_at?: string | null;
}

export interface VpcItem {
  id: string;
  account_id: string;
  account_name?: string;
  group_name?: string;
  provider: CloudProvider;
  region_id: string;
  zone_id: string;
  external_id: string;
  name: string;
  status: string;
  cidr_block: string;
  is_default: boolean;
  vm_count: number;
  subnets: SubnetItem[];
  tags: Record<string, string>;
  synced_at?: string | null;
}

type NetworkTab = 'eips' | 'vpcs';

const NETWORK_TAB_VALUES: readonly NetworkTab[] = ['eips', 'vpcs'];

function isEipBound(eip: EipItem): boolean {
  return Boolean(eip.vm_external_id) || eip.bind_status.trim().toLowerCase() === 'bound';
}

function eipStatusDisplay(eip: EipItem): { state: StatusState; label: string } {
  const st = eip.status.trim().toLowerCase();
  if (st === 'error' || st === 'failed') {
    return { state: 'danger', label: '异常' };
  }
  return isEipBound(eip)
    ? { state: 'running', label: '已绑定' }
    : { state: 'warning', label: '未绑定' };
}

function vpcStatusDisplay(status: string): { state: StatusState; label: string } {
  const st = status.trim().toLowerCase();
  if (st === 'error' || st === 'failed') return { state: 'danger', label: '异常' };
  if (st === 'pending' || st === 'creating') return { state: 'warning', label: '变更中' };
  return { state: 'running', label: '可用' };
}

function billingTypeLabel(raw: string): string {
  const val = raw.trim().toLowerCase();
  if (val === 'postpaid') return '按量计费';
  if (val === 'prepaid') return '包年包月';
  return raw || '—';
}

/**
 * Screen 10: Elastic IPs (allocate/associate/dissociate/release) & Read-Only VPCs/Subnets (Doop QfptC6rJCz).
 */
export function NetworkPage() {
  const { isLoading: authLoading, hasRole } = useAuth();
  const canWrite = hasRole('admin', 'operator');
  const queryClient = useQueryClient();
  const { notify } = useOperationCenter();

  const [activeTab, setActiveTab] = useState<NetworkTab>('eips');
  const tabBaseId = useId();
  const eipsTabId = `${tabBaseId}-tab-eips`;
  const vpcsTabId = `${tabBaseId}-tab-vpcs`;
  const eipsPanelId = `${tabBaseId}-panel-eips`;
  const vpcsPanelId = `${tabBaseId}-panel-vpcs`;

  // EIP Filters & Pagination
  const [bindStatus, setBindStatus] = useState<'' | 'bound' | 'unbound'>('');
  const [eipProvider, setEipProvider] = useState<'' | CloudProvider>('');
  const [eipAccountId, setEipAccountId] = useState('');
  const [eipQDraft, setEipQDraft] = useState('');
  const [eipQ, setEipQ] = useState('');
  const [eipPage, setEipPage] = useState(1);
  const [eipPageSize, setEipPageSize] = useState(20);

  // VPC Filters & Pagination
  const [vpcProvider, setVpcProvider] = useState<'' | CloudProvider>('');
  const [vpcAccountId, setVpcAccountId] = useState('');
  const [vpcQDraft, setVpcQDraft] = useState('');
  const [vpcQ, setVpcQ] = useState('');
  const [vpcPage, setVpcPage] = useState(1);
  const [vpcPageSize, setVpcPageSize] = useState(20);
  const [collapsedVpcIds, setCollapsedVpcIds] = useState<Record<string, boolean>>({});

  // Modals
  const [allocateOpen, setAllocateOpen] = useState(false);
  const [associateEip, setAssociateEip] = useState<EipItem | null>(null);
  const [releaseEip, setReleaseEip] = useState<EipItem | null>(null);
  const [dissociatingIds, setDissociatingIds] = useState<Set<string>>(() => new Set());
  const dissociatingIdsRef = useRef<Set<string>>(new Set());

  useEffect(() => {
    const timer = window.setTimeout(() => {
      const next = eipQDraft.trim();
      if (next !== eipQ) {
        setEipQ(next);
        setEipPage(1);
      }
    }, 250);
    return () => window.clearTimeout(timer);
  }, [eipQDraft, eipQ]);

  useEffect(() => {
    const timer = window.setTimeout(() => {
      const next = vpcQDraft.trim();
      if (next !== vpcQ) {
        setVpcQ(next);
        setVpcPage(1);
      }
    }, 250);
    return () => window.clearTimeout(timer);
  }, [vpcQDraft, vpcQ]);

  const eipQueryString = useMemo(
    () =>
      buildResourceQueryString({
        provider: eipProvider,
        account_id: eipAccountId,
        bind_status: bindStatus,
        q: eipQ,
        page: eipPage,
        page_size: eipPageSize,
      }),
    [eipProvider, eipAccountId, bindStatus, eipQ, eipPage, eipPageSize],
  );

  const vpcQueryString = useMemo(
    () =>
      buildResourceQueryString({
        provider: vpcProvider,
        account_id: vpcAccountId,
        q: vpcQ,
        page: vpcPage,
        page_size: vpcPageSize,
      }),
    [vpcProvider, vpcAccountId, vpcQ, vpcPage, vpcPageSize],
  );

  const eipsQuery = useQuery({
    queryKey: ['eips', 'list', eipQueryString],
    queryFn: () => apiFetchWithMeta<EipItem[]>(`/api/v1/eips?${eipQueryString}`),
    enabled: !authLoading,
  });

  const vpcsQuery = useQuery({
    queryKey: ['vpcs', 'list', vpcQueryString],
    queryFn: () => apiFetchWithMeta<VpcItem[]>(`/api/v1/vpcs?${vpcQueryString}`),
    enabled: !authLoading,
  });

  const accountsQuery = useQuery({
    queryKey: ['accounts', 'options'],
    queryFn: () => apiFetch<AccountOption[]>('/api/v1/accounts'),
    enabled: !authLoading,
  });

  const eips = eipsQuery.data?.data ?? [];
  const eipMeta = eipsQuery.data?.meta;
  const eipTotal = eipMeta?.total ?? eips.length;
  const eipTotalPages =
    eipMeta?.total_pages ?? (eipTotal > 0 ? Math.ceil(eipTotal / eipPageSize) : 0);

  const vpcs = vpcsQuery.data?.data ?? [];
  const vpcMeta = vpcsQuery.data?.meta;
  const vpcTotal = vpcMeta?.total ?? vpcs.length;
  const vpcTotalPages =
    vpcMeta?.total_pages ?? (vpcTotal > 0 ? Math.ceil(vpcTotal / vpcPageSize) : 0);

  const accounts = accountsQuery.data ?? [];

  const dissociateMutation = useMutation({
    mutationFn: (eip: EipItem) =>
      apiFetch<EipItem>(`/api/v1/eips/${eip.id}/dissociate`, {
        method: 'POST',
        json: {},
      }),
    onSuccess: (updated) => {
      notify({
        tone: 'success',
        title: '弹性公网 IP 已解绑',
        message: updated.ip_address,
      });
      void queryClient.invalidateQueries({ queryKey: ['eips'] });
      void queryClient.invalidateQueries({ queryKey: ['vms'] });
      void queryClient.invalidateQueries({ queryKey: ['vm'] });
      void queryClient.invalidateQueries({ queryKey: ['dashboard'] });
    },
    onError: (err) => {
      notify({
        tone: 'danger',
        title: '解绑弹性公网 IP 失败',
        message: extractErrorMessage(err, '请稍后重试'),
      });
    },
    onSettled: (_data, _err, eip) => {
      dissociatingIdsRef.current.delete(eip.id);
      setDissociatingIds((prev) => {
        if (!prev.has(eip.id)) return prev;
        const next = new Set(prev);
        next.delete(eip.id);
        return next;
      });
    },
  });

  const triggerDissociate = (eip: EipItem) => {
    if (dissociatingIdsRef.current.has(eip.id)) return;
    dissociatingIdsRef.current.add(eip.id);
    setDissociatingIds((prev) => {
      const next = new Set(prev);
      next.add(eip.id);
      return next;
    });
    dissociateMutation.mutate(eip);
  };

  const releaseMutation = useMutation({
    mutationFn: (eipId: string) =>
      apiFetch<{ deleted: boolean; id: string }>(`/api/v1/eips/${eipId}`, {
        method: 'DELETE',
      }),
    onSuccess: () => {
      notify({
        tone: 'success',
        title: '弹性公网 IP 已释放',
        message: releaseEip?.ip_address || undefined,
      });
      setReleaseEip(null);
      void queryClient.invalidateQueries({ queryKey: ['eips'] });
      void queryClient.invalidateQueries({ queryKey: ['vm'] });
      void queryClient.invalidateQueries({ queryKey: ['dashboard'] });
    },
    onError: () => {},
  });

  const hasEipFilters = Boolean(bindStatus || eipProvider || eipAccountId || eipQ || eipQDraft);
  const hasVpcFilters = Boolean(vpcProvider || vpcAccountId || vpcQ || vpcQDraft);

  const resetEipFilters = () => {
    setBindStatus('');
    setEipProvider('');
    setEipAccountId('');
    setEipQDraft('');
    setEipQ('');
    setEipPage(1);
  };

  const resetVpcFilters = () => {
    setVpcProvider('');
    setVpcAccountId('');
    setVpcQDraft('');
    setVpcQ('');
    setVpcPage(1);
  };

  return (
    <>
      <TopBar
        title="网络与 IP"
        subtitle={`${eipTotal} 个公网 IP / ${vpcTotal} 个 VPC`}
        actions={
          <>
            <RefreshButton
              isFetching={activeTab === 'eips' ? eipsQuery.isFetching : vpcsQuery.isFetching}
              onRefresh={() => (activeTab === 'eips' ? eipsQuery.refetch() : vpcsQuery.refetch())}
            />
            {activeTab === 'eips' && canWrite && (
              <Button tone="primary" size="md" onClick={() => setAllocateOpen(true)}>
                <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
                <span>申请公网 IP</span>
              </Button>
            )}
          </>
        }
      />

      {/* Full-Bleed Sticky Secondary Tab Bar below TopBar */}
      <div className="sticky top-14 z-10 bg-[var(--color-surface)] border-b border-[var(--color-border)] px-6 xl:px-8 shrink-0">
        <div
          role="tablist"
          aria-label="网络与 IP 视图切换"
          className="w-full max-w-[1440px] mx-auto h-12 flex items-center gap-6"
        >
          <button
            id={eipsTabId}
            type="button"
            role="tab"
            aria-selected={activeTab === 'eips'}
            aria-controls={eipsPanelId}
            tabIndex={activeTab === 'eips' ? 0 : -1}
            onClick={() => setActiveTab('eips')}
            onKeyDown={(e) => handleTabListKeyDown(e, NETWORK_TAB_VALUES, activeTab, setActiveTab)}
            className={[
              'relative h-12 inline-flex items-center gap-1.5 text-[13px] font-medium cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] whitespace-nowrap shrink-0',
              activeTab === 'eips'
                ? 'text-[var(--color-ink)] after:content-[""] after:absolute after:inset-x-0 after:bottom-0 after:border-b-2 after:border-[var(--color-ink)] forced-colors:after:border-[Highlight]'
                : 'text-[var(--color-ink-secondary)] hover:text-[var(--color-ink)]',
            ].join(' ')}
          >
            <span>弹性公网 IP</span>
            <span
              className={[
                'font-mono text-[12px] font-medium tabular-nums leading-4',
                activeTab === 'eips' ? 'text-[var(--color-ink)]' : 'text-[var(--color-ink-muted)]',
              ].join(' ')}
            >
              {eipTotal}
            </span>
          </button>

          <button
            id={vpcsTabId}
            type="button"
            role="tab"
            aria-selected={activeTab === 'vpcs'}
            aria-controls={vpcsPanelId}
            tabIndex={activeTab === 'vpcs' ? 0 : -1}
            onClick={() => setActiveTab('vpcs')}
            onKeyDown={(e) => handleTabListKeyDown(e, NETWORK_TAB_VALUES, activeTab, setActiveTab)}
            className={[
              'relative h-12 inline-flex items-center gap-1.5 text-[13px] font-medium cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] whitespace-nowrap shrink-0',
              activeTab === 'vpcs'
                ? 'text-[var(--color-ink)] after:content-[""] after:absolute after:inset-x-0 after:bottom-0 after:border-b-2 after:border-[var(--color-ink)] forced-colors:after:border-[Highlight]'
                : 'text-[var(--color-ink-secondary)] hover:text-[var(--color-ink)]',
            ].join(' ')}
          >
            <span>VPC</span>
            <span
              className={[
                'font-mono text-[12px] font-medium tabular-nums leading-4',
                activeTab === 'vpcs' ? 'text-[var(--color-ink)]' : 'text-[var(--color-ink-muted)]',
              ].join(' ')}
            >
              {vpcTotal}
            </span>
          </button>
        </div>
      </div>

      <PageBody>
        {activeTab === 'eips' ? (
          <section
            id={eipsPanelId}
            role="tabpanel"
            aria-labelledby={eipsTabId}
            aria-busy={authLoading || eipsQuery.isLoading || undefined}
            className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0"
          >
            <div className="px-4 py-3 border-b border-[var(--color-border)] flex flex-wrap items-center justify-between gap-3">
              <ProviderFilterTabs
                value={eipProvider}
                onChange={(next) => {
                  setEipProvider(next);
                  setEipPage(1);
                }}
              />

              <div className="flex flex-wrap items-center gap-2">
                <Select
                  ariaLabel="按绑定状态筛选"
                  size="sm"
                  value={bindStatus}
                  onChange={(val) => {
                    setBindStatus(val as '' | 'bound' | 'unbound');
                    setEipPage(1);
                  }}
                  options={[
                    { value: '', label: '状态：全部' },
                    { value: 'bound', label: '已绑定' },
                    { value: 'unbound', label: '未绑定' },
                  ]}
                  className="min-w-[120px]"
                />

                <Select
                  ariaLabel="按云账号筛选"
                  size="sm"
                  value={eipAccountId}
                  onChange={(val) => {
                    setEipAccountId(val);
                    setEipPage(1);
                  }}
                  options={[
                    { value: '', label: '账号：全部' },
                    ...accounts.map((acc) => ({ value: acc.id, label: acc.name })),
                  ]}
                  className="min-w-[132px] max-w-[220px]"
                />

                <Input
                  id="network-eip-search"
                  name="eip_search"
                  size="sm"
                  leadingIcon={<Search size={14} strokeWidth={1.5} aria-hidden="true" />}
                  wrapperClassName="w-[220px]"
                  type="search"
                  value={eipQDraft}
                  onChange={(e) => setEipQDraft(e.target.value)}
                  onKeyDown={(e) => {
                    if (isImeComposing(e)) return;
                    if (e.key === 'Enter') {
                      e.preventDefault();
                      setEipQ(eipQDraft.trim());
                      setEipPage(1);
                    }
                  }}
                  placeholder="搜索 IP、名称或主机"
                  aria-label="搜索 IP、名称或主机"
                />

                {hasEipFilters && (
                  <Button tone="ghost" size="sm" onClick={resetEipFilters}>
                    重置筛选
                  </Button>
                )}
              </div>
            </div>

            {authLoading || eipsQuery.isLoading ? (
              <TableSkeleton rows={5} columns={canWrite ? 6 : 5} />
            ) : eipsQuery.isError ? (
              <ErrorState
                variant="block"
                message={`加载弹性公网 IP 失败：${extractErrorMessage(eipsQuery.error, '请稍后重试')}`}
                onRetry={() => void eipsQuery.refetch()}
              />
            ) : eips.length === 0 ? (
              <EmptyState
                icon={Globe}
                title={hasEipFilters ? '无匹配公网 IP' : '暂无公网 IP'}
                description={
                  hasEipFilters
                    ? '没有符合当前筛选条件的公网 IP，可调整条件或重置筛选'
                    : canWrite
                      ? '同步云账号或点击申请公网 IP'
                      : '暂无纳管公网 IP，请联系管理员同步云账号'
                }
                action={
                  hasEipFilters ? (
                    <Button tone="secondary" size="sm" onClick={resetEipFilters}>
                      重置筛选
                    </Button>
                  ) : canWrite ? (
                    <Button tone="primary" size="sm" onClick={() => setAllocateOpen(true)}>
                      <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
                      <span>申请公网 IP</span>
                    </Button>
                  ) : undefined
                }
              />
            ) : (
              <div
                className="overflow-x-auto"
                tabIndex={0}
                role="region"
                aria-label="弹性公网 IP 列表"
              >
                <table className="w-full border-collapse">
                  <thead>
                    <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)] text-left text-[12px] font-medium text-[var(--color-ink-muted)]">
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">公网 IP / ID</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">云账号</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">状态</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">关联主机</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">带宽 / 计费</th>
                      {canWrite && (
                        <th scope="col" className="py-2.5 px-3 text-right whitespace-nowrap">操作</th>
                      )}
                    </tr>
                  </thead>
                  <tbody>
                    {eips.map((eip) => {
                      const st = eipStatusDisplay(eip);
                      const bound = isEipBound(eip);
                      const isDissociating = dissociatingIds.has(eip.id);
                      const accountLabel = eip.account_name || eip.account_id;
                      const eipMetaText = formatResourceNameAndId(eip.name, eip.external_id);
                      const eipMetaTitle = eip.name
                        ? `${eip.name} · ${eip.external_id}`
                        : eip.external_id;

                      return (
                        <tr
                          key={eip.id}
                          className="bg-[var(--color-surface)] border-b last:border-b-0 border-[var(--color-border)] hover:bg-[var(--color-surface-subtle)] transition-colors duration-150 ease-[var(--ease-out)]"
                        >
                          <td className="py-3 px-3 whitespace-nowrap align-middle">
                            <div className="max-w-[184px] xl:max-w-[224px]">
                              <div className="flex items-center gap-1.5 font-mono text-[13px] font-medium tabular-nums text-[var(--color-ink)]">
                                <span className="truncate" title={eip.ip_address}>{eip.ip_address}</span>
                                <CopyIdButton value={eip.ip_address} label="公网 IP" />
                              </div>
                              <div
                                title={eipMetaTitle}
                                className="mt-0.5 font-mono text-[12px] text-[var(--color-ink-muted)] truncate"
                              >
                                {eipMetaText}
                              </div>
                            </div>
                          </td>

                          <td className="py-3 px-3 whitespace-nowrap align-middle">
                            <ProviderMark
                              provider={eip.provider}
                              label={accountLabel}
                              subtitle={eip.region_id}
                              subtitleClassName="font-mono"
                              className="max-w-[176px] xl:max-w-[220px]"
                            />
                          </td>

                          <td className="py-3 px-3 whitespace-nowrap align-middle">
                            <StatusPill state={st.state} label={st.label} />
                          </td>

                          <td className="py-3 px-3 whitespace-nowrap align-middle">
                            <div className="max-w-[160px] xl:max-w-[200px]">
                              {eip.vm_id ? (
                                <Link
                                  to={`/instances/${eip.vm_id}`}
                                  title={eip.vm_name || eip.vm_external_id}
                                  className="font-mono text-[12px] font-medium text-[var(--color-ink)] hover:underline no-underline block truncate"
                                >
                                  {eip.vm_name || formatResourceId(eip.vm_external_id)}
                                </Link>
                              ) : eip.vm_external_id ? (
                                <span
                                  title={eip.vm_external_id}
                                  className="font-mono text-[12px] text-[var(--color-ink)] block truncate"
                                >
                                  {formatResourceId(eip.vm_external_id)}
                                </span>
                              ) : (
                                <span className="text-[12px] text-[var(--color-ink-muted)]">—</span>
                              )}
                            </div>
                          </td>

                          <td className="py-3 px-3 whitespace-nowrap align-middle">
                            <div className="font-mono text-[12px] tabular-nums text-[var(--color-ink)]">
                              {eip.bandwidth_mbps > 0 ? `${eip.bandwidth_mbps} Mbps` : '按机型规格 / 按流量'}
                            </div>
                            {eip.billing_type && (
                              <div className="mt-0.5 text-[12px] text-[var(--color-ink-muted)]">
                                {billingTypeLabel(eip.billing_type)}
                              </div>
                            )}
                          </td>

                          {canWrite && (
                            <td className="py-3 px-3 text-right whitespace-nowrap align-middle">
                              <div className="inline-flex items-center justify-end gap-1">
                                {bound ? (
                                  <Button
                                    tone="secondary"
                                    size="xs"
                                    loading={isDissociating}
                                    disabled={isDissociating}
                                    onClick={() => triggerDissociate(eip)}
                                  >
                                    解绑
                                  </Button>
                                ) : (
                                  <>
                                    <Button
                                      tone="secondary"
                                      size="xs"
                                      disabled={isDissociating}
                                      onClick={() => setAssociateEip(eip)}
                                    >
                                      绑定
                                    </Button>
                                    <Button
                                      tone="danger"
                                      size="xs"
                                      disabled={isDissociating}
                                      onClick={() => {
                                        releaseMutation.reset();
                                        setReleaseEip(eip);
                                      }}
                                    >
                                      释放
                                    </Button>
                                  </>
                                )}
                              </div>
                            </td>
                          )}
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}

            <PaginationBar
              total={eipTotal}
              unitLabel="个公网 IP"
              page={eipPage}
              pageSize={eipPageSize}
              totalPages={eipTotalPages}
              onPageChange={setEipPage}
              onPageSizeChange={(nextSize) => {
                setEipPageSize(nextSize);
                setEipPage(1);
              }}
            />
          </section>
        ) : (
          <section
            id={vpcsPanelId}
            role="tabpanel"
            aria-labelledby={vpcsTabId}
            aria-busy={authLoading || vpcsQuery.isLoading || undefined}
            className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0"
          >
            <div className="px-4 py-3 border-b border-[var(--color-border)] flex flex-wrap items-center justify-between gap-3">
              <ProviderFilterTabs
                value={vpcProvider}
                onChange={(next) => {
                  setVpcProvider(next);
                  setVpcPage(1);
                }}
              />

              <div className="flex flex-wrap items-center gap-2">
                <Select
                  ariaLabel="按云账号筛选 VPC"
                  size="sm"
                  value={vpcAccountId}
                  onChange={(val) => {
                    setVpcAccountId(val);
                    setVpcPage(1);
                  }}
                  options={[
                    { value: '', label: '账号：全部' },
                    ...accounts.map((acc) => ({ value: acc.id, label: acc.name })),
                  ]}
                  className="min-w-[132px] max-w-[220px]"
                />

                <Input
                  id="network-vpc-search"
                  name="vpc_search"
                  size="sm"
                  leadingIcon={<Search size={14} strokeWidth={1.5} aria-hidden="true" />}
                  wrapperClassName="w-[220px]"
                  type="search"
                  value={vpcQDraft}
                  onChange={(e) => setVpcQDraft(e.target.value)}
                  onKeyDown={(e) => {
                    if (isImeComposing(e)) return;
                    if (e.key === 'Enter') {
                      e.preventDefault();
                      setVpcQ(vpcQDraft.trim());
                      setVpcPage(1);
                    }
                  }}
                  placeholder="搜索名称、ID 或 CIDR"
                  aria-label="搜索名称、ID 或 CIDR"
                />

                {hasVpcFilters && (
                  <Button tone="ghost" size="sm" onClick={resetVpcFilters}>
                    重置筛选
                  </Button>
                )}
              </div>
            </div>

            {authLoading || vpcsQuery.isLoading ? (
              <TableSkeleton rows={5} columns={7} />
            ) : vpcsQuery.isError ? (
              <ErrorState
                variant="block"
                message={`加载 VPC 失败：${extractErrorMessage(vpcsQuery.error, '请稍后重试')}`}
                onRetry={() => void vpcsQuery.refetch()}
              />
            ) : vpcs.length === 0 ? (
              <EmptyState
                icon={Network}
                title={hasVpcFilters ? '无匹配 VPC' : '暂无 VPC'}
                description={
                  hasVpcFilters
                    ? '没有符合当前筛选条件的 VPC，可调整条件或重置筛选'
                    : '暂无已同步的专有网络，请先在云账号页面执行同步'
                }
                action={
                  hasVpcFilters ? (
                    <Button tone="secondary" size="sm" onClick={resetVpcFilters}>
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
                aria-label="VPC 列表"
              >
                <table className="w-full border-collapse">
                  <thead>
                    <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)] text-left text-[12px] font-medium text-[var(--color-ink-muted)]">
                      <th scope="col" className="py-2.5 pl-3 pr-1 w-8">
                        <span className="sr-only">展开</span>
                      </th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">VPC 名称 / ID</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">云账号</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">CIDR 网段</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">子网数</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">关联主机</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">状态</th>
                    </tr>
                  </thead>
                  <tbody>
                    {vpcs.map((vpc) => {
                      const subnets = vpc.subnets ?? [];
                      const expanded = !collapsedVpcIds[vpc.id] && subnets.length > 0;
                      const st = vpcStatusDisplay(vpc.status);
                      const accountLabel = vpc.account_name || vpc.account_id;

                      return (
                        <Fragment key={vpc.id}>
                          <tr className="bg-[var(--color-surface)] border-b border-[var(--color-border)] hover:bg-[var(--color-surface-subtle)] transition-colors duration-150 ease-[var(--ease-out)]">
                            <td className="py-3 pl-3 pr-1 w-8 whitespace-nowrap align-middle">
                              {subnets.length > 0 ? (
                                <button
                                  type="button"
                                  aria-expanded={expanded}
                                  aria-label={expanded ? '收起子网' : '展开子网'}
                                  onClick={() =>
                                    setCollapsedVpcIds((prev) => ({
                                      ...prev,
                                      [vpc.id]: !prev[vpc.id],
                                    }))
                                  }
                                  className="w-6 h-6 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-subtle)] hover:text-[var(--color-ink)] cursor-pointer shrink-0 transition-colors duration-150 ease-[var(--ease-out)]"
                                >
                                  {expanded ? (
                                    <ChevronDown size={14} strokeWidth={1.5} aria-hidden="true" />
                                  ) : (
                                    <ChevronRight size={14} strokeWidth={1.5} aria-hidden="true" />
                                  )}
                                </button>
                              ) : (
                                <span className="inline-block w-6" aria-hidden="true" />
                              )}
                            </td>

                            <td className="py-3 px-3 whitespace-nowrap align-middle">
                              <div className="max-w-[196px] xl:max-w-[240px]">
                                <div className="flex items-center gap-1.5 font-mono text-[13px] font-medium text-[var(--color-ink)]">
                                  <span className="truncate" title={vpc.name || vpc.external_id}>
                                    {vpc.name || formatResourceId(vpc.external_id)}
                                  </span>
                                  {vpc.is_default && (
                                    <span className="inline-flex items-center h-5 px-1.5 rounded-[4px] bg-[var(--color-surface-subtle)] border border-[var(--color-border)] font-sans text-[11px] font-normal text-[var(--color-ink-secondary)] shrink-0">
                                      默认
                                    </span>
                                  )}
                                  <CopyIdButton value={vpc.external_id} label="VPC ID" />
                                </div>
                                <div
                                  title={vpc.external_id}
                                  className="mt-0.5 font-mono text-[12px] text-[var(--color-ink-muted)] truncate"
                                >
                                  {formatResourceId(vpc.external_id)}
                                </div>
                              </div>
                            </td>

                            <td className="py-3 px-3 whitespace-nowrap align-middle">
                              <ProviderMark
                                provider={vpc.provider}
                                label={accountLabel}
                                subtitle={vpc.region_id}
                                subtitleClassName="font-mono"
                                className="max-w-[176px] xl:max-w-[220px]"
                              />
                            </td>

                            <td className="py-3 px-3 whitespace-nowrap align-middle font-mono text-[12px] tabular-nums text-[var(--color-ink)]">
                              {vpc.cidr_block || '—'}
                            </td>

                            <td className="py-3 px-3 whitespace-nowrap align-middle font-mono text-[12px] tabular-nums text-[var(--color-ink-secondary)]">
                              {subnets.length} 个
                            </td>

                            <td className="py-3 px-3 whitespace-nowrap align-middle font-mono text-[12px] tabular-nums text-[var(--color-ink)]">
                              {vpc.vm_count} 台
                            </td>

                            <td className="py-3 px-3 whitespace-nowrap align-middle">
                              <StatusPill state={st.state} label={st.label} />
                            </td>
                          </tr>

                          {expanded && (
                            <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)]">
                              <td colSpan={7} className="py-2.5 pl-12 pr-4">
                                <div
                                  className="rounded-[8px] border border-[var(--color-border)] bg-[var(--color-surface)] overflow-x-auto"
                                  tabIndex={0}
                                  role="region"
                                  aria-label={`${vpc.name || formatResourceId(vpc.external_id)} 子网列表`}
                                >
                                  <table className="w-full border-collapse">
                                    <thead>
                                      <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)] text-left text-[11px] font-medium text-[var(--color-ink-muted)]">
                                        <th scope="col" className="py-2 px-3">子网名称 / ID</th>
                                        <th scope="col" className="py-2 px-3">可用区</th>
                                        <th scope="col" className="py-2 px-3">子网 CIDR</th>
                                        <th scope="col" className="py-2 px-3">可用 IP 数</th>
                                        <th scope="col" className="py-2 px-3">关联主机</th>
                                      </tr>
                                    </thead>
                                    <tbody>
                                      {subnets.map((sub) => (
                                        <tr
                                          key={sub.id}
                                          className="bg-[var(--color-surface)] border-b last:border-b-0 border-[var(--color-border)] hover:bg-[var(--color-surface-subtle)] transition-colors text-[12px]"
                                        >
                                          <td className="py-2 px-3 font-mono text-[var(--color-ink)] whitespace-nowrap">
                                            <div
                                              className="font-medium"
                                              title={sub.name || sub.external_id}
                                            >
                                              {sub.name || formatResourceId(sub.external_id)}
                                            </div>
                                            <div
                                              className="mt-0.5 text-[12px] text-[var(--color-ink-muted)]"
                                              title={sub.external_id}
                                            >
                                              {formatResourceId(sub.external_id)}
                                            </div>
                                          </td>
                                          <td className="py-2 px-3 font-mono text-[var(--color-ink-secondary)]">
                                            {sub.zone_id || sub.region_id}
                                          </td>
                                          <td className="py-2 px-3 font-mono tabular-nums text-[var(--color-ink)]">
                                            {sub.cidr_block}
                                          </td>
                                          <td className="py-2 px-3 font-mono tabular-nums text-[var(--color-ink)]">
                                            {sub.available_ip_count}
                                          </td>
                                          <td className="py-2 px-3 font-mono tabular-nums text-[var(--color-ink-secondary)]">
                                            {sub.vm_count} 台
                                          </td>
                                        </tr>
                                      ))}
                                    </tbody>
                                  </table>
                                </div>
                              </td>
                            </tr>
                          )}
                        </Fragment>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}

            <PaginationBar
              total={vpcTotal}
              unitLabel="个 VPC"
              page={vpcPage}
              pageSize={vpcPageSize}
              totalPages={vpcTotalPages}
              onPageChange={setVpcPage}
              onPageSizeChange={(nextSize) => {
                setVpcPageSize(nextSize);
                setVpcPage(1);
              }}
            />
          </section>
        )}
      </PageBody>

      <AllocateEipModal
        open={allocateOpen}
        accounts={accounts}
        onClose={() => setAllocateOpen(false)}
        onAllocated={(eip) => {
          setAllocateOpen(false);
          notify({
            tone: 'success',
            title: '公网 IP 已申请',
            message: eip.ip_address,
          });
          void queryClient.invalidateQueries({ queryKey: ['eips'] });
          void queryClient.invalidateQueries({ queryKey: ['vm'] });
          void queryClient.invalidateQueries({ queryKey: ['dashboard'] });
        }}
      />

      <AssociateEipModal
        eip={associateEip}
        onClose={() => setAssociateEip(null)}
        onAssociated={(eip) => {
          const vmName = eip.vm_name || formatResourceId(eip.vm_external_id);
          setAssociateEip(null);
          notify({
            tone: 'success',
            title: '弹性公网 IP 已绑定',
            message: `${eip.ip_address} → ${vmName}`,
          });
          void queryClient.invalidateQueries({ queryKey: ['eips'] });
          void queryClient.invalidateQueries({ queryKey: ['vms'] });
          void queryClient.invalidateQueries({ queryKey: ['vm'] });
          void queryClient.invalidateQueries({ queryKey: ['dashboard'] });
        }}
      />

      <ConfirmActionModal
        open={Boolean(releaseEip)}
        title="释放弹性公网 IP"
        description={
          releaseEip
            ? `确认释放公网 IP「${releaseEip.ip_address}」(${formatResourceId(releaseEip.external_id)})？释放后不再保留`
            : ''
        }
        confirmLabel="确认释放"
        isPending={releaseMutation.isPending}
        errorMessage={
          releaseMutation.isError
            ? extractErrorMessage(releaseMutation.error, '释放弹性公网 IP 失败')
            : null
        }
        onClose={() => {
          releaseMutation.reset();
          setReleaseEip(null);
        }}
        onConfirm={() => {
          if (releaseMutation.isPending || !releaseEip) return;
          releaseMutation.mutate(releaseEip.id);
        }}
      />
    </>
  );
}

function AllocateEipModal({
  open,
  accounts,
  onClose,
  onAllocated,
}: {
  open: boolean;
  accounts: AccountOption[];
  onClose: () => void;
  onAllocated: (eip: EipItem) => void;
}) {
  const [accountId, setAccountId] = useState('');
  const [regionId, setRegionId] = useState('');
  const [name, setName] = useState('');
  const [chargeType, setChargeType] = useState('postpaid');
  const [validationError, setValidationError] = useState<string | null>(null);

  const allocateMutation = useMutation({
    mutationFn: (payload: Record<string, unknown>) =>
      apiFetch<EipItem>('/api/v1/eips', { method: 'POST', json: payload }),
    onSuccess: onAllocated,
  });
  const resetAllocateMutation = allocateMutation.reset;

  useEffect(() => {
    if (!open) return;
    resetAllocateMutation();
    setValidationError(null);
    setName('');
    setChargeType('postpaid');
  }, [open, resetAllocateMutation]);

  useEffect(() => {
    if (!open) return;
    if (accounts.length > 0 && !accounts.some((a) => a.id === accountId)) {
      setAccountId(accounts[0].id);
    }
  }, [open, accounts, accountId]);

  const regionsQuery = useQuery({
    queryKey: ['accounts', accountId, 'regions'],
    queryFn: () => apiFetch<AccountRegionOption[]>(`/api/v1/accounts/${accountId}/regions`),
    enabled: open && Boolean(accountId),
  });

  const regions = useMemo(() => regionsQuery.data ?? [], [regionsQuery.data]);
  const selectableRegions = useMemo(() => {
    const enabled = regions.filter((r) => r.enabled);
    return enabled.length > 0 ? enabled : regions;
  }, [regions]);

  useEffect(() => {
    if (!open) return;
    if (selectableRegions.length > 0) {
      if (!selectableRegions.some((r) => r.region_id === regionId)) {
        setRegionId(selectableRegions[0].region_id);
      }
    }
  }, [open, selectableRegions, regionId]);

  const handleSubmit = (e: FormEvent) => {
    e.preventDefault();
    if (allocateMutation.isPending) return;
    setValidationError(null);
    allocateMutation.reset();

    if (!accountId || !regionId.trim()) {
      setValidationError('请选择云账号与区域');
      return;
    }

    const payload: Record<string, unknown> = {
      account_id: accountId,
      region_id: regionId.trim(),
    };
    if (name.trim()) payload.name = name.trim();
    if (chargeType.trim()) payload.charge_type = chargeType.trim();

    allocateMutation.mutate(payload);
  };

  return (
    <ModalDialog
      open={open}
      title="申请公网 IP"
      isPending={allocateMutation.isPending}
      onClose={onClose}
      footer={
        <>
          <Button
            tone="secondary"
            size="md"
            disabled={allocateMutation.isPending}
            onClick={onClose}
          >
            取消
          </Button>
          <Button
            tone="primary"
            size="md"
            type="submit"
            form="allocate-eip-form"
            loading={allocateMutation.isPending}
          >
            确认申请
          </Button>
        </>
      }
    >
      <form id="allocate-eip-form" onSubmit={handleSubmit} className="flex flex-col gap-3">
        <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
          <span>云账号</span>
          <Select
            ariaLabel="云账号"
            size="sm"
            disabled={allocateMutation.isPending}
            value={accountId}
            onChange={(val) => {
              setAccountId(val);
              setRegionId('');
            }}
            placeholder="暂无可用云账号"
            options={accounts.map((acc) => ({
              value: acc.id,
              label: `${acc.name} (${acc.provider.toUpperCase()})`,
            }))}
            className="w-full font-normal"
          />
        </label>

        <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
          <span>区域</span>
          {selectableRegions.length > 0 ? (
            <Select
              ariaLabel="区域"
              size="sm"
              mono
              disabled={allocateMutation.isPending}
              value={regionId}
              onChange={setRegionId}
              options={selectableRegions.map((reg) => ({
                value: reg.region_id,
                label: `${reg.region_id}${reg.region_name ? ` (${reg.region_name})` : ''}`,
              }))}
              className="w-full font-normal"
            />
          ) : (
            <Input
              size="sm"
              type="text"
              aria-label="区域"
              disabled={allocateMutation.isPending}
              value={regionId}
              onChange={(e) => setRegionId(e.target.value)}
              placeholder="ap-southeast-1"
              className="font-mono font-normal"
            />
          )}
        </label>

        <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
          <span>名称（可选）</span>
          <Input
            size="sm"
            type="text"
            aria-label="名称"
            disabled={allocateMutation.isPending}
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder="edge-nat-eip"
            className="font-mono font-normal"
          />
        </label>

        <label className="min-w-0 flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
          <span>计费类型</span>
          <Select
            ariaLabel="计费类型"
            size="sm"
            disabled={allocateMutation.isPending}
            value={chargeType}
            onChange={setChargeType}
            options={[
              { value: 'postpaid', label: '按量计费' },
              { value: 'prepaid', label: '包年包月' },
            ]}
            className="w-full font-normal"
          />
        </label>

        {(validationError || allocateMutation.isError) && (
          <div
            role="alert"
            className="rounded-[6px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-3 py-2 text-[12px] text-[var(--color-status-danger)]"
          >
            {validationError ?? extractErrorMessage(allocateMutation.error, '申请公网 IP 失败')}
          </div>
        )}
      </form>
    </ModalDialog>
  );
}

function AssociateEipModal({
  eip,
  onClose,
  onAssociated,
}: {
  eip: EipItem | null;
  onClose: () => void;
  onAssociated: (eip: EipItem) => void;
}) {
  const [selectedVmId, setSelectedVmId] = useState('');
  const [manualVmExtId, setManualVmExtId] = useState('');

  const vmsQuery = useQuery({
    queryKey: ['vms', 'associate-eip-candidates', eip?.account_id, eip?.region_id],
    queryFn: () =>
      apiFetch<VmOption[]>(
        `/api/v1/vms?account_id=${encodeURIComponent(eip!.account_id)}&region_id=${encodeURIComponent(eip!.region_id)}&page=1&page_size=100`,
      ),
    enabled: Boolean(eip),
  });

  const candidateVms = useMemo(() => vmsQuery.data ?? [], [vmsQuery.data]);

  const associateMutation = useMutation({
    mutationFn: ({
      eipId,
      payload,
    }: {
      eipId: string;
      payload: { vm_id?: string; vm_external_id?: string };
    }) =>
      apiFetch<EipItem>(`/api/v1/eips/${eipId}/associate`, {
        method: 'POST',
        json: payload,
      }),
    onSuccess: onAssociated,
  });
  const resetAssociateMutation = associateMutation.reset;

  const activeEipId = eip?.id ?? '';

  useEffect(() => {
    resetAssociateMutation();
    if (!activeEipId) {
      setSelectedVmId('');
      setManualVmExtId('');
    }
  }, [activeEipId, resetAssociateMutation]);

  useEffect(() => {
    if (!eip) return;
    if (candidateVms.length > 0 && !candidateVms.some((vm) => vm.id === selectedVmId)) {
      setSelectedVmId(candidateVms[0].id);
    }
  }, [eip, candidateVms, selectedVmId]);

  const handleSubmit = (e: FormEvent) => {
    e.preventDefault();
    if (associateMutation.isPending || !eip) return;
    if (selectedVmId) {
      associateMutation.mutate({ eipId: eip.id, payload: { vm_id: selectedVmId } });
    } else if (manualVmExtId.trim()) {
      associateMutation.mutate({
        eipId: eip.id,
        payload: { vm_external_id: manualVmExtId.trim() },
      });
    }
  };

  return (
    <ModalDialog
      open={Boolean(eip)}
      title={eip ? `绑定弹性公网 IP · ${eip.ip_address}` : '绑定弹性公网 IP'}
      isPending={associateMutation.isPending}
      onClose={onClose}
      footer={
        <>
          <Button
            tone="secondary"
            size="md"
            disabled={associateMutation.isPending}
            onClick={onClose}
          >
            取消
          </Button>
          <Button
            tone="primary"
            size="md"
            type="submit"
            form="associate-eip-form"
            disabled={!selectedVmId && !manualVmExtId.trim()}
            loading={associateMutation.isPending}
          >
            确认绑定
          </Button>
        </>
      }
    >
      {eip && (
        <form id="associate-eip-form" onSubmit={handleSubmit} className="flex flex-col gap-3">
          <div
            title={eip.external_id}
            className="rounded-[6px] border border-[var(--color-border)] bg-[var(--color-ground)] px-3 py-2 text-[12px] text-[var(--color-ink-secondary)] font-mono truncate"
          >
            {eip.ip_address} · {formatResourceId(eip.external_id)} · {eip.region_id}
          </div>

          {candidateVms.length > 0 ? (
            <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
              <span>目标云主机</span>
              <Select
                ariaLabel="目标云主机"
                size="sm"
                disabled={associateMutation.isPending}
                value={selectedVmId}
                onChange={setSelectedVmId}
                options={candidateVms.map((vm) => ({
                  value: vm.id,
                  label: formatResourceLabelWithId(vm.name, vm.external_id),
                }))}
                className="w-full font-normal"
              />
            </label>
          ) : (
            <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
              <span>目标云主机外部 ID</span>
              <Input
                size="sm"
                type="text"
                aria-label="目标云主机外部 ID"
                disabled={associateMutation.isPending}
                value={manualVmExtId}
                onChange={(e) => setManualVmExtId(e.target.value)}
                placeholder="i-0a94c81e2f7d410b9"
                className="font-mono font-normal"
              />
            </label>
          )}

          {associateMutation.isError && (
            <div
              role="alert"
              className="rounded-[6px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-3 py-2 text-[12px] text-[var(--color-status-danger)]"
            >
              {extractErrorMessage(associateMutation.error, '绑定弹性公网 IP 失败')}
            </div>
          )}
        </form>
      )}
    </ModalDialog>
  );
}
