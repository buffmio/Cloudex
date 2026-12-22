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

export interface KpiBlockProps {
  label: string;
  value: string | number;
  detail: string;
  valueClassName?: string;
  detailClassName?: string;
  className?: string;
}

/**
 * Hairline summary metric card matching Doop KpiBlock (rev 5).
 */
export function KpiBlock({
  label,
  value,
  detail,
  valueClassName,
  detailClassName,
  className = '',
}: KpiBlockProps) {
  return (
    <div
      className={[
        'bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] px-5 py-4 flex flex-col gap-2 min-w-0',
        className,
      ]
        .filter(Boolean)
        .join(' ')}
    >
      <div className="text-[12px] font-medium leading-4 text-[var(--color-ink-muted)]">
        {label}
      </div>
      <div
        className={[
          'text-[28px] font-semibold leading-none tabular-nums',
          valueClassName || 'text-[var(--color-ink)]',
        ].join(' ')}
      >
        {value}
      </div>
      <div
        className={[
          'text-[12px] leading-4 tabular-nums',
          detailClassName || 'text-[var(--color-ink-secondary)]',
        ].join(' ')}
      >
        {detail}
      </div>
    </div>
  );
}
