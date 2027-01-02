// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Fragment } from 'react';
import { ChevronRight } from 'lucide-react';
import { t } from '../../i18n/i18n';
import { InspectLink } from './InspectLink';
import { encodeTarget } from './inspectTarget';
import type { Crumb } from './crumbs';

export const InspectorHeader: React.FC<{
  crumbs: readonly Crumb[];
  title: string;
  mono?: boolean;
  children?: React.ReactNode;
}> = ({ crumbs, title, mono = false, children }) => (
  <div className="space-y-2">
    {crumbs.length > 0 && (
      <nav aria-label={t('Wider views')} className="flex flex-wrap items-center gap-x-1 gap-y-0.5 text-[11px]">
        {crumbs.map(({ label, target }, i) => (
          <Fragment key={`${i}:${encodeTarget(target)}`}>
            {i > 0 && <ChevronRight className="h-3 w-3 text-slate-500" aria-hidden="true" />}
            <InspectLink target={target} className="text-sky-700 hover:underline dark:text-sky-400">
              {label}
            </InspectLink>
          </Fragment>
        ))}
      </nav>
    )}
    <h2 className={`break-words text-base font-bold leading-tight ${mono ? 'font-mono' : ''}`}>{title}</h2>
    {children}
  </div>
);

export const PANEL_BUTTON =
  'inline-flex items-center gap-1.5 rounded-lg border border-slate-300 px-2.5 py-1.5 text-xs font-medium hover:bg-slate-100 disabled:cursor-not-allowed disabled:opacity-50 dark:border-slate-700 dark:hover:bg-slate-800';

/** One figure of a group with its name under it. */
export const Figure: React.FC<{ label: string; value: string; tone?: string }> = ({ label, value, tone = '' }) => (
  <div className="min-w-0">
    <div className={`text-lg font-bold leading-tight tabular-nums ${tone}`}>{value}</div>
    <div className="truncate text-[11px] text-slate-600 dark:text-slate-400">{label}</div>
  </div>
);
