export interface CloudexBrandMarkProps {
  size?: 'sm' | 'md';
  className?: string;
}

const CONTAINER_SIZE_CLASSES = {
  sm: 'w-6 h-6 rounded-[6px]',
  md: 'w-8 h-8 rounded-[8px]',
} as const;

const ICON_SIZES = {
  sm: 14,
  md: 18,
} as const;

/**
 * Flat monochrome hexagonal Cloudex brand icon block shared across Sidebar and Login/Setup screens.
 */
export function CloudexBrandMark({ size = 'sm', className = '' }: CloudexBrandMarkProps) {
  const iconSize = ICON_SIZES[size];

  return (
    <div
      data-brand-mark=""
      data-size={size}
      className={[
        CONTAINER_SIZE_CLASSES[size],
        'bg-[var(--color-ink)] text-[var(--color-surface)] inline-flex items-center justify-center shrink-0',
        className,
      ]
        .filter(Boolean)
        .join(' ')}
    >
      <svg
        width={iconSize}
        height={iconSize}
        viewBox="0 0 24 24"
        fill="none"
        stroke="currentColor"
        strokeWidth="1.75"
        strokeLinecap="round"
        strokeLinejoin="round"
        aria-hidden="true"
      >
        <path d="M12 3 4 7.5v9L12 21l8-4.5v-9L12 3Z" />
        <path d="M12 12 20 7.5" />
        <path d="M12 12v9" />
        <path d="M12 12 4 7.5" />
      </svg>
    </div>
  );
}
