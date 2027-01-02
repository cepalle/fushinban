// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { t } from '../../../i18n/i18n';
import type { WidgetProps } from './widgetProps';

/** Plain text with its addresses as links: nothing in it is ever read as HTML. */
function withLinks(text: string): React.ReactNode {
  return text.split(/(https?:\/\/[^\s<>"]+[^\s<>".,;:!?)])/).map((part, i) =>
    i % 2 === 0 ? (
      part
    ) : (
      <a
        key={i}
        href={part}
        target="_blank"
        rel="noopener noreferrer"
        className="break-all text-sky-700 underline dark:text-sky-400"
      >
        {part}
      </a>
    ),
  );
}

/** A note: paragraphs, titles ("# …") and lists ("- …"). */
export const NoteWidget: React.FC<WidgetProps> = ({ config }) => {
  const text = typeof config.text === 'string' ? config.text : '';
  if (!text.trim()) return <p className="text-xs text-slate-600 dark:text-slate-400">{t('Nothing written yet.')}</p>;
  return (
    <div className="space-y-1 text-sm text-slate-700 dark:text-slate-300">
      {text.split(/\r?\n/).map((raw, i) => {
        const line = raw.trim();
        if (!line) return <div key={i} className="h-1.5" />;
        const item = /^[-*] (.*)/.exec(line)?.[1];
        if (item !== undefined) {
          return (
            <div key={i} className="flex gap-1.5">
              <span className="text-sky-700 dark:text-sky-400">•</span>
              <span className="min-w-0">{withLinks(item)}</span>
            </div>
          );
        }
        const title = /^#+ (.*)/.exec(line)?.[1];
        return (
          <p key={i} className={title === undefined ? '' : 'pt-1 font-semibold text-slate-900 dark:text-slate-100'}>
            {withLinks(title ?? line)}
          </p>
        );
      })}
    </div>
  );
};
