// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import { type StateHistoryEntry } from '../../api/types';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import { StateBadge, StateTypePill } from '../StateBadge';

interface Props {
  title: string;
  emptyLabel: string;
  history: StateHistoryEntry[];
  maxHeightClass?: string;
}

interface TimelineSegment {
  id: number | string;
  startMs: number;
  endMs: number;
  widthPct: number;
  xPct: number;
  color: string;
  stateLabel: string;
  stateTypeLabel: string;
  output: string;
  durationLabel: string;
}

function segmentColor(state: string): string {
  switch (state.toUpperCase()) {
    case 'OK':
    case 'UP':
      return '#10b981'; // emerald-500
    case 'WARNING':
      return '#f59e0b'; // amber-500
    case 'CRITICAL':
    case 'DOWN':
      return '#f43f5e'; // rose-500
    case 'UNREACHABLE':
      return '#f97316'; // orange-500
    case 'UNKNOWN':
      return '#8b5cf6'; // violet-500
    default:
      return '#64748b'; // slate-500 (PENDING)
  }
}

function formatDurationMs(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return '<1s';
  const totalSec = Math.floor(ms / 1000);
  if (totalSec < 60) return `${Math.max(1, totalSec)}s`;
  const days = Math.floor(totalSec / 86_400);
  const hours = Math.floor((totalSec % 86_400) / 3600);
  const mins = Math.floor((totalSec % 3600) / 60);
  if (days > 0) return `${days}d ${hours}h`;
  if (hours > 0) return `${hours}h ${mins}m`;
  return `${mins}m`;
}

export const StateHistoryCard: React.FC<Props> = ({
  title,
  emptyLabel,
  history,
  maxHeightClass = 'max-h-64',
}) => {
  const [dateFormat] = useDateFormat();
  const [hoveredIdx, setHoveredIdx] = useState<number | null>(null);

  const timeline = useMemo<{ segments: TimelineSegment[]; startMs: number; endMs: number }>(() => {
    if (history.length === 0) return { segments: [], startMs: 0, endMs: 0 };
    const sorted = history
      .map((entry) => ({ entry, ts: new Date(entry.occurred_at).getTime() }))
      .filter((x) => Number.isFinite(x.ts))
      .sort((a, b) => a.ts - b.ts);
    if (sorted.length === 0) return { segments: [], startMs: 0, endMs: 0 };

    const first = sorted[0];
    const last = sorted[sorted.length - 1];
    if (!first || !last) return { segments: [], startMs: 0, endMs: 0 };

    const startMs = first.ts;
    const rawSpan = Math.max(0, last.ts - startMs);
    const tailPad = rawSpan > 0 ? Math.max(60_000, Math.round(rawSpan * 0.08)) : 60_000;
    const endMs = last.ts + tailPad;
    const totalSpan = Math.max(1, endMs - startMs);

    const segments: TimelineSegment[] = sorted.map((item, idx) => {
      const next = sorted[idx + 1];
      const segStart = item.ts;
      const segEnd = next ? next.ts : endMs;
      const durMs = Math.max(0, segEnd - segStart);
      const xPct = ((segStart - startMs) / totalSpan) * 100;
      const widthPct = Math.max(0.5, ((segEnd - segStart) / totalSpan) * 100);
      const stateLabel = item.entry.state.toUpperCase();
      return {
        id: item.entry.id,
        startMs: segStart,
        endMs: segEnd,
        xPct,
        widthPct: Math.min(100 - xPct, widthPct),
        color: segmentColor(stateLabel),
        stateLabel,
        stateTypeLabel: item.entry.state_type === 1 ? 'HARD' : 'SOFT',
        output: item.entry.output,
        durationLabel: formatDurationMs(durMs),
      };
    });

    return { segments, startMs, endMs };
  }, [history]);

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
          <div className="flex flex-wrap items-center justify-between gap-2 font-mono text-[10px] text-slate-500 tabular-nums">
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

      <div className={`space-y-2 ${maxHeightClass} overflow-y-auto`}>
        {history.length === 0 ? (
          <div className="text-xs text-slate-500">{emptyLabel}</div>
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
                  {e.output}
                </span>
              </div>
              <span className="font-mono text-[10px] text-slate-500 tabular-nums shrink-0">
                {formatNagiosDate(e.occurred_at, dateFormat)}
              </span>
            </div>
          ))
        )}
      </div>
    </div>
  );
};
