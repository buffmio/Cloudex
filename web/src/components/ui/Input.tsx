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

import type { LucideIcon } from 'lucide-react';
import {
  forwardRef,
  isValidElement,
  type InputHTMLAttributes,
  type ReactNode,
} from 'react';

export type InputSize = 'sm' | 'md' | 'lg';

export interface InputProps extends Omit<InputHTMLAttributes<HTMLInputElement>, 'size'> {
  size?: InputSize;
  leadingIcon?: ReactNode | LucideIcon;
  wrapperClassName?: string;
}

const SIZE_CLASSES: Record<InputSize, string> = {
  sm: 'h-8 text-[13px]',
  md: 'h-9 text-[13px]',
  lg: 'h-10 text-[13px]',
};

function renderLeadingIcon(leadingIcon: ReactNode | LucideIcon): ReactNode {
  if (leadingIcon === undefined || leadingIcon === null || leadingIcon === false) {
    return null;
  }
  if (isValidElement(leadingIcon)) {
    return leadingIcon;
  }
  if (
    typeof leadingIcon === 'function' ||
    (typeof leadingIcon === 'object' && 'render' in leadingIcon)
  ) {
    const Icon = leadingIcon as LucideIcon;
    return <Icon size={14} strokeWidth={1.5} aria-hidden="true" />;
  }
  return leadingIcon;
}

/**
 * Monochrome Geist text input matching Select & Button height scales.
 */
export const Input = forwardRef<HTMLInputElement, InputProps>(function Input(
  { size = 'md', leadingIcon, wrapperClassName = '', className = '', type = 'text', ...rest },
  ref,
) {
  const iconNode = renderLeadingIcon(leadingIcon);
  const paddingClass = iconNode ? 'pl-8 pr-3' : 'px-3';

  const inputEl = (
    <input
      ref={ref}
      type={type}
      data-size={size}
      className={[
        'rounded-[8px] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-xs)] text-[var(--color-ink)] placeholder:text-[var(--color-ink-muted)] transition-colors duration-150 ease-[var(--ease-out)]',
        'hover:border-[var(--color-border-strong)] focus:border-[var(--color-ink)]',
        'disabled:cursor-not-allowed disabled:bg-[var(--color-surface-subtle)] disabled:text-[var(--color-ink-muted)] disabled:border-[var(--color-border)] disabled:shadow-none disabled:hover:border-[var(--color-border)] disabled:opacity-65',
        SIZE_CLASSES[size],
        paddingClass,
        iconNode ? 'w-full' : '',
        className,
      ]
        .filter(Boolean)
        .join(' ')}
      {...rest}
    />
  );

  if (!iconNode) {
    return inputEl;
  }

  return (
    <div className={['relative flex items-center', wrapperClassName].filter(Boolean).join(' ')}>
      <span
        aria-hidden="true"
        className="pointer-events-none absolute left-2.5 inline-flex items-center justify-center text-[var(--color-ink-muted)]"
      >
        {iconNode}
      </span>
      {inputEl}
    </div>
  );
});
