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

import { AlertCircle, Check, Copy, X } from 'lucide-react';
import { useEffect, useId, useRef, useState, type ReactNode, type RefObject } from 'react';
import { ApiError } from '../../lib/api';
import type { CloudProvider } from '../../lib/capabilities';
import { useDialogFocus } from '../../lib/keyboard';
import { Button, type ButtonTone } from '../ui/Button';
import { SegmentedControl, type SegmentedOption } from '../ui/SegmentedControl';
import { Select } from '../ui/Select';

export interface AccountOption {
  id: string;
  name: string;
  provider: CloudProvider;
  group_name?: string;
}

export interface AccountRegionOption {
  id: string;
  account_id: string;
  region_id: string;
  region_name: string;
  enabled: boolean;
  vm_count?: number;
}

export interface VmOption {
  id: string;
  account_id: string;
  region_id: string;
  external_id: string;
  name: string;
  status: string;
}

const PROVIDER_TABS: ReadonlyArray<SegmentedOption<'' | CloudProvider>> = [
  { value: '', label: '全部' },
  { value: 'aws', label: 'AWS', dotColor: 'var(--color-provider-aws)' },
  { value: 'azure', label: 'Azure', dotColor: 'var(--color-provider-azure)' },
  { value: 'google', label: 'GCP', dotColor: 'var(--color-provider-gcp-blue)' },
];

/** Extracts a user-facing error message from an unknown thrown error. */
export function extractErrorMessage(err: unknown, fallback: string): string {
  if (err instanceof ApiError) return err.message;
  if (err instanceof Error && err.message) return err.message;
  return fallback;
}

/** Builds a clean query string omitting empty parameter values. */
export function buildResourceQueryString(
  entries: Record<string, string | number | boolean | undefined | null>,
): string {
  const params = new URLSearchParams();
  for (const [key, val] of Object.entries(entries)) {
    if (val === undefined || val === null || val === '' || val === false) {
      continue;
    }
    params.set(key, String(val));
  }
  return params.toString();
}

/** Segmented cloud-provider filter tabs (`全部` / `AWS` / `Azure` / `GCP`). */
export function ProviderFilterTabs({
  value,
  onChange,
}: {
  value: '' | CloudProvider;
  onChange: (next: '' | CloudProvider) => void;
}) {
  return (
    <SegmentedControl
      ariaLabel="按云厂商筛选"
      value={value}
      onChange={onChange}
      options={PROVIDER_TABS}
    />
  );
}

/** Tight bottom table pagination bar shared across Cloudex inventory tables. */
export function PaginationBar({
  total,
  unitLabel,
  page,
  pageSize,
  totalPages,
  onPageChange,
  onPageSizeChange,
}: {
  total: number;
  unitLabel: string;
  page: number;
  pageSize: number;
  totalPages: number;
  onPageChange: (nextPage: number) => void;
  onPageSizeChange: (nextSize: number) => void;
}) {
  return (
    <div className="px-4 py-3 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex flex-wrap items-center justify-between gap-3 text-[12px] text-[var(--color-ink-muted)]">
      <span className="tabular-nums">
        共 {total} {unitLabel}
      </span>

      <div className="flex items-center gap-2">
        <Select
          ariaLabel="每页显示条数"
          size="sm"
          value={String(pageSize)}
          onChange={(val) => onPageSizeChange(Number.parseInt(val, 10) || 20)}
          options={[
            { value: '10', label: '10 条/页' },
            { value: '20', label: '20 条/页' },
            { value: '50', label: '50 条/页' },
          ]}
          className="min-w-[92px] tabular-nums"
        />
        <Button
          tone="secondary"
          size="sm"
          disabled={page <= 1}
          onClick={() => onPageChange(Math.max(1, page - 1))}
        >
          上一页
        </Button>
        <span className="font-mono text-[12px] tabular-nums text-[var(--color-ink)] px-1">
          {page} / {Math.max(1, totalPages)}
        </span>
        <Button
          tone="secondary"
          size="sm"
          disabled={totalPages === 0 || page >= totalPages}
          onClick={() => onPageChange(page + 1)}
        >
          下一页
        </Button>
      </div>
    </div>
  );
}

/** Accessible centered modal dialog with Escape, focus trap, and backdrop dismissal. */
export function ModalDialog({
  open,
  title,
  onClose,
  isPending = false,
  maxWidthClass = 'max-w-[460px]',
  initialFocusRef,
  children,
  footer,
}: {
  open: boolean;
  title: string;
  onClose: () => void;
  isPending?: boolean;
  maxWidthClass?: string;
  initialFocusRef?: RefObject<HTMLElement | null>;
  children: ReactNode;
  footer?: ReactNode;
}) {
  const dialogRef = useRef<HTMLDivElement>(null);
  const titleId = useId();

  useDialogFocus(open, dialogRef, {
    initialFocusRef,
    onEscape: isPending ? undefined : onClose,
  });

  if (!open) return null;

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center p-4 bg-[var(--color-ink)]/35 overflow-hidden overscroll-contain"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget && !isPending) {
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
          <h2
            id={titleId}
            className="text-[15px] font-semibold text-[var(--color-ink)] m-0 min-w-0 truncate"
          >
            {title}
          </h2>
          <button
            type="button"
            onClick={onClose}
            disabled={isPending}
            aria-label="关闭对话框"
            className="min-w-6 min-h-6 w-7 h-7 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] disabled:opacity-50 shrink-0"
          >
            <X size={16} strokeWidth={1.5} aria-hidden="true" />
          </button>
        </div>

        <div className="p-6 flex flex-col gap-3 min-h-0 overflow-y-auto overscroll-contain">
          {children}
        </div>

        {footer && (
          <div className="px-6 py-4 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex items-center justify-end gap-2 shrink-0">
            {footer}
          </div>
        )}
      </div>
    </div>
  );
}

/** Standard confirmation modal for destructive resource operations (delete/release). */
export function ConfirmActionModal({
  open,
  title,
  description,
  confirmLabel,
  confirmTone = 'danger',
  isPending = false,
  errorMessage,
  onClose,
  onConfirm,
}: {
  open: boolean;
  title: string;
  description: string;
  confirmLabel: string;
  confirmTone?: ButtonTone;
  isPending?: boolean;
  errorMessage?: string | null;
  onClose: () => void;
  onConfirm: () => void;
}) {
  const cancelButtonRef = useRef<HTMLButtonElement>(null);

  return (
    <ModalDialog
      open={open}
      title={title}
      isPending={isPending}
      onClose={onClose}
      maxWidthClass="max-w-[420px]"
      initialFocusRef={cancelButtonRef}
      footer={
        <>
          <Button
            ref={cancelButtonRef}
            tone="secondary"
            size="md"
            disabled={isPending}
            onClick={onClose}
          >
            取消
          </Button>
          <Button tone={confirmTone} size="md" loading={isPending} onClick={onConfirm}>
            {confirmLabel}
          </Button>
        </>
      }
    >
      <p className="text-[13px] text-[var(--color-ink-secondary)] leading-relaxed m-0">
        {description}
      </p>
      {errorMessage && (
        <div
          role="alert"
          className="rounded-[6px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-3 py-2 text-[12px] text-[var(--color-status-danger)]"
        >
          {errorMessage}
        </div>
      )}
    </ModalDialog>
  );
}

/** Compact one-click copy icon button for resource external IDs and IP addresses. */
export function CopyIdButton({ value, label }: { value: string; label: string }) {
  const [copyState, setCopyState] = useState<'idle' | 'copied' | 'failed'>('idle');
  const timerRef = useRef<number | null>(null);
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current);
        timerRef.current = null;
      }
    };
  }, []);

  if (!value) return null;

  const scheduleReset = () => {
    if (timerRef.current !== null) {
      window.clearTimeout(timerRef.current);
    }
    timerRef.current = window.setTimeout(() => {
      if (mountedRef.current) {
        setCopyState('idle');
      }
      timerRef.current = null;
    }, 1500);
  };

  const handleCopy = async () => {
    if (!navigator.clipboard?.writeText) {
      setCopyState('failed');
      scheduleReset();
      return;
    }
    try {
      await navigator.clipboard.writeText(value);
      if (!mountedRef.current) return;
      setCopyState('copied');
    } catch {
      if (!mountedRef.current) return;
      setCopyState('failed');
    }
    scheduleReset();
  };

  const statusText =
    copyState === 'copied'
      ? `已复制${label}`
      : copyState === 'failed'
        ? `复制${label}失败`
        : '';

  return (
    <span className="inline-flex items-center shrink-0">
      <button
        type="button"
        onClick={() => void handleCopy()}
        aria-label={`复制${label}`}
        title={statusText || `复制${label}`}
        data-copy-state={copyState}
        className="inline-flex items-center justify-center min-w-6 min-h-6 rounded-[4px] text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-subtle)] hover:text-[var(--color-ink)] transition-colors duration-150 ease-[var(--ease-out)] cursor-pointer shrink-0"
      >
        {copyState === 'copied' ? (
          <Check
            size={14}
            strokeWidth={1.5}
            aria-hidden="true"
            className="text-[var(--color-status-running)]"
          />
        ) : copyState === 'failed' ? (
          <AlertCircle
            size={14}
            strokeWidth={1.5}
            aria-hidden="true"
            className="text-[var(--color-status-danger)]"
          />
        ) : (
          <Copy size={14} strokeWidth={1.5} aria-hidden="true" />
        )}
      </button>
      <span role="status" aria-live="polite" className="sr-only">
        {statusText}
      </span>
    </span>
  );
}
