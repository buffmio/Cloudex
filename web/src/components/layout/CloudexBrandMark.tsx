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
