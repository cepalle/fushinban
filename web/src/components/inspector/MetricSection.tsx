// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { RotateCcw } from 'lucide-react';
import { api } from '../../api/client';
import type { DiagnosisMeasure } from '../../api/explore';
import { queryKeys } from '../../api/queryKeys';
import type { AuthUser } from '../../api/types';
import { useFallbackRefetchInterval } from '../../api/sse';
import type { PerfdataTimeWindow } from '../../utils/chartGeometry';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import { DiagnosisSection, MeasureRow } from '../diagnosis/DiagnosisPanel';
import { PerfdataChart } from '../PerfdataChart';
import { AddToDashboard } from '../portal/AddToDashboard';
import { QueryStateGuard } from '../QueryStateGuard';
import { t } from '../../i18n/i18n';
import { inspectObject } from './inspectTarget';
import { PANEL_BUTTON } from './InspectorHeader';

const RANGES = ['1h', '6h', '24h', '7d', '30d'] as const;

/** The measures of an object, and the past of the one that matters: the chosen one, or the worst. */
export const MetricSection: React.FC<{
  host: string;
  service?: string;
  metric?: string;
  measures: readonly DiagnosisMeasure[];
  user: AuthUser;
}> = ({ host, service = '', metric, measures, user }) => {
  const [dateFormat] = useDateFormat();
  const [range, setRange] = useState<(typeof RANGES)[number]>('6h');
  const [customRange, setCustomRange] = useState<PerfdataTimeWindow | null>(null);
  const shown = metric ?? measures[0]?.label ?? '';
  const refetchInterval = useFallbackRefetchInterval(15_000, 60_000);

  useEffect(() => {
    setCustomRange(null);
  }, [host, service, shown]);

  const effectiveFrom = customRange ? customRange.from : range;
  const effectiveTo = customRange ? customRange.to : undefined;

  const query = useQuery({
    queryKey: [...queryKeys.perfdata(host, service, shown, effectiveFrom), effectiveTo ?? ''],
    queryFn: () => api.perfdata(host, service, shown, effectiveFrom, effectiveTo),
    enabled: shown !== '',
    refetchInterval: customRange ? false : refetchInterval,
  });
  if (shown === '') return null;

  return (
    <DiagnosisSection
      title={t('Measures')}
      action={
        <div className="flex flex-wrap items-center gap-1.5">
          {customRange && (
            <button
              type="button"
              data-testid="metric-reset-zoom"
              onClick={() => setCustomRange(null)}
              title={`${formatNagiosDate(customRange.from, dateFormat)} → ${formatNagiosDate(customRange.to, dateFormat)}`}
              className="inline-flex items-center gap-1 rounded-full border border-sky-500/40 bg-sky-500/10 px-2 py-0.5 text-[10px] font-medium text-sky-800 hover:bg-sky-500/20 dark:text-sky-300"
            >
              <RotateCcw className="h-2.5 w-2.5" aria-hidden="true" />
              {t('Reset zoom')}
            </button>
          )}
          <div className="flex gap-0.5" role="group" aria-label={t('Perfdata time range')}>
            {RANGES.map((r) => (
              <button
                key={r}
                type="button"
                aria-pressed={customRange === null && range === r}
                onClick={() => {
                  setCustomRange(null);
                  setRange(r);
                }}
                className={`rounded px-1.5 py-0.5 font-mono text-[11px] ${
                  customRange === null && range === r
                    ? 'bg-slate-700 text-white'
                    : 'text-slate-600 hover:bg-slate-100 dark:text-slate-400 dark:hover:bg-slate-800'
                }`}
              >
                {r}
              </button>
            ))}
          </div>
        </div>
      }
    >
      {measures.length > 0 && (
        <div className={`grid grid-cols-1 gap-x-2 ${measures.length > 1 ? 'sm:grid-cols-2' : ''}`}>
          {measures.map((measure) => (
            <MeasureRow
              key={measure.label}
              measure={measure}
              target={inspectObject(host, service, measure.label)}
              selected={measures.length > 1 && measure.label === shown}
            />
          ))}
        </div>
      )}
      <QueryStateGuard
        compact
        isLoading={query.isLoading}
        isError={query.isError}
        error={query.error}
        hasData={query.data !== undefined}
        onRetry={() => void query.refetch()}
      >
        <PerfdataChart
          points={query.data?.points ?? []}
          metric={shown}
          height={180}
          onBrushZoom={setCustomRange}
        />
      </QueryStateGuard>
      <AddToDashboard
        user={user}
        widget={{
          type: 'multi_perfdata',
          title: '',
          width: 6,
          height: 0,
          config: { display: 'chart', targets: [{ host, ...(service ? { service } : {}), metric: shown }] },
        }}
        className={PANEL_BUTTON}
      />
    </DiagnosisSection>
  );
};
