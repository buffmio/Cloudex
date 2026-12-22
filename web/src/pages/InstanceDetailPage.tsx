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
  ChevronDown,
  Globe,
  HardDrive,
  History,
  Loader2,
  Plus,
  Shield,
  Tag,
  Terminal,
} from 'lucide-react';
import {
  useCallback,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type FormEvent,
  type KeyboardEvent as ReactKeyboardEvent,
} from 'react';
import { Link, useNavigate, useParams } from 'react-router-dom';
import { ProviderMark } from '../components/cloud/ProviderMark';
import {
  seedActiveOperationInCache,
  useOperationCenter,
} from '../components/layout/OperationTrackerBar';
import { PageBody, TopBar } from '../components/layout/TopBar';
import { CopyIdButton, ModalDialog } from '../components/resources/ResourceShared';
import {
  normalizeDirection,
  SecurityGroupRuleDrawer,
  type SecurityGroupItem,
} from '../components/resources/SecurityGroupRuleDrawer';
import { Button } from '../components/ui/Button';
import { EmptyState } from '../components/ui/EmptyState';
import { ErrorState } from '../components/ui/ErrorState';
import { Input } from '../components/ui/Input';
import { RefreshButton } from '../components/ui/RefreshButton';
import { Select } from '../components/ui/Select';
import { KpiSkeleton, TableSkeleton } from '../components/ui/Skeleton';
import { StatusPill } from '../components/ui/StatusPill';
import { CapabilityAction } from '../components/vm/CapabilityAction';
import { MetricsPanel } from '../components/vm/MetricsPanel';
import {
  VmActionModals,
  type VMDetail,
  type VMDisk,
  type VMEip,
  type VMOperationAccepted,
  type VMOperationItem,
  type VMSecurityGroup,
  type VmActionModalType,
} from '../components/vm/VmActionModals';
import { ApiError, apiFetch } from '../lib/api';
import { useAuth } from '../lib/auth';
import { useCapabilities, type CapabilityKey, type CloudProvider } from '../lib/capabilities';
import {
  formatActionLabel,
  formatDateTime,
  formatMemoryGiB,
  formatOsName,
  formatRegionZone,
  formatRelativeTime,
  formatResourceId,
  formatSgDirection,
  formatZoneLabel,
  getVmScopeLockReason,
  isSystemInternalTag,
  mapOperationStatus,
  mapVmStatus,
} from '../lib/format';
import { handleTabListKeyDown, isImeComposing } from '../lib/keyboard';

type DetailTabId = 'overview' | 'disks' | 'network' | 'security_groups' | 'tags' | 'operations';

const DETAIL_TAB_IDS: readonly DetailTabId[] = [
  'overview',
  'disks',
  'network',
  'security_groups',
  'tags',
  'operations',
];

function providerLabel(provider: CloudProvider): string {
  switch (provider) {
    case 'aws':
      return 'AWS';
    case 'azure':
      return 'Azure';
    case 'google':
      return 'GCP';
  }
}

/** Splits a resource's name and formatted external ID into distinct display lines without repeating identical values. */
function splitResourceNameAndId(
  name?: string | null,
  externalId?: string | null,
): { primary: string; secondary: string | null } {
  const cleanName = (name ?? '').trim();
  const formattedId = formatResourceId(externalId);
  if (!cleanName) {
    return { primary: formattedId || '—', secondary: null };
  }
  if (!formattedId || formattedId.toLowerCase() === cleanName.toLowerCase()) {
    return { primary: cleanName, secondary: null };
  }
  return { primary: cleanName, secondary: formattedId };
}

function isTerminalOpStatus(status?: string): boolean {
  const s = (status ?? '').toLowerCase();
  return s === 'succeeded' || s === 'failed' || s === 'canceled';
}

function mapDiskStatus(
  disk: {
    status?: string;
    attach_status?: string;
    vm_external_id?: string;
  },
  assumedAttached = false,
): {
  state: 'running' | 'stopped' | 'warning' | 'danger';
  label: string;
} {
  const statusKey = (disk.status ?? '').trim().toLowerCase();
  if (statusKey === 'error' || statusKey === 'failed') {
    return { state: 'danger', label: '异常' };
  }
  if (
    statusKey === 'creating' ||
    statusKey === 'attaching' ||
    statusKey === 'detaching' ||
    statusKey === 'resizing' ||
    statusKey === 'deleting'
  ) {
    return { state: 'warning', label: '处理中' };
  }

  const attachKey = (disk.attach_status ?? '').trim().toLowerCase();
  const hasVmExternalId = Boolean(disk.vm_external_id?.trim());
  const isAttachAttached =
    attachKey === 'attached' || attachKey === 'in_use' || attachKey === 'in-use';
  const isAttachUnattached =
    attachKey === 'unattached' || attachKey === 'detached' || attachKey === 'available';
  const isStatusAttached =
    statusKey === 'in-use' ||
    statusKey === 'in_use' ||
    statusKey === 'attached' ||
    statusKey === 'ready' ||
    statusKey === 'active';
  const isStatusUnattached = statusKey === 'unattached' || statusKey === 'detached';

  if (
    isAttachAttached ||
    hasVmExternalId ||
    isStatusAttached ||
    (assumedAttached && !isAttachUnattached && !isStatusUnattached)
  ) {
    return { state: 'running', label: '已挂载' };
  }
  if (statusKey === 'available' || isStatusUnattached || isAttachUnattached) {
    return { state: 'stopped', label: '未挂载' };
  }
  return { state: 'stopped', label: disk.status || '未知' };
}

function mapEipStatus(
  bindStatus?: string,
  status?: string,
): { state: 'running' | 'stopped' | 'warning' | 'danger'; label: string } {
  const key = (bindStatus || status || '').trim().toLowerCase();
  if (key === 'bound' || key === 'associated' || key === 'in-use' || key === 'in_use') {
    return { state: 'running', label: '已绑定' };
  }
  if (key === 'unbound' || key === 'unassociated' || key === 'available') {
    return { state: 'stopped', label: '未绑定' };
  }
  if (key === 'binding' || key === 'unbinding' || key === 'pending' || key === 'allocating') {
    return { state: 'warning', label: '处理中' };
  }
  if (key === 'error' || key === 'failed') {
    return { state: 'danger', label: '异常' };
  }
  return { state: 'stopped', label: bindStatus || status || '未知' };
}

interface ReplaceVMPublicIPResponse {
  vm_id: string;
  old_ip: string;
  old_eip_id?: string | null;
  new_ip: string;
  new_eip?: VMEip;
  released_old: boolean;
  release_warning?: string;
}

/** Maps a VM detail security group summary into the full drawer item shape. */
function toSecurityGroupItem(sg: VMSecurityGroup, vm: VMDetail): SecurityGroupItem {
  return {
    id: sg.id,
    account_id: sg.account_id || vm.account_id,
    account_name: vm.account_name,
    group_name: vm.group_name,
    provider: sg.provider || vm.provider,
    region_id: sg.region_id || vm.region_id,
    zone_id: sg.zone_id || vm.zone_id,
    external_id: sg.external_id,
    name: sg.name,
    status: sg.status || 'available',
    vpc_external_id: sg.vpc_external_id || vm.vpc_external_id,
    description: sg.description ?? '',
    rules: sg.rules ?? [],
    tags: sg.tags ?? {},
    synced_at: sg.synced_at,
  };
}

/**
 * Screen 03: VM Instance Detail, Capability-Gated Actions, On-Demand Monitoring & Associated Resources (Doop qRyUajQZBI).
 */
export function InstanceDetailPage() {
  const { id = '' } = useParams<{ id: string }>();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { isLoading: authLoading, hasRole } = useAuth();
  const capabilities = useCapabilities();
  const canWrite = hasRole('admin', 'operator');
  const operationCenter = useOperationCenter();
  const { enabled: hasGlobalTracker, activeOpsByVmId, notify } = operationCenter;
  const tabIdPrefix = useId();

  const [activeTab, setActiveTab] = useState<DetailTabId>('overview');
  const [activeModal, setActiveModal] = useState<VmActionModalType>(null);
  const [moreMenuOpen, setMoreMenuOpen] = useState(false);
  const [activeOperationId, setActiveOperationId] = useState<string | null>(null);
  const [acceptedLocalOp, setAcceptedLocalOp] = useState<{ id: string; action: string } | null>(
    null,
  );
  const [deletedVmName, setDeletedVmName] = useState<string | null>(null);
  const moreMenuId = useId();
  const moreMenuContainerRef = useRef<HTMLDivElement>(null);
  const moreMenuTriggerRef = useRef<HTMLButtonElement>(null);

  // Secondary tab interactive states
  const [attachDiskId, setAttachDiskId] = useState('');
  const [resizeDraft, setResizeDraft] = useState<{
    disk: VMDisk;
    sizeGb: string;
    error?: string | null;
  } | null>(null);
  const [snapshotDraft, setSnapshotDraft] = useState<{ disk: VMDisk; name: string; description: string } | null>(null);
  const [bindEipId, setBindEipId] = useState('');
  const [replaceIpModalOpen, setReplaceIpModalOpen] = useState(false);
  const [releaseOldEip, setReleaseOldEip] = useState(true);
  const [editingSg, setEditingSg] = useState<SecurityGroupItem | null>(null);
  const [sgEditing, setSgEditing] = useState(false);
  const [selectedSgExternalIds, setSelectedSgExternalIds] = useState<string[]>([]);
  const [pendingResourceKeys, setPendingResourceKeys] = useState<Set<string>>(() => new Set());
  const pendingResourceKeysRef = useRef<Set<string>>(new Set());

  const lastSettledOpIdRef = useRef<string | null>(null);

  const vmQuery = useQuery({
    queryKey: ['vm', id],
    queryFn: () => apiFetch<VMDetail>(`/api/v1/vms/${encodeURIComponent(id)}`),
    enabled: !authLoading && Boolean(id),
  });

  const vm = vmQuery.data;

  // Poll GET /api/v1/operations/{id} while an operation is active
  const opPollQuery = useQuery({
    queryKey: ['operation', activeOperationId],
    queryFn: () =>
      apiFetch<VMOperationItem>(`/api/v1/operations/${encodeURIComponent(activeOperationId ?? '')}`),
    enabled: !hasGlobalTracker && Boolean(activeOperationId),
    refetchInterval: (query) => {
      if (query.state.status === 'error') return false;
      const status = query.state.data?.status;
      if (isTerminalOpStatus(status)) {
        return false;
      }
      return 1000;
    },
  });

  useEffect(() => {
    if (opPollQuery.isError) {
      setAcceptedLocalOp(null);
    }
  }, [opPollQuery.isError]);

  useEffect(() => {
    const op = opPollQuery.data;
    if (!op || !isTerminalOpStatus(op.status)) {
      return;
    }
    setAcceptedLocalOp(null);
    if (lastSettledOpIdRef.current === op.id) {
      return;
    }
    lastSettledOpIdRef.current = op.id;

    if (op.action === 'delete_vm' && op.status === 'succeeded') {
      setDeletedVmName(
        (prev) => prev ?? (vm?.name || formatResourceId(vm?.external_id) || '已销毁实例'),
      );
    } else {
      void queryClient.invalidateQueries({ queryKey: ['vm', id] });
      if (!hasGlobalTracker) {
        const label = formatActionLabel(op.action);
        if (op.status.toLowerCase() === 'succeeded') {
          notify({
            tone: 'success',
            title: `${label}完成`,
            message: '实例状态已刷新',
          });
        } else {
          notify({
            tone: 'danger',
            title: `${label}失败`,
            message: op.error_message || `${label}执行失败`,
          });
        }
      }
    }
    void queryClient.invalidateQueries({ queryKey: ['vms'] });
    void queryClient.invalidateQueries({ queryKey: ['dashboard'] });
    if (op.action === 'save_image') {
      void queryClient.invalidateQueries({ queryKey: ['images'] });
    }
    if (op.action === 'rebuild_root') {
      void queryClient.invalidateQueries({ queryKey: ['disks'] });
    }
    if (op.action === 'delete_vm') {
      void queryClient.invalidateQueries({ queryKey: ['disks'] });
      void queryClient.invalidateQueries({ queryKey: ['eips'] });
      void queryClient.invalidateQueries({ queryKey: ['vpcs'] });
      void queryClient.invalidateQueries({ queryKey: ['security-groups'] });
      void queryClient.invalidateQueries({ queryKey: ['snapshots'] });
    }
  }, [opPollQuery.data, hasGlobalTracker, notify, queryClient, id, vm?.name, vm?.external_id]);

  const handleOperationAccepted = useCallback(
    (accepted: VMOperationAccepted) => {
      lastSettledOpIdRef.current = null;
      const actionLabel = formatActionLabel(accepted.action);
      const vmLabel = vm?.name || formatResourceId(vm?.external_id) || '云主机';
      seedActiveOperationInCache(queryClient, {
        id: accepted.operation_id,
        account_id: accepted.account_id || vm?.account_id,
        region_id: accepted.region_id || vm?.region_id,
        vm_instance_id: accepted.vm_id || vm?.id || id,
        vm_name: vm?.name,
        vm_external_id: vm?.external_id,
        action: accepted.action,
        status: accepted.status,
      });
      notify({
        tone: 'info',
        title: `已提交${actionLabel}任务`,
        message: vmLabel,
      });
      void queryClient.invalidateQueries({ queryKey: ['operations', 'global'] });
      if (accepted.action === 'delete_vm') {
        void queryClient.invalidateQueries({ queryKey: ['vms'] });
        navigate('/instances', { replace: true });
        return;
      }
      setAcceptedLocalOp({ id: accepted.operation_id, action: accepted.action });
      setActiveOperationId(accepted.operation_id);
    },
    [
      queryClient,
      navigate,
      notify,
      id,
      vm?.id,
      vm?.account_id,
      vm?.region_id,
      vm?.name,
      vm?.external_id,
    ],
  );

  const handleSyncCompleted = useCallback(
    (message: string) => {
      notify({ tone: 'success', title: '操作成功', message });
      void queryClient.invalidateQueries({ queryKey: ['vm', id] });
      void queryClient.invalidateQueries({ queryKey: ['vms'] });
      void queryClient.invalidateQueries({ queryKey: ['dashboard'] });
    },
    [queryClient, id, notify],
  );

  // Power actions (Start / Reboot direct, Stop via StopVmDialog)
  const powerMutation = useMutation({
    mutationFn: ({ action }: { action: 'start' | 'reboot' }) =>
      apiFetch<VMOperationAccepted>(`/api/v1/vms/${encodeURIComponent(id)}/${action}`, {
        method: 'POST',
        json: {},
      }),
    onSuccess: (res) => {
      handleOperationAccepted(res);
    },
    onError: (err, variables) => {
      const msg = err instanceof ApiError ? err.message : err instanceof Error ? err.message : '操作下发失败';
      const actionLabel = variables.action === 'start' ? '开机' : '重启';
      notify({
        tone: 'danger',
        title: `${actionLabel}失败`,
        message: msg,
      });
      if (err instanceof ApiError && err.code === 'OPERATION_IN_PROGRESS') {
        void queryClient.invalidateQueries({ queryKey: ['operations', 'global'] });
      }
    },
  });

  // Orphan disks & unbound EIPs & security groups for secondary tabs
  const orphanDisksQuery = useQuery({
    queryKey: ['disks', 'orphan', vm?.account_id, vm?.region_id],
    queryFn: () =>
      apiFetch<VMDisk[]>(
        `/api/v1/disks?account_id=${encodeURIComponent(vm!.account_id)}&region_id=${encodeURIComponent(vm!.region_id)}&orphan_only=true&page=1&page_size=100`,
      ),
    enabled: Boolean(vm && canWrite && activeTab === 'disks'),
  });

  const unboundEipsQuery = useQuery({
    queryKey: ['eips', 'unbound', vm?.account_id, vm?.region_id],
    queryFn: () =>
      apiFetch<VMEip[]>(
        `/api/v1/eips?account_id=${encodeURIComponent(vm!.account_id)}&region_id=${encodeURIComponent(vm!.region_id)}&bind_status=unbound&page=1&page_size=100`,
      ),
    enabled: Boolean(vm && canWrite && activeTab === 'network'),
  });

  const availableSgsQuery = useQuery({
    queryKey: ['security-groups', vm?.account_id, vm?.region_id],
    queryFn: () =>
      apiFetch<VMSecurityGroup[]>(
        `/api/v1/security-groups?account_id=${encodeURIComponent(vm!.account_id)}&region_id=${encodeURIComponent(vm!.region_id)}&page=1&page_size=100`,
      ),
    enabled: Boolean(vm && canWrite && activeTab === 'security_groups' && sgEditing),
  });

  const reportResourceSuccess = useCallback(
    (message: string) => {
      notify({ tone: 'success', title: '操作成功', message });
    },
    [notify],
  );

  const addPendingResourceKey = useCallback((key: string): boolean => {
    if (pendingResourceKeysRef.current.has(key)) {
      return false;
    }
    pendingResourceKeysRef.current.add(key);
    setPendingResourceKeys((prev) => {
      const next = new Set(prev);
      next.add(key);
      return next;
    });
    return true;
  }, []);

  const removePendingResourceKey = useCallback((key: string) => {
    pendingResourceKeysRef.current.delete(key);
    setPendingResourceKeys((prev) => {
      if (!prev.has(key)) return prev;
      const next = new Set(prev);
      next.delete(key);
      return next;
    });
  }, []);

  const { mutate: mutateResource } = useMutation({
    mutationFn: async ({ task }: { key: string; task: () => Promise<unknown> }) => task(),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ['vm', id] });
      void queryClient.invalidateQueries({ queryKey: ['vms'] });
      void queryClient.invalidateQueries({ queryKey: ['disks'] });
      void queryClient.invalidateQueries({ queryKey: ['eips'] });
      void queryClient.invalidateQueries({ queryKey: ['snapshots'] });
      void queryClient.invalidateQueries({ queryKey: ['dashboard'] });
    },
    onError: (err) => {
      const msg = err instanceof ApiError ? err.message : err instanceof Error ? err.message : '关联资源操作失败';
      notify({
        tone: 'danger',
        title: '关联资源操作失败',
        message: msg,
      });
      if (err instanceof ApiError && err.code === 'OPERATION_IN_PROGRESS') {
        void queryClient.invalidateQueries({ queryKey: ['operations', 'global'] });
      }
    },
    onSettled: (_data, _err, variables) => {
      removePendingResourceKey(variables.key);
    },
  });

  const runResourceAction = useCallback(
    (key: string, task: () => Promise<unknown>) => {
      if (!addPendingResourceKey(key)) {
        return;
      }
      mutateResource({ key, task });
    },
    [addPendingResourceKey, mutateResource],
  );

  const replaceIpMutation = useMutation({
    mutationFn: ({ vmId, releaseOld }: { vmId: string; releaseOld: boolean; hadOldIp: boolean }) =>
      apiFetch<ReplaceVMPublicIPResponse>(
        `/api/v1/vms/${encodeURIComponent(vmId)}/replace-public-ip`,
        {
          method: 'POST',
          json: { release_old: releaseOld },
        },
      ),
    onSuccess: (res, variables) => {
      setReplaceIpModalOpen(false);
      const hasOldIp = Boolean(res.old_ip || variables.hadOldIp);
      const ipSummary = res.old_ip ? `${res.old_ip} → ${res.new_ip}` : res.new_ip;
      const warning = res.release_warning?.trim();
      notify({
        tone: warning ? 'warning' : 'success',
        title: hasOldIp ? '公网 IP 已更换' : '公网 IP 已分配',
        message: warning ? `${ipSummary} · ${warning}` : ipSummary,
      });
      void queryClient.invalidateQueries({ queryKey: ['vm', id] });
      if (variables.vmId !== id) {
        void queryClient.invalidateQueries({ queryKey: ['vm', variables.vmId] });
      }
      void queryClient.invalidateQueries({ queryKey: ['vms'] });
      void queryClient.invalidateQueries({ queryKey: ['eips'] });
      void queryClient.invalidateQueries({ queryKey: ['dashboard', 'summary'] });
    },
    onError: (err) => {
      if (err instanceof ApiError && err.code === 'OPERATION_IN_PROGRESS') {
        void queryClient.invalidateQueries({ queryKey: ['operations', 'global'] });
      }
    },
    onSettled: () => {
      removePendingResourceKey('replace-public-ip');
    },
  });
  const resetReplaceIpMutation = replaceIpMutation.reset;

  useEffect(() => {
    setMoreMenuOpen(false);
    setReplaceIpModalOpen(false);
    setReleaseOldEip(true);
    setEditingSg(null);
    resetReplaceIpMutation();
  }, [id, resetReplaceIpMutation]);

  useEffect(() => {
    if (!moreMenuOpen) return;
    const handleMouseDown = (event: MouseEvent) => {
      if (!moreMenuContainerRef.current?.contains(event.target as Node)) {
        setMoreMenuOpen(false);
      }
    };
    const handleKeyDown = (event: KeyboardEvent) => {
      if (isImeComposing(event)) return;
      if (event.key === 'Escape') {
        event.preventDefault();
        event.stopPropagation();
        setMoreMenuOpen(false);
        moreMenuTriggerRef.current?.focus();
      }
    };
    document.addEventListener('mousedown', handleMouseDown);
    document.addEventListener('keydown', handleKeyDown);
    return () => {
      document.removeEventListener('mousedown', handleMouseDown);
      document.removeEventListener('keydown', handleKeyDown);
    };
  }, [moreMenuOpen]);

  const handleMoreMenuKeyDown = useCallback(
    (event: ReactKeyboardEvent<HTMLDivElement>) => {
      if (isImeComposing(event)) return;
      const items = Array.from(
        event.currentTarget.querySelectorAll<HTMLButtonElement>('[role="menuitem"]:not([disabled])'),
      );
      if (items.length === 0) return;
      const currentIdx = items.indexOf(document.activeElement as HTMLButtonElement);
      let nextIdx = -1;
      switch (event.key) {
        case 'ArrowDown':
          nextIdx = currentIdx < 0 ? 0 : (currentIdx + 1) % items.length;
          break;
        case 'ArrowUp':
          nextIdx = currentIdx < 0 ? items.length - 1 : (currentIdx - 1 + items.length) % items.length;
          break;
        case 'Home':
          nextIdx = 0;
          break;
        case 'End':
          nextIdx = items.length - 1;
          break;
        default:
          return;
      }
      event.preventDefault();
      items[nextIdx]?.focus();
    },
    [],
  );

  const vmSecurityGroupItems = useMemo(
    () => (vm ? vm.security_groups.map((sg) => toSecurityGroupItem(sg, vm)) : []),
    [vm],
  );

  const getCap = useCallback(
    (key: CapabilityKey) => {
      if (!vm) return { supported: false, reason: '加载中' };
      return vm.capabilities?.[key] ?? capabilities.check(vm.provider, key);
    },
    [vm, capabilities],
  );

  const tabs = useMemo(() => {
    const diskCount = vm?.disks?.length ?? 0;
    const eipCount = vm?.eips?.length ?? 0;
    const sgCount = vm?.security_groups?.length ?? 0;
    const tagCount = Object.keys(vm?.tags ?? {}).filter((k) => !isSystemInternalTag(k)).length;
    const opCount = vm?.recent_operations?.length ?? 0;
    return [
      { id: 'overview' as const, label: '概览与监控', count: undefined },
      { id: 'disks' as const, label: '云盘', count: diskCount },
      { id: 'network' as const, label: '网络与弹性 IP', count: eipCount > 0 ? eipCount : undefined },
      { id: 'security_groups' as const, label: '安全组', count: sgCount },
      { id: 'tags' as const, label: '标签', count: tagCount },
      { id: 'operations' as const, label: '操作记录', count: opCount },
    ];
  }, [vm]);

  const openResizeDraft = useCallback((disk: VMDisk) => {
    setSnapshotDraft(null);
    setResizeDraft({ disk, sizeGb: String(disk.size_gb + 20) });
    setActiveTab('disks');
  }, []);

  const openSnapshotDraft = useCallback((disk: VMDisk) => {
    setResizeDraft(null);
    setSnapshotDraft({
      disk,
      name: `${disk.name || formatResourceId(disk.external_id)}-snap`,
      description: '',
    });
    setActiveTab('disks');
  }, []);

  const handleDetachDisk = useCallback(
    (disk: VMDisk) => {
      runResourceAction(`detach-disk:${disk.id}`, async () => {
        await apiFetch(`/api/v1/disks/${encodeURIComponent(disk.id)}/detach`, { method: 'POST', json: {} });
        reportResourceSuccess(`云盘 ${formatResourceId(disk.external_id)} 已卸载`);
      });
    },
    [runResourceAction, reportResourceSuccess],
  );

  if (authLoading || vmQuery.isLoading) {
    return (
      <>
        <TopBar title="云主机详情" subtitle={undefined} backTo="/instances" backLabel="云主机" />
        <PageBody>
          <KpiSkeleton count={4} />
          <div className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden">
            <TableSkeleton rows={5} columns={4} />
          </div>
        </PageBody>
      </>
    );
  }

  if (deletedVmName && (vmQuery.isError || !vm)) {
    return (
      <>
        <TopBar title={deletedVmName} subtitle="已销毁" backTo="/instances" backLabel="云主机" />
        <PageBody>
          <div
            role="status"
            aria-label="实例销毁完成"
            className="rounded-[12px] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-xs)] p-5 text-[13px] text-[var(--color-ink)] flex flex-wrap items-center justify-between gap-4"
          >
            <div className="flex items-center gap-2.5">
              <StatusPill state="running" label="成功" />
              <span>实例已销毁并移出列表</span>
            </div>
            <Link
              to="/instances"
              className="inline-flex items-center h-8 px-3 rounded-[8px] bg-[var(--color-cta)] text-[var(--color-accent-ink)] text-[12px] font-medium no-underline"
            >
              返回云主机列表
            </Link>
          </div>
        </PageBody>
      </>
    );
  }

  if (vmQuery.isError || !vm) {
    return (
      <>
        <TopBar title="云主机详情" subtitle="加载失败" backTo="/instances" backLabel="云主机" />
        <PageBody>
          <section className="rounded-[12px] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-xs)] overflow-hidden">
            <ErrorState
              variant="block"
              message={`加载云主机详情失败：${
                vmQuery.error instanceof ApiError ? vmQuery.error.message : '实例不存在或无访问权限'
              }`}
              onRetry={() => void vmQuery.refetch()}
            />
            <div className="px-6 py-3 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex justify-center">
              <Link
                to="/instances"
                className="text-[12px] font-medium text-[var(--color-ink)] hover:underline no-underline"
              >
                返回云主机列表
              </Link>
            </div>
          </section>
        </PageBody>
      </>
    );
  }

  const vmStatus = mapVmStatus(vm.status, vm.metadata);
  const normalizedStatus = vm.status.trim().toLowerCase();
  const isRunning = normalizedStatus === 'running';
  const isStopped = normalizedStatus === 'stopped';
  const tagEntries = Object.entries(vm.tags ?? {}).filter(([k]) => !isSystemInternalTag(k));

  const startStopCap = getCap('start_stop');
  const changeConfigCap = getCap('change_config');
  const rebuildCap = getCap('rebuild_root');
  const deployCap = getCap('deploy_vm');
  const renameCap = getCap('update_vm_name');
  const saveImageCap = getCap('save_image');
  const deleteCap = getCap('delete_vm');
  const eipCap = getCap('eip');
  const primaryPublicIp = vm.public_ips[0] ?? '';
  const isReplacingIp = pendingResourceKeys.has('replace-public-ip');
  const isAssociatingEip = pendingResourceKeys.has('assoc-eip');
  const isDissociatingAnyEip = Array.from(pendingResourceKeys).some((key) =>
    key.startsWith('dissoc-eip:'),
  );
  const isAnyEipBusy = isReplacingIp || isAssociatingEip || isDissociatingAnyEip;

  const polledOp = opPollQuery.data;
  const activeGlobalOp = activeOpsByVmId[vm.id];
  const activeLocalOp =
    !hasGlobalTracker && activeOperationId && !opPollQuery.isError
      ? polledOp
        ? !isTerminalOpStatus(polledOp.status)
          ? polledOp
          : undefined
        : acceptedLocalOp?.id === activeOperationId
          ? acceptedLocalOp
          : undefined
      : undefined;
  const activeOp = activeGlobalOp ?? activeLocalOp;
  const activeOpAction = activeOp?.action.trim().toLowerCase();

  const lifecycleLockReason = getVmScopeLockReason('lifecycle', vm.status, activeOp);
  const deleteLockReason = getVmScopeLockReason('delete', vm.status, activeOp);
  const publicIpLockReason = getVmScopeLockReason('public_ip', vm.status, activeOp);
  const sgBindLockReason = getVmScopeLockReason('security_group_bind', vm.status, activeOp);
  const tagsLockReason = getVmScopeLockReason('tags', vm.status, activeOp);
  const diskLockReason = getVmScopeLockReason('disk', vm.status, activeOp);

  const lifecycleLocked = Boolean(lifecycleLockReason) || powerMutation.isPending;
  const lifecycleTooltip =
    lifecycleLockReason ?? (powerMutation.isPending ? '提交中' : undefined);
  const deleteLocked = Boolean(deleteLockReason) || powerMutation.isPending;
  const deleteTooltip = deleteLockReason ?? (powerMutation.isPending ? '提交中' : undefined);
  const isPublicIpLocked = Boolean(publicIpLockReason);
  const isSgBindLocked = Boolean(sgBindLockReason);
  const isTagsLocked = Boolean(tagsLockReason);
  const isDiskLocked = Boolean(diskLockReason);

  const isStartLoading =
    (powerMutation.isPending && powerMutation.variables?.action === 'start') ||
    activeOpAction === 'start_vm';
  const isStopLoading = activeOpAction === 'stop_vm';
  const isRebootLoading =
    (powerMutation.isPending && powerMutation.variables?.action === 'reboot') ||
    activeOpAction === 'reboot_vm';
  const isChangeConfigLoading = activeOpAction === 'change_config';
  const isRebuildLoading = activeOpAction === 'rebuild_root';
  const isDeployLoading = activeOpAction === 'deploy_vm';
  const isRenameLoading = activeOpAction === 'update_vm_name';
  const isSaveImageLoading = activeOpAction === 'save_image';
  const isDeleteLoading = activeOpAction === 'delete_vm';
  const isMoreActionRunning =
    activeOpAction === 'deploy_vm' ||
    activeOpAction === 'update_vm_name' ||
    activeOpAction === 'save_image' ||
    activeOpAction === 'delete_vm';

  const triggerPowerAction = (action: 'start' | 'reboot') => {
    if (lifecycleLocked) return;
    powerMutation.mutate({ action });
  };
  const openReplaceIpModal = () => {
    if (!canWrite || !eipCap.supported || isPublicIpLocked || isAnyEipBusy) return;
    resetReplaceIpMutation();
    setReleaseOldEip(true);
    setReplaceIpModalOpen(true);
  };
  const handleConfirmReplaceIp = (e: FormEvent) => {
    e.preventDefault();
    if (
      isPublicIpLocked ||
      isAssociatingEip ||
      isDissociatingAnyEip ||
      !addPendingResourceKey('replace-public-ip')
    ) {
      return;
    }
    replaceIpMutation.mutate({
      vmId: vm.id,
      releaseOld: releaseOldEip,
      hadOldIp: Boolean(primaryPublicIp),
    });
  };
  const getTabId = (tabId: DetailTabId) => `${tabIdPrefix}-tab-${tabId}`;
  const activeTabId = getTabId(activeTab);
  const tabPanelId = `${tabIdPrefix}-tabpanel`;

  const formattedExternalId = formatResourceId(vm.external_id);
  const topBarSubtitle =
    vm.name && formattedExternalId && vm.name.trim().toLowerCase() !== formattedExternalId.toLowerCase()
      ? formattedExternalId
      : undefined;

  return (
    <>
      <TopBar
        title={vm.name || formattedExternalId}
        subtitle={topBarSubtitle}
        backTo="/instances"
        backLabel="云主机"
        actions={
          <>
            <StatusPill state={vmStatus.state} label={vmStatus.label} />
            <RefreshButton
              isFetching={vmQuery.isFetching}
              onRefresh={() =>
                Promise.all([
                  vmQuery.refetch(),
                  queryClient.invalidateQueries({ queryKey: ['vm-metrics', id] }),
                ])
              }
            />
            {canWrite && (
              <Button
                tone="primary"
                size="md"
                onClick={() => navigate(`/ssh?vmId=${encodeURIComponent(vm.id)}`)}
              >
                <Terminal size={14} strokeWidth={1.5} aria-hidden="true" />
                <span>打开终端</span>
              </Button>
            )}
          </>
        }
      />

      {/* Unified White Sticky Secondary Bar below TopBar: 6 Tabs (Left) + Primary Actions & 更多操作 Menu (Right) */}
      <div className="sticky top-14 z-10 bg-[var(--color-surface)] border-b border-[var(--color-border)] px-6 xl:px-8 shrink-0">
        <div className="w-full max-w-[1440px] mx-auto min-h-12 flex flex-wrap items-center justify-between gap-4">
          <div
            role="tablist"
            aria-label="实例详情标签页"
            className="flex flex-nowrap overflow-x-auto max-w-full items-center gap-6"
          >
            {tabs.map((tab) => {
              const active = activeTab === tab.id;
              return (
                <button
                  key={tab.id}
                  id={getTabId(tab.id)}
                  type="button"
                  role="tab"
                  aria-selected={active}
                  aria-controls={tabPanelId}
                  tabIndex={active ? 0 : -1}
                  onClick={() => setActiveTab(tab.id)}
                  onKeyDown={(e) => handleTabListKeyDown(e, DETAIL_TAB_IDS, activeTab, setActiveTab)}
                  className={[
                    'relative h-12 inline-flex items-center gap-1.5 text-[13px] font-medium cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] whitespace-nowrap shrink-0',
                    active
                      ? "text-[var(--color-ink)] after:content-[''] after:absolute after:inset-x-0 after:bottom-0 after:border-b-2 after:border-[var(--color-ink)] forced-colors:after:border-[Highlight]"
                      : 'text-[var(--color-ink-secondary)] hover:text-[var(--color-ink)]',
                  ].join(' ')}
                >
                  <span>{tab.label}</span>
                  {tab.count !== undefined && (
                    <span
                      className={[
                        'font-mono text-[12px] font-medium tabular-nums leading-4',
                        active ? 'text-[var(--color-ink)]' : 'text-[var(--color-ink-muted)]',
                      ].join(' ')}
                    >
                      {tab.count}
                    </span>
                  )}
                </button>
              );
            })}
          </div>

          {canWrite && (
            <div className="flex flex-wrap items-center gap-2 py-1">
              {isStopped && (
                <CapabilityAction
                  size="sm"
                  supported={startStopCap.supported}
                  reason={startStopCap.reason}
                  disabledReason={isStartLoading ? undefined : lifecycleTooltip}
                  label="开机"
                  disabled={lifecycleLocked}
                  loading={isStartLoading}
                  onClick={() => triggerPowerAction('start')}
                />
              )}
              {isRunning && (
                <>
                  <CapabilityAction
                    size="sm"
                    supported={startStopCap.supported}
                    reason={startStopCap.reason}
                    disabledReason={isStopLoading ? undefined : lifecycleTooltip}
                    label="关机"
                    disabled={lifecycleLocked}
                    loading={isStopLoading}
                    onClick={() => setActiveModal('stop')}
                  />
                  <CapabilityAction
                    size="sm"
                    supported={startStopCap.supported}
                    reason={startStopCap.reason}
                    disabledReason={isRebootLoading ? undefined : lifecycleTooltip}
                    label="重启"
                    disabled={lifecycleLocked}
                    loading={isRebootLoading}
                    onClick={() => triggerPowerAction('reboot')}
                  />
                </>
              )}

              <CapabilityAction
                size="sm"
                supported={changeConfigCap.supported}
                reason={changeConfigCap.reason}
                disabledReason={isChangeConfigLoading ? undefined : lifecycleTooltip}
                label="改配"
                disabled={lifecycleLocked}
                loading={isChangeConfigLoading}
                onClick={() => setActiveModal('change_config')}
              />
              <CapabilityAction
                size="sm"
                supported={rebuildCap.supported}
                reason={rebuildCap.reason}
                disabledReason={isRebuildLoading ? undefined : lifecycleTooltip}
                label="重装系统"
                disabled={lifecycleLocked}
                loading={isRebuildLoading}
                onClick={() => setActiveModal('rebuild_root')}
              />

              <div ref={moreMenuContainerRef} className="relative">
                <Button
                  ref={moreMenuTriggerRef}
                  tone="secondary"
                  size="sm"
                  aria-busy={isMoreActionRunning || undefined}
                  aria-haspopup="menu"
                  aria-expanded={moreMenuOpen}
                  aria-controls={moreMenuOpen ? moreMenuId : undefined}
                  onClick={() => setMoreMenuOpen((prev) => !prev)}
                >
                  {isMoreActionRunning && (
                    <Loader2
                      size={14}
                      strokeWidth={1.5}
                      className="animate-spin shrink-0"
                      aria-hidden="true"
                    />
                  )}
                  <span>更多操作</span>
                  <ChevronDown size={14} strokeWidth={1.5} aria-hidden="true" />
                </Button>

                {moreMenuOpen && (
                  <div
                    id={moreMenuId}
                    role="menu"
                    aria-label="更多操作"
                    onKeyDown={handleMoreMenuKeyDown}
                    className="cloudex-overlay-enter absolute right-0 top-full mt-1.5 z-30 rounded-[10px] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-md)] p-1.5 min-w-[180px] flex flex-col gap-0.5"
                  >
                    <MoreActionMenuItem
                      supported={deployCap.supported}
                      reason={deployCap.reason}
                      disabledReason={isDeployLoading ? undefined : lifecycleTooltip}
                      label="在线改密/注入公钥"
                      locked={lifecycleLocked}
                      loading={isDeployLoading}
                      onClick={() => {
                        setMoreMenuOpen(false);
                        setActiveModal('deploy');
                      }}
                    />
                    <MoreActionMenuItem
                      supported={renameCap.supported}
                      reason={renameCap.reason}
                      disabledReason={isRenameLoading ? undefined : lifecycleTooltip}
                      label="云端改名"
                      locked={lifecycleLocked}
                      loading={isRenameLoading}
                      onClick={() => {
                        setMoreMenuOpen(false);
                        setActiveModal('rename');
                      }}
                    />
                    <MoreActionMenuItem
                      supported={saveImageCap.supported}
                      reason={saveImageCap.reason}
                      disabledReason={isSaveImageLoading ? undefined : lifecycleTooltip}
                      label="保存镜像"
                      locked={lifecycleLocked}
                      loading={isSaveImageLoading}
                      onClick={() => {
                        setMoreMenuOpen(false);
                        setActiveModal('save_image');
                      }}
                    />
                    <div role="separator" className="my-1 border-t border-[var(--color-border)]" />
                    <MoreActionMenuItem
                      tone="danger"
                      supported={deleteCap.supported}
                      reason={deleteCap.reason}
                      disabledReason={isDeleteLoading ? undefined : deleteTooltip}
                      label="销毁"
                      locked={deleteLocked}
                      loading={isDeleteLoading}
                      onClick={() => {
                        setMoreMenuOpen(false);
                        setActiveModal('delete');
                      }}
                    />
                  </div>
                )}
              </div>
            </div>
          )}
        </div>
      </div>

      {/* Main Content */}
      <PageBody>
        <div
          id={tabPanelId}
          role="tabpanel"
          aria-labelledby={activeTabId}
          className="flex flex-col gap-5"
        >
        {/* TAB 1: Overview & Monitoring */}
        {activeTab === 'overview' && (
          <>
            {/* 4-Cell Spec Bar */}
            {(() => {
              const specSummaryText = `${vm.instance_type || '—'} (${vm.vcpu} vCPU / ${formatMemoryGiB(vm.memory_mb)})`;
              const osSummaryText = formatOsName(vm.os_name, vm.os_type, vm.image_id);
              const formattedImageId = formatResourceId(vm.image_id);
              const showImageSubline =
                Boolean(formattedImageId) &&
                formattedImageId.toLowerCase() !== osSummaryText.trim().toLowerCase();
              const primaryPrivateIp = vm.private_ips[0] ?? '';
              const ipSummaryTitle = `${primaryPrivateIp || '—'} / ${primaryPublicIp || '仅内网'}`;
              const regionZoneText = vm.region_id
                ? `${vm.region_id} / ${formatZoneLabel(vm.region_id, vm.zone_id)}`
                : formatRegionZone(vm.region_id, vm.zone_id);
              const totalDiskGb = vm.disks.reduce(
                (sum, disk) => sum + (Number.isFinite(disk.size_gb) ? disk.size_gb : 0),
                0,
              );
              const sgSummaryText =
                vm.security_groups.length > 0
                  ? vm.security_groups
                      .map((sg) => sg.name || formatResourceId(sg.external_id))
                      .join(', ')
                  : vm.security_group_ids.map((sgId) => formatResourceId(sgId)).join(', ') || '—';

              return (
                <>
                  <section
                    aria-label="实例核心规格摘要"
                    className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0"
                  >
                    <div className="px-4 py-3 border-b lg:border-b-0 sm:border-r border-[var(--color-border)] flex flex-col gap-0.5 min-w-0">
                      <span className="text-[12px] text-[var(--color-ink-muted)]">规格 vCPU/内存</span>
                      <span
                        className="font-mono text-[13px] font-medium text-[var(--color-ink)] break-words"
                        title={vm.instance_type || '—'}
                      >
                        {vm.instance_type || '—'}
                      </span>
                      <span
                        className="text-[12px] text-[var(--color-ink-secondary)] tabular-nums"
                        title={specSummaryText}
                      >
                        {vm.vcpu} vCPU · {formatMemoryGiB(vm.memory_mb)}
                      </span>
                    </div>

                    <div className="px-4 py-3 border-b lg:border-b-0 lg:border-r border-[var(--color-border)] flex flex-col gap-0.5 min-w-0">
                      <span className="text-[12px] text-[var(--color-ink-muted)]">系统</span>
                      <span
                        className="text-[13px] font-medium text-[var(--color-ink)] break-words"
                        title={osSummaryText}
                      >
                        {osSummaryText}
                      </span>
                      {showImageSubline && (
                        <span
                          className="font-mono text-[11px] text-[var(--color-ink-muted)] truncate"
                          title={vm.image_id}
                        >
                          {formattedImageId}
                        </span>
                      )}
                    </div>

                    <div className="px-4 py-3 border-b sm:border-b-0 sm:border-r border-[var(--color-border)] flex flex-col gap-0.5 min-w-0">
                      <span className="text-[12px] text-[var(--color-ink-muted)]">内网/公网 IP</span>
                      <div
                        className="flex flex-col gap-0.5 min-w-0 font-mono text-[12px] leading-[18px] font-medium text-[var(--color-ink)] tabular-nums"
                        title={ipSummaryTitle}
                      >
                        <div className="inline-flex items-center gap-1.5 min-w-0 max-w-full">
                          <span className="text-[11px] font-sans font-normal px-1.5 py-0.5 rounded-[4px] bg-[var(--color-surface-subtle)] text-[var(--color-ink-muted)] shrink-0 leading-none">
                            内网
                          </span>
                          <span className="truncate min-w-0" title={primaryPrivateIp || '—'}>
                            {primaryPrivateIp || '—'}
                          </span>
                          {primaryPrivateIp && (
                            <CopyIdButton value={primaryPrivateIp} label="内网 IP" />
                          )}
                        </div>
                        <div className="inline-flex items-center gap-1.5 min-w-0 max-w-full">
                          <span className="text-[11px] font-sans font-normal px-1.5 py-0.5 rounded-[4px] bg-[var(--color-surface-subtle)] text-[var(--color-ink-muted)] shrink-0 leading-none">
                            公网
                          </span>
                          <span
                            className={[
                              'truncate min-w-0',
                              primaryPublicIp ? 'text-[var(--color-ink)]' : 'text-[var(--color-ink-muted)] font-normal',
                            ].join(' ')}
                            title={primaryPublicIp || '仅内网'}
                          >
                            {primaryPublicIp || '仅内网'}
                          </span>
                          {primaryPublicIp && (
                            <CopyIdButton value={primaryPublicIp} label="公网 IP" />
                          )}
                          {canWrite && eipCap.supported && (
                            <button
                              type="button"
                              disabled={isPublicIpLocked || isAnyEipBusy}
                              aria-busy={isReplacingIp || undefined}
                              title={
                                isReplacingIp
                                  ? undefined
                                  : (publicIpLockReason ??
                                    (isAnyEipBusy ? '弹性 IP 变更执行中，请等待完成' : undefined))
                              }
                              aria-haspopup="dialog"
                              aria-expanded={replaceIpModalOpen}
                              onClick={openReplaceIpModal}
                              className="inline-flex items-center gap-1 text-[11px] font-sans font-normal text-[var(--color-ink-muted)] hover:text-[var(--color-ink)] underline cursor-pointer shrink-0 disabled:opacity-45 disabled:cursor-not-allowed disabled:no-underline"
                            >
                              {isReplacingIp && (
                                <Loader2
                                  size={14}
                                  strokeWidth={1.5}
                                  className="animate-spin shrink-0"
                                  aria-hidden="true"
                                />
                              )}
                              <span>{primaryPublicIp ? '更换' : '分配'}</span>
                            </button>
                          )}
                        </div>
                      </div>
                    </div>

                    <div className="px-4 py-3 flex flex-col gap-0.5 min-w-0">
                      <span className="text-[12px] text-[var(--color-ink-muted)]">区域/可用区</span>
                      <span
                        className="font-mono text-[13px] font-medium text-[var(--color-ink)] tabular-nums break-words"
                        title={regionZoneText}
                      >
                        {regionZoneText}
                      </span>
                    </div>
                  </section>

                  {/* Asymmetric 336px + 1fr Grid */}
                  <div className="grid grid-cols-1 xl:grid-cols-[336px_minmax(0,1fr)] gap-4 items-stretch">
                    {/* Left: Basic Info Card (Identity, Lifecycle & Compact Associated Resource Links) */}
                    <section className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0 h-full flex flex-col">
                      <div className="min-h-[52px] px-5 py-2.5 border-b border-[var(--color-border)] flex items-center justify-between gap-2">
                        <h2 className="text-[14px] font-medium text-[var(--color-ink)]">基本信息</h2>
                        <ProviderMark provider={vm.provider} label={providerLabel(vm.provider)} />
                      </div>

                      <div className="px-5 py-1 divide-y divide-[var(--color-border)] text-[12px]">
                        <div className="py-2.5 flex items-start justify-between gap-3">
                          <span className="text-[var(--color-ink-muted)] shrink-0 whitespace-nowrap">实例 ID</span>
                          <span className="inline-flex items-center justify-end gap-1.5 font-mono text-[var(--color-ink)] font-medium min-w-0">
                            <span className="break-words text-right min-w-0" title={vm.external_id}>
                              {formattedExternalId}
                            </span>
                            <CopyIdButton value={vm.external_id} label="实例 ID" />
                          </span>
                        </div>

                        <div className="py-2.5 flex items-start justify-between gap-3">
                          <span className="text-[var(--color-ink-muted)] shrink-0 whitespace-nowrap">云账号</span>
                          <span
                            className="font-mono text-[var(--color-ink)] font-medium break-words text-right min-w-0"
                            title={vm.account_name || vm.account_id}
                          >
                            {vm.account_name || vm.account_id}
                          </span>
                        </div>

                        <div className="py-2.5 flex items-center justify-between gap-3">
                          <span className="text-[var(--color-ink-muted)] shrink-0 whitespace-nowrap">计费方式</span>
                          <span className="text-[var(--color-ink)] min-w-0 break-words text-right">
                            {vm.billing_type === 'prepaid' ? '包年包月' : '按量计费'}
                          </span>
                        </div>

                        <div className="py-2.5 flex items-center justify-between gap-3">
                          <span className="text-[var(--color-ink-muted)] shrink-0 whitespace-nowrap">启动时间</span>
                          <span
                            className="font-mono text-[var(--color-ink-muted)] tabular-nums min-w-0 break-words text-right"
                            title={formatDateTime(vm.launched_at)}
                          >
                            {formatDateTime(vm.launched_at)}
                          </span>
                        </div>

                        <div className="py-2.5 flex items-center justify-between gap-3">
                          <span className="text-[var(--color-ink-muted)] shrink-0 whitespace-nowrap">最近同步</span>
                          <span
                            className="font-mono text-[var(--color-ink-muted)] tabular-nums min-w-0 break-words text-right"
                            title={vm.synced_at ? formatDateTime(vm.synced_at) : undefined}
                          >
                            {formatRelativeTime(vm.synced_at)}
                          </span>
                        </div>

                        <div className="py-2.5 flex items-center justify-between gap-3">
                          <span className="text-[var(--color-ink-muted)] shrink-0 whitespace-nowrap">云盘</span>
                          <div className="flex items-center justify-end gap-1.5 min-w-0">
                            <span className="font-mono text-[var(--color-ink)] font-medium tabular-nums text-right min-w-0">
                              {vm.disks.length > 0 ? `${vm.disks.length} 块 · ${totalDiskGb} GiB` : '暂无'}
                            </span>
                            <button
                              type="button"
                              onClick={() => setActiveTab('disks')}
                              className="text-[11px] text-[var(--color-ink-muted)] hover:text-[var(--color-ink)] underline cursor-pointer shrink-0"
                            >
                              管理
                            </button>
                          </div>
                        </div>

                        <div className="py-2.5 flex items-start justify-between gap-3">
                          <span className="text-[var(--color-ink-muted)] shrink-0 whitespace-nowrap">安全组</span>
                          <div className="flex items-center justify-end gap-1.5 min-w-0">
                            <button
                              type="button"
                              onClick={() => setActiveTab('security_groups')}
                              title={sgSummaryText}
                              className="font-mono text-[var(--color-ink)] font-medium underline decoration-[var(--color-border-strong)] underline-offset-2 hover:decoration-[var(--color-ink)] break-words min-w-0 cursor-pointer text-right"
                            >
                              {sgSummaryText}
                            </button>
                            {canWrite && vm.security_groups.length > 0 && (
                              <button
                                type="button"
                                aria-label="编辑安全组规则"
                                aria-haspopup="dialog"
                                aria-expanded={Boolean(editingSg)}
                                onClick={() => setEditingSg(vmSecurityGroupItems[0])}
                                className="text-[11px] text-[var(--color-ink-muted)] hover:text-[var(--color-ink)] underline cursor-pointer shrink-0"
                              >
                                编辑
                              </button>
                            )}
                          </div>
                        </div>

                        <div className="py-2.5 flex items-start justify-between gap-3">
                          <span className="text-[var(--color-ink-muted)] shrink-0 whitespace-nowrap mt-0.5">
                            标签
                          </span>
                          <div className="flex flex-wrap items-center justify-end gap-1 min-w-0">
                            {tagEntries.length === 0 ? (
                              <span className="text-[var(--color-ink-muted)]">无</span>
                            ) : (
                              tagEntries.map(([k, v]) => {
                                const tagText = v ? `${k}=${v}` : k;
                                return (
                                  <span
                                    key={k}
                                    title={tagText}
                                    className="inline-flex items-center min-h-5 px-1.5 py-0.5 rounded-[4px] bg-[var(--color-surface-subtle)] border border-[var(--color-border)] font-mono text-[11px] text-[var(--color-ink-secondary)] max-w-full break-all"
                                  >
                                    {tagText}
                                  </span>
                                );
                              })
                            )}
                            {canWrite && (
                              <button
                                type="button"
                                disabled={isTagsLocked}
                                title={tagsLockReason}
                                onClick={() => setActiveModal('tags')}
                                className="ml-1 text-[11px] text-[var(--color-ink-muted)] hover:text-[var(--color-ink)] underline cursor-pointer shrink-0 disabled:opacity-45 disabled:cursor-not-allowed disabled:no-underline"
                              >
                                编辑
                              </button>
                            )}
                          </div>
                        </div>
                      </div>
                    </section>

                    {/* Right Column: MetricsPanel (Single Visual Focal Point; Disks owned exclusively by Tab 2) */}
                    <div className="min-w-0 h-full">
                      <MetricsPanel vmId={vm.id} provider={vm.provider} />
                    </div>
                  </div>
                </>
              );
            })()}
          </>
        )}

        {/* TAB 2: Disks */}
        {activeTab === 'disks' && (
          <section className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0">
            <div className="px-5 py-3.5 border-b border-[var(--color-border)] flex flex-wrap items-center justify-between gap-3">
              <h2 className="text-[14px] font-medium text-[var(--color-ink)] tabular-nums">
                云盘管理 ({vm.disks.length})
              </h2>

              {canWrite && (
                (() => {
                  const isAttachingDisk = pendingResourceKeys.has('attach-disk');
                  return (
                    <div className="flex flex-wrap items-center gap-2">
                      <Select
                        ariaLabel="选择可挂载云盘"
                        size="sm"
                        value={attachDiskId}
                        disabled={isDiskLocked || isAttachingDisk}
                        onChange={setAttachDiskId}
                        options={[
                          { value: '', label: '选择未挂载云盘' },
                          ...(orphanDisksQuery.data ?? []).map((d) => ({
                            value: d.id,
                            label: `${d.name || formatResourceId(d.external_id)} (${d.size_gb} GiB · ${d.disk_type})`,
                          })),
                        ]}
                        className="min-w-[200px] max-w-[320px]"
                      />
                      <Button
                        tone="primary"
                        size="sm"
                        disabled={!attachDiskId || isDiskLocked || isAttachingDisk}
                        title={isAttachingDisk ? undefined : diskLockReason}
                        loading={isAttachingDisk}
                        onClick={() => {
                          if (!attachDiskId || isDiskLocked || isAttachingDisk) return;
                          runResourceAction('attach-disk', async () => {
                            await apiFetch(`/api/v1/disks/${encodeURIComponent(attachDiskId)}/attach`, {
                              method: 'POST',
                              json: { vm_id: vm.id },
                            });
                            setAttachDiskId('');
                            reportResourceSuccess('云盘挂载成功');
                          });
                        }}
                      >
                        挂载云盘
                      </Button>
                    </div>
                  );
                })()
              )}
            </div>

            <DisksTable
              disks={vm.disks}
              canWrite={canWrite}
              isScopeLocked={isDiskLocked}
              lockReason={diskLockReason}
              pendingResourceKeys={pendingResourceKeys}
              onResize={openResizeDraft}
              onSnapshot={openSnapshotDraft}
              onDetach={handleDetachDisk}
            />

            {resizeDraft && (
              (() => {
                const isResizingDraft = pendingResourceKeys.has(`resize-disk:${resizeDraft.disk.id}`);
                const diskId = resizeDraft.disk.id;
                return (
                  <div className="p-4 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex flex-col gap-2">
                    <div className="flex flex-wrap items-end gap-3">
                      <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
                        <span title={resizeDraft.disk.external_id}>
                          扩容 {formatResourceId(resizeDraft.disk.external_id)} 目标容量 (GiB)
                        </span>
                        <Input
                          size="sm"
                          type="number"
                          min={resizeDraft.disk.size_gb + 1}
                          value={resizeDraft.sizeGb}
                          disabled={isResizingDraft || isDiskLocked}
                          onChange={(e) =>
                            setResizeDraft((prev) =>
                              prev ? { ...prev, sizeGb: e.target.value, error: null } : null,
                            )
                          }
                          className="w-40 font-mono"
                        />
                      </label>
                      <Button
                        tone="primary"
                        size="sm"
                        disabled={isDiskLocked || isResizingDraft}
                        title={isResizingDraft ? undefined : diskLockReason}
                        loading={isResizingDraft}
                        onClick={() => {
                          if (isDiskLocked || isResizingDraft) return;
                          const target = Number.parseInt(resizeDraft.sizeGb, 10);
                          if (!Number.isFinite(target) || target <= resizeDraft.disk.size_gb) {
                            setResizeDraft((prev) =>
                              prev
                                ? {
                                    ...prev,
                                    error: `目标容量必须大于当前容量 (${prev.disk.size_gb} GiB)`,
                                  }
                                : null,
                            );
                            return;
                          }
                          runResourceAction(`resize-disk:${diskId}`, async () => {
                            await apiFetch(`/api/v1/disks/${encodeURIComponent(diskId)}/resize`, {
                              method: 'POST',
                              json: { size_gb: target },
                            });
                            setResizeDraft((prev) => (prev?.disk.id === diskId ? null : prev));
                            reportResourceSuccess(`云盘已扩容至 ${target} GiB`);
                          });
                        }}
                      >
                        确认扩容
                      </Button>
                      <Button
                        tone="secondary"
                        size="sm"
                        disabled={isResizingDraft}
                        onClick={() => setResizeDraft(null)}
                      >
                        取消
                      </Button>
                    </div>
                    {resizeDraft.error && (
                      <div
                        role="alert"
                        className="text-[12px] text-[var(--color-status-danger)]"
                      >
                        {resizeDraft.error}
                      </div>
                    )}
                  </div>
                );
              })()
            )}

            {snapshotDraft && (
              (() => {
                const isSnapshottingDraft = pendingResourceKeys.has(`snapshot-disk:${snapshotDraft.disk.id}`);
                const diskId = snapshotDraft.disk.id;
                return (
                  <div className="p-4 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex flex-wrap items-end gap-3">
                    <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
                      <span title={snapshotDraft.disk.external_id}>
                        快照名称 ({formatResourceId(snapshotDraft.disk.external_id)})
                      </span>
                      <Input
                        size="sm"
                        type="text"
                        value={snapshotDraft.name}
                        disabled={isSnapshottingDraft || isDiskLocked}
                        onChange={(e) =>
                          setSnapshotDraft((prev) => (prev ? { ...prev, name: e.target.value } : null))
                        }
                        className="w-56 font-mono"
                      />
                    </label>
                    <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
                      <span>描述（可选）</span>
                      <Input
                        size="sm"
                        type="text"
                        value={snapshotDraft.description}
                        disabled={isSnapshottingDraft || isDiskLocked}
                        onChange={(e) =>
                          setSnapshotDraft((prev) =>
                            prev ? { ...prev, description: e.target.value } : null,
                          )
                        }
                        className="w-56"
                      />
                    </label>
                    <Button
                      tone="primary"
                      size="sm"
                      disabled={!snapshotDraft.name.trim() || isDiskLocked || isSnapshottingDraft}
                      title={isSnapshottingDraft ? undefined : diskLockReason}
                      loading={isSnapshottingDraft}
                      onClick={() => {
                        if (!snapshotDraft.name.trim() || isDiskLocked || isSnapshottingDraft) return;
                        runResourceAction(`snapshot-disk:${diskId}`, async () => {
                          await apiFetch('/api/v1/snapshots', {
                            method: 'POST',
                            json: {
                              disk_id: diskId,
                              name: snapshotDraft.name.trim(),
                              description: snapshotDraft.description.trim(),
                            },
                          });
                          setSnapshotDraft((prev) => (prev?.disk.id === diskId ? null : prev));
                          reportResourceSuccess('磁盘快照创建已提交');
                        });
                      }}
                    >
                      创建快照
                    </Button>
                    <Button
                      tone="secondary"
                      size="sm"
                      disabled={isSnapshottingDraft}
                      onClick={() => setSnapshotDraft(null)}
                    >
                      取消
                    </Button>
                  </div>
                );
              })()
            )}
          </section>
        )}

        {/* TAB 3: Network & Elastic IP */}
        {activeTab === 'network' && (
          <div className="flex flex-col gap-4">
            <section className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0">
              <div className="px-4 py-3 border-b lg:border-b-0 sm:border-r border-[var(--color-border)] flex flex-col gap-0.5 min-w-0">
                <div className="text-[12px] text-[var(--color-ink-muted)]">所属 VPC</div>
                <div
                  className="font-mono text-[13px] font-medium text-[var(--color-ink)] break-words"
                  title={vm.vpc_external_id}
                >
                  {formatResourceId(vm.vpc_external_id) || '—'}
                </div>
              </div>
              <div className="px-4 py-3 border-b lg:border-b-0 lg:border-r border-[var(--color-border)] flex flex-col gap-0.5 min-w-0">
                <div className="text-[12px] text-[var(--color-ink-muted)]">所属子网</div>
                <div
                  className="font-mono text-[13px] font-medium text-[var(--color-ink)] break-words"
                  title={vm.subnet_external_id}
                >
                  {formatResourceId(vm.subnet_external_id) || '—'}
                </div>
              </div>
              <div className="px-4 py-3 border-b sm:border-b-0 sm:border-r border-[var(--color-border)] flex flex-col gap-0.5 min-w-0">
                <div className="text-[12px] text-[var(--color-ink-muted)]">内网 IP</div>
                <div className="inline-flex items-center gap-1.5 min-w-0 max-w-full font-mono text-[13px] font-medium text-[var(--color-ink)] tabular-nums">
                  <span className="break-words min-w-0" title={vm.private_ips.join(', ')}>
                    {vm.private_ips.length > 0 ? vm.private_ips.join(', ') : '—'}
                  </span>
                  {vm.private_ips.length > 0 && (
                    <CopyIdButton value={vm.private_ips.join(', ')} label="内网 IP" />
                  )}
                </div>
              </div>
              <div className="px-4 py-3 flex flex-col gap-0.5 min-w-0">
                <div className="text-[12px] text-[var(--color-ink-muted)]">公网 IP</div>
                <div className="inline-flex items-center gap-1.5 min-w-0 max-w-full font-mono text-[13px] font-medium text-[var(--color-ink)] tabular-nums">
                  <span
                    className={[
                      'break-words min-w-0',
                      vm.public_ips.length === 0 ? 'text-[var(--color-ink-muted)] font-normal' : '',
                    ].join(' ')}
                    title={vm.public_ips.length > 0 ? vm.public_ips.join(', ') : '仅内网'}
                  >
                    {vm.public_ips.length > 0 ? vm.public_ips.join(', ') : '仅内网'}
                  </span>
                  {vm.public_ips.length > 0 && (
                    <CopyIdButton value={vm.public_ips.join(', ')} label="公网 IP" />
                  )}
                </div>
              </div>
            </section>

            <section className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0">
              <div className="px-5 py-3.5 border-b border-[var(--color-border)] flex flex-wrap items-center justify-between gap-3">
                <h2 className="text-[14px] font-medium text-[var(--color-ink)] tabular-nums">
                  已绑定弹性公网 IP ({vm.eips.length})
                </h2>

                {canWrite && (
                  <div className="flex flex-wrap items-center gap-2">
                    <Select
                      ariaLabel="选择未绑定弹性 IP"
                      size="sm"
                      value={bindEipId}
                      disabled={isPublicIpLocked || isReplacingIp || isAssociatingEip}
                      onChange={setBindEipId}
                      options={[
                        { value: '', label: '选择未绑定弹性 IP' },
                        ...(unboundEipsQuery.data ?? []).map((ep) => ({
                          value: ep.id,
                          label: `${ep.ip_address} (${ep.name || formatResourceId(ep.external_id)})`,
                        })),
                      ]}
                      className="min-w-[200px] max-w-[320px]"
                    />
                    <Button
                      tone="primary"
                      size="sm"
                      disabled={!bindEipId || isPublicIpLocked || isReplacingIp || isAssociatingEip}
                      title={isAssociatingEip ? undefined : publicIpLockReason}
                      loading={isAssociatingEip}
                      onClick={() => {
                        if (!bindEipId || isPublicIpLocked || isReplacingIp || isAssociatingEip) {
                          return;
                        }
                        runResourceAction('assoc-eip', async () => {
                          await apiFetch(`/api/v1/eips/${encodeURIComponent(bindEipId)}/associate`, {
                            method: 'POST',
                            json: { vm_id: vm.id },
                          });
                          setBindEipId('');
                          reportResourceSuccess('弹性 IP 绑定成功');
                        });
                      }}
                    >
                      绑定弹性 IP
                    </Button>
                  </div>
                )}
              </div>

              {vm.eips.length === 0 ? (
                <EmptyState
                  compact
                  icon={Globe}
                  title="未绑定弹性 IP"
                  description={canWrite ? '可从上方选择未绑定的弹性公网 IP 进行绑定' : undefined}
                />
              ) : (
                <div
                  className="overflow-x-auto"
                  tabIndex={0}
                  role="region"
                  aria-label="已绑定弹性公网 IP 列表"
                >
                  <table className="w-full border-collapse">
                    <thead>
                      <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)] text-left text-[12px] font-medium text-[var(--color-ink-muted)]">
                        <th scope="col" className="py-2.5 px-4">EIP ID / 名称</th>
                        <th scope="col" className="py-2.5 px-4">公网 IP</th>
                        <th scope="col" className="py-2.5 px-4">带宽 / 计费</th>
                        <th scope="col" className="py-2.5 px-4">状态</th>
                        {canWrite && <th scope="col" className="py-2.5 px-4 text-right">操作</th>}
                      </tr>
                    </thead>
                    <tbody>
                      {vm.eips.map((ep) => {
                        const eipStatus = mapEipStatus(ep.bind_status, ep.status);
                        const { primary: eipPrimary, secondary: eipSecondary } =
                          splitResourceNameAndId(ep.name, ep.external_id);
                        return (
                          <tr key={ep.id} className="border-b last:border-b-0 border-[var(--color-border)] text-[13px] hover:bg-[var(--color-surface-subtle)] transition-colors duration-150 ease-[var(--ease-out)]">
                            <td className="py-3 px-4 font-mono whitespace-nowrap">
                              <div title={ep.name || ep.external_id}>{eipPrimary}</div>
                              {eipSecondary && (
                                <div
                                  className="text-[12px] tabular-nums text-[var(--color-ink-muted)]"
                                  title={ep.external_id}
                                >
                                  {eipSecondary}
                                </div>
                              )}
                            </td>
                            <td className="py-3 px-4 font-mono tabular-nums whitespace-nowrap">
                              {ep.ip_address}
                            </td>
                            <td className="py-3 px-4 text-[12px] text-[var(--color-ink)] whitespace-nowrap">
                              按机型规格 / 按流量
                            </td>
                            <td className="py-3 px-4 whitespace-nowrap">
                              <StatusPill state={eipStatus.state} label={eipStatus.label} />
                            </td>
                            {canWrite && (
                              <td className="py-3 px-4 text-right whitespace-nowrap">
                                {(() => {
                                  const isDissociating = pendingResourceKeys.has(`dissoc-eip:${ep.id}`);
                                  return (
                                    <Button
                                      tone="secondary"
                                      size="xs"
                                      disabled={
                                        isPublicIpLocked ||
                                        isReplacingIp ||
                                        isAssociatingEip ||
                                        isDissociating
                                      }
                                      title={isDissociating ? undefined : publicIpLockReason}
                                      loading={isDissociating}
                                      onClick={() => {
                                        if (
                                          isPublicIpLocked ||
                                          isReplacingIp ||
                                          isAssociatingEip ||
                                          isDissociating
                                        ) {
                                          return;
                                        }
                                        runResourceAction(`dissoc-eip:${ep.id}`, async () => {
                                          await apiFetch(`/api/v1/eips/${encodeURIComponent(ep.id)}/dissociate`, {
                                            method: 'POST',
                                            json: {},
                                          });
                                          reportResourceSuccess(`弹性 IP ${ep.ip_address} 已解绑`);
                                        });
                                      }}
                                    >
                                      解绑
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
          </div>
        )}

        {/* TAB 4: Security Groups */}
        {activeTab === 'security_groups' && (
          (() => {
            const isBindingSg = pendingResourceKeys.has('sg-bind');
            return (
          <div className="flex flex-col gap-4">
            <section className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0">
              <div className="px-5 py-3.5 border-b border-[var(--color-border)] flex flex-wrap items-center justify-between gap-3">
                <h2 className="text-[14px] font-medium text-[var(--color-ink)] tabular-nums">
                  关联安全组 ({vm.security_groups.length})
                </h2>
                {canWrite && (
                  <Button
                    tone="secondary"
                    size="sm"
                    disabled={isSgBindLocked || isBindingSg}
                    title={isBindingSg ? undefined : sgBindLockReason}
                    onClick={() => {
                      if (!sgEditing) {
                        setSelectedSgExternalIds(vm.security_groups.map((s) => s.external_id));
                      }
                      setSgEditing((prev) => !prev);
                    }}
                  >
                    {sgEditing ? '取消编辑' : '调整绑定安全组'}
                  </Button>
                )}
              </div>

              {sgEditing && canWrite && (
                <div className="p-4 border-b border-[var(--color-border)] bg-[var(--color-ground)] flex flex-col gap-3">
                  {(vm.provider === 'azure' || vm.provider === 'aws') && (
                    <div className="text-[12px] text-[var(--color-ink-secondary)]">
                      {vm.provider === 'azure'
                        ? 'Azure 限绑 1 个 NSG'
                        : 'AWS 至少保留 1 个安全组'}
                    </div>
                  )}
                  <div className="grid grid-cols-1 md:grid-cols-2 gap-2 max-h-[200px] overflow-y-auto overscroll-contain p-1 -m-1">
                    {(availableSgsQuery.data ?? []).map((sg) => {
                      const checked = selectedSgExternalIds.includes(sg.external_id);
                      const { primary: sgPrimary, secondary: sgSecondary } =
                        splitResourceNameAndId(sg.name, sg.external_id);
                      return (
                        <label
                          key={sg.id}
                          className="rounded-[6px] border border-[var(--color-border)] bg-[var(--color-surface)] px-3 py-2 flex items-center gap-2 text-[12px] cursor-pointer"
                        >
                          <input
                            type="checkbox"
                            checked={checked}
                            disabled={isSgBindLocked || isBindingSg}
                            onChange={(e) => {
                              if (vm.provider === 'azure') {
                                setSelectedSgExternalIds(e.target.checked ? [sg.external_id] : []);
                              } else {
                                setSelectedSgExternalIds((prev) =>
                                  e.target.checked
                                    ? [...prev, sg.external_id]
                                    : prev.filter((item) => item !== sg.external_id),
                                );
                              }
                            }}
                            className="accent-[var(--color-ink)]"
                          />
                          <span
                            className="font-mono font-medium text-[var(--color-ink)] truncate"
                            title={sg.name || sg.external_id}
                          >
                            {sgPrimary}
                          </span>
                          {sgSecondary && (
                            <span
                              className="font-mono text-[11px] tabular-nums text-[var(--color-ink-muted)] truncate"
                              title={sg.external_id}
                            >
                              {sgSecondary}
                            </span>
                          )}
                        </label>
                      );
                    })}
                  </div>
                  <div className="flex items-center gap-2">
                    <Button
                      tone="primary"
                      size="sm"
                      disabled={
                        isSgBindLocked ||
                        isBindingSg ||
                        (vm.provider === 'azure' && selectedSgExternalIds.length !== 1) ||
                        (vm.provider === 'aws' && selectedSgExternalIds.length === 0)
                      }
                      title={isBindingSg ? undefined : sgBindLockReason}
                      loading={isBindingSg}
                      onClick={() => {
                        if (isSgBindLocked || isBindingSg) return;
                        runResourceAction('sg-bind', async () => {
                          await apiFetch(`/api/v1/vms/${encodeURIComponent(vm.id)}/security-groups`, {
                            method: 'PUT',
                            json: { security_group_external_ids: selectedSgExternalIds },
                          });
                          setSgEditing(false);
                          reportResourceSuccess('实例安全组绑定已更新');
                        });
                      }}
                    >
                      保存安全组绑定
                    </Button>
                  </div>
                </div>
              )}

              {vm.security_groups.length === 0 ? (
                <EmptyState
                  compact
                  icon={Shield}
                  title="暂无安全组"
                  description={canWrite ? '可点击上方「调整绑定安全组」为实例关联安全组' : undefined}
                />
              ) : (
                <div className="divide-y divide-[var(--color-border)]">
                  {vm.security_groups.map((sg) => {
                    const { primary: sgPrimary, secondary: sgSecondary } = splitResourceNameAndId(
                      sg.name,
                      sg.external_id,
                    );
                    const sgMetaLine = [sgSecondary, sg.description?.trim()]
                      .filter(Boolean)
                      .join(' · ');
                    return (
                    <div key={sg.id} className="p-5 flex flex-col gap-3">
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <div>
                          <div
                            className="font-mono text-[13px] font-semibold text-[var(--color-ink)]"
                            title={sg.name || sg.external_id}
                          >
                            {sgPrimary}
                          </div>
                          {sgMetaLine && (
                            <div
                              className="font-mono text-[12px] tabular-nums text-[var(--color-ink-muted)]"
                              title={sg.external_id}
                            >
                              {sgMetaLine}
                            </div>
                          )}
                        </div>
                        <div className="flex items-center gap-2.5 shrink-0">
                          <span className="font-mono text-[12px] tabular-nums text-[var(--color-ink-muted)]">
                            {(sg.rules ?? []).length} 条规则
                          </span>
                          {canWrite && (
                            <Button
                              tone="secondary"
                              size="sm"
                              aria-haspopup="dialog"
                              aria-expanded={editingSg?.id === sg.id}
                              onClick={() => {
                                const mapped = vmSecurityGroupItems.find((item) => item.id === sg.id);
                                setEditingSg(mapped ?? toSecurityGroupItem(sg, vm));
                              }}
                            >
                              编辑规则
                            </Button>
                          )}
                        </div>
                      </div>

                      {(sg.rules ?? []).length > 0 && (
                        <div
                          className="overflow-x-auto rounded-[8px] border border-[var(--color-border)]"
                          tabIndex={0}
                          role="region"
                          aria-label={`${sg.name || formatResourceId(sg.external_id)} 安全组规则列表`}
                        >
                          <table className="w-full border-collapse">
                            <thead>
                              <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)] text-left text-[12px] font-medium text-[var(--color-ink-muted)]">
                                <th scope="col" className="py-2.5 px-4">方向</th>
                                <th scope="col" className="py-2.5 px-4">动作</th>
                                <th scope="col" className="py-2.5 px-4">协议 / 端口</th>
                                <th scope="col" className="py-2.5 px-4">源/目的 CIDR</th>
                                <th scope="col" className="py-2.5 px-4">优先级</th>
                                <th scope="col" className="py-2.5 px-4">备注</th>
                              </tr>
                            </thead>
                            <tbody>
                              {[...(sg.rules ?? [])]
                                .sort((a, b) => {
                                  const dirA =
                                    normalizeDirection(a.direction ?? '') === 'ingress' ? 0 : 1;
                                  const dirB =
                                    normalizeDirection(b.direction ?? '') === 'ingress' ? 0 : 1;
                                  if (dirA !== dirB) return dirA - dirB;
                                  const prioA = Number(a.priority);
                                  const prioB = Number(b.priority);
                                  const safeA = Number.isFinite(prioA)
                                    ? prioA
                                    : Number.MAX_SAFE_INTEGER;
                                  const safeB = Number.isFinite(prioB)
                                    ? prioB
                                    : Number.MAX_SAFE_INTEGER;
                                  return safeA - safeB;
                                })
                                .map((rule, idx) => {
                                const actionNorm = (rule.action ?? '').trim().toLowerCase();
                                const isAllow = actionNorm === 'allow' || actionNorm === 'accept';
                                const isDeny =
                                  actionNorm === 'deny' ||
                                  actionNorm === 'drop' ||
                                  actionNorm === 'reject';
                                const protoNorm = (rule.protocol ?? '').trim().toLowerCase();
                                const isAllProto = protoNorm === 'any' || protoNorm === 'all';
                                const portsTrimmed = (rule.ports ?? '').trim();
                                const protoPortsLabel = isAllProto
                                  ? !portsTrimmed || portsTrimmed === '*' || portsTrimmed.toLowerCase() === 'all'
                                    ? '全部'
                                    : `全部:${portsTrimmed}`
                                  : `${rule.protocol || '—'}:${portsTrimmed || '全部'}`;
                                return (
                                  <tr
                                    key={rule.id || `${sg.id}-${idx}`}
                                    className="border-b last:border-b-0 border-[var(--color-border)] text-[12px] hover:bg-[var(--color-surface-subtle)] transition-colors duration-150 ease-[var(--ease-out)]"
                                  >
                                    <td className="py-3 px-4 font-sans">
                                      {formatSgDirection(rule.direction)}
                                    </td>
                                    <td className="py-3 px-4">
                                      <span
                                        title={rule.action}
                                        className={[
                                          'inline-flex items-center px-1.5 py-0.5 rounded-[4px] border text-[12px] font-medium whitespace-nowrap',
                                          isAllow
                                            ? 'bg-[var(--color-status-running-bg)] border-[var(--color-status-running-border)] text-[var(--color-status-running)]'
                                            : isDeny
                                              ? 'bg-[var(--color-status-danger-bg)] border-[var(--color-status-danger-border)] text-[var(--color-status-danger)]'
                                              : 'bg-[var(--color-surface-subtle)] border-[var(--color-border)] text-[var(--color-ink-secondary)] font-mono',
                                        ].join(' ')}
                                      >
                                        {isAllow ? '允许' : isDeny ? '拒绝' : rule.action}
                                      </span>
                                    </td>
                                    <td className="py-3 px-3 font-mono tabular-nums break-all">
                                      {protoPortsLabel}
                                    </td>
                                    <td className="py-3 px-3 font-mono tabular-nums break-all">{rule.cidr}</td>
                                    <td className="py-3 px-3 font-mono tabular-nums whitespace-nowrap">{rule.priority}</td>
                                    <td className="py-3 px-3 text-[var(--color-ink-muted)] break-words max-w-[240px]">
                                      {rule.description || '—'}
                                    </td>
                                  </tr>
                                );
                              })}
                            </tbody>
                          </table>
                        </div>
                      )}
                    </div>
                    );
                  })}
                </div>
              )}
            </section>
          </div>
            );
          })()
        )}

        {/* TAB 5: Tags */}
        {activeTab === 'tags' && (
          <section className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0">
            <div className="px-5 py-3.5 border-b border-[var(--color-border)] flex items-center justify-between gap-3">
              <h2 className="text-[14px] font-medium text-[var(--color-ink)] tabular-nums">
                云端标签 ({tagEntries.length})
              </h2>
              {canWrite && (
                <Button
                  tone="secondary"
                  size="sm"
                  disabled={isTagsLocked}
                  title={tagsLockReason}
                  onClick={() => setActiveModal('tags')}
                >
                  <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
                  <span>编辑标签</span>
                </Button>
              )}
            </div>
            {tagEntries.length === 0 ? (
              <EmptyState
                compact
                icon={Tag}
                title="暂无标签"
                description={canWrite ? '点击右上角「编辑标签」为当前实例配置云端标签' : undefined}
              />
            ) : (
              <div
                className="overflow-x-auto"
                tabIndex={0}
                role="region"
                aria-label="云端标签列表"
              >
                <table className="w-full border-collapse">
                  <thead>
                    <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)] text-left text-[12px] font-medium text-[var(--color-ink-muted)]">
                      <th scope="col" className="py-2.5 px-4">标签键 (Key)</th>
                      <th scope="col" className="py-2.5 px-4">标签值 (Value)</th>
                    </tr>
                  </thead>
                  <tbody>
                    {tagEntries.map(([k, v]) => (
                      <tr key={k} className="border-b last:border-b-0 border-[var(--color-border)] text-[13px] hover:bg-[var(--color-surface-subtle)] transition-colors duration-150 ease-[var(--ease-out)]">
                        <td className="py-3 px-4 font-mono font-medium break-all">{k}</td>
                        <td className="py-3 px-4 font-mono text-[var(--color-ink-secondary)] break-all">
                          {v || '—'}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </section>
        )}

        {/* TAB 6: Operations History */}
        {activeTab === 'operations' && (
          <section className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0">
            <div className="px-5 py-3.5 border-b border-[var(--color-border)] flex items-center justify-between">
              <h2 className="text-[14px] font-medium text-[var(--color-ink)] tabular-nums">
                最近操作记录 ({vm.recent_operations.length})
              </h2>
            </div>
            {vm.recent_operations.length === 0 ? (
              <EmptyState compact icon={History} title="暂无操作记录" />
            ) : (
              <div
                className="overflow-x-auto"
                tabIndex={0}
                role="region"
                aria-label="最近操作记录列表"
              >
                <table className="w-full border-collapse">
                  <thead>
                    <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)] text-left text-[12px] font-medium text-[var(--color-ink-muted)]">
                      <th scope="col" className="py-2.5 px-4">操作类型</th>
                      <th scope="col" className="py-2.5 px-4">状态</th>
                      <th scope="col" className="py-2.5 px-4">发起人</th>
                      <th scope="col" className="py-2.5 px-4">开始时间</th>
                      <th scope="col" className="py-2.5 px-4">完成时间</th>
                      <th scope="col" className="py-2.5 px-4">错误信息</th>
                    </tr>
                  </thead>
                  <tbody>
                    {vm.recent_operations.map((op) => {
                      const st = mapOperationStatus(op.status);
                      return (
                        <tr key={op.id} className="border-b last:border-b-0 border-[var(--color-border)] text-[12px] hover:bg-[var(--color-surface-subtle)] transition-colors duration-150 ease-[var(--ease-out)]">
                          <td className="py-3 px-4 font-medium text-[var(--color-ink)]">
                            {formatActionLabel(op.action)}
                          </td>
                          <td className="py-3 px-4">
                            <StatusPill state={st.state} label={st.label} />
                          </td>
                          <td className="py-3 px-4 font-mono text-[var(--color-ink-secondary)]">
                            {op.username || '—'}
                          </td>
                          <td className="py-3 px-3 font-mono tabular-nums whitespace-nowrap text-[var(--color-ink-muted)]">
                            {formatDateTime(op.started_at)}
                          </td>
                          <td className="py-3 px-3 font-mono tabular-nums whitespace-nowrap text-[var(--color-ink-muted)]">
                            {formatDateTime(op.finished_at)}
                          </td>
                          <td
                            className="py-3 px-3 text-[var(--color-status-danger)] max-w-[300px] whitespace-normal break-words"
                            title={op.error_message || undefined}
                          >
                            {op.error_message || '—'}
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
        </div>
      </PageBody>

      <VmActionModals
        vm={vm}
        activeModal={activeModal}
        onClose={() => setActiveModal(null)}
        onOperationAccepted={handleOperationAccepted}
        onSyncCompleted={handleSyncCompleted}
      />

      <ReplacePublicIpModal
        open={canWrite && replaceIpModalOpen}
        primaryPublicIp={primaryPublicIp}
        hasBoundEip={vm.eips.length > 0}
        releaseOldEip={releaseOldEip}
        isActionLocked={isPublicIpLocked}
        isPending={isReplacingIp}
        errorMessage={
          replaceIpMutation.isError
            ? replaceIpMutation.error instanceof ApiError
              ? replaceIpMutation.error.message
              : replaceIpMutation.error instanceof Error && replaceIpMutation.error.message
                ? replaceIpMutation.error.message
                : primaryPublicIp
                  ? '更换公网 IP 失败'
                  : '分配公网 IP 失败'
            : null
        }
        onReleaseOldChange={setReleaseOldEip}
        onClose={() => {
          if (!isReplacingIp) setReplaceIpModalOpen(false);
        }}
        onSubmit={handleConfirmReplaceIp}
      />

      <SecurityGroupRuleDrawer
        sg={editingSg}
        canWrite={canWrite}
        switcherGroups={vmSecurityGroupItems.length > 1 ? vmSecurityGroupItems : undefined}
        onSelectGroup={(group) => setEditingSg(group)}
        onClose={() => setEditingSg(null)}
        onSaved={(updated) => {
          const name = updated.name || formatResourceId(updated.external_id);
          setEditingSg(updated);
          notify({
            tone: 'success',
            title: '安全组规则已保存',
            message: `${name} · 共 ${updated.rules.length} 条`,
          });
          void queryClient.invalidateQueries({ queryKey: ['vm', id] });
          if (vm.id !== id) {
            void queryClient.invalidateQueries({ queryKey: ['vm', vm.id] });
          }
          void queryClient.invalidateQueries({ queryKey: ['security-groups'] });
          void queryClient.invalidateQueries({ queryKey: ['security-group', updated.id] });
        }}
      />
    </>
  );
}

function MoreActionMenuItem({
  supported,
  label,
  reason,
  disabledReason,
  tone = 'default',
  locked = false,
  loading = false,
  onClick,
}: {
  supported: boolean;
  label: string;
  reason?: string;
  disabledReason?: string;
  tone?: 'default' | 'danger';
  locked?: boolean;
  loading?: boolean;
  onClick: () => void;
}) {
  const isDisabled = !supported || locked || loading;
  const unsupportedReason = !supported ? reason : undefined;
  const tooltipTitle =
    unsupportedReason ?? (loading ? undefined : locked ? disabledReason : undefined);

  return (
    <button
      type="button"
      role="menuitem"
      disabled={isDisabled}
      aria-busy={loading || undefined}
      aria-description={tooltipTitle}
      data-supported={supported ? 'yes' : 'no'}
      title={tooltipTitle}
      onClick={isDisabled ? undefined : onClick}
      className={[
        'w-full px-2.5 py-2 rounded-[6px] text-left text-[13px] leading-4 flex items-center gap-2 transition-colors duration-150 ease-[var(--ease-out)] whitespace-nowrap',
        loading
          ? tone === 'danger'
            ? 'bg-[var(--color-status-danger-bg)]/60 text-[var(--color-status-danger)] font-medium cursor-not-allowed'
            : 'bg-[var(--color-surface-subtle)] text-[var(--color-ink)] font-medium cursor-not-allowed'
          : isDisabled
            ? 'text-[var(--color-ink-muted)] opacity-60 cursor-not-allowed'
            : tone === 'danger'
              ? 'text-[var(--color-status-danger)] hover:bg-[var(--color-status-danger-bg)] font-medium cursor-pointer'
              : 'text-[var(--color-ink)] hover:bg-[var(--color-surface-subtle)] cursor-pointer',
      ].join(' ')}
    >
      {loading && (
        <Loader2
          size={14}
          strokeWidth={1.5}
          className="animate-spin shrink-0"
          aria-hidden="true"
        />
      )}
      <span>{label}</span>
    </button>
  );
}

/** Confirmation modal for one-click allocating or replacing a VM's public IP. */
function ReplacePublicIpModal({
  open,
  primaryPublicIp,
  hasBoundEip,
  releaseOldEip,
  isActionLocked,
  isPending,
  errorMessage,
  onReleaseOldChange,
  onClose,
  onSubmit,
}: {
  open: boolean;
  primaryPublicIp: string;
  hasBoundEip: boolean;
  releaseOldEip: boolean;
  isActionLocked: boolean;
  isPending: boolean;
  errorMessage: string | null;
  onReleaseOldChange: (checked: boolean) => void;
  onClose: () => void;
  onSubmit: (e: FormEvent) => void;
}) {
  const isReplace = Boolean(primaryPublicIp);

  return (
    <ModalDialog
      open={open}
      title={isReplace ? '更换公网 IP' : '分配公网 IP'}
      isPending={isPending}
      maxWidthClass="max-w-[440px]"
      onClose={onClose}
      footer={
        <>
          <Button tone="secondary" size="md" disabled={isPending} onClick={onClose}>
            取消
          </Button>
          <Button
            tone="primary"
            size="md"
            type="submit"
            form="replace-public-ip-form"
            disabled={isActionLocked}
            loading={isPending}
          >
            {isReplace ? '确认更换' : '确认分配'}
          </Button>
        </>
      }
    >
      <form id="replace-public-ip-form" onSubmit={onSubmit} className="flex flex-col gap-3">
        {isReplace && (
          <div className="rounded-[6px] border border-[var(--color-border)] bg-[var(--color-ground)] px-3 py-2 flex items-center justify-between gap-3 text-[12px]">
            <span className="text-[var(--color-ink-muted)] shrink-0">当前公网 IP</span>
            <span
              className="font-mono font-medium text-[var(--color-ink)] tabular-nums truncate"
              title={primaryPublicIp}
            >
              {primaryPublicIp}
            </span>
          </div>
        )}

        <div className="rounded-[6px] border border-[var(--color-status-warning-border)] bg-[var(--color-status-warning-bg)] px-3 py-2 text-[12px] text-[var(--color-status-warning)]">
          {isReplace ? '更换后将中断当前 SSH 或公网连接' : '将为当前实例分配并绑定新公网 IP'}
        </div>

        {hasBoundEip && (
          <label
            className={[
              'flex items-center gap-2 text-[12px] text-[var(--color-ink)]',
              isPending ? 'opacity-60 cursor-not-allowed' : 'cursor-pointer',
            ].join(' ')}
          >
            <input
              type="checkbox"
              checked={releaseOldEip}
              disabled={isPending}
              onChange={(e) => onReleaseOldChange(e.target.checked)}
              className="h-4 w-4 rounded-[4px] border-[var(--color-border-strong)] accent-[var(--color-ink)] shrink-0"
            />
            <span>同时释放旧弹性 IP（避免闲置计费）</span>
          </label>
        )}

        {errorMessage && (
          <div
            role="alert"
            className="rounded-[6px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-3 py-2 text-[12px] text-[var(--color-status-danger)]"
          >
            {errorMessage}
          </div>
        )}
      </form>
    </ModalDialog>
  );
}

function DisksTable({
  disks,
  canWrite,
  isScopeLocked,
  lockReason,
  pendingResourceKeys,
  onResize,
  onSnapshot,
  onDetach,
}: {
  disks: VMDisk[];
  canWrite: boolean;
  isScopeLocked: boolean;
  lockReason?: string;
  pendingResourceKeys: Set<string>;
  onResize: (disk: VMDisk) => void;
  onSnapshot: (disk: VMDisk) => void;
  onDetach: (disk: VMDisk) => void;
}) {
  if (disks.length === 0) {
    return <EmptyState compact icon={HardDrive} title="暂无已挂载云盘" />;
  }

  return (
    <div
      className="overflow-x-auto"
      tabIndex={0}
      role="region"
      aria-label="已挂载云盘列表"
    >
      <table className="w-full border-collapse">
        <thead>
          <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)] text-left text-[12px] font-medium text-[var(--color-ink-muted)]">
            <th scope="col" className="py-2.5 px-3 whitespace-nowrap">云盘</th>
            <th scope="col" className="py-2.5 px-3 whitespace-nowrap">规格 / 容量</th>
            <th scope="col" className="py-2.5 px-3 whitespace-nowrap">状态</th>
            <th scope="col" className="py-2.5 px-3 whitespace-nowrap">属性</th>
            {canWrite && <th scope="col" className="py-2.5 px-3 text-right whitespace-nowrap">操作</th>}
          </tr>
        </thead>
        <tbody>
          {disks.map((disk) => {
            const diskStatus = mapDiskStatus(disk, true);
            const { primary: diskPrimary, secondary: diskSecondary } = splitResourceNameAndId(
              disk.name,
              disk.external_id,
            );
            const isDetaching = pendingResourceKeys.has(`detach-disk:${disk.id}`);
            const isResizing = pendingResourceKeys.has(`resize-disk:${disk.id}`);
            const isSnapshotting = pendingResourceKeys.has(`snapshot-disk:${disk.id}`);
            const isRowPending = isDetaching || isResizing || isSnapshotting;
            const isDiskRowLocked = isScopeLocked || isRowPending;
            const buttonTitle = isRowPending ? undefined : lockReason;
            return (
              <tr
                key={disk.id}
                className="border-b last:border-b-0 border-[var(--color-border)] text-[13px] hover:bg-[var(--color-surface-subtle)] transition-colors duration-150 ease-[var(--ease-out)]"
              >
                <td className="py-3 px-3">
                  <div className="max-w-[220px] xl:max-w-[280px] whitespace-normal break-words">
                    <div className="flex items-center gap-1.5 flex-wrap">
                      <span
                        className="font-mono font-medium text-[var(--color-ink)]"
                        title={disk.name || disk.external_id}
                      >
                        {diskPrimary}
                      </span>
                      <span className="inline-flex items-center h-5 px-1.5 rounded-[4px] bg-[var(--color-surface-subtle)] border border-[var(--color-border)] text-[12px] text-[var(--color-ink-secondary)] shrink-0 whitespace-nowrap">
                        {disk.is_system ? '系统盘' : '数据盘'}
                      </span>
                    </div>
                    {diskSecondary && (
                      <div
                        className="mt-0.5 font-mono text-[12px] tabular-nums text-[var(--color-ink-muted)]"
                        title={disk.external_id}
                      >
                        {diskSecondary}
                      </div>
                    )}
                  </div>
                </td>
                <td className="py-3 px-3 whitespace-nowrap">
                  <div className="font-mono text-[12px] font-medium text-[var(--color-ink)] tabular-nums">
                    {disk.size_gb} GiB
                    {disk.disk_type ? (
                      <span className="ml-1.5 font-normal text-[var(--color-ink-secondary)]">
                        {disk.disk_type}
                      </span>
                    ) : null}
                  </div>
                  <div className="mt-0.5 font-mono text-[12px] text-[var(--color-ink-muted)] tabular-nums">
                    {disk.iops > 0 ? `${disk.iops.toLocaleString()} IOPS` : '标准性能'}
                  </div>
                </td>
                <td className="py-3 px-3 whitespace-nowrap">
                  <StatusPill state={diskStatus.state} label={diskStatus.label} />
                </td>
                <td className="py-3 px-3 text-[12px] text-[var(--color-ink-secondary)] whitespace-nowrap">
                  {disk.delete_with_instance ? '随实例释放' : '保留云盘'}
                </td>
                {canWrite && (
                  <td className="py-3 px-3 text-right whitespace-nowrap">
                    <div className="inline-flex items-center gap-1">
                      <Button
                        tone="secondary"
                        size="xs"
                        disabled={isDiskRowLocked}
                        title={buttonTitle}
                        loading={isResizing}
                        onClick={() => onResize(disk)}
                      >
                        扩容
                      </Button>
                      <Button
                        tone="secondary"
                        size="xs"
                        disabled={isDiskRowLocked}
                        title={buttonTitle}
                        loading={isSnapshotting}
                        onClick={() => onSnapshot(disk)}
                      >
                        快照
                      </Button>
                      {!disk.is_system && (
                        <Button
                          tone="danger"
                          size="xs"
                          disabled={isDiskRowLocked}
                          title={buttonTitle}
                          loading={isDetaching}
                          onClick={() => onDetach(disk)}
                        >
                          卸载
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
  );
}
