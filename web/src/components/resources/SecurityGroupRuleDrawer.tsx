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

import { useMutation, useQuery } from '@tanstack/react-query';
import { Plus, Shield, ShieldAlert, Trash2, X } from 'lucide-react';
import { useEffect, useId, useRef, useState } from 'react';
import { apiFetch } from '../../lib/api';
import type { CloudProvider } from '../../lib/capabilities';
import { formatResourceId } from '../../lib/format';
import { useDialogFocus } from '../../lib/keyboard';
import { ProviderMark } from '../cloud/ProviderMark';
import { Button } from '../ui/Button';
import { EmptyState } from '../ui/EmptyState';
import { SegmentedControl } from '../ui/SegmentedControl';
import { Select } from '../ui/Select';
import { extractErrorMessage } from './ResourceShared';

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

export interface SecurityGroupItem {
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
  vpc_external_id: string;
  description: string;
  rules: SecurityGroupRuleItem[];
  tags: Record<string, string>;
  synced_at?: string | null;
}

export type RuleDirection = 'ingress' | 'egress';
export type RuleAction = 'allow' | 'deny';
export type RuleProtocol = 'tcp' | 'udp' | 'icmp' | 'any';

export interface EditableRuleDraft {
  localKey: string;
  id?: string;
  direction: RuleDirection;
  action: RuleAction;
  protocol: RuleProtocol;
  ports: string;
  cidr: string;
  priority: string;
  description: string;
}

export function normalizeDirection(raw: string): RuleDirection {
  const val = raw.trim().toLowerCase();
  if (val === 'out' || val === 'outbound' || val === 'egress') {
    return 'egress';
  }
  return 'ingress';
}

export function normalizeAction(raw: string): RuleAction {
  return raw.trim().toLowerCase() === 'deny' ? 'deny' : 'allow';
}

export function normalizeProtocol(raw: string): RuleProtocol {
  const val = raw.trim().toLowerCase();
  if (val === 'tcp' || val === 'udp' || val === 'icmp') {
    return val;
  }
  return 'any';
}

export function formatRulePorts(ports?: string | null): string {
  const trimmed = (ports ?? '').trim();
  return trimmed || '全部';
}

export function toDraftRule(rule: SecurityGroupRuleItem, idx: number): EditableRuleDraft {
  return {
    localKey: rule.id || `rule-${idx}-${Math.random().toString(36).slice(2, 8)}`,
    id: rule.id,
    direction: normalizeDirection(rule.direction),
    action: normalizeAction(rule.action),
    protocol: normalizeProtocol(rule.protocol),
    ports: rule.ports ?? '',
    cidr: rule.cidr ?? '',
    priority: String(typeof rule.priority === 'number' && rule.priority >= 0 ? rule.priority : 100),
    description: rule.description ?? '',
  };
}

function isValidIPv4(ip: string): boolean {
  const parts = ip.split('.');
  if (parts.length !== 4) return false;
  return parts.every((part) => {
    if (!/^\d{1,3}$/.test(part)) return false;
    if (part.length > 1 && part.startsWith('0')) return false;
    const num = Number(part);
    return num >= 0 && num <= 255;
  });
}

function isValidIPv6(ip: string): boolean {
  if (!ip || ip.includes(':::')) return false;
  const doubleColonCount = ip.split('::').length - 1;
  if (doubleColonCount > 1) return false;

  const [leftRaw, rightRaw] = ip.split('::');
  const left = leftRaw ? leftRaw.split(':') : [];
  const right = rightRaw ? rightRaw.split(':') : [];
  const hexGroupRe = /^[0-9a-fA-F]{1,4}$/;

  if (!left.every((g) => hexGroupRe.test(g))) return false;
  if (!right.every((g) => hexGroupRe.test(g))) return false;

  if (doubleColonCount === 0) {
    return left.length === 8;
  }
  return left.length + right.length < 8;
}

export function isValidCIDR(raw: string): boolean {
  const trimmed = raw.trim();
  const slashIdx = trimmed.indexOf('/');
  if (slashIdx <= 0 || slashIdx !== trimmed.lastIndexOf('/')) {
    return false;
  }
  const ipPart = trimmed.slice(0, slashIdx);
  const prefixPart = trimmed.slice(slashIdx + 1);
  if (!/^\d{1,3}$/.test(prefixPart)) {
    return false;
  }
  if (prefixPart.length > 1 && prefixPart.startsWith('0')) {
    return false;
  }
  const prefix = Number(prefixPart);
  if (isValidIPv4(ipPart)) {
    return prefix >= 0 && prefix <= 32;
  }
  if (isValidIPv6(ipPart)) {
    return prefix >= 0 && prefix <= 128;
  }
  return false;
}

export function validateAndNormalizePorts(
  rawPorts: string,
  protocol: RuleProtocol,
): { ok: true; ports: string } | { ok: false; error: string } {
  const trimmed = rawPorts.trim();
  if (trimmed === '' || trimmed === '*' || trimmed.toLowerCase() === 'all' || trimmed === '0-65535') {
    return { ok: true, ports: '' };
  }
  if (protocol === 'icmp' || protocol === 'any') {
    return { ok: false, error: `协议 ${protocol.toUpperCase()} 不支持指定端口范围 "${trimmed}"` };
  }
  const segments = trimmed.split(',');
  const cleaned: string[] = [];
  for (const segRaw of segments) {
    const seg = segRaw.trim();
    if (!seg) {
      return { ok: false, error: `端口格式无效："${trimmed}"` };
    }
    if (seg.includes('-')) {
      const bounds = seg.split('-');
      if (bounds.length !== 2 || !/^\d+$/.test(bounds[0].trim()) || !/^\d+$/.test(bounds[1].trim())) {
        return { ok: false, error: `端口范围格式无效："${seg}"` };
      }
      const from = Number(bounds[0].trim());
      const to = Number(bounds[1].trim());
      if (from < 0 || to > 65535 || from > to) {
        return {
          ok: false,
          error: `端口范围 "${seg}" 必须在 0..65535 之间且起始端口 <= 结束端口`,
        };
      }
      cleaned.push(from === to ? String(from) : `${from}-${to}`);
    } else {
      if (!/^\d+$/.test(seg)) {
        return { ok: false, error: `端口 "${seg}" 必须为 0..65535 整数` };
      }
      const port = Number(seg);
      if (port < 0 || port > 65535) {
        return { ok: false, error: `端口 "${seg}" 必须在 0..65535 之间` };
      }
      cleaned.push(String(port));
    }
  }
  return { ok: true, ports: cleaned.join(',') };
}

export function validateDraftRules(
  drafts: EditableRuleDraft[],
): { ok: true; rules: SecurityGroupRuleItem[] } | { ok: false; error: string; direction: RuleDirection } {
  const normalized: SecurityGroupRuleItem[] = [];
  const dirOrdinals: Record<RuleDirection, number> = { ingress: 0, egress: 0 };
  for (let i = 0; i < drafts.length; i += 1) {
    const r = drafts[i];
    dirOrdinals[r.direction] += 1;
    const ordinal = dirOrdinals[r.direction];
    const dirLabel = r.direction === 'ingress' ? '入站' : '出站';
    const cidr = r.cidr.trim();
    if (!cidr || !isValidCIDR(cidr)) {
      return {
        ok: false,
        direction: r.direction,
        error: `${dirLabel}规则第 ${ordinal} 条：CIDR "${cidr || '空'}" 格式无效（示例：10.24.0.0/16 或 0.0.0.0/0）`,
      };
    }

    const portResult = validateAndNormalizePorts(r.ports, r.protocol);
    if (!portResult.ok) {
      return {
        ok: false,
        direction: r.direction,
        error: `${dirLabel}规则第 ${ordinal} 条：${portResult.error}`,
      };
    }

    const priorityText = r.priority.trim();
    if (!/^\d+$/.test(priorityText)) {
      return {
        ok: false,
        direction: r.direction,
        error: `${dirLabel}规则第 ${ordinal} 条：优先级必须为非负整数`,
      };
    }
    const priority = Number(priorityText);

    const out: SecurityGroupRuleItem = {
      direction: r.direction,
      action: r.action,
      protocol: r.protocol,
      ports: portResult.ports,
      cidr,
      priority,
    };
    if (r.id) out.id = r.id;
    const desc = r.description.trim();
    if (desc) out.description = desc;
    normalized.push(out);
  }
  return { ok: true, rules: normalized };
}

export function hasPublicOpenRule(rules: Array<{ action: string; cidr: string }>): boolean {
  return rules.some((r) => {
    const act = r.action.trim().toLowerCase();
    const cidr = r.cidr.trim();
    return act === 'allow' && (cidr === '0.0.0.0/0' || cidr === '::/0');
  });
}

export function protocolDisplay(protocol: string): string {
  const p = normalizeProtocol(protocol);
  if (p === 'any') return 'ALL';
  return p.toUpperCase();
}

export interface SecurityGroupRuleDrawerProps {
  sg: SecurityGroupItem | null;
  canWrite: boolean;
  onClose: () => void;
  onSaved: (updated: SecurityGroupItem) => void;
  switcherGroups?: SecurityGroupItem[];
  onSelectGroup?: (group: SecurityGroupItem) => void;
}

/**
 * Shared right-side security group rule editor drawer with optional multi-SG switcher.
 */
export function SecurityGroupRuleDrawer({
  sg,
  canWrite,
  onClose,
  onSaved,
  switcherGroups,
  onSelectGroup,
}: SecurityGroupRuleDrawerProps) {
  const [activeDirection, setActiveDirection] = useState<RuleDirection>('ingress');
  const [draftRules, setDraftRules] = useState<EditableRuleDraft[]>([]);
  const [isDirty, setIsDirty] = useState(false);
  const [dirtyBackdropNotice, setDirtyBackdropNotice] = useState(false);
  const [validationError, setValidationError] = useState<string | null>(null);
  const prevSgIdRef = useRef<string | null>(null);
  const drawerRef = useRef<HTMLDivElement>(null);
  const drawerTitleId = useId();

  const detailQuery = useQuery({
    queryKey: ['security-group', sg?.id],
    queryFn: () => apiFetch<SecurityGroupItem>(`/api/v1/security-groups/${sg!.id}`),
    enabled: Boolean(sg),
  });

  const activeSg = detailQuery.data ?? sg;

  const saveMutation = useMutation({
    mutationFn: ({ sgId, rules }: { sgId: string; rules: SecurityGroupRuleItem[] }) =>
      apiFetch<SecurityGroupItem>(`/api/v1/security-groups/${sgId}/rules`, {
        method: 'PUT',
        json: {
          mode: 'replace',
          rules,
        },
      }),
    onSuccess: (updated) => {
      setIsDirty(false);
      setDirtyBackdropNotice(false);
      setValidationError(null);
      setDraftRules((updated.rules ?? []).map((r, i) => toDraftRule(r, i)));
      onSaved(updated);
    },
  });
  const resetSaveMutation = saveMutation.reset;

  useEffect(() => {
    resetSaveMutation();
    if (!sg) {
      prevSgIdRef.current = null;
      setDraftRules([]);
      setIsDirty(false);
      setDirtyBackdropNotice(false);
      setValidationError(null);
      return;
    }
    if (prevSgIdRef.current !== sg.id) {
      setActiveDirection('ingress');
      prevSgIdRef.current = sg.id;
    }
    setIsDirty(false);
    setDirtyBackdropNotice(false);
    setValidationError(null);
    setDraftRules((sg.rules ?? []).map((r, i) => toDraftRule(r, i)));
  }, [sg, resetSaveMutation]);

  useEffect(() => {
    if (!detailQuery.data || isDirty) return;
    setDraftRules((detailQuery.data.rules ?? []).map((r, i) => toDraftRule(r, i)));
  }, [detailQuery.data, isDirty]);

  useDialogFocus(Boolean(sg), drawerRef, {
    onEscape: () => {
      if (saveMutation.isPending) return;
      if (isDirty) {
        setDirtyBackdropNotice(true);
        return;
      }
      onClose();
    },
  });

  if (!sg || !activeSg) return null;

  const inboundRules = draftRules.filter((r) => r.direction === 'ingress');
  const outboundRules = draftRules.filter((r) => r.direction === 'egress');
  const visibleRules = activeDirection === 'ingress' ? inboundRules : outboundRules;
  const openInbound = hasPublicOpenRule(inboundRules);
  const showGroupSwitcher = Boolean(switcherGroups && switcherGroups.length > 1 && onSelectGroup);

  const handleAddRule = () => {
    if (saveMutation.isPending) return;
    setValidationError(null);
    saveMutation.reset();
    setIsDirty(true);
    setDraftRules((prev) => [
      ...prev,
      {
        localKey: `new-${Date.now()}-${Math.random().toString(36).slice(2, 7)}`,
        direction: activeDirection,
        action: 'allow',
        protocol: 'tcp',
        ports: '',
        cidr: '',
        priority: '100',
        description: '',
      },
    ]);
  };

  const handleUpdateRule = (localKey: string, patch: Partial<EditableRuleDraft>) => {
    if (saveMutation.isPending) return;
    setValidationError(null);
    saveMutation.reset();
    setIsDirty(true);
    setDraftRules((prev) =>
      prev.map((item) => {
        if (item.localKey !== localKey) return item;
        const next = { ...item, ...patch };
        if (patch.protocol && (patch.protocol === 'icmp' || patch.protocol === 'any')) {
          next.ports = '';
        }
        return next;
      }),
    );
  };

  const handleRemoveRule = (localKey: string) => {
    if (saveMutation.isPending) return;
    setValidationError(null);
    saveMutation.reset();
    setIsDirty(true);
    setDraftRules((prev) => prev.filter((item) => item.localKey !== localKey));
  };

  const handleSave = () => {
    if (saveMutation.isPending) return;
    saveMutation.reset();
    const checked = validateDraftRules(draftRules);
    if (!checked.ok) {
      setValidationError(checked.error);
      setActiveDirection(checked.direction);
      return;
    }
    setValidationError(null);
    saveMutation.mutate({ sgId: activeSg.id, rules: checked.rules });
  };

  const handleReset = () => {
    if (saveMutation.isPending) return;
    setValidationError(null);
    saveMutation.reset();
    setIsDirty(false);
    setDirtyBackdropNotice(false);
    setDraftRules((activeSg.rules ?? []).map((r, i) => toDraftRule(r, i)));
  };

  return (
    <div
      className="fixed inset-0 z-50 flex justify-end bg-[var(--color-ink)]/35 overflow-hidden overscroll-contain"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget && !saveMutation.isPending) {
          if (isDirty) {
            setDirtyBackdropNotice(true);
            return;
          }
          onClose();
        }
      }}
    >
      <div
        ref={drawerRef}
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-labelledby={drawerTitleId}
        className="cloudex-overlay-enter w-full max-w-[820px] h-full bg-[var(--color-surface)] border-l border-[var(--color-border)] shadow-[var(--shadow-lg)] flex flex-col overflow-hidden overscroll-contain"
      >
        {/* Drawer Header */}
        <div className="px-6 py-4 border-b border-[var(--color-border)] flex items-start justify-between gap-4 shrink-0">
          <div className="min-w-0">
            <div className="flex items-center gap-2.5 flex-wrap">
              <h2
                id={drawerTitleId}
                className="font-mono text-[15px] font-semibold text-[var(--color-ink)] m-0"
                title={activeSg.name || activeSg.external_id}
              >
                <span className="sr-only">安全组规则 · </span>
                {activeSg.name || formatResourceId(activeSg.external_id)}
              </h2>
              <span
                className="font-mono text-[12px] text-[var(--color-ink-muted)] truncate max-w-[280px]"
                title={activeSg.external_id}
              >
                {formatResourceId(activeSg.external_id)}
              </span>
              {!canWrite && (
                <span className="inline-flex items-center h-5 px-2 rounded-[4px] bg-[var(--color-surface-subtle)] border border-[var(--color-border)] text-[11px] text-[var(--color-ink-secondary)]">
                  只读模式
                </span>
              )}
            </div>
            <div className="mt-1 flex flex-wrap items-center gap-2 min-w-0 text-[12px] text-[var(--color-ink-muted)] font-mono">
              <ProviderMark
                provider={activeSg.provider}
                label={activeSg.account_name || activeSg.account_id}
              />
              <span>/</span>
              <span>{activeSg.region_id}</span>
              {activeSg.vpc_external_id && (
                <>
                  <span>/</span>
                  <span className="truncate max-w-[240px]" title={activeSg.vpc_external_id}>
                    {formatResourceId(activeSg.vpc_external_id)}
                  </span>
                </>
              )}
            </div>
          </div>

          <div className="flex items-center gap-2 shrink-0">
            {showGroupSwitcher && switcherGroups && onSelectGroup && (
              <Select
                size="sm"
                ariaLabel="切换安全组"
                disabled={saveMutation.isPending}
                value={activeSg.id}
                onChange={(nextId) => {
                  if (saveMutation.isPending || nextId === activeSg.id) return;
                  if (isDirty) {
                    setDirtyBackdropNotice(true);
                    return;
                  }
                  const nextGroup = switcherGroups.find((group) => group.id === nextId);
                  if (nextGroup) {
                    onSelectGroup(nextGroup);
                  }
                }}
                options={switcherGroups.map((group) => ({
                  value: group.id,
                  label: group.name || formatResourceId(group.external_id),
                  description: group.name ? formatResourceId(group.external_id) : undefined,
                }))}
                className="min-w-[140px] max-w-[220px]"
              />
            )}

            <button
              type="button"
              onClick={() => {
                if (!saveMutation.isPending) onClose();
              }}
              disabled={saveMutation.isPending}
              aria-label="关闭规则抽屉"
              className="w-7 h-7 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] disabled:opacity-50 disabled:cursor-not-allowed shrink-0"
            >
              <X size={16} strokeWidth={1.5} aria-hidden="true" />
            </button>
          </div>
        </div>

        {/* Direction Tabs + Add Button */}
        <div className="px-6 py-2.5 border-b border-[var(--color-border)] bg-[var(--color-surface)] flex flex-wrap items-center justify-between gap-3 shrink-0">
          <SegmentedControl
            ariaLabel="安全组规则方向"
            value={activeDirection}
            onChange={setActiveDirection}
            options={[
              { value: 'ingress', label: `入站 (${inboundRules.length})` },
              { value: 'egress', label: `出站 (${outboundRules.length})` },
            ]}
          />

          {canWrite && (
            <Button
              tone="primary"
              size="sm"
              disabled={saveMutation.isPending}
              onClick={handleAddRule}
            >
              <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
              <span>添加规则</span>
            </Button>
          )}
        </div>

        {openInbound && (
          <div className="px-6 py-2 bg-[var(--color-status-warning-bg)] border-b border-[var(--color-status-warning-border)] flex items-center justify-between gap-3 text-[12px] text-[var(--color-status-warning)] shrink-0">
            <span className="inline-flex items-center gap-1.5 font-medium">
              <ShieldAlert size={14} strokeWidth={1.5} aria-hidden="true" />
              <span>入站规则包含全网放通（0.0.0.0/0 或 ::/0）</span>
            </span>
          </div>
        )}

        {/* Unsaved dirty backdrop warning */}
        {dirtyBackdropNotice && isDirty && (
          <div
            role="status"
            className="mx-6 mt-3 rounded-[8px] border border-[var(--color-status-warning-border)] bg-[var(--color-status-warning-bg)] px-3.5 py-2 text-[12px] text-[var(--color-status-warning)] flex items-center justify-between gap-2 shrink-0"
          >
            <span>存在未保存修改</span>
            <button
              type="button"
              disabled={saveMutation.isPending}
              onClick={() => {
                if (!saveMutation.isPending) onClose();
              }}
              className="text-[12px] font-medium text-current underline cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed shrink-0"
            >
              取消
            </button>
          </div>
        )}

        {/* Validation / API error banner */}
        {(validationError || saveMutation.isError) && (
          <div
            role="alert"
            className="mx-6 mt-3 rounded-[8px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-3.5 py-2 text-[12px] text-[var(--color-status-danger)] shrink-0"
          >
            {validationError ?? extractErrorMessage(saveMutation.error, '保存安全组规则失败')}
          </div>
        )}

        {/* Rules Body */}
        <div className="flex-1 min-h-0 overflow-y-auto overscroll-contain px-6 py-4">
          {visibleRules.length === 0 ? (
            <div className="rounded-[12px] border border-[var(--color-border)] bg-[var(--color-surface)]">
              <EmptyState
                compact
                icon={Shield}
                title={`暂无${activeDirection === 'ingress' ? '入站' : '出站'}规则`}
                description={canWrite ? '点击上方「添加规则」配置允许或拒绝流量策略' : undefined}
              />
            </div>
          ) : (
            <div
              className="rounded-[12px] border border-[var(--color-border)] bg-[var(--color-surface)] overflow-x-auto"
              tabIndex={0}
              role="region"
              aria-label={activeDirection === 'ingress' ? '入站规则列表' : '出站规则列表'}
            >
              <table className="w-full border-collapse">
                <thead>
                  <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)] text-left text-[12px] font-medium text-[var(--color-ink-muted)]">
                    <th scope="col" className="py-2.5 px-2 whitespace-nowrap">策略</th>
                    <th scope="col" className="py-2.5 px-2 whitespace-nowrap">协议</th>
                    <th scope="col" className="py-2.5 px-2 whitespace-nowrap">端口范围</th>
                    <th scope="col" className="py-2.5 px-2 whitespace-nowrap">
                      {activeDirection === 'ingress' ? '源 CIDR' : '目标 CIDR'}
                    </th>
                    <th scope="col" className="py-2.5 px-2 whitespace-nowrap">优先级</th>
                    <th scope="col" className="py-2.5 px-2 whitespace-nowrap">备注</th>
                    {canWrite && (
                      <th scope="col" className="py-2.5 px-2 w-10 text-right whitespace-nowrap">操作</th>
                    )}
                  </tr>
                </thead>
                <tbody>
                  {visibleRules.map((rule) => {
                    const portDisabled = rule.protocol === 'icmp' || rule.protocol === 'any';
                    return (
                      <tr
                        key={rule.localKey}
                        className="bg-[var(--color-surface)] border-b last:border-b-0 border-[var(--color-border)] hover:bg-[var(--color-surface-subtle)] transition-colors duration-150 ease-[var(--ease-out)]"
                      >
                        <td className="py-2 px-2 align-middle">
                          {canWrite ? (
                            <Select
                              ariaLabel="规则策略"
                              size="xs"
                              disabled={saveMutation.isPending}
                              value={rule.action}
                              onChange={(val) =>
                                handleUpdateRule(rule.localKey, {
                                  action: val as RuleAction,
                                })
                              }
                              options={[
                                { value: 'allow', label: '允许' },
                                { value: 'deny', label: '拒绝' },
                              ]}
                              className="w-[72px]"
                            />
                          ) : (
                            <span
                              className={[
                                'inline-flex items-center h-5 px-1.5 rounded-[4px] border text-[11px] font-medium whitespace-nowrap',
                                rule.action === 'deny'
                                  ? 'bg-[var(--color-status-danger-bg)] border-[var(--color-status-danger-border)] text-[var(--color-status-danger)]'
                                  : 'bg-[var(--color-status-running-bg)] border-[var(--color-status-running-border)] text-[var(--color-status-running)]',
                              ].join(' ')}
                            >
                              {rule.action === 'deny' ? '拒绝' : '允许'}
                            </span>
                          )}
                        </td>

                        <td className="py-2 px-2 align-middle">
                          {canWrite ? (
                            <Select
                              ariaLabel="协议"
                              size="xs"
                              mono
                              disabled={saveMutation.isPending}
                              value={rule.protocol}
                              onChange={(val) =>
                                handleUpdateRule(rule.localKey, {
                                  protocol: val as RuleProtocol,
                                })
                              }
                              options={[
                                { value: 'tcp', label: 'TCP' },
                                { value: 'udp', label: 'UDP' },
                                { value: 'icmp', label: 'ICMP' },
                                { value: 'any', label: 'ALL' },
                              ]}
                              className="w-[76px]"
                            />
                          ) : (
                            <span className="font-mono text-[12px] font-medium text-[var(--color-ink)]">
                              {protocolDisplay(rule.protocol)}
                            </span>
                          )}
                        </td>

                        <td className="py-2 px-2 align-middle">
                          {canWrite ? (
                            <input
                              type="text"
                              aria-label="端口范围"
                              disabled={portDisabled || saveMutation.isPending}
                              value={portDisabled ? '' : rule.ports}
                              onChange={(e) =>
                                handleUpdateRule(rule.localKey, { ports: e.target.value })
                              }
                              placeholder={portDisabled ? '全部' : '443 或 80-90'}
                              className="h-7 w-[108px] px-2 rounded-[6px] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-xs)] transition-colors duration-150 ease-[var(--ease-out)] hover:border-[var(--color-border-strong)] focus:border-[var(--color-ink)] disabled:bg-[var(--color-surface-subtle)] disabled:text-[var(--color-ink-muted)] disabled:border-[var(--color-border)] disabled:shadow-none font-mono text-[12px] tabular-nums text-[var(--color-ink)]"
                            />
                          ) : (
                            <span
                              title={formatRulePorts(rule.ports)}
                              className="block max-w-[120px] truncate font-mono text-[12px] tabular-nums text-[var(--color-ink)]"
                            >
                              {formatRulePorts(rule.ports)}
                            </span>
                          )}
                        </td>

                        <td className="py-2 px-2 align-middle">
                          {canWrite ? (
                            <input
                              type="text"
                              aria-label="CIDR"
                              disabled={saveMutation.isPending}
                              value={rule.cidr}
                              onChange={(e) =>
                                handleUpdateRule(rule.localKey, { cidr: e.target.value })
                              }
                              placeholder="0.0.0.0/0"
                              className="h-7 w-[124px] px-2 rounded-[6px] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-xs)] transition-colors duration-150 ease-[var(--ease-out)] hover:border-[var(--color-border-strong)] focus:border-[var(--color-ink)] disabled:bg-[var(--color-surface-subtle)] disabled:text-[var(--color-ink-muted)] disabled:border-[var(--color-border)] disabled:shadow-none font-mono text-[12px] tabular-nums text-[var(--color-ink)]"
                            />
                          ) : (
                            <span
                              title={rule.cidr}
                              className="block max-w-[152px] truncate font-mono text-[12px] tabular-nums text-[var(--color-ink)]"
                            >
                              {rule.cidr}
                            </span>
                          )}
                        </td>

                        <td className="py-2 px-2 align-middle">
                          {canWrite ? (
                            <input
                              type="number"
                              min={0}
                              aria-label="优先级"
                              disabled={saveMutation.isPending}
                              value={rule.priority}
                              onChange={(e) =>
                                handleUpdateRule(rule.localKey, { priority: e.target.value })
                              }
                              className="h-7 w-[64px] px-2 rounded-[6px] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-xs)] transition-colors duration-150 ease-[var(--ease-out)] hover:border-[var(--color-border-strong)] focus:border-[var(--color-ink)] disabled:bg-[var(--color-surface-subtle)] disabled:text-[var(--color-ink-muted)] disabled:border-[var(--color-border)] disabled:shadow-none font-mono text-[12px] tabular-nums text-[var(--color-ink)]"
                            />
                          ) : (
                            <span className="font-mono text-[12px] tabular-nums text-[var(--color-ink-muted)]">
                              {rule.priority}
                            </span>
                          )}
                        </td>

                        <td className="py-2 px-2 align-middle">
                          {canWrite ? (
                            <input
                              type="text"
                              aria-label="备注"
                              disabled={saveMutation.isPending}
                              value={rule.description}
                              onChange={(e) =>
                                handleUpdateRule(rule.localKey, { description: e.target.value })
                              }
                              className="h-7 w-full min-w-[84px] px-2 rounded-[6px] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-xs)] transition-colors duration-150 ease-[var(--ease-out)] hover:border-[var(--color-border-strong)] focus:border-[var(--color-ink)] disabled:bg-[var(--color-surface-subtle)] disabled:text-[var(--color-ink-muted)] disabled:border-[var(--color-border)] disabled:shadow-none text-[12px] text-[var(--color-ink)]"
                            />
                          ) : (
                            <span
                              title={rule.description || undefined}
                              className="block truncate max-w-[160px] text-[12px] text-[var(--color-ink-secondary)]"
                            >
                              {rule.description || '—'}
                            </span>
                          )}
                        </td>

                        {canWrite && (
                          <td className="py-2 px-2 w-10 text-right align-middle">
                            <Button
                              tone="ghost"
                              size="xs"
                              aria-label="删除规则"
                              disabled={saveMutation.isPending}
                              onClick={() => handleRemoveRule(rule.localKey)}
                              className="px-1.5"
                            >
                              <Trash2 size={14} strokeWidth={1.5} aria-hidden="true" />
                            </Button>
                          </td>
                        )}
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
        </div>

        {/* Drawer Footer */}
        <div className="px-6 py-4 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex items-center justify-between gap-3 shrink-0">
          <span className="text-[12px] text-[var(--color-ink-muted)] tabular-nums">
            共 {draftRules.length} 条规则（入站 {inboundRules.length} / 出站 {outboundRules.length}）
          </span>
          <div className="flex items-center gap-2">
            {canWrite ? (
              <>
                <Button
                  tone="secondary"
                  size="md"
                  disabled={!isDirty || saveMutation.isPending}
                  onClick={handleReset}
                >
                  重置变更
                </Button>
                <Button
                  tone="primary"
                  size="md"
                  loading={saveMutation.isPending}
                  onClick={handleSave}
                >
                  保存规则
                </Button>
              </>
            ) : (
              <Button tone="secondary" size="md" onClick={onClose}>
                关闭
              </Button>
            )}
          </div>
        </div>
      </div>
    </div>
  );
}
