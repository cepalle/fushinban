// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo } from 'react';
import type { HistogramReport } from '../../api/types';
import { HISTOGRAM_SERIES, computeHistogramChart } from '../../utils/chartGeometry';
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
  const chart = useMemo(() => computeHistogramChart(data?.buckets ?? []), [data?.buckets]);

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
              <svg
                viewBox={`0 0 ${chart.viewBoxWidth} ${chart.viewBoxHeight}`}
                role="img"
                aria-label={t('Alert histogram chart')}
                className="h-56 w-full"
                data-testid="reports-histogram-svg"
              >
                {chart.columns.map((col) => (
                  <g key={col.label}>
                    {col.bars.map((bar) => (
                      <rect
                        key={bar.key}
                        x={bar.x}
                        y={bar.y}
                        width={bar.width}
                        height={bar.height}
                        fill={bar.color}
                      >
                        <title>{bar.title}</title>
                      </rect>
                    ))}
                  </g>
                ))}
              </svg>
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
