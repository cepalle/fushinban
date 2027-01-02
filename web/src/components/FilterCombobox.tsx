// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useId, useMemo, useRef, useState } from 'react';
import { X } from 'lucide-react';
import {
  filterComboboxOptions,
  filterWhenDone,
  filterWhileTyping,
  highlightMatchSegments,
  matchFilterValue,
} from '../utils/filterValue';
import { t } from '../i18n/i18n';

export interface FilterComboboxProps {
  label: string;
  placeholder: string;
  value: string;
  options: readonly string[];
  onChange: (value: string) => void;
  /** Optional live keystroke callback for server-backed search comboboxes. */
  onInputChange?: (inputText: string) => void;
  /** When true, suppresses "not in configuration" warning and shows loading feedback in the listbox. */
  loading?: boolean;
  className?: string;
  ariaLabel?: string;
  id?: string;
  disabled?: boolean;
  emptyLabel?: string;
}

/**
 * Theme-aware WAI-ARIA combobox for filtering by a configured name (realm, hostgroup,
 * servicegroup, host, etc.). Shows all options on focus before editing, filters as the user
 * types, keeps keyboard-active options scrolled into view, preserves focus while dragging
 * the listbox scrollbar, handles Escape cleanly inside modals, and supports match highlighting.
 */
export const FilterCombobox: React.FC<FilterComboboxProps> = ({
  label,
  placeholder,
  value,
  options,
  onChange,
  onInputChange,
  loading = false,
  className = 'w-36',
  ariaLabel,
  id,
  disabled = false,
  emptyLabel,
}) => {
  const listboxId = useId();
  const rootRef = useRef<HTMLDivElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  const optionRefs = useRef<Array<HTMLLIElement | null>>([]);
  const keyboardNavRef = useRef(false);

  // What is being typed, until it stands for a filter. Any other change of the filter replaces it.
  const [draft, setDraft] = useState<{ text: string; over: string } | null>(null);
  const [open, setOpen] = useState(false);
  const [typing, setTyping] = useState(false);
  const [rawActiveIndex, setRawActiveIndex] = useState(-1);

  const text = draft !== null && draft.over === value ? draft.text : value;
  const accessibleLabel = ariaLabel ?? label;

  const unknown =
    !loading &&
    draft === null &&
    value.trim() !== '' &&
    options.length > 0 &&
    matchFilterValue(value, options) === undefined;

  const hasCombobox = options.length > 0 || onInputChange !== undefined;
  const filterQuery = typing ? text : '';
  const filtered = useMemo(
    () => filterComboboxOptions(options, filterQuery),
    [options, filterQuery],
  );
  const showPopover = open && !disabled && hasCombobox;
  const activeIndex =
    rawActiveIndex >= 0 && rawActiveIndex < filtered.length ? rawActiveIndex : -1;
  const activeOptionId =
    showPopover && activeIndex >= 0 ? `${listboxId}-opt-${activeIndex}` : undefined;

  const finish = () => {
    if (draft === null) return;
    const next = filterWhenDone(text, options);
    setDraft(null);
    onInputChange?.(next);
    if (next !== value) onChange(next);
  };

  const commitOption = (option: string) => {
    setDraft(null);
    setOpen(false);
    setTyping(false);
    setRawActiveIndex(-1);
    onInputChange?.(option);
    if (option !== value) onChange(option);
  };

  const handleClear = () => {
    setDraft(null);
    setOpen(false);
    setTyping(false);
    setRawActiveIndex(-1);
    onInputChange?.('');
    if (value !== '') onChange('');
    inputRef.current?.focus();
  };

  useEffect(() => {
    if (!open) return;
    const onPointerDown = (e: PointerEvent) => {
      if (e.target instanceof Node && !rootRef.current?.contains(e.target)) {
        setOpen(false);
        setTyping(false);
        setRawActiveIndex(-1);
      }
    };
    document.addEventListener('pointerdown', onPointerDown);
    return () => document.removeEventListener('pointerdown', onPointerDown);
  }, [open]);

  useEffect(() => {
    if (!showPopover || activeIndex < 0 || !keyboardNavRef.current) return;
    keyboardNavRef.current = false;
    const el = optionRefs.current[activeIndex];
    if (el && typeof el.scrollIntoView === 'function') {
      el.scrollIntoView({ block: 'nearest' });
    }
  }, [showPopover, activeIndex]);

  return (
    <div ref={rootRef} className={`relative ${className}`}>
      <input
        ref={inputRef}
        id={id}
        type="search"
        role={hasCombobox ? 'combobox' : undefined}
        aria-label={accessibleLabel}
        aria-autocomplete={hasCombobox ? 'list' : undefined}
        aria-expanded={hasCombobox ? showPopover : undefined}
        aria-controls={showPopover ? listboxId : undefined}
        aria-activedescendant={activeOptionId}
        aria-invalid={unknown || undefined}
        title={unknown ? t('"{value}" is not in the configuration', { value }) : undefined}
        value={text}
        placeholder={placeholder}
        disabled={disabled}
        autoComplete="off"
        onFocus={() => {
          setTyping(false);
          if (hasCombobox) setOpen(true);
        }}
        onClick={() => {
          if (hasCombobox && !open) {
            setTyping(false);
            setOpen(true);
          }
        }}
        onChange={(e) => {
          const typed = e.target.value;
          setTyping(true);
          if (hasCombobox) setOpen(true);
          setRawActiveIndex(-1);
          onInputChange?.(typed);
          const next = filterWhileTyping(typed, options);
          if (next === undefined) {
            setDraft({ text: typed, over: value });
            return;
          }
          setDraft(null);
          if (next !== value) onChange(next);
        }}
        onBlur={(e) => {
          if (e.relatedTarget instanceof Node && rootRef.current?.contains(e.relatedTarget)) {
            return;
          }
          setOpen(false);
          setTyping(false);
          setRawActiveIndex(-1);
          finish();
        }}
        onKeyDown={(e) => {
          if (e.key === 'ArrowDown') {
            if (!hasCombobox) return;
            e.preventDefault();
            keyboardNavRef.current = true;
            if (!open) {
              setOpen(true);
              setRawActiveIndex(filtered.length > 0 ? 0 : -1);
            } else if (filtered.length > 0) {
              setRawActiveIndex((prev) => (prev < 0 ? 0 : (prev + 1) % filtered.length));
            }
            return;
          }
          if (e.key === 'ArrowUp') {
            if (!hasCombobox) return;
            e.preventDefault();
            keyboardNavRef.current = true;
            if (!open) {
              setOpen(true);
              setRawActiveIndex(filtered.length > 0 ? filtered.length - 1 : -1);
            } else if (filtered.length > 0) {
              setRawActiveIndex((prev) =>
                prev <= 0 ? filtered.length - 1 : prev - 1,
              );
            }
            return;
          }
          if (e.key === 'Escape') {
            e.preventDefault();
            e.stopPropagation();
            if (showPopover) {
              setOpen(false);
              setTyping(false);
              setRawActiveIndex(-1);
              return;
            }
            inputRef.current?.blur();
            return;
          }
          if (e.key === 'Enter') {
            if (showPopover && activeIndex >= 0) {
              const picked = filtered[activeIndex];
              if (picked !== undefined) {
                e.preventDefault();
                commitOption(picked);
                return;
              }
            }
            setOpen(false);
            setTyping(false);
            setRawActiveIndex(-1);
            finish();
          }
        }}
        className={`h-8 w-full rounded-lg border bg-slate-50 pl-3 font-mono text-xs placeholder:font-sans focus:border-sky-500 focus:outline-none focus-visible:ring-1 focus-visible:ring-sky-500 disabled:opacity-50 dark:bg-slate-950 [&::-webkit-search-cancel-button]:appearance-none ${
          text.length > 0 && !disabled ? 'pr-7' : 'pr-3'
        } ${unknown ? 'border-amber-500' : 'border-slate-300 dark:border-slate-700'}`}
      />

      {text.length > 0 && !disabled && (
        <button
          type="button"
          tabIndex={-1}
          aria-label={t('Clear {label}', { label: accessibleLabel })}
          onMouseDown={(e) => e.preventDefault()}
          onClick={handleClear}
          className="absolute right-1.5 top-1/2 -translate-y-1/2 rounded p-0.5 text-slate-400 hover:bg-slate-200/80 hover:text-slate-700 dark:hover:bg-slate-800 dark:hover:text-slate-200"
        >
          <X className="h-3.5 w-3.5" aria-hidden="true" />
        </button>
      )}

      {showPopover && (
        <ul
          id={listboxId}
          role="listbox"
          aria-label={accessibleLabel}
          onMouseDown={(e) => e.preventDefault()}
          className="absolute left-0 right-0 z-40 mt-1 max-h-56 min-w-full overflow-y-auto rounded-xl border border-slate-200 bg-white p-1 text-xs shadow-xl dark:border-slate-700 dark:bg-slate-900"
        >
          {loading && filtered.length === 0 ? (
            <li
              role="presentation"
              className="px-2.5 py-2 text-center font-sans text-slate-500 dark:text-slate-400"
            >
              {t('Loading…')}
            </li>
          ) : filtered.length === 0 ? (
            <li
              role="presentation"
              className="px-2.5 py-2 text-center font-sans text-slate-500 dark:text-slate-400"
            >
              {emptyLabel ?? t('No matches')}
            </li>
          ) : (
            filtered.map((option, idx) => {
              const isSelected = option === value;
              const isActive = idx === activeIndex;
              const segments = highlightMatchSegments(option, filterQuery);
              return (
                <li
                  key={option}
                  ref={(el) => {
                    optionRefs.current[idx] = el;
                  }}
                  id={`${listboxId}-opt-${idx}`}
                  role="option"
                  aria-label={option}
                  aria-selected={isSelected}
                  onMouseDown={(e) => e.preventDefault()}
                  onMouseEnter={() => setRawActiveIndex(idx)}
                  onClick={() => commitOption(option)}
                  className={`cursor-pointer truncate rounded-lg px-2.5 py-1.5 font-mono transition-colors ${
                    isActive
                      ? 'bg-sky-500/15 text-sky-900 dark:bg-sky-500/20 dark:text-sky-200'
                      : isSelected
                        ? 'font-semibold text-sky-700 hover:bg-slate-100 dark:text-sky-300 dark:hover:bg-slate-800'
                        : 'text-slate-800 hover:bg-slate-100 dark:text-slate-200 dark:hover:bg-slate-800'
                  }`}
                >
                  {segments.map((seg, segIdx) =>
                    seg.match ? (
                      <mark
                        key={segIdx}
                        className="rounded-xs bg-sky-500/20 px-0.5 text-sky-900 dark:bg-sky-400/25 dark:text-sky-100"
                      >
                        {seg.text}
                      </mark>
                    ) : (
                      <span key={segIdx}>{seg.text}</span>
                    ),
                  )}
                </li>
              );
            })
          )}
        </ul>
      )}
    </div>
  );
};
