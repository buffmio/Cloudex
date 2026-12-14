import type { LucideIcon } from 'lucide-react';
import type { ReactNode } from 'react';

export interface EmptyStateProps {
  title: string;
  description?: string;
  icon?: LucideIcon;
  action?: ReactNode;
  compact?: boolean;
  className?: string;
}

/**
 * Calm structured empty state for tables, panels, and filtered resource lists.
 */
export function EmptyState({
  title,
  description,
  icon: Icon,
  action,
  compact = false,
  className = '',
}: EmptyStateProps) {
  return (
    <div
      className={[
        'flex flex-col items-center justify-center text-center px-6',
        compact ? 'py-8' : 'py-12',
        className,
      ]
        .filter(Boolean)
        .join(' ')}
    >
      {Icon && (
        <div
          aria-hidden="true"
          className="mb-3 w-10 h-10 rounded-[10px] border border-[var(--color-border)] bg-[var(--color-surface-subtle)] inline-flex items-center justify-center text-[var(--color-ink-muted)]"
        >
          <Icon size={18} strokeWidth={1.5} />
        </div>
      )}
      <p className="text-[14px] font-medium text-[var(--color-ink)] m-0">{title}</p>
      {description && (
        <p className="mt-1 max-w-[380px] text-[12px] leading-5 text-[var(--color-ink-muted)] m-0">
          {description}
        </p>
      )}
      {action && <div className="mt-4 flex items-center justify-center gap-2">{action}</div>}
    </div>
  );
}
