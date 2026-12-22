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

import { useQuery } from '@tanstack/react-query';
import { FitAddon } from '@xterm/addon-fit';
import { Terminal as XTerm } from '@xterm/xterm';
import '@xterm/xterm/css/xterm.css';
import {
  AlertTriangle,
  Loader2,
  Maximize2,
  Minimize2,
  Plus,
  RefreshCw,
  Search,
  Server,
  ShieldAlert,
  X,
} from 'lucide-react';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Link, useSearchParams } from 'react-router-dom';
import { PageBody, TopBar } from '../components/layout/TopBar';
import {
  SshConnectModal,
  type BastionOption,
  type SshAccountProxyInfo,
  type SshConnectConfig,
  type SshTargetVm,
} from '../components/ssh/SshConnectModal';
import {
  TofuAlertDialog,
  normalizeHostKeyChallenge,
  type TofuChallengeData,
} from '../components/ssh/TofuAlertDialog';
import { Button } from '../components/ui/Button';
import { EmptyState } from '../components/ui/EmptyState';
import { Input } from '../components/ui/Input';
import { apiFetch } from '../lib/api';
import { useAuth } from '../lib/auth';
import { formatResourceId } from '../lib/format';

type SessionStatus = 'connecting' | 'connected' | 'challenge' | 'disconnected' | 'error';

interface SshSessionTab {
  tabId: string;
  config: SshConnectConfig;
  status: SessionStatus;
  statusMessage: string;
  challenge: TofuChallengeData | null;
  viaProxy: boolean;
  viaBastion: boolean;
  cols: number;
  rows: number;
  reconnectSeq: number;
}

interface PaneActions {
  clear: () => void;
  disconnect: () => void;
  focus: () => void;
}

interface TerminalPaneProps {
  tab: SshSessionTab;
  active: boolean;
  fontSize: number;
  onStatusChange: (
    tabId: string,
    patch: Partial<
      Pick<SshSessionTab, 'status' | 'statusMessage' | 'challenge' | 'viaProxy' | 'viaBastion'>
    >,
  ) => void;
  onChallenge: (tabId: string, challenge: TofuChallengeData) => void;
  onDimensionsChange: (tabId: string, cols: number, rows: number) => void;
  onRegisterActions: (tabId: string, actions: PaneActions | null) => void;
}

function buildWSUrl(vmId: string): string {
  const encodedVmId = encodeURIComponent(vmId);
  if (typeof window === 'undefined') {
    return `/api/v1/vms/${encodedVmId}/ssh/ws`;
  }
  const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
  return `${proto}//${window.location.host}/api/v1/vms/${encodedVmId}/ssh/ws`;
}

function readTerminalCssVar(name: string, fallback: string): string {
  if (typeof window === 'undefined' || typeof document === 'undefined') {
    return fallback;
  }
  const value = window.getComputedStyle(document.documentElement).getPropertyValue(name).trim();
  return value || fallback;
}

function buildStrictConnectPayload(config: SshConnectConfig, cols: number, rows: number) {
  const payload: Record<string, unknown> = {
    target_ip: config.targetIp,
    port: config.port,
    use_account_proxy: config.useAccountProxy,
    cols,
    rows,
  };
  if (config.bastionId) {
    payload.bastion_id = config.bastionId;
  }
  if (config.credentialId) {
    payload.credential_id = config.credentialId;
  } else {
    payload.temp_username = config.tempUsername;
    if (config.tempPassword) {
      payload.temp_password = config.tempPassword;
    }
    if (config.tempPrivateKey) {
      payload.temp_private_key = config.tempPrivateKey;
    }
    if (config.tempPassphrase) {
      payload.temp_passphrase = config.tempPassphrase;
    }
  }
  return payload;
}

function TerminalPane({
  tab,
  active,
  fontSize,
  onStatusChange,
  onChallenge,
  onDimensionsChange,
  onRegisterActions,
}: TerminalPaneProps) {
  const hostRef = useRef<HTMLDivElement>(null);
  const termRef = useRef<XTerm | null>(null);
  const fitRef = useRef<FitAddon | null>(null);
  const wsRef = useRef<WebSocket | null>(null);
  const connectedRef = useRef(false);
  const statusRef = useRef<SessionStatus>(tab.status);
  const activeRef = useRef(active);

  statusRef.current = tab.status;
  activeRef.current = active;
  connectedRef.current = tab.status === 'connected';

  const callbacksRef = useRef({
    onStatusChange,
    onChallenge,
    onDimensionsChange,
  });
  callbacksRef.current = { onStatusChange, onChallenge, onDimensionsChange };

  const sendResize = useCallback((cols: number, rows: number) => {
    const ws = wsRef.current;
    if (ws && ws.readyState === WebSocket.OPEN && connectedRef.current && cols > 0 && rows > 0) {
      ws.send(JSON.stringify({ type: 'resize', cols, rows }));
    }
  }, []);

  // Initialize xterm + FitAddon + ResizeObserver once per tab
  useEffect(() => {
    const el = hostRef.current;
    if (!el) return;

    const term = new XTerm({
      cursorBlink: true,
      fontSize,
      lineHeight: 1.25,
      letterSpacing: 0,
      fontFamily:
        '"JetBrains Mono", "Cascadia Mono", "Cascadia Code", Consolas, "SF Mono", Menlo, Monaco, "Liberation Mono", "DejaVu Sans Mono", ui-monospace, monospace',
      theme: {
        background: readTerminalCssVar('--color-terminal-bg', '#0A0A0A'),
        foreground: readTerminalCssVar('--color-terminal-ink', '#EDEDED'),
        cursor: readTerminalCssVar('--color-terminal-green', '#46A758'),
        selectionBackground: 'rgba(255, 255, 255, 0.22)',
      },
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(el);
    try {
      fit.fit();
    } catch {
      // Ignore layout fit errors in zero-sized or jsdom containers
    }

    let disposed = false;
    if (typeof document !== 'undefined' && document.fonts?.ready) {
      void document.fonts.ready.then(() => {
        if (disposed || !activeRef.current) return;
        try {
          fit.fit();
          const cols = term.cols || 80;
          const rows = term.rows || 24;
          callbacksRef.current.onDimensionsChange(tab.tabId, cols, rows);
          sendResize(cols, rows);
        } catch {
          // Ignore fit errors after font load
        }
      });
    }

    termRef.current = term;
    fitRef.current = fit;
    callbacksRef.current.onDimensionsChange(tab.tabId, term.cols || 80, term.rows || 24);

    const dataDisp = term.onData((data) => {
      const ws = wsRef.current;
      if (ws && ws.readyState === WebSocket.OPEN && connectedRef.current) {
        ws.send(data);
      }
    });

    const observer = new ResizeObserver(() => {
      if (!activeRef.current) return;
      try {
        fit.fit();
      } catch {
        // Ignore fit failure when container is hidden
      }
      const cols = term.cols || 80;
      const rows = term.rows || 24;
      callbacksRef.current.onDimensionsChange(tab.tabId, cols, rows);
      sendResize(cols, rows);
    });
    observer.observe(el);

    onRegisterActions(tab.tabId, {
      clear: () => term.clear(),
      disconnect: () => {
        statusRef.current = 'disconnected';
        connectedRef.current = false;
        const ws = wsRef.current;
        if (ws && ws.readyState !== WebSocket.CLOSED) {
          ws.close(1000, 'user_disconnected');
        }
        callbacksRef.current.onStatusChange(tab.tabId, {
          status: 'disconnected',
          statusMessage: '会话已断开',
        });
      },
      focus: () => term.focus(),
    });

    return () => {
      disposed = true;
      onRegisterActions(tab.tabId, null);
      observer.disconnect();
      dataDisp.dispose();
      term.dispose();
      termRef.current = null;
      fitRef.current = null;
    };
  }, [tab.tabId, onRegisterActions, sendResize]);

  // Apply fontSize changes and trigger fit + resize frame
  useEffect(() => {
    const term = termRef.current;
    const fit = fitRef.current;
    if (!term || !fit) return;
    term.options.fontSize = fontSize;
    if (active) {
      try {
        fit.fit();
      } catch {
        // Ignore fit errors
      }
      const cols = term.cols || 80;
      const rows = term.rows || 24;
      callbacksRef.current.onDimensionsChange(tab.tabId, cols, rows);
      sendResize(cols, rows);
    }
  }, [fontSize, active, tab.tabId, sendResize]);

  // Re-fit and focus when switching to this tab
  useEffect(() => {
    if (!active) return;
    const term = termRef.current;
    const fit = fitRef.current;
    if (!term || !fit) return;
    try {
      fit.fit();
    } catch {
      // Ignore fit errors
    }
    const cols = term.cols || 80;
    const rows = term.rows || 24;
    callbacksRef.current.onDimensionsChange(tab.tabId, cols, rows);
    sendResize(cols, rows);
    term.focus();
  }, [active, tab.tabId, sendResize]);

  // Connect WebSocket on mount and on reconnectSeq increments
  useEffect(() => {
    const term = termRef.current;
    const fit = fitRef.current;
    if (!term) return;

    const priorWs = wsRef.current;
    if (priorWs && priorWs.readyState !== WebSocket.CLOSED) {
      priorWs.onclose = null;
      priorWs.close(1000, 'reconnecting');
    }

    statusRef.current = 'connecting';
    connectedRef.current = false;
    callbacksRef.current.onStatusChange(tab.tabId, {
      status: 'connecting',
      statusMessage: '正在建立 SSH 会话…',
      challenge: null,
    });

    let ws: WebSocket;
    try {
      ws = new WebSocket(buildWSUrl(tab.config.vm.id));
    } catch (err) {
      const msg =
        err instanceof Error && err.message ? err.message : '无法建立 WebSocket 连接';
      statusRef.current = 'error';
      connectedRef.current = false;
      callbacksRef.current.onStatusChange(tab.tabId, {
        status: 'error',
        statusMessage: msg,
      });
      term.write(`\r\n\x1b[31m[错误] ${msg}\x1b[0m\r\n`);
      return;
    }
    ws.binaryType = 'arraybuffer';
    wsRef.current = ws;

    ws.onopen = () => {
      if (wsRef.current !== ws) return;
      try {
        fit?.fit();
      } catch {
        // Ignore fit failure
      }
      const cols = term.cols || 80;
      const rows = term.rows || 24;
      callbacksRef.current.onDimensionsChange(tab.tabId, cols, rows);
      ws.send(JSON.stringify(buildStrictConnectPayload(tab.config, cols, rows)));
    };

    ws.onmessage = (event) => {
      if (wsRef.current !== ws) return;

      if (event.data instanceof ArrayBuffer) {
        term.write(new Uint8Array(event.data));
        return;
      }
      if (typeof Blob !== 'undefined' && event.data instanceof Blob) {
        void event.data
          .arrayBuffer()
          .then((buf) => {
            if (wsRef.current === ws) {
              term.write(new Uint8Array(buf));
            }
          })
          .catch(() => {});
        return;
      }

      if (typeof event.data !== 'string') {
        return;
      }

      const rawText = event.data;
      let parsed: Record<string, unknown> | null = null;
      if (rawText.trimStart().startsWith('{')) {
        try {
          const obj = JSON.parse(rawText);
          if (obj && typeof obj === 'object') {
            parsed = obj as Record<string, unknown>;
          }
        } catch {
          parsed = null;
        }
      }

      if (!parsed) {
        term.write(rawText);
        return;
      }

      const frameType = parsed.type;
      if (frameType === 'connected' || frameType === 'ready') {
        statusRef.current = 'connected';
        connectedRef.current = true;
        callbacksRef.current.onStatusChange(tab.tabId, {
          status: 'connected',
          statusMessage: '已连接',
          challenge: null,
          viaProxy: Boolean(parsed.via_proxy),
          viaBastion: Boolean(parsed.via_bastion),
        });
        try {
          fit?.fit();
        } catch {
          // Ignore fit errors
        }
        const cols = term.cols || 80;
        const rows = term.rows || 24;
        callbacksRef.current.onDimensionsChange(tab.tabId, cols, rows);
        ws.send(JSON.stringify({ type: 'resize', cols, rows }));
        term.focus();
        return;
      }

      if (frameType === 'host_key_challenge') {
        const challenge = normalizeHostKeyChallenge(parsed);
        if (challenge) {
          statusRef.current = 'challenge';
          connectedRef.current = false;
          callbacksRef.current.onChallenge(tab.tabId, challenge);
          return;
        }
      }

      if (frameType === 'error') {
        const msg =
          typeof parsed.message === 'string' && parsed.message
            ? parsed.message
            : 'Web SSH 会话发生错误';
        statusRef.current = 'error';
        connectedRef.current = false;
        callbacksRef.current.onStatusChange(tab.tabId, {
          status: 'error',
          statusMessage: msg,
        });
        term.write(`\r\n\x1b[31m[错误] ${msg}\x1b[0m\r\n`);
        return;
      }

      if (frameType === 'pong') {
        return;
      }

      term.write(rawText);
    };

    ws.onerror = () => {
      if (wsRef.current !== ws) return;
      if (statusRef.current !== 'challenge' && statusRef.current !== 'error') {
        statusRef.current = 'error';
        connectedRef.current = false;
        callbacksRef.current.onStatusChange(tab.tabId, {
          status: 'error',
          statusMessage: 'WebSocket 连接异常中断',
        });
      }
    };

    ws.onclose = () => {
      if (wsRef.current !== ws) return;
      connectedRef.current = false;
      if (statusRef.current === 'connected' || statusRef.current === 'connecting') {
        callbacksRef.current.onStatusChange(tab.tabId, {
          status: 'disconnected',
          statusMessage: '会话已断开',
        });
        term.write('\r\n\x1b[90m[连接已关闭]\x1b[0m\r\n');
      }
    };

    return () => {
      if (wsRef.current === ws) {
        wsRef.current = null;
      }
      ws.onclose = null;
      if (ws.readyState !== WebSocket.CLOSED) {
        ws.close(1000, 'tab_unmounted');
      }
    };
  }, [tab.tabId, tab.reconnectSeq, tab.config]);

  return (
    <div
      className={active ? 'flex-1 min-h-0 flex flex-col' : 'hidden'}
      data-testid={`terminal-pane-${tab.tabId}`}
    >
      <div
        ref={hostRef}
        className="flex-1 min-h-0 w-full px-3 py-2 bg-[var(--color-terminal-bg)] overflow-hidden"
      />
    </div>
  );
}

function dotClassForSession(status: SessionStatus): string {
  switch (status) {
    case 'connected':
      return 'bg-[var(--color-terminal-green)]';
    case 'connecting':
    case 'challenge':
      return 'bg-[var(--color-terminal-warning)]';
    case 'error':
      return 'bg-[var(--color-terminal-danger)]';
    case 'disconnected':
      return 'bg-[var(--color-terminal-muted)]';
  }
}

/**
 * Screen 05: Full-width Obsidian Web SSH Workbench with left 240px host quick-connect rail,
 * multi-tab xterm.js sessions, ResizeObserver PTY sync, and inline + modal TOFU verification (Doop 5EnV4QgiEq).
 */
export function WebSshPage() {
  const { isLoading: authLoading, hasRole } = useAuth();
  const canSsh = hasRole('admin', 'operator');
  const [searchParams, setSearchParams] = useSearchParams();
  const rawVmIdParam = searchParams.get('vmId') ?? '';
  const vmIdParam =
    rawVmIdParam && !/[/?#\\]/.test(rawVmIdParam) && !rawVmIdParam.includes('..')
      ? rawVmIdParam
      : '';

  const [railSearch, setRailSearch] = useState('');
  const [tabs, setTabs] = useState<SshSessionTab[]>([]);
  const [activeTabId, setActiveTabId] = useState<string>('');
  const [connectModalVm, setConnectModalVm] = useState<SshTargetVm | null>(null);
  const [tofuTabId, setTofuTabId] = useState<string | null>(null);
  const [fontSize, setFontSize] = useState(13);
  const [isFullscreen, setIsFullscreen] = useState(false);

  const termWorkspaceRef = useRef<HTMLDivElement>(null);
  const paneActionsRef = useRef<Map<string, PaneActions>>(new Map());
  const handledVmIdRef = useRef<string>('');
  const nextTabSeqRef = useRef(1);

  const vmsQuery = useQuery({
    queryKey: ['vms', 'ssh-rail'],
    queryFn: () => apiFetch<SshTargetVm[]>('/api/v1/vms?page=1&page_size=100'),
    enabled: !authLoading && canSsh,
  });

  const accountsQuery = useQuery({
    queryKey: ['accounts', 'ssh-page'],
    queryFn: () => apiFetch<SshAccountProxyInfo[]>('/api/v1/accounts'),
    enabled: !authLoading && canSsh,
  });

  const bastionsQuery = useQuery({
    queryKey: ['bastions', 'ssh-page'],
    queryFn: () => apiFetch<BastionOption[]>('/api/v1/bastions'),
    enabled: !authLoading && canSsh,
  });

  const specificVmQuery = useQuery({
    queryKey: ['vm', 'ssh-target', vmIdParam],
    queryFn: () => apiFetch<SshTargetVm>(`/api/v1/vms/${encodeURIComponent(vmIdParam)}`),
    enabled:
      !authLoading &&
      canSsh &&
      Boolean(vmIdParam) &&
      !(vmsQuery.data ?? []).some((vm) => vm.id === vmIdParam),
  });

  const allVms = useMemo(() => vmsQuery.data ?? [], [vmsQuery.data]);
  const accounts = useMemo(() => accountsQuery.data ?? [], [accountsQuery.data]);
  const bastions = useMemo(() => bastionsQuery.data ?? [], [bastionsQuery.data]);

  // Open SshConnectModal automatically when arriving via ?vmId=...
  useEffect(() => {
    if (!vmIdParam) {
      handledVmIdRef.current = '';
      return;
    }
    if (!canSsh || handledVmIdRef.current === vmIdParam) {
      return;
    }
    const target =
      allVms.find((vm) => vm.id === vmIdParam) ?? specificVmQuery.data ?? null;
    if (target) {
      handledVmIdRef.current = vmIdParam;
      setConnectModalVm(target);
    }
  }, [canSsh, vmIdParam, allVms, specificVmQuery.data]);

  const sortedFilteredVms = useMemo(() => {
    const q = railSearch.trim().toLowerCase();
    const list = allVms.filter((vm) => {
      if (!q) return true;
      return (
        vm.name.toLowerCase().includes(q) ||
        vm.external_id.toLowerCase().includes(q) ||
        (vm.account_name ?? '').toLowerCase().includes(q) ||
        vm.public_ips.some((ip) => ip.toLowerCase().includes(q)) ||
        vm.private_ips.some((ip) => ip.toLowerCase().includes(q))
      );
    });
    return [...list].sort((a, b) => {
      const aRun = a.status.toLowerCase() === 'running' ? 0 : 1;
      const bRun = b.status.toLowerCase() === 'running' ? 0 : 1;
      if (aRun !== bRun) return aRun - bRun;
      return (a.name || a.external_id).localeCompare(b.name || b.external_id);
    });
  }, [allVms, railSearch]);

  const onlineCount = useMemo(
    () => allVms.filter((vm) => vm.status.toLowerCase() === 'running').length,
    [allVms],
  );

  const activeTab = useMemo(
    () => tabs.find((t) => t.tabId === activeTabId) ?? null,
    [tabs, activeTabId],
  );

  const activeSessionCount = useMemo(
    () => tabs.filter((t) => t.status === 'connected' || t.status === 'connecting').length,
    [tabs],
  );

  const tofuTab = useMemo(
    () => (tofuTabId ? tabs.find((t) => t.tabId === tofuTabId) ?? null : null),
    [tabs, tofuTabId],
  );

  const registerActions = useCallback((tabId: string, actions: PaneActions | null) => {
    if (actions) {
      paneActionsRef.current.set(tabId, actions);
    } else {
      paneActionsRef.current.delete(tabId);
    }
  }, []);

  const handleStatusChange = useCallback(
    (
      tabId: string,
      patch: Partial<
        Pick<SshSessionTab, 'status' | 'statusMessage' | 'challenge' | 'viaProxy' | 'viaBastion'>
      >,
    ) => {
      setTabs((prev) =>
        prev.map((tab) => (tab.tabId === tabId ? { ...tab, ...patch } : tab)),
      );
    },
    [],
  );

  const handleChallenge = useCallback((tabId: string, challenge: TofuChallengeData) => {
    setTabs((prev) =>
      prev.map((tab) =>
        tab.tabId === tabId
          ? {
              ...tab,
              status: 'challenge',
              statusMessage:
                challenge.status === 'changed'
                  ? '主机公钥指纹变更，等待核对确认'
                  : '首次连接主机指纹待确认',
              challenge,
            }
          : tab,
      ),
    );
    setTofuTabId(tabId);
  }, []);

  const handleDimensionsChange = useCallback((tabId: string, cols: number, rows: number) => {
    setTabs((prev) =>
      prev.map((tab) => (tab.tabId === tabId ? { ...tab, cols, rows } : tab)),
    );
  }, []);

  const handleConnectSubmit = (config: SshConnectConfig) => {
    const tabId = `ssh-tab-${nextTabSeqRef.current++}`;
    const newTab: SshSessionTab = {
      tabId,
      config,
      status: 'connecting',
      statusMessage: '正在连接…',
      challenge: null,
      viaProxy: config.useAccountProxy,
      viaBastion: Boolean(config.bastionId),
      cols: 120,
      rows: 36,
      reconnectSeq: 0,
    };
    setTabs((prev) => [...prev, newTab]);
    setActiveTabId(tabId);
    setConnectModalVm(null);
    if (vmIdParam) {
      setSearchParams({}, { replace: true });
    }
  };

  const handleCloseTab = (tabId: string) => {
    setTabs((prev) => {
      const idx = prev.findIndex((t) => t.tabId === tabId);
      const next = prev.filter((t) => t.tabId !== tabId);
      if (activeTabId === tabId) {
        const fallback = next[Math.max(0, idx - 1)]?.tabId ?? '';
        setActiveTabId(fallback);
      }
      return next;
    });
    if (tofuTabId === tabId) {
      setTofuTabId(null);
    }
  };

  const handleReconnectTab = (tabId: string) => {
    setTabs((prev) =>
      prev.map((tab) =>
        tab.tabId === tabId
          ? {
              ...tab,
              status: 'connecting',
              statusMessage: '正在重新连接…',
              challenge: null,
              reconnectSeq: tab.reconnectSeq + 1,
            }
          : tab,
      ),
    );
    if (tofuTabId === tabId) {
      setTofuTabId(null);
    }
  };

  const handleRejectChallenge = (tabId: string) => {
    setTabs((prev) =>
      prev.map((tab) =>
        tab.tabId === tabId
          ? {
              ...tab,
              status: 'disconnected',
              statusMessage: '已拒绝未确认指纹',
              challenge: null,
            }
          : tab,
      ),
    );
    if (tofuTabId === tabId) {
      setTofuTabId(null);
    }
  };

  const toggleFullscreen = () => {
    const el = termWorkspaceRef.current;
    if (!el) return;
    if (document.fullscreenElement) {
      void document.exitFullscreen?.();
      setIsFullscreen(false);
    } else if (el.requestFullscreen) {
      void el.requestFullscreen().catch(() => {});
      setIsFullscreen(true);
    } else {
      setIsFullscreen((prev) => !prev);
    }
  };

  useEffect(() => {
    const onFsChange = () => {
      setIsFullscreen(Boolean(document.fullscreenElement));
    };
    document.addEventListener('fullscreenchange', onFsChange);
    return () => document.removeEventListener('fullscreenchange', onFsChange);
  }, []);

  if (authLoading) {
    return (
      <div className="flex-1 flex items-center justify-center text-[13px] text-[var(--color-ink-muted)]">
        正在校验访问权限…
      </div>
    );
  }

  if (!canSsh) {
    return (
      <>
        <TopBar title="终端" />
        <PageBody>
          <div
            role="alert"
            className="max-w-[560px] rounded-[12px] border border-[var(--color-status-danger-border)] bg-[var(--color-surface)] p-6 shadow-[var(--shadow-xs)] flex flex-col gap-3"
          >
            <div className="flex items-center gap-2 text-[15px] font-semibold text-[var(--color-status-danger)]">
              <ShieldAlert size={16} strokeWidth={1.5} aria-hidden="true" />
              <span>无权访问 Web SSH 终端</span>
            </div>
            <p className="text-[13px] text-[var(--color-ink-secondary)] leading-5">
              只读访客无权使用 Web SSH，请联系管理员授予运维或管理员权限
            </p>
            <div>
              <Link
                to="/instances"
                className="inline-flex items-center h-8 px-3 rounded-[8px] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-xs)] text-[13px] font-medium text-[var(--color-ink)] hover:bg-[var(--color-surface-subtle)] hover:border-[var(--color-border-strong)] no-underline transition-colors duration-150 ease-[var(--ease-out)]"
              >
                返回云主机列表
              </Link>
            </div>
          </div>
        </PageBody>
      </>
    );
  }

  const openModalDefaultVm =
    connectModalVm ??
    activeTab?.config.vm ??
    sortedFilteredVms[0] ??
    null;

  return (
    <>
      <TopBar
        title="终端"
        subtitle={tabs.length > 0 ? `${activeSessionCount} 个活跃会话` : undefined}
        actions={
          <>
            <Button
              tone="primary"
              size="md"
              disabled={allVms.length === 0 && !openModalDefaultVm}
              onClick={() => setConnectModalVm(activeTab?.config.vm ?? sortedFilteredVms[0] ?? null)}
            >
              <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
              <span>新建连接</span>
            </Button>
            <Button tone="secondary" size="md" onClick={toggleFullscreen}>
              {isFullscreen ? (
                <Minimize2 size={14} strokeWidth={1.5} aria-hidden="true" />
              ) : (
                <Maximize2 size={14} strokeWidth={1.5} aria-hidden="true" />
              )}
              <span>{isFullscreen ? '退出全屏' : '全屏'}</span>
            </Button>
            <Button
              tone="danger"
              size="md"
              disabled={
                !activeTab ||
                (activeTab.status !== 'connected' && activeTab.status !== 'connecting')
              }
              onClick={() => {
                if (activeTab) {
                  paneActionsRef.current.get(activeTab.tabId)?.disconnect();
                }
              }}
            >
              断开
            </Button>
          </>
        }
      />

      <div className="flex-1 min-h-0 px-6 xl:px-8 py-5 flex">
        <div className="flex-1 min-h-0 min-w-0 flex rounded-[12px] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-xs)] overflow-hidden">
        {/* Left 240px Online Hosts Quick-Connect Rail */}
        <aside
          aria-label="快速连接主机栏"
          className="w-[240px] shrink-0 bg-[var(--color-surface)] border-r border-[var(--color-border)] flex flex-col overflow-hidden"
        >
          <div className="px-3 py-2.5 border-b border-[var(--color-border)] flex flex-col gap-2">
            <div className="flex items-center justify-between">
              <span className="text-[12px] font-medium text-[var(--color-ink)]">快速连接</span>
              <span className="inline-flex items-center gap-1.5 text-[12px] font-medium tabular-nums text-[var(--color-status-running)]">
                <span
                  aria-hidden="true"
                  className="w-1.5 h-1.5 rounded-full bg-[var(--color-status-running-dot)] shrink-0"
                />
                <span>{onlineCount} 在线</span>
              </span>
            </div>
            <Input
              id="ssh-host-search"
              name="ssh_host_search"
              size="sm"
              leadingIcon={<Search size={14} strokeWidth={1.5} aria-hidden="true" />}
              type="search"
              value={railSearch}
              onChange={(e) => setRailSearch(e.target.value)}
              placeholder="筛选主机或 IP"
              aria-label="筛选主机或 IP"
              className="bg-[var(--color-ground)]"
            />
          </div>

          <div className="flex-1 min-h-0 overflow-y-auto p-1.5 flex flex-col gap-0.5">
            {vmsQuery.isLoading ? (
              <div
                role="status"
                aria-busy="true"
                className="py-8 flex flex-col items-center justify-center gap-2 text-[12px] text-[var(--color-ink-muted)]"
              >
                <Loader2 size={16} strokeWidth={1.5} className="animate-spin" aria-hidden="true" />
                <span>加载主机列表…</span>
              </div>
            ) : sortedFilteredVms.length === 0 ? (
              <EmptyState
                compact
                icon={Server}
                title={railSearch.trim() ? '无匹配主机' : '暂无可用主机'}
                description={
                  railSearch.trim() ? '可调整名称或 IP 关键词' : '同步云账号实例后可在此连接'
                }
                action={
                  railSearch.trim() ? (
                    <Button tone="secondary" size="xs" onClick={() => setRailSearch('')}>
                      清空筛选
                    </Button>
                  ) : undefined
                }
              />
            ) : (
              sortedFilteredVms.map((vm) => {
                const isRunning = vm.status.toLowerCase() === 'running';
                const isSelected = activeTab?.config.vm.id === vm.id;
                const primaryIp = vm.public_ips[0] || vm.private_ips[0] || '无 IP';
                const hasChallenge = tabs.some(
                  (t) => t.config.vm.id === vm.id && t.status === 'challenge',
                );
                return (
                  <button
                    key={vm.id}
                    type="button"
                    onClick={() => setConnectModalVm(vm)}
                    className={[
                      'w-full px-2.5 py-2 rounded-[8px] text-left cursor-pointer flex flex-col gap-0.5 transition-colors duration-150 ease-[var(--ease-out)]',
                      isSelected
                        ? 'bg-[var(--color-surface-selected)]'
                        : 'hover:bg-[var(--color-surface-subtle)]',
                    ].join(' ')}
                  >
                    <div className="flex items-center gap-1.5 min-w-0">
                      <span
                        aria-hidden="true"
                        className={[
                          'w-1.5 h-1.5 rounded-full shrink-0',
                          hasChallenge
                            ? 'bg-[var(--color-status-warning-dot)]'
                            : isRunning
                              ? 'bg-[var(--color-status-running-dot)]'
                              : 'bg-[var(--color-status-stopped-dot)]',
                        ].join(' ')}
                      />
                      <span
                        title={vm.name || vm.external_id}
                        className={[
                          'font-mono text-[12px] truncate',
                          isSelected
                            ? 'font-semibold text-[var(--color-ink)]'
                            : 'font-medium text-[var(--color-ink)]',
                        ].join(' ')}
                      >
                        {vm.name || formatResourceId(vm.external_id)}
                      </span>
                    </div>
                    <div
                      title={`${primaryIp} / ${isRunning ? vm.account_name || vm.region_id : '已关机'}`}
                      className="pl-3 text-[12px] text-[var(--color-ink-muted)] truncate tabular-nums"
                    >
                      <span className="font-mono">{primaryIp}</span> ·{' '}
                      {isRunning ? vm.account_name || vm.region_id : '已关机'}
                    </div>
                  </button>
                );
              })
            )}
          </div>

          <div className="h-9 px-3.5 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex items-center justify-between gap-2 text-[12px] text-[var(--color-ink-muted)] shrink-0">
            <span
              title={bastions.length > 0 ? `跳板机：${bastions[0].name}` : '托管跳板机'}
              className="truncate"
            >
              {bastions.length > 0 ? `跳板机：${bastions[0].name}` : '托管跳板机'}
            </span>
            <span className="font-mono tabular-nums shrink-0">{bastions.length} 台</span>
          </div>
        </aside>

        {/* Unified Cool-Obsidian Terminal Workbench */}
        <section
          ref={termWorkspaceRef}
          data-terminal-surface
          aria-label="Web SSH 终端工作台"
          className="flex-1 min-w-0 bg-[var(--color-terminal-bg)] flex flex-col overflow-hidden [color-scheme:dark]"
        >
          {/* Terminal Tab Bar */}
          <div className="h-11 px-3 bg-[var(--color-terminal-surface)] border-b border-[var(--color-terminal-border)] flex items-center justify-between gap-2 shrink-0">
            <div className="flex items-center gap-1.5 min-w-0 overflow-x-auto">
              {tabs.map((tab) => {
                const isActive = tab.tabId === activeTabId;
                return (
                  <div
                    key={tab.tabId}
                    className={[
                      'h-7 px-2.5 rounded-[6px] inline-flex items-center gap-2 font-mono text-[12px] shrink-0 border transition-colors duration-150 ease-[var(--ease-out)]',
                      isActive
                        ? 'bg-[var(--color-terminal-bg)] text-[var(--color-terminal-ink)] border-[var(--color-terminal-border)]'
                        : 'bg-transparent text-[var(--color-terminal-muted)] border-transparent hover:text-[var(--color-terminal-ink)]',
                    ].join(' ')}
                  >
                    <button
                      type="button"
                      aria-current={isActive ? 'true' : undefined}
                      onClick={() => setActiveTabId(tab.tabId)}
                      className="inline-flex items-center gap-1.5 rounded-[4px] cursor-pointer bg-transparent border-0 p-0 text-inherit font-inherit"
                    >
                      <span
                        aria-hidden="true"
                        className={`w-1.5 h-1.5 rounded-full shrink-0 ${dotClassForSession(tab.status)}`}
                      />
                      <span
                        title={tab.config.vm.name || tab.config.vm.external_id}
                        className="max-w-[160px] truncate"
                      >
                        {tab.config.vm.name || formatResourceId(tab.config.vm.external_id)}
                      </span>
                    </button>
                    <button
                      type="button"
                      aria-label={`关闭会话 ${tab.config.vm.name || formatResourceId(tab.config.vm.external_id)}`}
                      onClick={() => handleCloseTab(tab.tabId)}
                      className="w-5 h-5 rounded-[4px] text-[var(--color-terminal-muted)] hover:text-[var(--color-terminal-ink)] hover:bg-[var(--color-terminal-border)]/60 cursor-pointer bg-transparent border-0 p-0 inline-flex items-center justify-center transition-colors duration-150 ease-[var(--ease-out)]"
                    >
                      <X size={14} strokeWidth={1.5} aria-hidden="true" />
                    </button>
                  </div>
                );
              })}

              <button
                type="button"
                aria-label="新建终端标签页"
                onClick={() => setConnectModalVm(openModalDefaultVm)}
                disabled={!openModalDefaultVm}
                className="h-7 px-2 rounded-[6px] border border-transparent text-[var(--color-terminal-muted)] hover:text-[var(--color-terminal-ink)] hover:bg-[var(--color-terminal-bg)]/60 cursor-pointer disabled:text-[var(--color-terminal-muted)] disabled:border-[var(--color-terminal-border)] disabled:bg-transparent disabled:opacity-55 disabled:cursor-not-allowed inline-flex items-center justify-center shrink-0 transition-colors duration-150 ease-[var(--ease-out)]"
              >
                <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
              </button>
            </div>

            <div className="flex items-center gap-1.5 shrink-0">
              {activeTab && (activeTab.status === 'disconnected' || activeTab.status === 'error') && (
                <button
                  type="button"
                  onClick={() => handleReconnectTab(activeTab.tabId)}
                  className="h-7 px-2.5 rounded-[6px] border border-[var(--color-terminal-divider)] text-[var(--color-terminal-green)] hover:bg-[var(--color-terminal-bg)] font-mono text-[11px] inline-flex items-center gap-1 cursor-pointer transition-colors duration-150 ease-[var(--ease-out)]"
                >
                  <RefreshCw size={14} strokeWidth={1.5} aria-hidden="true" />
                  <span>重连</span>
                </button>
              )}
              <button
                type="button"
                aria-label="减小字号"
                disabled={fontSize <= 11}
                onClick={() => setFontSize((s) => Math.max(11, s - 1))}
                className="h-7 px-2 rounded-[6px] border border-[var(--color-terminal-divider)] text-[var(--color-terminal-ink)]/85 hover:text-[var(--color-terminal-ink)] hover:border-[var(--color-terminal-muted)] font-mono text-[11px] inline-flex items-center justify-center cursor-pointer disabled:text-[var(--color-terminal-muted)] disabled:border-[var(--color-terminal-border)] disabled:opacity-65 disabled:cursor-not-allowed transition-colors duration-150 ease-[var(--ease-out)]"
              >
                A-
              </button>
              <button
                type="button"
                aria-label="增大字号"
                disabled={fontSize >= 20}
                onClick={() => setFontSize((s) => Math.min(20, s + 1))}
                className="h-7 px-2 rounded-[6px] border border-[var(--color-terminal-divider)] text-[var(--color-terminal-ink)]/85 hover:text-[var(--color-terminal-ink)] hover:border-[var(--color-terminal-muted)] font-mono text-[11px] inline-flex items-center justify-center cursor-pointer disabled:text-[var(--color-terminal-muted)] disabled:border-[var(--color-terminal-border)] disabled:opacity-65 disabled:cursor-not-allowed transition-colors duration-150 ease-[var(--ease-out)]"
              >
                A+
              </button>
              <button
                type="button"
                disabled={!activeTab}
                onClick={() => {
                  if (activeTab) {
                    paneActionsRef.current.get(activeTab.tabId)?.clear();
                  }
                }}
                className="h-7 px-2.5 rounded-[6px] border border-[var(--color-terminal-divider)] text-[var(--color-terminal-ink)]/85 hover:text-[var(--color-terminal-ink)] hover:border-[var(--color-terminal-muted)] font-mono text-[12px] inline-flex items-center justify-center cursor-pointer disabled:text-[var(--color-terminal-muted)] disabled:border-[var(--color-terminal-border)] disabled:bg-transparent disabled:opacity-65 disabled:cursor-not-allowed transition-colors duration-150 ease-[var(--ease-out)]"
              >
                清屏
              </button>
            </div>
          </div>

          {/* Inline Amber Host-Key Verification Bar */}
          {activeTab?.challenge && (
            <div
              role="region"
              aria-label="主机指纹变更核对条"
              className="px-3.5 py-2 bg-[var(--color-terminal-warning-bg)] border-b border-[var(--color-terminal-warning-border)] flex flex-wrap items-center justify-between gap-3 text-[12px] text-[var(--color-terminal-warning-ink)] shrink-0"
            >
              <div className="flex items-center gap-2 min-w-0">
                <AlertTriangle
                  size={14}
                  strokeWidth={1.5}
                  className="text-[var(--color-terminal-warning)] shrink-0"
                  aria-hidden="true"
                />
                <span className="truncate">
                  <span className="font-semibold">
                    {activeTab.challenge.target === 'bastion'
                      ? activeTab.config.bastionName || '跳板机'
                      : activeTab.config.vm.name || activeTab.config.targetIp}
                  </span>{' '}
                  {activeTab.challenge.status === 'changed'
                    ? '主机公钥指纹发生变更'
                    : '首次连接主机公钥指纹待确认'}
                </span>
                <span className="font-mono text-[11px] text-[var(--color-terminal-warning-ink)] bg-[var(--color-ink)]/35 px-1.5 py-0.5 rounded-[4px] truncate max-w-[260px]">
                  {activeTab.challenge.new_fingerprint}
                </span>
              </div>
              <div className="flex items-center gap-2 shrink-0">
                <button
                  type="button"
                  onClick={() => setTofuTabId(activeTab.tabId)}
                  className="h-7 px-2.5 rounded-[6px] bg-[var(--color-terminal-warning)] hover:opacity-90 text-[var(--color-terminal-bg)] text-[12px] font-semibold cursor-pointer transition-opacity duration-150 ease-[var(--ease-out)]"
                >
                  核对并信任
                </button>
                <button
                  type="button"
                  onClick={() => handleRejectChallenge(activeTab.tabId)}
                  className="h-7 px-2.5 rounded-[6px] border border-[var(--color-terminal-warning-border)] text-[var(--color-terminal-warning-ink)] hover:bg-[var(--color-terminal-warning-bg)] text-[12px] font-medium cursor-pointer transition-colors duration-150 ease-[var(--ease-out)]"
                >
                  拒绝
                </button>
              </div>
            </div>
          )}

          {/* Active Route Metadata Bar */}
          {activeTab && (
            <div className="h-9 px-4 bg-[var(--color-terminal-surface)]/80 border-b border-[var(--color-terminal-border)] flex items-center justify-between gap-3 font-mono text-[11px] text-[var(--color-terminal-muted)] shrink-0">
              <div
                title={[
                  activeTab.viaProxy ? '账号代理' : '直连',
                  activeTab.config.bastionId ? activeTab.config.bastionName || '跳板机' : null,
                  `${activeTab.config.targetIp}:${activeTab.config.port}`,
                ]
                  .filter(Boolean)
                  .join(' → ')}
                className="flex items-center gap-2 text-[var(--color-terminal-ink)] min-w-0 truncate"
              >
                <span>{activeTab.viaProxy ? '账号代理' : '直连'}</span>
                <span className="text-[var(--color-terminal-divider)]">→</span>
                {activeTab.config.bastionId && (
                  <>
                    <span>{activeTab.config.bastionName || '跳板机'}</span>
                    <span className="text-[var(--color-terminal-divider)]">→</span>
                  </>
                )}
                <span className="tabular-nums">
                  {activeTab.config.targetIp}:{activeTab.config.port}
                </span>
              </div>
              <div className="flex items-center gap-2.5 min-w-0 max-w-[55%] shrink-0">
                <span
                  title={activeTab.config.credentialLabel}
                  className="truncate max-w-[200px]"
                >
                  {activeTab.config.credentialLabel}
                </span>
                <span className="text-[var(--color-terminal-divider)] shrink-0">/</span>
                <span
                  title={activeTab.statusMessage}
                  className={[
                    'truncate max-w-[240px]',
                    activeTab.status === 'connected'
                      ? 'text-[var(--color-terminal-green)]'
                      : activeTab.status === 'error'
                        ? 'text-[var(--color-terminal-danger)]'
                        : 'text-[var(--color-terminal-warning)]',
                  ].join(' ')}
                >
                  {activeTab.statusMessage}
                </span>
              </div>
            </div>
          )}

          {/* Terminal Area */}
          {tabs.length === 0 ? (
            <div className="flex-1 min-h-0 flex flex-col items-center justify-center gap-3 px-6 text-center bg-[var(--color-terminal-bg)]">
              <p className="font-mono text-[13px] text-[var(--color-terminal-ink)]">
                选择左侧主机或点击「新建连接」
              </p>
              {openModalDefaultVm && (
                <button
                  type="button"
                  onClick={() => setConnectModalVm(openModalDefaultVm)}
                  className="mt-1 h-8 px-3.5 rounded-[8px] border border-[var(--color-terminal-divider)] bg-[var(--color-terminal-surface)] text-[var(--color-terminal-ink)] hover:border-[var(--color-terminal-muted)] text-[12px] font-medium cursor-pointer transition-colors duration-150 ease-[var(--ease-out)]"
                >
                  连接 {openModalDefaultVm.name || formatResourceId(openModalDefaultVm.external_id)}
                </button>
              )}
            </div>
          ) : (
            <div className="flex-1 min-h-0 flex flex-col bg-[var(--color-terminal-bg)]">
              {tabs.map((tab) => (
                <TerminalPane
                  key={tab.tabId}
                  tab={tab}
                  active={tab.tabId === activeTabId}
                  fontSize={fontSize}
                  onStatusChange={handleStatusChange}
                  onChallenge={handleChallenge}
                  onDimensionsChange={handleDimensionsChange}
                  onRegisterActions={registerActions}
                />
              ))}
            </div>
          )}

          {/* Terminal Footer */}
          <div className="h-9 px-3.5 bg-[var(--color-terminal-surface)] border-t border-[var(--color-terminal-border)] flex items-center justify-between font-mono text-[12px] text-[var(--color-terminal-muted)] shrink-0 tabular-nums">
            <span>
              UTF-8 / xterm-256color / {activeTab ? `${activeTab.cols}×${activeTab.rows}` : '—'}
            </span>
            <span>
              {activeTab
                ? `${activeTab.config.vm.provider.toUpperCase()} · ${activeTab.config.vm.region_id}`
                : '就绪'}
            </span>
          </div>
        </section>
        </div>
      </div>

      <SshConnectModal
        open={Boolean(connectModalVm)}
        vm={connectModalVm}
        accounts={accounts}
        onClose={() => {
          setConnectModalVm(null);
          if (vmIdParam) {
            setSearchParams({}, { replace: true });
          }
        }}
        onConnect={handleConnectSubmit}
      />

      <TofuAlertDialog
        open={Boolean(tofuTab?.challenge)}
        vmId={tofuTab?.config.vm.id ?? ''}
        vmName={tofuTab?.config.vm.name || formatResourceId(tofuTab?.config.vm.external_id)}
        bastionId={tofuTab?.config.bastionId}
        bastionName={tofuTab?.config.bastionName}
        challenge={tofuTab?.challenge ?? null}
        onClose={() => setTofuTabId(null)}
        onTrustedAndReconnect={() => {
          if (tofuTab) {
            handleReconnectTab(tofuTab.tabId);
          }
        }}
      />
    </>
  );
}
