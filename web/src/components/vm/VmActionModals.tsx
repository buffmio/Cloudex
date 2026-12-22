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
import { AlertTriangle, Plus, RefreshCw, Trash2, X } from 'lucide-react';
import { useCallback, useEffect, useId, useMemo, useRef, useState, type FormEvent, type ReactNode } from 'react';
import { ApiError, apiFetch } from '../../lib/api';
import type { CloudProvider, ProviderCapabilities } from '../../lib/capabilities';
import {
  extractAzureResourceGroup,
  formatMemoryGiB,
  formatOsType,
  formatResourceId,
  formatResourceLabelWithId,
  isSystemInternalTag,
  mapVmStatus,
} from '../../lib/format';
import { useDialogFocus } from '../../lib/keyboard';
import { validateVmPassword } from '../../lib/password';
import { useOperationCenter } from '../layout/OperationTrackerBar';
import { CopyIdButton } from '../resources/ResourceShared';
import { Button } from '../ui/Button';
import { Input } from '../ui/Input';
import { PasswordRuleList } from '../ui/PasswordRuleList';
import { SegmentedControl } from '../ui/SegmentedControl';
import { Select } from '../ui/Select';

const MODAL_BODY_CLASS = 'p-6 overflow-y-auto overscroll-contain flex-1 min-h-0 flex flex-col gap-4';
const MODAL_FOOTER_CLASS =
  'px-6 py-4 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex items-center justify-end gap-2 shrink-0';
const MODAL_TEXTAREA_CLASS =
  'p-3 rounded-[8px] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-xs)] text-[13px] font-normal text-[var(--color-ink)] placeholder:text-[var(--color-ink-muted)] transition-colors duration-150 ease-[var(--ease-out)] hover:border-[var(--color-border-strong)] focus:border-[var(--color-ink)] disabled:cursor-not-allowed disabled:bg-[var(--color-surface-subtle)] disabled:text-[var(--color-ink-muted)] disabled:opacity-65';

export interface VMDisk {
  id: string;
  account_id: string;
  provider: CloudProvider;
  region_id: string;
  zone_id: string;
  external_id: string;
  name: string;
  status: string;
  disk_type: string;
  size_gb: number;
  is_system: boolean;
  attach_status?: string;
  vm_external_id?: string;
  delete_with_instance: boolean;
  iops: number;
  throughput_mbps: number;
  tags: Record<string, string>;
  synced_at?: string | null;
}

export interface VMEip {
  id: string;
  account_id: string;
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
  tags: Record<string, string>;
  synced_at?: string | null;
}

export interface SecurityGroupRuleItem {
  id?: string;
  direction: string;
  action: string;
  protocol: string;
  ports: string;
  cidr: string;
  priority: number;
  description?: string;
}

export interface VMSecurityGroup {
  id: string;
  account_id: string;
  provider: CloudProvider;
  region_id: string;
  zone_id: string;
  external_id: string;
  name: string;
  status: string;
  vpc_external_id: string;
  description: string;
  rules: SecurityGroupRuleItem[];
  tags: Record<string, string>;
  metadata?: Record<string, unknown>;
  synced_at?: string | null;
}

export interface VMDeleteCleanupHint {
  resource_group?: string;
  can_delete_resource_group: boolean;
  shared_vm_count_in_rg: number;
}

export interface VMOperationItem {
  id: string;
  account_id: string;
  region_id: string;
  vm_instance_id?: string | null;
  vm_name?: string;
  vm_external_id?: string;
  action: string;
  params_summary: Record<string, unknown>;
  status: string;
  error_message?: string;
  initiated_by?: string | null;
  username?: string;
  started_at: string;
  finished_at?: string | null;
}

export interface VMDetail {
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
  disks: VMDisk[];
  eips: VMEip[];
  security_groups: VMSecurityGroup[];
  capabilities: ProviderCapabilities;
  recent_operations: VMOperationItem[];
  delete_cleanup_hint?: VMDeleteCleanupHint;
}

export interface VMOperationAccepted {
  operation_id: string;
  account_id: string;
  region_id: string;
  vm_id?: string;
  action: string;
  status: string;
}

export interface CloudSkuItem {
  name: string;
  instance_type_family?: string;
  region_id: string;
  zone_id?: string;
  vcpu: number;
  memory_mb: number;
  cpu_arch?: string;
  status: string;
}

export interface CloudImageItem {
  id?: string;
  external_id: string;
  region_id: string;
  zone_id?: string;
  name: string;
  status: string;
  os_type: string;
  os_distribution?: string;
  os_version?: string;
  os_arch: string;
  size_gb: number;
  owner_type: string;
}

export interface SSHCredentialOption {
  id: string;
  name: string;
  username: string;
  auth_type: 'key' | 'password' | string;
  scope?: string;
  group_name?: string;
}

export type VmActionModalType =
  | 'stop'
  | 'change_config'
  | 'rebuild_root'
  | 'deploy'
  | 'rename'
  | 'tags'
  | 'save_image'
  | 'delete'
  | null;

export interface VmActionModalsProps {
  vm: VMDetail;
  activeModal: VmActionModalType;
  onClose: () => void;
  onOperationAccepted: (accepted: VMOperationAccepted) => void;
  onSyncCompleted: (message: string) => void;
}

function extractErrorMessage(err: unknown, fallback: string): string {
  if (err instanceof ApiError) return err.message;
  if (err instanceof Error && err.message) return err.message;
  return fallback;
}

function useVmModalErrorHandler(actionLabel: string) {
  const queryClient = useQueryClient();
  const { notify } = useOperationCenter();

  return useCallback(
    (err: unknown) => {
      const msg = extractErrorMessage(err, `${actionLabel}请求失败`);
      notify({
        tone: 'danger',
        title: `${actionLabel}失败`,
        message: msg,
      });
      if (err instanceof ApiError && err.code === 'OPERATION_IN_PROGRESS') {
        void queryClient.invalidateQueries({ queryKey: ['operations', 'global'] });
      }
    },
    [actionLabel, notify, queryClient],
  );
}

interface ModalShellProps {
  title: string;
  subtitle?: string;
  subtitleTitle?: string;
  maxWidthClass?: string;
  isSubmitting?: boolean;
  onClose: () => void;
  children: ReactNode;
}

function ModalShell({
  title,
  subtitle,
  subtitleTitle,
  maxWidthClass = 'max-w-[520px]',
  isSubmitting = false,
  onClose,
  children,
}: ModalShellProps) {
  const dialogRef = useRef<HTMLDivElement | null>(null);
  const titleId = useId();

  useDialogFocus(true, dialogRef, {
    onEscape: () => {
      if (!isSubmitting) {
        onClose();
      }
    },
  });

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-[var(--color-ink)]/35 px-4 py-6 overflow-hidden overscroll-contain"
      onMouseDown={(event) => {
        if (event.target === event.currentTarget && !isSubmitting) {
          onClose();
        }
      }}
    >
      <div
        ref={dialogRef}
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        className={`cloudex-overlay-enter w-full ${maxWidthClass} max-h-[90vh] max-h-[90dvh] flex flex-col rounded-[16px] bg-[var(--color-surface)] border border-[var(--color-border)] shadow-[var(--shadow-lg)] overflow-hidden`}
      >
        <div className="px-6 py-4 border-b border-[var(--color-border)] flex items-center justify-between gap-3 shrink-0">
          <div className="min-w-0">
            <h2 id={titleId} className="text-[15px] font-semibold text-[var(--color-ink)] truncate">
              {title}
            </h2>
            {subtitle && (
              <p
                className="mt-0.5 text-[12px] text-[var(--color-ink-muted)] font-mono truncate"
                title={subtitleTitle ?? subtitle}
              >
                {subtitle}
              </p>
            )}
          </div>
          <button
            type="button"
            onClick={onClose}
            disabled={isSubmitting}
            aria-label="关闭弹窗"
            className="w-7 h-7 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-ink)] transition-colors duration-150 ease-[var(--ease-out)] cursor-pointer disabled:opacity-50 shrink-0"
          >
            <X size={16} strokeWidth={1.5} aria-hidden="true" />
          </button>
        </div>

        <div className="flex flex-col flex-1 min-h-0 overflow-hidden">{children}</div>
      </div>
    </div>
  );
}

function ErrorAlert({ message }: { message: string | null }) {
  if (!message) return null;
  return (
    <div
      role="alert"
      className="rounded-[8px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-3 py-2 text-[12px] text-[var(--color-status-danger)]"
    >
      {message}
    </div>
  );
}

/**
 * Orchestrates all single-VM lifecycle & configuration modals on InstanceDetailPage.
 */
export function VmActionModals({
  vm,
  activeModal,
  onClose,
  onOperationAccepted,
  onSyncCompleted,
}: VmActionModalsProps) {
  if (!activeModal) {
    return null;
  }

  switch (activeModal) {
    case 'stop':
      return (
        <StopVmDialog
          vm={vm}
          onClose={onClose}
          onOperationAccepted={onOperationAccepted}
        />
      );
    case 'change_config':
      return (
        <ChangeConfigDialog
          vm={vm}
          onClose={onClose}
          onOperationAccepted={onOperationAccepted}
        />
      );
    case 'rebuild_root':
      return (
        <RebuildRootDialog
          vm={vm}
          onClose={onClose}
          onOperationAccepted={onOperationAccepted}
        />
      );
    case 'deploy':
      return (
        <DeployVmDialog
          vm={vm}
          onClose={onClose}
          onOperationAccepted={onOperationAccepted}
        />
      );
    case 'rename':
      return (
        <UpdateNameDialog
          vm={vm}
          onClose={onClose}
          onSyncCompleted={onSyncCompleted}
        />
      );
    case 'tags':
      return (
        <SetTagsDialog
          vm={vm}
          onClose={onClose}
          onSyncCompleted={onSyncCompleted}
        />
      );
    case 'save_image':
      return (
        <SaveImageDialog
          vm={vm}
          onClose={onClose}
          onOperationAccepted={onOperationAccepted}
        />
      );
    case 'delete':
      return (
        <DeleteVmDialog
          vm={vm}
          onClose={onClose}
          onOperationAccepted={onOperationAccepted}
        />
      );
  }
}

function StopVmDialog({
  vm,
  onClose,
  onOperationAccepted,
}: {
  vm: VMDetail;
  onClose: () => void;
  onOperationAccepted: (accepted: VMOperationAccepted) => void;
}) {
  const [force, setForce] = useState(false);
  const [stopCharging, setStopCharging] = useState(false);
  const handleError = useVmModalErrorHandler('关机');

  const mutation = useMutation({
    mutationFn: () =>
      apiFetch<VMOperationAccepted>(`/api/v1/vms/${vm.id}/stop`, {
        method: 'POST',
        json: { force, stop_charging: stopCharging },
      }),
    onSuccess: (res) => {
      onOperationAccepted(res);
      onClose();
    },
    onError: handleError,
  });

  const handleSubmit = (event: FormEvent) => {
    event.preventDefault();
    if (mutation.isPending) return;
    mutation.mutate();
  };

  return (
    <ModalShell
      title="关机确认"
      subtitle={formatResourceLabelWithId(vm.name, vm.external_id)}
      subtitleTitle={vm.external_id}
      maxWidthClass="max-w-[440px]"
      isSubmitting={mutation.isPending}
      onClose={onClose}
    >
      <form onSubmit={handleSubmit} className="flex flex-col flex-1 min-h-0">
        <div className={MODAL_BODY_CLASS}>
        <p className="text-[13px] text-[var(--color-ink-secondary)]">
          优先正常关机以避免数据丢失
        </p>

        <div className="flex flex-col gap-2.5 rounded-[8px] border border-[var(--color-border)] bg-[var(--color-ground)] p-3">
          <label className="flex items-center gap-2 text-[12px] text-[var(--color-ink)] cursor-pointer">
            <input
              type="checkbox"
              checked={force}
              onChange={(e) => setForce(e.target.checked)}
              disabled={mutation.isPending}
              className="h-4 w-4 rounded-[4px] border-[var(--color-border-strong)] accent-[var(--color-ink)]"
            />
            <span>强制关机（直接断电）</span>
          </label>

          <label className="flex items-center gap-2 text-[12px] text-[var(--color-ink)] cursor-pointer">
            <input
              type="checkbox"
              checked={stopCharging}
              onChange={(e) => setStopCharging(e.target.checked)}
              disabled={mutation.isPending}
              className="h-4 w-4 rounded-[4px] border-[var(--color-border-strong)] accent-[var(--color-ink)]"
            />
            <span>关机不计费（若云厂商支持）</span>
          </label>
        </div>

        <ErrorAlert
          message={mutation.isError ? extractErrorMessage(mutation.error, '关机请求失败') : null}
        />
        </div>

        <div className={MODAL_FOOTER_CLASS}>
          <Button tone="secondary" onClick={onClose} disabled={mutation.isPending}>
            取消
          </Button>
          <Button type="submit" tone="primary" loading={mutation.isPending}>
            确认关机
          </Button>
        </div>
      </form>
    </ModalShell>
  );
}

function ChangeConfigDialog({
  vm,
  onClose,
  onOperationAccepted,
}: {
  vm: VMDetail;
  onClose: () => void;
  onOperationAccepted: (accepted: VMOperationAccepted) => void;
}) {
  const [selectedSku, setSelectedSku] = useState(vm.instance_type);
  const [customType, setCustomType] = useState('');
  const [useCustom, setUseCustom] = useState(false);
  const [filterText, setFilterText] = useState('');
  const [forceRefreshToken, setForceRefreshToken] = useState(0);

  const isStopped = vm.status.toLowerCase() === 'stopped';

  const skusQuery = useQuery({
    queryKey: ['metadata', 'skus', vm.account_id, vm.region_id, vm.zone_id, forceRefreshToken],
    queryFn: () => {
      const params = new URLSearchParams({
        account_id: vm.account_id,
        region_id: vm.region_id,
      });
      if (vm.provider === 'google' && vm.zone_id) {
        params.set('zone_id', vm.zone_id);
      }
      if (forceRefreshToken > 0) {
        params.set('force_refresh', 'true');
      }
      return apiFetch<CloudSkuItem[]>(`/api/v1/metadata/skus?${params.toString()}`);
    },
  });

  const filteredSkus = useMemo(() => {
    const list = skusQuery.data ?? [];
    const q = filterText.trim().toLowerCase();
    if (!q) return list.slice(0, 30);
    return list.filter((sku) => sku.name.toLowerCase().includes(q)).slice(0, 30);
  }, [skusQuery.data, filterText]);

  const chosenSkuObj = useMemo(
    () => (skusQuery.data ?? []).find((s) => s.name === selectedSku),
    [skusQuery.data, selectedSku],
  );

  const handleError = useVmModalErrorHandler('变更配置');

  const mutation = useMutation({
    mutationFn: () => {
      const targetType = useCustom ? customType.trim() : selectedSku.trim();
      const body: Record<string, unknown> = {
        instance_type: targetType,
      };
      if (!useCustom && chosenSkuObj) {
        body.vcpu = chosenSkuObj.vcpu;
        body.memory_mb = chosenSkuObj.memory_mb;
      }
      return apiFetch<VMOperationAccepted>(`/api/v1/vms/${vm.id}/change-config`, {
        method: 'POST',
        json: body,
      });
    },
    onSuccess: (res) => {
      onOperationAccepted(res);
      onClose();
    },
    onError: handleError,
  });

  const targetType = useCustom ? customType.trim() : selectedSku.trim();

  return (
    <ModalShell
      title="变更实例规格"
      subtitle={`当前规格：${vm.instance_type} (${vm.vcpu} vCPU / ${formatMemoryGiB(vm.memory_mb)})`}
      maxWidthClass="max-w-[600px]"
      isSubmitting={mutation.isPending}
      onClose={onClose}
    >
      <form
        onSubmit={(e) => {
          e.preventDefault();
          if (mutation.isPending || !isStopped || !targetType) return;
          mutation.mutate();
        }}
        className="flex flex-col flex-1 min-h-0"
      >
        <div className={MODAL_BODY_CLASS}>
        {!isStopped && (
          <div
            role="status"
            className="rounded-[8px] border border-[var(--color-status-warning-border)] bg-[var(--color-status-warning-bg)] px-3 py-2.5 text-[12px] text-[var(--color-status-warning)] flex items-start gap-2"
          >
            <AlertTriangle size={14} strokeWidth={1.5} className="shrink-0 mt-0.5" aria-hidden="true" />
            <span>
              需先关机才可变更规格，当前状态：{mapVmStatus(vm.status, vm.metadata).label}
            </span>
          </div>
        )}

        <div className="flex items-center justify-between gap-2">
          <SegmentedControl
            ariaLabel="规格选择方式"
            value={useCustom ? 'custom' : 'catalog'}
            disabled={mutation.isPending}
            onChange={(next) => setUseCustom(next === 'custom')}
            options={[
              { value: 'catalog', label: '区域规格目录' },
              { value: 'custom', label: '手填规格名' },
            ]}
          />

          {!useCustom && (
            <Button
              tone="secondary"
              size="sm"
              disabled={mutation.isPending}
              loading={skusQuery.isFetching}
              onClick={() => setForceRefreshToken((n) => n + 1)}
            >
              {!skusQuery.isFetching && (
                <RefreshCw size={14} strokeWidth={1.5} aria-hidden="true" />
              )}
              <span>刷新规格缓存</span>
            </Button>
          )}
        </div>

        {!useCustom ? (
          <div className="flex flex-col gap-2">
            <Input
              size="md"
              type="search"
              value={filterText}
              disabled={mutation.isPending}
              onChange={(e) => setFilterText(e.target.value)}
              placeholder="筛选规格，如 c7i.2xlarge"
              aria-label="筛选目标规格"
              className="w-full font-mono"
            />
            <div className="max-h-[220px] overflow-y-auto rounded-[8px] border border-[var(--color-border)] divide-y divide-[var(--color-border)]">
              {skusQuery.isLoading ? (
                <div className="py-6 text-center text-[12px] text-[var(--color-ink-muted)]">
                  加载中…
                </div>
              ) : filteredSkus.length === 0 ? (
                <div className="py-6 text-center text-[12px] text-[var(--color-ink-muted)]">
                  无匹配规格，可切换「手填规格名」
                </div>
              ) : (
                filteredSkus.map((sku) => {
                  const selected = selectedSku === sku.name;
                  return (
                    <label
                      key={`${sku.name}-${sku.zone_id ?? ''}`}
                      className={[
                        'px-3 py-2 flex items-center justify-between gap-3 cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] text-[12px]',
                        selected
                          ? 'bg-[var(--color-surface-selected)] shadow-[inset_3px_0_0_var(--color-ink)]'
                          : 'hover:bg-[var(--color-surface-subtle)]',
                      ].join(' ')}
                    >
                      <span className="inline-flex items-center gap-2 min-w-0">
                        <input
                          type="radio"
                          name="target-sku"
                          value={sku.name}
                          checked={selected}
                          disabled={mutation.isPending}
                          onChange={() => setSelectedSku(sku.name)}
                          className="accent-[var(--color-ink)]"
                        />
                        <span className="font-mono font-medium text-[var(--color-ink)] truncate">
                          {sku.name}
                        </span>
                      </span>
                      <span className="font-mono text-[var(--color-ink-secondary)] tabular-nums shrink-0">
                        {sku.vcpu} vCPU / {formatMemoryGiB(sku.memory_mb)}
                      </span>
                    </label>
                  );
                })
              )}
            </div>
          </div>
        ) : (
          <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
            <span>目标规格</span>
            <Input
              size="md"
              type="text"
              value={customType}
              disabled={mutation.isPending}
              onChange={(e) => setCustomType(e.target.value)}
              placeholder="c7i.2xlarge"
              className="w-full font-mono font-normal"
            />
          </label>
        )}

        <ErrorAlert
          message={mutation.isError ? extractErrorMessage(mutation.error, '变更规格请求失败') : null}
        />
        </div>

        <div className={MODAL_FOOTER_CLASS}>
          <Button tone="secondary" onClick={onClose} disabled={mutation.isPending}>
            取消
          </Button>
          <Button
            type="submit"
            tone="primary"
            disabled={!isStopped || !targetType}
            loading={mutation.isPending}
          >
            确认变更规格
          </Button>
        </div>
      </form>
    </ModalShell>
  );
}

function RebuildRootDialog({
  vm,
  onClose,
  onOperationAccepted,
}: {
  vm: VMDetail;
  onClose: () => void;
  onOperationAccepted: (accepted: VMOperationAccepted) => void;
}) {
  const [imageSource, setImageSource] = useState<'public' | 'custom' | 'manual'>('public');
  const [imageId, setImageId] = useState(vm.image_id);
  const [osType, setOsType] = useState(vm.os_type || 'linux');
  const [sysSizeGb, setSysSizeGb] = useState('');
  const [authMode, setAuthMode] = useState<'credential' | 'public_key' | 'password'>('credential');
  const [credentialId, setCredentialId] = useState('');
  const [accountUser, setAccountUser] = useState('');
  const [publicKey, setPublicKey] = useState('');
  const [password, setPassword] = useState('');
  const [confirmPassword, setConfirmPassword] = useState('');
  const [confirmTouched, setConfirmTouched] = useState(false);
  const [showPassword, setShowPassword] = useState(false);
  const [validationError, setValidationError] = useState<string | null>(null);
  const passwordInputId = useId();
  const confirmPasswordInputId = useId();
  const confirmMismatchId = useId();

  const publicImagesQuery = useQuery({
    queryKey: ['metadata', 'public-images', vm.account_id, vm.region_id],
    queryFn: () =>
      apiFetch<CloudImageItem[]>(
        `/api/v1/metadata/public-images?account_id=${encodeURIComponent(vm.account_id)}&region_id=${encodeURIComponent(vm.region_id)}`,
      ),
    enabled: imageSource === 'public',
  });

  const ownImagesQuery = useQuery({
    queryKey: ['images', 'self', vm.account_id, vm.region_id],
    queryFn: () =>
      apiFetch<CloudImageItem[]>(
        `/api/v1/images?account_id=${encodeURIComponent(vm.account_id)}&region_id=${encodeURIComponent(vm.region_id)}&owner_type=self&page=1&page_size=100`,
      ),
    enabled: imageSource === 'custom',
  });

  const credsQuery = useQuery({
    queryKey: ['ssh-credentials', 'selectable'],
    queryFn: () => apiFetch<SSHCredentialOption[]>('/api/v1/ssh-credentials?selectable=true'),
  });

  const handleError = useVmModalErrorHandler('重装系统');

  const mutation = useMutation({
    mutationFn: () => {
      const body: Record<string, unknown> = {
        image_id: imageId.trim(),
        os_type: osType,
      };
      const parsedSize = Number.parseInt(sysSizeGb, 10);
      if (Number.isFinite(parsedSize) && parsedSize > 0) {
        body.sys_size_gb = parsedSize;
      }
      if (accountUser.trim()) {
        body.account = accountUser.trim();
      }
      if (authMode === 'credential' && credentialId) {
        body.ssh_credential_id = credentialId;
      } else if (authMode === 'public_key' && publicKey.trim()) {
        body.public_key = publicKey.trim();
      } else if (authMode === 'password' && password) {
        body.password = password;
      }
      return apiFetch<VMOperationAccepted>(`/api/v1/vms/${vm.id}/rebuild-root`, {
        method: 'POST',
        json: body,
      });
    },
    onSuccess: (res) => {
      onOperationAccepted(res);
      onClose();
    },
    onError: handleError,
  });

  const handleSubmit = (event: FormEvent) => {
    event.preventDefault();
    if (mutation.isPending) return;
    setValidationError(null);
    if (!imageId.trim()) {
      setValidationError('请选择或填写目标系统镜像 ID');
      return;
    }
    if (authMode === 'public_key' && !publicKey.trim()) {
      setValidationError('请输入 SSH 公钥');
      return;
    }
    if (authMode === 'password') {
      if (!password) {
        setValidationError('请设置新登录密码');
        return;
      }
      const pwCheck = validateVmPassword(password);
      if (!pwCheck.valid) {
        setValidationError(pwCheck.message ?? '实例密码不符合复杂度要求');
        return;
      }
      if (password !== confirmPassword) {
        setConfirmTouched(true);
        setValidationError('两次输入的密码不一致');
        return;
      }
    }
    mutation.mutate();
  };

  const vmPwCheck = validateVmPassword(password);
  const vmPwMatch = Boolean(password) && password === confirmPassword;
  const showMismatch = confirmTouched && confirmPassword.length > 0 && !vmPwMatch;

  const handleAuthModeChange = (nextMode: 'credential' | 'public_key' | 'password') => {
    setAuthMode(nextMode);
    setConfirmPassword('');
    setConfirmTouched(false);
    setShowPassword(false);
    setValidationError(null);
  };

  const activeError =
    validationError ??
    (mutation.isError ? extractErrorMessage(mutation.error, '重装系统失败') : null);

  return (
    <ModalShell
      title="重装系统"
      subtitle={`${vm.name || formatResourceId(vm.external_id)} (${vm.region_id})`}
      subtitleTitle={vm.external_id}
      maxWidthClass="max-w-[600px]"
      isSubmitting={mutation.isPending}
      onClose={onClose}
    >
      <form onSubmit={handleSubmit} className="flex flex-col flex-1 min-h-0">
        <div className={MODAL_BODY_CLASS}>
        <div className="rounded-[8px] border border-[var(--color-status-warning-border)] bg-[var(--color-status-warning-bg)] px-3 py-2 text-[12px] text-[var(--color-status-warning)]">
          重装将清空系统盘数据，并可能变更 SSH 主机指纹
        </div>

        <div className="flex flex-col gap-2">
          <div className="flex items-center justify-between gap-2">
            <span className="text-[12px] font-medium text-[var(--color-ink)]">目标镜像</span>
            <SegmentedControl
              ariaLabel="目标镜像来源"
              value={imageSource}
              disabled={mutation.isPending}
              onChange={setImageSource}
              options={[
                { value: 'public', label: '官方镜像' },
                { value: 'custom', label: '自有镜像' },
                { value: 'manual', label: '手填镜像 ID' },
              ]}
            />
          </div>

          {imageSource === 'public' && (
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-2 max-h-[208px] overflow-y-auto overscroll-contain p-1 -m-1">
              {publicImagesQuery.isLoading ? (
                <div className="col-span-2 py-4 text-center text-[12px] text-[var(--color-ink-muted)]">
                  加载中…
                </div>
              ) : (
                (publicImagesQuery.data ?? []).map((img) => {
                  const selected = imageId === img.external_id;
                  return (
                    <button
                      key={img.external_id}
                      type="button"
                      disabled={mutation.isPending}
                      onClick={() => {
                        setImageId(img.external_id);
                        if (img.os_type) setOsType(img.os_type);
                      }}
                      className={[
                        'p-2.5 rounded-[8px] border text-left cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] min-w-0',
                        selected
                          ? 'border-[var(--color-ink)] bg-[var(--color-surface-selected)]'
                          : 'border-[var(--color-border)] bg-[var(--color-surface)] hover:bg-[var(--color-surface-subtle)]',
                      ].join(' ')}
                    >
                      <div className="text-[12px] font-medium text-[var(--color-ink)] truncate">
                        {img.name}
                      </div>
                      <div
                        className="mt-0.5 font-mono text-[11px] text-[var(--color-ink-muted)] truncate"
                        title={img.external_id}
                      >
                        {img.os_arch} · {formatOsType(img.os_type)}
                      </div>
                    </button>
                  );
                })
              )}
            </div>
          )}

          {imageSource === 'custom' && (
            <div className="max-h-[180px] overflow-y-auto overscroll-contain rounded-[8px] border border-[var(--color-border)] divide-y divide-[var(--color-border)]">
              {ownImagesQuery.isLoading ? (
                <div className="py-4 text-center text-[12px] text-[var(--color-ink-muted)]">
                  加载中…
                </div>
              ) : (ownImagesQuery.data ?? []).length === 0 ? (
                <div className="py-4 text-center text-[12px] text-[var(--color-ink-muted)]">
                  当前区域暂无自有镜像
                </div>
              ) : (
                (ownImagesQuery.data ?? []).map((img) => {
                  const selected = imageId === img.external_id;
                  return (
                    <button
                      key={img.external_id}
                      type="button"
                      disabled={mutation.isPending}
                      onClick={() => {
                        setImageId(img.external_id);
                        if (img.os_type) setOsType(img.os_type);
                      }}
                      className={[
                        'w-full px-3 py-2 text-left flex items-center justify-between gap-2 cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] text-[12px] focus-visible:outline-offset-[-2px]',
                        selected
                          ? 'bg-[var(--color-surface-selected)] font-medium shadow-[inset_3px_0_0_var(--color-ink)]'
                          : 'hover:bg-[var(--color-surface-subtle)]',
                      ].join(' ')}
                    >
                      <span className="font-medium text-[var(--color-ink)] truncate">{img.name}</span>
                      <span
                        className="font-mono text-[12px] text-[var(--color-ink-muted)] shrink-0 truncate max-w-[240px]"
                        title={img.external_id}
                      >
                        {formatResourceId(img.external_id)}
                      </span>
                    </button>
                  );
                })
              )}
            </div>
          )}

          {imageSource !== 'manual' && imageId && (
            <div className="rounded-[8px] border border-[var(--color-border)] bg-[var(--color-ground)] px-3 py-2 flex items-center justify-between gap-3 text-[12px]">
              <span className="text-[var(--color-ink-muted)] shrink-0">已选镜像 ID</span>
              <span
                className="font-mono text-[var(--color-ink)] break-all text-right"
                title={imageId}
              >
                {formatResourceId(imageId)}
              </span>
            </div>
          )}

          {imageSource === 'manual' && (
            <Input
              size="md"
              type="text"
              value={imageId}
              disabled={mutation.isPending}
              onChange={(e) => setImageId(e.target.value)}
              placeholder="输入 AMI ID / Azure URN / GCP Image Path"
              aria-label="目标镜像 ID"
              className="w-full font-mono"
            />
          )}

          <div className="grid grid-cols-2 gap-3">
            <label className="flex flex-col gap-1 text-[12px] text-[var(--color-ink-secondary)]">
              <span>系统类型</span>
              <Select
                ariaLabel="系统类型"
                size="md"
                value={osType}
                disabled={mutation.isPending}
                onChange={setOsType}
                options={[
                  { value: 'linux', label: 'Linux' },
                  { value: 'windows', label: 'Windows' },
                ]}
                className="w-full"
              />
            </label>
            <label className="flex flex-col gap-1 text-[12px] text-[var(--color-ink-secondary)]">
              <span>系统盘大小 (GiB)</span>
              <Input
                size="md"
                type="number"
                min={20}
                value={sysSizeGb}
                disabled={mutation.isPending}
                onChange={(e) => setSysSizeGb(e.target.value)}
                placeholder="留空不变"
                className="w-full font-mono"
              />
            </label>
          </div>
        </div>

        <div className="flex flex-col gap-2">
          <div className="flex items-center justify-between">
            <span className="text-[12px] font-medium text-[var(--color-ink)]">重装后登录凭据</span>
            <SegmentedControl
              ariaLabel="重装后登录凭据方式"
              value={authMode}
              disabled={mutation.isPending}
              onChange={handleAuthModeChange}
              options={[
                { value: 'credential', label: '托管凭据' },
                { value: 'public_key', label: '粘贴公钥' },
                { value: 'password', label: '设置密码' },
              ]}
            />
          </div>

          <label className="flex flex-col gap-1 text-[12px] text-[var(--color-ink-secondary)]">
            <span>用户名（可选）</span>
            <Input
              size="md"
              type="text"
              value={accountUser}
              disabled={mutation.isPending}
              onChange={(e) => setAccountUser(e.target.value)}
              placeholder="留空沿用凭据或系统默认"
              className="w-full font-mono"
            />
          </label>

          {authMode === 'credential' && (
            <Select
              ariaLabel="托管 SSH 凭据"
              size="md"
              value={credentialId}
              disabled={mutation.isPending}
              onChange={setCredentialId}
              options={[
                { value: '', label: '不指定托管凭据' },
                ...(credsQuery.data ?? [])
                  .filter((c) => c.auth_type === 'key')
                  .map((c) => ({
                    value: c.id,
                    label: `${c.name} (${c.username} · ${c.auth_type})`,
                  })),
              ]}
              className="w-full"
            />
          )}

          {authMode === 'public_key' && (
            <textarea
              rows={3}
              aria-label="SSH 公钥"
              value={publicKey}
              disabled={mutation.isPending}
              onChange={(e) => setPublicKey(e.target.value)}
              placeholder="ssh-ed25519 AAAA..."
              className={`${MODAL_TEXTAREA_CLASS} font-mono`}
            />
          )}

          {authMode === 'password' && (
            <div className="flex flex-col gap-2.5">
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <div className="flex flex-col gap-1 text-[12px] text-[var(--color-ink-secondary)]">
                  <label htmlFor={passwordInputId}>新登录密码</label>
                  <div className="relative flex items-center">
                    <Input
                      id={passwordInputId}
                      size="md"
                      type={showPassword ? 'text' : 'password'}
                      autoComplete="new-password"
                      value={password}
                      disabled={mutation.isPending}
                      onChange={(e) => {
                        setPassword(e.target.value);
                        setValidationError(null);
                      }}
                      placeholder="输入新密码"
                      className="w-full pr-12 font-mono"
                    />
                    <button
                      type="button"
                      onClick={() => setShowPassword((prev) => !prev)}
                      aria-label={showPassword ? '隐藏密码' : '显示密码'}
                      aria-pressed={showPassword}
                      className="absolute right-2 rounded-[4px] px-1 text-[12px] text-[var(--color-ink-muted)] hover:text-[var(--color-ink)] transition-colors duration-150 ease-[var(--ease-out)] cursor-pointer"
                    >
                      {showPassword ? '隐藏' : '显示'}
                    </button>
                  </div>
                </div>

                <div className="flex flex-col gap-1 text-[12px] text-[var(--color-ink-secondary)]">
                  <label htmlFor={confirmPasswordInputId}>确认登录密码</label>
                  <Input
                    id={confirmPasswordInputId}
                    size="md"
                    type={showPassword ? 'text' : 'password'}
                    autoComplete="new-password"
                    aria-invalid={showMismatch || undefined}
                    aria-describedby={showMismatch ? confirmMismatchId : undefined}
                    value={confirmPassword}
                    disabled={mutation.isPending}
                    onChange={(e) => {
                      setConfirmPassword(e.target.value);
                      setValidationError(null);
                    }}
                    onBlur={() => setConfirmTouched(true)}
                    placeholder="再次输入密码"
                    className="w-full font-mono"
                  />
                </div>
              </div>

              {showMismatch && (
                <div id={confirmMismatchId} className="text-[12px] text-[var(--color-status-danger)]">
                  两次输入的登录密码不一致
                </div>
              )}

              <PasswordRuleList
                layout="row"
                ariaLabel="密码复杂度要求"
                rules={[
                  { key: 'length', satisfied: vmPwCheck.lengthOk, label: '12–72 位' },
                  {
                    key: 'categories',
                    satisfied: vmPwCheck.categoriesOk,
                    label: '大小写字母、数字、符号至少 3 类',
                  },
                  { key: 'match', satisfied: vmPwMatch, label: '两次密码输入一致' },
                ]}
              />
            </div>
          )}
        </div>

        <ErrorAlert message={activeError} />
        </div>

        <div className={MODAL_FOOTER_CLASS}>
          <Button tone="secondary" onClick={onClose} disabled={mutation.isPending}>
            取消
          </Button>
          <Button type="submit" tone="primary" loading={mutation.isPending}>
            确认重装系统
          </Button>
        </div>
      </form>
    </ModalShell>
  );
}

function DeployVmDialog({
  vm,
  onClose,
  onOperationAccepted,
}: {
  vm: VMDetail;
  onClose: () => void;
  onOperationAccepted: (accepted: VMOperationAccepted) => void;
}) {
  const [username, setUsername] = useState('');
  const [credentialId, setCredentialId] = useState('');
  const [publicKey, setPublicKey] = useState('');
  const [password, setPassword] = useState('');
  const [confirmPassword, setConfirmPassword] = useState('');
  const [confirmTouched, setConfirmTouched] = useState(false);
  const [showPassword, setShowPassword] = useState(false);
  const [deleteKeypair, setDeleteKeypair] = useState(false);
  const [validationError, setValidationError] = useState<string | null>(null);
  const passwordInputId = useId();
  const confirmPasswordInputId = useId();
  const confirmMismatchId = useId();

  const credsQuery = useQuery({
    queryKey: ['ssh-credentials', 'selectable'],
    queryFn: () => apiFetch<SSHCredentialOption[]>('/api/v1/ssh-credentials?selectable=true'),
  });

  const keyCredentials = (credsQuery.data ?? []).filter((c) => c.auth_type === 'key');

  const handleError = useVmModalErrorHandler('重置密码/公钥');

  const mutation = useMutation({
    mutationFn: () => {
      const body: Record<string, unknown> = {};
      if (username.trim()) body.username = username.trim();
      if (credentialId) {
        body.ssh_credential_id = credentialId;
      } else if (publicKey.trim()) {
        body.public_key = publicKey.trim();
      }
      if (password) body.password = password;
      if (deleteKeypair) body.delete_keypair = true;
      return apiFetch<VMOperationAccepted>(`/api/v1/vms/${vm.id}/deploy`, {
        method: 'POST',
        json: body,
      });
    },
    onSuccess: (res) => {
      onOperationAccepted(res);
      onClose();
    },
    onError: handleError,
  });

  const handleSubmit = (event: FormEvent) => {
    event.preventDefault();
    if (mutation.isPending) return;
    setValidationError(null);
    if (credentialId && publicKey.trim()) {
      setValidationError('托管凭据与手动公钥只能二选一');
      return;
    }
    if (!credentialId && !publicKey.trim() && !password && !confirmPassword && !deleteKeypair) {
      setValidationError('请至少配置一种凭据或勾选清除旧密钥');
      return;
    }
    if (password || confirmPassword) {
      const pwCheck = validateVmPassword(password);
      if (!pwCheck.valid) {
        setValidationError(pwCheck.message ?? '实例密码不符合复杂度要求');
        return;
      }
      if (password !== confirmPassword) {
        setConfirmTouched(true);
        setValidationError('两次输入的密码不一致');
        return;
      }
    }
    mutation.mutate();
  };

  const vmPwCheck = validateVmPassword(password);
  const vmPwMatch = Boolean(password) && password === confirmPassword;
  const showMismatch = confirmTouched && confirmPassword.length > 0 && !vmPwMatch;

  return (
    <ModalShell
      title="在线改密 / 注入公钥"
      subtitle={`${vm.name || formatResourceId(vm.external_id)} (${vm.provider.toUpperCase()})`}
      subtitleTitle={vm.external_id}
      isSubmitting={mutation.isPending}
      onClose={onClose}
    >
      <form onSubmit={handleSubmit} className="flex flex-col flex-1 min-h-0">
        <div className={MODAL_BODY_CLASS}>
        <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
          <span>用户名（可选）</span>
          <Input
            size="md"
            type="text"
            value={username}
            disabled={mutation.isPending}
            onChange={(e) => setUsername(e.target.value)}
            placeholder="留空沿用凭据或系统默认"
            className="w-full font-mono font-normal"
          />
        </label>

        <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
          <span>托管 SSH 凭据</span>
          <Select
            ariaLabel="托管 SSH 凭据"
            size="md"
            value={credentialId}
            disabled={mutation.isPending || Boolean(publicKey.trim())}
            onChange={(next) => {
              setCredentialId(next);
              if (next) {
                setPublicKey('');
              }
              setValidationError(null);
            }}
            options={[
              { value: '', label: '不使用托管凭据' },
              ...keyCredentials.map((c) => ({
                value: c.id,
                label: `${c.name} (${c.username} · ${c.auth_type})`,
              })),
            ]}
            className="w-full font-normal"
          />
        </label>

        <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
          <span>SSH 公钥（可选）</span>
          <textarea
            rows={3}
            aria-label="SSH 公钥"
            value={publicKey}
            disabled={mutation.isPending || Boolean(credentialId)}
            onChange={(e) => {
              const next = e.target.value;
              setPublicKey(next);
              if (next.trim()) {
                setCredentialId('');
              }
              setValidationError(null);
            }}
            placeholder={
              credentialId
                ? '已选托管凭据'
                : 'ssh-ed25519 AAAA...'
            }
            className={`${MODAL_TEXTAREA_CLASS} font-mono`}
          />
        </label>

        <div className="flex flex-col gap-2.5">
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
              <label htmlFor={passwordInputId}>新登录密码（可选）</label>
              <div className="relative flex items-center">
                <Input
                  id={passwordInputId}
                  size="md"
                  type={showPassword ? 'text' : 'password'}
                  aria-label="新登录密码"
                  autoComplete="new-password"
                  value={password}
                  disabled={mutation.isPending}
                  onChange={(e) => {
                    setPassword(e.target.value);
                    setValidationError(null);
                  }}
                  placeholder="输入新密码"
                  className="w-full pr-12 font-mono font-normal"
                />
                <button
                  type="button"
                  onClick={() => setShowPassword((prev) => !prev)}
                  aria-label={showPassword ? '隐藏密码' : '显示密码'}
                  aria-pressed={showPassword}
                  className="absolute right-2 rounded-[4px] px-1 text-[12px] font-normal text-[var(--color-ink-muted)] hover:text-[var(--color-ink)] transition-colors duration-150 ease-[var(--ease-out)] cursor-pointer"
                >
                  {showPassword ? '隐藏' : '显示'}
                </button>
              </div>
            </div>

            <div className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
              <label htmlFor={confirmPasswordInputId}>确认新密码</label>
              <Input
                id={confirmPasswordInputId}
                size="md"
                type={showPassword ? 'text' : 'password'}
                autoComplete="new-password"
                aria-invalid={showMismatch || undefined}
                aria-describedby={showMismatch ? confirmMismatchId : undefined}
                value={confirmPassword}
                disabled={mutation.isPending}
                onChange={(e) => {
                  setConfirmPassword(e.target.value);
                  setValidationError(null);
                }}
                onBlur={() => setConfirmTouched(true)}
                placeholder="再次输入密码"
                className="w-full font-mono font-normal"
              />
            </div>
          </div>

          {showMismatch && (
            <div id={confirmMismatchId} className="text-[12px] text-[var(--color-status-danger)]">
              两次输入的登录密码不一致
            </div>
          )}

          <PasswordRuleList
            layout="row"
            ariaLabel="密码复杂度要求"
            rules={[
              { key: 'length', satisfied: vmPwCheck.lengthOk, label: '12–72 位' },
              {
                key: 'categories',
                satisfied: vmPwCheck.categoriesOk,
                label: '大小写字母、数字、符号至少 3 类',
              },
              { key: 'match', satisfied: vmPwMatch, label: '两次密码输入一致' },
            ]}
          />
        </div>

        <label className="flex items-center gap-2 text-[12px] text-[var(--color-ink-secondary)] cursor-pointer">
          <input
            type="checkbox"
            checked={deleteKeypair}
            disabled={mutation.isPending}
            onChange={(e) => setDeleteKeypair(e.target.checked)}
            className="h-4 w-4 rounded-[4px] border-[var(--color-border-strong)] accent-[var(--color-ink)]"
          />
          <span>重置时清除旧绑定密钥对</span>
        </label>

        <ErrorAlert
          message={
            validationError ??
            (mutation.isError ? extractErrorMessage(mutation.error, '在线改密/注入公钥失败') : null)
          }
        />
        </div>

        <div className={MODAL_FOOTER_CLASS}>
          <Button tone="secondary" onClick={onClose} disabled={mutation.isPending}>
            取消
          </Button>
          <Button type="submit" tone="primary" loading={mutation.isPending}>
            提交重置
          </Button>
        </div>
      </form>
    </ModalShell>
  );
}

function UpdateNameDialog({
  vm,
  onClose,
  onSyncCompleted,
}: {
  vm: VMDetail;
  onClose: () => void;
  onSyncCompleted: (message: string) => void;
}) {
  const [name, setName] = useState(vm.name || '');
  const [validationError, setValidationError] = useState<string | null>(null);
  const handleError = useVmModalErrorHandler('修改名称');

  const mutation = useMutation({
    mutationFn: () =>
      apiFetch(`/api/v1/vms/${vm.id}/name`, {
        method: 'PATCH',
        json: { name: name.trim() },
      }),
    onSuccess: () => {
      onSyncCompleted(`云端实例名称已更新为「${name.trim()}」`);
      onClose();
    },
    onError: handleError,
  });

  const handleSubmit = (event: FormEvent) => {
    event.preventDefault();
    if (mutation.isPending) return;
    setValidationError(null);
    if (!name.trim()) {
      setValidationError('实例名称不能为空');
      return;
    }
    mutation.mutate();
  };

  return (
    <ModalShell
      title="修改云端实例名称"
      subtitle={formatResourceId(vm.external_id)}
      subtitleTitle={vm.external_id}
      maxWidthClass="max-w-[440px]"
      isSubmitting={mutation.isPending}
      onClose={onClose}
    >
      <form onSubmit={handleSubmit} className="flex flex-col flex-1 min-h-0">
        <div className={MODAL_BODY_CLASS}>
        <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
          <span>新实例名称</span>
          <Input
            size="md"
            type="text"
            aria-label="新实例名称"
            value={name}
            onChange={(e) => setName(e.target.value)}
            disabled={mutation.isPending}
            className="w-full font-mono font-normal"
          />
        </label>

        <ErrorAlert
          message={
            validationError ??
            (mutation.isError ? extractErrorMessage(mutation.error, '修改名称失败') : null)
          }
        />
        </div>

        <div className={MODAL_FOOTER_CLASS}>
          <Button tone="secondary" onClick={onClose} disabled={mutation.isPending}>
            取消
          </Button>
          <Button type="submit" tone="primary" loading={mutation.isPending}>
            确认修改
          </Button>
        </div>
      </form>
    </ModalShell>
  );
}

function SetTagsDialog({
  vm,
  onClose,
  onSyncCompleted,
}: {
  vm: VMDetail;
  onClose: () => void;
  onSyncCompleted: (message: string) => void;
}) {
  const initialRows = useMemo(() => {
    const entries = Object.entries(vm.tags ?? {}).filter(([k]) => !isSystemInternalTag(k));
    if (entries.length === 0) {
      return [{ id: 1, key: '', value: '' }];
    }
    return entries.map(([key, value], index) => ({ id: index + 1, key, value }));
  }, [vm.tags]);

  const [rows, setRows] = useState(initialRows);
  const [nextId, setNextId] = useState(initialRows.length + 1);
  const [replace, setReplace] = useState(true);
  const [validationError, setValidationError] = useState<string | null>(null);
  const handleError = useVmModalErrorHandler('设置标签');

  const mutation = useMutation({
    mutationFn: (payload: { tags: Record<string, string>; replace: boolean }) =>
      apiFetch(`/api/v1/vms/${vm.id}/tags`, {
        method: 'PUT',
        json: payload,
      }),
    onSuccess: () => {
      onSyncCompleted('实例云端标签已更新');
      onClose();
    },
    onError: handleError,
  });

  const handleSubmit = (event: FormEvent) => {
    event.preventDefault();
    if (mutation.isPending) return;
    setValidationError(null);
    const tags: Record<string, string> = {};
    for (const row of rows) {
      const k = row.key.trim();
      const v = row.value.trim();
      if (!k && !v) continue;
      if (!k) {
        setValidationError('标签键不能为空');
        return;
      }
      tags[k] = v;
    }
    mutation.mutate({ tags, replace });
  };

  return (
    <ModalShell
      title="管理实例标签"
      subtitle={vm.name || formatResourceId(vm.external_id)}
      subtitleTitle={vm.external_id}
      maxWidthClass="max-w-[480px]"
      isSubmitting={mutation.isPending}
      onClose={onClose}
    >
      <form onSubmit={handleSubmit} className="flex flex-col flex-1 min-h-0">
        <div className={MODAL_BODY_CLASS}>
        <div className="flex items-center justify-between">
          <span className="text-[12px] font-medium text-[var(--color-ink)]">标签键值对</span>
          <Button
            tone="ghost"
            size="sm"
            disabled={mutation.isPending}
            onClick={() => {
              setRows((prev) => [...prev, { id: nextId, key: '', value: '' }]);
              setNextId((id) => id + 1);
            }}
          >
            <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
            <span>添加标签</span>
          </Button>
        </div>

        <div className="flex flex-col gap-2 max-h-[220px] overflow-y-auto overscroll-contain p-1 -m-1">
          {rows.map((row, idx) => (
            <div key={row.id} className="flex items-center gap-2 min-w-0">
              <Input
                size="md"
                type="text"
                value={row.key}
                disabled={mutation.isPending}
                onChange={(e) =>
                  setRows((prev) =>
                    prev.map((r) => (r.id === row.id ? { ...r, key: e.target.value } : r)),
                  )
                }
                placeholder="env"
                aria-label={`实例标签键 ${idx + 1}`}
                className="flex-1 min-w-0 font-mono"
              />
              <span className="text-[12px] text-[var(--color-ink-muted)] font-mono shrink-0">=</span>
              <Input
                size="md"
                type="text"
                value={row.value}
                disabled={mutation.isPending}
                onChange={(e) =>
                  setRows((prev) =>
                    prev.map((r) => (r.id === row.id ? { ...r, value: e.target.value } : r)),
                  )
                }
                placeholder="prod"
                aria-label={`实例标签值 ${idx + 1}`}
                className="flex-1 min-w-0 font-mono"
              />
              <button
                type="button"
                disabled={mutation.isPending}
                onClick={() =>
                  setRows((prev) =>
                    prev.length <= 1
                      ? [{ id: prev[0].id, key: '', value: '' }]
                      : prev.filter((r) => r.id !== row.id),
                  )
                }
                aria-label={`移除标签行 ${idx + 1}`}
                className="w-7 h-7 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-status-danger)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] shrink-0"
              >
                <Trash2 size={14} strokeWidth={1.5} aria-hidden="true" />
              </button>
            </div>
          ))}
        </div>

        <label className="flex items-center gap-2 text-[12px] text-[var(--color-ink-secondary)] cursor-pointer">
          <input
            type="checkbox"
            checked={replace}
            disabled={mutation.isPending}
            onChange={(e) => setReplace(e.target.checked)}
            className="h-4 w-4 rounded-[4px] border-[var(--color-border-strong)] accent-[var(--color-ink)]"
          />
          <span>覆盖原有标签（不勾选则增量合并）</span>
        </label>

        <ErrorAlert
          message={
            validationError ??
            (mutation.isError ? extractErrorMessage(mutation.error, '标签更新失败') : null)
          }
        />
        </div>

        <div className={MODAL_FOOTER_CLASS}>
          <Button tone="secondary" onClick={onClose} disabled={mutation.isPending}>
            取消
          </Button>
          <Button type="submit" tone="primary" loading={mutation.isPending}>
            保存标签
          </Button>
        </div>
      </form>
    </ModalShell>
  );
}

function SaveImageDialog({
  vm,
  onClose,
  onOperationAccepted,
}: {
  vm: VMDetail;
  onClose: () => void;
  onOperationAccepted: (accepted: VMOperationAccepted) => void;
}) {
  const [name, setName] = useState(`${vm.name || 'vm'}-image`);
  const [notes, setNotes] = useState('');
  const [validationError, setValidationError] = useState<string | null>(null);
  const handleError = useVmModalErrorHandler('制作镜像');

  const mutation = useMutation({
    mutationFn: () =>
      apiFetch<VMOperationAccepted>(`/api/v1/vms/${vm.id}/save-image`, {
        method: 'POST',
        json: { name: name.trim(), notes: notes.trim() },
      }),
    onSuccess: (res) => {
      onOperationAccepted(res);
      onClose();
    },
    onError: handleError,
  });

  const handleSubmit = (event: FormEvent) => {
    event.preventDefault();
    if (mutation.isPending) return;
    setValidationError(null);
    if (!name.trim()) {
      setValidationError('请填写镜像名称');
      return;
    }
    mutation.mutate();
  };

  return (
    <ModalShell
      title="保存自定义镜像"
      subtitle={`${vm.name || formatResourceId(vm.external_id)} (${vm.region_id})`}
      subtitleTitle={vm.external_id}
      maxWidthClass="max-w-[460px]"
      isSubmitting={mutation.isPending}
      onClose={onClose}
    >
      <form onSubmit={handleSubmit} className="flex flex-col flex-1 min-h-0">
        <div className={MODAL_BODY_CLASS}>
        <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
          <span>镜像名称</span>
          <Input
            size="md"
            type="text"
            value={name}
            disabled={mutation.isPending}
            onChange={(e) => setName(e.target.value)}
            placeholder="例如 prod-base-202612"
            className="w-full font-mono font-normal"
          />
        </label>

        <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
          <span>备注说明（可选）</span>
          <textarea
            rows={2}
            value={notes}
            disabled={mutation.isPending}
            onChange={(e) => setNotes(e.target.value)}
            placeholder="镜像用途或基线说明"
            className={MODAL_TEXTAREA_CLASS}
          />
        </label>

        <ErrorAlert
          message={
            validationError ??
            (mutation.isError ? extractErrorMessage(mutation.error, '保存镜像请求失败') : null)
          }
        />
        </div>

        <div className={MODAL_FOOTER_CLASS}>
          <Button tone="secondary" onClick={onClose} disabled={mutation.isPending}>
            取消
          </Button>
          <Button type="submit" tone="primary" loading={mutation.isPending}>
            开始制作镜像
          </Button>
        </div>
      </form>
    </ModalShell>
  );
}

function DeleteVmDialog({
  vm,
  onClose,
  onOperationAccepted,
}: {
  vm: VMDetail;
  onClose: () => void;
  onOperationAccepted: (accepted: VMOperationAccepted) => void;
}) {
  const publicIpList = useMemo(() => {
    const ips = new Set<string>();
    for (const eip of vm.eips ?? []) {
      if (eip.ip_address) ips.add(eip.ip_address);
    }
    for (const ip of vm.public_ips ?? []) {
      if (ip) ips.add(ip);
    }
    return Array.from(ips);
  }, [vm.eips, vm.public_ips]);

  const dataDisks = useMemo(
    () => (vm.disks ?? []).filter((disk) => !disk.is_system),
    [vm.disks],
  );

  const azureResourceGroup = useMemo(() => {
    if (vm.provider !== 'azure') return '';
    const hintRg = vm.delete_cleanup_hint?.resource_group?.trim();
    if (hintRg) return hintRg;
    const metaRg =
      typeof vm.metadata?.resource_group === 'string' ? vm.metadata.resource_group.trim() : '';
    if (metaRg) return metaRg;
    return extractAzureResourceGroup(vm.external_id);
  }, [vm.provider, vm.delete_cleanup_hint, vm.metadata, vm.external_id]);

  const canDeleteRg =
    vm.provider === 'azure' && Boolean(vm.delete_cleanup_hint?.can_delete_resource_group);
  const sharedVmCountInRg = vm.delete_cleanup_hint?.shared_vm_count_in_rg ?? 0;

  const [confirmText, setConfirmText] = useState('');
  const [deleteResourceGroup, setDeleteResourceGroup] = useState(canDeleteRg);
  const [deletePublicIp, setDeletePublicIp] = useState(true);
  const [deleteDataDisks, setDeleteDataDisks] = useState(false);

  useEffect(() => {
    setDeleteResourceGroup(canDeleteRg);
  }, [vm.id, canDeleteRg]);

  const effectiveDeleteRg = canDeleteRg && deleteResourceGroup;
  const hasVmName = Boolean(vm.name);
  const matchesExact =
    confirmText.length > 0 &&
    ((hasVmName && confirmText === vm.name) || confirmText === vm.external_id);

  const handleError = useVmModalErrorHandler('销毁实例');

  const mutation = useMutation({
    mutationFn: () =>
      apiFetch<VMOperationAccepted>(`/api/v1/vms/${vm.id}`, {
        method: 'DELETE',
        json: {
          confirm_name: confirmText,
          delete_public_ip: effectiveDeleteRg ? true : deletePublicIp,
          delete_data_disks: effectiveDeleteRg ? true : deleteDataDisks,
          delete_resource_group: effectiveDeleteRg,
        },
      }),
    onSuccess: (res) => {
      onOperationAccepted(res);
      onClose();
    },
    onError: handleError,
  });

  const handleSubmit = (event: FormEvent) => {
    event.preventDefault();
    if (mutation.isPending || !matchesExact) return;
    mutation.mutate();
  };

  return (
    <ModalShell
      title="销毁云主机"
      subtitle={formatResourceLabelWithId(vm.name, vm.external_id)}
      subtitleTitle={vm.external_id}
      maxWidthClass="max-w-[540px]"
      isSubmitting={mutation.isPending}
      onClose={onClose}
    >
      <form onSubmit={handleSubmit} className="flex flex-col flex-1 min-h-0">
        <div className={MODAL_BODY_CLASS}>
        <div className="rounded-[8px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] p-3 text-[12px] text-[var(--color-status-danger)] flex flex-col gap-2">
          <div className="font-semibold flex items-center gap-1.5">
            <AlertTriangle size={14} strokeWidth={1.5} aria-hidden="true" />
            <span>销毁后实例不可恢复</span>
          </div>
          {hasVmName ? (
            <>
              <p className="leading-relaxed m-0">
                实例及系统盘将永久销毁，输入实例名称{' '}
                <code className="font-mono font-semibold px-1.5 py-0.5 rounded bg-[var(--color-surface)]/90 text-[var(--color-ink)]">
                  {vm.name}
                </code>{' '}
                确认
              </p>
              <div className="rounded-[6px] border border-[var(--color-status-danger-border)]/80 bg-[var(--color-surface)]/80 px-2.5 py-1.5 flex items-start justify-between gap-2 text-[11px] text-[var(--color-ink-secondary)]">
                <div className="min-w-0">
                  <span className="text-[var(--color-ink-muted)]">或输入实例 ID：</span>
                  <code className="font-mono break-all text-[var(--color-ink)]">
                    {vm.external_id}
                  </code>
                </div>
                <CopyIdButton value={vm.external_id} label="完整实例 ID" />
              </div>
            </>
          ) : (
            <>
              <p className="leading-relaxed m-0">
                实例及系统盘将永久销毁，输入完整实例 ID 确认
              </p>
              <div className="rounded-[6px] border border-[var(--color-status-danger-border)]/80 bg-[var(--color-surface)]/80 px-2.5 py-1.5 flex items-start justify-between gap-2 text-[11px]">
                <code className="font-mono font-semibold break-all text-[var(--color-ink)]">
                  {vm.external_id}
                </code>
                <CopyIdButton value={vm.external_id} label="完整实例 ID" />
              </div>
            </>
          )}
        </div>

        {/* Associated resources summary */}
        <div className="rounded-[8px] border border-[var(--color-border)] bg-[var(--color-ground)] p-3 flex flex-col gap-2 text-[12px]">
          <div className="font-medium text-[var(--color-ink)]">关联附属资源</div>
          <div className="flex flex-col gap-1.5 text-[11px] text-[var(--color-ink-secondary)]">
            <div className="flex items-start justify-between gap-2">
              <span className="text-[var(--color-ink-muted)] shrink-0">已绑定公网 IP</span>
              <span className="font-mono text-right break-all text-[var(--color-ink)]">
                {publicIpList.length > 0
                  ? `${publicIpList.length} 个（${publicIpList.join(', ')}）`
                  : '无绑定公网 IP'}
              </span>
            </div>
            <div className="flex items-start justify-between gap-2">
              <span className="text-[var(--color-ink-muted)] shrink-0">挂载数据盘</span>
              <span className="font-mono text-right break-all text-[var(--color-ink)]">
                {dataDisks.length > 0
                  ? `${dataDisks.length} 块（${dataDisks
                      .map((d) => `${d.name || formatResourceId(d.external_id)} ${d.size_gb} GiB`)
                      .join('、')}）`
                  : '无额外数据盘'}
              </span>
            </div>
            {vm.provider === 'azure' && azureResourceGroup && (
              <div className="flex flex-col gap-1 pt-1 border-t border-[var(--color-border)]">
                <div className="flex items-start justify-between gap-2">
                  <span className="text-[var(--color-ink-muted)] shrink-0">Azure 资源组</span>
                  <span className="font-mono text-right break-all text-[var(--color-ink)]">
                    {azureResourceGroup}
                  </span>
                </div>
                {!canDeleteRg && sharedVmCountInRg > 0 && (
                  <p className="m-0 text-[11px] text-[var(--color-status-warning)]">
                    同资源组尚有 {sharedVmCountInRg} 台主机，仅删除当前实例
                  </p>
                )}
                {!canDeleteRg &&
                  sharedVmCountInRg === 0 &&
                  azureResourceGroup.toLowerCase() === 'default' && (
                    <p className="m-0 text-[11px] text-[var(--color-ink-muted)]">
                      默认资源组不可整组删除，仅删除当前实例
                    </p>
                  )}
              </div>
            )}
          </div>
        </div>

        {/* Cleanup options */}
        <div className="rounded-[8px] border border-[var(--color-border)] bg-[var(--color-surface)] p-3 flex flex-col gap-2.5 text-[12px]">
          <div className="font-medium text-[var(--color-ink)]">附属资源清理策略</div>

          {canDeleteRg && (
            <div className="rounded-[6px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)]/60 p-2.5 flex flex-col gap-1.5">
              <label className="flex items-start gap-2 text-[12px] font-medium text-[var(--color-ink)] cursor-pointer">
                <input
                  type="checkbox"
                  checked={deleteResourceGroup}
                  onChange={(e) => setDeleteResourceGroup(e.target.checked)}
                  disabled={mutation.isPending}
                  className="mt-0.5 h-4 w-4 rounded-[4px] border-[var(--color-border-strong)] accent-[var(--color-status-danger)] shrink-0"
                />
                <span>
                  同时删除专属资源组{' '}
                  <code className="font-mono font-semibold">{azureResourceGroup}</code>{' '}
                  及组内全部附属资源（VNet / 安全组 / 网卡 / 公网 IP / 同组磁盘）
                </span>
              </label>
            </div>
          )}

          <div className="flex flex-col gap-2">
            <label
              className={[
                'flex items-start gap-2 text-[12px]',
                effectiveDeleteRg
                  ? 'text-[var(--color-ink-muted)] opacity-60 cursor-not-allowed'
                  : 'text-[var(--color-ink)] cursor-pointer',
              ].join(' ')}
            >
              <input
                type="checkbox"
                checked={effectiveDeleteRg ? true : deletePublicIp}
                onChange={(e) => setDeletePublicIp(e.target.checked)}
                disabled={mutation.isPending || effectiveDeleteRg}
                className="mt-0.5 h-4 w-4 rounded-[4px] border-[var(--color-border-strong)] accent-[var(--color-ink)] shrink-0"
              />
              <span className="flex flex-col gap-0.5">
                <span>
                  释放绑定的公网 IP / EIP
                  {effectiveDeleteRg && (
                    <span className="ml-1 text-[11px] text-[var(--color-ink-muted)]">
                      （已由整组删除覆盖）
                    </span>
                  )}
                </span>
                <span className="text-[11px] text-[var(--color-ink-muted)] font-mono">
                  {publicIpList.length > 0
                    ? `关联 IP：${publicIpList.join(', ')}`
                    : '未检测到绑定公网 IP，仍将检查释放'}
                </span>
              </span>
            </label>

            <label
              className={[
                'flex items-start gap-2 text-[12px]',
                effectiveDeleteRg || dataDisks.length === 0
                  ? 'text-[var(--color-ink-muted)] opacity-60 cursor-not-allowed'
                  : 'text-[var(--color-ink)] cursor-pointer',
              ].join(' ')}
            >
              <input
                type="checkbox"
                checked={effectiveDeleteRg ? true : deleteDataDisks}
                onChange={(e) => setDeleteDataDisks(e.target.checked)}
                disabled={mutation.isPending || effectiveDeleteRg || dataDisks.length === 0}
                className="mt-0.5 h-4 w-4 rounded-[4px] border-[var(--color-border-strong)] accent-[var(--color-ink)] shrink-0"
              />
              <span className="flex flex-col gap-0.5">
                <span>
                  删除挂载的数据盘
                  {effectiveDeleteRg && (
                    <span className="ml-1 text-[11px] text-[var(--color-ink-muted)]">
                      （已由整组删除覆盖）
                    </span>
                  )}
                </span>
                <span className="text-[11px] text-[var(--color-ink-muted)] font-mono">
                  {dataDisks.length > 0
                    ? dataDisks
                        .map((d) => `${d.name || formatResourceId(d.external_id)} (${d.size_gb} GiB)`)
                        .join('、')
                    : '无额外数据盘'}
                </span>
              </span>
            </label>
          </div>
        </div>

        <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
          <span>{hasVmName ? '确认输入实例名称或实例 ID' : '确认输入完整实例 ID'}</span>
          <Input
            size="md"
            type="text"
            value={confirmText}
            onChange={(e) => setConfirmText(e.target.value)}
            placeholder={hasVmName ? vm.name : vm.external_id}
            disabled={mutation.isPending}
            className="w-full font-mono font-normal"
          />
        </label>

        <ErrorAlert
          message={mutation.isError ? extractErrorMessage(mutation.error, '销毁实例请求失败') : null}
        />
        </div>

        <div className={MODAL_FOOTER_CLASS}>
          <Button tone="secondary" onClick={onClose} disabled={mutation.isPending}>
            取消
          </Button>
          <Button
            type="submit"
            tone="danger"
            disabled={!matchesExact}
            loading={mutation.isPending}
          >
            确认销毁
          </Button>
        </div>
      </form>
    </ModalShell>
  );
}
