// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import { useElementWidth } from '../../../hooks/useElementWidth';
import { t } from '../../../i18n/i18n';
import { formatNagiosDate, useDateFormat } from '../../../utils/dateFormat';
import { formatMeasure } from '../../../utils/numberFormat';
import { InspectLink } from '../../inspector/InspectLink';
import { inspectObject } from '../../inspector/inspectTarget';
import { computeSeriesChart, pointAt, type ChartFrame, type MeasureSeries } from '../measureSeries';

const MARGINS = { left: 58, right: 10, top: 8, bottom: 20 } as const;
const MUTED = 'fill-slate-600 font-mono text-[10px] tabular-nums dark:fill-slate-400';

/**
 * Curves of one unit on one scale. Pointing at the chart reads every curve at that time; the
 * legend gives the last values, and opens the object a curve comes from.
 */
export const SeriesChart: React.FC<{ series: readonly MeasureSeries[]; height?: number }> = ({ series, height = 190 }) => {
  const [ref, width] = useElementWidth<HTMLDivElement>(560);
  const [dateFormat] = useDateFormat();
  const [pointed, setPointed] = useState<number | null>(null);
  const [strongKey, setStrongKey] = useState<string | null>(null);
  const frame = useMemo<ChartFrame>(() => ({ width, height, ...MARGINS }), [width, height]);
  const chart = useMemo(() => computeSeriesChart(series, frame), [series, frame]);
  if (!chart) return null;

  const unit = series[0]?.unit ?? '';
  const readAt = pointed ?? chart.to;
  const values = new Map(series.map((one) => [one.key, pointAt(one.points, readAt)]));
  const right = width - MARGINS.right;
  const bottom = height - MARGINS.bottom;
  const date = (time: number) => formatNagiosDate(new Date(time).toISOString(), dateFormat);

  return (
    <div>
      <div ref={ref}>
        <svg
          width={width}
          height={height}
          role="img"
          aria-label={t('Curves of {count} measures', { count: series.length })}
          data-testid="series-chart"
          onPointerMove={(e) => {
            const at = chart.timeAt(e.clientX - e.currentTarget.getBoundingClientRect().left);
            setPointed(Math.min(Math.max(at, chart.from), chart.to));
          }}
          onPointerLeave={() => setPointed(null)}
          className="block touch-pan-y"
        >
          {chart.ticks.map(({ value, y }) => (
            <g key={value}>
              <line x1={MARGINS.left} x2={right} y1={y} y2={y} className="stroke-slate-200 dark:stroke-slate-800" />
              <text x={MARGINS.left - 8} y={y + 3} textAnchor="end" className={MUTED}>
                {formatMeasure(value, unit)}
              </text>
            </g>
          ))}
          <text x={MARGINS.left} y={height - 5} className={MUTED}>{date(chart.from)}</text>
          {width > 380 && (
            <text x={right} y={height - 5} textAnchor="end" className={MUTED}>{date(chart.to)}</text>
          )}
          {chart.lines.map(({ series: one, path }) => (
            <path
              key={one.key}
              d={path}
              fill="none"
              stroke="currentColor"
              strokeWidth={strongKey === one.key ? 3 : 2}
              strokeLinejoin="round"
              strokeLinecap="round"
              className={`${one.ink} transition-opacity ${strongKey !== null && strongKey !== one.key ? 'opacity-25' : ''}`}
            />
          ))}
          {pointed !== null && (
            <g pointerEvents="none">
              <line x1={chart.x(pointed)} x2={chart.x(pointed)} y1={MARGINS.top} y2={bottom} className="stroke-slate-500" strokeDasharray="3 3" />
              {series.map((one) => {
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
      </div>
      <p className="mb-0.5 mt-1 text-right font-mono text-[10px] tabular-nums text-slate-600 dark:text-slate-400">
        {pointed === null ? t('Last values') : date(pointed)}
      </p>
      <ul className="-mx-2">
        {series.map((one) => (
          <li key={one.key} onMouseEnter={() => setStrongKey(one.key)} onMouseLeave={() => setStrongKey(null)}>
            <InspectLink
              target={inspectObject(one.host, one.service, one.metric)}
              className="group flex items-center gap-2 rounded-lg px-2 py-0.5 text-[11px] hover:bg-slate-100 aria-[current]:bg-sky-500/10 dark:hover:bg-slate-800/70"
            >
              <span className={`h-0.5 w-4 shrink-0 rounded bg-current ${one.ink}`} aria-hidden="true" />
              <span className="min-w-0 flex-1 truncate font-mono text-slate-800 group-hover:underline dark:text-slate-200">{one.label}</span>
              <span className="shrink-0 font-mono font-semibold tabular-nums">
                {formatMeasure(values.get(one.key)?.value ?? 0, unit)}
              </span>
            </InspectLink>
          </li>
        ))}
      </ul>
    </div>
  );
};
