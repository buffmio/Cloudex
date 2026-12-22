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

import { LogOut, PanelLeftClose, PanelLeftOpen, Search } from 'lucide-react';
import type { ReactNode } from 'react';
import type { UserRole } from '../../lib/auth';
import { CloudexBrandMark } from './CloudexBrandMark';

export interface SidebarProps {
  user: string;
  role: UserRole;
  nav: ReactNode;
  collapsed?: boolean;
  onToggleCollapse?: () => void;
  onOpenSearch?: () => void;
  onLogout?: () => void;
}

const ROLE_LABELS: Record<UserRole, string> = {
  admin: '管理员',
  operator: '运维人员',
  viewer: '只读访客',
};

/**
 * Collapsible white bordered console rail (240px expanded / 64px icon-only) styled with Vercel Geist hairlines.
 */
export function Sidebar({
  user,
  role,
  nav,
  collapsed = false,
  onToggleCollapse,
  onOpenSearch,
  onLogout,
}: SidebarProps) {
  const trimmedUser = user.trim();
  const initial = trimmedUser.length > 0 ? trimmedUser.charAt(0).toUpperCase() : 'U';
  const userSummary = `${trimmedUser || '未命名用户'} · ${ROLE_LABELS[role]}`;

  return (
    <aside
      aria-label="控制台侧边栏"
      data-collapsed={collapsed ? 'true' : 'false'}
      className={[
        'h-full shrink-0 bg-[var(--color-surface)] border-r border-[var(--color-border)] flex flex-col justify-between overflow-hidden',
        collapsed ? 'w-16' : 'w-[240px]',
      ].join(' ')}
    >
      <div className="flex flex-col flex-1 min-h-0">
        <div
          className={[
            'h-14 border-b border-[var(--color-border)] flex items-center shrink-0',
            collapsed ? 'justify-center px-2' : 'justify-between px-4',
          ].join(' ')}
        >
          {collapsed && onToggleCollapse ? (
            <button
              type="button"
              onClick={onToggleCollapse}
              title="展开侧边栏"
              aria-label="展开侧边栏"
              className="w-9 h-9 rounded-[8px] inline-flex items-center justify-center hover:bg-[var(--color-surface-subtle)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)]"
            >
              <CloudexBrandMark size="sm" />
            </button>
          ) : (
            <div className="inline-flex items-center gap-2 min-w-0">
              <CloudexBrandMark size="sm" />
              <span className="text-[15px] font-semibold text-[var(--color-ink)] truncate">
                Cloudex
              </span>
            </div>
          )}

          {!collapsed && onToggleCollapse && (
            <button
              type="button"
              onClick={onToggleCollapse}
              title="收起侧边栏"
              aria-label="收起侧边栏"
              className="w-7 h-7 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-subtle)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] shrink-0"
            >
              <PanelLeftClose size={16} strokeWidth={1.5} aria-hidden="true" />
            </button>
          )}
        </div>

        <div className="p-3 flex flex-col gap-3 flex-1 min-h-0 overflow-y-auto overflow-x-hidden overscroll-contain">
          {collapsed && onToggleCollapse && (
            <button
              type="button"
              onClick={onToggleCollapse}
              title="展开侧边栏"
              aria-label="展开侧边栏"
              className="w-9 h-9 mx-auto rounded-[8px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-subtle)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] shrink-0"
            >
              <PanelLeftOpen size={16} strokeWidth={1.5} aria-hidden="true" />
            </button>
          )}

          <button
            type="button"
            onClick={onOpenSearch}
            title={collapsed ? '搜索 (⌘K)' : undefined}
            aria-label={collapsed ? '搜索 (⌘K)' : undefined}
            className={[
              'h-9 rounded-[8px] bg-[var(--color-surface)] border border-[var(--color-border)] shadow-[var(--shadow-xs)] flex items-center text-[13px] text-[var(--color-ink-muted)] hover:bg-[var(--color-ground)] hover:border-[var(--color-border-strong)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] shrink-0',
              collapsed ? 'w-9 mx-auto justify-center px-0' : 'justify-between px-3',
            ].join(' ')}
          >
            <span className="inline-flex items-center gap-2">
              <Search size={16} strokeWidth={1.5} aria-hidden="true" className="shrink-0" />
              {!collapsed && <span>搜索</span>}
            </span>
            {!collapsed && (
              <kbd className="font-mono text-[11px] leading-none px-1.5 py-0.5 rounded-[4px] bg-[var(--color-ground)] border border-[var(--color-border)] text-[var(--color-ink-muted)]">
                ⌘K
              </kbd>
            )}
          </button>

          <nav
            aria-label="主导航"
            className={[
              'flex flex-col flex-1',
              collapsed ? 'gap-3 pt-1' : 'gap-6 pt-1',
            ].join(' ')}
          >
            {nav}
          </nav>
        </div>
      </div>

      <div
        className={[
          'border-t border-[var(--color-border)] p-3 flex items-center gap-2 shrink-0 bg-[var(--color-surface)]',
          collapsed ? 'flex-col justify-center' : 'justify-between',
        ].join(' ')}
      >
        <div
          title={collapsed ? userSummary : undefined}
          className={collapsed ? 'flex items-center justify-center' : 'flex items-center gap-2.5 min-w-0'}
        >
          <span
            aria-hidden="true"
            className="w-8 h-8 rounded-full bg-[var(--color-ground)] border border-[var(--color-border)] inline-flex items-center justify-center text-[12px] font-semibold text-[var(--color-ink)] shrink-0"
          >
            {initial}
          </span>
          {!collapsed && (
            <div className="min-w-0">
              <div className="text-[13px] font-medium text-[var(--color-ink)] leading-4 truncate">
                {trimmedUser || '未命名用户'}
              </div>
              <div
                data-role={role}
                className="text-[12px] text-[var(--color-ink-muted)] leading-4"
              >
                {ROLE_LABELS[role]}
              </div>
            </div>
          )}
        </div>

        {onLogout && (
          <button
            type="button"
            onClick={onLogout}
            title="退出登录"
            aria-label="退出登录"
            className="w-8 h-8 rounded-[8px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-subtle)] hover:text-[var(--color-ink)] shrink-0 cursor-pointer transition-colors duration-150 ease-[var(--ease-out)]"
          >
            <LogOut size={16} strokeWidth={1.5} aria-hidden="true" />
          </button>
        )}
      </div>
    </aside>
  );
}
