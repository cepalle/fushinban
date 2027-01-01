// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useQuery } from '@tanstack/react-query';
import { enterpriseApi } from '../../../api/enterprise';
import { queryKeys } from '../../../api/queryKeys';
import { useFallbackRefetchInterval } from '../../../api/sse';
import { QueryStateGuard } from '../../QueryStateGuard';
import {
  SERIES_COLORS,
  computeMultiSeriesGeometry,
  parseBatchTargets,
} from '../portalWidgets';

export const MultiPerfdataWidget: React.FC<{ config: Record<string, unknown> }> = ({ config }) => {
  const targets = parseBatchTargets(config.targets);
  const from = typeof config.from === 'string' && config.from ? config.from : '1h';
  const refetchInterval = useFallbackRefetchInterval(30_000, 60_000);
  const q = useQuery({
    queryKey: [...queryKeys.portalPerfdataBatch, from, JSON.stringify(targets)],
    queryFn: () => enterpriseApi.perfdataBatch({ from, points: 120, targets }),
    enabled: targets.length > 0,
    refetchInterval,
  });

  if (targets.length === 0) {
    return (
      <div className="text-xs text-slate-600 dark:text-slate-400">
        Configure targets as <code className="font-mono">host/service/metric</code> (one per line)
        to compare multiple objects on one chart.
      </div>
    );
  }

  const series = q.data?.series ?? [];
  const geometry = computeMultiSeriesGeometry(series);

  return (
    <QueryStateGuard
      compact
      isLoading={q.isLoading}
      isError={q.isError}
      error={q.error}
      hasData={q.data !== undefined}
      loadingLabel="Loading multi-object metrics…"
      title="Unable to load perfdata batch"
      onRetry={() => void q.refetch()}
    >
      {geometry === null ? (
        <div className="text-xs text-slate-600 dark:text-slate-400">
          No perfdata samples recorded in window ({from}).
        </div>
      ) : (
        <div className="space-y-2">
          <svg
            viewBox="0 0 420 130"
            role="img"
            aria-label="Multi-object performance chart"
            className="h-36 w-full"
            data-testid="multi-perfdata-svg"
          >
            {geometry.polylines.map((line) => (
              <polyline
                key={line.key}
                fill="none"
                stroke={line.color}
                strokeWidth={2}
                points={line.points}
              />
            ))}
          </svg>
          <div className="flex flex-wrap gap-3 text-[11px] font-mono text-slate-600 dark:text-slate-400">
            {series.map((s, idx) => (
              <span key={s.label} className="inline-flex items-center gap-1.5">
                <span
                  className="h-2 w-2 rounded-full"
                  style={{ backgroundColor: SERIES_COLORS[idx % SERIES_COLORS.length] }}
                />
                {s.label}
              </span>
            ))}
          </div>
        </div>
      )}
    </QueryStateGuard>
  );
};
