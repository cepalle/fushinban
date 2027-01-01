// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useNow } from '../hooks/useNow';
import { formatNagiosDate, useDateFormat } from '../utils/dateFormat';
import { relativeTimeLabel, stateAgeLabel } from '../utils/relativeTime';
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

/** How long an object has been in its state: "for 2h 15m". Nothing when it is not known. */
export const StateAge: React.FC<{ since: string | null | undefined; className?: string }> = ({
  since,
  className = '',
}) => {
  const [dateFormat] = useDateFormat();
  const age = stateAgeLabel(since, useNow());
  if (!since || age === null) return null;
  return (
    <time
      dateTime={since}
      title={t('Since {date}', { date: formatNagiosDate(since, dateFormat) })}
      className={`whitespace-nowrap font-mono text-[11px] text-slate-600 dark:text-slate-400 tabular-nums ${className}`}
    >
      {age}
    </time>
  );
};
