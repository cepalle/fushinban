// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Download, ZoomIn, ZoomOut } from 'lucide-react';
import { PerfdataChart } from '../PerfdataChart';
import { getErrorMessage } from '../../api/client';
import type { PerfdataPoint } from '../../api/types';
import { buildPerfdataCsv, downloadCsvFile } from '../../utils/bulkActions';
import { Trans } from '../../i18n/Trans';
import { msg, t } from '../../i18n/i18n';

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

  const rangeIndex = PERFDATA_RANGES.indexOf(range);
  const canZoomIn = rangeIndex > 0;
  const canZoomOut = rangeIndex >= 0 && rangeIndex < PERFDATA_RANGES.length - 1;

  const handleExportCsv = () => {
    if (points.length === 0) return;
    const csv = buildPerfdataCsv(selectedMetric, points);
    const safeMetric = selectedMetric.replace(/[^a-zA-Z0-9._-]+/g, '_') || 'metric';
    downloadCsvFile(`fushinban-perfdata-${safeMetric}-${range}.csv`, csv);
  };

  return (
    <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap gap-1.5" role="group" aria-label={t('Perfdata metrics')}>
          {metrics.map((m) => (
            <button
              key={m}
              type="button"
              aria-pressed={m === selectedMetric}
              onClick={() => onSelectMetric(m)}
              className={`rounded-lg px-2.5 py-1 font-mono text-xs ${
                m === selectedMetric
                  ? 'bg-sky-700 text-white'
                  : 'bg-slate-200 dark:bg-slate-800 text-slate-700 dark:text-slate-300'
              }`}
            >
              {m}
            </button>
          ))}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <div className="flex items-center gap-1" role="group" aria-label={t('Perfdata zoom controls')}>
            <button
              type="button"
              disabled={!canZoomIn}
              aria-label={t('Zoom in time range')}
              title={t('Zoom in')}
              onClick={() => {
                const next = PERFDATA_RANGES[rangeIndex - 1];
                if (next) onSelectRange(next);
              }}
              className="rounded border border-slate-300 dark:border-slate-700 p-1 text-slate-600 dark:text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-40"
            >
              <ZoomIn className="h-3 w-3" aria-hidden="true" />
            </button>
            <button
              type="button"
              disabled={!canZoomOut}
              aria-label={t('Zoom out time range')}
              title={t('Zoom out')}
              onClick={() => {
                const next = PERFDATA_RANGES[rangeIndex + 1];
                if (next) onSelectRange(next);
              }}
              className="rounded border border-slate-300 dark:border-slate-700 p-1 text-slate-600 dark:text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-40"
            >
              <ZoomOut className="h-3 w-3" aria-hidden="true" />
            </button>
          </div>
          <div className="flex flex-wrap gap-1" role="group" aria-label={t('Perfdata time range')}>
            {PERFDATA_RANGES.map((r) => (
              <button
                key={r}
                type="button"
                aria-pressed={range === r}
                onClick={() => onSelectRange(r)}
                className={`rounded px-2 py-0.5 font-mono text-[11px] ${
                  range === r ? 'bg-slate-700 text-white' : 'text-slate-600 dark:text-slate-400'
                }`}
              >
                {r}
              </button>
            ))}
          </div>
          <button
            type="button"
            disabled={points.length === 0}
            onClick={handleExportCsv}
            aria-label={t('Export CSV of perfdata')}
            className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-1 text-[11px] font-medium text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-40"
          >
            <Download className="h-3 w-3" aria-hidden="true" />
            {t('Export CSV')}
          </button>
        </div>
      </div>
      {isError ? (
        <div
          role="alert"
          className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-3 text-xs text-rose-800 dark:text-rose-300"
        >
          <span>
            <Trans
              message={msg('Failed to load perfdata for {metric}: {error}')}
              values={{
                metric: <span className="font-mono font-semibold">{selectedMetric}</span>,
                error: getErrorMessage(error, t('request error')),
              }}
            />
          </span>
          <button
            type="button"
            onClick={onRetry}
            className="rounded-md border border-rose-500/40 bg-rose-500/15 px-2.5 py-1 font-semibold hover:bg-rose-500/25"
          >
            {t('Retry')}
          </button>
        </div>
      ) : (
        <PerfdataChart points={points} metric={selectedMetric} />
      )}
    </div>
  );
};
