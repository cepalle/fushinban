// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import { PanelRightOpen } from 'lucide-react';
import { useElementWidth } from '../../../hooks/useElementWidth';
import { t } from '../../../i18n/i18n';
import {
  computeBrushTimeRange,
  computeTooltipPosition,
  formatAdaptiveAxisTime,
  nextTimelineIndex,
  rectPath,
  type PerfdataTimeWindow,
} from '../../../utils/chartGeometry';
import { formatNagiosDate, useDateFormat } from '../../../utils/dateFormat';
import { formatMeasure } from '../../../utils/numberFormat';
import { InspectLink } from '../../inspector/InspectLink';
import { inspectObject } from '../../inspector/inspectTarget';
import {
  computeMeasureStats,
  computeSeriesChart,
  measureLevel,
  pointAt,
  type ChartFrame,
  type MeasureSeries,
} from '../measureSeries';

const MARGINS = { left: 58, right: 12, top: 10, bottom: 22 } as const;
const MUTED = 'fill-slate-600 font-mono text-[10px] tabular-nums dark:fill-slate-400';

interface BrushDrag {
  readonly startX: number;
  readonly currentX: number;
}

interface Props {
  series: readonly MeasureSeries[];
  height?: number;
  onBrushZoom?: (range: PerfdataTimeWindow) => void;
}

/**
 * Curves of one unit on one scale. Pointing or focusing reads every visible curve at that time
 * with a theme-aware floating tooltip; legend items toggle individual series visibility and show
 * min / avg / p95 / max / last stats alongside an Inspector link.
 */
export const SeriesChart: React.FC<Props> = ({ series, height = 190, onBrushZoom }) => {
  const [ref, width] = useElementWidth<HTMLDivElement>(560);
  const [dateFormat] = useDateFormat();
  const [pointed, setPointed] = useState<number | null>(null);
  const [strongKey, setStrongKey] = useState<string | null>(null);
  const [hiddenKeys, setHiddenKeys] = useState<ReadonlySet<string>>(() => new Set());
  const [includeThresholds, setIncludeThresholds] = useState(false);
  const [brush, setBrush] = useState<BrushDrag | null>(null);

  const visibleSeries = useMemo(
    () => series.filter((one) => !hiddenKeys.has(one.key)),
    [series, hiddenKeys],
  );
  const statsByKey = useMemo(
    () => new Map(series.map((one) => [one.key, computeMeasureStats(one.points)])),
    [series],
  );
  const frame = useMemo<ChartFrame>(() => ({ width, height, ...MARGINS }), [width, height]);
  const chart = useMemo(
    () => computeSeriesChart(visibleSeries, frame, { includeThresholds }),
    [visibleSeries, frame, includeThresholds],
  );

  const keyboardTimes = useMemo(() => {
    const primary = visibleSeries[0];
    if (!primary || primary.points.length === 0) return [];
    const step = Math.max(1, Math.floor(primary.points.length / 40));
    const sampled: number[] = [];
    for (let i = 0; i < primary.points.length; i += step) {
      const pt = primary.points[i];
      if (pt) sampled.push(pt.time);
    }
    const last = primary.points[primary.points.length - 1];
    if (last && sampled[sampled.length - 1] !== last.time) sampled.push(last.time);
    return sampled;
  }, [visibleSeries]);

  if (series.length === 0) return null;

  const unit = series[0]?.unit ?? '';
  const right = width - MARGINS.right;
  const bottom = height - MARGINS.bottom;
  const plotW = Math.max(1, width - MARGINS.left - MARGINS.right);
  const plotH = Math.max(1, height - MARGINS.top - MARGINS.bottom);
  const readAt = pointed ?? chart?.to ?? 0;
  const values = new Map(visibleSeries.map((one) => [one.key, pointAt(one.points, readAt)]));
  const date = (time: number) => formatNagiosDate(new Date(time).toISOString(), dateFormat);
  const spanMs = chart ? Math.max(0, chart.to - chart.from) : 0;

  const toggleSeries = (key: string) => {
    setHiddenKeys((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  };

  const handlePointerToTime = (clientX: number, svg: SVGSVGElement) => {
    if (!chart) return;
    const rect = svg.getBoundingClientRect();
    const localX = clientX - rect.left;
    const at = chart.timeAt(localX);
    setPointed(Math.min(Math.max(at, chart.from), chart.to));
  };

  const handleKeyDown = (e: React.KeyboardEvent<SVGSVGElement>) => {
    if (keyboardTimes.length === 0) return;
    const currentIdx =
      pointed === null
        ? null
        : keyboardTimes.reduce(
            (bestIdx, ts, idx) =>
              Math.abs(ts - pointed) < Math.abs((keyboardTimes[bestIdx] ?? ts) - pointed)
                ? idx
                : bestIdx,
            0,
          );
    const nextIdx = nextTimelineIndex(currentIdx, e.key, keyboardTimes.length);
    if (nextIdx === undefined) return;
    e.preventDefault();
    setPointed(nextIdx === null ? null : (keyboardTimes[nextIdx] ?? null));
  };

  const thresholdLabelY = (lineY: number): number =>
    lineY < MARGINS.top + 14 ? lineY + 11 : lineY - 4;

  const tooltipPos = (() => {
    if (!chart || pointed === null) return null;
    const firstVal = visibleSeries
      .map((one) => values.get(one.key))
      .find((pt) => pt !== undefined);
    const py = firstVal ? chart.y(firstVal.value) : MARGINS.top + plotH / 2;
    return computeTooltipPosition(chart.x(pointed), py, width, height);
  })();

  const brushRect =
    brush !== null && Math.abs(brush.currentX - brush.startX) >= 4
      ? {
          x: Math.min(brush.startX, brush.currentX),
          w: Math.abs(brush.currentX - brush.startX),
        }
      : null;

  return (
    <div className="space-y-1.5">
      {chart && (chart.offScaleThresholds.length > 0 || (includeThresholds && (chart.warn !== undefined || chart.crit !== undefined))) && (
        <div className="flex flex-wrap items-center justify-end gap-1.5">
          {chart.offScaleThresholds.map((th) => (
            <button
              key={th.kind}
              type="button"
              data-testid={`series-offscale-${th.kind}`}
              onClick={() => setIncludeThresholds(true)}
              title={t('Click to include thresholds in Y-axis')}
              className={`inline-flex items-center gap-1 rounded border px-1.5 py-0.5 font-mono text-[10px] font-medium ${
                th.kind === 'crit'
                  ? 'border-rose-500/35 bg-rose-500/10 text-rose-700 hover:bg-rose-500/20 dark:text-rose-300'
                  : 'border-amber-500/35 bg-amber-500/10 text-amber-800 hover:bg-amber-500/20 dark:text-amber-300'
              }`}
            >
              <span aria-hidden="true">{th.direction === 'above' ? '↑' : '↓'}</span>
              {th.kind === 'crit' ? 'CRIT' : 'WARN'} {formatMeasure(th.value, unit)}
            </button>
          ))}
          {includeThresholds && (
            <button
              type="button"
              onClick={() => setIncludeThresholds(false)}
              className="rounded border border-slate-300 dark:border-slate-700 px-1.5 py-0.5 text-[10px] font-medium text-slate-600 hover:bg-slate-100 dark:text-slate-300 dark:hover:bg-slate-800"
            >
              {t('Fit to data')}
            </button>
          )}
        </div>
      )}

      <div ref={ref} className="relative">
        {chart ? (
          <>
            <svg
              width={width}
              height={height}
              role="img"
              tabIndex={0}
              aria-label={t('Curves of {count} measures', { count: visibleSeries.length })}
              data-testid="series-chart"
              onFocus={() => {
                if (pointed === null && keyboardTimes.length > 0) {
                  setPointed(keyboardTimes[keyboardTimes.length - 1] ?? chart.to);
                }
              }}
              onBlur={() => setPointed(null)}
              onKeyDown={handleKeyDown}
              onMouseMove={(e) => handlePointerToTime(e.clientX, e.currentTarget)}
              onMouseLeave={() => {
                if (brush === null) setPointed(null);
              }}
              onPointerDown={(e) => {
                if (!onBrushZoom || e.button !== 0) return;
                const rect = e.currentTarget.getBoundingClientRect();
                const localX = Math.max(MARGINS.left, Math.min(right, e.clientX - rect.left));
                setBrush({ startX: localX, currentX: localX });
                try {
                  e.currentTarget.setPointerCapture(e.pointerId);
                } catch {
                  // ignore synthetic pointer capture failure
                }
              }}
              onPointerMove={(e) => {
                handlePointerToTime(e.clientX, e.currentTarget);
                if (brush !== null) {
                  const rect = e.currentTarget.getBoundingClientRect();
                  const localX = Math.max(MARGINS.left, Math.min(right, e.clientX - rect.left));
                  setBrush((prev) => (prev ? { ...prev, currentX: localX } : null));
                }
              }}
              onPointerUp={(e) => {
                if (brush === null) return;
                try {
                  if (e.currentTarget.hasPointerCapture(e.pointerId)) {
                    e.currentTarget.releasePointerCapture(e.pointerId);
                  }
                } catch {
                  // ignore
                }
                const rect = e.currentTarget.getBoundingClientRect();
                const endX = Math.max(MARGINS.left, Math.min(right, e.clientX - rect.left));
                const nextRange = computeBrushTimeRange(
                  brush.startX,
                  endX,
                  chart.from,
                  chart.to,
                  MARGINS.left,
                  plotW,
                );
                setBrush(null);
                if (nextRange && onBrushZoom) onBrushZoom(nextRange);
              }}
              onPointerCancel={() => setBrush(null)}
              onPointerLeave={() => {
                if (brush === null) setPointed(null);
              }}
              className={`block touch-pan-y select-none ${onBrushZoom ? 'cursor-crosshair' : ''}`}
            >
              {chart.thresholdBands.map((band) => (
                <path
                  key={band.kind}
                  data-testid={`series-band-${band.kind}`}
                  d={rectPath(MARGINS.left, band.y, plotW, band.height)}
                  fill={band.kind === 'crit' ? '#f43f5e' : '#f59e0b'}
                  fillOpacity={band.kind === 'crit' ? 0.12 : 0.1}
                  pointerEvents="none"
                />
              ))}

              {chart.ticks.map(({ value, y }) => (
                <g key={value}>
                  <line
                    x1={MARGINS.left}
                    x2={right}
                    y1={y}
                    y2={y}
                    className="stroke-slate-200 dark:stroke-slate-800"
                  />
                  <text x={MARGINS.left - 8} y={y + 3} textAnchor="end" className={MUTED}>
                    {formatMeasure(value, unit)}
                  </text>
                </g>
              ))}

              {chart.warnY !== null && chart.warn !== undefined && (
                <g pointerEvents="none">
                  <line
                    x1={MARGINS.left}
                    x2={right}
                    y1={chart.warnY}
                    y2={chart.warnY}
                    stroke="#f59e0b"
                    strokeDasharray="4 4"
                    strokeWidth="1.2"
                  />
                  <text
                    x={right - 4}
                    y={thresholdLabelY(chart.warnY)}
                    textAnchor="end"
                    data-testid="series-warn-label"
                    className="fill-amber-700 dark:fill-amber-400 font-mono text-[9px] font-semibold tabular-nums"
                  >
                    WARN {formatMeasure(chart.warn, unit)}
                  </text>
                </g>
              )}

              {chart.critY !== null && chart.crit !== undefined && (
                <g pointerEvents="none">
                  <line
                    x1={MARGINS.left}
                    x2={right}
                    y1={chart.critY}
                    y2={chart.critY}
                    stroke="#f43f5e"
                    strokeDasharray="4 4"
                    strokeWidth="1.2"
                  />
                  <text
                    x={right - 4}
                    y={thresholdLabelY(chart.critY)}
                    textAnchor="end"
                    data-testid="series-crit-label"
                    className="fill-rose-700 dark:fill-rose-400 font-mono text-[9px] font-semibold tabular-nums"
                  >
                    CRIT {formatMeasure(chart.crit, unit)}
                  </text>
                </g>
              )}

              {chart.xTicks.map((tick) => (
                <text
                  key={`${tick.timeMs}-${tick.x.toFixed(1)}`}
                  x={tick.x}
                  y={height - 5}
                  textAnchor={tick.textAnchor}
                  data-testid="series-x-tick"
                  className={MUTED}
                >
                  {formatAdaptiveAxisTime(tick.timeMs, spanMs, dateFormat, width <= 380)}
                </text>
              ))}

              {chart.lines.map(({ series: one, path }) => (
                <g key={one.key}>
                  <path
                    d={path}
                    fill="none"
                    stroke="currentColor"
                    strokeWidth={strongKey === one.key ? 3 : 2}
                    strokeLinejoin="round"
                    strokeLinecap="round"
                    className={`${one.ink} transition-opacity ${strongKey !== null && strongKey !== one.key ? 'opacity-25' : ''}`}
                  />
                  {one.points.length <= 2 &&
                    one.points.map((pt, idx) => (
                      <circle
                        key={`${pt.time}-${idx}`}
                        cx={chart.x(pt.time)}
                        cy={chart.y(pt.value)}
                        r={3.5}
                        fill="currentColor"
                        strokeWidth={1.5}
                        className={`stroke-white dark:stroke-slate-900 ${one.ink}`}
                      />
                    ))}
                </g>
              ))}

              {brushRect && (
                <path
                  data-testid="series-brush-selection"
                  d={rectPath(brushRect.x, MARGINS.top, brushRect.w, plotH)}
                  fill="#0ea5e9"
                  fillOpacity="0.18"
                  stroke="#0284c7"
                  strokeWidth="1"
                  pointerEvents="none"
                />
              )}

              {pointed !== null && (
                <g pointerEvents="none">
                  <line
                    x1={chart.x(pointed)}
                    x2={chart.x(pointed)}
                    y1={MARGINS.top}
                    y2={bottom}
                    className="stroke-slate-500"
                    strokeDasharray="3 3"
                  />
                  {visibleSeries.map((one) => {
                    const point = values.get(one.key);
                    return (
                      point && (
                        <circle
                          key={one.key}
                          cx={chart.x(point.time)}
                          cy={chart.y(point.value)}
                          r={4}
                          fill="currentColor"
                          strokeWidth={2}
                          className={`stroke-white dark:stroke-slate-900 ${one.ink}`}
                        />
                      )
                    );
                  })}
                </g>
              )}
            </svg>

            {pointed !== null && tooltipPos && brush === null && (
              <div
                data-testid="series-tooltip"
                data-flip={tooltipPos.flipLeft ? 'left' : 'right'}
                style={
                  tooltipPos.flipLeft
                    ? {
                        right: `calc(${(100 - tooltipPos.leftPct).toFixed(2)}% + 10px)`,
                        top: `${tooltipPos.topPct.toFixed(2)}%`,
                      }
                    : {
                        left: `calc(${tooltipPos.leftPct.toFixed(2)}% + 10px)`,
                        top: `${tooltipPos.topPct.toFixed(2)}%`,
                      }
                }
                className="pointer-events-none absolute z-10 max-w-60 -translate-y-1/2 rounded-lg border border-slate-200 bg-white/95 px-2.5 py-1.5 text-[11px] font-mono text-slate-800 shadow-lg backdrop-blur-xs dark:border-slate-700 dark:bg-slate-900/95 dark:text-slate-100"
              >
                <div className="mb-1 text-[10px] text-slate-600 dark:text-slate-400">
                  {date(pointed)}
                </div>
                <div className="space-y-0.5">
                  {visibleSeries.map((one) => {
                    const pt = values.get(one.key);
                    const lvl = pt ? measureLevel(pt.value, one.warn, one.crit) : 'ok';
                    return (
                      <div key={one.key} className="flex items-center justify-between gap-2">
                        <span className="flex min-w-0 items-center gap-1.5">
                          <span
                            className={`h-2 w-2 shrink-0 rounded-full bg-current ${one.ink}`}
                            aria-hidden="true"
                          />
                          <span className="truncate">{one.label}</span>
                        </span>
                        <span
                          className={`shrink-0 font-semibold tabular-nums ${
                            lvl === 'critical'
                              ? 'text-rose-700 dark:text-rose-400'
                              : lvl === 'warning'
                                ? 'text-amber-700 dark:text-amber-400'
                                : ''
                          }`}
                        >
                          {pt ? formatMeasure(pt.value, unit) : '—'}
                        </span>
                      </div>
                    );
                  })}
                </div>
              </div>
            )}
          </>
        ) : (
          <div className="flex h-36 flex-col items-center justify-center gap-2 rounded-lg border border-dashed border-slate-300 dark:border-slate-800 text-xs text-slate-600 dark:text-slate-400">
            <span>{t('All series hidden')}</span>
            <button
              type="button"
              onClick={() => setHiddenKeys(new Set())}
              className="rounded-md border border-slate-300 dark:border-slate-700 px-2 py-0.5 text-[11px] font-medium text-sky-700 hover:bg-slate-100 dark:text-sky-400 dark:hover:bg-slate-800"
            >
              {t('Show all')}
            </button>
          </div>
        )}
      </div>

      <p className="mb-0.5 text-right font-mono text-[10px] tabular-nums text-slate-600 dark:text-slate-400">
        {pointed === null ? t('Last values') : date(pointed)}
      </p>

      <ul className="-mx-2 space-y-0.5">
        {series.map((one) => {
          const isHidden = hiddenKeys.has(one.key);
          const stats = statsByKey.get(one.key);
          const activeVal = values.get(one.key)?.value ?? stats?.last ?? 0;
          return (
            <li
              key={one.key}
              onMouseEnter={() => {
                if (!isHidden) setStrongKey(one.key);
              }}
              onMouseLeave={() => setStrongKey(null)}
              className="rounded-lg px-2 py-1 hover:bg-slate-100/80 dark:hover:bg-slate-800/60"
            >
              <div className="flex items-center gap-2 text-[11px]">
                <button
                  type="button"
                  aria-pressed={!isHidden}
                  onClick={() => toggleSeries(one.key)}
                  className={`flex min-w-0 flex-1 items-center gap-2 text-left ${
                    isHidden ? 'opacity-45 line-through' : ''
                  }`}
                >
                  <span
                    className={`h-0.5 w-4 shrink-0 rounded bg-current ${one.ink}`}
                    aria-hidden="true"
                  />
                  <span className="min-w-0 flex-1 truncate font-mono text-slate-800 dark:text-slate-200">
                    {one.label}
                  </span>
                </button>
                <span className="shrink-0 font-mono font-semibold tabular-nums text-slate-800 dark:text-slate-100">
                  {formatMeasure(activeVal, unit)}
                </span>
                <InspectLink
                  target={inspectObject(one.host, one.service, one.metric)}
                  aria-label={t('Inspect {label}', { label: one.label })}
                  title={t('Inspect {label}', { label: one.label })}
                  className="shrink-0 rounded p-0.5 text-slate-500 hover:bg-slate-200 hover:text-sky-700 dark:text-slate-400 dark:hover:bg-slate-700 dark:hover:text-sky-400"
                >
                  <PanelRightOpen className="h-3.5 w-3.5" aria-hidden="true" />
                </InspectLink>
              </div>
              {stats && stats.count > 0 && (
                <div className="mt-0.5 flex flex-wrap items-center gap-x-3 gap-y-0.5 pl-6 font-mono text-[10px] tabular-nums text-slate-600 dark:text-slate-400">
                  <span>
                    {t('min:')} {formatMeasure(stats.min, unit)}
                  </span>
                  <span>
                    {t('avg:')} {formatMeasure(stats.avg, unit)}
                  </span>
                  <span>
                    {t('p95:')} {formatMeasure(stats.p95, unit)}
                  </span>
                  <span>
                    {t('max:')} {formatMeasure(stats.max, unit)}
                  </span>
                  <span>
                    {t('last:')} {formatMeasure(stats.last, unit)}
                  </span>
                </div>
              )}
            </li>
          );
        })}
      </ul>
    </div>
  );
};
