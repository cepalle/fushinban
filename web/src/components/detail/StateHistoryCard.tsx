// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useId, useMemo, useRef, useState } from 'react';
import { Link } from 'react-router-dom';
import { ExternalLink } from 'lucide-react';
import type { StateHistoryEntry } from '../../api/types';
import { useNow } from '../../hooks/useNow';
import {
  buildStateHistoryTimeline,
  formatDurationMs,
  nextTimelineIndex,
  type TimelineSegment,
} from '../../utils/chartGeometry';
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
  historyLinkTo?: string;
}

export const StateHistoryCard: React.FC<Props> = ({
  title,
  emptyLabel,
  history,
  ownHistory,
  maxHeightClass = 'max-h-64',
  historyLinkTo,
}) => {
  const drawn = ownHistory ?? history;
  const [dateFormat] = useDateFormat();
  const [activeIdx, setActiveIdx] = useState<number | null>(null);
  const [selectedId, setSelectedId] = useState<number | string | null>(null);
  const rowRefs = useRef<Map<string, HTMLDivElement>>(new Map());
  const rawId = useId();
  const idPrefix = `sh-seg-${rawId.replace(/[^a-zA-Z0-9_-]/g, '')}`;

  // The current state goes on: its bar and its duration follow the clock.
  const nowMs = useNow();
  const timeline = useMemo(() => buildStateHistoryTimeline(drawn, nowMs), [drawn, nowMs]);

  const safeActiveIdx =
    activeIdx !== null && activeIdx < timeline.segments.length ? activeIdx : null;
  const active = safeActiveIdx !== null ? timeline.segments[safeActiveIdx] : undefined;

  const activateSegment = (seg: TimelineSegment) => {
    setSelectedId(seg.id);
    const rowEl = rowRefs.current.get(String(seg.id));
    if (rowEl) {
      try {
        rowEl.scrollIntoView({ block: 'nearest', behavior: 'smooth' });
      } catch {
        // jsdom does not implement scrollIntoView by default
      }
    }
  };

  const handleTimelineKeyDown = (e: React.KeyboardEvent<SVGSVGElement>) => {
    const count = timeline.segments.length;
    if (count === 0) return;
    if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault();
      const target = safeActiveIdx !== null ? timeline.segments[safeActiveIdx] : timeline.segments[0];
      if (target) activateSegment(target);
      return;
    }
    const next = nextTimelineIndex(safeActiveIdx, e.key, count);
    if (next === undefined) return;
    e.preventDefault();
    setActiveIdx(next);
    if (next === null) setSelectedId(null);
  };

  const activeCenterPct = active ? active.xPct + active.widthPct / 2 : 0;
  const popoverFlipLeft = activeCenterPct > 50;

  return (
    <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h2 className="text-base font-semibold">{title}</h2>
        {historyLinkTo && (
          <Link
            to={historyLinkTo}
            className="inline-flex items-center gap-1 text-xs font-medium text-sky-700 hover:underline dark:text-sky-400"
          >
            <span>{t('Full history')}</span>
            <ExternalLink className="h-3 w-3" aria-hidden="true" />
          </Link>
        )}
      </div>

      {timeline.segments.length > 0 && (
        <div className="space-y-1.5" data-testid="state-history-timeline">
          <div className="relative">
            <svg
              viewBox="0 0 100 10"
              preserveAspectRatio="none"
              role="listbox"
              aria-orientation="horizontal"
              aria-label={t('State transition timeline')}
              aria-activedescendant={
                safeActiveIdx !== null ? `${idPrefix}-${safeActiveIdx}` : undefined
              }
              tabIndex={0}
              onFocus={() => {
                if (safeActiveIdx === null && timeline.segments.length > 0) {
                  setActiveIdx(0);
                }
              }}
              onBlur={() => setActiveIdx(null)}
              onMouseLeave={() => setActiveIdx(null)}
              onKeyDown={handleTimelineKeyDown}
              className="h-5 w-full overflow-hidden rounded-md border border-slate-200 dark:border-slate-800 bg-slate-100 dark:bg-slate-950 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-sky-500"
            >
              {timeline.segments.map((seg, idx) => {
                const isActive = safeActiveIdx === idx;
                const isSelected = selectedId === seg.id;
                return (
                  <rect
                    key={`${seg.id}-${idx}`}
                    id={`${idPrefix}-${idx}`}
                    role="option"
                    aria-selected={isSelected}
                    aria-label={`${seg.stateLabel} (${seg.stateTypeLabel}) · ${formatNagiosDate(seg.startMs, dateFormat)} · ${formatDurationMs(seg.durationMs)}`}
                    x={seg.xPct}
                    y={0}
                    width={seg.widthPct}
                    height={10}
                    fill={seg.color}
                    opacity={safeActiveIdx === null || isActive || isSelected ? 0.94 : 0.45}
                    stroke={isActive || isSelected ? '#0f172a' : 'none'}
                    strokeWidth={isActive || isSelected ? 0.4 : 0}
                    onMouseEnter={() => setActiveIdx(idx)}
                    onClick={() => {
                      setActiveIdx(idx);
                      activateSegment(seg);
                    }}
                    className="cursor-pointer transition-opacity"
                  />
                );
              })}
            </svg>

            {active && (
              <div
                data-testid="state-history-popover"
                data-flip={popoverFlipLeft ? 'left' : 'right'}
                style={
                  popoverFlipLeft
                    ? { right: `${Math.max(0, 100 - activeCenterPct).toFixed(2)}%` }
                    : { left: `${Math.max(0, activeCenterPct).toFixed(2)}%` }
                }
                className="pointer-events-none absolute bottom-full z-10 mb-1.5 max-w-xs rounded-lg border border-slate-200 bg-white/95 px-2.5 py-1.5 text-[11px] font-mono text-slate-800 shadow-lg backdrop-blur-xs dark:border-slate-700 dark:bg-slate-900/95 dark:text-slate-100"
              >
                <div className="font-semibold">
                  {active.stateLabel} ({active.stateTypeLabel}) · {formatDurationMs(active.durationMs)}
                </div>
                <div className="text-[10px] text-slate-600 dark:text-slate-400 tabular-nums">
                  {formatNagiosDate(active.startMs, dateFormat)}
                </div>
                {active.output && (
                  <div className="mt-0.5 truncate text-[10px] text-slate-700 dark:text-slate-300">
                    {active.output}
                  </div>
                )}
              </div>
            )}
          </div>

          <div className="flex flex-wrap items-center justify-between gap-2 font-mono text-[10px] text-slate-600 dark:text-slate-400 tabular-nums">
            <span>{formatNagiosDate(timeline.startMs, dateFormat)}</span>
            {active ? (
              <span className="truncate text-slate-700 dark:text-slate-200">
                {active.stateLabel} ({active.stateTypeLabel}) · {formatDurationMs(active.durationMs)} ·{' '}
                {formatNagiosDate(active.startMs, dateFormat)}
              </span>
            ) : (
              <span>{t('Hover or focus timeline to inspect and jump to a transition')}</span>
            )}
            <span>{formatNagiosDate(timeline.endMs, dateFormat)}</span>
          </div>
        </div>
      )}

      <div tabIndex={0} className={`space-y-2 ${maxHeightClass} overflow-y-auto`}>
        {history.length === 0 ? (
          <div className="text-xs text-slate-600 dark:text-slate-400">{emptyLabel}</div>
        ) : (
          history.map((e) => {
            const isSelected = selectedId === e.id;
            return (
              <div
                key={e.id}
                ref={(el) => {
                  const key = String(e.id);
                  if (el) rowRefs.current.set(key, el);
                  else rowRefs.current.delete(key);
                }}
                data-selected={isSelected ? 'true' : undefined}
                className={`flex items-center justify-between gap-3 rounded-lg px-3 py-2 text-xs transition-colors ${
                  isSelected
                    ? 'bg-sky-500/10 ring-2 ring-sky-500 dark:bg-sky-500/15'
                    : 'bg-slate-100 dark:bg-slate-950/60'
                }`}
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
            );
          })
        )}
      </div>
    </div>
  );
};
