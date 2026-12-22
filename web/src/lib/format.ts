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

import type { StatusState } from '../components/ui/StatusPill';

export interface StatusDisplay {
  state: StatusState;
  label: string;
}

const VM_STATUS_MAP: Record<string, StatusDisplay> = {
  running: { state: 'running', label: '运行中' },
  stopped: { state: 'stopped', label: '已关机' },
  pending: { state: 'info', label: '创建中' },
  creating: { state: 'info', label: '创建中' },
  starting: { state: 'info', label: '开机中' },
  stopping: { state: 'info', label: '关机中' },
  rebooting: { state: 'info', label: '重启中' },
  rebuilding: { state: 'info', label: '重装中' },
  resizing: { state: 'info', label: '变配中' },
  changing: { state: 'info', label: '变更中' },
  changing_config: { state: 'info', label: '变配中' },
  deploying: { state: 'info', label: '部署中' },
  saving_image: { state: 'info', label: '制作镜像中' },
  deleting: { state: 'info', label: '删除中' },
  syncing: { state: 'info', label: '同步中' },
  error: { state: 'danger', label: '异常' },
  failed: { state: 'danger', label: '异常' },
};

const ACCOUNT_HEALTH_MAP: Record<string, StatusDisplay> = {
  healthy: { state: 'running', label: '正常' },
  syncing: { state: 'info', label: '同步中' },
  throttled: { state: 'warning', label: '限流' },
  error: { state: 'danger', label: '异常' },
  unknown: { state: 'stopped', label: '待同步' },
};

const OPERATION_STATUS_MAP: Record<string, StatusDisplay> = {
  succeeded: { state: 'running', label: '成功' },
  pending: { state: 'info', label: '排队中' },
  running: { state: 'info', label: '执行中' },
  syncing: { state: 'info', label: '同步中' },
  failed: { state: 'danger', label: '失败' },
  canceled: { state: 'danger', label: '已取消' },
};

const ACTION_LABEL_MAP: Record<string, string> = {
  create_vm: '创建云主机',
  start_vm: '开机',
  stop_vm: '关机',
  reboot_vm: '重启',
  change_config: '变更配置',
  rebuild_root: '重装系统',
  deploy_vm: '重置密码/公钥',
  update_vm_name: '修改名称',
  set_tags: '设置标签',
  save_image: '制作镜像',
  delete_vm: '销毁实例',
  delete_resource_group: '删除资源组',
  replace_public_ip: '更换公网 IP',
  associate_eip: '绑定弹性公网 IP',
  dissociate_eip: '解绑弹性公网 IP',
  set_security_groups: '变更安全组',
  attach_disk: '挂载云盘',
  detach_disk: '卸载云盘',
  resize_disk: '扩容云盘',
  create_snapshot: '创建快照',
};

const TRANSITIONAL_VM_STATUSES = new Set([
  'pending',
  'creating',
  'starting',
  'stopping',
  'rebooting',
  'rebuilding',
  'resizing',
  'changing',
  'changing_config',
  'deploying',
  'saving_image',
  'deleting',
  'syncing',
]);

export type VmActionScope =
  | 'lifecycle'
  | 'public_ip'
  | 'security_group_bind'
  | 'security_group_rules'
  | 'tags'
  | 'disk'
  | 'delete';

const ALL_VM_SCOPES: ReadonlySet<VmActionScope> = new Set([
  'lifecycle',
  'public_ip',
  'security_group_bind',
  'tags',
  'disk',
  'delete',
]);
const LIFECYCLE_SCOPES: ReadonlySet<VmActionScope> = new Set(['lifecycle', 'delete']);
const REBUILD_SCOPES: ReadonlySet<VmActionScope> = new Set([
  'lifecycle',
  'delete',
  'public_ip',
  'disk',
]);
const PUBLIC_IP_SCOPES: ReadonlySet<VmActionScope> = new Set(['public_ip', 'delete']);
const SG_BIND_SCOPES: ReadonlySet<VmActionScope> = new Set(['security_group_bind', 'delete']);
const TAGS_SCOPES: ReadonlySet<VmActionScope> = new Set(['tags', 'delete']);
const DISK_SCOPES: ReadonlySet<VmActionScope> = new Set(['disk', 'delete']);

const ACTION_LOCKED_SCOPES: Record<string, ReadonlySet<VmActionScope>> = {
  create_vm: ALL_VM_SCOPES,
  delete_vm: ALL_VM_SCOPES,
  rebuild_root: REBUILD_SCOPES,
  start_vm: LIFECYCLE_SCOPES,
  stop_vm: LIFECYCLE_SCOPES,
  reboot_vm: LIFECYCLE_SCOPES,
  change_config: LIFECYCLE_SCOPES,
  deploy_vm: LIFECYCLE_SCOPES,
  update_vm_name: LIFECYCLE_SCOPES,
  save_image: LIFECYCLE_SCOPES,
  replace_public_ip: PUBLIC_IP_SCOPES,
  associate_eip: PUBLIC_IP_SCOPES,
  dissociate_eip: PUBLIC_IP_SCOPES,
  set_security_groups: SG_BIND_SCOPES,
  set_tags: TAGS_SCOPES,
  attach_disk: DISK_SCOPES,
  detach_disk: DISK_SCOPES,
  resize_disk: DISK_SCOPES,
  create_snapshot: DISK_SCOPES,
};

const FULL_LOCK_STATUSES = new Set(['creating', 'deleting', 'pending']);

/** Returns true when a VM tag key is a Cloudex-managed internal tag. */
export function isSystemInternalTag(key: string): boolean {
  return key.trim().toLowerCase().startsWith('cloudex_');
}

/** Maps a cloud VM lifecycle status string to a StatusPill semantic state and Chinese label. */
export function mapVmStatus(
  status: string,
  metadata?: Record<string, unknown> | null,
): StatusDisplay {
  const key = status.trim().toLowerCase();
  const azurePowerState =
    typeof metadata?.azure_power_state === 'string'
      ? metadata.azure_power_state.trim().toLowerCase()
      : '';
  if (key === 'stopped' && azurePowerState === 'deallocated') {
    return { state: 'stopped', label: '已关机（已释放）' };
  }
  return VM_STATUS_MAP[key] ?? { state: 'stopped', label: status || '未知' };
}

/** Returns true when a VM status represents an in-flight lifecycle transition. */
export function isTransitionalVmStatus(status?: string | null): boolean {
  const key = (status ?? '').trim().toLowerCase();
  return TRANSITIONAL_VM_STATUSES.has(key);
}

/**
 * Returns a Chinese lock reason for a specific VM action scope when an active
 * operation or transitional VM status conflicts with that scope, or undefined
 * when the scope is unlocked. Security group rule editing is never VM-locked.
 */
export function getVmScopeLockReason(
  scope: VmActionScope,
  vmStatus?: string | null,
  activeOp?: { action: string } | null,
): string | undefined {
  if (scope === 'security_group_rules') {
    return undefined;
  }

  const activeAction = (activeOp?.action ?? '').trim().toLowerCase();
  if (activeAction) {
    const lockedScopes = ACTION_LOCKED_SCOPES[activeAction] ?? ALL_VM_SCOPES;
    if (lockedScopes.has(scope)) {
      return `正在执行「${formatActionLabel(activeOp!.action)}」，请等待完成`;
    }
  }

  const statusKey = (vmStatus ?? '').trim().toLowerCase();
  if (isTransitionalVmStatus(statusKey)) {
    const lockedScopes = FULL_LOCK_STATUSES.has(statusKey)
      ? ALL_VM_SCOPES
      : statusKey === 'rebuilding'
        ? REBUILD_SCOPES
        : LIFECYCLE_SCOPES;
    if (lockedScopes.has(scope)) {
      const display = mapVmStatus(vmStatus ?? '');
      return `实例处于「${display.label}」状态，请等待完成`;
    }
  }

  return undefined;
}

/**
 * Returns a Chinese lock reason when a VM has an active operation or is in a
 * transitional lifecycle state, or undefined when mutating actions are unlocked.
 * Kept for backwards compatibility; delegates to getVmScopeLockReason('lifecycle', ...).
 */
export function getVmActionLockReason(
  vmStatus?: string | null,
  activeOp?: { action: string } | null,
): string | undefined {
  return getVmScopeLockReason('lifecycle', vmStatus, activeOp);
}

/** Maps a cloud account health_status string to a StatusPill semantic state and Chinese label. */
export function mapAccountHealth(healthStatus: string): StatusDisplay {
  const key = healthStatus.trim().toLowerCase();
  return ACCOUNT_HEALTH_MAP[key] ?? { state: 'stopped', label: healthStatus || '待同步' };
}

/** Maps a VM operation or audit status string to a StatusPill semantic state and Chinese label. */
export function mapOperationStatus(status: string): StatusDisplay {
  const key = status.trim().toLowerCase();
  return OPERATION_STATUS_MAP[key] ?? { state: 'stopped', label: status || '未知' };
}

const AUDIT_ACTION_LABEL_MAP: Record<string, string> = {
  'vm.create': '创建云主机',
  'vm.start': '开机',
  'vm.stop': '关机',
  'vm.reboot': '重启',
  'vm.delete': '销毁实例',
  'vm.change_config': '变更配置',
  'vm.rebuild_root': '重装系统',
  'vm.deploy': '重置密码/公钥',
  'vm.rename': '修改名称',
  'vm.update_name': '修改名称',
  'vm.set_tags': '设置标签',
  'vm.save_image': '制作镜像',
  'vm.security_groups.set': '变更安全组',
  'vm.replace_public_ip': '更换公网 IP',
  'vm.ssh.trust_host_key': '信任主机指纹',
  'vm.batch.start': '批量开机',
  'vm.batch.stop': '批量关机',
  'vm.batch.reboot': '批量重启',
  'vm.batch.set_tags': '批量设置标签',
  'account.create': '接入云账号',
  'account.update': '更新云账号',
  'account.delete': '删除云账号',
  'account.sync': '同步云账号',
  'account.test_connection': '测试云账号连通性',
  'account.regions.update': '更新启用区域',
  'account.regions.probe': '探测云账号区域',
  'sync_task.cancel': '取消同步任务',
  'auth.login': '登录',
  'auth.logout': '退出登录',
  'auth.setup': '初始化管理员',
  'user.create': '创建成员',
  'user.update': '更新成员',
  'user.delete': '删除成员',
  'user.grants.update': '更新成员授权',
  'disk.create': '创建云盘',
  'disk.attach': '挂载云盘',
  'disk.detach': '卸载云盘',
  'disk.resize': '扩容云盘',
  'disk.delete': '删除云盘',
  'eip.allocate': '申请弹性公网 IP',
  'eip.associate': '绑定弹性公网 IP',
  'eip.dissociate': '解绑弹性公网 IP',
  'eip.release': '释放弹性公网 IP',
  'sg.create': '创建安全组',
  'sg.delete': '删除安全组',
  'sg.rules.update': '更新安全组规则',
  'security_group.create': '创建安全组',
  'security_group.delete': '删除安全组',
  'security_group.rules.update': '更新安全组规则',
  'snapshot.create': '创建快照',
  'snapshot.delete': '删除快照',
  'image.delete': '删除镜像',
  'ssh.connect': 'SSH 连接',
  'ssh.session.start': 'SSH 会话开始',
  'ssh.session.end': 'SSH 会话结束',
  'ssh_credential.create': '创建 SSH 凭据',
  'ssh_credential.update': '更新 SSH 凭据',
  'ssh_credential.delete': '删除 SSH 凭据',
  'bastion.create': '创建跳板机',
  'bastion.update': '更新跳板机',
  'bastion.delete': '删除跳板机',
  'bastion.trust_host_key': '信任跳板机指纹',
};

const TARGET_TYPE_LABEL_MAP: Record<string, string> = {
  vm: '云主机',
  vm_operation: '主机操作',
  cloud_account: '云账号',
  sync_task: '同步任务',
  disk: '云盘',
  eip: '弹性 IP',
  security_group: '安全组',
  snapshot: '快照',
  image: '镜像',
  ssh_credential: 'SSH 凭据',
  bastion: '跳板机',
  user: '成员',
  auth: '会话',
};

const ROLE_LABEL_MAP: Record<string, string> = {
  admin: '管理员',
  operator: '运维人员',
  viewer: '只读访客',
};

const SG_DIRECTION_LABEL_MAP: Record<string, string> = {
  ingress: '入站',
  in: '入站',
  inbound: '入站',
  egress: '出站',
  out: '出站',
  outbound: '出站',
};

const OS_TYPE_LABEL_MAP: Record<string, string> = {
  linux: 'Linux',
  windows: 'Windows',
  macos: 'macOS',
  darwin: 'macOS',
};

interface CuratedOsRule {
  displayName: string;
  imagePatterns: RegExp[];
  slugPatterns: RegExp[];
}

const CURATED_OS_RULES: CuratedOsRule[] = [
  {
    displayName: 'Ubuntu 26.04 LTS',
    imagePatterns: [
      /canonical:ubuntu-26[_.-]04-lts:/i,
      /ubuntu-2604-lts/i,
      /ubuntu-resolute-26\.04/i,
    ],
    slugPatterns: [/^ubuntu-26[_.-]04-lts(?:\s*\([^)]*\))?$/i],
  },
  {
    displayName: 'Ubuntu 24.04 LTS',
    imagePatterns: [
      /canonical:ubuntu-24[_.-]04-lts:/i,
      /ubuntu-2404-lts/i,
      /ubuntu-noble-24\.04/i,
    ],
    slugPatterns: [/^ubuntu-24[_.-]04-lts(?:\s*\([^)]*\))?$/i],
  },
  {
    displayName: 'Ubuntu 22.04 LTS',
    imagePatterns: [
      /canonical:0001-com-ubuntu-server-jammy:/i,
      /canonical:ubuntu-22[_.-]04-lts:/i,
      /ubuntu-2204-lts/i,
      /ubuntu-jammy-22\.04/i,
    ],
    slugPatterns: [
      /^(?:0001-com-ubuntu-server-jammy|ubuntu-22[_.-]04-lts)(?:\s*\([^)]*\))?$/i,
    ],
  },
  {
    displayName: 'Debian 13 (Trixie)',
    imagePatterns: [/debian:debian-13:/i, /debian-13(?:-amd64)?(?:\b|$)/i],
    slugPatterns: [/^debian-13(?:\s*\([^)]*\))?$/i],
  },
  {
    displayName: 'Debian 12 (Bookworm)',
    imagePatterns: [/debian:debian-12:/i, /debian-12(?:-amd64)?(?:\b|$)/i],
    slugPatterns: [/^debian-12(?:\s*\([^)]*\))?$/i],
  },
  {
    displayName: 'Rocky Linux 10',
    imagePatterns: [/resf:rockylinux-x86_64:10-/i, /rocky-linux-10(?:\b|$)/i, /Rocky-10-EC2/i],
    slugPatterns: [/^rockylinux(?:-[a-z0-9_]+)?\s*\(10-[^)]*\)$/i, /^rocky-linux-10$/i],
  },
  {
    displayName: 'Rocky Linux 9',
    imagePatterns: [/resf:rockylinux-x86_64:9-/i, /rocky-linux-9(?:\b|$)/i, /Rocky-9-EC2/i],
    slugPatterns: [/^rockylinux(?:-[a-z0-9_]+)?\s*\(9-[^)]*\)$/i, /^rocky-linux-9$/i],
  },
  {
    displayName: 'AlmaLinux 10',
    imagePatterns: [/almalinux:almalinux-x86_64:10-/i, /almalinux-10(?:\b|$)/i],
    slugPatterns: [/^almalinux(?:-[a-z0-9_]+)?\s*\(10-[^)]*\)$/i, /^almalinux-10$/i],
  },
  {
    displayName: 'AlmaLinux 9',
    imagePatterns: [/almalinux:almalinux-x86_64:9-/i, /almalinux-9(?:\b|$)/i],
    slugPatterns: [/^almalinux(?:-[a-z0-9_]+)?\s*\(9-[^)]*\)$/i, /^almalinux-9$/i],
  },
  {
    displayName: 'Amazon Linux 2023',
    imagePatterns: [/al2023-ami-2023/i],
    slugPatterns: [/^al2023(?:\s*\([^)]*\))?$/i],
  },
  {
    displayName: 'Windows Server 2025',
    imagePatterns: [/microsoftwindowsserver:windowsserver:2025-/i, /windows-2025(?:\b|$)/i],
    slugPatterns: [/^windowsserver\s*\(2025-[^)]*\)$/i],
  },
  {
    displayName: 'Windows Server 2022',
    imagePatterns: [/microsoftwindowsserver:windowsserver:2022-/i, /windows-2022(?:\b|$)/i],
    slugPatterns: [/^windowsserver\s*\(2022-[^)]*\)$/i],
  },
];

/** Formats an OS type enum ('linux'/'windows') into canonical casing ('Linux'/'Windows'). */
export function formatOsType(osType?: string | null): string {
  const trimmed = (osType ?? '').trim();
  if (!trimmed) return '—';
  return OS_TYPE_LABEL_MAP[trimmed.toLowerCase()] ?? trimmed;
}

/**
 * Normalizes cloud OS display names across the site to match Cloudex's curated catalog
 * (e.g. 'ubuntu-26_04-lts (server)' -> 'Ubuntu 26.04 LTS', 'debian-13 (13-gen2)' -> 'Debian 13 (Trixie)')
 * while leaving custom human-readable OS descriptions intact.
 */
export function formatOsName(
  osName?: string | null,
  osType?: string | null,
  imageId?: string | null,
): string {
  const rawName = (osName ?? '').trim();
  const rawImage = (imageId ?? '').trim();

  if (rawImage) {
    for (const rule of CURATED_OS_RULES) {
      if (rule.imagePatterns.some((re) => re.test(rawImage))) {
        return rule.displayName;
      }
    }
  }

  if (rawName) {
    for (const rule of CURATED_OS_RULES) {
      if (rule.slugPatterns.some((re) => re.test(rawName))) {
        return rule.displayName;
      }
    }
    const mappedType = OS_TYPE_LABEL_MAP[rawName.toLowerCase()];
    if (mappedType) {
      return mappedType;
    }
    return rawName;
  }

  return formatOsType(osType);
}

/** Formats an internal VM operation action name into a concise Chinese label. */
export function formatActionLabel(action: string): string {
  const key = action.trim().toLowerCase();
  return ACTION_LABEL_MAP[key] ?? action;
}

/** Formats an audit log action string into a concise Chinese label. */
export function formatAuditAction(action: string): string {
  const key = action.trim().toLowerCase();
  return AUDIT_ACTION_LABEL_MAP[key] ?? formatActionLabel(action);
}

/** Formats an audit log target_type enum into a concise Chinese label. */
export function formatTargetType(targetType: string): string {
  const trimmed = targetType.trim();
  const key = trimmed.toLowerCase();
  return TARGET_TYPE_LABEL_MAP[key] ?? (trimmed || '—');
}

/** Formats an RBAC role enum into a Chinese label. */
export function formatRoleLabel(role: string): string {
  const trimmed = role.trim();
  const key = trimmed.toLowerCase();
  return ROLE_LABEL_MAP[key] ?? (trimmed || '—');
}

/** Formats a security group rule direction enum into a Chinese label. */
export function formatSgDirection(direction: string): string {
  const trimmed = direction.trim();
  const key = trimmed.toLowerCase();
  return SG_DIRECTION_LABEL_MAP[key] ?? (trimmed || '—');
}

/** Formats memory in MiB into a compact GiB or MiB string. */
export function formatMemoryGiB(memoryMB: number): string {
  if (!Number.isFinite(memoryMB) || memoryMB <= 0) {
    return '—';
  }
  if (memoryMB >= 1024) {
    const gib = memoryMB / 1024;
    return Number.isInteger(gib) ? `${gib} GiB` : `${gib.toFixed(1)} GiB`;
  }
  return `${memoryMB} MiB`;
}

/** Formats a duration in milliseconds into a concise ms or s string. */
export function formatDurationMs(ms?: number | null): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms)) {
    return '';
  }
  if (ms < 1000) {
    return `${ms}ms`;
  }
  return `${(ms / 1000).toFixed(1)}s`;
}

/** Formats an ISO timestamp as a short YYYY-MM-DD HH:mm string. */
export function formatDateTime(iso?: string | null): string {
  if (!iso) {
    return '—';
  }
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) {
    return '—';
  }
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

/** Formats an ISO timestamp as relative time when recent, falling back to date-time. */
export function formatRelativeTime(iso?: string | null): string {
  if (!iso) {
    return '尚未同步';
  }
  const ts = Date.parse(iso);
  if (Number.isNaN(ts)) {
    return '—';
  }
  const diffSec = Math.max(0, Math.floor((Date.now() - ts) / 1000));
  if (diffSec < 60) {
    return '刚刚';
  }
  const diffMin = Math.floor(diffSec / 60);
  if (diffMin < 60) {
    return `${diffMin} 分钟前`;
  }
  const diffHours = Math.floor(diffMin / 60);
  if (diffHours < 24) {
    return `${diffHours} 小时前`;
  }
  return formatDateTime(iso);
}

const AZURE_RG_REGEX = /\/subscriptions\/[^/]+\/resourceGroups\/([^/]+)(?:\/|$)/i;
const AZURE_ARM_PROVIDERS_REGEX =
  /^\/subscriptions\/[^/]+\/resourceGroups\/([^/]+)\/providers\/[^/]+\/(.+)$/i;
const AZURE_ARM_RG_ONLY_REGEX = /^\/subscriptions\/[^/]+\/resourceGroups\/([^/]+)\/?$/i;
const GCP_SELF_LINK_REGEX =
  /^(?:https:\/\/www\.googleapis\.com\/compute\/v1\/)?projects\/[^/]+\/(?:zones\/[^/]+|regions\/[^/]+|global)\/[^/]+\/(.+)$/;

/** Extracts the Azure resource group name from an ARM resource ID, or returns "". */
export function extractAzureResourceGroup(id?: string | null): string {
  const trimmed = (id ?? '').trim();
  if (!trimmed) {
    return '';
  }
  const match = AZURE_RG_REGEX.exec(trimmed);
  return match ? match[1] : '';
}

/**
 * Formats verbose cloud resource IDs (Azure ARM paths, GCP self-links) into concise
 * human-readable identifiers for UI display while leaving short IDs and URNs intact.
 */
export function formatResourceId(id?: string | null): string {
  const trimmed = (id ?? '').trim();
  if (!trimmed) {
    return '';
  }

  const armProviderMatch = AZURE_ARM_PROVIDERS_REGEX.exec(trimmed);
  if (armProviderMatch) {
    const resourceGroup = armProviderMatch[1];
    const segments = armProviderMatch[2].split('/').filter(Boolean);
    if (segments.length >= 4) {
      const parentName = segments[segments.length - 3];
      const childName = segments[segments.length - 1];
      return `${parentName} / ${childName}`;
    }
    if (segments.length >= 2) {
      return `${resourceGroup} / ${segments[segments.length - 1]}`;
    }
    if (segments.length === 1) {
      return `${resourceGroup} / ${segments[0]}`;
    }
    return resourceGroup;
  }

  const armRgMatch = AZURE_ARM_RG_ONLY_REGEX.exec(trimmed);
  if (armRgMatch) {
    return armRgMatch[1];
  }

  const gcpMatch = GCP_SELF_LINK_REGEX.exec(trimmed);
  if (gcpMatch) {
    return gcpMatch[1];
  }

  return trimmed;
}

/**
 * Formats a resource's name and formatted external ID on a single secondary line
 * without repeating the name when the formatted ID already equals or ends with it
 * (e.g. Azure EIP "pip-01" + "rg-01 / pip-01" -> "rg-01 / pip-01";
 * AWS EIP "prod-eip" + "eipalloc-123" -> "prod-eip · eipalloc-123").
 */
export function formatResourceNameAndId(
  name?: string | null,
  externalId?: string | null,
): string {
  const cleanName = (name ?? '').trim();
  const formattedId = formatResourceId(externalId);
  if (!cleanName) return formattedId;
  if (!formattedId) return cleanName;
  const lowerId = formattedId.toLowerCase();
  const lowerName = cleanName.toLowerCase();
  if (lowerId === lowerName || lowerId.endsWith(` / ${lowerName}`)) {
    return formattedId;
  }
  return `${cleanName} · ${formattedId}`;
}

/**
 * Formats "name (id)" labels for modals and selectors without duplicating the name
 * when an Azure ARM ID already ends with "/ <name>" or a GCP ID equals the name.
 */
export function formatResourceLabelWithId(
  name?: string | null,
  externalId?: string | null,
): string {
  const cleanName = (name ?? '').trim();
  const formattedId = formatResourceId(externalId);
  if (!cleanName) return formattedId;
  if (!formattedId) return cleanName;
  const lowerId = formattedId.toLowerCase();
  const lowerName = cleanName.toLowerCase();
  if (lowerId === lowerName) {
    return cleanName;
  }
  const suffix = ` / ${lowerName}`;
  if (lowerId.endsWith(suffix)) {
    const scope = formattedId.slice(0, formattedId.length - suffix.length).trim();
    return scope ? `${cleanName} (${scope})` : cleanName;
  }
  return `${cleanName} (${formattedId})`;
}

/**
 * Formats a region and optional zone into a single string without duplicating
 * when zone is empty or matches region (case-insensitive, e.g. Azure regional disks).
 */
export function formatRegionZone(regionId?: string | null, zoneId?: string | null): string {
  const region = (regionId ?? '').trim();
  const zone = (zoneId ?? '').trim();
  if (!zone || zone.toLowerCase() === region.toLowerCase()) {
    return region || '—';
  }
  return region ? `${region} / ${zone}` : zone;
}

/**
 * Formats only the availability zone label for paired Region + Zone columns,
 * returning '区域级' when a regional resource has no specific availability zone.
 */
export function formatZoneLabel(regionId?: string | null, zoneId?: string | null): string {
  const region = (regionId ?? '').trim();
  const zone = (zoneId ?? '').trim();
  if (!zone || zone.toLowerCase() === region.toLowerCase()) {
    return region ? '区域级' : '—';
  }
  return zone;
}

/**
 * Formats an error string for readable inspection in detail modals, pretty-printing
 * pure JSON or an embedded JSON suffix while preserving the raw prefix/text.
 */
export function formatErrorDetail(raw?: string | null): string {
  if (!raw) return '';
  const trimmed = raw.trim();
  if (!trimmed) return '';

  try {
    const parsed: unknown = JSON.parse(trimmed);
    if (parsed !== null && typeof parsed === 'object') {
      return JSON.stringify(parsed, null, 2);
    }
  } catch {
    // Fall through to embedded JSON suffix check
  }

  const braceIdx = trimmed.indexOf('{');
  const bracketIdx = trimmed.indexOf('[');
  const candidates = [braceIdx, bracketIdx].filter((i) => i > 0);
  if (candidates.length > 0) {
    const startIdx = Math.min(...candidates);
    const prefix = trimmed.slice(0, startIdx).trimEnd();
    const suffix = trimmed.slice(startIdx);
    try {
      const parsed: unknown = JSON.parse(suffix);
      if (parsed !== null && typeof parsed === 'object') {
        return `${prefix}\n${JSON.stringify(parsed, null, 2)}`;
      }
    } catch {
      // Preserve raw error text as-is
    }
  }

  return raw;
}
