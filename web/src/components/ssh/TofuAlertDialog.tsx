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

import { useMutation } from '@tanstack/react-query';
import { AlertTriangle, ShieldAlert, X } from 'lucide-react';
import { useEffect, useId, useRef } from 'react';
import { ApiError, apiFetch } from '../../lib/api';
import { useDialogFocus } from '../../lib/keyboard';
import { Button } from '../ui/Button';

export interface TofuChallengeData {
  target: 'vm' | 'bastion';
  target_id?: string;
  target_ip?: string;
  status: 'untrusted' | 'changed';
  key_type: string;
  old_fingerprint?: string;
  new_fingerprint: string;
  can_trust: boolean;
  message?: string;
}

export interface TofuAlertDialogProps {
  open: boolean;
  vmId: string;
  vmName?: string;
  bastionId?: string | null;
  bastionName?: string;
  challenge: TofuChallengeData | null;
  onClose: () => void;
  onTrustedAndReconnect: () => void;
}

/**
 * Normalizes both nested backend `wsHostKeyChallengeFrame` and flat challenge payloads.
 */
export function normalizeHostKeyChallenge(raw: unknown): TofuChallengeData | null {
  if (!raw || typeof raw !== 'object') {
    return null;
  }
  const frame = raw as Record<string, unknown>;
  if (frame.type !== 'host_key_challenge') {
    return null;
  }
  const inner =
    frame.challenge && typeof frame.challenge === 'object'
      ? (frame.challenge as Record<string, unknown>)
      : frame;

  const newFp = typeof inner.new_fingerprint === 'string' ? inner.new_fingerprint : '';
  if (!newFp) {
    return null;
  }

  const target = inner.target === 'bastion' ? 'bastion' : 'vm';
  const status = inner.status === 'changed' ? 'changed' : 'untrusted';
  const canTrust = typeof frame.can_trust === 'boolean' ? frame.can_trust : true;

  return {
    target,
    target_id: typeof inner.target_id === 'string' ? inner.target_id : undefined,
    target_ip: typeof inner.target_ip === 'string' ? inner.target_ip : undefined,
    status,
    key_type: typeof inner.key_type === 'string' ? inner.key_type : 'unknown',
    old_fingerprint: typeof inner.old_fingerprint === 'string' ? inner.old_fingerprint : undefined,
    new_fingerprint: newFp,
    can_trust: canTrust,
    message: typeof frame.message === 'string' ? frame.message : undefined,
  };
}

/**
 * Explicit TOFU (Trust-On-First-Use) SSH host key confirmation & fingerprint-change danger dialog.
 * Never trusts automatically; requires explicit user confirmation before persisting the fingerprint.
 */
export function TofuAlertDialog({
  open,
  vmId,
  vmName,
  bastionId,
  bastionName,
  challenge,
  onClose,
  onTrustedAndReconnect,
}: TofuAlertDialogProps) {
  const dialogRef = useRef<HTMLDivElement>(null);
  const rejectButtonRef = useRef<HTMLButtonElement>(null);
  const titleId = useId();

  const trustMutation = useMutation({
    mutationFn: async (current: TofuChallengeData) => {
      if (current.target === 'bastion') {
        const resolvedBastionId = current.target_id || bastionId;
        if (!resolvedBastionId) {
          throw new Error('缺少跳板机 ID，无法提交指纹信任');
        }
        return apiFetch<{ trusted: boolean }>(
          `/api/v1/bastions/${encodeURIComponent(resolvedBastionId)}/trust-host-key`,
          {
            method: 'POST',
            json: {
              fingerprint: current.new_fingerprint,
            },
          },
        );
      }

      return apiFetch<{ trusted: boolean }>(
        `/api/v1/vms/${encodeURIComponent(vmId)}/ssh/trust-host-key`,
        {
          method: 'POST',
          json: {
            target_ip: current.target_ip ?? '',
            key_type: current.key_type,
            fingerprint: current.new_fingerprint,
          },
        },
      );
    },
    onSuccess: () => {
      onTrustedAndReconnect();
    },
  });

  useEffect(() => {
    trustMutation.reset();
    // Reset prior mutation errors whenever a new challenge dialog opens
  }, [open, challenge?.new_fingerprint, challenge?.status]);

  useDialogFocus(open && Boolean(challenge), dialogRef, {
    initialFocusRef: rejectButtonRef,
    onEscape: () => {
      if (!trustMutation.isPending) {
        onClose();
      }
    },
  });

  if (!open || !challenge) {
    return null;
  }

  const isChanged = challenge.status === 'changed';
  const isBastion = challenge.target === 'bastion';
  const targetDisplay = isBastion
    ? bastionName || challenge.target_ip || challenge.target_id || '托管跳板机'
    : `${vmName || vmId}${challenge.target_ip ? ` (${challenge.target_ip})` : ''}`;

  const dialogTitle = isChanged
    ? isBastion
      ? '跳板机公钥指纹已变更'
      : 'SSH 主机公钥指纹已变更'
    : isBastion
      ? '确认跳板机指纹'
      : '确认主机指纹';

  const actionLabel = isChanged ? '确认替换并重连' : '信任并连接';
  const errorMsg = trustMutation.isError
    ? trustMutation.error instanceof ApiError
      ? trustMutation.error.message
      : trustMutation.error instanceof Error
        ? trustMutation.error.message
        : '提交主机指纹信任失败'
    : null;

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-[var(--color-ink)]/35 px-4 py-6 overflow-hidden overscroll-contain"
      onMouseDown={(event) => {
        if (event.target === event.currentTarget && !trustMutation.isPending) {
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
        data-status={challenge.status}
        data-target={challenge.target}
        className="cloudex-overlay-enter w-full max-w-[540px] max-h-[90vh] max-h-[90dvh] flex flex-col rounded-[16px] bg-[var(--color-surface)] border border-[var(--color-border)] shadow-[var(--shadow-lg)] overflow-hidden"
      >
        <div
          className={[
            'px-6 py-4 border-b flex items-start justify-between gap-3 shrink-0',
            isChanged
              ? 'bg-[var(--color-status-danger-bg)] border-[var(--color-status-danger-border)]'
              : 'bg-[var(--color-status-warning-bg)] border-[var(--color-status-warning-border)]',
          ].join(' ')}
        >
          <div className="flex items-start gap-2.5 min-w-0">
            {isChanged ? (
              <ShieldAlert
                size={16}
                strokeWidth={1.5}
                className="text-[var(--color-status-danger)] shrink-0 mt-0.5"
                aria-hidden="true"
              />
            ) : (
              <AlertTriangle
                size={16}
                strokeWidth={1.5}
                className="text-[var(--color-status-warning)] shrink-0 mt-0.5"
                aria-hidden="true"
              />
            )}
            <div className="min-w-0">
              <h2
                id={titleId}
                className={[
                  'text-[15px] font-semibold',
                  isChanged
                    ? 'text-[var(--color-status-danger)]'
                    : 'text-[var(--color-status-warning)]',
                ].join(' ')}
              >
                {dialogTitle}
              </h2>
              <p className="mt-0.5 text-[12px] text-[var(--color-ink-secondary)] font-mono truncate">
                目标：{targetDisplay}
              </p>
            </div>
          </div>

          <button
            type="button"
            onClick={onClose}
            disabled={trustMutation.isPending}
            aria-label="关闭弹窗"
            className="w-7 h-7 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] disabled:opacity-50 shrink-0"
          >
            <X size={16} strokeWidth={1.5} aria-hidden="true" />
          </button>
        </div>

        <div className="p-6 overflow-y-auto overscroll-contain flex-1 min-h-0 flex flex-col gap-4">
          {isChanged ? (
            <div
              role="alert"
              className="rounded-[10px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-3.5 py-2.5 text-[12px] text-[var(--color-status-danger)] leading-5"
            >
              远端指纹与历史记录不符，可能存在劫持或实例已重装，请在带外核对后再替换
            </div>
          ) : (
            <div className="rounded-[10px] border border-[var(--color-status-warning-border)] bg-[var(--color-status-warning-bg)] px-3.5 py-2.5 text-[12px] text-[var(--color-status-warning)] leading-5">
              首次连接尚无信任记录，请核对下方 SHA-256 指纹
            </div>
          )}

          <div className="rounded-[10px] border border-[var(--color-border)] bg-[var(--color-ground)] p-3.5 flex flex-col gap-3">
            <div className="flex items-center justify-between text-[12px]">
              <span className="text-[var(--color-ink-muted)]">公钥算法</span>
              <span className="font-mono font-medium text-[var(--color-ink)]">
                {challenge.key_type || 'unknown'}
              </span>
            </div>

            {isChanged && (
              <div className="flex flex-col gap-1">
                <span className="text-[11px] font-medium text-[var(--color-ink-secondary)]">
                  旧指纹（已信任记录）
                </span>
                <div className="rounded-[6px] border border-[var(--color-border)] bg-[var(--color-surface)] px-2.5 py-1.5 font-mono text-[12px] text-[var(--color-ink-secondary)] break-all select-all">
                  {challenge.old_fingerprint || '—'}
                </div>
              </div>
            )}

            <div className="flex flex-col gap-1">
              <span
                className={[
                  'text-[11px] font-medium',
                  isChanged
                    ? 'text-[var(--color-status-danger)]'
                    : 'text-[var(--color-ink-secondary)]',
                ].join(' ')}
              >
                {isChanged ? '新指纹（本次握手提供）' : '主机指纹 (SHA-256)'}
              </span>
              <div
                className={[
                  'rounded-[6px] border px-2.5 py-1.5 font-mono text-[12px] font-medium break-all select-all',
                  isChanged
                    ? 'border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] text-[var(--color-status-danger)]'
                    : 'border-[var(--color-border-strong)] bg-[var(--color-surface)] text-[var(--color-ink)]',
                ].join(' ')}
              >
                {challenge.new_fingerprint}
              </div>
            </div>
          </div>

          {!challenge.can_trust && (
            <div
              role="status"
              className="rounded-[10px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-3.5 py-2.5 text-[12px] text-[var(--color-status-danger)]"
            >
              当前角色无权更新跳板机指纹，请联系管理员处理
            </div>
          )}

          {errorMsg && (
            <div
              role="alert"
              className="rounded-[10px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-3.5 py-2.5 text-[12px] text-[var(--color-status-danger)]"
            >
              {errorMsg}
            </div>
          )}
        </div>

        <div className="px-6 py-4 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex items-center justify-end gap-2 shrink-0">
          <Button
            ref={rejectButtonRef}
            tone="secondary"
            size="md"
            disabled={trustMutation.isPending}
            onClick={onClose}
          >
            拒绝连接
          </Button>
          <Button
            tone={isChanged ? 'danger' : 'primary'}
            size="md"
            disabled={!challenge.can_trust}
            loading={trustMutation.isPending}
            onClick={() => trustMutation.mutate(challenge)}
          >
            {actionLabel}
          </Button>
        </div>
      </div>
    </div>
  );
}
