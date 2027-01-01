// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Languages } from 'lucide-react';
import { LOCALES, setLocale, t, useLocale } from '../i18n/i18n';

/** Language of the console. Each language is written in itself, to be found whatever is set. */
export const LanguageSelect: React.FC<{ className?: string }> = ({ className = '' }) => {
  const locale = useLocale();
  return (
    <label className={`inline-flex items-center gap-2 ${className}`}>
      <Languages className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
      <span className="sr-only">{t('Language')}</span>
      <select
        value={locale}
        onChange={(e) => {
          const next = LOCALES.find((l) => l.value === e.target.value);
          // The catalog may be out of reach: the language simply stays as it is.
          if (next) setLocale(next.value).catch(() => undefined);
        }}
        className="rounded border border-slate-300 dark:border-slate-700 bg-transparent px-1.5 py-1"
      >
        {LOCALES.map((l) => (
          <option
            key={l.value}
            value={l.value}
            lang={l.value}
            className="bg-white text-slate-900 dark:bg-slate-900 dark:text-slate-100"
          >
            {l.label}
          </option>
        ))}
      </select>
    </label>
  );
};
