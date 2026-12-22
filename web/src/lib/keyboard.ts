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

import { useEffect, useRef, type KeyboardEvent as ReactKeyboardEvent, type RefObject } from 'react';

type KeyboardLikeEvent =
  | Pick<KeyboardEvent, 'isComposing' | 'keyCode'>
  | { nativeEvent?: Pick<KeyboardEvent, 'isComposing' | 'keyCode'> };

/**
 * Returns true while a CJK/IME composition session is active (including Safari
 * WebKit keyCode 229 fallback), so custom Enter/Escape handlers do not submit
 * or dismiss prematurely during candidate confirmation.
 */
export function isImeComposing(event: KeyboardLikeEvent): boolean {
  const native =
    'nativeEvent' in event && event.nativeEvent
      ? event.nativeEvent
      : (event as Pick<KeyboardEvent, 'isComposing' | 'keyCode'>);
  return Boolean(native.isComposing || native.keyCode === 229);
}

/**
 * Implements WAI-ARIA horizontal tablist keyboard navigation (ArrowLeft,
 * ArrowRight, Home, End) with roving focus across `[role="tab"]` buttons.
 */
export function handleTabListKeyDown<T extends string>(
  event: ReactKeyboardEvent<HTMLElement>,
  values: readonly T[],
  currentValue: T,
  onChange: (next: T) => void,
): void {
  if (isImeComposing(event) || values.length === 0) {
    return;
  }
  const currentIndex = Math.max(0, values.indexOf(currentValue));
  let nextIndex = -1;
  switch (event.key) {
    case 'ArrowRight':
      nextIndex = (currentIndex + 1) % values.length;
      break;
    case 'ArrowLeft':
      nextIndex = (currentIndex - 1 + values.length) % values.length;
      break;
    case 'Home':
      nextIndex = 0;
      break;
    case 'End':
      nextIndex = values.length - 1;
      break;
    default:
      return;
  }
  event.preventDefault();
  const nextValue = values[nextIndex];
  if (nextValue !== currentValue) {
    onChange(nextValue);
  }
  const tablist = event.currentTarget.closest('[role="tablist"]');
  if (tablist) {
    const tabs = Array.from(tablist.querySelectorAll<HTMLElement>('[role="tab"]:not([disabled])'));
    tabs[nextIndex]?.focus();
  }
}

const FOCUSABLE_SELECTOR = [
  'a[href]',
  'button:not([disabled])',
  'input:not([disabled]):not([type="hidden"])',
  'select:not([disabled])',
  'textarea:not([disabled])',
  '[tabindex]:not([tabindex="-1"])',
].join(', ');

const activeDialogStack: symbol[] = [];

function getFocusableElements(container: HTMLElement): HTMLElement[] {
  return Array.from(container.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR)).filter(
    (el) => !el.hasAttribute('disabled') && el.getAttribute('aria-hidden') !== 'true',
  );
}

export interface UseDialogFocusOptions {
  initialFocusRef?: RefObject<HTMLElement | null>;
  onEscape?: () => void;
}

/**
 * Manages modal dialog focus lifecycle:
 * - Saves trigger focus on open and restores it on close/unmount
 * - Moves focus into the dialog (preferring `initialFocusRef`, else first focusable or dialog itself)
 * - Traps Tab / Shift+Tab within the dialog
 * - Ensures Escape only dismisses the topmost dialog in a stacked overlay (skipping IME composition)
 */
export function useDialogFocus(
  open: boolean,
  dialogRef: RefObject<HTMLElement | null>,
  options: UseDialogFocusOptions = {},
): void {
  const onEscapeRef = useRef(options.onEscape);
  onEscapeRef.current = options.onEscape;
  const initialFocusRef = options.initialFocusRef;

  useEffect(() => {
    if (!open) return;

    const token = Symbol('dialog');
    activeDialogStack.push(token);
    const previousActive =
      document.activeElement instanceof HTMLElement ? document.activeElement : null;

    let cancelled = false;
    queueMicrotask(() => {
      if (cancelled) return;
      const dialog = dialogRef.current;
      if (!dialog) return;
      const preferred = initialFocusRef?.current;
      if (preferred && dialog.contains(preferred) && !preferred.hasAttribute('disabled')) {
        preferred.focus();
        return;
      }
      if (document.activeElement && dialog.contains(document.activeElement)) {
        return;
      }
      const focusables = getFocusableElements(dialog);
      if (focusables.length > 0) {
        focusables[0].focus();
      } else {
        dialog.focus();
      }
    });

    const handleKeyDown = (event: KeyboardEvent) => {
      if (activeDialogStack[activeDialogStack.length - 1] !== token) {
        return;
      }
      if (event.key === 'Escape') {
        if (isImeComposing(event)) return;
        if (onEscapeRef.current) {
          event.preventDefault();
          event.stopPropagation();
          onEscapeRef.current();
        }
        return;
      }
      if (event.key !== 'Tab') return;
      const dialog = dialogRef.current;
      if (!dialog) return;
      const focusables = getFocusableElements(dialog);
      if (focusables.length === 0) {
        event.preventDefault();
        dialog.focus();
        return;
      }
      const first = focusables[0];
      const last = focusables[focusables.length - 1];
      const active = document.activeElement as HTMLElement | null;
      if (event.shiftKey) {
        if (!active || active === first || !dialog.contains(active)) {
          event.preventDefault();
          last.focus();
        }
      } else if (!active || active === last || !dialog.contains(active)) {
        event.preventDefault();
        first.focus();
      }
    };

    window.addEventListener('keydown', handleKeyDown, true);
    return () => {
      cancelled = true;
      window.removeEventListener('keydown', handleKeyDown, true);
      const idx = activeDialogStack.lastIndexOf(token);
      if (idx !== -1) {
        activeDialogStack.splice(idx, 1);
      }
      if (previousActive && previousActive.isConnected) {
        previousActive.focus();
      }
    };
  }, [open, dialogRef, initialFocusRef]);
}
