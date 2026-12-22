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

import type { ReactNode } from 'react';
import { handleTabListKeyDown } from '../../lib/keyboard';

export interface SegmentedOption<T extends string> {
  value: T;
  label: string;
  count?: number;
  dotColor?: string;
  disabled?: boolean;
  id?: string;
  ariaControls?: string;
  badge?: ReactNode;
}

export interface SegmentedControlProps<T extends string> {
  value: T;
  onChange: (next: T) => void;
  options: ReadonlyArray<SegmentedOption<T>>;
  ariaLabel: string;
  disabled?: boolean;
  /** Defaults to ARIA tablist; use 'group' for non-tab filter/range toggle groups using aria-pressed. */
  mode?: 'tablist' | 'group';
  className?: string;
  itemClassName?: string;
}

/**
 * Unified 32px Vercel Geist monochrome segmented tab control (`h-8` bordered rail / `h-6` elevated active pill)
 * with roving tabindex and arrow-key navigation across Cloudex.
 */
export function SegmentedControl<T extends string>({
  value,
  onChange,
  options,
  ariaLabel,
  disabled = false,
  mode = 'tablist',
  className = '',
  itemClassName = '',
}: SegmentedControlProps<T>) {
  const enabledValues = options.filter((o) => !o.disabled).map((o) => o.value);
  const isTablist = mode === 'tablist';

  return (
    <div
      role={isTablist ? 'tablist' : 'group'}
      aria-label={ariaLabel}
      className={[
        'h-8 inline-flex flex-nowrap overflow-x-auto overflow-y-hidden max-w-full items-center gap-0.5 rounded-[8px] border border-[var(--color-border)] bg-[var(--color-ground)] p-1 py-[3px]',
        className,
      ]
        .filter(Boolean)
        .join(' ')}
    >
      {options.map((opt) => {
        const active = value === opt.value;
        const itemDisabled = disabled || Boolean(opt.disabled);
        return (
          <button
            key={opt.value || '__empty__'}
            id={opt.id}
            type="button"
            role={isTablist ? 'tab' : undefined}
            aria-selected={isTablist ? active : undefined}
            aria-pressed={!isTablist ? active : undefined}
            aria-controls={isTablist ? opt.ariaControls : undefined}
            tabIndex={isTablist ? (active ? 0 : -1) : undefined}
            disabled={itemDisabled}
            onClick={() => {
              if (!itemDisabled) onChange(opt.value);
            }}
            onKeyDown={(e) => {
              if (isTablist && !itemDisabled && enabledValues.length > 0) {
                handleTabListKeyDown(e, enabledValues, value, onChange);
              }
            }}
            className={[
              'inline-flex items-center gap-1.5 h-6 px-2.5 rounded-[6px] text-[12px] font-medium whitespace-nowrap shrink-0 border transition-colors duration-150 ease-[var(--ease-out)] cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed',
              active
                ? 'bg-[var(--color-surface)] text-[var(--color-ink)] border-[var(--color-border)] forced-colors:border-[Highlight] shadow-[var(--shadow-xs)]'
                : 'border-transparent text-[var(--color-ink-secondary)] hover:text-[var(--color-ink)]',
              itemClassName,
            ]
              .filter(Boolean)
              .join(' ')}
          >
            {opt.dotColor && (
              <span
                aria-hidden="true"
                className="h-1.5 w-1.5 rounded-full shrink-0"
                style={{ backgroundColor: opt.dotColor }}
              />
            )}
            <span>{opt.label}</span>
            {opt.count !== undefined && (
              <span
                className={[
                  'font-mono text-[12px] tabular-nums leading-none',
                  active ? 'text-[var(--color-ink-secondary)]' : 'text-[var(--color-ink-muted)]',
                ].join(' ')}
              >
                {opt.count}
              </span>
            )}
            {opt.badge}
          </button>
        );
      })}
    </div>
  );
}
