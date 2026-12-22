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

import { useQuery } from '@tanstack/react-query';
import { X } from 'lucide-react';
import { useEffect, useId, useMemo, useRef, useState, type FormEvent } from 'react';
import { apiFetch } from '../../lib/api';
import type { CloudProvider } from '../../lib/capabilities';
import { formatResourceId } from '../../lib/format';
import { useDialogFocus } from '../../lib/keyboard';
import { ProviderMark } from '../cloud/ProviderMark';
import { Button } from '../ui/Button';
import { Input } from '../ui/Input';
import { SegmentedControl } from '../ui/SegmentedControl';
import { Select } from '../ui/Select';

export interface SshTargetVm {
  id: string;
  account_id: string;
  account_name?: string;
  provider: CloudProvider;
  region_id: string;
  external_id: string;
  name: string;
  status: string;
  public_ips: string[];
  private_ips: string[];
}

export interface SshAccountProxyInfo {
  id: string;
  name: string;
  proxy_url: string;
}

export interface BastionOption {
  id: string;
  name: string;
  host: string;
  port: number;
  username: string;
  ssh_credential_id?: string | null;
  ssh_credential_name?: string;
  scope: string;
  group_name?: string;
  host_key_fingerprint?: string;
}

export interface SshCredentialSelectable {
  id: string;
  name: string;
  username: string;
  auth_type: 'key' | 'password' | string;
  scope?: string;
  group_name?: string;
}

export interface SshConnectConfig {
  vm: SshTargetVm;
  targetIp: string;
  port: number;
  useAccountProxy: boolean;
  accountProxyUrl: string;
  bastionId: string | null;
  bastionName: string;
  credentialId: string | null;
  credentialLabel: string;
  tempUsername: string;
  tempPassword: string;
  tempPrivateKey: string;
  tempPassphrase: string;
}

export interface SshConnectModalProps {
  open: boolean;
  vm: SshTargetVm | null;
  accounts?: SshAccountProxyInfo[];
  onClose: () => void;
  onConnect: (config: SshConnectConfig) => void;
}

interface IpChoice {
  ip: string;
  kindLabel: string;
}

/**
 * Modal for initiating a Web SSH connection to a cloud VM.
 * Strictly forbids custom bastion host/port inputs (anti-SSRF): only managed bastions
 * and VM-owned IP addresses are selectable, while allowing per-session proxy bypass.
 */
export function SshConnectModal({
  open,
  vm,
  accounts: accountsProp,
  onClose,
  onConnect,
}: SshConnectModalProps) {
  const bastionsQuery = useQuery({
    queryKey: ['bastions', 'selectable'],
    queryFn: () => apiFetch<BastionOption[]>('/api/v1/bastions'),
    enabled: open && Boolean(vm),
  });

  const credsQuery = useQuery({
    queryKey: ['ssh-credentials', 'selectable'],
    queryFn: () => apiFetch<SshCredentialSelectable[]>('/api/v1/ssh-credentials?selectable=true'),
    enabled: open && Boolean(vm),
  });

  const accountsQuery = useQuery({
    queryKey: ['accounts', 'ssh-proxy'],
    queryFn: () => apiFetch<SshAccountProxyInfo[]>('/api/v1/accounts'),
    enabled: open && Boolean(vm) && !accountsProp,
  });

  const resolvedAccounts = useMemo(
    () => accountsProp ?? accountsQuery.data ?? [],
    [accountsProp, accountsQuery.data],
  );
  const vmAccount = useMemo(
    () => resolvedAccounts.find((a) => a.id === vm?.account_id) ?? null,
    [resolvedAccounts, vm?.account_id],
  );
  const accountProxyUrl = vmAccount?.proxy_url?.trim() ?? '';
  const hasAccountProxy = accountProxyUrl.length > 0;

  const ipChoices = useMemo<IpChoice[]>(() => {
    if (!vm) return [];
    const seen = new Set<string>();
    const list: IpChoice[] = [];
    for (const ip of vm.public_ips ?? []) {
      const trimmed = ip.trim();
      if (trimmed && !seen.has(trimmed)) {
        seen.add(trimmed);
        list.push({ ip: trimmed, kindLabel: '公网 IP' });
      }
    }
    for (const ip of vm.private_ips ?? []) {
      const trimmed = ip.trim();
      if (trimmed && !seen.has(trimmed)) {
        seen.add(trimmed);
        list.push({ ip: trimmed, kindLabel: '内网 IP' });
      }
    }
    return list;
  }, [vm]);

  const ipChoicesRef = useRef<IpChoice[]>(ipChoices);
  ipChoicesRef.current = ipChoices;
  const vmId = vm?.id ?? '';

  const [targetIp, setTargetIp] = useState('');
  const [portText, setPortText] = useState('22');
  const [proxyOverride, setProxyOverride] = useState<boolean | null>(null);
  const useAccountProxy = hasAccountProxy ? (proxyOverride ?? true) : false;
  const [bastionId, setBastionId] = useState('');
  const [authMode, setAuthMode] = useState<'managed' | 'temp'>('managed');
  const [credentialId, setCredentialId] = useState('');
  const [tempUsername, setTempUsername] = useState('');
  const [tempSecretKind, setTempSecretKind] = useState<'password' | 'key'>('password');
  const [tempPassword, setTempPassword] = useState('');
  const [tempPrivateKey, setTempPrivateKey] = useState('');
  const [tempPassphrase, setTempPassphrase] = useState('');
  const [validationError, setValidationError] = useState<string | null>(null);
  const dialogRef = useRef<HTMLDivElement>(null);
  const titleId = useId();

  useEffect(() => {
    if (!open || !vmId) {
      return;
    }
    setTargetIp(ipChoicesRef.current[0]?.ip ?? '');
    setPortText('22');
    setProxyOverride(null);
    setBastionId('');
    setAuthMode('managed');
    setCredentialId('');
    setTempUsername('');
    setTempSecretKind('password');
    setTempPassword('');
    setTempPrivateKey('');
    setTempPassphrase('');
    setValidationError(null);
  }, [open, vmId]);

  useDialogFocus(open && Boolean(vm), dialogRef, { onEscape: onClose });

  if (!open || !vm) {
    return null;
  }

  const bastions = bastionsQuery.data ?? [];
  const credentials = credsQuery.data ?? [];

  const handleSubmit = (event: FormEvent) => {
    event.preventDefault();
    setValidationError(null);

    if (!targetIp.trim()) {
      setValidationError('实例无可用 IP');
      return;
    }

    const parsedPort = Number.parseInt(portText, 10);
    if (!Number.isFinite(parsedPort) || parsedPort < 1 || parsedPort > 65535) {
      setValidationError('端口须为 1–65535 的整数');
      return;
    }

    if (authMode === 'managed') {
      if (!credentialId) {
        setValidationError('请选择托管凭据');
        return;
      }
      const chosenCred = credentials.find((c) => c.id === credentialId);
      const chosenBastion = bastions.find((b) => b.id === bastionId);
      onConnect({
        vm,
        targetIp: targetIp.trim(),
        port: parsedPort,
        useAccountProxy: hasAccountProxy ? useAccountProxy : false,
        accountProxyUrl,
        bastionId: bastionId || null,
        bastionName: chosenBastion ? chosenBastion.name : '',
        credentialId,
        credentialLabel: chosenCred ? `${chosenCred.name} (${chosenCred.username})` : credentialId,
        tempUsername: '',
        tempPassword: '',
        tempPrivateKey: '',
        tempPassphrase: '',
      });
      return;
    }

    const cleanUser = tempUsername.trim();
    if (!cleanUser) {
      setValidationError('请填写一次性登录用户名');
      return;
    }
    if (tempSecretKind === 'password' && !tempPassword) {
      setValidationError('请填写一次性登录密码');
      return;
    }
    if (tempSecretKind === 'key' && !tempPrivateKey.trim()) {
      setValidationError('请粘贴一次性 SSH 私钥');
      return;
    }

    const chosenBastion = bastions.find((b) => b.id === bastionId);
    onConnect({
      vm,
      targetIp: targetIp.trim(),
      port: parsedPort,
      useAccountProxy: hasAccountProxy ? useAccountProxy : false,
      accountProxyUrl,
      bastionId: bastionId || null,
      bastionName: chosenBastion ? chosenBastion.name : '',
      credentialId: null,
      credentialLabel: `${cleanUser} (一次性${tempSecretKind === 'key' ? '私钥' : '密码'})`,
      tempUsername: cleanUser,
      tempPassword: tempSecretKind === 'password' ? tempPassword : '',
      tempPrivateKey: tempSecretKind === 'key' ? tempPrivateKey : '',
      tempPassphrase: tempSecretKind === 'key' ? tempPassphrase : '',
    });
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-[var(--color-ink)]/35 px-4 py-6 overflow-hidden overscroll-contain"
      onMouseDown={(event) => {
        if (event.target === event.currentTarget) {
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
        className="cloudex-overlay-enter w-full max-w-[540px] max-h-[90vh] max-h-[90dvh] flex flex-col rounded-[16px] bg-[var(--color-surface)] border border-[var(--color-border)] shadow-[var(--shadow-lg)] overflow-hidden"
      >
        <div className="px-6 py-4 border-b border-[var(--color-border)] flex items-center justify-between gap-3 shrink-0">
          <div className="min-w-0">
            <h2
              id={titleId}
              className="text-[15px] font-semibold text-[var(--color-ink)] truncate"
              title={vm.name || vm.external_id}
            >
              连接 SSH · {vm.name || formatResourceId(vm.external_id)}
            </h2>
            <div className="mt-1 flex items-center gap-2 text-[12px] text-[var(--color-ink-muted)]">
              <ProviderMark provider={vm.provider} label={vm.account_name || vm.region_id} />
              <span className="font-mono">{vm.region_id}</span>
            </div>
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label="关闭弹窗"
            className="w-7 h-7 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] shrink-0"
          >
            <X size={16} strokeWidth={1.5} aria-hidden="true" />
          </button>
        </div>

        <form onSubmit={handleSubmit} className="flex flex-col flex-1 min-h-0">
          <div className="p-6 overflow-y-auto overscroll-contain flex-1 min-h-0 flex flex-col gap-4">
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <label className="sm:col-span-2 flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>目标 IP 地址</span>
              <Select
                ariaLabel="目标 IP 地址"
                size="sm"
                mono
                value={targetIp}
                onChange={setTargetIp}
                disabled={ipChoices.length === 0}
                placeholder="无可用 IP"
                options={ipChoices.map((item) => ({
                  value: item.ip,
                  label: `${item.ip}（${item.kindLabel}）`,
                }))}
                className="w-full font-normal"
              />
            </label>

            <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>SSH 端口</span>
              <Input
                type="number"
                size="sm"
                aria-label="SSH 端口"
                min={1}
                max={65535}
                value={portText}
                onChange={(e) => setPortText(e.target.value)}
                className="font-mono font-normal tabular-nums"
              />
            </label>
          </div>

          <div className="rounded-[10px] border border-[var(--color-border)] bg-[var(--color-ground)] p-3.5 flex flex-col gap-2">
            <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
              <span>托管跳板机（可选）</span>
              <Select
                ariaLabel="托管跳板机"
                size="sm"
                value={bastionId}
                onChange={setBastionId}
                options={[
                  { value: '', label: '直连（不使用跳板机）' },
                  ...bastions.map((b) => ({
                    value: b.id,
                    label: `${b.name} (${b.host}:${b.port})`,
                  })),
                ]}
                className="w-full font-normal"
              />
            </label>
          </div>

          <div className="rounded-[10px] border border-[var(--color-border)] bg-[var(--color-ground)] p-3.5 flex flex-col gap-1.5">
            {hasAccountProxy ? (
              <>
                <label className="flex items-center justify-between gap-2 text-[12px] text-[var(--color-ink)] cursor-pointer">
                  <span className="inline-flex items-center gap-2 font-medium">
                    <input
                      type="checkbox"
                      checked={useAccountProxy}
                      onChange={(e) => setProxyOverride(e.target.checked)}
                      className="h-4 w-4 rounded-[4px] border-[var(--color-border-strong)] accent-[var(--color-ink)] cursor-pointer"
                    />
                    <span>走账号代理</span>
                  </span>
                  <span className="font-mono text-[11px] text-[var(--color-ink-secondary)] truncate max-w-[260px]">
                    {accountProxyUrl}
                  </span>
                </label>
                <p className="text-[11px] text-[var(--color-ink-muted)] pl-6">
                  {useAccountProxy
                    ? '取消勾选可单次直连'
                    : '本次将绕过代理直连'}
                </p>
              </>
            ) : (
              <div className="text-[12px] text-[var(--color-ink-secondary)]">
                出口路由：<span className="font-medium text-[var(--color-ink)]">直连</span>（账号未配置代理）
              </div>
            )}
          </div>

          <div className="flex flex-col gap-3">
            <div className="flex items-center justify-between gap-2">
              <span className="text-[12px] font-medium text-[var(--color-ink)]">登录认证方式</span>
              <SegmentedControl
                ariaLabel="SSH 认证方式"
                value={authMode}
                onChange={setAuthMode}
                options={[
                  { value: 'managed', label: '托管凭据' },
                  { value: 'temp', label: '一次性凭据' },
                ]}
              />
            </div>

            {authMode === 'managed' ? (
              <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
                <span>托管凭据</span>
                <Select
                  ariaLabel="托管凭据"
                  size="sm"
                  value={credentialId}
                  onChange={setCredentialId}
                  options={[
                    { value: '', label: '请选择托管凭据' },
                    ...credentials.map((cred) => ({
                      value: cred.id,
                      label: `${cred.name} (${cred.username} · ${cred.auth_type === 'key' ? '私钥' : '密码'})`,
                    })),
                  ]}
                  className="w-full font-normal"
                />
                {credentials.length === 0 && !credsQuery.isLoading && (
                  <span className="text-[11px] font-normal text-[var(--color-ink-muted)]">
                    暂无托管凭据，可切换「一次性凭据」
                  </span>
                )}
              </label>
            ) : (
              <div className="flex flex-col gap-3 rounded-[10px] border border-[var(--color-border)] bg-[var(--color-ground)] p-3.5">
                <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                  <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
                    <span>登录用户名</span>
                    <Input
                      type="text"
                      size="sm"
                      aria-label="一次性登录用户名"
                      value={tempUsername}
                      onChange={(e) => setTempUsername(e.target.value)}
                      placeholder="ubuntu / root"
                      className="font-mono font-normal"
                    />
                  </label>

                  <div className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
                    <span>认证类型</span>
                    <SegmentedControl<'password' | 'key'>
                      mode="group"
                      ariaLabel="认证类型"
                      value={tempSecretKind}
                      onChange={setTempSecretKind}
                      className="self-start"
                      options={[
                        { value: 'password', label: '密码' },
                        { value: 'key', label: '私钥' },
                      ]}
                    />
                  </div>
                </div>

                {tempSecretKind === 'password' ? (
                  <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
                    <span>一次性密码</span>
                    <Input
                      type="password"
                      size="sm"
                      aria-label="一次性密码"
                      autoComplete="new-password"
                      value={tempPassword}
                      onChange={(e) => setTempPassword(e.target.value)}
                      placeholder="输入密码（不落盘）"
                      className="font-mono font-normal"
                    />
                  </label>
                ) : (
                  <>
                    <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
                      <span>一次性私钥 (PEM)</span>
                      <textarea
                        rows={4}
                        aria-label="一次性私钥"
                        value={tempPrivateKey}
                        onChange={(e) => setTempPrivateKey(e.target.value)}
                        placeholder="-----BEGIN OPENSSH PRIVATE KEY-----"
                        className="p-3 rounded-[8px] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-xs)] font-mono text-[12px] font-normal text-[var(--color-ink)] placeholder:text-[var(--color-ink-muted)] transition-colors duration-150 ease-[var(--ease-out)] hover:border-[var(--color-border-strong)] focus:border-[var(--color-ink)] resize-y"
                      />
                    </label>
                    <label className="flex flex-col gap-1.5 text-[12px] font-medium text-[var(--color-ink)]">
                      <span>私钥口令（如有）</span>
                      <Input
                        type="password"
                        size="sm"
                        aria-label="一次性私钥口令"
                        autoComplete="new-password"
                        value={tempPassphrase}
                        onChange={(e) => setTempPassphrase(e.target.value)}
                        placeholder="无口令请留空"
                        className="font-mono font-normal"
                      />
                    </label>
                  </>
                )}
              </div>
            )}
          </div>

          {validationError && (
            <div
              role="alert"
              className="rounded-[8px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-3 py-2 text-[12px] text-[var(--color-status-danger)]"
            >
              {validationError}
            </div>
          )}
          </div>

          <div className="px-6 py-4 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex items-center justify-end gap-2 shrink-0">
            <Button tone="secondary" size="md" onClick={onClose}>
              取消
            </Button>
            <Button type="submit" tone="primary" size="md" disabled={ipChoices.length === 0}>
              连接终端
            </Button>
          </div>
        </form>
      </div>
    </div>
  );
}
