// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import { CalendarRange } from 'lucide-react';
import type { Downtime } from '../../api/types';
import { SegmentedControl } from '../SegmentedControl';
import { DowntimeStatusBadge } from '../StateBadge';
import { assertNever } from '../../utils/assertNever';
import { formatDurationMs } from '../../utils/chartGeometry';
import type { DowntimeDisplayStatus } from '../../utils/commandBuilder';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import {
  buildDowntimeTimeline,
  formatTimelineTickLabel,
  type TimelineBar,
  type TimelineWindowId,
} from '../../utils/downtimeTimeline';
import { t } from '../../i18n/i18n';

interface DowntimeTimelineBarProps {
  readonly downtimes: readonly Downtime[];
  readonly nowMs: number;
  readonly windowId: TimelineWindowId;
  readonly onChangeWindow: (windowId: TimelineWindowId) => void;
  readonly onSelectDowntime?: (dt: Downtime) => void;
}

export const MAX_COLLAPSED_LANES = 6;
const LANE_PITCH_PX = 28;
const BAR_HEIGHT_PX = 22;
const LANES_TOP_PAD_PX = 6;
const LANES_BOTTOM_PAD_PX = 6;

function barClasses(status: DowntimeDisplayStatus): string {
  switch (status) {
    case 'ACTIVE':
      return 'border-amber-600 bg-amber-500/80 text-slate-950 hover:bg-amber-500/95 dark:border-amber-300 dark:bg-amber-400/85 dark:text-slate-950';
    case 'SCHEDULED':
      return 'border-sky-600 bg-sky-500/75 text-slate-950 hover:bg-sky-500/90 dark:border-sky-300 dark:bg-sky-400/80 dark:text-slate-950';
    case 'ENDED':
      return 'border-slate-500 bg-slate-400/60 text-slate-950 hover:bg-slate-400/80 dark:border-slate-500 dark:bg-slate-600/75 dark:text-slate-100';
    case 'CANCELLED':
      return 'border-dashed border-slate-400 bg-slate-300/45 text-slate-800 hover:bg-slate-300/70 dark:border-slate-600 dark:bg-slate-700/55 dark:text-slate-200';
    default:
      return assertNever(status, 'DowntimeDisplayStatus');
  }
}

/**
 * Theme-aware responsive Gantt maintenance timeline covering a 24h or 7d horizon with a vertical
 * "Now" marker, bounded lane viewport, horizontal narrow-screen scroll for crisp readable labels,
 * color-coded bars, and instant hover/focus tooltips.
 */
export const DowntimeTimelineBar: React.FC<DowntimeTimelineBarProps> = ({
  downtimes,
  nowMs,
  windowId,
  onChangeWindow,
  onSelectDowntime,
}) => {
  const [dateFormat] = useDateFormat();
  const [hoveredId, setHoveredId] = useState<string | null>(null);
  const [expanded, setExpanded] = useState(false);

  const layout = useMemo(
    () => buildDowntimeTimeline(downtimes, windowId, nowMs),
    [downtimes, windowId, nowMs],
  );

  const hasOverflowLanes = layout.laneCount > MAX_COLLAPSED_LANES;
  const visibleBars = useMemo(
    () =>
      expanded || !hasOverflowLanes
        ? layout.bars
        : layout.bars.filter((b) => b.lane < MAX_COLLAPSED_LANES),
    [expanded, hasOverflowLanes, layout.bars],
  );
  const hiddenBarCount = layout.bars.length - visibleBars.length;
  const renderedLanes = Math.max(
    1,
    expanded || !hasOverflowLanes ? layout.laneCount : Math.min(layout.laneCount, MAX_COLLAPSED_LANES),
  );
  const lanesHeight = LANES_TOP_PAD_PX + renderedLanes * LANE_PITCH_PX + LANES_BOTTOM_PAD_PX;

  const hoveredBar: TimelineBar | undefined = useMemo(
    () => (hoveredId ? layout.bars.find((b) => b.id === hoveredId) : undefined),
    [hoveredId, layout.bars],
  );

  return (
    <div
      data-testid="downtime-timeline"
      className="relative space-y-3 rounded-2xl border border-slate-200 bg-white p-4 dark:border-slate-800 dark:bg-slate-900/70"
    >
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-3">
          <h2 className="inline-flex items-center gap-1.5 text-xs font-semibold uppercase tracking-wider text-slate-700 dark:text-slate-300">
            <CalendarRange className="h-3.5 w-3.5 text-sky-500" aria-hidden="true" />
            {t('Maintenance Timeline')}
          </h2>
          <div className="flex flex-wrap items-center gap-3 text-[11px] text-slate-600 dark:text-slate-400">
            <span className="inline-flex items-center gap-1">
              <span className="h-2 w-2 rounded-full bg-amber-500" aria-hidden="true" />
              {t('Active')}
            </span>
            <span className="inline-flex items-center gap-1">
              <span className="h-2 w-2 rounded-full bg-sky-500" aria-hidden="true" />
              {t('Scheduled')}
            </span>
            <span className="inline-flex items-center gap-1">
              <span className="h-2 w-2 rounded-full bg-slate-400 dark:bg-slate-600" aria-hidden="true" />
              {t('Ended')}
            </span>
          </div>
        </div>

        <SegmentedControl<TimelineWindowId>
          label={t('Timeline window')}
          value={windowId}
          onChange={onChangeWindow}
          segments={[
            { value: '24h', label: '24h' },
            { value: '7d', label: '7d' },
          ]}
        />
      </div>

      <div className="relative">
        <div data-testid="downtime-timeline-scroll" className="overflow-x-auto pb-1">
          <div
            data-testid="downtime-timeline-track"
            role="group"
            aria-label={t('Maintenance timeline ({window})', { window: windowId })}
            className="min-w-[640px] select-none"
          >
            {/* Time axis header */}
            <div className="relative h-6 border-b border-slate-300 dark:border-slate-700">
              {layout.ticks.map((tick, idx) => {
                const alignClass =
                  idx === 0
                    ? ''
                    : idx === layout.ticks.length - 1
                      ? '-translate-x-full'
                      : '-translate-x-1/2';
                return (
                  <span
                    key={tick.pct}
                    data-testid={`timeline-tick-${idx}`}
                    style={{ left: `${tick.pct}%` }}
                    className={`absolute top-0.5 whitespace-nowrap font-mono text-[11px] text-slate-500 tabular-nums dark:text-slate-400 ${alignClass}`}
                  >
                    {formatTimelineTickLabel(tick.timestampMs, windowId)}
                  </span>
                );
              })}

              {/* "Now" badge anchored on axis */}
              <span
                data-testid="timeline-now-marker"
                style={{ left: `${Math.max(4, Math.min(96, layout.nowPct))}%` }}
                className="pointer-events-none absolute top-0 z-10 -translate-x-1/2 rounded bg-rose-600 px-1.5 py-0.5 text-[10px] font-bold uppercase tracking-wide text-white shadow-xs dark:bg-rose-500"
              >
                {t('Now')}
              </span>
            </div>

            {/* Bounded vertical lane viewport */}
            <div
              data-testid="downtime-timeline-lanes"
              className="relative max-h-64 overflow-y-auto"
            >
              <div className="relative w-full" style={{ height: `${lanesHeight}px` }}>
                {/* Vertical grid lines */}
                {layout.ticks.map((tick) => (
                  <div
                    key={tick.pct}
                    aria-hidden="true"
                    style={{ left: `${tick.pct}%` }}
                    className="pointer-events-none absolute bottom-0 top-0 border-l border-slate-200 dark:border-slate-800"
                  />
                ))}

                {/* Vertical "Now" marker line */}
                <div
                  aria-hidden="true"
                  style={{ left: `${layout.nowPct}%` }}
                  className="pointer-events-none absolute bottom-0 top-0 z-10 border-l-2 border-dashed border-rose-500 dark:border-rose-400"
                />

                {/* Downtime bars */}
                {visibleBars.map((bar) => {
                  const isHovered = hoveredId === bar.id;
                  const topPx = LANES_TOP_PAD_PX + bar.lane * LANE_PITCH_PX;
                  return (
                    <button
                      key={bar.id}
                      type="button"
                      data-testid={`timeline-bar-${bar.id}`}
                      aria-label={`${bar.label} (${bar.status})`}
                      style={{
                        left: `${bar.startPct}%`,
                        width: `${bar.widthPct}%`,
                        top: `${topPx}px`,
                        height: `${BAR_HEIGHT_PX}px`,
                        minWidth: '10px',
                      }}
                      onMouseEnter={() => setHoveredId(bar.id)}
                      onMouseLeave={() => setHoveredId((prev) => (prev === bar.id ? null : prev))}
                      onFocus={() => setHoveredId(bar.id)}
                      onBlur={() => setHoveredId((prev) => (prev === bar.id ? null : prev))}
                      onClick={() => onSelectDowntime?.(bar.downtime)}
                      className={`absolute flex items-center overflow-hidden rounded border px-1.5 text-left font-mono text-[11px] font-semibold transition-opacity focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-sky-500 ${barClasses(
                        bar.status,
                      )} ${isHovered ? 'z-20 ring-1 ring-slate-900/40 dark:ring-white/50' : ''} ${
                        hoveredId !== null && !isHovered ? 'opacity-60' : 'opacity-100'
                      }`}
                    >
                      {bar.widthPct >= 6 && <span className="truncate">{bar.label}</span>}
                    </button>
                  );
                })}
              </div>
            </div>
          </div>
        </div>

        {hasOverflowLanes && (
          <div className="mt-2 flex items-center justify-center">
            <button
              type="button"
              data-testid="timeline-expand-toggle"
              aria-expanded={expanded}
              onClick={() => setExpanded((prev) => !prev)}
              className="inline-flex items-center gap-1 rounded-lg border border-slate-300 bg-slate-50 px-2.5 py-1 text-xs font-medium text-slate-700 hover:bg-slate-100 dark:border-slate-700 dark:bg-slate-950 dark:text-slate-300 dark:hover:bg-slate-800"
            >
              {expanded
                ? t('Show fewer lanes')
                : t('Show {count} more overlapping', { count: hiddenBarCount })}
            </button>
          </div>
        )}

        {layout.bars.length === 0 && (
          <p className="mt-1 text-center text-xs text-slate-500 dark:text-slate-400">
            {t('No maintenance windows overlap this {window} timeline.', { window: windowId })}
          </p>
        )}

        {hoveredBar && (
          <div
            role="tooltip"
            data-testid="timeline-bar-tooltip"
            className="pointer-events-none absolute right-2 top-8 z-30 max-w-xs space-y-1 rounded-xl border border-slate-200 bg-white/95 p-2.5 text-xs shadow-lg backdrop-blur-xs dark:border-slate-700 dark:bg-slate-900/95"
          >
            <div className="flex items-center justify-between gap-2">
              <span className="truncate font-mono font-semibold text-slate-900 dark:text-slate-100">
                {hoveredBar.label}
              </span>
              <DowntimeStatusBadge
                cancelled={hoveredBar.downtime.cancelled}
                active={hoveredBar.downtime.active}
                endTime={hoveredBar.downtime.end_time}
                nowMs={nowMs}
              />
            </div>
            <div className="font-mono text-[11px] text-slate-600 tabular-nums dark:text-slate-400">
              {formatNagiosDate(hoveredBar.downtime.start_time, dateFormat)} →{' '}
              {formatNagiosDate(hoveredBar.downtime.end_time, dateFormat)} (
              {formatDurationMs(hoveredBar.durationMs)})
            </div>
            <div className="text-[11px] text-slate-600 dark:text-slate-400">
              {t('Author')}: <span className="font-mono">{hoveredBar.downtime.author}</span>
            </div>
            {hoveredBar.downtime.comment && (
              <p className="break-words text-[11px] text-slate-700 dark:text-slate-300">
                {hoveredBar.downtime.comment}
              </p>
            )}
          </div>
        )}
      </div>
    </div>
  );
};
