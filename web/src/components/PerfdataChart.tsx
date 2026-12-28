// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useId, useMemo, useState } from 'react';
import type { PerfdataPoint } from '../api/types';

interface Props {
  points: PerfdataPoint[];
  metric: string;
  height?: number;
}

export const PerfdataChart: React.FC<Props> = ({ points, metric, height = 220 }) => {
  const [hoverIdx, setHoverIdx] = useState<number | null>(null);
  const rawGradId = useId();
  // React useId() can contain colons; strip non-alphanumerics so url(#id) is always CSS/SVG safe.
  const gradId = `perfgrad-${rawGradId.replace(/[^a-zA-Z0-9_-]/g, '')}`;

  const width = 760;
  const pad = { top: 20, right: 24, bottom: 32, left: 54 };

  const stats = useMemo(() => {
    if (points.length === 0) return null;
    const vals = points.map((p) => p.value);
    const warns = points
      .map((p) => p.warn)
      .filter((v): v is number => v !== undefined && v !== null);
    const crits = points
      .map((p) => p.crit)
      .filter((v): v is number => v !== undefined && v !== null);
    const mins = points
      .map((p) => p.min)
      .filter((v): v is number => v !== undefined && v !== null);
    const maxs = points
      .map((p) => p.max)
      .filter((v): v is number => v !== undefined && v !== null);

    const all = [...vals, ...warns, ...crits, ...mins, ...maxs];
    const minVal = Math.min(0, ...all);
    const maxRaw = Math.max(...all, 1);
    const maxVal = maxRaw * 1.12;
    const lastPoint = points[points.length - 1];
    const uom = lastPoint?.uom ?? '';
    const warn = warns.length > 0 ? warns[warns.length - 1] : undefined;
    const crit = crits.length > 0 ? crits[crits.length - 1] : undefined;
    const last = vals[vals.length - 1] ?? 0;
    const hasBand = points.some(
      (p) => p.min !== undefined && p.min !== null && p.max !== undefined && p.max !== null,
    );
    return {
      minVal,
      maxVal,
      uom,
      warn,
      crit,
      last,
      hasBand,
      max: Math.max(...vals),
      avg: vals.reduce((a, b) => a + b, 0) / vals.length,
    };
  }, [points]);

  if (!stats || points.length === 0) {
    return (
      <div className="flex h-44 items-center justify-center rounded-xl border border-dashed border-slate-300 dark:border-slate-800 text-sm text-slate-500">
        Waiting for perfdata samples for <span className="ml-1 font-mono">{metric || 'metric'}</span>…
      </div>
    );
  }

  const firstPoint = points[0];
  const lastPoint = points[points.length - 1];
  const plotW = width - pad.left - pad.right;
  const plotH = height - pad.top - pad.bottom;
  const spanY = stats.maxVal - stats.minVal || 1;
  const xFor = (i: number) =>
    pad.left + (points.length === 1 ? plotW / 2 : (i / (points.length - 1)) * plotW);
  const yFor = (v: number) => pad.top + plotH - ((v - stats.minVal) / spanY) * plotH;

  const linePath = points
    .map((p, i) => `${i === 0 ? 'M' : 'L'}${xFor(i).toFixed(1)},${yFor(p.value).toFixed(1)}`)
    .join(' ');
  const areaPath = `${linePath} L${xFor(points.length - 1).toFixed(1)},${(pad.top + plotH).toFixed(1)} L${xFor(0).toFixed(1)},${(pad.top + plotH).toFixed(1)} Z`;

  // Hourly rollup min/max envelope polygon when rollup min/max bounds exist.
  let bandPath = '';
  if (stats.hasBand && points.length > 1) {
    const upper = points
      .map((p, i) => `${i === 0 ? 'M' : 'L'}${xFor(i).toFixed(1)},${yFor(p.max ?? p.value).toFixed(1)}`)
      .join(' ');
    const lower = [...points]
      .reverse()
      .map((p, revIdx) => {
        const i = points.length - 1 - revIdx;
        return `L${xFor(i).toFixed(1)},${yFor(p.min ?? p.value).toFixed(1)}`;
      })
      .join(' ');
    bandPath = `${upper} ${lower} Z`;
  }

  const hoverPoint = hoverIdx !== null ? points[hoverIdx] ?? null : null;

  return (
    <div className="space-y-2">
      <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-slate-500 dark:text-slate-400">
        <div className="flex items-center gap-2">
          <span className="font-mono text-slate-800 dark:text-slate-200 font-semibold">{metric}</span>
          {stats.hasBand && (
            <span className="rounded bg-indigo-500/15 px-1.5 py-0.5 font-mono text-[10px] text-indigo-600 dark:text-indigo-300">
              hourly min/max band
            </span>
          )}
        </div>
        <div className="flex items-center gap-4 tabular-nums">
          <span>
            last:{' '}
            <strong className="text-sky-500 dark:text-sky-400">
              {stats.last.toFixed(2)}
              {stats.uom}
            </strong>
          </span>
          <span>
            avg:{' '}
            <strong>
              {stats.avg.toFixed(2)}
              {stats.uom}
            </strong>
          </span>
          <span>
            max:{' '}
            <strong>
              {stats.max.toFixed(2)}
              {stats.uom}
            </strong>
          </span>
        </div>
      </div>

      <div className="relative rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-900/60 p-2">
        <svg
          viewBox={`0 0 ${width} ${height}`}
          className="w-full h-auto"
          role="img"
          aria-label={`Performance chart for ${metric}`}
          onMouseLeave={() => setHoverIdx(null)}
        >
          <defs>
            <linearGradient id={gradId} x1="0" y1="0" x2="0" y2="1">
              <stop offset="0%" stopColor="#38bdf8" stopOpacity="0.32" />
              <stop offset="100%" stopColor="#38bdf8" stopOpacity="0.02" />
            </linearGradient>
          </defs>

          {[0, 0.25, 0.5, 0.75, 1].map((t) => {
            const val = stats.minVal + spanY * t;
            const y = yFor(val);
            return (
              <g key={t}>
                <line
                  x1={pad.left}
                  x2={width - pad.right}
                  y1={y}
                  y2={y}
                  stroke="currentColor"
                  className="text-slate-200 dark:text-slate-800"
                  strokeWidth="1"
                />
                <text
                  x={pad.left - 8}
                  y={y + 3}
                  textAnchor="end"
                  className="fill-slate-400 text-[10px] font-mono tabular-nums"
                >
                  {val.toFixed(val >= 100 ? 0 : 1)}
                </text>
              </g>
            );
          })}

          {stats.warn !== undefined && (
            <line
              x1={pad.left}
              x2={width - pad.right}
              y1={yFor(stats.warn)}
              y2={yFor(stats.warn)}
              stroke="#f59e0b"
              strokeDasharray="4 4"
              strokeWidth="1.2"
            />
          )}
          {stats.crit !== undefined && (
            <line
              x1={pad.left}
              x2={width - pad.right}
              y1={yFor(stats.crit)}
              y2={yFor(stats.crit)}
              stroke="#f43f5e"
              strokeDasharray="4 4"
              strokeWidth="1.2"
            />
          )}

          {bandPath && (
            <path
              data-testid="perfdata-minmax-band"
              d={bandPath}
              fill="#6366f1"
              fillOpacity="0.18"
              stroke="#818cf8"
              strokeOpacity="0.45"
              strokeWidth="0.8"
            />
          )}

          <path d={areaPath} fill={`url(#${gradId})`} />
          <path d={linePath} fill="none" stroke="#38bdf8" strokeWidth="2" strokeLinejoin="round" />

          {hoverIdx !== null && hoverPoint && (
            <g>
              <line
                x1={xFor(hoverIdx)}
                x2={xFor(hoverIdx)}
                y1={pad.top}
                y2={pad.top + plotH}
                stroke="#94a3b8"
                strokeDasharray="3 3"
                strokeWidth="1"
              />
              <circle
                cx={xFor(hoverIdx)}
                cy={yFor(hoverPoint.value)}
                r="4"
                fill="#38bdf8"
                stroke="#0f172a"
                strokeWidth="1.5"
              />
            </g>
          )}

          {points.map((_, i) => (
            <rect
              key={i}
              x={xFor(i) - Math.max(plotW / Math.max(points.length, 1) / 2, 4)}
              y={pad.top}
              width={Math.max(plotW / Math.max(points.length, 1), 8)}
              height={plotH}
              fill="transparent"
              onMouseEnter={() => setHoverIdx(i)}
            />
          ))}

          {firstPoint && (
            <text x={pad.left} y={height - 8} className="fill-slate-400 text-[10px] font-mono">
              {new Date(firstPoint.time).toLocaleString()}
            </text>
          )}
          {lastPoint && (
            <text
              x={width - pad.right}
              y={height - 8}
              textAnchor="end"
              className="fill-slate-400 text-[10px] font-mono"
            >
              {new Date(lastPoint.time).toLocaleString()}
            </text>
          )}
        </svg>

        {hoverPoint && (
          <div className="pointer-events-none absolute top-3 right-4 rounded-lg border border-slate-700 bg-slate-900/95 px-2.5 py-1.5 text-[11px] font-mono text-slate-200 shadow-lg">
            <div>{new Date(hoverPoint.time).toLocaleString()}</div>
            <div className="text-sky-400 font-bold tabular-nums">
              {hoverPoint.value.toFixed(2)}
              {stats.uom}
            </div>
            {hoverPoint.min !== undefined && hoverPoint.max !== undefined && (
              <div className="text-[10px] text-indigo-300 tabular-nums">
                min {hoverPoint.min.toFixed(2)} · max {hoverPoint.max.toFixed(2)}
                {stats.uom}
              </div>
            )}
          </div>
        )}
      </div>
    </div>
  );
};
