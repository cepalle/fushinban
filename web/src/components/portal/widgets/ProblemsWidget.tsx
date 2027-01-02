// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { exploreApi, type ProblemGroupBy } from '../../../api/explore';
import { AGGREGATE_REFRESH_MS, queryKeys } from '../../../api/queryKeys';
import { useFallbackRefetchInterval } from '../../../api/sse';
import { problemsPath, type Selection } from '../../../explore/selection';
import { t } from '../../../i18n/i18n';
import { formatCount } from '../../../utils/numberFormat';
import { ObjectRow } from '../../explore/ObjectRow';
import { ProblemGroupRow } from '../../explore/ProblemGroupRow';
import { QueryStateGuard } from '../../QueryStateGuard';
import { problemsConfig } from '../portalWidgets';
import { resolveWidgetRefetch, type WidgetProps } from './widgetProps';

interface Asked {
  readonly selection: Selection;
  readonly unhandled: boolean;
  readonly limit: number;
  readonly refetchInterval?: number | false;
  readonly paused?: boolean;
}

const AllClear: React.FC = () => (
  <p className="text-xs text-emerald-800 dark:text-emerald-400">{t('All clear — no open root problems.')}</p>
);

const SeeAll: React.FC<{ shown: number; total: number; selection: Selection }> = ({ shown, total, selection }) =>
  total > shown && (
    <Link
      to={problemsPath(selection)}
      className="block text-[11px] font-semibold text-sky-700 hover:underline dark:text-sky-400"
    >
      {t('{shown} of {total} shown: see them all', { shown: formatCount(shown), total: formatCount(total) })}
    </Link>
  );

const Groups: React.FC<Asked & { by: ProblemGroupBy }> = ({
  by,
  refetchInterval: refreshOverride,
  paused = false,
  ...asked
}) => {
  const query = useQuery({
    queryKey: [...queryKeys.problemGroups, by, asked],
    queryFn: () => exploreApi.problemGroups({ groupBy: by, ...asked }),
    placeholderData: keepPreviousData,
    refetchInterval: resolveWidgetRefetch(refreshOverride, AGGREGATE_REFRESH_MS),
    refetchOnWindowFocus: !paused,
    refetchOnReconnect: !paused,
  });
  const { data } = query;
  return (
    <QueryStateGuard
      compact
      isLoading={query.isLoading}
      isError={query.isError}
      error={query.error}
      hasData={data !== undefined}
      loadingLabel={t('Loading root problems…')}
      title={t('Unable to verify root problems')}
      onRetry={() => void query.refetch()}
    >
      {data && data.items.length === 0 && <AllClear />}
      {data && data.items.length > 0 && (
        <div className="-mx-2">
          {data.items.map((group) => (
            <ProblemGroupRow key={group.key} group={group} by={data.group_by} selection={asked.selection} />
          ))}
        </div>
      )}
      {data && <SeeAll shown={data.items.length} total={data.total} selection={asked.selection} />}
    </QueryStateGuard>
  );
};

const OneByOne: React.FC<Asked> = ({
  refetchInterval: refreshOverride,
  paused = false,
  ...asked
}) => {
  const fallbackInterval = useFallbackRefetchInterval(15_000);
  const query = useQuery({
    queryKey: [...queryKeys.portalProblems, asked],
    queryFn: () => exploreApi.problems(asked),
    placeholderData: keepPreviousData,
    refetchInterval: resolveWidgetRefetch(refreshOverride, fallbackInterval),
    refetchOnWindowFocus: !paused,
    refetchOnReconnect: !paused,
  });
  const { data } = query;
  return (
    <QueryStateGuard
      compact
      isLoading={query.isLoading}
      isError={query.isError}
      error={query.error}
      hasData={data !== undefined}
      loadingLabel={t('Loading root problems…')}
      title={t('Unable to verify root problems')}
      onRetry={() => void query.refetch()}
    >
      {data && data.items.length === 0 && <AllClear />}
      {data && data.items.length > 0 && (
        <div className="-mx-2">
          {data.items.map((p) => (
            <ObjectRow
              key={`${p.object_type}:${p.host_name}:${p.service_desc ?? ''}`}
              object={{ ...p, flapping: false, since: p.problem_started_at }}
            />
          ))}
        </div>
      )}
      {data && <SeeAll shown={data.items.length} total={data.total} selection={asked.selection} />}
    </QueryStateGuard>
  );
};

/** What is wrong: in groups when there is much of it, or one by one. */
export const ProblemsWidget: React.FC<WidgetProps> = ({
  config,
  selection,
  refetchInterval,
  paused,
}) => {
  const { group_by: by, unhandled, limit } = problemsConfig(config);
  const asked = { selection, unhandled, limit, refetchInterval, paused };
  return by === 'none' ? <OneByOne {...asked} /> : <Groups by={by} {...asked} />;
};
