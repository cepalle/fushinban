// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useId, useMemo, useState } from 'react';
import type { PerfdataPoint } from '../api/types';
import {
  DEFAULT_PERFDATA_PAD,
  DEFAULT_PERFDATA_WIDTH,
  computePerfdataPlot,
  findNearestPointIndex,
} from '../utils/chartGeometry';
import { formatNagiosDate, useDateFormat } from '../utils/dateFormat';
import { Trans } from '../i18n/Trans';
import { msg, t } from '../i18n/i18n';

interface Props {
  points: PerfdataPoint[];
  metric: string;
  height?: number;
}

export const PerfdataChart: React.FC<Props> = ({ points, metric, height = 220 }) => {
  const [dateFormat] = useDateFormat();
  const [hoverIdx, setHoverIdx] = useState<number | null>(null);
  const rawGradId = useId();
  // React useId() can contain colons; strip non-alphanumerics so url(#id) is always CSS/SVG safe.
  const gradId = `perfgrad-${rawGradId.replace(/[^a-zA-Z0-9_-]/g, '')}`;

  const plot = useMemo(
    () => computePerfdataPlot(points, DEFAULT_PERFDATA_WIDTH, height, DEFAULT_PERFDATA_PAD),
    [points, height],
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

  const handleOverlayMouseMove = (e: React.MouseEvent<SVGRectElement>) => {
    const svg = e.currentTarget.ownerSVGElement;
    if (!svg || xCoords.length === 0) return;
    const bounds = svg.getBoundingClientRect();
    if (bounds.width <= 0) return;
    const svgX = ((e.clientX - bounds.left) / bounds.width) * width;
    const nearest = findNearestPointIndex(xCoords, svgX);
    if (nearest !== null) {
      setHoverIdx((prev) => (prev === nearest ? prev : nearest));
    }
  };

  const hoverPoint = hoverIdx !== null ? points[hoverIdx] ?? null : null;
  const hoverX = hoverIdx !== null ? xCoords[hoverIdx] : undefined;
  const hoverY = hoverIdx !== null ? yCoords[hoverIdx] : undefined;

  return (
    <div className="space-y-2">
      <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-slate-600 dark:text-slate-400">
        <div className="flex items-center gap-2">
          <span className="font-mono text-slate-800 dark:text-slate-200 font-semibold">{metric}</span>
          {plot.hasBand && (
            <span className="rounded bg-indigo-500/15 px-1.5 py-0.5 font-mono text-[10px] text-indigo-700 dark:text-indigo-300">
              {t('hourly min/max band')}
            </span>
          )}
        </div>
        <div className="flex items-center gap-4 tabular-nums">
          <span>
            {t('last:')}{' '}
            <strong className="text-sky-700 dark:text-sky-400">
              {plot.last.toFixed(2)}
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
            {t('max:')}{' '}
            <strong>
              {plot.max.toFixed(2)}
              {plot.uom}
            </strong>
          </span>
        </div>
      </div>

      <div className="relative rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-900/60 p-2">
        <svg
          viewBox={`0 0 ${width} ${height}`}
          className="w-full h-auto"
          role="img"
          aria-label={t('Performance chart for {metric}', { metric })}
          onMouseLeave={() => setHoverIdx(null)}
        >
          <defs>
            <linearGradient id={gradId} x1="0" y1="0" x2="0" y2="1">
              <stop offset="0%" stopColor="#38bdf8" stopOpacity="0.32" />
              <stop offset="100%" stopColor="#38bdf8" stopOpacity="0.02" />
            </linearGradient>
          </defs>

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
                className="fill-slate-400 text-[10px] font-mono tabular-nums"
              >
                {tick.label}
              </text>
            </g>
          ))}

          {plot.warnY !== null && (
            <line
              x1={pad.left}
              x2={width - pad.right}
              y1={plot.warnY}
              y2={plot.warnY}
              stroke="#f59e0b"
              strokeDasharray="4 4"
              strokeWidth="1.2"
            />
          )}
          {plot.critY !== null && (
            <line
              x1={pad.left}
              x2={width - pad.right}
              y1={plot.critY}
              y2={plot.critY}
              stroke="#f43f5e"
              strokeDasharray="4 4"
              strokeWidth="1.2"
            />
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

          {hoverIdx !== null && hoverPoint && hoverX !== undefined && hoverY !== undefined && (
            <g>
              <line
                x1={hoverX}
                x2={hoverX}
                y1={pad.top}
                y2={pad.top + plotH}
                stroke="#94a3b8"
                strokeDasharray="3 3"
                strokeWidth="1"
              />
              <circle
                cx={hoverX}
                cy={hoverY}
                r="4"
                fill="#38bdf8"
                stroke="#0f172a"
                strokeWidth="1.5"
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
          />

          {firstPoint && (
            <text x={pad.left} y={height - 8} className="fill-slate-400 text-[10px] font-mono">
              {firstTimeLabel}
            </text>
          )}
          {lastPoint && (
            <text
              x={width - pad.right}
              y={height - 8}
              textAnchor="end"
              className="fill-slate-400 text-[10px] font-mono"
            >
              {lastTimeLabel}
            </text>
          )}
        </svg>

        {hoverPoint && hoverIdx !== null && (
          <div className="pointer-events-none absolute top-3 right-4 rounded-lg border border-slate-700 bg-slate-900/95 px-2.5 py-1.5 text-[11px] font-mono text-slate-200 shadow-lg">
            <div>{hoverTimeLabel}</div>
            <div className="text-sky-400 font-bold tabular-nums">
              {hoverPoint.value.toFixed(2)}
              {plot.uom}
            </div>
            {hoverPoint.min != null && hoverPoint.max != null && (
              <div className="text-[10px] text-indigo-300 tabular-nums">
                {t('min {min} · max {max}{uom}', { min: hoverPoint.min.toFixed(2), max: hoverPoint.max.toFixed(2), uom: plot.uom })}
              </div>
            )}
          </div>
        )}
      </div>
    </div>
  );
};
