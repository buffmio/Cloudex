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
import { HardDrive, Plus, Search } from 'lucide-react';
import { useEffect, useMemo, useRef, useState, type FormEvent } from 'react';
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
import { formatRegionZone, formatResourceId, formatResourceLabelWithId } from '../lib/format';
import { isImeComposing } from '../lib/keyboard';

export interface DiskItem {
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
  disk_type: string;
  size_gb: number;
  is_system: boolean;
  attach_status: string;
  vm_external_id: string;
  vm_id?: string | null;
  vm_name?: string;
  delete_with_instance: boolean;
  iops: number;
  throughput_mbps: number;
  tags: Record<string, string>;
  synced_at?: string | null;
}

function defaultDiskTypeForProvider(provider?: CloudProvider): string {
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

function diskTypeOptionsForProvider(provider?: CloudProvider): Array<{ value: string; label: string }> {
  switch (provider) {
    case 'azure':
      return [
        { value: 'StandardSSD_LRS', label: 'StandardSSD_LRS' },
        { value: 'Premium_LRS', label: 'Premium_LRS' },
        { value: 'Standard_LRS', label: 'Standard_LRS' },
        { value: 'UltraSSD_LRS', label: 'UltraSSD_LRS' },
      ];
    case 'google':
      return [
        { value: 'pd-balanced', label: 'pd-balanced' },
        { value: 'pd-ssd', label: 'pd-ssd' },
        { value: 'pd-standard', label: 'pd-standard' },
        { value: 'hyperdisk-balanced', label: 'hyperdisk-balanced' },
      ];
    case 'aws':
    default:
      return [
        { value: 'gp3', label: 'gp3' },
        { value: 'gp2', label: 'gp2' },
        { value: 'io2', label: 'io2' },
        { value: 'io1', label: 'io1' },
        { value: 'st1', label: 'st1' },
        { value: 'sc1', label: 'sc1' },
      ];
  }
}

function diskStatusDisplay(disk: DiskItem): { state: StatusState; label: string } {
  const st = disk.status.trim().toLowerCase();
  if (st === 'error' || st === 'failed') {
    return { state: 'danger', label: '异常' };
  }
  if (!disk.vm_external_id) {
    return { state: 'warning', label: '未挂载' };
  }
  if (st === 'creating' || st === 'attaching' || st === 'detaching') {
    return { state: 'warning', label: '变更中' };
  }
  return { state: 'running', label: '已挂载' };
}

/**
 * Screen 08: Cloud Disks Inventory, Orphan-Disk Filtering, Create/Attach/Detach/Resize/Delete (Doop SoA5a18rIt).
 */
export function DisksPage() {
  const { isLoading: authLoading, hasRole } = useAuth();
  const canWrite = hasRole('admin', 'operator');
  const queryClient = useQueryClient();
  const { notify } = useOperationCenter();

  const [provider, setProvider] = useState<'' | CloudProvider>('');
  const [accountId, setAccountId] = useState('');
  const [orphanOnly, setOrphanOnly] = useState(false);
  const [qDraft, setQDraft] = useState('');
  const [q, setQ] = useState('');
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(20);

  // Modals
  const [createOpen, setCreateOpen] = useState(false);
  const [attachDisk, setAttachDisk] = useState<DiskItem | null>(null);
  const [resizeDisk, setResizeDisk] = useState<DiskItem | null>(null);
  const [deleteDisk, setDeleteDisk] = useState<DiskItem | null>(null);
  const [detachingIds, setDetachingIds] = useState<Set<string>>(() => new Set());
  const detachingIdsRef = useRef<Set<string>>(new Set());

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
        orphan_only: orphanOnly ? 'true' : undefined,
        q,
        page,
        page_size: pageSize,
      }),
    [provider, accountId, orphanOnly, q, page, pageSize],
  );

  const disksQuery = useQuery({
    queryKey: ['disks', 'list', queryString],
    queryFn: () => apiFetchWithMeta<DiskItem[]>(`/api/v1/disks?${queryString}`),
    enabled: !authLoading,
  });

  const accountsQuery = useQuery({
    queryKey: ['accounts', 'options'],
    queryFn: () => apiFetch<AccountOption[]>('/api/v1/accounts'),
    enabled: !authLoading,
  });

  const disks = disksQuery.data?.data ?? [];
  const meta = disksQuery.data?.meta;
  const total = meta?.total ?? disks.length;
  const totalPages = meta?.total_pages ?? (total > 0 ? Math.ceil(total / pageSize) : 0);
  const accounts = accountsQuery.data ?? [];

  const detachMutation = useMutation({
    mutationFn: (disk: DiskItem) =>
      apiFetch<DiskItem>(`/api/v1/disks/${disk.id}/detach`, {
        method: 'POST',
        json: {},
      }),
    onSuccess: (updated) => {
      notify({
        tone: 'success',
        title: '云盘已卸载',
        message: updated.name || formatResourceId(updated.external_id),
      });
      void queryClient.invalidateQueries({ queryKey: ['disks'] });
      void queryClient.invalidateQueries({ queryKey: ['vms'] });
      void queryClient.invalidateQueries({ queryKey: ['vm'] });
      void queryClient.invalidateQueries({ queryKey: ['dashboard'] });
    },
    onError: (err) => {
      notify({
        tone: 'danger',
        title: '卸载云盘失败',
        message: extractErrorMessage(err, '请稍后重试'),
      });
    },
    onSettled: (_data, _err, disk) => {
      detachingIdsRef.current.delete(disk.id);
      setDetachingIds((prev) => {
        if (!prev.has(disk.id)) return prev;
        const next = new Set(prev);
        next.delete(disk.id);
        return next;
      });
    },
  });

  const triggerDetach = (disk: DiskItem) => {
    if (detachingIdsRef.current.has(disk.id)) return;
    detachingIdsRef.current.add(disk.id);
    setDetachingIds((prev) => {
      const next = new Set(prev);
      next.add(disk.id);
      return next;
    });
    detachMutation.mutate(disk);
  };

  const deleteMutation = useMutation({
    mutationFn: (diskId: string) =>
      apiFetch<{ deleted: boolean; id: string }>(`/api/v1/disks/${diskId}`, {
        method: 'DELETE',
      }),
    onSuccess: () => {
      const targetName = deleteDisk?.name || formatResourceId(deleteDisk?.external_id) || '';
      notify({
        tone: 'success',
        title: '云盘已删除',
        message: targetName || undefined,
      });
      setDeleteDisk(null);
      void queryClient.invalidateQueries({ queryKey: ['disks'] });
      void queryClient.invalidateQueries({ queryKey: ['vm'] });
      void queryClient.invalidateQueries({ queryKey: ['dashboard'] });
    },
    onError: () => {},
  });

  const hasFilters = Boolean(provider || accountId || orphanOnly || q || qDraft);

  const resetFilters = () => {
    setProvider('');
    setAccountId('');
    setOrphanOnly(false);
    setQDraft('');
    setQ('');
    setPage(1);
  };

  return (
    <>
      <TopBar
        title="云盘"
        subtitle={`共 ${total} 块云盘`}
        actions={
          <>
            <RefreshButton
              isFetching={disksQuery.isFetching}
              onRefresh={() => disksQuery.refetch()}
            />
            {canWrite && (
              <Button tone="primary" size="md" onClick={() => setCreateOpen(true)}>
                <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
                <span>新建云盘</span>
              </Button>
            )}
          </>
        }
      />

      <PageBody>
        <section
          aria-busy={authLoading || disksQuery.isLoading || undefined}
          className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0"
        >
          <div className="px-4 py-3 border-b border-[var(--color-border)] flex flex-wrap items-center justify-between gap-3">
            <div className="flex flex-wrap items-center gap-2.5">
              <ProviderFilterTabs
                value={provider}
                onChange={(next) => {
                  setProvider(next);
                  setPage(1);
                }}
              />

              <label className="inline-flex items-center gap-2 h-8 px-3 rounded-[8px] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-xs)] text-[12px] font-medium text-[var(--color-ink)] hover:border-[var(--color-border-strong)] transition-colors duration-150 ease-[var(--ease-out)] cursor-pointer select-none">
                <input
                  id="disks-orphan-only"
                  name="orphan_only"
                  type="checkbox"
                  checked={orphanOnly}
                  onChange={(e) => {
                    setOrphanOnly(e.target.checked);
                    setPage(1);
                  }}
                  className="h-4 w-4 rounded-[4px] border-[var(--color-border-strong)] accent-[var(--color-ink)] cursor-pointer"
                />
                <span>仅看未挂载</span>
              </label>
            </div>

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
                id="disks-search"
                name="disks_search"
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
                placeholder="搜索名称、ID 或主机"
                aria-label="搜索名称、ID 或主机"
              />

              {hasFilters && (
                <Button tone="ghost" size="sm" onClick={resetFilters}>
                  重置筛选
                </Button>
              )}
            </div>
          </div>

          {authLoading || disksQuery.isLoading ? (
            <TableSkeleton rows={5} columns={canWrite ? 6 : 5} />
          ) : disksQuery.isError ? (
            <ErrorState
              variant="block"
              message={`加载云盘失败：${extractErrorMessage(disksQuery.error, '请稍后重试')}`}
              onRetry={() => void disksQuery.refetch()}
            />
          ) : disks.length === 0 ? (
            <EmptyState
              icon={HardDrive}
              title={
                hasFilters
                  ? orphanOnly && !provider && !accountId && !q && !qDraft
                    ? '暂无未挂载云盘'
                    : '无匹配云盘'
                  : '暂无云盘'
              }
              description={
                hasFilters
                  ? '没有符合当前筛选条件的云盘，可调整条件或重置筛选'
                  : canWrite
                    ? '同步云账号已有卷或点击新建云盘'
                    : '暂无纳管云盘，请联系管理员同步云账号'
              }
              action={
                hasFilters ? (
                  <Button tone="secondary" size="sm" onClick={resetFilters}>
                    重置筛选
                  </Button>
                ) : canWrite ? (
                  <Button tone="primary" size="sm" onClick={() => setCreateOpen(true)}>
                    <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
                    <span>新建云盘</span>
                  </Button>
                ) : undefined
              }
            />
          ) : (
            <div
              className="overflow-x-auto"
              tabIndex={0}
              role="region"
              aria-label="云盘列表"
            >
              <table className="w-full border-collapse">
                <thead>
                  <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)] text-left text-[12px] font-medium text-[var(--color-ink-muted)]">
                    <th scope="col" className="py-2.5 px-3 whitespace-nowrap">云盘名称 / ID</th>
                    <th scope="col" className="py-2.5 px-3 whitespace-nowrap">云账号</th>
                    <th scope="col" className="py-2.5 px-3 whitespace-nowrap">状态</th>
                    <th scope="col" className="py-2.5 px-3 whitespace-nowrap">容量 / 规格</th>
                    <th scope="col" className="py-2.5 px-3 whitespace-nowrap">挂载主机</th>
                    {canWrite && (
                      <th scope="col" className="py-2.5 px-3 text-right whitespace-nowrap">操作</th>
                    )}
                  </tr>
                </thead>
                <tbody>
                  {disks.map((disk) => {
                    const statusInfo = diskStatusDisplay(disk);
                    const isUnattached = !disk.vm_external_id;
                    const canAttach = canWrite && isUnattached && !disk.is_system;
                    const canDetach = canWrite && !isUnattached && !disk.is_system;
                    const canDelete = canWrite && isUnattached && !disk.is_system;
                    const isDetaching = detachingIds.has(disk.id);
                    const accountLabel = disk.account_name || disk.account_id;
                    const regionZoneLabel = formatRegionZone(disk.region_id, disk.zone_id);

                    return (
                      <tr
                        key={disk.id}
                        className="bg-[var(--color-surface)] border-b last:border-b-0 border-[var(--color-border)] hover:bg-[var(--color-surface-subtle)] transition-colors duration-150 ease-[var(--ease-out)]"
                      >
                        <td className="py-3 px-3 whitespace-nowrap align-middle">
                          <div className="max-w-[196px] xl:max-w-[240px]">
                            <div className="flex items-center gap-1.5 font-mono text-[13px] font-medium text-[var(--color-ink)]">
                              <span className="truncate" title={disk.name || disk.external_id}>
                                {disk.name || formatResourceId(disk.external_id)}
                              </span>
                              <CopyIdButton value={disk.external_id} label="云盘 ID" />
                            </div>
                            <div
                              title={disk.external_id}
                              className="mt-0.5 font-mono text-[12px] tabular-nums text-[var(--color-ink-muted)] truncate"
                            >
                              {formatResourceId(disk.external_id)}
                            </div>
                          </div>
                        </td>

                        <td className="py-3 px-3 whitespace-nowrap align-middle">
                          <ProviderMark
                            provider={disk.provider}
                            label={accountLabel}
                            subtitle={regionZoneLabel}
                            subtitleClassName="font-mono"
                            className="max-w-[176px] xl:max-w-[220px]"
                          />
                        </td>

                        <td className="py-3 px-3 whitespace-nowrap align-middle">
                          <StatusPill state={statusInfo.state} label={statusInfo.label} />
                        </td>

                        <td className="py-3 px-3 whitespace-nowrap align-middle">
                          <div className="flex items-center gap-1.5">
                            <span className="font-mono text-[12px] font-medium tabular-nums text-[var(--color-ink)]">
                              {disk.size_gb} GiB
                            </span>
                            <span className="inline-flex items-center h-5 px-1.5 rounded-[4px] bg-[var(--color-surface-hover)] border border-[var(--color-border)] text-[11px] text-[var(--color-ink-secondary)]">
                              {disk.is_system ? '系统盘' : '数据盘'}
                            </span>
                          </div>
                          <div
                            title={disk.disk_type || undefined}
                            className="mt-0.5 max-w-[160px] truncate font-mono text-[12px] text-[var(--color-ink-muted)]"
                          >
                            {disk.disk_type || '—'}
                          </div>
                        </td>

                        <td className="py-3 px-3 whitespace-nowrap align-middle">
                          <div className="max-w-[160px] xl:max-w-[200px]">
                            {disk.vm_id ? (
                              <Link
                                to={`/instances/${encodeURIComponent(disk.vm_id)}`}
                                title={disk.vm_name || disk.vm_external_id}
                                className="font-mono text-[12px] font-medium text-[var(--color-ink)] hover:underline underline-offset-2 no-underline block truncate"
                              >
                                {disk.vm_name || formatResourceId(disk.vm_external_id)}
                              </Link>
                            ) : disk.vm_external_id ? (
                              <span
                                title={disk.vm_external_id}
                                className="font-mono text-[12px] text-[var(--color-ink)] block truncate"
                              >
                                {formatResourceId(disk.vm_external_id)}
                              </span>
                            ) : (
                              <span className="text-[12px] text-[var(--color-ink-muted)]">—</span>
                            )}
                            <div className="mt-0.5 text-[12px] text-[var(--color-ink-muted)] truncate">
                              {disk.delete_with_instance ? '随实例释放' : '保留云盘'}
                            </div>
                          </div>
                        </td>

                        {canWrite && (
                          <td className="py-3 px-3 text-right whitespace-nowrap align-middle">
                            <div className="inline-flex items-center justify-end gap-1">
                              {canAttach && (
                                <Button
                                  tone="secondary"
                                  size="xs"
                                  disabled={isDetaching}
                                  onClick={() => setAttachDisk(disk)}
                                >
                                  挂载
                                </Button>
                              )}
                              <Button
                                tone="secondary"
                                size="xs"
                                disabled={isDetaching}
                                onClick={() => setResizeDisk(disk)}
                              >
                                扩容
                              </Button>
                              {canDetach && (
                                <Button
                                  tone="ghost"
                                  size="xs"
                                  loading={isDetaching}
                                  disabled={isDetaching}
                                  onClick={() => triggerDetach(disk)}
                                >
                                  卸载
                                </Button>
                              )}
                              {canDelete && (
                                <Button
                                  tone="danger"
                                  size="xs"
                                  disabled={isDetaching}
                                  onClick={() => {
                                    deleteMutation.reset();
                                    setDeleteDisk(disk);
                                  }}
                                >
                                  删除
                                </Button>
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
            total={total}
            unitLabel="块云盘"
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

      <CreateDiskModal
        open={createOpen}
        accounts={accounts}
        onClose={() => setCreateOpen(false)}
        onCreated={(disk) => {
          const name = disk.name || formatResourceId(disk.external_id);
          setCreateOpen(false);
          notify({
            tone: 'success',
            title: '云盘已创建',
            message: `${name} · ${disk.size_gb} GiB`,
          });
          void queryClient.invalidateQueries({ queryKey: ['disks'] });
          void queryClient.invalidateQueries({ queryKey: ['vm'] });
          void queryClient.invalidateQueries({ queryKey: ['dashboard'] });
        }}
      />

      <AttachDiskModal
        disk={attachDisk}
        onClose={() => setAttachDisk(null)}
        onAttached={(disk) => {
          const name = disk.name || formatResourceId(disk.external_id);
          const vmName = disk.vm_name || formatResourceId(disk.vm_external_id);
          setAttachDisk(null);
          notify({
            tone: 'success',
            title: '云盘已挂载',
            message: `${name} → ${vmName}`,
          });
          void queryClient.invalidateQueries({ queryKey: ['disks'] });
          void queryClient.invalidateQueries({ queryKey: ['vms'] });
          void queryClient.invalidateQueries({ queryKey: ['vm'] });
          void queryClient.invalidateQueries({ queryKey: ['dashboard'] });
        }}
      />

      <ResizeDiskModal
        disk={resizeDisk}
        onClose={() => setResizeDisk(null)}
        onResized={(disk) => {
          const name = disk.name || formatResourceId(disk.external_id);
          setResizeDisk(null);
          notify({
            tone: 'success',
            title: '云盘已扩容',
            message: `${name} → ${disk.size_gb} GiB`,
          });
          void queryClient.invalidateQueries({ queryKey: ['disks'] });
          void queryClient.invalidateQueries({ queryKey: ['vms'] });
          void queryClient.invalidateQueries({ queryKey: ['vm'] });
          void queryClient.invalidateQueries({ queryKey: ['dashboard'] });
        }}
      />

      <ConfirmActionModal
        open={Boolean(deleteDisk)}
        title="删除云盘"
        description={
          deleteDisk
            ? `确认永久删除「${deleteDisk.name || formatResourceId(deleteDisk.external_id)}」(${deleteDisk.size_gb} GiB)？删除后不可恢复`
            : ''
        }
        confirmLabel="确认删除"
        isPending={deleteMutation.isPending}
        errorMessage={
          deleteMutation.isError
            ? extractErrorMessage(deleteMutation.error, '删除云盘失败')
            : null
        }
        onClose={() => {
          deleteMutation.reset();
          setDeleteDisk(null);
        }}
        onConfirm={() => {
          if (deleteMutation.isPending || !deleteDisk) return;
          deleteMutation.mutate(deleteDisk.id);
        }}
      />
    </>
  );
}

function CreateDiskModal({
  open,
  accounts,
  onClose,
  onCreated,
}: {
  open: boolean;
  accounts: AccountOption[];
  onClose: () => void;
  onCreated: (disk: DiskItem) => void;
}) {
  const [accountId, setAccountId] = useState('');
  const [regionId, setRegionId] = useState('');
  const [zoneId, setZoneId] = useState('');
  const [name, setName] = useState('');
  const [diskType, setDiskType] = useState('gp3');
  const [sizeGb, setSizeGb] = useState('100');
  const [description, setDescription] = useState('');
  const [validationError, setValidationError] = useState<string | null>(null);

  const selectedAccount = useMemo(
    () => accounts.find((a) => a.id === accountId) ?? null,
    [accounts, accountId],
  );
  const selectedProvider = selectedAccount?.provider;

  const createMutation = useMutation({
    mutationFn: (payload: Record<string, unknown>) =>
      apiFetch<DiskItem>('/api/v1/disks', { method: 'POST', json: payload }),
    onSuccess: onCreated,
  });
  const resetCreateMutation = createMutation.reset;

  useEffect(() => {
    if (!open) return;
    resetCreateMutation();
    setValidationError(null);
    setName('');
    setZoneId('');
    setDescription('');
    setSizeGb('100');
    const resolvedAccount =
      accounts.find((a) => a.id === accountId) ?? accounts[0] ?? null;
    if (resolvedAccount && resolvedAccount.id !== accountId) {
      setAccountId(resolvedAccount.id);
    }
    setDiskType(defaultDiskTypeForProvider(resolvedAccount?.provider));
  }, [open, resetCreateMutation]);

  useEffect(() => {
    if (!open) return;
    if (accounts.length > 0 && !accounts.some((a) => a.id === accountId)) {
      const first = accounts[0];
      setAccountId(first.id);
      setDiskType(defaultDiskTypeForProvider(first.provider));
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
    if (createMutation.isPending) return;
    setValidationError(null);
    createMutation.reset();

    const parsedSize = Number.parseInt(sizeGb, 10);
    if (!accountId || !regionId.trim() || !name.trim()) {
      setValidationError('请填写云账号、区域与云盘名称');
      return;
    }
    if (!Number.isFinite(parsedSize) || parsedSize <= 0) {
      setValidationError('容量必须为正整数 (GiB)');
      return;
    }

    const payload: Record<string, unknown> = {
      account_id: accountId,
      region_id: regionId.trim(),
      name: name.trim(),
      size_gb: parsedSize,
    };
    if (zoneId.trim()) payload.zone_id = zoneId.trim();
    if (diskType.trim()) payload.disk_type = diskType.trim();
    if (description.trim()) payload.description = description.trim();

    createMutation.mutate(payload);
  };

  return (
    <ModalDialog
      open={open}
      title="新建云盘"
      isPending={createMutation.isPending}
      onClose={onClose}
      footer={
        <>
          <Button tone="secondary" size="md" disabled={createMutation.isPending} onClick={onClose}>
            取消
          </Button>
          <Button
            tone="primary"
            size="md"
            type="submit"
            form="create-disk-form"
            loading={createMutation.isPending}
          >
            确认创建
          </Button>
        </>
      }
    >
      <form id="create-disk-form" onSubmit={handleSubmit} className="flex flex-col gap-3">
        <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
          <span>云账号</span>
          <Select
            ariaLabel="云账号"
            size="sm"
            disabled={createMutation.isPending}
            value={accountId}
            onChange={(val) => {
              const nextAcc = accounts.find((a) => a.id === val);
              setAccountId(val);
              setRegionId('');
              setDiskType(defaultDiskTypeForProvider(nextAcc?.provider));
            }}
            placeholder="暂无可用云账号"
            options={accounts.map((acc) => ({
              value: acc.id,
              label: `${acc.name} (${acc.provider.toUpperCase()})`,
            }))}
            className="w-full font-normal"
          />
        </label>

        <div className="grid grid-cols-2 gap-3">
          <label className="min-w-0 flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
            <span>区域</span>
            {selectableRegions.length > 0 ? (
              <Select
                ariaLabel="区域"
                size="sm"
                mono
                disabled={createMutation.isPending}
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
                disabled={createMutation.isPending}
                value={regionId}
                onChange={(e) => setRegionId(e.target.value)}
                placeholder="ap-southeast-1"
                className="font-mono font-normal"
              />
            )}
          </label>

          <label className="min-w-0 flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
            <span>可用区（可选）</span>
            <Input
              size="sm"
              type="text"
              aria-label="可用区"
              disabled={createMutation.isPending}
              value={zoneId}
              onChange={(e) => setZoneId(e.target.value)}
              placeholder="ap-southeast-1a"
              className="font-mono font-normal"
            />
          </label>
        </div>

        <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
          <span>云盘名称</span>
          <Input
            size="sm"
            type="text"
            aria-label="云盘名称"
            disabled={createMutation.isPending}
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder="data-volume-01"
            className="font-mono font-normal"
          />
        </label>

        <div className="grid grid-cols-2 gap-3">
          <label className="min-w-0 flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
            <span>云盘类型</span>
            <Select
              ariaLabel="云盘类型"
              size="sm"
              mono
              disabled={createMutation.isPending}
              value={diskType}
              onChange={setDiskType}
              options={diskTypeOptionsForProvider(selectedProvider)}
              className="w-full font-normal"
            />
          </label>

          <label className="min-w-0 flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
            <span>容量 (GiB)</span>
            <Input
              size="sm"
              type="number"
              min={1}
              aria-label="容量 (GiB)"
              disabled={createMutation.isPending}
              value={sizeGb}
              onChange={(e) => setSizeGb(e.target.value)}
              className="font-mono tabular-nums font-normal"
            />
          </label>
        </div>

        <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
          <span>描述（可选）</span>
          <Input
            size="sm"
            type="text"
            aria-label="描述"
            disabled={createMutation.isPending}
            value={description}
            onChange={(e) => setDescription(e.target.value)}
            className="font-normal"
          />
        </label>

        {(validationError || createMutation.isError) && (
          <div
            role="alert"
            className="rounded-[6px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-3 py-2 text-[12px] text-[var(--color-status-danger)]"
          >
            {validationError ?? extractErrorMessage(createMutation.error, '新建云盘失败')}
          </div>
        )}
      </form>
    </ModalDialog>
  );
}

function AttachDiskModal({
  disk,
  onClose,
  onAttached,
}: {
  disk: DiskItem | null;
  onClose: () => void;
  onAttached: (disk: DiskItem) => void;
}) {
  const [selectedVmId, setSelectedVmId] = useState('');
  const [manualVmExtId, setManualVmExtId] = useState('');

  const vmsQuery = useQuery({
    queryKey: ['vms', 'attach-candidates', disk?.account_id, disk?.region_id],
    queryFn: () =>
      apiFetch<VmOption[]>(
        `/api/v1/vms?account_id=${encodeURIComponent(disk!.account_id)}&region_id=${encodeURIComponent(disk!.region_id)}&page=1&page_size=100`,
      ),
    enabled: Boolean(disk),
  });

  const candidateVms = useMemo(() => vmsQuery.data ?? [], [vmsQuery.data]);

  const attachMutation = useMutation({
    mutationFn: ({
      diskId,
      payload,
    }: {
      diskId: string;
      payload: { vm_id?: string; vm_external_id?: string };
    }) =>
      apiFetch<DiskItem>(`/api/v1/disks/${diskId}/attach`, {
        method: 'POST',
        json: payload,
      }),
    onSuccess: onAttached,
  });
  const resetAttachMutation = attachMutation.reset;

  const activeDiskId = disk?.id ?? '';

  useEffect(() => {
    resetAttachMutation();
    if (!activeDiskId) {
      setSelectedVmId('');
      setManualVmExtId('');
    }
  }, [activeDiskId, resetAttachMutation]);

  useEffect(() => {
    if (!disk) return;
    if (candidateVms.length > 0 && !candidateVms.some((vm) => vm.id === selectedVmId)) {
      setSelectedVmId(candidateVms[0].id);
    }
  }, [disk, candidateVms, selectedVmId]);

  const handleSubmit = (e: FormEvent) => {
    e.preventDefault();
    if (attachMutation.isPending || !disk) return;
    if (selectedVmId) {
      attachMutation.mutate({ diskId: disk.id, payload: { vm_id: selectedVmId } });
    } else if (manualVmExtId.trim()) {
      attachMutation.mutate({
        diskId: disk.id,
        payload: { vm_external_id: manualVmExtId.trim() },
      });
    }
  };

  return (
    <ModalDialog
      open={Boolean(disk)}
      title={disk ? `挂载云盘 · ${disk.name || formatResourceId(disk.external_id)}` : '挂载云盘'}
      isPending={attachMutation.isPending}
      onClose={onClose}
      footer={
        <>
          <Button tone="secondary" size="md" disabled={attachMutation.isPending} onClick={onClose}>
            取消
          </Button>
          <Button
            tone="primary"
            size="md"
            type="submit"
            form="attach-disk-form"
            disabled={!selectedVmId && !manualVmExtId.trim()}
            loading={attachMutation.isPending}
          >
            确认挂载
          </Button>
        </>
      }
    >
      {disk && (
        <form id="attach-disk-form" onSubmit={handleSubmit} className="flex flex-col gap-3">
          <div
            title={disk.external_id}
            className="rounded-[6px] border border-[var(--color-border)] bg-[var(--color-ground)] px-3 py-2 text-[12px] text-[var(--color-ink-secondary)] font-mono truncate"
          >
            {formatResourceId(disk.external_id)} · {disk.size_gb} GiB · {disk.region_id}
          </div>

          {candidateVms.length > 0 ? (
            <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
              <span>目标云主机</span>
              <Select
                ariaLabel="目标云主机"
                size="sm"
                disabled={attachMutation.isPending}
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
                disabled={attachMutation.isPending}
                value={manualVmExtId}
                onChange={(e) => setManualVmExtId(e.target.value)}
                placeholder="i-0a94c81e2f7d410b9"
                className="font-mono font-normal"
              />
            </label>
          )}

          {attachMutation.isError && (
            <div
              role="alert"
              className="rounded-[6px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-3 py-2 text-[12px] text-[var(--color-status-danger)]"
            >
              {extractErrorMessage(attachMutation.error, '挂载云盘失败')}
            </div>
          )}
        </form>
      )}
    </ModalDialog>
  );
}

function ResizeDiskModal({
  disk,
  onClose,
  onResized,
}: {
  disk: DiskItem | null;
  onClose: () => void;
  onResized: (disk: DiskItem) => void;
}) {
  const [sizeText, setSizeText] = useState('');
  const [validationError, setValidationError] = useState<string | null>(null);

  const resizeMutation = useMutation({
    mutationFn: ({ diskId, sizeGb }: { diskId: string; sizeGb: number }) =>
      apiFetch<DiskItem>(`/api/v1/disks/${diskId}/resize`, {
        method: 'POST',
        json: { size_gb: sizeGb },
      }),
    onSuccess: onResized,
  });
  const resetResizeMutation = resizeMutation.reset;

  useEffect(() => {
    resetResizeMutation();
    if (disk) {
      setSizeText(String(disk.size_gb + 20));
      setValidationError(null);
    }
  }, [disk, resetResizeMutation]);

  const handleSubmit = (e: FormEvent) => {
    e.preventDefault();
    if (resizeMutation.isPending || !disk) return;
    setValidationError(null);
    const target = Number.parseInt(sizeText, 10);
    if (!Number.isFinite(target) || target <= disk.size_gb) {
      setValidationError(`目标容量必须大于当前容量 (${disk.size_gb} GiB)`);
      return;
    }
    resizeMutation.mutate({ diskId: disk.id, sizeGb: target });
  };

  return (
    <ModalDialog
      open={Boolean(disk)}
      title={disk ? `云盘扩容 · ${disk.name || formatResourceId(disk.external_id)}` : '云盘扩容'}
      isPending={resizeMutation.isPending}
      onClose={onClose}
      footer={
        <>
          <Button tone="secondary" size="md" disabled={resizeMutation.isPending} onClick={onClose}>
            取消
          </Button>
          <Button
            tone="primary"
            size="md"
            type="submit"
            form="resize-disk-form"
            loading={resizeMutation.isPending}
          >
            确认扩容
          </Button>
        </>
      }
    >
      {disk && (
        <form id="resize-disk-form" onSubmit={handleSubmit} className="flex flex-col gap-3">
          <div className="text-[12px] text-[var(--color-ink-secondary)]">
            当前容量：<span className="font-mono font-medium tabular-nums">{disk.size_gb} GiB</span>
          </div>

          <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
            <span>目标容量 (GiB)</span>
            <Input
              size="sm"
              type="number"
              min={disk.size_gb + 1}
              aria-label="目标容量 (GiB)"
              disabled={resizeMutation.isPending}
              value={sizeText}
              onChange={(e) => setSizeText(e.target.value)}
              className="font-mono tabular-nums font-normal"
            />
          </label>

          {(validationError || resizeMutation.isError) && (
            <div
              role="alert"
              className="rounded-[6px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-3 py-2 text-[12px] text-[var(--color-status-danger)]"
            >
              {validationError ?? extractErrorMessage(resizeMutation.error, '云盘扩容失败')}
            </div>
          )}
        </form>
      )}
    </ModalDialog>
  );
}
