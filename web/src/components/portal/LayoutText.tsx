// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { Check, Copy } from 'lucide-react';
import { useClipboardCopy } from '../../hooks/useClipboardCopy';
import { t } from '../../i18n/i18n';
import { Field } from './Field';
import { BUTTON, INPUT, PRIMARY_BUTTON } from './formStyles';
import { parseLayoutText, writeLayout, type DashboardLayout, type LayoutText as ReadText } from './portalWidgets';

function errorOf(result: Extract<ReadText, { ok: false }>): string {
  switch (result.reason) {
    case 'not_json':
      return t('This is not valid JSON.');
    case 'no_widgets':
      return t('There is no list of "widgets" in it.');
    case 'bad_widget':
      return t('Element {position} has no known type.', { position: result.position });
  }
}

/** The whole dashboard as text: to change it by hand, keep it elsewhere or bring it from elsewhere. */
export const LayoutText: React.FC<{
  layout: DashboardLayout;
  onApply: (layout: DashboardLayout) => void;
}> = ({ layout, onApply }) => {
  const own = JSON.stringify(writeLayout(layout), null, 2);
  const [written, setWritten] = useState<string | null>(null);
  const [error, setError] = useState('');
  const { copied, copyError, copy } = useClipboardCopy();
  const text = written ?? own;
  return (
    <div className="space-y-3">
      <Field
        label={t('The dashboard as JSON')}
        hint={t('Change it here, paste that of another dashboard, or keep it with your configuration files.')}
      >
        <textarea
          rows={22}
          spellCheck={false}
          value={text}
          onChange={(e) => {
            setWritten(e.target.value);
            setError('');
          }}
          className={`${INPUT} font-mono text-[11px]`}
        />
      </Field>
      {(error || copyError) && <p role="alert" className="text-xs text-rose-800 dark:text-rose-300">{error || copyError}</p>}
      <div className="flex flex-wrap gap-2">
        <button
          type="button"
          disabled={written === null}
          onClick={() => {
            const result = parseLayoutText(text);
            if (!result.ok) {
              setError(errorOf(result));
              return;
            }
            onApply(result.layout);
            setWritten(null);
          }}
          className={PRIMARY_BUTTON}
        >
          {t('Apply')}
        </button>
        <button type="button" onClick={() => void copy(text)} className={BUTTON}>
          {copied ? <Check className="h-3.5 w-3.5" aria-hidden="true" /> : <Copy className="h-3.5 w-3.5" aria-hidden="true" />}
          {copied ? t('Copied') : t('Copy')}
        </button>
      </div>
    </div>
  );
};
