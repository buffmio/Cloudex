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
import { forwardRef, type ButtonHTMLAttributes, type ReactNode } from 'react';

export type ButtonTone = 'primary' | 'secondary' | 'ghost' | 'danger';
export type ButtonSize = 'xs' | 'sm' | 'md';

export interface ButtonProps extends Omit<ButtonHTMLAttributes<HTMLButtonElement>, 'children'> {
  tone?: ButtonTone;
  size?: ButtonSize;
  disabled?: boolean;
  loading?: boolean;
  children?: ReactNode;
  label?: string;
}

const SIZE_CLASSES: Record<ButtonSize, string> = {
  xs: 'h-7 px-2.5 text-[12px] rounded-[6px]',
  sm: 'h-8 px-3 text-[12px] rounded-[8px]',
  md: 'h-9 px-3.5 text-[13px] rounded-[8px]',
};

const TONE_CLASSES: Record<ButtonTone, string> = {
  primary:
    'bg-[var(--color-cta)] text-[var(--color-accent-ink)] border-[var(--color-cta)] shadow-[var(--shadow-sm)] hover:bg-[var(--color-cta-hover)] hover:border-[var(--color-cta-hover)]',
  secondary:
    'bg-[var(--color-surface)] text-[var(--color-ink)] border-[var(--color-border)] shadow-[var(--shadow-xs)] hover:bg-[var(--color-surface-subtle)] hover:border-[var(--color-border-strong)]',
  ghost:
    'bg-transparent text-[var(--color-ink-secondary)] border-transparent hover:bg-[var(--color-surface-subtle)] hover:text-[var(--color-ink)]',
  danger:
    'bg-[var(--color-surface)] text-[var(--color-status-danger)] border-[var(--color-status-danger-border)] shadow-[var(--shadow-xs)] hover:bg-[var(--color-status-danger-bg)] hover:border-[var(--color-status-danger-dot)]',
};

const DISABLED_CLASSES: Record<ButtonTone, string> = {
  primary:
    'disabled:bg-[var(--color-surface-subtle)] disabled:text-[var(--color-ink-muted)] disabled:border-[var(--color-border)] disabled:shadow-none disabled:opacity-65 disabled:cursor-not-allowed',
  secondary:
    'disabled:bg-[var(--color-surface-subtle)] disabled:text-[var(--color-ink-muted)] disabled:border-[var(--color-border)] disabled:shadow-none disabled:opacity-65 disabled:cursor-not-allowed',
  ghost:
    'disabled:bg-transparent disabled:border-transparent disabled:text-[var(--color-ink-muted)] disabled:opacity-45 disabled:cursor-not-allowed',
  danger:
    'disabled:bg-[var(--color-surface-subtle)] disabled:text-[var(--color-ink-muted)] disabled:border-[var(--color-border)] disabled:shadow-none disabled:opacity-65 disabled:cursor-not-allowed',
};

/**
 * Monochrome Geist action button backed by Cloudex design tokens.
 */
export const Button = forwardRef<HTMLButtonElement, ButtonProps>(function Button(
  {
    tone = 'primary',
    size = 'md',
    disabled = false,
    loading = false,
    type = 'button',
    onClick,
    children,
    label,
    className = '',
    ...rest
  },
  ref,
) {
  const isDisabled = Boolean(disabled || loading);

  return (
    <button
      ref={ref}
      {...rest}
      type={type}
      disabled={isDisabled}
      aria-busy={loading || rest['aria-busy'] || undefined}
      data-tone={tone}
      data-size={size}
      data-disabled={isDisabled ? 'true' : 'false'}
      onClick={isDisabled ? undefined : onClick}
      className={[
        'inline-flex items-center justify-center gap-1.5 border font-medium leading-none whitespace-nowrap cursor-pointer transition-[background-color,border-color,color,transform] duration-150 ease-[var(--ease-out)] active:scale-[0.98] motion-reduce:active:scale-100 disabled:active:scale-100',
        SIZE_CLASSES[size],
        TONE_CLASSES[tone],
        DISABLED_CLASSES[tone],
        tone === 'ghost' && (size === 'xs' || size === 'sm') ? 'px-2' : '',
        className,
      ]
        .filter(Boolean)
        .join(' ')}
    >
      {loading && <Loader2 size={14} strokeWidth={1.5} className="animate-spin shrink-0" aria-hidden="true" />}
      {children ?? label}
    </button>
  );
});
