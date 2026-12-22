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

import type { LucideIcon } from 'lucide-react';
import { Link } from 'react-router-dom';

export interface NavItemProps {
  active?: boolean;
  icon: LucideIcon;
  label: string;
  count?: string | number;
  to: string;
  collapsed?: boolean;
}

/**
 * Sidebar navigation item with Vercel Geist neutral active highlight and subtle hover.
 */
export function NavItem({
  active = false,
  icon: Icon,
  label,
  count,
  to,
  collapsed = false,
}: NavItemProps) {
  const showCount = count !== undefined && count !== '';
  const accessibleLabel = showCount ? `${label} (${count})` : label;

  return (
    <Link
      to={to}
      data-active={active ? 'true' : 'false'}
      aria-current={active ? 'page' : undefined}
      aria-label={collapsed ? accessibleLabel : undefined}
      title={collapsed ? accessibleLabel : undefined}
      className={[
        'relative flex items-center h-9 rounded-[8px] text-[13px] no-underline transition-colors duration-150 ease-[var(--ease-out)]',
        collapsed ? 'justify-center px-0 w-9 mx-auto' : 'justify-between gap-2 px-3',
        active
          ? 'bg-[var(--color-surface-selected)] text-[var(--color-ink)] font-medium'
          : 'text-[var(--color-ink-secondary)] font-normal hover:bg-[var(--color-surface-subtle)] hover:text-[var(--color-ink)]',
      ].join(' ')}
    >
      <span className={collapsed ? 'inline-flex items-center justify-center' : 'inline-flex items-center gap-2 min-w-0'}>
        <Icon
          size={16}
          strokeWidth={1.5}
          aria-hidden="true"
          className={`shrink-0 ${active ? 'opacity-100 text-[var(--color-ink)]' : 'text-[var(--color-ink-muted)]'}`}
        />
        {!collapsed && <span className="truncate">{label}</span>}
      </span>
      {!collapsed && showCount && (
        <span
          className={[
            'font-mono text-[12px] font-medium tabular-nums leading-4 shrink-0',
            active ? 'text-[var(--color-ink)]' : 'text-[var(--color-ink-muted)]',
          ].join(' ')}
        >
          {count}
        </span>
      )}
      {collapsed && showCount && (
        <span
          aria-hidden="true"
          className="absolute top-1.5 right-1.5 w-1.5 h-1.5 rounded-full bg-[var(--color-ink)]"
        />
      )}
    </Link>
  );
}
