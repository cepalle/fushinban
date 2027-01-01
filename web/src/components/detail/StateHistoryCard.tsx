// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import type { StateHistoryEntry } from '../../api/types';
import { useNow } from '../../hooks/useNow';
import { buildStateHistoryTimeline, formatDurationMs } from '../../utils/chartGeometry';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import { StateBadge, StateTypePill } from '../StateBadge';
import { t } from '../../i18n/i18n';

interface Props {
  title: string;
  emptyLabel: string;
  /** Newest events to list. */
  history: StateHistoryEntry[];
  /** Newest events of the object alone, for a host whose `history` also holds those of its services. */
  ownHistory?: StateHistoryEntry[];
  maxHeightClass?: string;
}

export const StateHistoryCard: React.FC<Props> = ({
  title,
  emptyLabel,
  history,
  ownHistory,
  maxHeightClass = 'max-h-64',
}) => {
  const drawn = ownHistory ?? history;
  const [dateFormat] = useDateFormat();
  const [hoveredIdx, setHoveredIdx] = useState<number | null>(null);

  // The current state goes on: its bar and its duration follow the clock.
  const nowMs = useNow();
  const timeline = useMemo(() => buildStateHistoryTimeline(drawn, nowMs), [drawn, nowMs]);
  const hovered = hoveredIdx !== null ? timeline.segments[hoveredIdx] : undefined;

  return (
    <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
      <h2 className="text-base font-semibold">{title}</h2>

      {timeline.segments.length > 0 && (
        <div className="space-y-1.5" data-testid="state-history-timeline">
          <svg
            viewBox="0 0 100 10"
            preserveAspectRatio="none"
            role="img"
            aria-label={t('State transition timeline')}
            className="h-5 w-full overflow-hidden rounded-md border border-slate-200 dark:border-slate-800 bg-slate-100 dark:bg-slate-950"
          >
            {timeline.segments.map((seg, idx) => (
              <rect
                key={`${seg.id}-${idx}`}
                x={seg.xPct}
                y={0}
                width={seg.widthPct}
                height={10}
                fill={seg.color}
                opacity={hoveredIdx === null || hoveredIdx === idx ? 0.92 : 0.45}
                onMouseEnter={() => setHoveredIdx(idx)}
                onMouseLeave={() => setHoveredIdx(null)}
                onFocus={() => setHoveredIdx(idx)}
                onBlur={() => setHoveredIdx(null)}
                tabIndex={0}
              >
                <title>
                  {`${seg.stateLabel} (${seg.stateTypeLabel}) · ${formatNagiosDate(seg.startMs, dateFormat)} · ${formatDurationMs(seg.durationMs)}${seg.output ? ` — ${seg.output}` : ''}`}
                </title>
              </rect>
            ))}
          </svg>
          <div className="flex flex-wrap items-center justify-between gap-2 font-mono text-[10px] text-slate-600 dark:text-slate-400 tabular-nums">
            <span>{formatNagiosDate(timeline.startMs, dateFormat)}</span>
            {hovered ? (
              <span className="truncate text-slate-700 dark:text-slate-200">
                {hovered.stateLabel} ({hovered.stateTypeLabel}) · {formatDurationMs(hovered.durationMs)} ·{' '}
                {formatNagiosDate(hovered.startMs, dateFormat)}
              </span>
            ) : (
              <span>{t('Hover timeline for state duration')}</span>
            )}
            <span>{formatNagiosDate(timeline.endMs, dateFormat)}</span>
          </div>
        </div>
      )}

      <div tabIndex={0} className={`space-y-2 ${maxHeightClass} overflow-y-auto`}>
        {history.length === 0 ? (
          <div className="text-xs text-slate-600 dark:text-slate-400">{emptyLabel}</div>
        ) : (
          history.map((e) => (
            <div
              key={e.id}
              className="flex items-center justify-between gap-3 rounded-lg bg-slate-100 dark:bg-slate-950/60 px-3 py-2 text-xs"
            >
              <div className="flex items-center gap-2 min-w-0">
                <StateBadge state={e.state} />
                <StateTypePill stateType={e.state_type} />
                <span className="truncate font-mono text-slate-700 dark:text-slate-300">
                  {ownHistory && e.service_desc && (
                    <span className="font-semibold">{e.service_desc}: </span>
                  )}
                  {e.output}
                </span>
              </div>
              <span className="font-mono text-[10px] text-slate-600 dark:text-slate-400 tabular-nums shrink-0">
                {formatNagiosDate(e.occurred_at, dateFormat)}
              </span>
            </div>
          ))
        )}
      </div>
    </div>
  );
};
