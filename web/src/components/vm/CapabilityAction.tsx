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

import { Loader2 } from 'lucide-react';
import type { ButtonSize, ButtonTone } from '../ui/Button';

export interface CapabilityActionProps {
  supported: boolean;
  label: string;
  reason?: string;
  disabledReason?: string;
  tone?: ButtonTone;
  size?: ButtonSize;
  disabled?: boolean;
  loading?: boolean;
  onClick?: () => void;
  className?: string;
}

const SIZE_CLASSES: Record<ButtonSize, string> = {
  xs: 'h-7 px-2.5 text-[12px] rounded-[6px]',
  sm: 'h-8 px-3 text-[12px] rounded-[8px]',
  md: 'h-9 px-3.5 text-[13px] rounded-[8px]',
};

const SUPPORTED_TONE_CLASSES: Record<ButtonTone, string> = {
  primary:
    'border-[var(--color-cta)] bg-[var(--color-cta)] text-[var(--color-accent-ink)] shadow-[var(--shadow-sm)] hover:bg-[var(--color-cta-hover)] hover:border-[var(--color-cta-hover)]',
  secondary:
    'border-[var(--color-border)] bg-[var(--color-surface)] text-[var(--color-ink)] shadow-[var(--shadow-xs)] hover:bg-[var(--color-surface-subtle)] hover:border-[var(--color-border-strong)]',
  ghost:
    'border-transparent bg-transparent text-[var(--color-ink-secondary)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-ink)]',
  danger:
    'border-[var(--color-status-danger-border)] bg-[var(--color-surface)] text-[var(--color-status-danger)] hover:bg-[var(--color-status-danger-bg)]',
};

/**
 * Provider-capability-gated VM action button matching Doop CapabilityAction (rev 4).
 * When `supported=false` or `disabled=true`, renders a compact natively disabled button
 * with the reason exposed via `title` and `aria-description`.
 */
export function CapabilityAction({
  supported,
  label,
  reason,
  disabledReason,
  tone = 'secondary',
  size = 'md',
  disabled = false,
  loading = false,
  onClick,
  className = '',
}: CapabilityActionProps) {
  const isDisabled = !supported || disabled || loading;
  const unsupportedReason = !supported ? reason : undefined;
  const tooltipTitle = unsupportedReason ?? (loading ? undefined : disabled ? disabledReason : undefined);

  return (
    <button
      type="button"
      disabled={isDisabled}
      aria-busy={loading || undefined}
      aria-description={tooltipTitle}
      data-supported={supported ? 'yes' : 'no'}
      data-size={size}
      title={tooltipTitle}
      onClick={isDisabled ? undefined : onClick}
      className={[
        'inline-flex items-center gap-1.5 border leading-none whitespace-nowrap transition-colors duration-150 ease-[var(--ease-out)]',
        SIZE_CLASSES[size],
        isDisabled
          ? 'bg-[var(--color-surface-subtle)] border-[var(--color-border)] text-[var(--color-ink-muted)] font-normal shadow-none cursor-not-allowed'
          : `font-medium cursor-pointer ${SUPPORTED_TONE_CLASSES[tone]}`,
        className,
      ]
        .filter(Boolean)
        .join(' ')}
    >
      {loading && <Loader2 size={14} strokeWidth={1.5} className="animate-spin shrink-0" aria-hidden="true" />}
      <span>{label}</span>
    </button>
  );
}
