export type StatusState = 'running' | 'info' | 'warning' | 'danger' | 'stopped';

export interface StatusPillProps {
  state: StatusState;
  label: string;
  className?: string;
}

const CONTAINER_CLASSES: Record<StatusState, string> = {
  running:
    'bg-[var(--color-status-running-bg)] border-[var(--color-status-running-border)] text-[var(--color-status-running)]',
  info: 'bg-[var(--color-status-info-bg)] border-[var(--color-status-info-border)] text-[var(--color-status-info)]',
  warning:
    'bg-[var(--color-status-warning-bg)] border-[var(--color-status-warning-border)] text-[var(--color-status-warning)]',
  danger:
    'bg-[var(--color-status-danger-bg)] border-[var(--color-status-danger-border)] text-[var(--color-status-danger)]',
  stopped:
    'bg-[var(--color-status-stopped-bg)] border-[var(--color-status-stopped-border)] text-[var(--color-status-stopped)]',
};

const DOT_CLASSES: Record<StatusState, string> = {
  running: 'bg-[var(--color-status-running-dot)]',
  info: 'bg-[var(--color-status-info-dot)]',
  warning: 'bg-[var(--color-status-warning-dot)]',
  danger: 'bg-[var(--color-status-danger-dot)]',
  stopped: 'bg-[var(--color-status-stopped-dot)]',
};

/**
 * Semantic 5-state status dot + pill indicator backed by design system CSS variables.
 */
export function StatusPill({ state, label, className = '' }: StatusPillProps) {
  return (
    <span
      data-state={state}
      className={[
        'inline-flex items-center gap-1.5 h-6 px-2 rounded-[6px] border text-[12px] font-medium leading-4 whitespace-nowrap',
        CONTAINER_CLASSES[state],
        className,
      ]
        .filter(Boolean)
        .join(' ')}
    >
      <span
        aria-hidden="true"
        className={`h-1.5 w-1.5 rounded-full shrink-0 ${DOT_CLASSES[state]}`}
      />
      <span>{label}</span>
    </span>
  );
}
