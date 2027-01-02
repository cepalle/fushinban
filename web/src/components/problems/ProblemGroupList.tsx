// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useState } from 'react';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { exploreApi, type ProblemGroupBy, type ProblemSearch } from '../../api/explore';
import { AGGREGATE_REFRESH_MS, queryKeys } from '../../api/queryKeys';
import { msg, t } from '../../i18n/i18n';
import { Trans } from '../../i18n/Trans';
import { formatCount, problemCount, toHandleCount } from '../../utils/numberFormat';
import { ProblemGroupRow } from '../explore/ProblemGroupRow';
import { PaginationBar } from '../PaginationBar';
import { QueryStateGuard } from '../QueryStateGuard';
import { NoProblem } from './NoProblem';
import { isNarrowed } from './problemFilters';

const PAGE = 50;

/** The problems put together by what they share: a few lines to read, however many there are. */
export const ProblemGroupList: React.FC<{
  by: ProblemGroupBy;
  search: ProblemSearch;
  onClear: () => void;
}> = ({ by, search, onClear }) => {
  const [page, setPage] = useState(0);
  const searchKey = JSON.stringify([by, search]);
  useEffect(() => setPage(0), [searchKey]);
  const query = useQuery({
    queryKey: [...queryKeys.problemGroups, by, search, page],
    queryFn: () => exploreApi.problemGroups({ groupBy: by, ...search, limit: PAGE, offset: page * PAGE }),
    placeholderData: keepPreviousData,
    refetchInterval: AGGREGATE_REFRESH_MS,
  });
  const { data } = query;
  const shownBy = data?.group_by ?? by;

  return (
    <QueryStateGuard
      isLoading={query.isLoading}
      isError={query.isError}
      error={query.error}
      hasData={data !== undefined}
      loadingLabel={t('Analyzing causal graph…')}
      title={t('Unable to verify root problems — Broker API error')}
      onRetry={() => void query.refetch()}
    >
      {data &&
        (data.problems === 0 ? (
          <NoProblem narrowed={isNarrowed(search)} onClear={onClear} />
        ) : (
          <div className={`space-y-3 transition-opacity ${query.isPlaceholderData ? 'opacity-60' : ''}`}>
            <p className="text-sm" data-testid="problem-groups-summary">
              <Trans
                message={data.total === 1 ? msg('{problems} in one group, {unhandled}') : msg('{problems} in {groups} groups, {unhandled}')}
                values={{
                  problems: <strong className="tabular-nums">{problemCount(data.problems)}</strong>,
                  groups: <strong className="tabular-nums">{formatCount(data.total)}</strong>,
                  unhandled: toHandleCount(data.unhandled),
                }}
              />
              <span className="ml-3 font-mono text-[11px] tabular-nums text-slate-600 dark:text-slate-400">
                {Object.entries(data.states)
                  .sort(([, a], [, b]) => b - a)
                  .map(([state, count]) => `${state} ${formatCount(count)}`)
                  .join(' · ')}
              </span>
            </p>
            <div className="divide-y divide-slate-100 rounded-2xl border border-slate-200 bg-white p-2 dark:divide-slate-800/70 dark:border-slate-800 dark:bg-slate-900/70">
              {data.items.map((group) => (
                <ProblemGroupRow key={group.key} group={group} by={shownBy} selection={search.selection ?? {}} />
              ))}
            </div>
            {data.total > PAGE && (
              <PaginationBar
                loadedCount={data.items.length}
                total={data.total}
                pageIndex={page}
                hasPrev={page > 0}
                hasNext={data.offset + data.items.length < data.total}
                isFetching={query.isPlaceholderData}
                onPrev={() => setPage(page - 1)}
                onNext={() => setPage(page + 1)}
                label={t('groups')}
              />
            )}
          </div>
        ))}
    </QueryStateGuard>
  );
};
