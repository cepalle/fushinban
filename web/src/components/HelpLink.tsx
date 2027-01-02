// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { CircleHelp } from 'lucide-react';
import { t, useLocale } from '../i18n/i18n';
import { docsUrl, type LocalizedAnchor } from '../utils/docsUrl';

interface Props {
  /** Doc page slug, e.g. `configuration`, `integrations`, `console`, `extend`, `compatibility`. */
  readonly page?: string;
  /** Optional EN/FR heading anchors on the target page. */
  readonly anchor?: LocalizedAnchor;
  /** Short topic label included in the accessible name and tooltip. */
  readonly topic: string;
  readonly className?: string;
}

/** Compact contextual icon link opening the matching Fushinban documentation section. */
export const HelpLink: React.FC<Props> = ({ page, anchor, topic, className = '' }) => {
  const locale = useLocale();
  const href = docsUrl(locale, page, anchor);
  const label = t('Documentation: {topic}', { topic });

  return (
    <a
      href={href}
      target="_blank"
      rel="noopener noreferrer"
      aria-label={label}
      title={label}
      className={`inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border border-slate-200 text-slate-500 transition-colors hover:border-sky-500/40 hover:bg-sky-500/10 hover:text-sky-700 dark:border-slate-800 dark:text-slate-400 dark:hover:text-sky-300 ${className}`}
    >
      <CircleHelp className="h-3.5 w-3.5" aria-hidden="true" />
    </a>
  );
};
