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

export interface TableSkeletonProps {
  rows?: number;
  columns?: number;
  className?: string;
}

const CELL_WIDTHS = ['w-28', 'w-20', 'w-32', 'w-16', 'w-24'];

/**
 * Static cool-slate table loading skeleton without pulsing animation.
 */
export function TableSkeleton({ rows = 5, columns = 5, className = '' }: TableSkeletonProps) {
  return (
    <div
      role="status"
      aria-busy="true"
      aria-label="加载中…"
      className={['w-full overflow-hidden', className].filter(Boolean).join(' ')}
    >
      <span className="sr-only">加载中…</span>
      <div className="border-b border-[var(--color-border)] bg-[var(--color-ground)] px-4 py-2.5 flex items-center gap-4">
        {Array.from({ length: columns }, (_, colIdx) => (
          <div
            key={`th-${colIdx}`}
            aria-hidden="true"
            className={`h-3 ${CELL_WIDTHS[colIdx % CELL_WIDTHS.length]} bg-[var(--color-surface-subtle)] rounded-[4px]`}
          />
        ))}
      </div>
      <div className="divide-y divide-[var(--color-border)]">
        {Array.from({ length: rows }, (_, rowIdx) => (
          <div key={`tr-${rowIdx}`} className="px-4 py-3 flex items-center gap-4">
            {Array.from({ length: columns }, (_, colIdx) => (
              <div
                key={`td-${rowIdx}-${colIdx}`}
                aria-hidden="true"
                className={`h-4 ${CELL_WIDTHS[(rowIdx + colIdx) % CELL_WIDTHS.length]} bg-[var(--color-surface-subtle)] rounded-[4px]`}
              />
            ))}
          </div>
        ))}
      </div>
    </div>
  );
}

export interface KpiSkeletonProps {
  count?: number;
  className?: string;
}

/**
 * Static cool-slate KPI card grid skeleton matching Dashboard KpiBlock dimensions.
 */
export function KpiSkeleton({ count = 4, className = '' }: KpiSkeletonProps) {
  return (
    <div
      role="status"
      aria-busy="true"
      aria-label="加载中…"
      className={['grid grid-cols-1 sm:grid-cols-2 xl:grid-cols-4 gap-4 shrink-0', className]
        .filter(Boolean)
        .join(' ')}
    >
      <span className="sr-only">加载中…</span>
      {Array.from({ length: count }, (_, idx) => (
        <div
          key={`kpi-skel-${idx}`}
          aria-hidden="true"
          className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] px-5 py-4 flex flex-col gap-2 min-w-0"
        >
          <div className="h-4 w-20 bg-[var(--color-surface-subtle)] rounded-[4px]" />
          <div className="h-7 w-16 bg-[var(--color-surface-subtle)] rounded-[4px]" />
          <div className="h-4 w-32 bg-[var(--color-surface-subtle)] rounded-[4px]" />
        </div>
      ))}
    </div>
  );
}
