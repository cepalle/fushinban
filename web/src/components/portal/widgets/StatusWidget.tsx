// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { Link, type To } from 'react-router-dom';
import { exploreApi, type ExploreNode } from '../../../api/explore';
import { AGGREGATE_REFRESH_MS, queryKeys } from '../../../api/queryKeys';
import { explorePath, problemsPath, type Selection } from '../../../explore/selection';
import { t } from '../../../i18n/i18n';
import { formatCompact, formatCount, formatHealth, hostCount, serviceCount } from '../../../utils/numberFormat';
import { NodeMosaic } from '../../explore/NodeMosaic';
import { NodeTable } from '../../explore/NodeTable';
import { NodeTile } from '../../explore/NodeTile';
import { StateBar } from '../../explore/StateBar';
import { QueryStateGuard } from '../../QueryStateGuard';
import { FIGURE_LABELS, statusConfig, type StatusFigure } from '../portalWidgets';
import { useStatusLevel } from './useStatusLevel';
import { resolveWidgetRefetch, type WidgetProps } from './widgetProps';

interface FigureView {
  readonly value: number;
  readonly total?: number;
  readonly text?: string;
  readonly isBad: boolean;
  /** Where a click leads: to what the figure counts. */
  readonly to: To;
}

function figureView(figure: StatusFigure, node: ExploreNode, selection: Selection): FigureView {
  const inTrouble = node.services_critical + node.services_warning + node.services_unknown;
  switch (figure) {
    case 'unhandled': {
      const path = problemsPath(selection);
      return { value: node.unhandled, isBad: node.unhandled > 0, to: `${path}${path.includes('?') ? '&' : '?'}unhandled=true` };
    }
    case 'handled':
      return { value: node.handled_problems, isBad: false, to: problemsPath(selection) };
    case 'impacts':
      return { value: node.impacts, isBad: false, to: explorePath(selection, { level: 'host', show: 'problems' }) };
    case 'hosts_down':
      return {
        value: node.hosts_down,
        total: node.hosts_total,
        isBad: node.hosts_down > 0,
        to: explorePath(selection, { level: 'host', state: 'DOWN' }),
      };
    case 'services_trouble':
      return {
        value: inTrouble,
        total: node.services_total,
        isBad: node.services_critical > 0,
        to: explorePath(selection, { level: 'service', show: 'problems' }),
      };
    case 'health':
      return { value: node.health_pct, text: formatHealth(node.health_pct), isBad: false, to: explorePath(selection) };
  }
}

/** A few figures, as large as their number allows. Each leads to what it counts. */
const Figures: React.FC<{ figures: readonly StatusFigure[]; node: ExploreNode; selection: Selection }> = ({
  figures,
  node,
  selection,
}) => (
  <div className="grid grid-cols-[repeat(auto-fit,minmax(6.5rem,1fr))] gap-x-4 gap-y-3">
    {figures.map((figure) => {
      const { value, total, text, isBad, to } = figureView(figure, node, selection);
      return (
        <Link key={figure} to={to} className="group -m-1.5 min-w-0 rounded-lg p-1.5 hover:bg-slate-100 dark:hover:bg-slate-800/70">
          <span
            className={`block font-bold leading-none tabular-nums ${figures.length === 1 ? 'text-6xl' : 'text-3xl'} ${
              isBad ? 'text-rose-800 dark:text-rose-400' : ''
            }`}
            title={text ?? formatCount(value)}
          >
            {text ?? formatCompact(value)}
          </span>
          <span className="mt-1.5 block text-xs text-slate-600 group-hover:underline dark:text-slate-400">
            {t(FIGURE_LABELS[figure])}
            {total !== undefined && ` / ${formatCompact(total)}`}
          </span>
        </Link>
      );
    })}
  </div>
);

/** How a part of the installation is doing, as finely as its author wants: from one figure to lines. */
export const StatusWidget: React.FC<WidgetProps> = ({
  config: raw,
  selection,
  refetchInterval: refreshOverride,
  paused = false,
}) => {
  const config = statusConfig(raw);
  const { detail, show, sort, limit } = config;
  const level = useStatusLevel(config.level, selection);
  const summaryOnly = detail === 'number' || detail === 'bar';
  const params = summaryOnly
    ? { groupBy: level, selection, summaryOnly: true }
    : { groupBy: level, selection, show, sort, limit };
  const query = useQuery({
    queryKey: [...queryKeys.explore, params],
    queryFn: () => exploreApi.explore(params),
    placeholderData: keepPreviousData,
    refetchInterval: resolveWidgetRefetch(refreshOverride, AGGREGATE_REFRESH_MS),
    refetchOnWindowFocus: !paused,
    refetchOnReconnect: !paused,
  });
  const { data } = query;
  // While another level loads, the previous one stays with its own names.
  const shownLevel = data?.group_by ?? level;

  const body = (items: readonly ExploreNode[], summary: ExploreNode): React.ReactNode => {
    switch (detail) {
      case 'number':
        return <Figures figures={config.figures} node={summary} selection={selection} />;
      case 'bar':
        return (
          <Link to={explorePath(selection)} className="group block space-y-2">
            <StateBar node={summary} className="h-6" />
            <span className="block text-xs tabular-nums text-slate-600 group-hover:underline dark:text-slate-400">
              {[
                t('{percent} healthy', { percent: formatHealth(summary.health_pct) }),
                hostCount(summary.hosts_total),
                serviceCount(summary.services_total),
              ].join(' · ')}
            </span>
          </Link>
        );
      case 'mosaic':
        return <NodeMosaic nodes={items} level={shownLevel} selection={selection} />;
      case 'tiles':
        return (
          <div className="grid grid-cols-[repeat(auto-fill,minmax(12rem,1fr))] gap-2.5">
            {items.map((node) => (
              <NodeTile key={node.key} node={node} level={shownLevel} selection={selection} />
            ))}
          </div>
        );
      case 'table':
        return <NodeTable nodes={items} level={shownLevel} selection={selection} />;
    }
  };
  const isList = detail !== 'number' && detail !== 'bar';

  return (
    <QueryStateGuard
      compact
      isLoading={query.isLoading}
      isError={query.isError}
      error={query.error}
      hasData={data !== undefined}
      loadingLabel={t('Reading the installation…')}
      title={t('Unable to read the installation')}
      onRetry={() => void query.refetch()}
    >
      {data && (
        <>
          {isList && data.items.length === 0 ? (
            <p className="text-xs text-slate-600 dark:text-slate-400">
              {show === 'all' ? t('Nothing is monitored here.') : t('Nothing to show: all is well here.')}
            </p>
          ) : (
            body(data.items, data.summary)
          )}
          {isList && data.total > data.items.length && (
            <Link
              to={explorePath(selection, { level: shownLevel, show })}
              className="block text-[11px] font-semibold text-sky-700 hover:underline dark:text-sky-400"
            >
              {t('{shown} of {total} shown: see them all', {
                shown: formatCount(data.items.length),
                total: formatCount(data.total),
              })}
            </Link>
          )}
        </>
      )}
    </QueryStateGuard>
  );
};
