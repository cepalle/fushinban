// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useNow } from '../hooks/useNow';
import { formatNagiosDate, useDateFormat } from '../utils/dateFormat';
import { relativeTimeLabel, stateAgeLabel } from '../utils/relativeTime';
import { classifyStateAgeHeat, type StateAgeHeat } from '../utils/triageShortcuts';
import { t } from '../i18n/i18n';

/**
 * A date in the format the user chose, with its distance to now: "2027-01-01 11:48:00 · 12m ago".
 * `stacked` puts the distance first, on its own line, for a narrow column.
 */
export const Timestamp: React.FC<{
  value: string | null | undefined;
  stacked?: boolean;
}> = ({ value, stacked = false }) => {
  const [dateFormat] = useDateFormat();
  const relative = relativeTimeLabel(value, useNow());
  if (!value || relative === null) return <>—</>;

  const absolute = formatNagiosDate(value, dateFormat);
  if (stacked) {
    return (
      <time dateTime={value} className="block tabular-nums">
        <span className="block whitespace-nowrap text-slate-800 dark:text-slate-200">{relative}</span>
        <span className="block whitespace-nowrap text-[10px]">{absolute}</span>
      </time>
    );
  }
  return (
    <time dateTime={value} className="tabular-nums">
      <span className="whitespace-nowrap">{absolute}</span>{' '}
      <span className="whitespace-nowrap">· {relative}</span>
    </time>
  );
};

function stateAgeHeatClass(heat: StateAgeHeat | null, problem: boolean): string {
  switch (heat) {
    case 'fresh':
      return problem
        ? 'rounded bg-rose-500/12 px-1 py-0.5 font-semibold text-rose-700 dark:bg-rose-500/15 dark:text-rose-300'
        : 'rounded bg-amber-500/12 px-1 py-0.5 font-semibold text-amber-800 dark:bg-amber-500/15 dark:text-amber-300';
    case 'chronic':
      return 'text-slate-500 dark:text-slate-500';
    case 'recent':
    case null:
      return 'text-slate-600 dark:text-slate-400';
  }
}

/** How long an object has been in its state: "for 2h 15m". Nothing when it is not known. */
export const StateAge: React.FC<{
  since: string | null | undefined;
  className?: string;
  /** Highlights fresh (< 15m) problem outbreaks with a crisp rose accent. */
  problem?: boolean;
}> = ({ since, className = '', problem = false }) => {
  const [dateFormat] = useDateFormat();
  const nowMs = useNow();
  const age = stateAgeLabel(since, nowMs);
  if (!since || age === null) return null;
  const heat = classifyStateAgeHeat(since, nowMs);
  return (
    <time
      dateTime={since}
      data-age-heat={heat ?? undefined}
      title={t('Since {date}', { date: formatNagiosDate(since, dateFormat) })}
      className={`whitespace-nowrap font-mono text-[11px] tabular-nums ${stateAgeHeatClass(heat, problem)} ${className}`}
    >
      {age}
    </time>
  );
};
