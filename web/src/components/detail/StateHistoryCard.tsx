// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useState } from 'react';
import type { ObjectType, StateHistoryEntry } from '../../api/types';
import { buildStateHistoryTimeline } from '../../utils/chartGeometry';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import { StateBadge, StateTypePill } from '../StateBadge';

interface Props {
  title: string;
  emptyLabel: string;
  /** Newest events of the object; those of a host come with the ones of its services. */
  history: StateHistoryEntry[];
  objectType: ObjectType;
  maxHeightClass?: string;
}

/** The current state goes on: its bar and its duration follow the clock. */
const CLOCK_REFRESH_MS = 30_000;

export const StateHistoryCard: React.FC<Props> = ({
  title,
  emptyLabel,
  history,
  objectType,
  maxHeightClass = 'max-h-64',
}) => {
  const [dateFormat] = useDateFormat();
  const [hoveredIdx, setHoveredIdx] = useState<number | null>(null);

  const [nowMs, setNowMs] = useState(() => Date.now());
  useEffect(() => {
    setNowMs(Date.now());
    const timer = window.setInterval(() => setNowMs(Date.now()), CLOCK_REFRESH_MS);
    return () => window.clearInterval(timer);
  }, [history]);

  const timeline = useMemo(
    () =>
      buildStateHistoryTimeline(
        history.filter((e) => e.object_type === objectType),
        nowMs,
      ),
    [history, objectType, nowMs],
  );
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
            aria-label="State transition timeline"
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
                  {`${seg.stateLabel} (${seg.stateTypeLabel}) · ${formatNagiosDate(seg.startMs, dateFormat)} · ${seg.durationLabel}${seg.output ? ` — ${seg.output}` : ''}`}
                </title>
              </rect>
            ))}
          </svg>
          <div className="flex flex-wrap items-center justify-between gap-2 font-mono text-[10px] text-slate-600 dark:text-slate-400 tabular-nums">
            <span>{formatNagiosDate(timeline.startMs, dateFormat)}</span>
            {hovered ? (
              <span className="truncate text-slate-700 dark:text-slate-200">
                {hovered.stateLabel} ({hovered.stateTypeLabel}) · {hovered.durationLabel} ·{' '}
                {formatNagiosDate(hovered.startMs, dateFormat)}
              </span>
            ) : (
              <span>Hover timeline for state duration</span>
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
                  {objectType === 'host' && e.service_desc && (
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
