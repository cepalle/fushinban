// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { X } from 'lucide-react';
import {
  FIELD_LABELS,
  SELECTION_FIELDS,
  cleanSelection,
  elementLabel,
  type Selection,
  type SelectionField,
} from '../../explore/selection';
import { useFilterValues } from '../../hooks/useFilterValues';
import { t } from '../../i18n/i18n';
import { FilterCombobox } from '../FilterCombobox';

const PICKED = ['realm', 'hostgroup', 'servicegroup'] as const satisfies readonly SelectionField[];

/** Chooses the part of the installation something is about; nothing chosen is all of it. */
export const ScopePicker: React.FC<{
  scope: Selection;
  onChange: (scope: Selection) => void;
  className?: string;
  fieldClassName?: string;
}> = ({ scope, onChange, className = 'flex flex-wrap items-center gap-2', fieldClassName }) => {
  const { realms, hostGroups, serviceGroups } = useFilterValues();
  const options = { realm: realms, hostgroup: hostGroups, servicegroup: serviceGroups };
  const change = (field: SelectionField, value: string | undefined) =>
    onChange(cleanSelection({ ...scope, [field]: value }));
  const others = SELECTION_FIELDS.filter((field) => !PICKED.some((picked) => picked === field) && scope[field]);
  return (
    <div className={className}>
      {PICKED.map((field) => (
        <FilterCombobox
          key={field}
          label={t(FIELD_LABELS[field])}
          placeholder={t(FIELD_LABELS[field])}
          value={scope[field] ?? ''}
          options={options[field]}
          onChange={(value) => change(field, value)}
          className={fieldClassName}
        />
      ))}
      {others.map((field) => (
        <button
          key={field}
          type="button"
          onClick={() => change(field, undefined)}
          className="inline-flex items-center gap-1 rounded-lg border border-sky-500/40 bg-sky-500/10 px-2 py-1.5 text-xs text-sky-800 dark:text-sky-300"
        >
          {t(FIELD_LABELS[field])} <span className="font-mono">{elementLabel(field, scope[field] ?? '')}</span>
          <X className="h-3.5 w-3.5" aria-hidden="true" />
          <span className="sr-only">{t('Remove this filter')}</span>
        </button>
      ))}
    </div>
  );
};
