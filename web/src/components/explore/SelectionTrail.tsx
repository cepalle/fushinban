// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { ChevronRight, X } from 'lucide-react';
import { Link, type To } from 'react-router-dom';
import { FIELD_LABELS, SELECTION_FIELDS, elementLabel, type Selection } from '../../explore/selection';
import { t } from '../../i18n/i18n';

/**
 * Where one is, from the whole installation down. Each step goes back to it; its cross takes that
 * step out and keeps the others.
 */
export const SelectionTrail: React.FC<{
  selection: Selection;
  linkTo: (selection: Selection) => To;
  /** Takes one step out of the selection. */
  onRemove: (selection: Selection) => void;
}> = ({ selection, linkTo, onRemove }) => {
  const steps = SELECTION_FIELDS.flatMap((field) => {
    const value = selection[field];
    return value ? [{ field, value }] : [];
  });
  return (
    <nav aria-label={t('Where you are')} className="flex flex-wrap items-center gap-1.5 text-sm">
      {steps.length === 0 ? (
        <span aria-current="page" className="font-semibold">{t('Whole installation')}</span>
      ) : (
        <Link to={linkTo({})} className="text-sky-700 hover:underline dark:text-sky-400">{t('Whole installation')}</Link>
      )}
      {steps.map(({ field, value }, i) => {
        const label = elementLabel(field, value);
        const upTo = Object.fromEntries(steps.slice(0, i + 1).map((step) => [step.field, step.value]));
        const without = Object.fromEntries(steps.filter((step) => step.field !== field).map((step) => [step.field, step.value]));
        return (
          <span key={field} className="inline-flex items-center gap-1.5">
            <ChevronRight className="h-4 w-4 text-slate-500" aria-hidden="true" />
            <span className="inline-flex items-center gap-1 rounded-lg border border-slate-300 bg-white py-0.5 pl-2 pr-1 dark:border-slate-700 dark:bg-slate-900">
              <span className="text-[11px] text-slate-600 dark:text-slate-400">{t(FIELD_LABELS[field])}</span>
              {i === steps.length - 1 ? (
                <span aria-current="page" className="font-semibold">{label}</span>
              ) : (
                <Link to={linkTo(upTo)} className="font-semibold text-sky-700 hover:underline dark:text-sky-400">{label}</Link>
              )}
              <button
                type="button"
                onClick={() => onRemove(without)}
                aria-label={t('Remove {name}', { name: label })}
                className="rounded p-0.5 text-slate-600 hover:bg-slate-200 dark:text-slate-400 dark:hover:bg-slate-800"
              >
                <X className="h-3.5 w-3.5" aria-hidden="true" />
              </button>
            </span>
          </span>
        );
      })}
    </nav>
  );
};
