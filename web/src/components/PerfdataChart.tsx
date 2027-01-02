// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useId, useMemo, useState } from 'react';
import type { PerfdataPoint } from '../api/types';
import {
  DEFAULT_PERFDATA_PAD,
  DEFAULT_PERFDATA_WIDTH,
  computeBrushTimeRange,
  computeChartStateMarkers,
  computePerfdataPlot,
  computeTooltipPosition,
  findNearestPointIndex,
  formatAdaptiveAxisTime,
  nextTimelineIndex,
  rectPath,
  type PerfdataStateMarker,
  type PerfdataTimeWindow,
  type YScaleMode,
} from '../utils/chartGeometry';
import { formatNagiosDate, useDateFormat } from '../utils/dateFormat';
import { measureLevel } from './portal/measureSeries';
import { Trans } from '../i18n/Trans';
import { msg, t, type Message } from '../i18n/i18n';

interface Props {
  points: PerfdataPoint[];
  metric: string;
  height?: number;
  yScaleMode?: YScaleMode;
  onYScaleModeChange?: (mode: YScaleMode) => void;
  onBrushZoom?: (range: PerfdataTimeWindow) => void;
  stateMarkers?: readonly PerfdataStateMarker[];
}

const SCALE_MODES: ReadonlyArray<{ readonly value: YScaleMode; readonly label: Message }> = [
  { value: 'auto', label: msg('Data') },
  { value: 'thresholds', label: msg('Thresholds') },
  { value: 'zero', label: msg('Zero') },
];

interface BrushDrag {
  readonly startX: number;
  readonly currentX: number;
}

export const PerfdataChart: React.FC<Props> = ({
  points,
  metric,
  height = 220,
  yScaleMode: controlledScaleMode,
  onYScaleModeChange,
  onBrushZoom,
  stateMarkers,
}) => {
  const [dateFormat] = useDateFormat();
  const [hoverIdx, setHoverIdx] = useState<number | null>(null);
  const [hoveredMarkerIdx, setHoveredMarkerIdx] = useState<number | null>(null);
  const [showStateMarkers, setShowStateMarkers] = useState(true);
  const [internalScaleMode, setInternalScaleMode] = useState<YScaleMode>('auto');
  const [brush, setBrush] = useState<BrushDrag | null>(null);
  const rawGradId = useId();
  // React useId() can contain colons; strip non-alphanumerics so url(#id) is always CSS/SVG safe.
  const gradId = `perfgrad-${rawGradId.replace(/[^a-zA-Z0-9_-]/g, '')}`;

  const yScaleMode = controlledScaleMode ?? internalScaleMode;
  const setYScaleMode = (next: YScaleMode) => {
    if (onYScaleModeChange) onYScaleModeChange(next);
    else setInternalScaleMode(next);
  };

  const plot = useMemo(
    () =>
      computePerfdataPlot(
        points,
        DEFAULT_PERFDATA_WIDTH,
        height,
        DEFAULT_PERFDATA_PAD,
        yScaleMode,
      ),
    [points, height, yScaleMode],
  );

  const firstTimeLabel = useMemo(
    () => (points[0] ? formatNagiosDate(points[0].time, dateFormat) : ''),
    [points, dateFormat],
  );
  const lastTimeLabel = useMemo(() => {
    const last = points[points.length - 1];
    return last ? formatNagiosDate(last.time, dateFormat) : '';
  }, [points, dateFormat]);
  const hoverTimeLabel = useMemo(() => {
    if (hoverIdx === null) return '';
    const p = points[hoverIdx];
    return p ? formatNagiosDate(p.time, dateFormat) : '';
  }, [points, hoverIdx, dateFormat]);

  const positionedMarkers = useMemo(() => {
    if (!plot || !plot.hasValidTimestamps || !stateMarkers || stateMarkers.length === 0) {
      return [];
    }
    return computeChartStateMarkers(
      stateMarkers,
      plot.minTs,
      plot.maxTs,
      plot.pad.left,
      plot.plotW,
    );
  }, [plot, stateMarkers]);

  if (!plot || points.length === 0) {
    return (
      <div className="flex h-44 items-center justify-center rounded-xl border border-dashed border-slate-300 dark:border-slate-800 text-sm text-slate-600 dark:text-slate-400">
        <Trans
          message={msg('Waiting for perfdata samples for {metric}…')}
          values={{
            metric: <span className="mx-1 font-mono">{metric || t('metric')}</span>,
          }}
        />
      </div>
    );
  }

  const firstPoint = points[0];
  const lastPoint = points[points.length - 1];
  const { width, pad, plotW, plotH, xCoords, yCoords } = plot;
  const hasThresholds = plot.warn !== undefined || plot.crit !== undefined;
  const spanMs = Math.max(0, plot.maxTs - plot.minTs);

  const clientXToSvgX = (clientX: number, svg: SVGSVGElement | null): number | null => {
    if (!svg) return null;
    const bounds = svg.getBoundingClientRect();
    if (bounds.width <= 0) return null;
    return ((clientX - bounds.left) / bounds.width) * width;
  };

  const updateHoverFromClientX = (clientX: number, svg: SVGSVGElement | null) => {
    if (xCoords.length === 0) return;
    const svgX = clientXToSvgX(clientX, svg);
    if (svgX === null) return;
    const nearest = findNearestPointIndex(xCoords, svgX);
    if (nearest !== null) {
      setHoverIdx((prev) => (prev === nearest ? prev : nearest));
    }
  };

  const handleOverlayMouseMove = (e: React.MouseEvent<SVGRectElement>) => {
    updateHoverFromClientX(e.clientX, e.currentTarget.ownerSVGElement);
  };

  const handleOverlayPointerDown = (e: React.PointerEvent<SVGRectElement>) => {
    if (!onBrushZoom || !plot.hasValidTimestamps || e.button !== 0) return;
    const svgX = clientXToSvgX(e.clientX, e.currentTarget.ownerSVGElement);
    if (svgX === null) return;
    const clampedX = Math.max(pad.left, Math.min(pad.left + plotW, svgX));
    setBrush({ startX: clampedX, currentX: clampedX });
    try {
      e.currentTarget.setPointerCapture(e.pointerId);
    } catch {
      // pointer capture may be unsupported in synthetic environments
    }
  };

  const handleOverlayPointerMove = (e: React.PointerEvent<SVGRectElement>) => {
    const svg = e.currentTarget.ownerSVGElement;
    updateHoverFromClientX(e.clientX, svg);
    if (brush !== null) {
      const svgX = clientXToSvgX(e.clientX, svg);
      if (svgX !== null) {
        const clampedX = Math.max(pad.left, Math.min(pad.left + plotW, svgX));
        setBrush((prev) => (prev ? { ...prev, currentX: clampedX } : null));
      }
    }
  };

  const finishBrush = (clientX: number, target: SVGRectElement, pointerId: number) => {
    if (brush === null) return;
    try {
      if (target.hasPointerCapture(pointerId)) {
        target.releasePointerCapture(pointerId);
      }
    } catch {
      // ignore synthetic release errors
    }
    const svgX = clientXToSvgX(clientX, target.ownerSVGElement);
    const endX = svgX !== null ? Math.max(pad.left, Math.min(pad.left + plotW, svgX)) : brush.currentX;
    const nextRange = computeBrushTimeRange(
      brush.startX,
      endX,
      plot.minTs,
      plot.maxTs,
      pad.left,
      plotW,
    );
    setBrush(null);
    if (nextRange && onBrushZoom) {
      onBrushZoom(nextRange);
    }
  };

  const handleSvgKeyDown = (e: React.KeyboardEvent<SVGSVGElement>) => {
    const next = nextTimelineIndex(hoverIdx, e.key, points.length);
    if (next === undefined) return;
    e.preventDefault();
    setHoverIdx(next);
  };

  const hoverPoint = hoverIdx !== null ? points[hoverIdx] ?? null : null;
  const hoverX = hoverIdx !== null ? xCoords[hoverIdx] : undefined;
  const hoverY = hoverIdx !== null ? yCoords[hoverIdx] : undefined;
  const hoverLevel = hoverPoint ? measureLevel(hoverPoint.value, plot.warn, plot.crit) : 'ok';
  const tooltipPos =
    hoverX !== undefined && hoverY !== undefined
      ? computeTooltipPosition(hoverX, hoverY, width, height)
      : null;

  const visibleMarkers = showStateMarkers ? positionedMarkers : [];
  const hoveredMarker =
    hoveredMarkerIdx !== null && hoveredMarkerIdx < visibleMarkers.length
      ? visibleMarkers[hoveredMarkerIdx] ?? null
      : null;
  const markerTooltipPos = hoveredMarker
    ? computeTooltipPosition(hoveredMarker.x, pad.top, width, height)
    : null;
  const nearbyHoverMarker =
    hoverX !== undefined && visibleMarkers.length > 0
      ? visibleMarkers.find((m) => Math.abs(m.x - hoverX) <= 14) ?? null
      : null;

  const brushRect =
    brush !== null && Math.abs(brush.currentX - brush.startX) >= 4
      ? {
          x: Math.min(brush.startX, brush.currentX),
          w: Math.abs(brush.currentX - brush.startX),
        }
      : null;

  const thresholdLabelY = (lineY: number): number =>
    lineY < pad.top + 14 ? lineY + 11 : lineY - 4;

  return (
    <div className="space-y-2">
      <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-slate-600 dark:text-slate-400">
        <div className="flex flex-wrap items-center gap-2">
          <span className="font-mono text-slate-800 dark:text-slate-200 font-semibold">{metric}</span>
          {plot.hasBand && (
            <span className="rounded bg-indigo-500/15 px-1.5 py-0.5 font-mono text-[10px] text-indigo-700 dark:text-indigo-300">
              {t('hourly min/max band')}
            </span>
          )}
          {positionedMarkers.length > 0 && (
            <button
              type="button"
              data-testid="perfdata-state-markers-toggle"
              aria-pressed={showStateMarkers}
              onClick={() => {
                setShowStateMarkers((prev) => !prev);
                setHoveredMarkerIdx(null);
              }}
              className={`inline-flex items-center gap-1 rounded border px-1.5 py-0.5 font-mono text-[10px] font-medium transition-colors ${
                showStateMarkers
                  ? 'border-violet-500/40 bg-violet-500/10 text-violet-800 hover:bg-violet-500/20 dark:text-violet-300'
                  : 'border-slate-300 bg-slate-100 text-slate-600 hover:bg-slate-200 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-400 dark:hover:bg-slate-700'
              }`}
            >
              {t('{count} state transition(s)', { count: positionedMarkers.length })}
            </button>
          )}
          {plot.offScaleThresholds.map((th) => (
            <button
              key={th.kind}
              type="button"
              data-testid={`perfdata-offscale-${th.kind}`}
              onClick={() => setYScaleMode('thresholds')}
              title={t('Click to include thresholds in Y-axis')}
              className={`inline-flex items-center gap-1 rounded border px-1.5 py-0.5 font-mono text-[10px] font-medium transition-colors ${
                th.kind === 'crit'
                  ? 'border-rose-500/35 bg-rose-500/10 text-rose-700 hover:bg-rose-500/20 dark:text-rose-300'
                  : 'border-amber-500/35 bg-amber-500/10 text-amber-800 hover:bg-amber-500/20 dark:text-amber-300'
              }`}
            >
              <span aria-hidden="true">{th.direction === 'above' ? '↑' : '↓'}</span>
              {th.kind === 'crit' ? 'CRIT' : 'WARN'} {th.value}
              {plot.uom}
            </button>
          ))}
        </div>

        <div className="flex flex-wrap items-center gap-3">
          <div className="flex flex-wrap items-center gap-3 tabular-nums">
            <span>
              {t('min:')}{' '}
              <strong>
                {plot.min.toFixed(2)}
                {plot.uom}
              </strong>
            </span>
            <span>
              {t('avg:')}{' '}
              <strong>
                {plot.avg.toFixed(2)}
                {plot.uom}
              </strong>
            </span>
            <span>
              {t('p95:')}{' '}
              <strong>
                {plot.p95.toFixed(2)}
                {plot.uom}
              </strong>
            </span>
            <span>
              {t('max:')}{' '}
              <strong>
                {plot.max.toFixed(2)}
                {plot.uom}
              </strong>
            </span>
            <span>
              {t('last:')}{' '}
              <strong className="text-sky-700 dark:text-sky-400">
                {plot.last.toFixed(2)}
                {plot.uom}
              </strong>
            </span>
          </div>

          <div
            className="inline-flex items-center rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-100/80 dark:bg-slate-900 p-0.5"
            role="group"
            aria-label={t('Y-axis scale')}
          >
            {SCALE_MODES.map((m) => {
              const disabled = m.value === 'thresholds' && !hasThresholds;
              const active = yScaleMode === m.value;
              return (
                <button
                  key={m.value}
                  type="button"
                  disabled={disabled}
                  aria-pressed={active}
                  onClick={() => setYScaleMode(m.value)}
                  className={`rounded-md px-2 py-0.5 text-[10px] font-medium transition-colors disabled:opacity-40 ${
                    active
                      ? 'bg-white text-slate-900 shadow-xs dark:bg-slate-700 dark:text-white'
                      : 'text-slate-600 hover:text-slate-900 dark:text-slate-400 dark:hover:text-slate-200'
                  }`}
                >
                  {t(m.label)}
                </button>
              );
            })}
          </div>
        </div>
      </div>

      <div className="relative rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-900/60 p-2">
        <svg
          viewBox={`0 0 ${width} ${height}`}
          className={`w-full h-auto select-none ${onBrushZoom && plot.hasValidTimestamps ? 'cursor-crosshair' : ''}`}
          role="img"
          tabIndex={0}
          aria-label={t('Performance chart for {metric}', { metric })}
          onMouseLeave={() => {
            setHoverIdx(null);
            if (brush === null) return;
          }}
          onBlur={() => setHoverIdx(null)}
          onKeyDown={handleSvgKeyDown}
        >
          <defs>
            <linearGradient id={gradId} x1="0" y1="0" x2="0" y2="1">
              <stop offset="0%" stopColor="#38bdf8" stopOpacity="0.32" />
              <stop offset="100%" stopColor="#38bdf8" stopOpacity="0.02" />
            </linearGradient>
          </defs>

          {plot.thresholdBands.map((band) => (
            <path
              key={band.kind}
              data-testid={`perfdata-band-${band.kind}`}
              d={rectPath(pad.left, band.y, plotW, band.height)}
              fill={band.kind === 'crit' ? '#f43f5e' : '#f59e0b'}
              fillOpacity={band.kind === 'crit' ? 0.12 : 0.1}
              pointerEvents="none"
            />
          ))}

          {plot.yTicks.map((tick) => (
            <g key={tick.ratio}>
              <line
                x1={pad.left}
                x2={width - pad.right}
                y1={tick.y}
                y2={tick.y}
                stroke="currentColor"
                className="text-slate-200 dark:text-slate-800"
                strokeWidth="1"
              />
              <text
                x={pad.left - 8}
                y={tick.y + 3}
                textAnchor="end"
                className="fill-slate-600 dark:fill-slate-400 text-[10px] font-mono tabular-nums"
              >
                {tick.label}
              </text>
            </g>
          ))}

          {plot.warnY !== null && plot.warn !== undefined && (
            <g pointerEvents="none">
              <line
                x1={pad.left}
                x2={width - pad.right}
                y1={plot.warnY}
                y2={plot.warnY}
                stroke="#f59e0b"
                strokeDasharray="4 4"
                strokeWidth="1.2"
              />
              <text
                x={width - pad.right - 4}
                y={thresholdLabelY(plot.warnY)}
                textAnchor="end"
                data-testid="perfdata-warn-label"
                className="fill-amber-700 dark:fill-amber-400 text-[9px] font-mono font-semibold tabular-nums"
              >
                WARN {plot.warn}
                {plot.uom}
              </text>
            </g>
          )}
          {plot.critY !== null && plot.crit !== undefined && (
            <g pointerEvents="none">
              <line
                x1={pad.left}
                x2={width - pad.right}
                y1={plot.critY}
                y2={plot.critY}
                stroke="#f43f5e"
                strokeDasharray="4 4"
                strokeWidth="1.2"
              />
              <text
                x={width - pad.right - 4}
                y={thresholdLabelY(plot.critY)}
                textAnchor="end"
                data-testid="perfdata-crit-label"
                className="fill-rose-700 dark:fill-rose-400 text-[9px] font-mono font-semibold tabular-nums"
              >
                CRIT {plot.crit}
                {plot.uom}
              </text>
            </g>
          )}

          {plot.bandPath && (
            <path
              data-testid="perfdata-minmax-band"
              d={plot.bandPath}
              fill="#6366f1"
              fillOpacity="0.18"
              stroke="#818cf8"
              strokeOpacity="0.45"
              strokeWidth="0.8"
            />
          )}

          <path d={plot.areaPath} fill={`url(#${gradId})`} />
          <path d={plot.linePath} fill="none" stroke="#38bdf8" strokeWidth="2" strokeLinejoin="round" />

          {points.length <= 2 &&
            xCoords.map((x, idx) => {
              const y = yCoords[idx];
              if (y === undefined) return null;
              return (
                <circle
                  key={`${points[idx]?.time ?? idx}-${idx}`}
                  data-testid="perfdata-sparse-point"
                  cx={x}
                  cy={y}
                  r="4"
                  fill="#0284c7"
                  strokeWidth="1.5"
                  className="stroke-white dark:stroke-slate-900"
                />
              );
            })}

          {brushRect && (
            <path
              data-testid="perfdata-brush-selection"
              d={rectPath(brushRect.x, pad.top, brushRect.w, plotH)}
              fill="#0ea5e9"
              fillOpacity="0.18"
              stroke="#0284c7"
              strokeWidth="1"
              pointerEvents="none"
            />
          )}

          {visibleMarkers.map((m, idx) => {
            const formattedAt = formatNagiosDate(m.at, dateFormat);
            const stateSummary = m.stateType ? `${m.state} (${m.stateType})` : m.state;
            const markerTitle = m.output
              ? `${stateSummary} · ${formattedAt} · ${m.output}`
              : `${stateSummary} · ${formattedAt}`;
            const isMarkerActive = hoveredMarkerIdx === idx;
            const capY = Math.max(6, pad.top - 7);
            return (
              <g
                key={m.id}
                data-testid="perfdata-state-marker"
                data-state={m.state}
                data-state-type={m.stateType}
              >
                <title>{markerTitle}</title>
                <line
                  x1={m.x}
                  x2={m.x}
                  y1={pad.top}
                  y2={pad.top + plotH}
                  stroke={m.color}
                  strokeDasharray="3 3"
                  strokeWidth={isMarkerActive ? 1.8 : 1.2}
                  strokeOpacity={isMarkerActive ? 0.95 : 0.65}
                  pointerEvents="none"
                />
                <circle
                  cx={m.x}
                  cy={capY}
                  r={isMarkerActive ? 4.5 : 3.5}
                  fill={m.color}
                  strokeWidth={1.5}
                  tabIndex={0}
                  role="img"
                  aria-label={markerTitle}
                  onMouseEnter={() => {
                    setHoverIdx(null);
                    setHoveredMarkerIdx(idx);
                  }}
                  onMouseLeave={() => setHoveredMarkerIdx(null)}
                  onFocus={() => {
                    setHoverIdx(null);
                    setHoveredMarkerIdx(idx);
                  }}
                  onBlur={() => setHoveredMarkerIdx(null)}
                  className="cursor-pointer stroke-white dark:stroke-slate-900 focus:outline-none"
                />
              </g>
            );
          })}

          {hoverIdx !== null && hoverPoint && hoverX !== undefined && hoverY !== undefined && (
            <g pointerEvents="none">
              <line
                x1={hoverX}
                x2={hoverX}
                y1={pad.top}
                y2={pad.top + plotH}
                stroke="#64748b"
                strokeDasharray="3 3"
                strokeWidth="1"
              />
              <circle
                cx={hoverX}
                cy={hoverY}
                r="4.5"
                fill={
                  hoverLevel === 'critical'
                    ? '#f43f5e'
                    : hoverLevel === 'warning'
                      ? '#f59e0b'
                      : '#0ea5e9'
                }
                strokeWidth="2"
                className="stroke-white dark:stroke-slate-950"
              />
            </g>
          )}

          <rect
            data-testid="perfdata-hover-overlay"
            x={pad.left}
            y={pad.top}
            width={plotW}
            height={plotH}
            fill="transparent"
            onMouseMove={handleOverlayMouseMove}
            onMouseLeave={() => setHoverIdx(null)}
            onPointerDown={handleOverlayPointerDown}
            onPointerMove={handleOverlayPointerMove}
            onPointerUp={(e) => finishBrush(e.clientX, e.currentTarget, e.pointerId)}
            onPointerCancel={() => setBrush(null)}
          />

          {plot.xTicks.length > 0 ? (
            plot.xTicks.map((tick) => (
              <g key={`${tick.timeMs}-${tick.x.toFixed(1)}`}>
                <line
                  x1={tick.x}
                  x2={tick.x}
                  y1={pad.top + plotH}
                  y2={pad.top + plotH + 4}
                  stroke="currentColor"
                  className="text-slate-300 dark:text-slate-700"
                  strokeWidth="1"
                />
                <text
                  x={tick.x}
                  y={height - 8}
                  textAnchor={tick.textAnchor}
                  data-testid="perfdata-x-tick"
                  className="fill-slate-600 dark:fill-slate-400 text-[10px] font-mono tabular-nums"
                >
                  {formatAdaptiveAxisTime(tick.timeMs, spanMs, dateFormat)}
                </text>
              </g>
            ))
          ) : (
            <>
              {firstPoint && (
                <text
                  x={pad.left}
                  y={height - 8}
                  className="fill-slate-600 dark:fill-slate-400 text-[10px] font-mono"
                >
                  {firstTimeLabel}
                </text>
              )}
              {lastPoint && (
                <text
                  x={width - pad.right}
                  y={height - 8}
                  textAnchor="end"
                  className="fill-slate-600 dark:fill-slate-400 text-[10px] font-mono"
                >
                  {lastTimeLabel}
                </text>
              )}
            </>
          )}
        </svg>

        {hoverPoint && hoverIdx !== null && tooltipPos && brush === null && (
          <div
            data-testid="perfdata-tooltip"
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
            className="pointer-events-none absolute z-10 -translate-y-1/2 rounded-lg border border-slate-200 bg-white/95 px-2.5 py-1.5 text-[11px] font-mono text-slate-800 shadow-lg backdrop-blur-xs dark:border-slate-700 dark:bg-slate-900/95 dark:text-slate-100"
          >
            <div className="text-[10px] text-slate-600 dark:text-slate-400">{hoverTimeLabel}</div>
            <div
              className={`font-bold tabular-nums ${
                hoverLevel === 'critical'
                  ? 'text-rose-700 dark:text-rose-400'
                  : hoverLevel === 'warning'
                    ? 'text-amber-700 dark:text-amber-400'
                    : 'text-sky-700 dark:text-sky-400'
              }`}
            >
              {hoverPoint.value.toFixed(2)}
              {plot.uom}
            </div>
            {hoverPoint.min != null && hoverPoint.max != null && (
              <div className="text-[10px] text-indigo-700 dark:text-indigo-300 tabular-nums">
                {t('min {min} · max {max}{uom}', {
                  min: hoverPoint.min.toFixed(2),
                  max: hoverPoint.max.toFixed(2),
                  uom: plot.uom,
                })}
              </div>
            )}
            {nearbyHoverMarker && (
              <div className="mt-1 border-t border-slate-200 pt-1 text-[10px] text-slate-700 dark:border-slate-700 dark:text-slate-300">
                <span className="font-semibold" style={{ color: nearbyHoverMarker.color }}>
                  {nearbyHoverMarker.state}
                </span>
                {nearbyHoverMarker.stateType && ` (${nearbyHoverMarker.stateType})`}
              </div>
            )}
          </div>
        )}

        {hoveredMarker && markerTooltipPos && brush === null && (
          <div
            data-testid="perfdata-marker-tooltip"
            data-flip={markerTooltipPos.flipLeft ? 'left' : 'right'}
            style={
              markerTooltipPos.flipLeft
                ? {
                    right: `calc(${(100 - markerTooltipPos.leftPct).toFixed(2)}% + 10px)`,
                    top: `${markerTooltipPos.topPct.toFixed(2)}%`,
                  }
                : {
                    left: `calc(${markerTooltipPos.leftPct.toFixed(2)}% + 10px)`,
                    top: `${markerTooltipPos.topPct.toFixed(2)}%`,
                  }
            }
            className="pointer-events-none absolute z-20 max-w-xs rounded-lg border border-slate-200 bg-white/95 px-2.5 py-1.5 text-[11px] font-mono text-slate-800 shadow-lg backdrop-blur-xs dark:border-slate-700 dark:bg-slate-900/95 dark:text-slate-100"
          >
            <div className="flex items-center gap-1.5 font-semibold">
              <span
                className="h-2 w-2 shrink-0 rounded-full"
                style={{ backgroundColor: hoveredMarker.color }}
                aria-hidden="true"
              />
              <span>{hoveredMarker.state}</span>
              {hoveredMarker.stateType && (
                <span className="text-[10px] font-normal text-slate-500 dark:text-slate-400">
                  ({hoveredMarker.stateType})
                </span>
              )}
            </div>
            <div className="text-[10px] text-slate-600 dark:text-slate-400 tabular-nums">
              {formatNagiosDate(hoveredMarker.at, dateFormat)}
            </div>
            {hoveredMarker.output && (
              <div className="mt-0.5 truncate text-[10px] text-slate-700 dark:text-slate-300">
                {hoveredMarker.output}
              </div>
            )}
          </div>
        )}
      </div>
    </div>
  );
};
