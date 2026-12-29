// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { PerfdataChart } from '../PerfdataChart';
import type { PerfdataPoint } from '../../api/types';

export const PERFDATA_RANGES = ['15m', '1h', '6h', '24h', '7d', '30d', '90d'] as const;
export type PerfdataRange = (typeof PERFDATA_RANGES)[number];

interface Props {
  metrics: string[];
  selectedMetric: string;
  onSelectMetric: (metric: string) => void;
  range: PerfdataRange;
  onSelectRange: (range: PerfdataRange) => void;
  points: PerfdataPoint[];
  isError: boolean;
  error: unknown;
  onRetry: () => void;
}

export const PerfdataPanel: React.FC<Props> = ({
  metrics,
  selectedMetric,
  onSelectMetric,
  range,
  onSelectRange,
  points,
  isError,
  error,
  onRetry,
}) => {
  if (metrics.length === 0) return null;
  return (
    <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap gap-1.5" role="group" aria-label="Perfdata metrics">
          {metrics.map((m) => (
            <button
              key={m}
              type="button"
              aria-pressed={m === selectedMetric}
              onClick={() => onSelectMetric(m)}
              className={`rounded-lg px-2.5 py-1 font-mono text-xs ${
                m === selectedMetric
                  ? 'bg-sky-600 text-white'
                  : 'bg-slate-200 dark:bg-slate-800 text-slate-700 dark:text-slate-300'
              }`}
            >
              {m}
            </button>
          ))}
        </div>
        <div className="flex flex-wrap gap-1" role="group" aria-label="Perfdata time range">
          {PERFDATA_RANGES.map((r) => (
            <button
              key={r}
              type="button"
              aria-pressed={range === r}
              onClick={() => onSelectRange(r)}
              className={`rounded px-2 py-0.5 font-mono text-[11px] ${
                range === r ? 'bg-slate-700 text-white' : 'text-slate-500 dark:text-slate-400'
              }`}
            >
              {r}
            </button>
          ))}
        </div>
      </div>
      {isError ? (
        <div
          role="alert"
          className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-3 text-xs text-rose-700 dark:text-rose-300"
        >
          <span>
            Failed to load perfdata for{' '}
            <span className="font-mono font-semibold">{selectedMetric}</span>:{' '}
            {error instanceof Error ? error.message : 'request error'}
          </span>
          <button
            type="button"
            onClick={onRetry}
            className="rounded-md border border-rose-500/40 bg-rose-500/15 px-2.5 py-1 font-semibold hover:bg-rose-500/25"
          >
            Retry
          </button>
        </div>
      ) : (
        <PerfdataChart points={points} metric={selectedMetric} />
      )}
    </div>
  );
};
