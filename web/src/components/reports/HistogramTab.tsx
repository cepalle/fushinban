// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import type { HistogramReport } from '../../api/types';
import {
  HISTOGRAM_SERIES,
  computeHistogramChart,
  computeTooltipPosition,
  nextTimelineIndex,
} from '../../utils/chartGeometry';
import { QueryStateGuard } from '../QueryStateGuard';
import { t } from '../../i18n/i18n';

export type HistogramBucketSize = 'hour' | 'day';

function isHistogramBucketSize(value: string): value is HistogramBucketSize {
  return value === 'hour' || value === 'day';
}

interface Props {
  bucket: HistogramBucketSize;
  onChangeBucket: (bucket: HistogramBucketSize) => void;
  data?: HistogramReport;
  isLoading: boolean;
  isError: boolean;
  error: unknown;
  onRetry: () => void;
}

export const HistogramTab: React.FC<Props> = ({
  bucket,
  onChangeBucket,
  data,
  isLoading,
  isError,
  error,
  onRetry,
}) => {
  const [activeColIdx, setActiveColIdx] = useState<number | null>(null);
  const chart = useMemo(() => computeHistogramChart(data?.buckets ?? []), [data?.buckets]);

  const safeActiveIdx =
    activeColIdx !== null && activeColIdx < chart.columns.length ? activeColIdx : null;
  const activeCol = safeActiveIdx !== null ? chart.columns[safeActiveIdx] ?? null : null;
  const popoverPos = activeCol
    ? computeTooltipPosition(
        activeCol.centerX,
        activeCol.topY,
        chart.viewBoxWidth,
        chart.viewBoxHeight,
      )
    : null;

  return (
    <div className="space-y-3">
      <div className="flex items-center gap-2 text-xs">
        <span className="text-slate-600 dark:text-slate-400">{t('Bucket:')}</span>
        <select
          aria-label={t('Histogram bucket size')}
          value={bucket}
          onChange={(e) => {
            if (isHistogramBucketSize(e.target.value)) {
              onChangeBucket(e.target.value);
            }
          }}
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-1 text-xs"
        >
          <option value="hour">{t('Hour')}</option>
          <option value="day">{t('Day')}</option>
        </select>
      </div>

      <QueryStateGuard
        isLoading={isLoading}
        isError={isError}
        error={error}
        hasData={data !== undefined}
        loadingLabel={t('Building histogram…')}
        title={t('Unable to load histogram report')}
        onRetry={onRetry}
      >
        <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-4">
          {data && chart.columns.length > 0 ? (
            <>
              <div
                className="relative mx-auto w-full"
                style={{ maxWidth: `${Math.round((chart.viewBoxWidth / chart.viewBoxHeight) * 224)}px` }}
              >
                <svg
                  viewBox={`0 0 ${chart.viewBoxWidth} ${chart.viewBoxHeight}`}
                  role="img"
                  tabIndex={0}
                  aria-label={t('Alert histogram chart')}
                  className="block h-auto w-full select-none"
                  data-testid="reports-histogram-svg"
                  onMouseLeave={() => setActiveColIdx(null)}
                  onFocus={() => {
                    if (safeActiveIdx === null && chart.columns.length > 0) {
                      setActiveColIdx(chart.columns.length - 1);
                    }
                  }}
                  onBlur={() => setActiveColIdx(null)}
                  onKeyDown={(e) => {
                    const next = nextTimelineIndex(safeActiveIdx, e.key, chart.columns.length);
                    if (next === undefined) return;
                    e.preventDefault();
                    setActiveColIdx(next);
                  }}
                >
                  {chart.yTicks.map((tick) => (
                    <g key={tick.value}>
                      <line
                        x1={chart.pad.left}
                        x2={chart.pad.left + chart.plotW}
                        y1={tick.y}
                        y2={tick.y}
                        stroke="currentColor"
                        className="text-slate-200 dark:text-slate-800"
                        strokeWidth="1"
                      />
                      <text
                        x={chart.pad.left - 6}
                        y={tick.y + 3}
                        textAnchor="end"
                        className="fill-slate-600 dark:fill-slate-400 font-mono text-[10px] tabular-nums"
                      >
                        {tick.label}
                      </text>
                    </g>
                  ))}

                  {chart.columns.map((col, idx) => (
                    <g
                      key={col.label}
                      onMouseEnter={() => setActiveColIdx(idx)}
                      className="cursor-pointer"
                    >
                      <rect
                        x={col.slotX}
                        y={chart.pad.top}
                        width={col.slotWidth}
                        height={chart.plotH}
                        fill={safeActiveIdx === idx ? '#0ea5e9' : 'transparent'}
                        fillOpacity={safeActiveIdx === idx ? 0.08 : 0}
                      />
                      {col.bars.map((bar) => (
                        <rect
                          key={bar.key}
                          x={bar.x}
                          y={bar.y}
                          width={bar.width}
                          height={bar.height}
                          fill={bar.color}
                          opacity={safeActiveIdx === null || safeActiveIdx === idx ? 0.95 : 0.45}
                        />
                      ))}
                    </g>
                  ))}

                  {chart.xTicks.map((tick) => (
                    <text
                      key={`${tick.label}-${tick.x.toFixed(1)}`}
                      x={tick.x}
                      y={chart.viewBoxHeight - 8}
                      textAnchor={tick.textAnchor}
                      className="fill-slate-600 dark:fill-slate-400 font-mono text-[10px] tabular-nums"
                    >
                      {tick.label}
                    </text>
                  ))}
                </svg>

                {activeCol && popoverPos && (
                  <div
                    data-testid="histogram-tooltip"
                    data-flip={popoverPos.flipLeft ? 'left' : 'right'}
                    style={
                      popoverPos.flipLeft
                        ? {
                            right: `calc(${(100 - popoverPos.leftPct).toFixed(2)}% + 10px)`,
                            top: `${popoverPos.topPct.toFixed(2)}%`,
                          }
                        : {
                            left: `calc(${popoverPos.leftPct.toFixed(2)}% + 10px)`,
                            top: `${popoverPos.topPct.toFixed(2)}%`,
                          }
                    }
                    className="pointer-events-none absolute z-10 -translate-y-1/2 rounded-lg border border-slate-200 bg-white/95 px-2.5 py-1.5 text-[11px] font-mono text-slate-800 shadow-lg backdrop-blur-xs dark:border-slate-700 dark:bg-slate-900/95 dark:text-slate-100"
                  >
                    <div className="font-semibold">{activeCol.label}</div>
                    <div className="text-[10px] text-slate-600 dark:text-slate-400 tabular-nums">
                      {t('Total transitions: {count}', { count: activeCol.total })}
                    </div>
                    {activeCol.bars.length > 0 && (
                      <div className="mt-1 space-y-0.5">
                        {activeCol.bars.map((bar) => (
                          <div key={bar.key} className="flex items-center justify-between gap-3">
                            <span className="inline-flex items-center gap-1.5">
                              <span
                                className="h-2 w-2 rounded-xs"
                                style={{ backgroundColor: bar.color }}
                              />
                              {bar.label}
                            </span>
                            <span className="font-semibold tabular-nums">{bar.count}</span>
                          </div>
                        ))}
                      </div>
                    )}
                  </div>
                )}
              </div>
              <div className="flex flex-wrap gap-3 text-[11px] font-mono text-slate-600 dark:text-slate-400">
                {HISTOGRAM_SERIES.map((s) => (
                  <span key={s.key} className="inline-flex items-center gap-1.5">
                    <span
                      className="h-2.5 w-2.5 rounded-xs"
                      style={{ backgroundColor: s.color }}
                    />
                    {s.label}
                  </span>
                ))}
                <span className="ml-auto">{t('Total transitions: {count}', { count: data.total })}</span>
              </div>
            </>
          ) : (
            <div className="py-10 text-center text-xs text-slate-600 dark:text-slate-400">
              {t('No state transitions in this window.')}
            </div>
          )}
        </div>
      </QueryStateGuard>
    </div>
  );
};
