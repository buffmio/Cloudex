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

import { Check } from 'lucide-react';

export interface PasswordRuleItem {
  key: string;
  satisfied: boolean;
  label: string;
}

export interface PasswordRuleListProps {
  id?: string;
  rules: ReadonlyArray<PasswordRuleItem>;
  layout?: 'column' | 'row';
  ariaLabel?: string;
  className?: string;
}

/**
 * Unified password policy checklist used across Login/Setup, VM actions, Create VM wizard, and Account RBAC modals.
 */
export function PasswordRuleList({
  id,
  rules,
  layout = 'column',
  ariaLabel = '格式要求',
  className = '',
}: PasswordRuleListProps) {
  return (
    <ul
      id={id}
      aria-label={ariaLabel}
      className={[
        layout === 'row'
          ? 'flex flex-wrap items-center gap-x-4 gap-y-1.5'
          : 'flex flex-col gap-1.5',
        'text-[12px] leading-4',
        className,
      ]
        .filter(Boolean)
        .join(' ')}
    >
      {rules.map((rule) => (
        <li
          key={rule.key}
          className={[
            'inline-flex items-center gap-2 transition-colors duration-150 ease-[var(--ease-out)]',
            rule.satisfied
              ? 'text-[var(--color-status-running)] font-medium'
              : 'text-[var(--color-ink-muted)]',
          ].join(' ')}
        >
          <span
            aria-hidden="true"
            className={[
              'w-5 h-5 rounded-full inline-flex items-center justify-center border shrink-0 transition-colors duration-150 ease-[var(--ease-out)]',
              rule.satisfied
                ? 'bg-[var(--color-status-running-dot)] border-[var(--color-status-running-dot)] text-[var(--color-accent-ink)]'
                : 'bg-transparent border-[var(--color-border-strong)] text-transparent',
            ].join(' ')}
          >
            <Check size={14} strokeWidth={1.5} aria-hidden="true" />
          </span>
          <span>{rule.label}</span>
        </li>
      ))}
    </ul>
  );
}
