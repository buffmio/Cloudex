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

import { ArrowLeft } from 'lucide-react';
import type { ReactNode } from 'react';
import { Link } from 'react-router-dom';
import { OperationCenterTrigger, useOperationCenter } from './OperationTrackerBar';

export interface TopBarProps {
  title: string;
  subtitle?: string;
  actions?: ReactNode;
  backTo?: string;
  backLabel?: string;
}

export interface PageBodyProps {
  children: ReactNode;
  maxWidth?: 'default' | 'wide' | 'full';
  className?: string;
  innerClassName?: string;
}

const PAGE_BODY_MAX_WIDTH_CLASSES: Record<NonNullable<PageBodyProps['maxWidth']>, string> = {
  default: 'max-w-[1440px]',
  wide: 'max-w-[1600px]',
  full: 'max-w-none',
};

/**
 * Scrollable page body container below sticky TopBar and secondary tab bars,
 * preventing 15px scrollbar gutters from cutting off top borders and headers.
 */
export function PageBody({
  children,
  maxWidth = 'default',
  className = '',
  innerClassName = '',
}: PageBodyProps) {
  return (
    <div
      className={['flex-1 min-h-0 overflow-y-auto bg-[var(--color-ground)]', className]
        .filter(Boolean)
        .join(' ')}
    >
      <div
        className={[
          'w-full mx-auto px-6 2xl:px-8 py-6 flex flex-col gap-5',
          PAGE_BODY_MAX_WIDTH_CLASSES[maxWidth],
          innerClassName,
        ]
          .filter(Boolean)
          .join(' ')}
      >
        {children}
      </div>
    </div>
  );
}

/**
 * Single-line 56px sticky workspace header bar styled with Vercel Geist hairlines,
 * automatically hosting the global Progress & Notification drawer trigger when active.
 */
export function TopBar({ title, subtitle, actions, backTo, backLabel }: TopBarProps) {
  const { enabled: hasOperationCenter } = useOperationCenter();

  return (
    <header className="sticky top-0 z-20 h-14 px-6 2xl:px-8 bg-[var(--color-surface)] border-b border-[var(--color-border)] flex items-center justify-between gap-4 shrink-0">
      <div className="flex items-center gap-2 min-w-0 flex-1">
        {backTo && backLabel && (
          <>
            <Link
              to={backTo}
              className="inline-flex items-center gap-1.5 h-8 px-2.5 rounded-[8px] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-xs)] text-[var(--color-ink-secondary)] text-[12px] font-medium leading-none no-underline whitespace-nowrap shrink-0 hover:bg-[var(--color-surface-subtle)] hover:border-[var(--color-border-strong)] hover:text-[var(--color-ink)] transition-colors duration-150 ease-[var(--ease-out)]"
            >
              <ArrowLeft size={14} strokeWidth={1.5} aria-hidden="true" />
              <span>{backLabel}</span>
            </Link>
            <span
              aria-hidden="true"
              className="w-px h-4 bg-[var(--color-border)] shrink-0"
            />
          </>
        )}

        <div className="flex items-baseline gap-2 min-w-0 flex-1">
          <h1 className="text-[16px] font-semibold text-[var(--color-ink)] m-0 whitespace-nowrap truncate shrink-0 max-w-[60%]">
            {title}
          </h1>
          {subtitle && (
            <span
              title={subtitle}
              className="text-[12px] text-[var(--color-ink-muted)] whitespace-nowrap tabular-nums min-w-0 flex-1 truncate"
            >
              {subtitle}
            </span>
          )}
        </div>
      </div>

      {(actions || hasOperationCenter) && (
        <div className="flex items-center gap-2 shrink-0">
          {actions}
          {actions && hasOperationCenter && (
            <span aria-hidden="true" className="w-px h-4 bg-[var(--color-border)] shrink-0" />
          )}
          {hasOperationCenter && <OperationCenterTrigger />}
        </div>
      )}
    </header>
  );
}
