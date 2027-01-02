// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo } from 'react';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { enterpriseApi } from '../../../api/enterprise';
import { queryKeys } from '../../../api/queryKeys';
import { useFallbackRefetchInterval } from '../../../api/sse';
import { t } from '../../../i18n/i18n';
import { formatMeasure } from '../../../utils/numberFormat';
import { objectLabel } from '../../../utils/objectLink';
import { InspectLink } from '../../inspector/InspectLink';
import { inspectObject } from '../../inspector/inspectTarget';
import { QueryStateGuard } from '../../QueryStateGuard';
import {
  MAX_TARGETS,
  byUnit,
  measureLevel,
  parseBatchTargets,
  readSeries,
  sparklinePath,
  type MeasureLevel,
  type MeasureSeries,
} from '../measureSeries';
import { measuresConfig } from '../portalWidgets';
import { SeriesChart } from './SeriesChart';
import { resolveWidgetRefetch, type WidgetProps } from './widgetProps';

const LEVEL_TEXT: Readonly<Record<MeasureLevel, string>> = {
  critical: 'text-rose-800 dark:text-rose-400',
  warning: 'text-amber-800 dark:text-amber-400',
  ok: '',
};

const SPARK = { width: 120, height: 28 } as const;

const Sparkline: React.FC<{ series: MeasureSeries; className?: string }> = ({ series, className = '' }) => {
  const path = sparklinePath(series.points, SPARK.width, SPARK.height);
  return (
    <svg
      viewBox={`0 0 ${SPARK.width} ${SPARK.height}`}
      preserveAspectRatio="none"
      aria-hidden="true"
      className={`text-sky-700 dark:text-sky-400 ${className}`}
    >
      {path ? (
        <path
          d={path}
          fill="none"
          stroke="currentColor"
          strokeWidth={1.5}
          vectorEffect="non-scaling-stroke"
        />
      ) : series.points.length === 1 ? (
        <circle cx={SPARK.width / 2} cy={SPARK.height / 2} r={2.5} fill="currentColor" />
      ) : null}
    </svg>
  );
};

/** What a last value reads like: its level is said in words too, never by the colour alone. */
function lastValue(series: MeasureSeries): { readonly text: string; readonly level: MeasureLevel; readonly note: string } {
  const last = series.points.at(-1);
  if (!last) return { text: '—', level: 'ok', note: t('No measure in this period') };
  const { warn, crit, unit } = series;
  const level = measureLevel(last.value, warn, crit);
  const limit = level === 'critical' ? crit : warn;
  const note =
    level === 'ok' || limit === undefined
      ? ''
      : level === 'critical'
        ? t('Critical from {value}', { value: formatMeasure(limit, unit) })
        : t('Warning from {value}', { value: formatMeasure(limit, unit) });
  return { text: formatMeasure(last.value, unit), level, note };
}

const Numbers: React.FC<{ series: readonly MeasureSeries[] }> = ({ series }) => (
  <div className="grid grid-cols-[repeat(auto-fit,minmax(9rem,1fr))] gap-3">
    {series.map((one) => {
      const { text, level, note } = lastValue(one);
      return (
        <InspectLink
          key={one.key}
          target={inspectObject(one.host, one.service, one.metric)}
          className="group -m-1 block min-w-0 rounded-lg p-1 hover:bg-slate-100 aria-[current]:bg-sky-500/10 dark:hover:bg-slate-800/70"
        >
          <span className={`block truncate text-3xl font-bold leading-tight tabular-nums ${LEVEL_TEXT[level]}`}>{text}</span>
          <span className="block truncate font-mono text-[11px] text-slate-800 group-hover:underline dark:text-slate-200">{one.metric}</span>
          <span className="block truncate text-[11px] text-slate-600 dark:text-slate-400">
            {objectLabel(one.host, one.service)}
          </span>
          <span className={`block truncate text-[11px] ${LEVEL_TEXT[level]}`}>{note}</span>
          <Sparkline series={one} className="mt-1 h-7 w-full" />
        </InspectLink>
      );
    })}
  </div>
);

const Lines: React.FC<{ series: readonly MeasureSeries[] }> = ({ series }) => (
  <ul className="-mx-2">
    {series.map((one) => {
      const { text, level, note } = lastValue(one);
      return (
        <li key={one.key}>
          <InspectLink
            target={inspectObject(one.host, one.service, one.metric)}
            title={note || undefined}
            className="group flex items-center gap-3 rounded-lg px-2 py-1 text-xs hover:bg-slate-100 aria-[current]:bg-sky-500/10 dark:hover:bg-slate-800/70"
          >
            <span className="min-w-0 flex-1 truncate font-mono text-sky-700 group-hover:underline dark:text-sky-400">{one.label}</span>
            <Sparkline series={one} className="h-6 w-24 shrink-0" />
            <span className={`w-24 shrink-0 text-right font-mono font-semibold tabular-nums ${LEVEL_TEXT[level]}`}>
              {level !== 'ok' && <span aria-hidden="true">{level === 'critical' ? '✕ ' : '! '}</span>}
              {text}
            </span>
          </InspectLink>
        </li>
      );
    })}
  </ul>
);

/** Measures of any objects: their last values, their recent past in short, or as curves to compare. */
export const MeasuresWidget: React.FC<WidgetProps> = ({
  config: raw,
  range,
  refetchInterval: refreshOverride,
  paused = false,
}) => {
  const config = measuresConfig(raw);
  const all = parseBatchTargets(config.targets);
  const targets = all.slice(0, MAX_TARGETS);
  const points = config.display === 'chart' ? 180 : 40;
  const fallbackInterval = useFallbackRefetchInterval(30_000, 60_000);
  const query = useQuery({
    queryKey: [...queryKeys.portalPerfdataBatch, range, points, JSON.stringify(targets)],
    queryFn: () => enterpriseApi.perfdataBatch({ from: range, points, targets }),
    enabled: targets.length > 0,
    placeholderData: keepPreviousData,
    refetchInterval: resolveWidgetRefetch(refreshOverride, fallbackInterval),
    refetchOnWindowFocus: !paused,
    refetchOnReconnect: !paused,
  });
  const batch = query.data?.series;
  const series = useMemo(() => readSeries(batch ?? []), [batch]);
  const charts = useMemo(() => byUnit(series), [series]);
  const silent = series.filter((one) => one.points.length === 0);

  if (targets.length === 0) {
    return (
      <p className="text-xs text-slate-600 dark:text-slate-400">
        {t('No measure chosen yet. Choose some in the settings, or open any service and add one of its measures to this dashboard.')}
      </p>
    );
  }

  return (
    <QueryStateGuard
      compact
      isLoading={query.isLoading}
      isError={query.isError}
      error={query.error}
      hasData={query.data !== undefined}
      loadingLabel={t('Loading measures…')}
      title={t('Unable to load the measures')}
      onRetry={() => void query.refetch()}
    >
      {config.display === 'numbers' ? (
        <Numbers series={series} />
      ) : config.display === 'lines' ? (
        <Lines series={series} />
      ) : (
        <>
          {charts.map((group) => <SeriesChart key={group[0]?.unit ?? ''} series={group} />)}
          {silent.length > 0 && (
            <p className="text-[11px] text-slate-600 dark:text-slate-400">
              {t('No measure in this period')}{' '}
              <span className="font-mono">({silent.map((one) => one.label).join(', ')})</span>
            </p>
          )}
        </>
      )}
      {all.length > MAX_TARGETS && (
        <p className="text-[11px] text-slate-600 dark:text-slate-400">
          {t('Only the first {count} measures are shown.', { count: MAX_TARGETS })}
        </p>
      )}
    </QueryStateGuard>
  );
};
