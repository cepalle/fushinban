// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Download, Layers, RotateCcw, ZoomIn, ZoomOut } from 'lucide-react';
import { PerfdataChart } from '../PerfdataChart';
import { AddToDashboard } from '../portal/AddToDashboard';
import { SeriesChart } from '../portal/widgets/SeriesChart';
import { byUnit, readSeries } from '../portal/measureSeries';
import { api, getErrorMessage } from '../../api/client';
import { enterpriseApi } from '../../api/enterprise';
import { queryKeys } from '../../api/queryKeys';
import type { AuthUser, PerfdataPoint } from '../../api/types';
import { buildMultiMetricPerfdataCsv, buildPerfdataCsv, downloadCsvFile } from '../../utils/bulkActions';
import type { PerfdataStateMarker, PerfdataTimeWindow } from '../../utils/chartGeometry';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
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
  host?: string;
  service?: string;
  user?: AuthUser;
  stateMarkers?: readonly PerfdataStateMarker[];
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
  host,
  service,
  user,
  stateMarkers,
}) => {
  const [dateFormat] = useDateFormat();
  const [customRange, setCustomRange] = useState<PerfdataTimeWindow | null>(null);
  const [overlayExtras, setOverlayExtras] = useState<readonly string[]>([]);

  const effectiveHost = host || points[0]?.host_name || '';
  const effectiveService = service ?? points[0]?.service_desc ?? '';

  // Clear zoom and overlay selection when switching to a different host or service.
  useEffect(() => {
    setCustomRange(null);
    setOverlayExtras([]);
  }, [host, service]);

  const activeMetrics = useMemo(() => {
    const extras = overlayExtras.filter(
      (m) => m !== selectedMetric && metrics.includes(m),
    );
    return selectedMetric ? [selectedMetric, ...extras] : extras;
  }, [selectedMetric, overlayExtras, metrics]);

  const isMultiMetric = activeMetrics.length > 1 && effectiveHost !== '';
  const canOverlay = metrics.length > 1 && effectiveHost !== '';

  const zoomedSingleQuery = useQuery({
    queryKey: [
      ...queryKeys.perfdata(
        effectiveHost,
        effectiveService,
        selectedMetric,
        customRange?.from ?? range,
      ),
      customRange?.to ?? '',
    ],
    queryFn: () =>
      api.perfdata(
        effectiveHost,
        effectiveService,
        selectedMetric,
        customRange?.from ?? range,
        customRange?.to,
      ),
    enabled: Boolean(customRange && !isMultiMetric && effectiveHost && selectedMetric),
  });

  const batchQuery = useQuery({
    queryKey: [
      ...queryKeys.portalPerfdataBatch,
      effectiveHost,
      effectiveService,
      customRange?.from ?? range,
      customRange?.to ?? '',
      activeMetrics.join(','),
    ],
    queryFn: () =>
      enterpriseApi.perfdataBatch({
        from: customRange?.from ?? range,
        ...(customRange ? { to: customRange.to } : {}),
        points: 180,
        targets: activeMetrics.map((m) => ({
          host: effectiveHost,
          ...(effectiveService ? { service: effectiveService } : {}),
          metric: m,
          label: m,
        })),
      }),
    enabled: isMultiMetric,
  });

  const batchSeries = useMemo(
    () => readSeries(batchQuery.data?.series ?? []),
    [batchQuery.data?.series],
  );
  const unitGroups = useMemo(() => byUnit(batchSeries), [batchSeries]);

  if (metrics.length === 0) return null;

  const displayedPoints =
    customRange && !isMultiMetric && effectiveHost ? (zoomedSingleQuery.data?.points ?? points) : points;
  const activeError = isMultiMetric
    ? batchQuery.isError
    : customRange && effectiveHost
      ? zoomedSingleQuery.isError
      : isError;
  const activeErrorObj = isMultiMetric
    ? batchQuery.error
    : customRange && effectiveHost
      ? zoomedSingleQuery.error
      : error;

  const handleRetry = () => {
    if (isMultiMetric) {
      void batchQuery.refetch();
    } else if (customRange && effectiveHost) {
      void zoomedSingleQuery.refetch();
    } else {
      onRetry();
    }
  };

  const rangeIndex = PERFDATA_RANGES.indexOf(range);
  const canZoomIn = rangeIndex > 0;
  const canZoomOut = rangeIndex >= 0 && rangeIndex < PERFDATA_RANGES.length - 1;

  const handleSelectRangePreset = (nextRange: PerfdataRange) => {
    setCustomRange(null);
    onSelectRange(nextRange);
  };

  const handleToggleOverlayMetric = (metricName: string, checked: boolean) => {
    if (checked) {
      if (metricName !== selectedMetric) {
        setOverlayExtras((prev) => (prev.includes(metricName) ? prev : [...prev, metricName]));
      }
      return;
    }
    if (metricName === selectedMetric) {
      const remaining = overlayExtras.filter((m) => m !== metricName && metrics.includes(m));
      const [promoted, ...rest] = remaining;
      if (promoted) {
        onSelectMetric(promoted);
        setOverlayExtras(rest);
      }
      return;
    }
    setOverlayExtras((prev) => prev.filter((m) => m !== metricName));
  };

  const rawBatchSeries = batchQuery.data?.series ?? [];
  const hasMultiExportData = rawBatchSeries.some((s) => s.points.length > 0);
  const canExportCsv = isMultiMetric ? hasMultiExportData : displayedPoints.length > 0;

  const handleExportCsv = () => {
    const rangeTag = customRange ? 'zoom' : range;
    if (isMultiMetric) {
      if (!hasMultiExportData) return;
      const csv = buildMultiMetricPerfdataCsv(rawBatchSeries);
      const safeMetrics =
        activeMetrics
          .map((m) => m.replace(/[^a-zA-Z0-9._-]+/g, '_'))
          .filter(Boolean)
          .join('-') || 'metrics';
      downloadCsvFile(`fushinban-perfdata-${safeMetrics}-${rangeTag}.csv`, csv);
      return;
    }
    if (displayedPoints.length === 0) return;
    const csv = buildPerfdataCsv(selectedMetric, displayedPoints);
    const safeMetric = selectedMetric.replace(/[^a-zA-Z0-9._-]+/g, '_') || 'metric';
    downloadCsvFile(`fushinban-perfdata-${safeMetric}-${rangeTag}.csv`, csv);
  };

  const dashboardTargets = activeMetrics.map((m) => ({
    host: effectiveHost,
    ...(effectiveService ? { service: effectiveService } : {}),
    metric: m,
  }));

  return (
    <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-1.5" role="group" aria-label={t('Perfdata metrics')}>
          {metrics.map((m) => {
            const isPrimary = m === selectedMetric;
            const isActive = activeMetrics.includes(m);
            return (
              <div
                key={m}
                className={`inline-flex items-center rounded-lg font-mono text-xs transition-colors ${
                  isPrimary
                    ? 'bg-sky-700 text-white'
                    : isActive
                      ? 'bg-sky-600/20 text-sky-900 ring-1 ring-sky-500/40 hover:bg-sky-600/30 dark:bg-sky-500/20 dark:text-sky-200 dark:hover:bg-sky-500/30'
                      : 'bg-slate-200 text-slate-700 hover:bg-slate-300/80 dark:bg-slate-800 dark:text-slate-300 dark:hover:bg-slate-700'
                }`}
              >
                {canOverlay && (
                  <label className="inline-flex cursor-pointer items-center pl-2 py-1">
                    <input
                      type="checkbox"
                      checked={isActive}
                      disabled={isActive && activeMetrics.length === 1}
                      aria-label={t('Overlay {metric}', { metric: m })}
                      onChange={(e) => handleToggleOverlayMetric(m, e.target.checked)}
                      className="h-3 w-3 rounded accent-sky-600"
                    />
                  </label>
                )}
                <button
                  type="button"
                  aria-pressed={isPrimary}
                  onClick={() => {
                    onSelectMetric(m);
                    setOverlayExtras([]);
                  }}
                  className={`${canOverlay ? 'pl-1.5 pr-2.5' : 'px-2.5'} py-1`}
                >
                  {m}
                </button>
              </div>
            );
          })}
          {isMultiMetric && (
            <button
              type="button"
              onClick={() => setOverlayExtras([])}
              className="inline-flex items-center gap-1 rounded-lg border border-sky-500/40 bg-sky-500/10 px-2 py-1 text-[11px] font-medium text-sky-800 hover:bg-sky-500/20 dark:text-sky-300"
            >
              <Layers className="h-3 w-3" aria-hidden="true" />
              {t('Single metric')}
            </button>
          )}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {customRange && (
            <button
              type="button"
              data-testid="perfdata-reset-zoom"
              onClick={() => setCustomRange(null)}
              title={`${formatNagiosDate(customRange.from, dateFormat)} → ${formatNagiosDate(customRange.to, dateFormat)}`}
              className="inline-flex items-center gap-1 rounded-full border border-sky-500/40 bg-sky-500/10 px-2.5 py-0.5 text-[11px] font-medium text-sky-800 hover:bg-sky-500/20 dark:text-sky-300"
            >
              <RotateCcw className="h-3 w-3" aria-hidden="true" />
              {t('Reset zoom')}
            </button>
          )}
          <div className="flex items-center gap-1" role="group" aria-label={t('Perfdata zoom controls')}>
            <button
              type="button"
              disabled={!canZoomIn}
              aria-label={t('Zoom in time range')}
              title={t('Zoom in')}
              onClick={() => {
                const next = PERFDATA_RANGES[rangeIndex - 1];
                if (next) handleSelectRangePreset(next);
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
                if (next) handleSelectRangePreset(next);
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
                aria-pressed={customRange === null && range === r}
                onClick={() => handleSelectRangePreset(r)}
                className={`rounded px-2 py-0.5 font-mono text-[11px] transition-colors ${
                  customRange === null && range === r
                    ? 'bg-slate-700 text-white'
                    : 'text-slate-600 hover:bg-slate-100 dark:text-slate-400 dark:hover:bg-slate-800'
                }`}
              >
                {r}
              </button>
            ))}
          </div>
          <button
            type="button"
            disabled={!canExportCsv}
            onClick={handleExportCsv}
            aria-label={t('Export CSV of perfdata')}
            className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-1 text-[11px] font-medium text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 transition-colors disabled:opacity-40"
          >
            <Download className="h-3 w-3" aria-hidden="true" />
            {t('Export CSV')}
          </button>
          {user && effectiveHost && dashboardTargets.length > 0 && (
            <AddToDashboard
              user={user}
              widget={{
                type: 'multi_perfdata',
                title: '',
                width: 6,
                height: 0,
                config: { display: 'chart', targets: dashboardTargets },
              }}
              className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-1 text-[11px] font-medium text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 transition-colors"
            />
          )}
        </div>
      </div>

      {activeError ? (
        <div
          role="alert"
          className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-3 text-xs text-rose-800 dark:text-rose-300"
        >
          <span>
            <Trans
              message={msg('Failed to load perfdata for {metric}: {error}')}
              values={{
                metric: (
                  <span className="font-mono font-semibold">
                    {isMultiMetric ? activeMetrics.join(', ') : selectedMetric}
                  </span>
                ),
                error: getErrorMessage(activeErrorObj, t('request error')),
              }}
            />
          </span>
          <button
            type="button"
            onClick={handleRetry}
            className="rounded-md border border-rose-500/40 bg-rose-500/15 px-2.5 py-1 font-semibold hover:bg-rose-500/25"
          >
            {t('Retry')}
          </button>
        </div>
      ) : isMultiMetric ? (
        <div className="space-y-4" data-testid="perfdata-multi-overlay">
          {batchQuery.isLoading && batchSeries.length === 0 ? (
            <div className="h-44 animate-pulse rounded-xl bg-slate-100 dark:bg-slate-800/60" />
          ) : unitGroups.length > 0 ? (
            unitGroups.map((group) => (
              <div
                key={group[0]?.unit ?? 'unitless'}
                className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-900/60 p-3"
              >
                <SeriesChart
                  series={group}
                  height={220}
                  onBrushZoom={setCustomRange}
                />
              </div>
            ))
          ) : (
            <div className="flex h-36 items-center justify-center rounded-xl border border-dashed border-slate-300 dark:border-slate-800 text-xs text-slate-600 dark:text-slate-400">
              {t('No measure in this period')}
            </div>
          )}
        </div>
      ) : (
        <PerfdataChart
          points={displayedPoints}
          metric={selectedMetric}
          onBrushZoom={effectiveHost ? setCustomRange : undefined}
          stateMarkers={stateMarkers}
        />
      )}
    </div>
  );
};
