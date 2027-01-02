// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { assertNever } from '../utils/assertNever';
import {
  classifyDowntimeStatus,
  type DowntimeDisplayStatus,
} from '../utils/commandBuilder';
import { t } from '../i18n/i18n';

const stateStyles: Record<string, string> = {
  UP: 'bg-emerald-500/15 text-emerald-800 dark:text-emerald-400 border-emerald-500/30',
  OK: 'bg-emerald-500/15 text-emerald-800 dark:text-emerald-400 border-emerald-500/30',
  WARNING: 'bg-amber-500/15 text-amber-800 dark:text-amber-400 border-amber-500/30',
  DOWN: 'bg-rose-500/15 text-rose-800 dark:text-rose-400 border-rose-500/30',
  CRITICAL: 'bg-rose-500/15 text-rose-800 dark:text-rose-400 border-rose-500/30',
  UNREACHABLE: 'bg-violet-500/15 text-violet-700 dark:text-violet-400 border-violet-500/30',
  UNKNOWN: 'bg-violet-500/15 text-violet-700 dark:text-violet-400 border-violet-500/30',
  PENDING: 'bg-slate-500/15 text-slate-700 dark:text-slate-400 border-slate-500/30',
};

export const StateBadge: React.FC<{ state: string; className?: string }> = ({ state, className = '' }) => {
  const key = state.toUpperCase();
  const style = stateStyles[key] ?? stateStyles.PENDING ?? '';
  return (
    <span className={`inline-flex items-center rounded-md border px-2 py-0.5 text-[11px] font-semibold tracking-wide ${style} ${className}`}>
      {key}
    </span>
  );
};

export const StateTypePill: React.FC<{ stateType: number }> = ({ stateType }) => (
  <span
    className={`inline-flex items-center rounded px-1.5 py-0.5 text-[10px] font-medium ${
      stateType === 1
        ? 'bg-slate-600 text-white dark:bg-slate-800 dark:text-slate-300'
        : 'bg-sky-500/15 text-sky-700 dark:text-sky-400 border border-sky-500/30'
    }`}
  >
    {stateType === 1 ? 'HARD' : 'SOFT'}
  </span>
);

export const ImpactTag: React.FC<{ isProblem?: boolean; isImpact?: boolean; isBP?: boolean }> = ({
  isProblem,
  isImpact,
  isBP,
}) => (
  <span className="inline-flex items-center gap-1">
    {isProblem && (
      <span className="rounded bg-rose-500/20 px-1.5 py-0.5 text-[10px] font-bold tracking-wider text-rose-800 dark:text-rose-300 border border-rose-500/40">
        ROOT CAUSE
      </span>
    )}
    {isImpact && !isProblem && (
      <span className="rounded bg-violet-500/20 px-1.5 py-0.5 text-[10px] font-semibold tracking-wider text-violet-700 dark:text-violet-300 border border-violet-500/30">
        IMPACT
      </span>
    )}
    {isBP && (
      <span className="rounded bg-sky-500/20 px-1.5 py-0.5 text-[10px] font-semibold tracking-wider text-sky-700 dark:text-sky-300 border border-sky-500/30">
        BP RULE
      </span>
    )}
  </span>
);

export const BusinessImpactBar: React.FC<{ value: number; base?: number }> = ({ value, base }) => {
  const colors = ['bg-slate-500', 'bg-emerald-500', 'bg-sky-500', 'bg-amber-500', 'bg-orange-500', 'bg-rose-500'];
  const activeColor = colors[Math.min(Math.max(value, 0), 5)] ?? 'bg-slate-500';
  const escalated = base !== undefined && value > base;
  return (
    <div className="inline-flex items-center gap-1.5" title={escalated ? t('Effective BI {value} (escalated from {base})', { value, base }) : t('Business Impact {value}/5', { value })}>
      <div className="flex gap-0.5">
        {[1, 2, 3, 4, 5].map((i) => (
          <span key={i} className={`h-2.5 w-1.5 rounded-sm ${i <= value ? activeColor : 'bg-slate-300 dark:bg-slate-800'}`} />
        ))}
      </div>
      <span className={`text-[11px] font-mono tabular-nums ${escalated ? 'text-rose-800 dark:text-rose-400 font-bold' : 'text-slate-600 dark:text-slate-400'}`}>
        {value}
        {escalated ? '↑' : ''}
      </span>
    </div>
  );
};

export const ObjectFlagPills: React.FC<{
  acknowledged?: boolean;
  inDowntime?: boolean;
  flapping?: boolean;
  checksDisabled?: boolean;
  notificationsDisabled?: boolean;
  downtimeLabel?: 'DT' | 'DOWNTIME';
}> = ({
  acknowledged,
  inDowntime,
  flapping,
  checksDisabled,
  notificationsDisabled,
  downtimeLabel = 'DT',
}) => {
  if (!acknowledged && !inDowntime && !flapping && !checksDisabled && !notificationsDisabled) {
    return null;
  }
  return (
    <>
      {acknowledged && (
        <span className="rounded bg-sky-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-sky-700 dark:text-sky-300">
          ACK
        </span>
      )}
      {inDowntime && (
        <span className="rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-amber-800 dark:text-amber-300">
          {downtimeLabel}
        </span>
      )}
      {flapping && (
        <span className="rounded bg-orange-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-orange-800 dark:text-orange-300">
          FLAP
        </span>
      )}
      {checksDisabled && (
        <span
          title={t('Checks Disabled')}
          className="rounded bg-slate-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-slate-700 dark:text-slate-300"
        >
          CHK OFF
        </span>
      )}
      {notificationsDisabled && (
        <span
          title={t('Notifications Disabled')}
          className="rounded bg-rose-500/15 px-1.5 py-0.5 text-[10px] font-semibold text-rose-700 dark:text-rose-300"
        >
          MUTED
        </span>
      )}
    </>
  );
};

function downtimeStatusBadgeStyle(status: DowntimeDisplayStatus): string {
  switch (status) {
    case 'CANCELLED':
    case 'ENDED':
      return 'bg-slate-500/15 text-slate-600 dark:text-slate-400';
    case 'ACTIVE':
      return 'bg-amber-500/20 text-amber-800 dark:text-amber-300';
    case 'SCHEDULED':
      return 'bg-sky-500/20 text-sky-700 dark:text-sky-300';
    default:
      return assertNever(status, 'DowntimeDisplayStatus');
  }
}

export const DowntimeStatusBadge: React.FC<{
  cancelled: boolean;
  active: boolean;
  endTime: string;
  nowMs?: number;
}> = ({ cancelled, active, endTime, nowMs }) => {
  const status = classifyDowntimeStatus(
    { cancelled, active, end_time: endTime },
    nowMs ?? Date.now(),
  );
  return (
    <span
      className={`inline-flex rounded px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase ${downtimeStatusBadgeStyle(
        status,
      )}`}
    >
      {status}
    </span>
  );
};
