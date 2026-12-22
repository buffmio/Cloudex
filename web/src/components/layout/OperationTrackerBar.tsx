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

import { useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';
import {
  AlertCircle,
  AlertTriangle,
  Bell,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  ChevronUp,
  Info,
  Loader2,
  Server,
  Trash2,
  X,
} from 'lucide-react';
import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from 'react';
import { Link } from 'react-router-dom';
import type { SyncTaskNode, SyncTaskStats } from '../../pages/AccountsRbacPage';
import { ApiError, apiFetch } from '../../lib/api';
import { useOptionalAuth } from '../../lib/auth';
import { formatActionLabel, formatErrorDetail, formatRelativeTime, mapOperationStatus } from '../../lib/format';
import { useDialogFocus } from '../../lib/keyboard';
import { ProviderMark } from '../cloud/ProviderMark';
import { Button } from '../ui/Button';
import { EmptyState } from '../ui/EmptyState';
import { RefreshButton } from '../ui/RefreshButton';
import { SegmentedControl } from '../ui/SegmentedControl';
import { StatusPill } from '../ui/StatusPill';
import type { VMOperationItem } from '../vm/VmActionModals';

export type OperationDrawerFilter = 'all' | 'active' | 'failed';
export type ToastTone = 'info' | 'success' | 'warning' | 'danger';

export interface NotifyToastInput {
  tone: ToastTone;
  title: string;
  message?: string;
}

export interface NotificationEntry {
  id: string;
  tone: ToastTone;
  title: string;
  message?: string;
  createdAt: string;
  read: boolean;
  sourceKey?: string;
}

export interface OperationCenterContextValue {
  enabled: boolean;
  activeOperations: VMOperationItem[];
  activeOpsByVmId: Record<string, VMOperationItem>;
  recentOperations: VMOperationItem[];
  syncTasks: SyncTaskNode[];
  notifications: NotificationEntry[];
  activeCount: number;
  failedCount: number;
  drawerOpen: boolean;
  drawerId: string;
  openDrawer: (filter?: OperationDrawerFilter) => void;
  closeDrawer: () => void;
  notify: (toast: NotifyToastInput) => void;
}

const MAX_VISIBLE_TOASTS = 4;
const MAX_NOTIFICATION_HISTORY = 50;
const MAX_DISMISSED_IDS = 200;

interface DrawerDismissState {
  dismissedIds: string[];
  clearedBeforeMs: number;
}

const EMPTY_DISMISS_STATE: DrawerDismissState = {
  dismissedIds: [],
  clearedBeforeMs: 0,
};

function readDrawerDismissState(storageKey: string): DrawerDismissState {
  try {
    const raw = window.localStorage.getItem(storageKey);
    if (!raw) return EMPTY_DISMISS_STATE;
    const parsed: unknown = JSON.parse(raw);
    if (!parsed || typeof parsed !== 'object') return EMPTY_DISMISS_STATE;
    const record = parsed as Record<string, unknown>;
    const dismissedIds = Array.isArray(record.dismissedIds)
      ? record.dismissedIds.filter((item): item is string => typeof item === 'string').slice(-MAX_DISMISSED_IDS)
      : [];
    const clearedBeforeMs =
      typeof record.clearedBeforeMs === 'number' &&
      Number.isFinite(record.clearedBeforeMs) &&
      record.clearedBeforeMs >= 0
        ? record.clearedBeforeMs
        : 0;
    return { dismissedIds, clearedBeforeMs };
  } catch {
    return EMPTY_DISMISS_STATE;
  }
}

function writeDrawerDismissState(storageKey: string, state: DrawerDismissState): void {
  try {
    window.localStorage.setItem(
      storageKey,
      JSON.stringify({
        dismissedIds: state.dismissedIds.slice(-MAX_DISMISSED_IDS),
        clearedBeforeMs: state.clearedBeforeMs,
      }),
    );
  } catch {
    // Ignore storage quota / private mode failures
  }
}

function appendDismissedIds(existing: string[], additions: string[]): string[] {
  const addSet = new Set(additions);
  const next = existing.filter((id) => !addSet.has(id));
  next.push(...additions);
  return next.slice(-MAX_DISMISSED_IDS);
}

const DEFAULT_OPERATION_CENTER_CONTEXT: OperationCenterContextValue = {
  enabled: false,
  activeOperations: [],
  activeOpsByVmId: {},
  recentOperations: [],
  syncTasks: [],
  notifications: [],
  activeCount: 0,
  failedCount: 0,
  drawerOpen: false,
  drawerId: '',
  openDrawer: () => {},
  closeDrawer: () => {},
  notify: () => {},
};

const OperationCenterContext = createContext<OperationCenterContextValue>(
  DEFAULT_OPERATION_CENTER_CONTEXT,
);

/** Returns true when the global ConsoleShell operation center is active and enabled. */
export function useHasGlobalOperationTracker(): boolean {
  return useContext(OperationCenterContext).enabled;
}

/**
 * Returns the global operation center state, O(1) active-by-VM lookup map,
 * sync task tree, drawer controls, and toast notifier.
 * Safely degrades to inert defaults when rendered outside `OperationCenterProvider`.
 */
export function useOperationCenter(): OperationCenterContextValue {
  return useContext(OperationCenterContext);
}

export interface SeedActiveOperationInput {
  id: string;
  account_id?: string;
  region_id?: string;
  vm_instance_id?: string | null;
  vm_name?: string;
  vm_external_id?: string;
  action: string;
  params_summary?: Record<string, unknown>;
  status?: string;
  started_at?: string;
}

/**
 * Optimistically inserts a newly accepted VM operation into the global
 * `['operations', 'global']` cache (deduplicated by `id`) so UI action locks
 * remain active with zero gap between HTTP 202 and the subsequent poll response.
 */
export function seedActiveOperationInCache(
  queryClient: QueryClient,
  op: SeedActiveOperationInput,
): void {
  const opId = op.id?.trim();
  if (!opId) return;
  const normalizedStatus = (op.status ?? '').trim().toLowerCase();
  const seededStatus =
    normalizedStatus === 'pending' || normalizedStatus === 'running'
      ? normalizedStatus
      : 'running';
  const seededItem: VMOperationItem = {
    id: opId,
    account_id: op.account_id ?? '',
    region_id: op.region_id ?? '',
    vm_instance_id: op.vm_instance_id ?? null,
    vm_name: op.vm_name,
    vm_external_id: op.vm_external_id,
    action: op.action,
    params_summary: op.params_summary ?? {},
    status: seededStatus,
    started_at: op.started_at || new Date().toISOString(),
    finished_at: null,
  };
  queryClient.setQueryData<VMOperationItem[]>(['operations', 'global'], (prev) => {
    const existing = prev ?? [];
    if (existing.some((item) => item.id === opId)) {
      return existing;
    }
    return [seededItem, ...existing].slice(0, 20);
  });
}

function isOpActive(status?: string): boolean {
  const s = (status ?? '').trim().toLowerCase();
  return s === 'pending' || s === 'running';
}

function isOpFailed(status?: string): boolean {
  const s = (status ?? '').trim().toLowerCase();
  return s === 'failed' || s === 'canceled';
}

function isSyncNodeActive(node: SyncTaskNode): boolean {
  return isOpActive(node.status) || (node.children ?? []).some((child) => isOpActive(child.status));
}

function isSyncNodeFailed(node: SyncTaskNode): boolean {
  return isOpFailed(node.status) || (node.children ?? []).some((child) => isOpFailed(child.status));
}

function isManualSyncTask(task: SyncTaskNode): boolean {
  return task.trigger_source === 'manual';
}

function operationSortPriority(status?: string): number {
  if (isOpActive(status)) return 0;
  if (isOpFailed(status)) return 1;
  return 2;
}

function syncNodeSortPriority(node: SyncTaskNode): number {
  if (isSyncNodeActive(node)) return 0;
  if (isSyncNodeFailed(node)) return 1;
  return 2;
}

function parseTimestampMs(value?: string | null): number {
  if (!value) return 0;
  const ms = Date.parse(value);
  return Number.isNaN(ms) ? 0 : ms;
}

function sortOperationsForAllView(ops: VMOperationItem[]): VMOperationItem[] {
  return [...ops].sort((a, b) => {
    const priorityDiff = operationSortPriority(a.status) - operationSortPriority(b.status);
    if (priorityDiff !== 0) return priorityDiff;
    return (
      parseTimestampMs(b.finished_at ?? b.started_at) -
      parseTimestampMs(a.finished_at ?? a.started_at)
    );
  });
}

function sortSyncTasksForAllView(tasks: SyncTaskNode[]): SyncTaskNode[] {
  return [...tasks].sort((a, b) => {
    const priorityDiff = syncNodeSortPriority(a) - syncNodeSortPriority(b);
    if (priorityDiff !== 0) return priorityDiff;
    return (
      parseTimestampMs(b.finished_at ?? b.started_at) -
      parseTimestampMs(a.finished_at ?? a.started_at)
    );
  });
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

function formatOpTargetDisplay(op: VMOperationItem): string {
  const paramName =
    op.params_summary && typeof op.params_summary.name === 'string'
      ? op.params_summary.name.trim()
      : '';
  const fallback = op.action === 'delete_resource_group' ? '资源组' : '云主机';
  const target = op.vm_name || paramName || op.region_id || fallback;
  return op.region_id && target !== op.region_id ? `${target} · ${op.region_id}` : target;
}

function isHiddenFinishedOp(
  op: VMOperationItem,
  dismissedSet: Set<string>,
  clearedBeforeMs: number,
): boolean {
  if (isOpActive(op.status)) return false;
  if (dismissedSet.has(`op:${op.id}`)) return true;
  if (clearedBeforeMs > 0 && op.finished_at) {
    const ts = Date.parse(op.finished_at);
    if (!Number.isNaN(ts) && ts <= clearedBeforeMs) {
      return true;
    }
  }
  return false;
}

function isHiddenSyncTask(
  task: SyncTaskNode,
  dismissedSet: Set<string>,
  clearedBeforeMs: number,
): boolean {
  if (isSyncNodeActive(task)) return false;
  if (dismissedSet.has(`sync:${task.id}`)) return true;
  if (clearedBeforeMs > 0 && task.finished_at) {
    const ts = Date.parse(task.finished_at);
    if (!Number.isNaN(ts) && ts <= clearedBeforeMs) {
      return true;
    }
  }
  return false;
}

function formatSyncTaskStats(stats?: SyncTaskStats): string {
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

function renderToneIcon(tone: ToastTone, size = 14) {
  switch (tone) {
    case 'success':
      return (
        <CheckCircle2
          size={size}
          strokeWidth={1.5}
          aria-hidden="true"
          className="text-[var(--color-status-running-dot)] shrink-0"
        />
      );
    case 'warning':
      return (
        <AlertTriangle
          size={size}
          strokeWidth={1.5}
          aria-hidden="true"
          className="text-[var(--color-status-warning-dot)] shrink-0"
        />
      );
    case 'danger':
      return (
        <AlertCircle
          size={size}
          strokeWidth={1.5}
          aria-hidden="true"
          className="text-[var(--color-status-danger)] shrink-0"
        />
      );
    case 'info':
    default:
      return (
        <Info
          size={size}
          strokeWidth={1.5}
          aria-hidden="true"
          className="text-[var(--color-status-info-dot)] shrink-0"
        />
      );
  }
}

function toastAccentClasses(tone: ToastTone): string {
  switch (tone) {
    case 'success':
      return 'border-[var(--color-status-running-border)]';
    case 'warning':
      return 'border-[var(--color-status-warning-border)]';
    case 'danger':
      return 'border-[var(--color-status-danger-border)]';
    case 'info':
    default:
      return 'border-[var(--color-status-info-border)]';
  }
}

interface ToastCardProps {
  toast: NotificationEntry;
  onDismiss: (id: string, focusWasInside: boolean) => void;
  registerCloseButton: (id: string, el: HTMLButtonElement | null) => void;
  onUserFocusEnter: () => void;
}

function ToastCard({
  toast,
  onDismiss,
  registerCloseButton,
  onUserFocusEnter,
}: ToastCardProps) {
  const [hovered, setHovered] = useState(false);
  const [focusedWithin, setFocusedWithin] = useState(false);
  const cardRef = useRef<HTMLDivElement>(null);
  const closeBtnRef = useRef<HTMLButtonElement>(null);

  const paused = hovered || focusedWithin;

  useEffect(() => {
    registerCloseButton(toast.id, closeBtnRef.current);
    return () => registerCloseButton(toast.id, null);
  }, [toast.id, registerCloseButton]);

  useEffect(() => {
    if (paused) return;
    const duration = toast.tone === 'danger' ? 7000 : 5000;
    const timer = window.setTimeout(() => {
      const focusInside = Boolean(
        cardRef.current &&
          document.activeElement instanceof Node &&
          cardRef.current.contains(document.activeElement),
      );
      if (!focusInside) {
        onDismiss(toast.id, false);
      }
    }, duration);
    return () => window.clearTimeout(timer);
  }, [paused, toast.id, toast.tone, onDismiss]);

  return (
    <div
      ref={cardRef}
      data-toast-tone={toast.tone}
      onMouseEnter={() => setHovered(true)}
      onMouseLeave={() => setHovered(false)}
      onFocusCapture={() => {
        if (!focusedWithin) {
          onUserFocusEnter();
        }
        setFocusedWithin(true);
      }}
      onBlurCapture={(event) => {
        if (!event.currentTarget.contains(event.relatedTarget as Node | null)) {
          setFocusedWithin(false);
        }
      }}
      className={[
        'cloudex-overlay-enter pointer-events-auto rounded-[12px] border bg-[var(--color-surface)] px-4 py-3 shadow-[var(--shadow-md)]',
        'flex items-start gap-2 transition-[opacity,transform] duration-150 ease-[var(--ease-out)] motion-reduce:transition-none',
        toastAccentClasses(toast.tone),
      ].join(' ')}
    >
      <span className="mt-0.5">{renderToneIcon(toast.tone, 16)}</span>
      <div className="min-w-0 flex-1">
        <div className="text-[13px] font-medium text-[var(--color-ink)] leading-[18px] break-words">
          {toast.title}
        </div>
        {toast.message && (
          <div className="mt-0.5 text-[12px] text-[var(--color-ink-secondary)] leading-[16px] break-words">
            {toast.message}
          </div>
        )}
      </div>
      <button
        ref={closeBtnRef}
        type="button"
        onClick={() => {
          const focusInside = Boolean(
            cardRef.current &&
              document.activeElement instanceof Node &&
              cardRef.current.contains(document.activeElement),
          );
          onDismiss(toast.id, focusInside);
        }}
        aria-label={`关闭通知 ${toast.title}`}
        className="min-w-6 min-h-6 w-6 h-6 -mr-1 -mt-0.5 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] shrink-0"
      >
        <X size={14} strokeWidth={1.5} aria-hidden="true" />
      </button>
    </div>
  );
}

export interface OperationCenterProviderProps {
  enabled?: boolean;
  children: ReactNode;
}

/**
 * Global operation progress, account sync monitor, slide-out notification drawer,
 * and transient accessible toast host mounted in ConsoleShell.
 */
export function OperationCenterProvider({
  enabled = true,
  children,
}: OperationCenterProviderProps) {
  const auth = useOptionalAuth();
  const queryClient = useQueryClient();
  const drawerId = useId();
  const drawerTitleId = useId();
  const drawerRef = useRef<HTMLDivElement>(null);

  const queryEnabled = Boolean(enabled);
  const canCancelSync = auth?.user?.role === 'admin' || auth?.user?.role === 'operator';
  const dismissStorageKey = `cloudex.op_drawer.dismissed.${auth?.user?.user_id || 'anon'}`;

  const [drawerOpen, setDrawerOpen] = useState(false);
  const [drawerFilter, setDrawerFilter] = useState<OperationDrawerFilter>('all');
  const [toasts, setToasts] = useState<NotificationEntry[]>([]);
  const [notifications, setNotifications] = useState<NotificationEntry[]>([]);
  const [liveAnnouncement, setLiveAnnouncement] = useState('');
  const [expandedOpErrors, setExpandedOpErrors] = useState<Record<string, boolean>>({});
  const [expandedSyncIds, setExpandedSyncIds] = useState<Record<string, boolean>>({});
  const [cancellingTaskIds, setCancellingTaskIds] = useState<Set<string>>(() => new Set());
  const cancellingTaskIdsRef = useRef<Set<string>>(new Set());
  const [dismissState, setDismissState] = useState<DrawerDismissState>(() =>
    readDrawerDismissState(dismissStorageKey),
  );

  useEffect(() => {
    setDismissState(readDrawerDismissState(dismissStorageKey));
  }, [dismissStorageKey]);

  const dismissedSet = useMemo(
    () => new Set(dismissState.dismissedIds),
    [dismissState.dismissedIds],
  );

  const prevActiveOpsRef = useRef<Map<string, VMOperationItem>>(new Map());
  const prevActiveSyncsRef = useRef<Map<string, SyncTaskNode>>(new Map());
  const seenCreateVmInstanceIdsRef = useRef<Set<string>>(new Set());
  const toastIdCounterRef = useRef(0);
  const toastRegionRef = useRef<HTMLDivElement>(null);
  const toastCloseRefs = useRef<Map<string, HTMLButtonElement>>(new Map());
  const priorFocusBeforeToastRef = useRef<HTMLElement | null>(null);

  const registerToastCloseButton = useCallback((id: string, el: HTMLButtonElement | null) => {
    if (el) {
      toastCloseRefs.current.set(id, el);
    } else {
      toastCloseRefs.current.delete(id);
    }
  }, []);

  const handleToastFocusEnter = useCallback(() => {
    const active = document.activeElement;
    if (
      active instanceof HTMLElement &&
      toastRegionRef.current &&
      !toastRegionRef.current.contains(active)
    ) {
      priorFocusBeforeToastRef.current = active;
    }
  }, []);

  const pushNotification = useCallback((input: NotifyToastInput, sourceKey?: string) => {
    toastIdCounterRef.current += 1;
    const entry: NotificationEntry = {
      id: `notif-${Date.now()}-${toastIdCounterRef.current}`,
      tone: input.tone,
      title: input.title,
      message: input.message,
      createdAt: new Date().toISOString(),
      read: false,
      sourceKey,
    };
    setNotifications((prev) => [entry, ...prev].slice(0, MAX_NOTIFICATION_HISTORY));
    setToasts((prev) => [...prev, entry].slice(-MAX_VISIBLE_TOASTS));
    const announcement = input.message ? `${input.title}：${input.message}` : input.title;
    setLiveAnnouncement(announcement);
  }, []);

  const notify = useCallback(
    (toast: NotifyToastInput) => {
      pushNotification(toast);
    },
    [pushNotification],
  );

  const dismissToast = useCallback((id: string, focusWasInside: boolean) => {
    setToasts((prev) => {
      const idx = prev.findIndex((item) => item.id === id);
      if (idx === -1) return prev;
      const next = prev.filter((item) => item.id !== id);
      if (focusWasInside) {
        const nextFocusTarget = next[idx] ?? next[idx - 1] ?? null;
        queueMicrotask(() => {
          if (nextFocusTarget) {
            toastCloseRefs.current.get(nextFocusTarget.id)?.focus();
          } else if (priorFocusBeforeToastRef.current?.isConnected) {
            priorFocusBeforeToastRef.current.focus();
            priorFocusBeforeToastRef.current = null;
          }
        });
      }
      return next;
    });
  }, []);

  // Reset transient state when auth session ends.
  useEffect(() => {
    if (!queryEnabled) {
      prevActiveOpsRef.current = new Map();
      prevActiveSyncsRef.current = new Map();
      seenCreateVmInstanceIdsRef.current.clear();
      setDrawerOpen(false);
      setToasts([]);
      setNotifications([]);
      setLiveAnnouncement('');
      setExpandedOpErrors({});
      setExpandedSyncIds({});
      cancellingTaskIdsRef.current.clear();
      setCancellingTaskIds(new Set());
    }
  }, [queryEnabled]);

  const opsQuery = useQuery({
    queryKey: ['operations', 'global'],
    queryFn: () => apiFetch<VMOperationItem[]>('/api/v1/operations?limit=20'),
    enabled: queryEnabled,
    staleTime: 1000,
    refetchInterval: (query) => {
      if (query.state.status === 'error') return false;
      const list = query.state.data ?? [];
      return list.some((op) => isOpActive(op.status)) ? 2000 : false;
    },
  });

  const syncTasksQuery = useQuery({
    queryKey: ['sync-tasks', 'global'],
    queryFn: () => apiFetch<SyncTaskNode[]>('/api/v1/sync-tasks?limit=20'),
    enabled: queryEnabled,
    staleTime: 2000,
    refetchInterval: (query) => {
      if (query.state.status === 'error') return false;
      const list = query.state.data ?? [];
      return list.some((task) => isSyncNodeActive(task)) ? 3000 : false;
    },
  });

  const cancelSyncMutation = useMutation({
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
      notify({
        tone: 'danger',
        title: '取消同步任务失败',
        message: err instanceof ApiError ? err.message : '请稍后重试',
      });
    },
    onSettled: (_data, _err, taskId) => {
      cancellingTaskIdsRef.current.delete(taskId);
      setCancellingTaskIds((prev) => {
        if (!prev.has(taskId)) return prev;
        const next = new Set(prev);
        next.delete(taskId);
        return next;
      });
    },
  });

  const triggerCancelSync = useCallback(
    (taskId: string) => {
      if (cancellingTaskIdsRef.current.has(taskId)) return;
      cancellingTaskIdsRef.current.add(taskId);
      setCancellingTaskIds((prev) => {
        const next = new Set(prev);
        next.add(taskId);
        return next;
      });
      cancelSyncMutation.mutate(taskId);
    },
    [cancelSyncMutation],
  );

  const recentOperations = useMemo(() => opsQuery.data ?? [], [opsQuery.data]);
  const syncTasks = useMemo(() => syncTasksQuery.data ?? [], [syncTasksQuery.data]);

  // Detect VM active -> terminal transitions, invalidate related queries, and emit toast.
  useEffect(() => {
    const prevActive = prevActiveOpsRef.current;
    const nextActive = new Map<string, VMOperationItem>();
    const settledOps: VMOperationItem[] = [];
    const currentOpIds = new Set<string>();
    let hasNewCreateVmInstance = false;

    for (const op of recentOperations) {
      currentOpIds.add(op.id);
      if (isOpActive(op.status)) {
        nextActive.set(op.id, op);
        if (
          op.action === 'create_vm' &&
          Boolean(op.vm_instance_id?.trim()) &&
          !seenCreateVmInstanceIdsRef.current.has(op.id)
        ) {
          seenCreateVmInstanceIdsRef.current.add(op.id);
          hasNewCreateVmInstance = true;
        }
      } else if (prevActive.has(op.id)) {
        settledOps.push(op);
      }
    }
    for (const seenId of seenCreateVmInstanceIdsRef.current) {
      if (!currentOpIds.has(seenId)) {
        seenCreateVmInstanceIdsRef.current.delete(seenId);
      }
    }
    prevActiveOpsRef.current = nextActive;

    if (settledOps.length === 0) {
      if (hasNewCreateVmInstance) {
        void queryClient.invalidateQueries({ queryKey: ['vms'] });
        void queryClient.invalidateQueries({ queryKey: ['dashboard'] });
      }
      return;
    }

    void queryClient.invalidateQueries({ queryKey: ['vms'] });
    void queryClient.invalidateQueries({ queryKey: ['vm'] });
    void queryClient.invalidateQueries({ queryKey: ['dashboard'] });
    void queryClient.invalidateQueries({ queryKey: ['disks'] });
    void queryClient.invalidateQueries({ queryKey: ['eips'] });
    void queryClient.invalidateQueries({ queryKey: ['vpcs'] });
    void queryClient.invalidateQueries({ queryKey: ['security-groups'] });

    const settledActions = new Set(settledOps.map((op) => op.action));
    if (settledActions.has('save_image')) {
      void queryClient.invalidateQueries({ queryKey: ['images'] });
    }
    if (settledActions.has('delete_vm')) {
      void queryClient.invalidateQueries({ queryKey: ['snapshots'] });
      void queryClient.invalidateQueries({ queryKey: ['sync-tasks'] });
    }
    if (
      settledActions.has('create_vm') ||
      settledActions.has('rebuild_root') ||
      settledActions.has('save_image') ||
      settledActions.has('delete_resource_group')
    ) {
      void queryClient.invalidateQueries({ queryKey: ['sync-tasks'] });
    }

    for (const op of settledOps) {
      const label = formatActionLabel(op.action);
      const targetDisplay = formatOpTargetDisplay(op);
      const statusLower = op.status.trim().toLowerCase();
      if (statusLower === 'succeeded') {
        pushNotification(
          {
            tone: 'success',
            title: `${label}成功`,
            message: targetDisplay,
          },
          `op:${op.id}`,
        );
      } else if (statusLower === 'failed') {
        pushNotification(
          {
            tone: 'danger',
            title: `${label}失败`,
            message: op.error_message || targetDisplay,
          },
          `op:${op.id}`,
        );
      } else if (statusLower === 'canceled') {
        pushNotification(
          {
            tone: 'warning',
            title: `${label}已取消`,
            message: targetDisplay,
          },
          `op:${op.id}`,
        );
      }
    }
  }, [recentOperations, queryClient, pushNotification]);

  // Detect sync task active -> terminal transitions, invalidate related queries, and emit toast.
  useEffect(() => {
    const prevActive = prevActiveSyncsRef.current;
    const nextActive = new Map<string, SyncTaskNode>();
    const settledSyncs: SyncTaskNode[] = [];

    for (const task of syncTasks) {
      if (isSyncNodeActive(task)) {
        nextActive.set(task.id, task);
      } else if (prevActive.has(task.id)) {
        settledSyncs.push(task);
      }
    }
    prevActiveSyncsRef.current = nextActive;

    if (settledSyncs.length === 0) return;

    void queryClient.invalidateQueries({ queryKey: ['accounts'] });
    void queryClient.invalidateQueries({ queryKey: ['vms'] });
    void queryClient.invalidateQueries({ queryKey: ['vm'] });
    void queryClient.invalidateQueries({ queryKey: ['dashboard'] });
    void queryClient.invalidateQueries({ queryKey: ['disks'] });
    void queryClient.invalidateQueries({ queryKey: ['eips'] });
    void queryClient.invalidateQueries({ queryKey: ['vpcs'] });
    void queryClient.invalidateQueries({ queryKey: ['security-groups'] });
    void queryClient.invalidateQueries({ queryKey: ['snapshots'] });
    void queryClient.invalidateQueries({ queryKey: ['images'] });

    for (const task of settledSyncs) {
      if (!isManualSyncTask(task)) continue;
      const accountLabel = task.account_name || task.account_id;
      const scopeLabel = task.region_id ? `${accountLabel} / ${task.region_id}` : accountLabel;
      const statusLower = task.status.trim().toLowerCase();
      if (statusLower === 'succeeded') {
        pushNotification(
          {
            tone: 'success',
            title: '账号资源同步完成',
            message: scopeLabel,
          },
          `sync:${task.id}`,
        );
      } else if (statusLower === 'failed') {
        pushNotification(
          {
            tone: 'danger',
            title: '账号资源同步失败',
            message: task.error_message || scopeLabel,
          },
          `sync:${task.id}`,
        );
      } else if (statusLower === 'canceled') {
        pushNotification(
          {
            tone: 'warning',
            title: '账号资源同步已取消',
            message: scopeLabel,
          },
          `sync:${task.id}`,
        );
      }
    }
  }, [syncTasks, queryClient, pushNotification]);

  const visibleOperations = useMemo(
    () =>
      recentOperations.filter(
        (op) => !isHiddenFinishedOp(op, dismissedSet, dismissState.clearedBeforeMs),
      ),
    [recentOperations, dismissedSet, dismissState.clearedBeforeMs],
  );
  const manualSyncTasks = useMemo(
    () => syncTasks.filter(isManualSyncTask),
    [syncTasks],
  );
  const visibleSyncTasks = useMemo(
    () =>
      manualSyncTasks.filter(
        (task) => !isHiddenSyncTask(task, dismissedSet, dismissState.clearedBeforeMs),
      ),
    [manualSyncTasks, dismissedSet, dismissState.clearedBeforeMs],
  );

  const activeOperations = useMemo(
    () => recentOperations.filter((op) => isOpActive(op.status)),
    [recentOperations],
  );

  const activeOpsByVmId = useMemo(() => {
    const map: Record<string, VMOperationItem> = {};
    for (const op of activeOperations) {
      const vmId = op.vm_instance_id?.trim();
      if (vmId && !map[vmId]) {
        map[vmId] = op;
      }
    }
    return map;
  }, [activeOperations]);

  const activeSyncCount = useMemo(
    () => manualSyncTasks.filter((task) => isSyncNodeActive(task)).length,
    [manualSyncTasks],
  );
  const failedOpsCount = useMemo(
    () => visibleOperations.filter((op) => isOpFailed(op.status)).length,
    [visibleOperations],
  );
  const failedSyncCount = useMemo(
    () => visibleSyncTasks.filter((task) => isSyncNodeFailed(task)).length,
    [visibleSyncTasks],
  );
  const manualFailedNotifCount = useMemo(
    () => notifications.filter((n) => n.tone === 'danger' && !n.sourceKey).length,
    [notifications],
  );

  const activeCount = activeOperations.length + activeSyncCount;
  const failedCount = failedOpsCount + failedSyncCount + manualFailedNotifCount;

  const hasFinishedVisible = useMemo(
    () =>
      visibleOperations.some((op) => !isOpActive(op.status)) ||
      visibleSyncTasks.some((task) => !isSyncNodeActive(task)) ||
      notifications.length > 0,
    [visibleOperations, visibleSyncTasks, notifications.length],
  );

  const dismissItem = useCallback(
    (itemKey: string) => {
      setDismissState((prev) => {
        const next: DrawerDismissState = {
          ...prev,
          dismissedIds: appendDismissedIds(prev.dismissedIds, [itemKey]),
        };
        writeDrawerDismissState(dismissStorageKey, next);
        return next;
      });
    },
    [dismissStorageKey],
  );

  const dismissNotification = useCallback((notifId: string) => {
    setNotifications((prev) => prev.filter((item) => item.id !== notifId));
  }, []);

  const handleClearFinished = useCallback(() => {
    const finishedKeys: string[] = [];
    const serverFinishedMs: number[] = [];
    for (const op of visibleOperations) {
      if (!isOpActive(op.status)) {
        finishedKeys.push(`op:${op.id}`);
        if (op.finished_at) {
          const ts = Date.parse(op.finished_at);
          if (!Number.isNaN(ts)) serverFinishedMs.push(ts);
        }
      }
    }
    for (const task of visibleSyncTasks) {
      if (!isSyncNodeActive(task)) {
        finishedKeys.push(`sync:${task.id}`);
        if (task.finished_at) {
          const ts = Date.parse(task.finished_at);
          if (!Number.isNaN(ts)) serverFinishedMs.push(ts);
        }
      }
    }
    setDismissState((prev) => {
      const nextClearedBeforeMs =
        serverFinishedMs.length > 0
          ? Math.max(prev.clearedBeforeMs, ...serverFinishedMs)
          : prev.clearedBeforeMs;
      const next: DrawerDismissState = {
        dismissedIds: appendDismissedIds(prev.dismissedIds, finishedKeys),
        clearedBeforeMs: nextClearedBeforeMs,
      };
      writeDrawerDismissState(dismissStorageKey, next);
      return next;
    });
    setNotifications([]);
  }, [visibleOperations, visibleSyncTasks, dismissStorageKey]);

  const refetchOps = opsQuery.refetch;
  const refetchSyncTasks = syncTasksQuery.refetch;

  const openDrawer = useCallback(
    (filter?: OperationDrawerFilter) => {
      if (filter) {
        setDrawerFilter(filter);
      } else if (activeCount > 0) {
        setDrawerFilter('active');
      } else if (failedCount > 0) {
        setDrawerFilter('failed');
      } else {
        setDrawerFilter('all');
      }
      setDrawerOpen(true);
      if (queryEnabled) {
        void refetchOps();
        void refetchSyncTasks();
      }
    },
    [activeCount, failedCount, queryEnabled, refetchOps, refetchSyncTasks],
  );

  const closeDrawer = useCallback(() => {
    setDrawerOpen(false);
  }, []);

  useDialogFocus(drawerOpen, drawerRef, {
    onEscape: closeDrawer,
  });

  const filteredOperations = useMemo(() => {
    if (drawerFilter === 'active') return activeOperations;
    if (drawerFilter === 'failed') return visibleOperations.filter((op) => isOpFailed(op.status));
    return sortOperationsForAllView(visibleOperations);
  }, [drawerFilter, activeOperations, visibleOperations]);

  const filteredSyncTasks = useMemo(() => {
    if (drawerFilter === 'active') return manualSyncTasks.filter((t) => isSyncNodeActive(t));
    if (drawerFilter === 'failed') return visibleSyncTasks.filter((t) => isSyncNodeFailed(t));
    return sortSyncTasksForAllView(visibleSyncTasks);
  }, [drawerFilter, manualSyncTasks, visibleSyncTasks]);

  const filteredNotifications = useMemo(() => {
    if (drawerFilter === 'active') {
      return activeCount > 0 ? notifications.filter((n) => n.tone === 'info') : [];
    }
    if (drawerFilter === 'failed') {
      return notifications.filter((n) => n.tone === 'danger' || n.tone === 'warning');
    }
    return notifications;
  }, [drawerFilter, activeCount, notifications]);

  const contextValue = useMemo<OperationCenterContextValue>(
    () => ({
      enabled: queryEnabled,
      activeOperations,
      activeOpsByVmId,
      recentOperations,
      syncTasks,
      notifications,
      activeCount,
      failedCount,
      drawerOpen,
      drawerId,
      openDrawer,
      closeDrawer,
      notify,
    }),
    [
      queryEnabled,
      activeOperations,
      activeOpsByVmId,
      recentOperations,
      syncTasks,
      notifications,
      activeCount,
      failedCount,
      drawerOpen,
      drawerId,
      openDrawer,
      closeDrawer,
      notify,
    ],
  );

  const totalDrawerEntries =
    filteredOperations.length + filteredSyncTasks.length + filteredNotifications.length;
  const isRefreshingDrawer = opsQuery.isFetching || syncTasksQuery.isFetching;

  return (
    <OperationCenterContext.Provider value={contextValue}>
      {children}

      {/* Pre-mounted polite live region for assistive technology toast announcements */}
      <div aria-live="polite" aria-atomic="true" className="sr-only">
        {liveAnnouncement}
      </div>

      {/* Top-right transient toast stack */}
      {queryEnabled && (
        <div
          ref={toastRegionRef}
          role="region"
          aria-label="操作通知"
          className="pointer-events-none fixed top-16 right-4 z-[70] flex w-[min(360px,calc(100vw-2rem))] flex-col gap-2"
        >
          {toasts.map((toast) => (
            <ToastCard
              key={toast.id}
              toast={toast}
              onDismiss={dismissToast}
              registerCloseButton={registerToastCloseButton}
              onUserFocusEnter={handleToastFocusEnter}
            />
          ))}
        </div>
      )}

      {/* Right-side unified Progress & Notification Drawer */}
      {queryEnabled && drawerOpen && (
        <div
          className="fixed inset-0 z-50 flex justify-end bg-[var(--color-ink)]/35 overflow-hidden overscroll-contain"
          onMouseDown={(event) => {
            if (event.target === event.currentTarget) {
              closeDrawer();
            }
          }}
        >
          <div
            id={drawerId}
            ref={drawerRef}
            tabIndex={-1}
            role="dialog"
            aria-modal="true"
            aria-labelledby={drawerTitleId}
            className="cloudex-overlay-enter w-full max-w-[520px] h-full bg-[var(--color-surface)] border-l border-[var(--color-border)] shadow-[var(--shadow-lg)] flex flex-col overflow-hidden overscroll-contain"
          >
            {/* Drawer Header */}
            <div className="px-6 py-4 border-b border-[var(--color-border)] flex items-center justify-between gap-3 shrink-0">
              <div className="min-w-0">
                <div className="flex items-center gap-2">
                  <h2
                    id={drawerTitleId}
                    className="text-[15px] font-semibold text-[var(--color-ink)] m-0"
                  >
                    进度与通知
                  </h2>
                  {activeCount > 0 && (
                    <span className="inline-flex items-center h-5 px-2 rounded-[6px] bg-[var(--color-status-info-bg)] border border-[var(--color-status-info-border)] font-mono text-[11px] font-medium text-[var(--color-status-info)] tabular-nums">
                      进行中 {activeCount}
                    </span>
                  )}
                  {failedCount > 0 && (
                    <span className="inline-flex items-center h-5 px-2 rounded-[6px] bg-[var(--color-status-danger-bg)] border border-[var(--color-status-danger-border)] font-mono text-[11px] font-medium text-[var(--color-status-danger)] tabular-nums">
                      失败 {failedCount}
                    </span>
                  )}
                </div>
              </div>

              <div className="flex items-center gap-1.5 shrink-0">
                {hasFinishedVisible && (
                  <Button tone="ghost" size="sm" onClick={handleClearFinished}>
                    <Trash2 size={14} strokeWidth={1.5} aria-hidden="true" />
                    <span>清空已结束</span>
                  </Button>
                )}
                <RefreshButton
                  tone="ghost"
                  size="sm"
                  ariaLabel="刷新任务列表"
                  isFetching={isRefreshingDrawer}
                  onRefresh={() => Promise.all([opsQuery.refetch(), syncTasksQuery.refetch()])}
                />
                <button
                  type="button"
                  onClick={closeDrawer}
                  aria-label="关闭进度通知抽屉"
                  className="w-7 h-7 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] shrink-0"
                >
                  <X size={16} strokeWidth={1.5} aria-hidden="true" />
                </button>
              </div>
            </div>

            {/* Filter Tab Bar */}
            <div className="px-6 py-3 border-b border-[var(--color-border)] bg-[var(--color-ground)] flex items-center justify-between gap-2 shrink-0">
              <SegmentedControl<OperationDrawerFilter>
                ariaLabel="任务状态筛选"
                value={drawerFilter}
                onChange={setDrawerFilter}
                options={[
                  { value: 'active', label: '进行中', count: activeCount },
                  {
                    value: 'all',
                    label: '全部',
                    count: visibleOperations.length + visibleSyncTasks.length + notifications.length,
                  },
                  { value: 'failed', label: '失败', count: failedCount },
                ]}
              />
            </div>

            {/* Drawer Scroll Body */}
            <div className="flex-1 min-h-0 overflow-y-auto overscroll-contain p-6 flex flex-col gap-5">
              {totalDrawerEntries === 0 ? (
                <EmptyState
                  compact
                  icon={Bell}
                  className="my-auto"
                  title={
                    drawerFilter === 'active'
                      ? '暂无进行中任务'
                      : drawerFilter === 'failed'
                        ? '暂无失败任务'
                        : '暂无任务与通知'
                  }
                  description={
                    drawerFilter === 'active'
                      ? '当前没有正在执行的云主机操作或手动同步任务'
                      : drawerFilter === 'failed'
                        ? '近期操作和手动同步均未出现失败记录'
                        : '手动触发的同步、主机操作及系统通知会集中显示在这里'
                  }
                />
              ) : (
                <>
                  {/* Section 1: VM Async Operations */}
                  {filteredOperations.length > 0 && (
                    <section className="flex flex-col gap-2">
                      <h3 className="text-[12px] font-semibold tabular-nums text-[var(--color-ink-muted)] m-0">
                        云主机异步操作 ({filteredOperations.length})
                      </h3>
                      <div className="rounded-[10px] border border-[var(--color-border)] bg-[var(--color-surface)] divide-y divide-[var(--color-border)] overflow-hidden">
                        {filteredOperations.map((op) => {
                          const active = isOpActive(op.status);
                          const failed = isOpFailed(op.status);
                          const statusDisplay = mapOperationStatus(op.status);
                          const targetDisplay = formatOpTargetDisplay(op);
                          const canInspectVm =
                            Boolean(op.vm_instance_id) &&
                            !(op.action === 'delete_vm' && op.status.toLowerCase() === 'succeeded');
                          const errorExpanded = Boolean(expandedOpErrors[op.id]);

                          return (
                            <div key={op.id} className="px-4 py-3 flex flex-col gap-2">
                              <div className="flex items-start justify-between gap-2">
                                <div className="flex items-start gap-2 min-w-0 flex-1">
                                  <span className="mt-0.5 shrink-0">
                                    {active ? (
                                      <Loader2
                                        size={14}
                                        strokeWidth={1.5}
                                        aria-hidden="true"
                                        className="animate-spin text-[var(--color-status-info-dot)]"
                                      />
                                    ) : failed ? (
                                      <AlertCircle
                                        size={14}
                                        strokeWidth={1.5}
                                        aria-hidden="true"
                                        className="text-[var(--color-status-danger)]"
                                      />
                                    ) : (
                                      <Server
                                        size={14}
                                        strokeWidth={1.5}
                                        aria-hidden="true"
                                        className="text-[var(--color-ink-muted)]"
                                      />
                                    )}
                                  </span>
                                  <div className="min-w-0 flex-1">
                                    <div className="flex items-center gap-2 flex-wrap">
                                      <span className="text-[13px] font-medium text-[var(--color-ink)]">
                                        {formatActionLabel(op.action)}
                                      </span>
                                      <span
                                        title={targetDisplay}
                                        className="font-mono text-[12px] text-[var(--color-ink-secondary)] truncate max-w-[220px]"
                                      >
                                        {targetDisplay}
                                      </span>
                                    </div>
                                    <div className="mt-0.5 text-[11px] text-[var(--color-ink-muted)] font-mono tabular-nums">
                                      {active
                                        ? `开始于 ${formatRelativeTime(op.started_at)}`
                                        : formatRelativeTime(op.finished_at ?? op.started_at)}
                                      {op.username ? ` · ${op.username}` : ''}
                                    </div>
                                  </div>
                                </div>

                                <div className="flex items-center gap-1.5 shrink-0">
                                  {canInspectVm && (
                                    <Link
                                      to={`/instances/${op.vm_instance_id}`}
                                      onClick={closeDrawer}
                                      className="inline-flex items-center h-6 px-2 rounded-[6px] border border-[var(--color-border-strong)] bg-[var(--color-surface)] text-[11px] font-medium text-[var(--color-ink)] hover:bg-[var(--color-surface-subtle)] no-underline whitespace-nowrap"
                                    >
                                      查看主机
                                    </Link>
                                  )}
                                  <StatusPill state={statusDisplay.state} label={statusDisplay.label} />
                                  {!active ? (
                                    <button
                                      type="button"
                                      onClick={() => dismissItem(`op:${op.id}`)}
                                      aria-label="移除条目"
                                      title="移除"
                                      className="min-w-6 min-h-6 w-6 h-6 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] shrink-0"
                                    >
                                      <X size={14} strokeWidth={1.5} aria-hidden="true" />
                                    </button>
                                  ) : (
                                    <span aria-hidden="true" className="w-6 h-6 shrink-0" />
                                  )}
                                </div>
                              </div>

                              {failed && op.error_message && (
                                <div className="pl-6">
                                  <button
                                    type="button"
                                    aria-expanded={errorExpanded}
                                    onClick={() =>
                                      setExpandedOpErrors((prev) => ({
                                        ...prev,
                                        [op.id]: !errorExpanded,
                                      }))
                                    }
                                    className="inline-flex items-center gap-1 text-[12px] font-medium text-[var(--color-status-danger)] hover:underline cursor-pointer"
                                  >
                                    <span>{errorExpanded ? '收起报错' : '展开报错'}</span>
                                    {errorExpanded ? (
                                      <ChevronUp size={14} strokeWidth={1.5} aria-hidden="true" />
                                    ) : (
                                      <ChevronDown size={14} strokeWidth={1.5} aria-hidden="true" />
                                    )}
                                  </button>
                                  {errorExpanded && (
                                    <pre className="mt-1.5 m-0 rounded-[6px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] p-2.5 font-mono text-[11px] leading-4 text-[var(--color-status-danger)] whitespace-pre-wrap break-all">
                                      {formatErrorDetail(op.error_message)}
                                    </pre>
                                  )}
                                </div>
                              )}
                            </div>
                          );
                        })}
                      </div>
                    </section>
                  )}

                  {/* Section 2: Cloud Account Sync Tasks */}
                  {filteredSyncTasks.length > 0 && (
                    <section className="flex flex-col gap-2">
                      <h3 className="text-[12px] font-semibold tabular-nums text-[var(--color-ink-muted)] m-0">
                        云账号同步任务 ({filteredSyncTasks.length})
                      </h3>
                      <div className="rounded-[10px] border border-[var(--color-border)] bg-[var(--color-surface)] divide-y divide-[var(--color-border)] overflow-hidden">
                        {filteredSyncTasks.map((task) => {
                          const active = isSyncNodeActive(task);
                          const taskStatus = mapOperationStatus(task.status);
                          const children = task.children ?? [];
                          const hasChildren = children.length > 0;
                          const expanded = expandedSyncIds[task.id] ?? active;
                          const statsSummary = formatSyncTaskStats(task.stats);

                          return (
                            <div key={task.id} className="px-4 py-3 flex flex-col gap-2">
                              <div className="flex items-start justify-between gap-2">
                                <div className="flex items-start gap-1.5 min-w-0 flex-1">
                                  {hasChildren ? (
                                    <button
                                      type="button"
                                      aria-expanded={expanded}
                                      aria-label={expanded ? '收起区域子任务' : '展开区域子任务'}
                                      onClick={() =>
                                        setExpandedSyncIds((prev) => ({
                                          ...prev,
                                          [task.id]: !expanded,
                                        }))
                                      }
                                      className="mt-0.5 w-5 h-5 rounded-[4px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-subtle)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] shrink-0"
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

                                  <div className="min-w-0 flex-1">
                                    <div className="flex items-center gap-1.5 flex-wrap">
                                      {task.provider ? (
                                        <ProviderMark
                                          provider={task.provider}
                                          label={task.account_name || task.account_id}
                                        />
                                      ) : (
                                        <span className="text-[13px] font-medium text-[var(--color-ink)] truncate">
                                          {task.account_name || task.account_id}
                                        </span>
                                      )}
                                      <span className="font-mono text-[11px] text-[var(--color-ink-muted)]">
                                        {task.region_id ? `/ ${task.region_id}` : '/ 全账号同步'}
                                      </span>
                                    </div>
                                    <div className="mt-0.5 flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[11px] text-[var(--color-ink-muted)] font-mono tabular-nums">
                                      <span>{formatSyncTriggerSource(task.trigger_source)}</span>
                                      <span>·</span>
                                      <span>{formatRelativeTime(task.started_at)}</span>
                                      {statsSummary && (
                                        <>
                                          <span>·</span>
                                          <span>{statsSummary}</span>
                                        </>
                                      )}
                                    </div>
                                    {task.error_message && (
                                      <div className="mt-1 text-[12px] text-[var(--color-status-danger)] break-words">
                                        {task.error_message}
                                      </div>
                                    )}
                                  </div>
                                </div>

                                <div className="flex items-center gap-1.5 shrink-0">
                                  {canCancelSync && isOpActive(task.status) && (
                                    <Button
                                      tone="secondary"
                                      size="sm"
                                      loading={cancellingTaskIds.has(task.id)}
                                      disabled={cancellingTaskIds.has(task.id)}
                                      onClick={() => triggerCancelSync(task.id)}
                                    >
                                      取消
                                    </Button>
                                  )}
                                  <StatusPill state={taskStatus.state} label={taskStatus.label} />
                                  {!active ? (
                                    <button
                                      type="button"
                                      onClick={() => dismissItem(`sync:${task.id}`)}
                                      aria-label="移除条目"
                                      title="移除"
                                      className="min-w-6 min-h-6 w-6 h-6 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] shrink-0"
                                    >
                                      <X size={14} strokeWidth={1.5} aria-hidden="true" />
                                    </button>
                                  ) : (
                                    <span aria-hidden="true" className="w-6 h-6 shrink-0" />
                                  )}
                                </div>
                              </div>

                              {hasChildren && expanded && (
                                <div className="pl-6 flex flex-col gap-1.5 border-l border-[var(--color-border)] ml-2">
                                  {children.map((child) => {
                                    const childStatus = mapOperationStatus(child.status);
                                    const childStats = formatSyncTaskStats(child.stats);
                                    return (
                                      <div
                                        key={child.id}
                                        className="rounded-[6px] bg-[var(--color-ground)] border border-[var(--color-border)] px-2.5 py-1.5 flex items-center justify-between gap-2 text-[12px]"
                                      >
                                        <div className="min-w-0">
                                          <span className="font-mono font-medium text-[var(--color-ink)]">
                                            {child.region_id}
                                          </span>
                                          {childStats && (
                                            <span className="ml-2 font-mono text-[11px] tabular-nums text-[var(--color-ink-muted)]">
                                              {childStats}
                                            </span>
                                          )}
                                          {child.error_message && (
                                            <div className="mt-0.5 text-[11px] text-[var(--color-status-danger)] break-words">
                                              {child.error_message}
                                            </div>
                                          )}
                                        </div>
                                        <StatusPill
                                          state={childStatus.state}
                                          label={childStatus.label}
                                        />
                                      </div>
                                    );
                                  })}
                                </div>
                              )}
                            </div>
                          );
                        })}
                      </div>
                    </section>
                  )}

                  {/* Section 3: Mirrored Recent Notifications */}
                  {filteredNotifications.length > 0 && (
                    <section className="flex flex-col gap-2">
                      <h3 className="text-[12px] font-semibold tabular-nums text-[var(--color-ink-muted)] m-0">
                        近期通知 ({filteredNotifications.length})
                      </h3>
                      <div className="rounded-[10px] border border-[var(--color-border)] bg-[var(--color-surface)] divide-y divide-[var(--color-border)] overflow-hidden">
                        {filteredNotifications.map((entry) => (
                          <div
                            key={entry.id}
                            className="px-4 py-3 flex items-start gap-2 text-[12px]"
                          >
                            <span className="mt-0.5">{renderToneIcon(entry.tone, 14)}</span>
                            <div className="min-w-0 flex-1">
                              <div className="flex items-center justify-between gap-2">
                                <span className="font-medium text-[var(--color-ink)] truncate">
                                  {entry.title}
                                </span>
                                <span className="font-mono text-[11px] text-[var(--color-ink-muted)] shrink-0 tabular-nums">
                                  {formatRelativeTime(entry.createdAt)}
                                </span>
                              </div>
                              {entry.message && (
                                <div className="mt-0.5 text-[12px] text-[var(--color-ink-secondary)] break-words">
                                  {entry.message}
                                </div>
                              )}
                            </div>
                            <button
                              type="button"
                              onClick={() => dismissNotification(entry.id)}
                              aria-label="移除条目"
                              title="移除"
                              className="min-w-6 min-h-6 w-6 h-6 -mr-1 -mt-0.5 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] shrink-0"
                            >
                              <X size={14} strokeWidth={1.5} aria-hidden="true" />
                            </button>
                          </div>
                        ))}
                      </div>
                    </section>
                  )}
                </>
              )}
            </div>
          </div>
        </div>
      )}
    </OperationCenterContext.Provider>
  );
}

/** Backward-compatible provider wrapper for callers migrating from `OperationTrackerProvider`. */
export function OperationTrackerProvider({
  value = false,
  enabled,
  children,
}: {
  value?: boolean;
  enabled?: boolean;
  children: ReactNode;
}) {
  return <OperationCenterProvider enabled={enabled ?? value}>{children}</OperationCenterProvider>;
}

/**
 * Compact TopBar trigger button opening the unified Progress & Notification drawer.
 * Displays an icon-only idle state, a breathing live numeric badge while active, and a failed badge/dot.
 */
export function OperationCenterTrigger() {
  const { enabled, activeCount, failedCount, drawerOpen, drawerId, openDrawer } =
    useOperationCenter();

  if (!enabled) {
    return null;
  }

  const ariaLabel =
    activeCount > 0 && failedCount > 0
      ? `进度通知（${activeCount} 项进行中，${failedCount} 项失败）`
      : activeCount > 0
        ? `进度通知（${activeCount} 项进行中）`
        : failedCount > 0
          ? `进度通知（${failedCount} 项失败）`
          : '进度通知';

  const isActive = activeCount > 0;
  const isFailedOnly = !isActive && failedCount > 0;

  return (
    <button
      type="button"
      aria-label={ariaLabel}
      title={ariaLabel}
      aria-expanded={drawerOpen}
      aria-controls={drawerOpen && drawerId ? drawerId : undefined}
      onClick={() => openDrawer()}
      className={[
        'inline-flex items-center justify-center h-9 rounded-[8px] border whitespace-nowrap cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] shadow-[var(--shadow-xs)] shrink-0',
        isActive
          ? 'px-2.5 gap-1.5 border-[var(--color-status-info-border)] bg-[var(--color-status-info-bg)]/80 hover:bg-[var(--color-status-info-bg)] text-[var(--color-status-info)]'
          : isFailedOnly
            ? 'px-2.5 gap-1.5 border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)]/70 hover:bg-[var(--color-status-danger-bg)] text-[var(--color-status-danger)]'
            : 'w-9 border-[var(--color-border)] bg-[var(--color-surface)] text-[var(--color-ink-secondary)] hover:bg-[var(--color-surface-subtle)] hover:border-[var(--color-border-strong)] hover:text-[var(--color-ink)]',
      ].join(' ')}
    >
      {isActive ? (
        <>
          <Bell size={16} strokeWidth={1.5} aria-hidden="true" className="shrink-0" />
          <span className="relative inline-flex items-center justify-center">
            <span
              aria-hidden="true"
              className="pointer-events-none absolute inset-0 rounded-full bg-[var(--color-status-info-dot)] cloudex-breathe-ring"
            />
            <span
              data-testid="op-center-active-badge"
              className="relative inline-flex items-center justify-center min-w-5 h-5 px-1 rounded-full bg-[var(--color-status-info)] text-[var(--color-accent-ink)] font-mono text-[11px] font-semibold leading-none tabular-nums cloudex-breathe-badge"
            >
              {activeCount}
            </span>
          </span>
          {failedCount > 0 && (
            <span
              data-testid="op-center-failed-dot"
              aria-hidden="true"
              className="h-2 w-2 rounded-full bg-[var(--color-status-danger-dot)] shrink-0"
            />
          )}
        </>
      ) : isFailedOnly ? (
        <>
          <Bell size={16} strokeWidth={1.5} aria-hidden="true" className="shrink-0" />
          <span
            data-testid="op-center-failed-dot"
            className="inline-flex items-center justify-center min-w-5 h-5 px-1 rounded-full bg-[var(--color-status-danger-dot)] text-[var(--color-accent-ink)] font-mono text-[11px] font-semibold leading-none tabular-nums"
          >
            {failedCount}
          </span>
        </>
      ) : (
        <Bell size={16} strokeWidth={1.5} aria-hidden="true" />
      )}
    </button>
  );
}
