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
