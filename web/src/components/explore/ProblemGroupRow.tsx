// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { ProblemGroup, ProblemGroupBy } from '../../api/explore';
import type { Selection } from '../../explore/selection';
import { problemGroupLabel, problemGroupTarget } from '../../explore/targets';
import { t } from '../../i18n/i18n';
import { formatCount, hostCount, impactCount, problemCount, toHandleCount } from '../../utils/numberFormat';
import { InspectLink } from '../inspector/InspectLink';
import { StateBadge } from '../StateBadge';
import { StateAge } from '../Timestamp';

/** Where the problems of a group are, when nearly all of them are in the same place. */
function commonPlaces({ common }: ProblemGroup): readonly string[] {
  return [...common.host_groups, ...common.service_groups, ...common.realms];
}

const NAMES = 3;

/** Problems with something in common, on one line that counts them. */
export const ProblemGroupRow: React.FC<{
  group: ProblemGroup;
  by: ProblemGroupBy;
  selection: Selection;
  /** Leaves out what a narrow place has no room for. */
  compact?: boolean;
}> = ({ group, by, selection, compact = false }) => {
  const places = commonPlaces(group);
  const facts = [
    problemCount(group.total),
    by !== 'host' && group.hosts > 1 && hostCount(group.hosts),
    group.impacts > 0 && impactCount(group.impacts),
  ].filter(Boolean);
  const names = by === 'host' ? [] : [...new Set(group.samples.map((sample) => sample.host_name))].slice(0, NAMES);
  const others = group.hosts - names.length;
  const only = group.total === 1 ? group.samples[0] : undefined;
  return (
    <InspectLink
      target={
        only && by === 'symptom'
          ? { kind: 'object', host: only.host_name, ...(only.service_desc ? { service: only.service_desc } : {}) }
          : problemGroupTarget(selection, by, group)
      }
      className="group flex items-start gap-3 rounded-lg px-2 py-2 hover:bg-slate-100 aria-[current]:bg-sky-500/10 dark:hover:bg-slate-800/70"
    >
      <StateBadge state={group.state} className="mt-px w-[5.75rem] shrink-0 justify-center" />
      <span className="min-w-0 flex-1">
        <span className="flex flex-wrap items-baseline gap-x-2">
          <span className="truncate text-xs font-semibold text-sky-700 group-hover:underline dark:text-sky-400">
            {problemGroupLabel(by, group)}
            {only && by === 'symptom' && <span className="font-mono"> · {only.host_name}</span>}
          </span>
          <span className="text-[11px] tabular-nums text-slate-600 dark:text-slate-400">{facts.join(' · ')}</span>
        </span>
        <span className="block truncate font-mono text-[11px] text-slate-700 dark:text-slate-300" title={group.output}>
          {group.output}
        </span>
        {!compact && names.length > 0 && !(only && by === 'symptom') && (
          <span className="block truncate text-[11px] text-slate-600 dark:text-slate-400">
            <span className="font-mono">{names.join(', ')}</span>
            {others > 0 && ` ${t('and {count} more', { count: formatCount(others) })}`}
          </span>
        )}
        {!compact && by === 'symptom' && group.total > 1 && places.length > 0 && (
          <span className="mt-1 flex flex-wrap items-center gap-1 text-[10px] text-slate-600 dark:text-slate-400">
            {t('In common:')}
            {places.map((place) => (
              <span key={place} className="rounded border border-slate-300 px-1.5 font-mono dark:border-slate-700">
                {place}
              </span>
            ))}
          </span>
        )}
      </span>
      <span className="flex shrink-0 flex-col items-end gap-0.5 text-[11px]">
        {group.unhandled > 0 ? (
          <span className="font-semibold tabular-nums text-rose-800 dark:text-rose-400">{toHandleCount(group.unhandled)}</span>
        ) : (
          <span className="font-semibold text-sky-700 dark:text-sky-400">{t('Handled')}</span>
        )}
        <StateAge since={group.first_started_at} />
      </span>
    </InspectLink>
  );
};
