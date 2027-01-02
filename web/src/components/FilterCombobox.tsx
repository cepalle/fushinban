// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useId, useState } from 'react';
import { filterWhenDone, filterWhileTyping, matchFilterValue } from '../utils/filterValue';
import { t } from '../i18n/i18n';

interface Props {
  label: string;
  placeholder: string;
  value: string;
  options: readonly string[];
  onChange: (value: string) => void;
  className?: string;
}

/** A filter on a whole name, such as a realm: type to narrow the suggestions, or pick one. */
export const FilterCombobox: React.FC<Props> = ({
  label,
  placeholder,
  value,
  options,
  onChange,
  className = 'w-36',
}) => {
  const listId = useId();
  // What is being typed, until it stands for a filter. Any other change of the filter replaces it.
  const [draft, setDraft] = useState<{ text: string; over: string } | null>(null);
  const text = draft !== null && draft.over === value ? draft.text : value;
  const unknown =
    draft === null &&
    value.trim() !== '' &&
    options.length > 0 &&
    matchFilterValue(value, options) === undefined;

  const finish = () => {
    if (draft === null) return;
    const next = filterWhenDone(text, options);
    setDraft(null);
    if (next !== value) onChange(next);
  };

  return (
    <>
      <input
        type="search"
        list={options.length > 0 ? listId : undefined}
        aria-label={label}
        aria-invalid={unknown || undefined}
        title={unknown ? t('"{value}" is not in the configuration', { value }) : undefined}
        value={text}
        placeholder={placeholder}
        autoComplete="off"
        onChange={(e) => {
          const typed = e.target.value;
          const next = filterWhileTyping(typed, options);
          if (next === undefined) {
            setDraft({ text: typed, over: value });
            return;
          }
          setDraft(null);
          if (next !== value) onChange(next);
        }}
        onBlur={finish}
        onKeyDown={(e) => {
          if (e.key === 'Enter') finish();
        }}
        className={`${className} rounded-lg border bg-slate-50 px-3 py-1.5 font-mono text-xs placeholder:font-sans focus:outline-none focus-visible:ring-1 focus-visible:ring-sky-500 dark:bg-slate-950 ${
          unknown ? 'border-amber-500' : 'border-slate-300 dark:border-slate-700'
        }`}
      />
      {options.length > 0 && (
        <datalist id={listId}>
          {options.map((name) => (
            <option key={name} value={name} />
          ))}
        </datalist>
      )}
    </>
  );
};
