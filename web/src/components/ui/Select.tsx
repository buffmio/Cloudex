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

import { Check, ChevronDown, Search } from 'lucide-react';
import {
  type CSSProperties,
  type KeyboardEvent,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react';
import { createPortal } from 'react-dom';
import { isImeComposing } from '../../lib/keyboard';

export interface SelectOption {
  value: string;
  label: string;
  description?: string;
  disabled?: boolean;
}

export type SelectSize = 'xs' | 'sm' | 'md';

export interface SelectProps {
  value: string;
  onChange: (value: string) => void;
  options: SelectOption[];
  placeholder?: string;
  disabled?: boolean;
  ariaLabel?: string;
  id?: string;
  size?: SelectSize;
  mono?: boolean;
  searchable?: boolean;
  searchPlaceholder?: string;
  className?: string;
  emptyText?: string;
}

const SIZE_CLASSES: Record<SelectSize, string> = {
  xs: 'h-7 px-2 text-[12px] rounded-[6px]',
  sm: 'h-8 px-3 text-[13px] rounded-[8px]',
  md: 'h-9 px-3 text-[13px] rounded-[8px]',
};

/**
 * Monochrome Geist custom Select dropdown backed by Cloudex design tokens.
 * Renders options via portal to avoid clipping inside modals, drawers, and scroll containers.
 */
export function Select({
  value,
  onChange,
  options,
  placeholder = '请选择',
  disabled = false,
  ariaLabel,
  id,
  size = 'md',
  mono = false,
  searchable,
  searchPlaceholder = '搜索',
  className = '',
  emptyText = '无匹配选项',
}: SelectProps) {
  const [open, setOpen] = useState(false);
  const [search, setSearch] = useState('');
  const [activeIndex, setActiveIndex] = useState(-1);
  const [menuStyle, setMenuStyle] = useState<CSSProperties>({
    position: 'fixed',
    top: 0,
    left: 0,
    minWidth: 160,
    maxWidth: 480,
  });

  const listboxId = useId();
  const triggerRef = useRef<HTMLButtonElement>(null);
  const menuRef = useRef<HTMLDivElement>(null);
  const searchInputRef = useRef<HTMLInputElement>(null);
  const optionRefs = useRef<Array<HTMLButtonElement | null>>([]);

  const isSearchable = searchable ?? options.length > 10;

  const selectedOption = useMemo(
    () => options.find((opt) => opt.value === value),
    [options, value],
  );

  const filteredOptions = useMemo(() => {
    if (!isSearchable) {
      return options;
    }
    const q = search.trim().toLowerCase();
    if (!q) {
      return options;
    }
    return options.filter(
      (opt) =>
        opt.label.toLowerCase().includes(q) ||
        opt.value.toLowerCase().includes(q) ||
        (opt.description?.toLowerCase().includes(q) ?? false),
    );
  }, [isSearchable, options, search]);

  const findNextEnabledIndex = useCallback(
    (startIndex: number, direction: 1 | -1): number => {
      if (filteredOptions.length === 0) {
        return -1;
      }
      for (let step = 0; step < filteredOptions.length; step += 1) {
        const idx =
          (startIndex + direction * step + filteredOptions.length) % filteredOptions.length;
        if (!filteredOptions[idx].disabled) {
          return idx;
        }
      }
      return -1;
    },
    [filteredOptions],
  );

  const updateMenuPosition = useCallback(() => {
    const trigger = triggerRef.current;
    if (!trigger) {
      return;
    }
    const rect = trigger.getBoundingClientRect();
    const viewportW = window.innerWidth || 1280;
    const viewportH = window.innerHeight || 800;
    const minWidth = Math.max(rect.width, 160);
    const maxWidth = Math.min(480, Math.max(160, viewportW - 16));
    const estHeight = Math.min(
      320,
      (isSearchable ? 44 : 0) + Math.max(filteredOptions.length, 1) * 34 + 12,
    );
    const spaceBelow = Math.max(0, viewportH - rect.bottom - 12);
    const spaceAbove = Math.max(0, rect.top - 12);
    const openUpward = spaceBelow < Math.min(estHeight, 220) && spaceAbove > spaceBelow;
    const availableSpace = openUpward ? spaceAbove : spaceBelow;
    const maxHeight = Math.max(120, Math.min(320, availableSpace));
    const measuredWidth = menuRef.current?.getBoundingClientRect().width ?? 0;
    const effectiveWidth = Math.min(
      maxWidth,
      Math.max(minWidth, measuredWidth > 0 ? measuredWidth : minWidth),
    );
    const left = Math.max(8, Math.min(rect.left, viewportW - effectiveWidth - 8));

    const nextStyle: CSSProperties = openUpward
      ? {
          position: 'fixed',
          bottom: Math.max(8, viewportH - rect.top + 4),
          left,
          minWidth,
          maxWidth,
          maxHeight,
        }
      : {
          position: 'fixed',
          top: Math.max(8, Math.min(viewportH - 48, rect.bottom + 4)),
          left,
          minWidth,
          maxWidth,
          maxHeight,
        };

    setMenuStyle((prev) => {
      if (
        prev.top === nextStyle.top &&
        prev.bottom === nextStyle.bottom &&
        prev.left === nextStyle.left &&
        prev.minWidth === nextStyle.minWidth &&
        prev.maxWidth === nextStyle.maxWidth &&
        prev.maxHeight === nextStyle.maxHeight
      ) {
        return prev;
      }
      return nextStyle;
    });
  }, [filteredOptions.length, isSearchable]);

  const openMenu = useCallback(() => {
    if (disabled) {
      return;
    }
    setSearch('');
    const selectedIdx = options.findIndex((opt) => opt.value === value && !opt.disabled);
    if (selectedIdx >= 0) {
      setActiveIndex(selectedIdx);
    } else {
      setActiveIndex(options.findIndex((opt) => !opt.disabled));
    }
    setOpen(true);
  }, [disabled, options, value]);

  const closeMenu = useCallback((returnFocus = false) => {
    setOpen(false);
    setSearch('');
    if (returnFocus) {
      triggerRef.current?.focus();
    }
  }, []);

  const handleSelectOption = useCallback(
    (opt: SelectOption) => {
      if (opt.disabled) {
        return;
      }
      if (opt.value !== value) {
        onChange(opt.value);
      }
      closeMenu(true);
    },
    [closeMenu, onChange, value],
  );

  useEffect(() => {
    if (disabled && open) {
      setOpen(false);
    }
  }, [disabled, open]);

  useLayoutEffect(() => {
    if (!open) {
      return;
    }
    updateMenuPosition();
    const rafId = window.requestAnimationFrame(() => {
      updateMenuPosition();
    });
    return () => {
      window.cancelAnimationFrame(rafId);
    };
  }, [open, updateMenuPosition]);

  useEffect(() => {
    if (!open) {
      return;
    }
    if (isSearchable) {
      searchInputRef.current?.focus();
    }
  }, [open, isSearchable]);

  useEffect(() => {
    if (!open) {
      return;
    }
    const handleMouseDown = (event: MouseEvent) => {
      const target = event.target as Node | null;
      if (!target) {
        return;
      }
      if (triggerRef.current?.contains(target) || menuRef.current?.contains(target)) {
        return;
      }
      closeMenu(false);
    };
    const handleResize = () => {
      closeMenu(false);
    };
    const handleScroll = (event: Event) => {
      const target = event.target as Node | null;
      if (target && menuRef.current?.contains(target)) {
        return;
      }
      updateMenuPosition();
    };
    document.addEventListener('mousedown', handleMouseDown);
    window.addEventListener('resize', handleResize);
    window.addEventListener('scroll', handleScroll, true);
    return () => {
      document.removeEventListener('mousedown', handleMouseDown);
      window.removeEventListener('resize', handleResize);
      window.removeEventListener('scroll', handleScroll, true);
    };
  }, [closeMenu, open, updateMenuPosition]);

  useEffect(() => {
    if (!open) {
      return;
    }
    if (filteredOptions.length === 0) {
      setActiveIndex(-1);
      return;
    }
    setActiveIndex((prev) => {
      if (prev >= 0 && prev < filteredOptions.length && !filteredOptions[prev].disabled) {
        return prev;
      }
      const selectedIdx = filteredOptions.findIndex((opt) => opt.value === value && !opt.disabled);
      if (selectedIdx >= 0) {
        return selectedIdx;
      }
      return filteredOptions.findIndex((opt) => !opt.disabled);
    });
  }, [filteredOptions, open, value]);

  useEffect(() => {
    if (!open || activeIndex < 0) {
      return;
    }
    optionRefs.current[activeIndex]?.scrollIntoView?.({ block: 'nearest' });
  }, [activeIndex, open]);

  const handleKeyDown = (event: KeyboardEvent<HTMLElement>, fromSearch = false) => {
    if (disabled) {
      return;
    }
    switch (event.key) {
      case 'ArrowDown': {
        event.preventDefault();
        if (!open) {
          openMenu();
          return;
        }
        const nextIdx =
          activeIndex < 0
            ? findNextEnabledIndex(0, 1)
            : findNextEnabledIndex(activeIndex + 1, 1);
        setActiveIndex(nextIdx);
        break;
      }
      case 'ArrowUp': {
        event.preventDefault();
        if (!open) {
          openMenu();
          return;
        }
        const prevIdx =
          activeIndex < 0
            ? findNextEnabledIndex(filteredOptions.length - 1, -1)
            : findNextEnabledIndex(activeIndex - 1, -1);
        setActiveIndex(prevIdx);
        break;
      }
      case 'Home': {
        if (!open || fromSearch) {
          return;
        }
        event.preventDefault();
        setActiveIndex(findNextEnabledIndex(0, 1));
        break;
      }
      case 'End': {
        if (!open || fromSearch) {
          return;
        }
        event.preventDefault();
        setActiveIndex(findNextEnabledIndex(filteredOptions.length - 1, -1));
        break;
      }
      case 'Enter': {
        if (isImeComposing(event)) {
          return;
        }
        event.preventDefault();
        if (!open) {
          openMenu();
          return;
        }
        if (activeIndex >= 0 && activeIndex < filteredOptions.length) {
          handleSelectOption(filteredOptions[activeIndex]);
        }
        break;
      }
      case ' ': {
        if (fromSearch) {
          return;
        }
        event.preventDefault();
        if (!open) {
          openMenu();
          return;
        }
        if (activeIndex >= 0 && activeIndex < filteredOptions.length) {
          handleSelectOption(filteredOptions[activeIndex]);
        }
        break;
      }
      case 'Escape': {
        if (isImeComposing(event)) {
          return;
        }
        if (!open) {
          return;
        }
        event.preventDefault();
        event.stopPropagation();
        event.nativeEvent.stopPropagation();
        closeMenu(true);
        break;
      }
      case 'Tab': {
        if (open) {
          closeMenu(false);
        }
        break;
      }
      default:
        break;
    }
  };

  const displayLabel = selectedOption ? selectedOption.label : value || placeholder;
  const isPlaceholder = !selectedOption && !value;
  const activeOptionId =
    open && activeIndex >= 0 && activeIndex < filteredOptions.length
      ? `${listboxId}-option-${activeIndex}`
      : undefined;

  const menuNode = open
    ? createPortal(
        <div
          ref={menuRef}
          style={menuStyle}
          onClick={(e) => e.stopPropagation()}
          onMouseDown={(e) => e.stopPropagation()}
          className="cloudex-overlay-enter z-[120] flex flex-col rounded-[10px] border border-[var(--color-border)] bg-[var(--color-surface)] py-1 shadow-[var(--shadow-md)]"
        >
          {isSearchable && (
            <div className="shrink-0 border-b border-[var(--color-border)] px-2 pb-1.5 pt-1">
              <div className="relative flex items-center">
                <Search
                  size={14}
                  strokeWidth={1.5}
                  className="pointer-events-none absolute left-2 text-[var(--color-ink-muted)]"
                  aria-hidden="true"
                />
                <input
                  ref={searchInputRef}
                  type="text"
                  value={search}
                  onChange={(e) => setSearch(e.target.value)}
                  onKeyDown={(e) => handleKeyDown(e, true)}
                  placeholder={searchPlaceholder}
                  aria-label={searchPlaceholder}
                  aria-controls={listboxId}
                  aria-autocomplete="list"
                  aria-activedescendant={activeOptionId}
                  className="h-7 w-full rounded-[6px] border border-[var(--color-border)] bg-[var(--color-ground)] pl-7 pr-2 text-[12px] text-[var(--color-ink)] placeholder:text-[var(--color-ink-muted)] focus:border-[var(--color-ink)] focus:bg-[var(--color-surface)]"
                />
              </div>
            </div>
          )}

          <div
            id={listboxId}
            role="listbox"
            aria-label={ariaLabel}
            className="min-h-0 flex-1 max-h-[260px] overflow-y-auto overscroll-contain px-1 py-0.5"
          >
            {filteredOptions.length === 0 ? (
              <div className="px-2.5 py-2 text-center text-[12px] text-[var(--color-ink-muted)]">
                {emptyText}
              </div>
            ) : (
              filteredOptions.map((opt, idx) => {
                const isSelected = opt.value === value;
                const isActive = idx === activeIndex;
                return (
                  <button
                    key={opt.value}
                    id={`${listboxId}-option-${idx}`}
                    ref={(el) => {
                      optionRefs.current[idx] = el;
                    }}
                    type="button"
                    role="option"
                    tabIndex={-1}
                    aria-selected={isSelected}
                    disabled={opt.disabled}
                    onMouseEnter={() => {
                      if (!opt.disabled) {
                        setActiveIndex(idx);
                      }
                    }}
                    onClick={(e) => {
                      e.preventDefault();
                      e.stopPropagation();
                      handleSelectOption(opt);
                    }}
                    className={[
                      'flex w-full items-center justify-between gap-2 rounded-[6px] px-2.5 py-1.5 text-left text-[13px] transition-colors duration-150 ease-[var(--ease-out)]',
                      opt.disabled
                        ? 'cursor-not-allowed text-[var(--color-ink-muted)] opacity-50'
                        : isActive
                          ? 'cursor-pointer bg-[var(--color-surface-subtle)] text-[var(--color-ink)]'
                          : 'cursor-pointer text-[var(--color-ink-secondary)] hover:bg-[var(--color-surface-subtle)] hover:text-[var(--color-ink)]',
                      isSelected ? 'font-medium text-[var(--color-ink)]' : '',
                    ]
                      .filter(Boolean)
                      .join(' ')}
                  >
                    <span className="min-w-0 flex-1">
                      <span
                        className={['block truncate', mono ? 'font-mono text-[12px]' : '']
                          .filter(Boolean)
                          .join(' ')}
                        title={opt.label}
                      >
                        {opt.label}
                      </span>
                      {opt.description && (
                        <span
                          className="mt-0.5 block truncate font-mono text-[11px] font-normal text-[var(--color-ink-muted)]"
                          title={opt.description}
                        >
                          {opt.description}
                        </span>
                      )}
                    </span>
                    {isSelected && (
                      <Check
                        size={14}
                        strokeWidth={1.5}
                        className="shrink-0 text-[var(--color-ink)]"
                        aria-hidden="true"
                      />
                    )}
                  </button>
                );
              })
            )}
          </div>
        </div>,
        document.body,
      )
    : null;

  return (
    <>
      <button
        ref={triggerRef}
        id={id}
        type="button"
        role="combobox"
        aria-haspopup="listbox"
        aria-expanded={open}
        aria-controls={open ? listboxId : undefined}
        aria-activedescendant={activeOptionId}
        aria-label={ariaLabel}
        disabled={disabled}
        onClick={(e) => {
          e.preventDefault();
          if (open) {
            closeMenu(false);
          } else {
            openMenu();
          }
        }}
        onKeyDown={(e) => handleKeyDown(e, false)}
        className={[
          'inline-flex items-center justify-between gap-2 border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-xs)] text-left transition-colors duration-150 ease-[var(--ease-out)]',
          'hover:border-[var(--color-border-strong)] focus:border-[var(--color-ink)] focus-visible:outline-2 focus-visible:outline-[var(--color-ink)] focus-visible:outline-offset-2',
          'disabled:cursor-not-allowed disabled:bg-[var(--color-surface-subtle)] disabled:opacity-55 disabled:shadow-none disabled:hover:border-[var(--color-border)]',
          SIZE_CLASSES[size],
          mono ? 'font-mono' : '',
          className,
        ]
          .filter(Boolean)
          .join(' ')}
      >
        <span
          className={[
            'min-w-0 flex-1 truncate text-left',
            isPlaceholder ? 'text-[var(--color-ink-muted)]' : 'text-[var(--color-ink)]',
          ].join(' ')}
          title={displayLabel}
        >
          {displayLabel}
        </span>
        <ChevronDown
          size={14}
          strokeWidth={1.5}
          className={[
            'shrink-0 text-[var(--color-ink-muted)] transition-transform duration-150 ease-[var(--ease-out)] motion-reduce:transition-none',
            open ? 'rotate-180' : '',
          ].join(' ')}
          aria-hidden="true"
        />
      </button>
      {menuNode}
    </>
  );
}
