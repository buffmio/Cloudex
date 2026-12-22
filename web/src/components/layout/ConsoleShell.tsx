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

import {
  Cloud,
  FileText,
  Globe,
  HardDrive,
  KeyRound,
  Layers,
  LayoutDashboard,
  Plus,
  Search,
  Server,
  Shield,
  Terminal,
  Users,
  type LucideIcon,
} from 'lucide-react';
import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from 'react';
import { Outlet, useLocation, useNavigate } from 'react-router-dom';
import { useOptionalAuth, type UserRole } from '../../lib/auth';
import { isImeComposing, useDialogFocus } from '../../lib/keyboard';
import { NavItem } from './NavItem';
import { OperationCenterProvider } from './OperationTrackerBar';
import { Sidebar } from './Sidebar';

export interface ConsoleShellProps {
  user?: string;
  role?: UserRole;
  activeTerminals?: number;
  onLogout?: () => void;
  children?: ReactNode;
}

interface NavEntry {
  to: string;
  label: string;
  icon: LucideIcon;
  group: 'core' | 'resources' | 'ops' | 'admin';
  adminOnly?: boolean;
  keywords: string[];
}

interface QuickActionEntry {
  to: string;
  label: string;
  groupLabel: string;
  icon: LucideIcon;
  keywords: string[];
}

const NAV_ITEMS: NavEntry[] = [
  {
    to: '/',
    label: '总览',
    icon: LayoutDashboard,
    group: 'core',
    keywords: ['dashboard', 'overview', 'zonglan'],
  },
  {
    to: '/instances',
    label: '云主机',
    icon: Server,
    group: 'core',
    keywords: ['vm', 'instances', 'compute', 'ec2'],
  },
  {
    to: '/disks',
    label: '云盘',
    icon: HardDrive,
    group: 'resources',
    keywords: ['disks', 'volumes', 'storage', 'ebs'],
  },
  {
    to: '/security-groups',
    label: '安全组',
    icon: Shield,
    group: 'resources',
    keywords: ['security', 'firewall', 'sg', 'rules'],
  },
  {
    to: '/network',
    label: '网络与 IP',
    icon: Globe,
    group: 'resources',
    keywords: ['network', 'vpc', 'subnet', 'eip', 'ip'],
  },
  {
    to: '/snapshots',
    label: '快照与镜像',
    icon: Layers,
    group: 'resources',
    keywords: ['snapshots', 'images', 'ami', 'backup'],
  },
  {
    to: '/ssh',
    label: '终端',
    icon: Terminal,
    group: 'ops',
    keywords: ['ssh', 'terminal', 'shell', 'console'],
  },
  {
    to: '/vault',
    label: '密钥与跳板机',
    icon: KeyRound,
    group: 'ops',
    adminOnly: true,
    keywords: ['vault', 'ssh-credentials', 'bastions', 'key'],
  },
  {
    to: '/accounts',
    label: '云账号',
    icon: Cloud,
    group: 'admin',
    adminOnly: true,
    keywords: ['accounts', 'cloud', 'sync', 'subscription', 'azure', 'aws', 'gcp'],
  },
  {
    to: '/members',
    label: '成员与权限',
    icon: Users,
    group: 'admin',
    adminOnly: true,
    keywords: ['users', 'members', 'rbac', 'grants'],
  },
  {
    to: '/audit-logs',
    label: '审计日志',
    icon: FileText,
    group: 'admin',
    adminOnly: true,
    keywords: ['audit', 'logs', 'history'],
  },
];

function isPathActive(pathname: string, target: string): boolean {
  if (target === '/') {
    return pathname === '/';
  }
  return pathname === target || pathname.startsWith(`${target}/`);
}

function groupDisplayLabel(group: NavEntry['group']): string {
  switch (group) {
    case 'core':
      return '控制台';
    case 'resources':
      return '云资源';
    case 'ops':
      return '运维连接';
    case 'admin':
      return '系统管理';
  }
}

/**
 * Shared authenticated Cloudex console frame with RBAC-filtered sidebar navigation
 * and a Cmd+K / Ctrl+K quick-navigation command palette.
 */
export function ConsoleShell({
  user: userProp,
  role: roleProp,
  activeTerminals = 0,
  onLogout: onLogoutProp,
  children,
}: ConsoleShellProps) {
  const auth = useOptionalAuth();
  const location = useLocation();
  const navigate = useNavigate();

  const effectiveRole: UserRole = roleProp ?? auth?.user?.role ?? 'viewer';
  const effectiveUser =
    userProp || auth?.user?.display_name || auth?.user?.username || '未登录';

  const handleLogout =
    onLogoutProp ??
    (auth
      ? () => {
          void auth.logout().then(() => navigate('/login', { replace: true }));
        }
      : undefined);

  const [sidebarCollapsed, setSidebarCollapsed] = useState<boolean>(() => {
    try {
      return window.localStorage.getItem('cloudex:sidebar-collapsed') === '1';
    } catch {
      return false;
    }
  });

  const toggleSidebar = () => {
    setSidebarCollapsed((prev) => {
      const next = !prev;
      try {
        window.localStorage.setItem('cloudex:sidebar-collapsed', next ? '1' : '0');
      } catch {
        // ignore storage restrictions
      }
      return next;
    });
  };

  const [paletteOpen, setPaletteOpen] = useState(false);
  const [query, setQuery] = useState('');
  const [selectedIndex, setSelectedIndex] = useState(0);
  const searchInputRef = useRef<HTMLInputElement>(null);
  const paletteRef = useRef<HTMLDivElement>(null);
  const paletteListboxId = useId();

  useDialogFocus(paletteOpen, paletteRef, {
    initialFocusRef: searchInputRef,
    onEscape: () => setPaletteOpen(false),
  });

  const visibleNavItems = useMemo(
    () => NAV_ITEMS.filter((item) => !item.adminOnly || effectiveRole === 'admin'),
    [effectiveRole],
  );

  const coreItems = useMemo(
    () => visibleNavItems.filter((item) => item.group === 'core'),
    [visibleNavItems],
  );
  const resourceItems = useMemo(
    () => visibleNavItems.filter((item) => item.group === 'resources'),
    [visibleNavItems],
  );
  const opsItems = useMemo(
    () => visibleNavItems.filter((item) => item.group === 'ops'),
    [visibleNavItems],
  );
  const adminItems = useMemo(
    () => visibleNavItems.filter((item) => item.group === 'admin'),
    [visibleNavItems],
  );

  const paletteEntries = useMemo<QuickActionEntry[]>(() => {
    const base: QuickActionEntry[] = visibleNavItems.map((item) => ({
      to: item.to,
      label: item.label,
      groupLabel: groupDisplayLabel(item.group),
      icon: item.icon,
      keywords: item.keywords,
    }));

    if (effectiveRole === 'admin' || effectiveRole === 'operator') {
      base.push({
        to: '/instances/create',
        label: '新建云主机',
        groupLabel: '快捷操作',
        icon: Plus,
        keywords: ['create', 'vm', 'wizard', 'new'],
      });
    }

    const q = query.trim().toLowerCase();
    if (!q) {
      return base;
    }

    return base.filter(
      (entry) =>
        entry.label.toLowerCase().includes(q) ||
        entry.to.toLowerCase().includes(q) ||
        entry.keywords.some((kw) => kw.includes(q)),
    );
  }, [visibleNavItems, effectiveRole, query]);

  useEffect(() => {
    const handleKeyDown = (event: KeyboardEvent) => {
      if (isImeComposing(event)) {
        return;
      }
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'k') {
        event.preventDefault();
        setPaletteOpen((prev) => {
          const next = !prev;
          if (next) {
            setQuery('');
            setSelectedIndex(0);
          }
          return next;
        });
      }
    };

    window.addEventListener('keydown', handleKeyDown);
    return () => window.removeEventListener('keydown', handleKeyDown);
  }, []);

  const openPalette = () => {
    setQuery('');
    setSelectedIndex(0);
    setPaletteOpen(true);
  };

  const navigateTo = (to: string) => {
    setPaletteOpen(false);
    setQuery('');
    navigate(to);
  };

  const clampedIndex =
    paletteEntries.length === 0 ? 0 : Math.min(selectedIndex, paletteEntries.length - 1);
  const activePaletteOptionId =
    paletteEntries.length > 0 ? `${paletteListboxId}-option-${clampedIndex}` : undefined;

  const navContent = (
    <>
      <div className="flex flex-col gap-0.5">
        {coreItems.map((item) => (
          <NavItem
            key={item.to}
            to={item.to}
            icon={item.icon}
            label={item.label}
            active={isPathActive(location.pathname, item.to)}
            count={item.to === '/ssh' && activeTerminals > 0 ? activeTerminals : undefined}
            collapsed={sidebarCollapsed}
          />
        ))}
      </div>

      <div className="flex flex-col gap-0.5">
        {sidebarCollapsed ? (
          <div aria-hidden="true" className="h-px bg-[var(--color-border)] mx-2 mb-1.5" />
        ) : (
          <div className="text-[12px] font-medium text-[var(--color-ink-muted)] px-3 pb-2">
            云资源
          </div>
        )}
        {resourceItems.map((item) => (
          <NavItem
            key={item.to}
            to={item.to}
            icon={item.icon}
            label={item.label}
            active={isPathActive(location.pathname, item.to)}
            collapsed={sidebarCollapsed}
          />
        ))}
      </div>

      {opsItems.length > 0 && (
        <div className="flex flex-col gap-0.5">
          {sidebarCollapsed ? (
            <div aria-hidden="true" className="h-px bg-[var(--color-border)] mx-2 mb-1.5" />
          ) : (
            <div className="text-[12px] font-medium text-[var(--color-ink-muted)] px-3 pb-2">
              运维连接
            </div>
          )}
          {opsItems.map((item) => (
            <NavItem
              key={item.to}
              to={item.to}
              icon={item.icon}
              label={item.label}
              active={isPathActive(location.pathname, item.to)}
              count={item.to === '/ssh' && activeTerminals > 0 ? activeTerminals : undefined}
              collapsed={sidebarCollapsed}
            />
          ))}
        </div>
      )}

      {adminItems.length > 0 && (
        <div className="flex flex-col gap-0.5">
          {sidebarCollapsed ? (
            <div aria-hidden="true" className="h-px bg-[var(--color-border)] mx-2 mb-1.5" />
          ) : (
            <div className="text-[12px] font-medium text-[var(--color-ink-muted)] px-3 pb-2">
              系统管理
            </div>
          )}
          {adminItems.map((item) => (
            <NavItem
              key={item.to}
              to={item.to}
              icon={item.icon}
              label={item.label}
              active={isPathActive(location.pathname, item.to)}
              collapsed={sidebarCollapsed}
            />
          ))}
        </div>
      )}
    </>
  );

  const hasAuthSession = Boolean(auth?.user && !auth.isLoading);

  return (
    <OperationCenterProvider enabled={hasAuthSession}>
      <div className="flex h-screen-dvh w-full overflow-hidden bg-[var(--color-ground)] text-[var(--color-ink)]">
        <a
          href="#main-content"
          className="sr-only focus:not-sr-only focus:fixed focus:top-2 focus:left-2 focus:z-[100] focus:rounded-[6px] focus:bg-[var(--color-ink)] focus:px-3 focus:py-1.5 focus:text-[12px] focus:font-medium focus:text-[var(--color-surface)] focus:shadow-[var(--shadow-md)] focus:no-underline"
        >
          跳至主内容
        </a>

        <Sidebar
          user={effectiveUser}
          role={effectiveRole}
          nav={navContent}
          collapsed={sidebarCollapsed}
          onToggleCollapse={toggleSidebar}
          onOpenSearch={openPalette}
          onLogout={handleLogout}
        />

        <main
          id="main-content"
          tabIndex={-1}
          className="flex-1 min-w-0 min-h-0 flex flex-col overflow-hidden bg-[var(--color-ground)]"
        >
          {children ?? <Outlet />}
        </main>

      {paletteOpen && (
        <div
          className="fixed inset-0 z-50 flex items-start justify-center pt-[14vh] px-4 bg-[var(--color-ink)]/35 overflow-hidden overscroll-contain"
          onMouseDown={(event) => {
            if (event.target === event.currentTarget) {
              setPaletteOpen(false);
            }
          }}
        >
          <div
            ref={paletteRef}
            tabIndex={-1}
            role="dialog"
            aria-modal="true"
            aria-label="快捷导航"
            className="cloudex-overlay-enter w-full max-w-[480px] rounded-[16px] bg-[var(--color-surface)] border border-[var(--color-border)] shadow-[var(--shadow-lg)] overflow-hidden"
          >
            <div className="flex items-center gap-2 px-4 h-12 border-b border-[var(--color-border)] focus-within:border-[var(--color-ink)]/30 transition-colors duration-150 ease-[var(--ease-out)]">
              <Search
                size={16}
                strokeWidth={1.5}
                className="text-[var(--color-ink-muted)] shrink-0"
                aria-hidden="true"
              />
              <input
                ref={searchInputRef}
                type="text"
                role="combobox"
                aria-label="搜索页面或操作"
                aria-expanded={true}
                aria-autocomplete="list"
                aria-controls={paletteListboxId}
                aria-activedescendant={activePaletteOptionId}
                value={query}
                onChange={(event) => {
                  setQuery(event.target.value);
                  setSelectedIndex(0);
                }}
                onKeyDown={(event) => {
                  if (isImeComposing(event)) {
                    return;
                  }
                  if (event.key === 'ArrowDown') {
                    event.preventDefault();
                    setSelectedIndex((idx) =>
                      paletteEntries.length === 0 ? 0 : (idx + 1) % paletteEntries.length,
                    );
                  } else if (event.key === 'ArrowUp') {
                    event.preventDefault();
                    setSelectedIndex((idx) =>
                      paletteEntries.length === 0
                        ? 0
                        : (idx - 1 + paletteEntries.length) % paletteEntries.length,
                    );
                  } else if (event.key === 'Enter' && paletteEntries[clampedIndex]) {
                    event.preventDefault();
                    navigateTo(paletteEntries[clampedIndex].to);
                  } else if (event.key === 'Escape') {
                    event.preventDefault();
                    setPaletteOpen(false);
                  }
                }}
                placeholder="搜索页面或操作"
                className="flex-1 bg-transparent border-0 text-[13px] text-[var(--color-ink)] placeholder:text-[var(--color-ink-muted)] focus-visible:outline-none"
              />
              <kbd className="font-mono text-[11px] px-1.5 py-0.5 rounded-[4px] bg-[var(--color-surface-subtle)] border border-[var(--color-border)] text-[var(--color-ink-muted)]">
                ESC
              </kbd>
            </div>

            <div
              id={paletteListboxId}
              role="listbox"
              aria-label="导航结果"
              className="max-h-[360px] overflow-y-auto overscroll-contain px-2 py-2"
            >
              {paletteEntries.length === 0 ? (
                <div className="py-8 text-center text-[13px] text-[var(--color-ink-muted)]">
                  无匹配结果
                </div>
              ) : (
                paletteEntries.map((entry, idx) => {
                  const Icon = entry.icon;
                  const active = idx === clampedIndex;
                  return (
                    <button
                      key={entry.to}
                      id={`${paletteListboxId}-option-${idx}`}
                      type="button"
                      role="option"
                      tabIndex={-1}
                      aria-selected={active}
                      onMouseEnter={() => setSelectedIndex(idx)}
                      onClick={() => navigateTo(entry.to)}
                      className={[
                        'w-full flex items-center justify-between gap-3 px-3 h-9 rounded-[8px] text-left cursor-pointer transition-colors duration-150 ease-[var(--ease-out)]',
                        active
                          ? 'bg-[var(--color-surface-subtle)] text-[var(--color-ink)] font-medium'
                          : 'text-[var(--color-ink-secondary)] hover:bg-[var(--color-surface-hover)]',
                      ].join(' ')}
                    >
                      <span className="inline-flex items-center gap-2 min-w-0">
                        <Icon size={16} strokeWidth={1.5} aria-hidden="true" />
                        <span className="text-[13px] truncate">{entry.label}</span>
                      </span>
                      <span className="text-[12px] text-[var(--color-ink-muted)] font-mono shrink-0">
                        {entry.groupLabel}
                      </span>
                    </button>
                  );
                })
              )}
            </div>

            <div className="px-4 py-2 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex items-center justify-between gap-3 text-[11px] text-[var(--color-ink-muted)]">
              <span className="inline-flex items-center gap-1.5">
                <kbd className="font-mono text-[11px] px-1.5 py-0.5 rounded-[4px] bg-[var(--color-surface)] border border-[var(--color-border)] text-[var(--color-ink-secondary)] leading-none">
                  ↑↓
                </kbd>
                <span>导航</span>
                <span aria-hidden="true">·</span>
                <kbd className="font-mono text-[11px] px-1.5 py-0.5 rounded-[4px] bg-[var(--color-surface)] border border-[var(--color-border)] text-[var(--color-ink-secondary)] leading-none">
                  ↵
                </kbd>
                <span>打开</span>
                <span aria-hidden="true">·</span>
                <kbd className="font-mono text-[11px] px-1.5 py-0.5 rounded-[4px] bg-[var(--color-surface)] border border-[var(--color-border)] text-[var(--color-ink-secondary)] leading-none">
                  ESC
                </kbd>
                <span>关闭</span>
              </span>
              <span className="font-mono tabular-nums">{paletteEntries.length} 项</span>
            </div>
          </div>
        </div>
      )}
      </div>
    </OperationCenterProvider>
  );
}
