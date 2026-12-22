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
import { Plus, Search, Server, Tag, X } from 'lucide-react';
import { useCallback, useEffect, useMemo, useState } from 'react';
import { Link, useLocation, useNavigate, useSearchParams } from 'react-router-dom';
import { ProviderMark } from '../components/cloud/ProviderMark';
import {
  seedActiveOperationInCache,
  useOperationCenter,
} from '../components/layout/OperationTrackerBar';
import { PageBody, TopBar } from '../components/layout/TopBar';
import { PaginationBar, ProviderFilterTabs } from '../components/resources/ResourceShared';
import { Button } from '../components/ui/Button';
import { EmptyState } from '../components/ui/EmptyState';
import { ErrorState } from '../components/ui/ErrorState';
import { Input } from '../components/ui/Input';
import { RefreshButton } from '../components/ui/RefreshButton';
import { Select } from '../components/ui/Select';
import { TableSkeleton } from '../components/ui/Skeleton';
import { StatusPill } from '../components/ui/StatusPill';
import { BatchTagModal } from '../components/vm/BatchTagModal';
import { ApiError, apiFetch, apiFetchWithMeta } from '../lib/api';
import { useAuth } from '../lib/auth';
import { useCapabilities, type CloudProvider } from '../lib/capabilities';
import {
  formatDateTime,
  formatMemoryGiB,
  formatOsName,
  formatResourceId,
  formatZoneLabel,
  getVmScopeLockReason,
  isSystemInternalTag,
  mapVmStatus,
} from '../lib/format';
import { isImeComposing } from '../lib/keyboard';

export interface VMItem {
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
  power_state: string;
  instance_type: string;
  vcpu: number;
  memory_mb: number;
  os_type: string;
  os_name: string;
  image_id: string;
  vpc_external_id: string;
  subnet_external_id: string;
  private_ips: string[];
  public_ips: string[];
  eip_external_id?: string;
  security_group_ids: string[];
  billing_type: string;
  tags: Record<string, string>;
  metadata?: Record<string, unknown>;
  launched_at?: string | null;
  synced_at?: string | null;
}

interface AccountOption {
  id: string;
  name: string;
  provider: CloudProvider;
  group_name: string;
}

export interface BatchVMItemResult {
  vm_id: string;
  ok: boolean;
  operation_id?: string;
  error?: string;
}

export interface BatchVMResponse {
  action: string;
  total: number;
  succeeded: number;
  failed: number;
  results: BatchVMItemResult[];
}

type BatchActionType = 'start' | 'stop' | 'reboot' | 'set_tags';
type RowPowerAction = 'start' | 'stop' | 'reboot';

interface InstancesLocationState {
  createdOperation?: {
    operationId: string;
    vmName: string;
    regionId: string;
  };
}

const ROW_LINK_ACTION_CLASS =
  'inline-flex items-center justify-center h-7 px-2.5 text-[12px] font-medium leading-none whitespace-nowrap rounded-[6px] border border-[var(--color-border)] bg-[var(--color-surface)] text-[var(--color-ink)] shadow-[var(--shadow-xs)] hover:bg-[var(--color-surface-subtle)] hover:border-[var(--color-border-strong)] active:scale-[0.98] motion-reduce:active:scale-100 transition-[background-color,border-color,color,transform] duration-150 ease-[var(--ease-out)] no-underline';

const BATCH_ACTION_LABELS: Record<string, string> = {
  start: '开机',
  stop: '关机',
  reboot: '重启',
  set_tags: '设置标签',
};

function parsePositiveInt(raw: string | null, fallback: number): number {
  if (!raw) return fallback;
  const parsed = Number.parseInt(raw, 10);
  return Number.isFinite(parsed) && parsed > 0 ? parsed : fallback;
}

interface VmRowLocks {
  lifecycleLockReason?: string;
  tagsLockReason?: string;
  isFullyBatchLocked: boolean;
}

function getVmRowLocks(
  vmStatus: string,
  activeOp: { action: string } | undefined,
  rowPendingAction: RowPowerAction | null | undefined,
  pendingBatchAction: BatchActionType | undefined,
  isInPendingBatch: boolean,
): VmRowLocks {
  const pendingBatchLabel = pendingBatchAction
    ? (BATCH_ACTION_LABELS[pendingBatchAction] ?? pendingBatchAction)
    : '操作';
  const isPendingBatchLifecycle =
    isInPendingBatch &&
    (pendingBatchAction === 'start' ||
      pendingBatchAction === 'stop' ||
      pendingBatchAction === 'reboot');
  const isPendingBatchTags = isInPendingBatch && pendingBatchAction === 'set_tags';

  const lifecycleLockReason =
    getVmScopeLockReason('lifecycle', vmStatus, activeOp) ??
    (rowPendingAction
      ? `提交${BATCH_ACTION_LABELS[rowPendingAction] ?? rowPendingAction}中`
      : isPendingBatchLifecycle
        ? `提交批量${pendingBatchLabel}中`
        : undefined);

  const tagsLockReason =
    getVmScopeLockReason('tags', vmStatus, activeOp) ??
    (isPendingBatchTags ? `提交批量${pendingBatchLabel}中` : undefined);

  return {
    lifecycleLockReason,
    tagsLockReason,
    isFullyBatchLocked: Boolean(lifecycleLockReason && tagsLockReason),
  };
}

/**
 * Screen 02: Unified Multi-Cloud Instances Inventory & Batch Operations (Doop oGDZEPjPVL).
 */
export function InstancesPage() {
  const { isLoading: authLoading, hasRole } = useAuth();
  const capabilities = useCapabilities();
  const navigate = useNavigate();
  const location = useLocation();
  const queryClient = useQueryClient();
  const [searchParams, setSearchParams] = useSearchParams();

  const canWrite = hasRole('admin', 'operator');
  const { activeOpsByVmId, notify } = useOperationCenter();

  const incomingCreatedOp = (location.state as InstancesLocationState | null)?.createdOperation;
  const creatingOpParam = searchParams.get('creating_op') ?? '';
  useEffect(() => {
    if (!incomingCreatedOp?.operationId && !creatingOpParam) return;
    const opId = incomingCreatedOp?.operationId || creatingOpParam;
    if (opId) {
      seedActiveOperationInCache(queryClient, {
        id: opId,
        action: 'create_vm',
        vm_name: incomingCreatedOp?.vmName,
        region_id: incomingCreatedOp?.regionId,
        status: 'pending',
      });
      void queryClient.invalidateQueries({ queryKey: ['operations', 'global'] });
    }
    if (creatingOpParam) {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          next.delete('creating_op');
          return next;
        },
        { replace: true },
      );
    } else if (incomingCreatedOp?.operationId) {
      navigate(location.pathname + location.search, { replace: true, state: null });
    }
  }, [
    incomingCreatedOp,
    creatingOpParam,
    queryClient,
    location.pathname,
    location.search,
    navigate,
    setSearchParams,
  ]);

  const provider = (searchParams.get('provider') ?? '') as '' | CloudProvider;
  const accountId = searchParams.get('account_id') ?? '';
  const regionId = searchParams.get('region_id') ?? '';
  const status = searchParams.get('status') ?? '';
  const groupName = searchParams.get('group_name') ?? '';
  const tagKey = searchParams.get('tag_key') ?? '';
  const tagValue = searchParams.get('tag_value') ?? '';
  const q = searchParams.get('q') ?? '';
  const page = parsePositiveInt(searchParams.get('page'), 1);
  const pageSize = parsePositiveInt(searchParams.get('page_size'), 20);

  const [selectedIds, setSelectedIds] = useState<Set<string>>(() => new Set());
  const [tagModalOpen, setTagModalOpen] = useState(false);
  const [batchResult, setBatchResult] = useState<BatchVMResponse | null>(null);
  const [pendingRowActions, setPendingRowActions] = useState<Record<string, RowPowerAction>>({});

  const [qDraft, setQDraft] = useState(q);
  const [tagKeyDraft, setTagKeyDraft] = useState(tagKey);
  const [tagValueDraft, setTagValueDraft] = useState(tagValue);

  useEffect(() => {
    setQDraft(q);
  }, [q]);

  useEffect(() => {
    setTagKeyDraft(tagKey);
  }, [tagKey]);

  useEffect(() => {
    setTagValueDraft(tagValue);
  }, [tagValue]);

  const apiQueryString = useMemo(() => {
    const params = new URLSearchParams();
    if (provider) params.set('provider', provider);
    if (accountId) params.set('account_id', accountId);
    if (regionId) params.set('region_id', regionId);
    if (status) params.set('status', status);
    if (groupName) params.set('group_name', groupName);
    if (tagKey) params.set('tag_key', tagKey);
    if (tagValue) params.set('tag_value', tagValue);
    if (q) params.set('q', q);
    params.set('page', String(page));
    params.set('page_size', String(pageSize));
    return params.toString();
  }, [provider, accountId, regionId, status, groupName, tagKey, tagValue, q, page, pageSize]);

  const vmsQuery = useQuery({
    queryKey: ['vms', apiQueryString],
    queryFn: () => apiFetchWithMeta<VMItem[]>(`/api/v1/vms?${apiQueryString}`),
    enabled: !authLoading,
  });

  const accountsQuery = useQuery({
    queryKey: ['accounts', 'options'],
    queryFn: () => apiFetch<AccountOption[]>('/api/v1/accounts'),
    enabled: !authLoading,
  });

  const vms = vmsQuery.data?.data ?? [];
  const meta = vmsQuery.data?.meta;
  const total = meta?.total ?? vms.length;
  const totalPages = meta?.total_pages ?? (total > 0 ? Math.ceil(total / pageSize) : 0);

  const accounts = accountsQuery.data ?? [];
  const groupOptions = useMemo(() => {
    const set = new Set<string>();
    for (const acc of accounts) {
      if (acc.group_name) set.add(acc.group_name);
    }
    for (const vm of vms) {
      if (vm.group_name) set.add(vm.group_name);
    }
    return Array.from(set).sort();
  }, [accounts, vms]);

  const regionOptions = useMemo(() => {
    const set = new Set<string>();
    if (regionId) set.add(regionId);
    for (const vm of vms) {
      if (vm.region_id) set.add(vm.region_id);
    }
    return Array.from(set).sort();
  }, [vms, regionId]);

  const vmLookup = useMemo(() => {
    const map = new Map<string, VMItem>();
    for (const vm of vms) {
      map.set(vm.id, vm);
    }
    return map;
  }, [vms]);

  const updateFilter = useCallback(
    (patch: Record<string, string | null>, resetPage = true) => {
      setSelectedIds(new Set());
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          for (const [k, v] of Object.entries(patch)) {
            if (v === null || v === '') {
              next.delete(k);
            } else {
              next.set(k, v);
            }
          }
          if (resetPage) {
            next.set('page', '1');
          }
          return next;
        },
        { replace: true },
      );
    },
    [setSearchParams],
  );

  const commitTextFilters = useCallback(() => {
    if (qDraft === q && tagKeyDraft === tagKey && tagValueDraft === tagValue) {
      return;
    }
    updateFilter({
      q: qDraft,
      tag_key: tagKeyDraft,
      tag_value: tagValueDraft,
    });
  }, [qDraft, tagKeyDraft, tagValueDraft, q, tagKey, tagValue, updateFilter]);

  useEffect(() => {
    if (qDraft === q && tagKeyDraft === tagKey && tagValueDraft === tagValue) {
      return;
    }
    const timer = window.setTimeout(() => {
      commitTextFilters();
    }, 250);
    return () => window.clearTimeout(timer);
  }, [qDraft, tagKeyDraft, tagValueDraft, q, tagKey, tagValue, commitTextFilters]);

  const hasActiveFilters = Boolean(
    provider ||
      accountId ||
      regionId ||
      status ||
      groupName ||
      tagKey ||
      tagValue ||
      q ||
      tagKeyDraft ||
      tagValueDraft ||
      qDraft,
  );

  const clearAllFilters = () => {
    setQDraft('');
    setTagKeyDraft('');
    setTagValueDraft('');
    const next = new URLSearchParams();
    if (pageSize !== 20) {
      next.set('page_size', String(pageSize));
    }
    setSelectedIds(new Set());
    setSearchParams(next, { replace: true });
  };

  const batchMutation = useMutation({
    mutationFn: async (payload: {
      action: BatchActionType;
      vm_ids: string[];
      tags?: Record<string, string>;
      replace?: boolean;
    }) => {
      const body: Record<string, unknown> = {
        action: payload.action,
        vm_ids: payload.vm_ids,
      };
      if (payload.action === 'stop') {
        body.force = false;
        body.stop_charging = false;
      }
      if (payload.action === 'set_tags') {
        body.tags = payload.tags;
        body.replace = payload.replace ?? false;
      }
      return apiFetch<BatchVMResponse>('/api/v1/vms/batch', {
        method: 'POST',
        json: body,
      });
    },
    onSuccess: (res, variables) => {
      setBatchResult(res.failed > 0 ? res : null);
      setTagModalOpen(false);
      if (
        variables.action === 'start' ||
        variables.action === 'stop' ||
        variables.action === 'reboot'
      ) {
        for (const item of res.results) {
          if (!item.ok || !item.operation_id) continue;
          const targetVm = vmLookup.get(item.vm_id);
          seedActiveOperationInCache(queryClient, {
            id: item.operation_id,
            account_id: targetVm?.account_id,
            region_id: targetVm?.region_id,
            vm_instance_id: item.vm_id,
            vm_name: targetVm?.name,
            vm_external_id: targetVm?.external_id,
            action: `${variables.action}_vm`,
            status: 'running',
          });
        }
      }
      const actionLabel = BATCH_ACTION_LABELS[res.action] ?? res.action;
      if (res.failed === 0) {
        notify({
          tone: 'success',
          title: `批量${actionLabel}已提交`,
          message: `共 ${res.total} 台，全部成功提交`,
        });
      } else if (res.succeeded > 0) {
        notify({
          tone: 'warning',
          title: `批量${actionLabel}部分失败`,
          message: `成功 ${res.succeeded} 台，失败 ${res.failed} 台`,
        });
      } else {
        notify({
          tone: 'danger',
          title: `批量${actionLabel}失败`,
          message: `共 ${res.total} 台，全部提交失败`,
        });
      }
      void queryClient.invalidateQueries({ queryKey: ['operations', 'global'] });
      void queryClient.invalidateQueries({ queryKey: ['vms'] });
      void queryClient.invalidateQueries({ queryKey: ['vm'] });
      void queryClient.invalidateQueries({ queryKey: ['dashboard'] });
    },
    onError: (err, variables) => {
      const msg =
        err instanceof ApiError
          ? err.message
          : err instanceof Error
            ? err.message
            : '批量操作执行失败';
      const actionLabel = BATCH_ACTION_LABELS[variables.action] ?? variables.action;
      notify({
        tone: 'danger',
        title: `批量${actionLabel}失败`,
        message: msg,
      });
      if (err instanceof ApiError && err.code === 'OPERATION_IN_PROGRESS') {
        void queryClient.invalidateQueries({ queryKey: ['operations', 'global'] });
      }
    },
  });

  const rowActionMutation = useMutation({
    onMutate: ({ vm, action }: { vm: VMItem; action: RowPowerAction }) => {
      setPendingRowActions((prev) => ({ ...prev, [vm.id]: action }));
    },
    mutationFn: async ({ vm, action }: { vm: VMItem; action: RowPowerAction }) =>
      apiFetch<{
        operation_id: string;
        status: string;
        action?: string;
        account_id?: string;
        region_id?: string;
        vm_id?: string;
      }>(`/api/v1/vms/${vm.id}/${action}`, {
        method: 'POST',
        json: {},
      }),
    onSuccess: (res, { vm, action }) => {
      const vmLabel = vm.name || formatResourceId(vm.external_id);
      const actionLabel = BATCH_ACTION_LABELS[action] ?? action;
      seedActiveOperationInCache(queryClient, {
        id: res.operation_id,
        account_id: res.account_id || vm.account_id,
        region_id: res.region_id || vm.region_id,
        vm_instance_id: res.vm_id || vm.id,
        vm_name: vm.name,
        vm_external_id: vm.external_id,
        action: res.action || `${action}_vm`,
        status: res.status,
      });
      void queryClient.invalidateQueries({ queryKey: ['operations', 'global'] });
      notify({
        tone: 'info',
        title: `已提交${actionLabel}任务`,
        message: vmLabel,
      });
      void queryClient.invalidateQueries({ queryKey: ['vms'] });
      void queryClient.invalidateQueries({ queryKey: ['vm'] });
      void queryClient.invalidateQueries({ queryKey: ['dashboard'] });
    },
    onError: (err, { vm, action }) => {
      const vmLabel = vm.name || formatResourceId(vm.external_id);
      const actionLabel = BATCH_ACTION_LABELS[action] ?? action;
      const msg = err instanceof ApiError ? err.message : '操作失败';
      notify({
        tone: 'danger',
        title: `${actionLabel}失败`,
        message: `${vmLabel}：${msg}`,
      });
      if (err instanceof ApiError && err.code === 'OPERATION_IN_PROGRESS') {
        void queryClient.invalidateQueries({ queryKey: ['operations', 'global'] });
      }
    },
    onSettled: (_data, _err, { vm }) => {
      setPendingRowActions((prev) => {
        if (!(vm.id in prev)) return prev;
        const next = { ...prev };
        delete next[vm.id];
        return next;
      });
    },
  });

  const selectableVms = useMemo(
    () =>
      vms.filter((vm) => {
        const isInPendingBatch =
          batchMutation.isPending &&
          (Boolean(batchMutation.variables?.vm_ids.includes(vm.id)) || selectedIds.has(vm.id));
        const locks = getVmRowLocks(
          vm.status,
          activeOpsByVmId[vm.id],
          pendingRowActions[vm.id],
          batchMutation.isPending ? batchMutation.variables?.action : undefined,
          isInPendingBatch,
        );
        return !locks.isFullyBatchLocked;
      }),
    [
      vms,
      activeOpsByVmId,
      pendingRowActions,
      batchMutation.isPending,
      batchMutation.variables,
      selectedIds,
    ],
  );

  const allVisibleSelected =
    selectableVms.length > 0 && selectableVms.every((vm) => selectedIds.has(vm.id));

  const selectedLockInfo = useMemo(() => {
    let lifecycleCount = 0;
    let tagsCount = 0;
    let lockedVmCount = 0;
    let firstLifecycleReason: string | undefined;
    let firstTagsReason: string | undefined;
    const pendingBatchAction = batchMutation.isPending
      ? batchMutation.variables?.action
      : undefined;

    for (const id of selectedIds) {
      const vm = vmLookup.get(id);
      if (!vm) continue;
      const isInPendingBatch =
        batchMutation.isPending &&
        (Boolean(batchMutation.variables?.vm_ids.includes(vm.id)) || selectedIds.has(vm.id));
      const locks = getVmRowLocks(
        vm.status,
        activeOpsByVmId[vm.id],
        pendingRowActions[vm.id],
        pendingBatchAction,
        isInPendingBatch,
      );
      if (locks.lifecycleLockReason || locks.tagsLockReason) {
        lockedVmCount += 1;
      }
      if (locks.lifecycleLockReason) {
        lifecycleCount += 1;
        if (!firstLifecycleReason) firstLifecycleReason = locks.lifecycleLockReason;
      }
      if (locks.tagsLockReason) {
        tagsCount += 1;
        if (!firstTagsReason) firstTagsReason = locks.tagsLockReason;
      }
    }

    return {
      lifecycleCount,
      tagsCount,
      lockedVmCount,
      firstLifecycleReason,
      firstTagsReason,
    };
  }, [
    selectedIds,
    vmLookup,
    activeOpsByVmId,
    pendingRowActions,
    batchMutation.isPending,
    batchMutation.variables,
  ]);

  const toggleSelectAll = () => {
    if (allVisibleSelected) {
      setSelectedIds(new Set());
      return;
    }
    setSelectedIds(new Set(selectableVms.map((vm) => vm.id)));
  };

  const toggleSelectOne = (vmId: string) => {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      if (next.has(vmId)) {
        next.delete(vmId);
      } else {
        next.add(vmId);
      }
      return next;
    });
  };

  const triggerBatchPower = (action: 'start' | 'stop' | 'reboot') => {
    if (batchMutation.isPending || selectedIds.size === 0) return;
    batchMutation.mutate({
      action,
      vm_ids: Array.from(selectedIds),
    });
  };

  const handleBatchTagSubmit = (payload: {
    tags: Record<string, string>;
    replace: boolean;
  }) => {
    if (batchMutation.isPending || selectedIds.size === 0) return;
    batchMutation.mutate({
      action: 'set_tags',
      vm_ids: Array.from(selectedIds),
      tags: payload.tags,
      replace: payload.replace,
    });
  };

  return (
    <>
      <TopBar
        title="云主机"
        subtitle={`共 ${total} 台`}
        actions={
          <>
            <RefreshButton
              isFetching={vmsQuery.isFetching}
              onRefresh={() => vmsQuery.refetch()}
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
        {/* Single Pure White Bordered Card Container */}
        <section
          aria-busy={vmsQuery.isLoading || undefined}
          className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0"
        >
          {/* Top Filter Toolbar */}
          <div className="px-4 py-3 border-b border-[var(--color-border)] flex flex-col gap-2">
            <div className="flex flex-wrap items-center justify-between gap-2.5">
              {/* Provider segmented control */}
              <ProviderFilterTabs
                value={provider}
                onChange={(next) => updateFilter({ provider: next })}
              />

              {/* Search box */}
              <div className="flex items-center gap-2 flex-wrap">
                <Input
                  id="instances-search"
                  name="q"
                  size="sm"
                  leadingIcon={Search}
                  wrapperClassName="w-[240px]"
                  type="search"
                  value={qDraft}
                  onChange={(event) => setQDraft(event.target.value)}
                  onKeyDown={(event) => {
                    if (isImeComposing(event)) return;
                    if (event.key === 'Enter') {
                      event.preventDefault();
                      commitTextFilters();
                    }
                  }}
                  onBlur={commitTextFilters}
                  placeholder="搜索名称、ID 或 IP"
                  aria-label="搜索名称、ID 或 IP"
                />
                {hasActiveFilters && (
                  <Button tone="ghost" size="sm" onClick={clearAllFilters}>
                    重置筛选
                  </Button>
                )}
              </div>
            </div>

            {/* Multi-dimensional filter row */}
            <div className="flex flex-wrap items-center gap-2">
              <Select
                ariaLabel="按云账号筛选"
                size="sm"
                value={accountId}
                onChange={(val) => updateFilter({ account_id: val })}
                options={[
                  { value: '', label: '账号：全部' },
                  ...accounts.map((acc) => ({ value: acc.id, label: acc.name })),
                ]}
                className="min-w-[132px] max-w-[220px]"
              />

              <Select
                ariaLabel="按区域筛选"
                size="sm"
                value={regionId}
                onChange={(val) => updateFilter({ region_id: val })}
                options={[
                  { value: '', label: '区域：全部' },
                  ...regionOptions.map((reg) => ({ value: reg, label: reg })),
                ]}
                className="min-w-[128px] max-w-[200px]"
              />

              <Select
                ariaLabel="按状态筛选"
                size="sm"
                value={status}
                onChange={(val) => updateFilter({ status: val })}
                options={[
                  { value: '', label: '状态：全部' },
                  { value: 'running', label: '运行中' },
                  { value: 'stopped', label: '已关机' },
                  { value: 'pending', label: '创建中' },
                  { value: 'error', label: '异常' },
                ]}
                className="min-w-[120px]"
              />

              <Select
                ariaLabel="按分组筛选"
                size="sm"
                value={groupName}
                onChange={(val) => updateFilter({ group_name: val })}
                options={[
                  { value: '', label: '分组：全部' },
                  ...groupOptions.map((grp) => ({ value: grp, label: grp })),
                ]}
                className="min-w-[120px] max-w-[200px]"
              />

              <div
                role="group"
                aria-label="按标签筛选"
                className="inline-flex items-center h-8 rounded-[8px] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-xs)] hover:border-[var(--color-border-strong)] focus-within:border-[var(--color-ink)] transition-colors duration-150 ease-[var(--ease-out)] overflow-hidden"
              >
                <span className="h-full inline-flex items-center gap-1 pl-2.5 pr-2 text-[12px] text-[var(--color-ink-muted)] bg-[var(--color-ground)] border-r border-[var(--color-border)] whitespace-nowrap select-none">
                  <Tag size={14} strokeWidth={1.5} aria-hidden="true" />
                  <span>标签</span>
                </span>
                <Input
                  id="instances-tag-key"
                  name="tag_key"
                  size="sm"
                  type="text"
                  value={tagKeyDraft}
                  onChange={(event) => setTagKeyDraft(event.target.value)}
                  onKeyDown={(event) => {
                    if (isImeComposing(event)) return;
                    if (event.key === 'Enter') {
                      event.preventDefault();
                      commitTextFilters();
                    }
                  }}
                  onBlur={commitTextFilters}
                  placeholder="标签键"
                  aria-label="标签键筛选"
                  className="w-[92px] font-mono border-0 rounded-none shadow-none bg-transparent px-2 hover:border-transparent focus:border-transparent focus:outline-none"
                />
                <span
                  aria-hidden="true"
                  className="text-[12px] font-mono text-[var(--color-ink-muted)] select-none"
                >
                  =
                </span>
                <Input
                  id="instances-tag-value"
                  name="tag_value"
                  size="sm"
                  type="text"
                  value={tagValueDraft}
                  onChange={(event) => setTagValueDraft(event.target.value)}
                  onKeyDown={(event) => {
                    if (isImeComposing(event)) return;
                    if (event.key === 'Enter') {
                      event.preventDefault();
                      commitTextFilters();
                    }
                  }}
                  onBlur={commitTextFilters}
                  placeholder="标签值"
                  aria-label="标签值筛选"
                  className="w-[92px] font-mono border-0 rounded-none shadow-none bg-transparent px-2 hover:border-transparent focus:border-transparent focus:outline-none"
                />
              </div>
            </div>
          </div>

          {/* Batch Action Bar — ONLY activated after user selects >= 1 VM (hidden for Viewer) */}
          {canWrite && selectedIds.size > 0 && (
            <div
              role="region"
              aria-label="批量操作"
              className="px-4 py-2.5 border-b border-[var(--color-border)] bg-[var(--color-surface-subtle)] flex flex-wrap items-center justify-between gap-3"
            >
              <div className="flex items-center gap-2 text-[12px] font-medium text-[var(--color-ink)] tabular-nums">
                <span>已选 {selectedIds.size} 台主机</span>
                {(selectedLockInfo.lifecycleCount > 0 || selectedLockInfo.tagsCount > 0) && (
                  <span className="text-[12px] font-normal text-[var(--color-status-warning)]">
                    {selectedLockInfo.lifecycleCount > 0 && selectedLockInfo.tagsCount > 0
                      ? `含 ${selectedLockInfo.lockedVmCount} 台执行中，已锁定相关批量操作`
                      : selectedLockInfo.lifecycleCount > 0
                        ? `含 ${selectedLockInfo.lifecycleCount} 台生命周期任务执行中，已锁定批量电源操作`
                        : `含 ${selectedLockInfo.tagsCount} 台标签任务执行中，已锁定批量打标签`}
                  </span>
                )}
                <Button
                  tone="ghost"
                  size="sm"
                  disabled={batchMutation.isPending}
                  onClick={() => setSelectedIds(new Set())}
                >
                  取消选择
                </Button>
              </div>
              <div className="flex flex-wrap items-center gap-2">
                <Button
                  tone="secondary"
                  size="sm"
                  loading={batchMutation.isPending && batchMutation.variables?.action === 'start'}
                  disabled={batchMutation.isPending || selectedLockInfo.lifecycleCount > 0}
                  title={selectedLockInfo.firstLifecycleReason}
                  onClick={() => triggerBatchPower('start')}
                >
                  批量开机
                </Button>
                <Button
                  tone="secondary"
                  size="sm"
                  loading={batchMutation.isPending && batchMutation.variables?.action === 'stop'}
                  disabled={batchMutation.isPending || selectedLockInfo.lifecycleCount > 0}
                  title={selectedLockInfo.firstLifecycleReason}
                  onClick={() => triggerBatchPower('stop')}
                >
                  批量关机
                </Button>
                <Button
                  tone="secondary"
                  size="sm"
                  loading={batchMutation.isPending && batchMutation.variables?.action === 'reboot'}
                  disabled={batchMutation.isPending || selectedLockInfo.lifecycleCount > 0}
                  title={selectedLockInfo.firstLifecycleReason}
                  onClick={() => triggerBatchPower('reboot')}
                >
                  批量重启
                </Button>
                <Button
                  tone="secondary"
                  size="sm"
                  loading={batchMutation.isPending && batchMutation.variables?.action === 'set_tags'}
                  disabled={batchMutation.isPending || selectedLockInfo.tagsCount > 0}
                  title={selectedLockInfo.firstTagsReason}
                  onClick={() => {
                    batchMutation.reset();
                    setTagModalOpen(true);
                  }}
                >
                  <Tag size={14} strokeWidth={1.5} aria-hidden="true" />
                  <span>批量打标签</span>
                </Button>
              </div>
            </div>
          )}

          {/* Per-instance Batch Execution Result Summary */}
          {batchResult && (
            <div
              role="status"
              aria-label="批量操作结果汇总"
              className="px-4 py-3 border-b border-[var(--color-border)] bg-[var(--color-ground)] flex flex-col gap-2"
            >
              <div className="flex items-center justify-between gap-3">
                <div className="text-[12px] font-medium text-[var(--color-ink)] tabular-nums">
                  批量{BATCH_ACTION_LABELS[batchResult.action] ?? batchResult.action}：成功{' '}
                  {batchResult.succeeded} / {batchResult.total}，失败 {batchResult.failed}
                </div>
                <button
                  type="button"
                  onClick={() => setBatchResult(null)}
                  aria-label="关闭批量结果汇总"
                  className="w-6 h-6 rounded-[4px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)]"
                >
                  <X size={14} strokeWidth={1.5} aria-hidden="true" />
                </button>
              </div>
              <div className="grid grid-cols-1 md:grid-cols-2 gap-1.5">
                {batchResult.results.map((item) => {
                  const vm = vmLookup.get(item.vm_id);
                  return (
                    <div
                      key={item.vm_id}
                      className="rounded-[6px] bg-[var(--color-surface)] border border-[var(--color-border)] px-3 py-1.5 flex items-start justify-between gap-2 text-[12px]"
                    >
                      <div className="min-w-0 flex items-center gap-2 shrink-0">
                        <StatusPill
                          state={item.ok ? 'running' : 'danger'}
                          label={item.ok ? '成功' : '失败'}
                        />
                        <span className="font-mono text-[var(--color-ink)]">
                          {vm?.name ?? item.vm_id}
                        </span>
                      </div>
                      <span
                        title={item.ok ? item.operation_id || '已完成' : item.error || '执行失败'}
                        className="font-mono text-[12px] tabular-nums text-[var(--color-ink-muted)] min-w-0 break-words text-right"
                      >
                        {item.ok ? item.operation_id || '已完成' : item.error || '执行失败'}
                      </span>
                    </div>
                  );
                })}
              </div>
            </div>
          )}

          {/* Main 7-column Compact VM Table */}
          {authLoading || vmsQuery.isLoading ? (
            <TableSkeleton rows={5} columns={canWrite ? 7 : 5} />
          ) : vmsQuery.isError ? (
            <ErrorState
              variant="block"
              message={`加载云主机失败：${
                vmsQuery.error instanceof ApiError ? vmsQuery.error.message : '服务异常'
              }`}
              onRetry={() => void vmsQuery.refetch()}
            />
          ) : vms.length === 0 ? (
            <EmptyState
              icon={Server}
              title={hasActiveFilters ? '无匹配云主机' : '暂无云主机'}
              description={
                hasActiveFilters
                  ? '没有符合当前筛选条件的实例，可调整搜索词或重置筛选'
                  : canWrite
                    ? '接入云账号同步已有实例，或直接新建多云主机'
                    : '暂无纳管云主机，请联系管理员接入云账号'
              }
              action={
                hasActiveFilters ? (
                  <Button tone="secondary" size="sm" onClick={clearAllFilters}>
                    重置筛选
                  </Button>
                ) : canWrite ? (
                  <Button tone="primary" size="sm" onClick={() => navigate('/instances/create')}>
                    <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
                    <span>新建云主机</span>
                  </Button>
                ) : undefined
              }
            />
          ) : (
            <div
              className="overflow-x-auto @container"
              tabIndex={0}
              role="region"
              aria-label="云主机列表"
            >
              <table className="w-full border-collapse">
                <thead>
                  <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)] text-left text-[12px] font-medium text-[var(--color-ink-muted)]">
                    {canWrite && (
                      <th scope="col" className="py-2.5 pl-3 pr-1 @[1040px]:pr-1.5 w-8 @[1040px]:w-9">
                        <input
                          id="instances-select-all"
                          name="select_all"
                          type="checkbox"
                          aria-label="全选当前页实例"
                          checked={allVisibleSelected}
                          disabled={selectableVms.length === 0 || batchMutation.isPending}
                          onChange={toggleSelectAll}
                          className="h-4 w-4 rounded-[4px] border-[var(--color-border-strong)] accent-[var(--color-ink)] cursor-pointer disabled:opacity-45 disabled:cursor-not-allowed"
                        />
                      </th>
                    )}
                    <th scope="col" className="py-2.5 px-2 @[1040px]:px-2.5 whitespace-nowrap">实例名称 / ID</th>
                    <th scope="col" className="py-2.5 px-2 @[1040px]:px-2.5 whitespace-nowrap">云账号 / 区域</th>
                    <th scope="col" className="py-2.5 px-2 @[1040px]:px-2.5 whitespace-nowrap">规格 / 系统</th>
                    <th scope="col" className="py-2.5 px-2 @[1040px]:px-2.5 whitespace-nowrap">IP 地址</th>
                    <th scope="col" className="py-2.5 px-2 @[1040px]:px-2.5 whitespace-nowrap">状态 / 同步</th>
                    {canWrite && (
                      <th scope="col" className="py-2.5 pl-2 pr-3 @[1040px]:pl-2.5 text-right whitespace-nowrap">操作</th>
                    )}
                  </tr>
                </thead>
                <tbody>
                  {vms.map((vm) => {
                    const vmStatus = mapVmStatus(vm.status, vm.metadata);
                    const tagEntries = Object.entries(vm.tags ?? {}).filter(
                      ([k]) => !isSystemInternalTag(k),
                    );
                    const startStopCap = capabilities.check(vm.provider, 'start_stop');
                    const isStopped = vm.status.toLowerCase() === 'stopped';
                    const isRunning = vm.status.toLowerCase() === 'running';
                    const activeOp = activeOpsByVmId[vm.id];
                    const activeOpAction = activeOp?.action.trim().toLowerCase();
                    const rowPendingAction = pendingRowActions[vm.id] ?? null;
                    const batchAction = batchMutation.isPending
                      ? batchMutation.variables?.action
                      : undefined;
                    const isRowInPendingBatch =
                      batchMutation.isPending &&
                      (Boolean(batchMutation.variables?.vm_ids.includes(vm.id)) ||
                        selectedIds.has(vm.id));
                    const locks = getVmRowLocks(
                      vm.status,
                      activeOp,
                      rowPendingAction,
                      batchAction,
                      isRowInPendingBatch,
                    );
                    const lifecycleLockReason = locks.lifecycleLockReason;
                    const isLifecycleLocked = Boolean(lifecycleLockReason);
                    const checked = selectedIds.has(vm.id);
                    const regionZoneLabel = `${vm.region_id || '—'} / ${formatZoneLabel(
                      vm.region_id,
                      vm.zone_id,
                    )}`;
                    const accountSubline = vm.group_name
                      ? `${regionZoneLabel} · ${vm.group_name}`
                      : regionZoneLabel;
                    const displayOsName = formatOsName(vm.os_name, vm.os_type, vm.image_id);
                    const specSummary = `${vm.vcpu} vCPU / ${formatMemoryGiB(vm.memory_mb)}${
                      displayOsName && displayOsName !== '—' ? ` · ${displayOsName}` : ''
                    }`;
                    const primaryPublicIp = vm.public_ips[0];
                    const extraPublicIpCount = Math.max(0, vm.public_ips.length - 1);
                    const primaryPrivateIp = vm.private_ips[0];
                    const extraPrivateIpCount = Math.max(0, vm.private_ips.length - 1);

                    return (
                      <tr
                        key={vm.id}
                        className={[
                          'border-b last:border-b-0 border-[var(--color-border)] hover:bg-[var(--color-surface-subtle)] transition-colors duration-150 ease-[var(--ease-out)]',
                          checked
                            ? 'bg-[var(--color-surface-selected)] shadow-[inset_3px_0_0_var(--color-ink)]'
                            : '',
                        ]
                          .filter(Boolean)
                          .join(' ')}
                      >
                        {canWrite && (
                          <td className="py-3 pl-3 pr-1 @[1040px]:pr-1.5 align-middle">
                            <input
                              id={`instance-select-${vm.id}`}
                              name="selected_vm_ids"
                              type="checkbox"
                              aria-label={`选择实例 ${vm.name || formatResourceId(vm.external_id)}`}
                              checked={checked}
                              disabled={locks.isFullyBatchLocked || isRowInPendingBatch}
                              title={locks.lifecycleLockReason ?? locks.tagsLockReason}
                              onChange={() => toggleSelectOne(vm.id)}
                              className="h-4 w-4 rounded-[4px] border-[var(--color-border-strong)] accent-[var(--color-ink)] cursor-pointer disabled:opacity-45 disabled:cursor-not-allowed"
                            />
                          </td>
                        )}

                        {/* 2. Name / External ID + Compact Tags */}
                        <td className="py-3 px-2 @[1040px]:px-2.5 whitespace-nowrap align-middle">
                          <div className="max-w-[156px] @[1040px]:max-w-[200px] @[1120px]:max-w-[220px]">
                            <Link
                              to={`/instances/${vm.id}`}
                              title={vm.name || vm.external_id}
                              className="font-mono text-[13px] font-medium text-[var(--color-ink)] hover:underline no-underline block leading-[18px] truncate"
                            >
                              {vm.name || formatResourceId(vm.external_id)}
                            </Link>
                            <div
                              title={vm.external_id}
                              className="mt-0.5 font-mono text-[12px] tabular-nums text-[var(--color-ink-muted)] leading-4 truncate"
                            >
                              {formatResourceId(vm.external_id)}
                            </div>
                            {tagEntries.length > 0 && (
                              <div className="mt-1 flex items-center gap-1 flex-wrap">
                                {tagEntries.slice(0, 2).map(([k, v]) => {
                                  const tagText = v ? `${k}:${v}` : k;
                                  return (
                                    <span
                                      key={k}
                                      title={tagText}
                                      className="tag inline-flex items-center h-5 max-w-[144px] px-1.5 rounded-[4px] bg-[var(--color-surface-subtle)] border border-[var(--color-border)] font-mono text-[11px] text-[var(--color-ink-secondary)] whitespace-nowrap"
                                    >
                                      <span className="truncate">{tagText}</span>
                                    </span>
                                  );
                                })}
                                {tagEntries.length > 2 && (
                                  <span
                                    title={tagEntries
                                      .slice(2)
                                      .map(([k, v]) => (v ? `${k}:${v}` : k))
                                      .join(', ')}
                                    className="tag inline-flex items-center h-5 px-1.5 rounded-[4px] bg-[var(--color-surface-subtle)] border border-[var(--color-border)] font-mono text-[11px] tabular-nums text-[var(--color-ink-muted)]"
                                  >
                                    +{tagEntries.length - 2}
                                  </span>
                                )}
                              </div>
                            )}
                          </div>
                        </td>

                        {/* 3. Provider + Account / Region & Zone */}
                        <td className="py-3 px-2 @[1040px]:px-2.5 whitespace-nowrap align-middle">
                          <ProviderMark
                            provider={vm.provider}
                            label={vm.account_name || vm.account_id}
                            subtitle={accountSubline}
                            subtitleClassName="font-mono"
                            className="max-w-[160px] @[1040px]:max-w-[196px] @[1120px]:max-w-[220px]"
                          />
                        </td>

                        {/* 4. Spec vCPU/RAM + OS */}
                        <td className="py-3 px-2 @[1040px]:px-2.5 align-middle">
                          <div className="max-w-[300px] whitespace-normal break-words">
                            <div
                              title={vm.instance_type || undefined}
                              className="font-mono text-[13px] font-medium tabular-nums text-[var(--color-ink)]"
                            >
                              {vm.instance_type || '—'}
                            </div>
                            <div
                              title={specSummary}
                              className="mt-0.5 text-[12px] tabular-nums text-[var(--color-ink-muted)]"
                            >
                              {specSummary}
                            </div>
                          </div>
                        </td>

                        {/* 5. Public & Private IPs */}
                        <td className="py-3 px-2 @[1040px]:px-2.5 whitespace-nowrap align-middle">
                          {primaryPublicIp ? (
                            <div
                              title={vm.public_ips.join(', ')}
                              className="font-mono text-[13px] tabular-nums text-[var(--color-ink)]"
                            >
                              <span>{primaryPublicIp}</span>
                              {extraPublicIpCount > 0 && (
                                <span className="ml-1 text-[12px] text-[var(--color-ink-muted)]">
                                  +{extraPublicIpCount}
                                </span>
                              )}
                            </div>
                          ) : (
                            <div className="text-[12px] text-[var(--color-ink-muted)]">仅内网</div>
                          )}
                          <div
                            title={
                              vm.private_ips.length > 0 ? vm.private_ips.join(', ') : undefined
                            }
                            className="mt-0.5 font-mono text-[12px] tabular-nums text-[var(--color-ink-muted)]"
                          >
                            {primaryPrivateIp ? (
                              <>
                                <span>{primaryPrivateIp}</span>
                                {extraPrivateIpCount > 0 && (
                                  <span className="ml-1">+{extraPrivateIpCount}</span>
                                )}
                              </>
                            ) : (
                              '—'
                            )}
                          </div>
                        </td>

                        {/* 6. StatusPill + Synced Date */}
                        <td className="py-3 px-2 @[1040px]:px-2.5 whitespace-nowrap align-middle">
                          <StatusPill state={vmStatus.state} label={vmStatus.label} />
                          <div className="mt-0.5 font-mono text-[12px] tabular-nums text-[var(--color-ink-muted)]">
                            {formatDateTime(vm.synced_at ?? vm.launched_at)}
                          </div>
                        </td>

                        {/* 7. Row quick actions */}
                        {canWrite && (
                          <td className="py-3 pl-2 pr-3 @[1040px]:pl-2.5 text-right whitespace-nowrap align-middle">
                            <div className="inline-flex items-center justify-end gap-1">
                              {isStopped && (
                                <Button
                                  tone="secondary"
                                  size="xs"
                                  disabled={!startStopCap.supported || isLifecycleLocked}
                                  title={lifecycleLockReason ?? startStopCap.reason}
                                  loading={rowPendingAction === 'start' || activeOpAction === 'start_vm'}
                                  onClick={() => rowActionMutation.mutate({ vm, action: 'start' })}
                                >
                                  开机
                                </Button>
                              )}
                              {isRunning && (
                                <>
                                  <Button
                                    tone="secondary"
                                    size="xs"
                                    disabled={!startStopCap.supported || isLifecycleLocked}
                                    title={lifecycleLockReason ?? startStopCap.reason}
                                    loading={rowPendingAction === 'stop' || activeOpAction === 'stop_vm'}
                                    onClick={() =>
                                      rowActionMutation.mutate({ vm, action: 'stop' })
                                    }
                                  >
                                    关机
                                  </Button>
                                  <Button
                                    tone="secondary"
                                    size="xs"
                                    disabled={!startStopCap.supported || isLifecycleLocked}
                                    title={lifecycleLockReason ?? startStopCap.reason}
                                    loading={rowPendingAction === 'reboot' || activeOpAction === 'reboot_vm'}
                                    onClick={() =>
                                      rowActionMutation.mutate({ vm, action: 'reboot' })
                                    }
                                  >
                                    重启
                                  </Button>
                                </>
                              )}
                              {isRunning ? (
                                <Link
                                  to={`/ssh?vmId=${vm.id}`}
                                  className={ROW_LINK_ACTION_CLASS}
                                >
                                  Web SSH
                                </Link>
                              ) : (
                                <Button
                                  tone="secondary"
                                  size="xs"
                                  disabled
                                  title="仅运行中实例可连接 Web SSH"
                                >
                                  Web SSH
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

          {/* Tight Bottom Pagination Bar */}
          <PaginationBar
            total={total}
            unitLabel="台"
            page={page}
            pageSize={pageSize}
            totalPages={totalPages}
            onPageChange={(nextPage) => updateFilter({ page: String(nextPage) }, false)}
            onPageSizeChange={(nextSize) =>
              updateFilter({ page_size: String(nextSize), page: '1' }, false)
            }
          />
        </section>
      </PageBody>

      <BatchTagModal
        open={tagModalOpen}
        selectedCount={selectedIds.size}
        isSubmitting={batchMutation.isPending}
        errorMessage={
          !batchMutation.isError
            ? null
            : batchMutation.error instanceof ApiError
              ? batchMutation.error.message
              : batchMutation.error instanceof Error
                ? batchMutation.error.message
                : '批量设置标签失败'
        }
        onClose={() => {
          batchMutation.reset();
          setTagModalOpen(false);
        }}
        onSubmit={handleBatchTagSubmit}
      />
    </>
  );
}
