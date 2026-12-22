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

import { Plus, Trash2, X } from 'lucide-react';
import { useEffect, useId, useRef, useState, type FormEvent } from 'react';
import { useDialogFocus } from '../../lib/keyboard';
import { Button } from '../ui/Button';
import { Input } from '../ui/Input';

export interface BatchTagModalProps {
  open: boolean;
  selectedCount: number;
  isSubmitting?: boolean;
  errorMessage?: string | null;
  onClose: () => void;
  onSubmit: (payload: { tags: Record<string, string>; replace: boolean }) => Promise<void> | void;
}

interface TagDraftRow {
  id: number;
  key: string;
  value: string;
}

/**
 * Monochrome obsidian dialog for applying batch tags to selected VMs via POST /api/v1/vms/batch.
 */
export function BatchTagModal({
  open,
  selectedCount,
  isSubmitting = false,
  errorMessage = null,
  onClose,
  onSubmit,
}: BatchTagModalProps) {
  const [rows, setRows] = useState<TagDraftRow[]>([{ id: 1, key: '', value: '' }]);
  const [replace, setReplace] = useState(false);
  const [validationError, setValidationError] = useState<string | null>(null);
  const [nextId, setNextId] = useState(2);
  const dialogRef = useRef<HTMLDivElement | null>(null);
  const titleId = useId();

  useEffect(() => {
    if (open) {
      setRows([{ id: 1, key: '', value: '' }]);
      setReplace(false);
      setValidationError(null);
      setNextId(2);
    }
  }, [open]);

  useDialogFocus(open, dialogRef, {
    onEscape: () => {
      if (!isSubmitting) {
        onClose();
      }
    },
  });

  if (!open) {
    return null;
  }

  const addRow = () => {
    setRows((prev) => [...prev, { id: nextId, key: '', value: '' }]);
    setNextId((id) => id + 1);
  };

  const removeRow = (rowId: number) => {
    setRows((prev) => (prev.length <= 1 ? prev : prev.filter((item) => item.id !== rowId)));
  };

  const updateRow = (rowId: number, field: 'key' | 'value', val: string) => {
    setRows((prev) =>
      prev.map((item) => (item.id === rowId ? { ...item, [field]: val } : item)),
    );
  };

  const handleSubmit = async (event: FormEvent) => {
    event.preventDefault();
    if (isSubmitting) return;
    setValidationError(null);

    const tags: Record<string, string> = {};
    for (const row of rows) {
      const k = row.key.trim();
      const v = row.value.trim();
      if (!k && !v) {
        continue;
      }
      if (!k) {
        setValidationError('标签键不能为空');
        return;
      }
      tags[k] = v;
    }

    if (Object.keys(tags).length === 0) {
      setValidationError('请至少填写一组有效标签');
      return;
    }

    await onSubmit({ tags, replace });
  };

  const activeError = validationError ?? errorMessage;

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-[var(--color-ink)]/35 px-4 py-6 overflow-hidden overscroll-contain"
      onMouseDown={(event) => {
        if (event.target === event.currentTarget && !isSubmitting) {
          onClose();
        }
      }}
    >
      <div
        ref={dialogRef}
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        className="cloudex-overlay-enter w-full max-w-[460px] max-h-[90vh] max-h-[90dvh] flex flex-col rounded-[16px] bg-[var(--color-surface)] border border-[var(--color-border)] shadow-[var(--shadow-lg)] overflow-hidden"
      >
        <div className="px-6 py-4 border-b border-[var(--color-border)] flex items-center justify-between gap-3 shrink-0">
          <div>
            <h2 id={titleId} className="text-[15px] font-semibold text-[var(--color-ink)]">
              批量设置标签
            </h2>
            <p className="mt-0.5 text-[12px] text-[var(--color-ink-muted)] tabular-nums">
              已选 {selectedCount} 台云主机
            </p>
          </div>
          <button
            type="button"
            onClick={onClose}
            disabled={isSubmitting}
            aria-label="关闭弹窗"
            className="w-7 h-7 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] disabled:opacity-50"
          >
            <X size={16} strokeWidth={1.5} aria-hidden="true" />
          </button>
        </div>

        <form
          onSubmit={(event) => void handleSubmit(event)}
          className="flex flex-col flex-1 min-h-0"
        >
          <div className="p-6 flex flex-col gap-4 overflow-y-auto overscroll-contain flex-1 min-h-0">
          <div className="flex flex-col gap-2">
            <div className="flex items-center justify-between">
              <span className="text-[12px] font-medium text-[var(--color-ink)]">标签键值</span>
              <Button
                type="button"
                tone="ghost"
                size="sm"
                onClick={addRow}
                disabled={isSubmitting}
              >
                <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
                <span>添加标签</span>
              </Button>
            </div>

            <div className="flex flex-col gap-2 max-h-[220px] overflow-y-auto overscroll-contain p-1 -m-1">
              {rows.map((row, idx) => (
                <div key={row.id} className="flex items-center gap-2">
                  <Input
                    type="text"
                    size="sm"
                    value={row.key}
                    onChange={(event) => updateRow(row.id, 'key', event.target.value)}
                    placeholder="env"
                    aria-label={`标签键 ${idx + 1}`}
                    disabled={isSubmitting}
                    className="flex-1 font-mono"
                  />
                  <span className="text-[12px] text-[var(--color-ink-muted)] font-mono">=</span>
                  <Input
                    type="text"
                    size="sm"
                    value={row.value}
                    onChange={(event) => updateRow(row.id, 'value', event.target.value)}
                    placeholder="prod"
                    aria-label={`标签值 ${idx + 1}`}
                    disabled={isSubmitting}
                    className="flex-1 font-mono"
                  />
                  <button
                    type="button"
                    onClick={() => removeRow(row.id)}
                    disabled={isSubmitting || rows.length <= 1}
                    aria-label={`移除标签行 ${idx + 1}`}
                    className="w-7 h-7 rounded-[6px] inline-flex items-center justify-center text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-status-danger)] disabled:opacity-35 cursor-pointer transition-colors duration-150 ease-[var(--ease-out)]"
                  >
                    <Trash2 size={14} strokeWidth={1.5} aria-hidden="true" />
                  </button>
                </div>
              ))}
            </div>
          </div>

          <label className="flex items-start gap-2 text-[12px] text-[var(--color-ink-secondary)] cursor-pointer select-none">
            <input
              type="checkbox"
              checked={replace}
              onChange={(event) => setReplace(event.target.checked)}
              disabled={isSubmitting}
              className="mt-0.5 h-4 w-4 rounded-[4px] border-[var(--color-border-strong)] accent-[var(--color-ink)]"
            />
            <span>覆盖原有标签（不勾选则增量合并）</span>
          </label>

          {activeError && (
            <div
              role="alert"
              className="rounded-[8px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-3 py-2 text-[12px] text-[var(--color-status-danger)]"
            >
              {activeError}
            </div>
          )}
          </div>

          <div className="px-6 py-4 border-t border-[var(--color-border)] bg-[var(--color-ground)] flex items-center justify-end gap-2 shrink-0">
            <Button tone="secondary" size="md" onClick={onClose} disabled={isSubmitting}>
              取消
            </Button>
            <Button type="submit" tone="primary" size="md" loading={isSubmitting}>
              应用标签
            </Button>
          </div>
        </form>
      </div>
    </div>
  );
}
