import { useQuery } from '@tanstack/react-query';
import { apiFetch } from './api';

export type CloudProvider = 'aws' | 'azure' | 'google';

export interface Capability {
  supported: boolean;
  reason?: string;
}

export interface ProviderCapabilities {
  sync: Capability;
  create_vm: Capability;
  start_stop: Capability;
  change_config: Capability;
  rebuild_root: Capability;
  deploy_vm: Capability;
  update_vm_name: Capability;
  set_tags: Capability;
  save_image: Capability;
  delete_vm: Capability;
  disks: Capability;
  security_groups: Capability;
  eip: Capability;
  snapshots: Capability;
  vnc: Capability;
  metrics: Capability;
}

export type CapabilityKey = keyof ProviderCapabilities;
export type CapabilityMatrix = Record<CloudProvider, ProviderCapabilities>;

const SUPPORTED: Capability = { supported: true };
const VNC_DISABLED: Capability = {
  supported: false,
  reason: '原生 VNC 控制台已禁用，统一由内置 Web SSH 替代',
};

function baseCapabilities(): ProviderCapabilities {
  return {
    sync: SUPPORTED,
    create_vm: SUPPORTED,
    start_stop: SUPPORTED,
    change_config: SUPPORTED,
    rebuild_root: SUPPORTED,
    deploy_vm: SUPPORTED,
    update_vm_name: SUPPORTED,
    set_tags: SUPPORTED,
    save_image: SUPPORTED,
    delete_vm: SUPPORTED,
    disks: SUPPORTED,
    security_groups: SUPPORTED,
    eip: SUPPORTED,
    snapshots: SUPPORTED,
    vnc: VNC_DISABLED,
    metrics: SUPPORTED,
  };
}

export const DEFAULT_CAPABILITY_MATRIX: CapabilityMatrix = {
  aws: {
    ...baseCapabilities(),
    deploy_vm: {
      supported: false,
      reason: 'AWS EC2 不支持在运行期通过云接口在线修改密码或注入公钥，请使用重装系统或 Web SSH',
    },
  },
  azure: {
    ...baseCapabilities(),
    update_vm_name: {
      supported: false,
      reason: 'Azure 虚拟机创建后不支持通过云接口修改云端实例名称',
    },
  },
  google: {
    ...baseCapabilities(),
    update_vm_name: {
      supported: false,
      reason: 'GCP 虚拟机创建后不支持通过云接口修改云端实例名称',
    },
  },
};

/** Look up a provider capability from a fetched matrix with safe defaults. */
export function checkCapability(
  matrix: CapabilityMatrix | undefined,
  provider: CloudProvider,
  capability: CapabilityKey,
): Capability {
  const source = matrix ?? DEFAULT_CAPABILITY_MATRIX;
  return source[provider]?.[capability] ?? DEFAULT_CAPABILITY_MATRIX[provider][capability];
}

/**
 * Fetches and caches the backend cross-cloud capability matrix via TanStack Query.
 */
export function useCapabilities() {
  const query = useQuery({
    queryKey: ['capabilities'],
    queryFn: () =>
      apiFetch<CapabilityMatrix>('/api/v1/capabilities', {
        skipUnauthorizedHandler: true,
      }),
    staleTime: 5 * 60 * 1000,
  });

  return {
    ...query,
    check: (provider: CloudProvider, capability: CapabilityKey): Capability =>
      checkCapability(query.data, provider, capability),
  };
}
