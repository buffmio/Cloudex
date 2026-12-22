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

import { AlertCircle } from 'lucide-react';
import { Button } from './Button';

export interface ErrorStateProps {
  message: string;
  onRetry?: () => void;
  retryLabel?: string;
  variant?: 'inline' | 'block';
  className?: string;
}

/**
 * Consistent inline danger banner or empty-area error panel with optional retry action.
 */
export function ErrorState({
  message,
  onRetry,
  retryLabel = '重试',
  variant = 'block',
  className = '',
}: ErrorStateProps) {
  if (variant === 'inline') {
    return (
      <div
        role="alert"
        className={[
          'rounded-[8px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-4 py-2.5 text-[12px] text-[var(--color-status-danger)] flex items-center justify-between gap-3',
          className,
        ]
          .filter(Boolean)
          .join(' ')}
      >
        <div className="flex items-center gap-2 min-w-0">
          <AlertCircle size={14} strokeWidth={1.5} aria-hidden="true" className="shrink-0" />
          <span className="min-w-0 break-words">{message}</span>
        </div>
        {onRetry && (
          <Button tone="secondary" size="xs" onClick={onRetry} className="shrink-0">
            {retryLabel}
          </Button>
        )}
      </div>
    );
  }

  return (
    <div
      role="alert"
      className={[
        'px-6 py-12 flex flex-col items-center justify-center text-center gap-3',
        className,
      ]
        .filter(Boolean)
        .join(' ')}
    >
      <div
        aria-hidden="true"
        className="w-10 h-10 rounded-[10px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] inline-flex items-center justify-center text-[var(--color-status-danger)]"
      >
        <AlertCircle size={18} strokeWidth={1.5} />
      </div>
      <p className="max-w-[420px] text-[13px] leading-5 text-[var(--color-status-danger)] m-0">
        {message}
      </p>
      {onRetry && (
        <Button tone="secondary" size="sm" onClick={onRetry}>
          {retryLabel}
        </Button>
      )}
    </div>
  );
}
