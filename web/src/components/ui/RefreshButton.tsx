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

import { Check, RefreshCw } from 'lucide-react';
import { useCallback, useEffect, useRef, useState } from 'react';
import { ApiError } from '../../lib/api';
import { useOperationCenter } from '../layout/OperationTrackerBar';
import { Button } from './Button';

export interface RefreshButtonProps {
  onRefresh: () => Promise<unknown> | void;
  isFetching?: boolean;
  label?: string;
  doneLabel?: string;
  feedbackTitle?: string;
  size?: 'sm' | 'md';
  tone?: 'secondary' | 'ghost';
  ariaLabel?: string;
  className?: string;
  disabled?: boolean;
}

const DONE_FEEDBACK_MS = 1800;

function findErroredResult(value: unknown): { error?: unknown } | null {
  if (Array.isArray(value)) {
    for (const item of value) {
      const match = findErroredResult(item);
      if (match) return match;
    }
    return null;
  }
  if (value && typeof value === 'object') {
    const record = value as Record<string, unknown>;
    if (record.isError === true || record.status === 'error') {
      return { error: record.error };
    }
  }
  return null;
}

function formatRefreshError(err: unknown): string {
  if (err instanceof ApiError) return err.message;
  if (err instanceof Error && err.message) return err.message;
  if (typeof err === 'string' && err.trim()) return err.trim();
  return '请稍后重试';
}

/**
 * Unified refresh button with spin feedback, brief calm check confirmation,
 * and danger toast notification when refresh rejects or returns a query error.
 */
export function RefreshButton({
  onRefresh,
  isFetching = false,
  label = '刷新',
  doneLabel = '已刷新',
  feedbackTitle,
  size = 'md',
  tone = 'secondary',
  ariaLabel,
  className = '',
  disabled = false,
}: RefreshButtonProps) {
  const { notify } = useOperationCenter();
  const [refreshing, setRefreshing] = useState(false);
  const [justDone, setJustDone] = useState(false);
  const doneTimerRef = useRef<number | null>(null);
  const mountedRef = useRef(true);

  const clearDoneTimer = useCallback(() => {
    if (doneTimerRef.current !== null) {
      window.clearTimeout(doneTimerRef.current);
      doneTimerRef.current = null;
    }
  }, []);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      clearDoneTimer();
    };
  }, [clearDoneTimer]);

  const spinning = refreshing || Boolean(isFetching);

  const handleClick = async () => {
    if (disabled || spinning) return;
    clearDoneTimer();
    setJustDone(false);
    setRefreshing(true);

    try {
      const result = await Promise.resolve(onRefresh());
      if (!mountedRef.current) return;

      const errored = findErroredResult(result);
      if (errored) {
        notify({
          tone: 'danger',
          title: '刷新失败',
          message: formatRefreshError(errored.error),
        });
        return;
      }

      setJustDone(true);
      if (feedbackTitle) {
        notify({ tone: 'success', title: feedbackTitle });
      }
      doneTimerRef.current = window.setTimeout(() => {
        doneTimerRef.current = null;
        if (mountedRef.current) {
          setJustDone(false);
        }
      }, DONE_FEEDBACK_MS);
    } catch (err) {
      if (!mountedRef.current) return;
      notify({
        tone: 'danger',
        title: '刷新失败',
        message: formatRefreshError(err),
      });
    } finally {
      if (mountedRef.current) {
        setRefreshing(false);
      }
    }
  };

  return (
    <Button
      tone={tone}
      size={size}
      disabled={Boolean(disabled || spinning)}
      aria-busy={spinning || undefined}
      aria-label={ariaLabel}
      className={className}
      onClick={() => void handleClick()}
    >
      {justDone && !spinning ? (
        <>
          <Check
            size={14}
            strokeWidth={1.5}
            aria-hidden="true"
            className="text-[var(--color-status-running)] shrink-0"
          />
          <span>{doneLabel}</span>
        </>
      ) : (
        <>
          <RefreshCw
            size={14}
            strokeWidth={1.5}
            aria-hidden="true"
            className={spinning ? 'animate-spin shrink-0' : 'shrink-0'}
          />
          <span>{label}</span>
        </>
      )}
    </Button>
  );
}
