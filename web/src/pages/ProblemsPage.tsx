// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useRef, useState } from 'react';
import { useInfiniteQuery, useMutation, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { Check, ChevronDown, ChevronRight, Clock, Download, RefreshCw, Search } from 'lucide-react';
import { api, errorText } from '../api/client';
import { invalidateAfterCommand, queryKeys } from '../api/queryKeys';
import { useFallbackRefetchInterval } from '../api/sse';
import type { AuthUser, ProblemSummary } from '../api/types';
import {
  BusinessImpactBar,
  ImpactTag,
  ObjectFlagPills,
  StateBadge,
  StateTypePill,
} from '../components/StateBadge';
import { CommandModal, type ModalKind } from '../components/CommandModals';
import { currentAckOf } from '../components/commands/commandModalMachine';
import { FilterCombobox } from '../components/FilterCombobox';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { SavedFiltersMenu } from '../components/SavedFiltersMenu';
import { PaginationBar } from '../components/PaginationBar';
import { ToastBanner, type ToastNotice } from '../components/ToastBanner';
import { WallModeButton } from '../components/WallModeButton';
import { StateAge } from '../components/Timestamp';
import { useCursorPaginatedList } from '../hooks/useCursorPaginatedList';
import { useFilterValues } from '../hooks/useFilterValues';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useUrlSyncedFilters, type UrlFilterSchema } from '../hooks/useUrlSyncedFilters';
import { useVirtualList } from '../hooks/useVirtualList';
import { buildProblemsCsv, downloadCsvFile } from '../utils/bulkActions';
import { graphNodePath, objectPath } from '../utils/objectLink';
import { phrase, t } from '../i18n/i18n';

const DEFAULT_PAGE_SIZE = 100;
const getProblemKey = (p: ProblemSummary) => `${p.object_type}:${p.host_name}/${p.service_desc || ''}`;

const PROBLEMS_FILTER_SCHEMA = {
  realm: { kind: 'string' },
  q: { kind: 'string' },
} as const satisfies UrlFilterSchema;

export const ProblemsPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const { filters, setFilter, resetFilters } = useUrlSyncedFilters(PROBLEMS_FILTER_SCHEMA);
  const filterValues = useFilterValues();
  const q = useDebouncedValue(filters.q.trim(), 250);
  const realm = useDebouncedValue(filters.realm.trim(), 250);
  const filtered = q !== '' || realm !== '';
  const refetchInterval = useFallbackRefetchInterval(15_000);

  const {
    data,
    isLoading,
    isError,
    error,
    isFetching,
    isFetchingNextPage,
    isFetchNextPageError,
    hasNextPage,
    fetchNextPage,
    refetch,
  } = useInfiniteQuery({
    queryKey: [...queryKeys.problems, { q, realm, limit: DEFAULT_PAGE_SIZE }],
    initialPageParam: '',
    queryFn: ({ pageParam }) =>
      api.problemsPage({
        q: q || undefined,
        realm: realm || undefined,
        limit: DEFAULT_PAGE_SIZE,
        cursor: pageParam || undefined,
      }),
    getNextPageParam: (lastPage) => lastPage.next_cursor || undefined,
    refetchInterval,
  });

  const pages = useMemo(() => data?.pages ?? [], [data?.pages]);
  const {
    items: problems,
    total,
    pageIndex,
    hasPrev,
    hasNext,
    canLoadMore,
    loadMoreError,
    handleNext,
    handlePrev,
    handleLoadMore,
  } = useCursorPaginatedList({
    pages,
    getKey: getProblemKey,
    resetKey: JSON.stringify([q, realm]),
    hasNextPage,
    isFetchingNextPage,
    isFetchNextPageError,
    error,
    fallbackErrorMessage: t('Failed to load more root problems'),
    fetchNextPage,
  });

  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  const [modal, setModal] = useState<{ kind: ModalKind; target: ProblemSummary } | null>(null);
  const [notice, setNotice] = useState<ToastNotice | null>(null);
  const canOperate = user.role === 'admin' || user.role === 'operator';
  const didMountRef = useRef(false);

  const refresh = () => {
    void invalidateAfterCommand(qc);
  };

  const forceCheckMutation = useMutation({
    mutationFn: (p: ProblemSummary) => api.forceCheck(p.object_type, p.host_name, p.service_desc),
    onSuccess: (_res, p) => {
      const label = p.service_desc ? `${p.host_name} / ${p.service_desc}` : p.host_name;
      setNotice({ kind: 'success', message: phrase('Forced check scheduled for {label}.', { label }) });
      refresh();
    },
    onError: (err) => {
      setNotice({
        kind: 'error',
        message: errorText(err, phrase('Force check failed')),
      });
    },
  });

  const { scrollRef, virtualizer, virtualItems, totalSize } = useVirtualList({
    count: problems.length,
    estimateSize: 132,
    overscan: 6,
  });

  useEffect(() => {
    if (!didMountRef.current) {
      didMountRef.current = true;
      return;
    }
    virtualizer.measure();
  }, [expanded, virtualizer]);

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">{t('Root Problems')}</h1>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t('Noise-reduced incident triage — downstream impacts are grouped beneath their causal root problem and ranked by effective business impact.')}
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <SavedFiltersMenu page="problems" user={user} />
          <button
            type="button"
            disabled={problems.length === 0}
            onClick={() => downloadCsvFile('fushinban-problems.csv', buildProblemsCsv(problems))}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-40"
          >
            <Download className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Export CSV')}
          </button>
          <WallModeButton />
          <button
            type="button"
            onClick={refresh}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Refresh')}
          </button>
        </div>
      </div>

      <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />

      <div className="flex flex-wrap items-center gap-2 rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-2.5">
        <div className="relative flex-1 min-w-[180px]">
          <Search className="pointer-events-none absolute left-2.5 top-2 h-3.5 w-3.5 text-slate-400" aria-hidden="true" />
          <input
            type="search"
            value={filters.q}
            onChange={(e) => setFilter('q', e.target.value)}
            aria-label={t('Filter root problems')}
            placeholder={t('Filter root problems by host, service, output…')}
            className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent py-1.5 pl-8 pr-3 text-xs"
          />
        </div>
        <FilterCombobox
          label={t('Filter problems by realm')}
          placeholder={t('Realm…')}
          value={filters.realm}
          options={filterValues.realms}
          onChange={(value) => setFilter('realm', value)}
          className="w-40"
        />
      </div>

      <QueryStateGuard
        isLoading={isLoading}
        isError={isError && !isFetchNextPageError}
        error={error}
        hasData={data !== undefined}
        loadingLabel={t('Analyzing causal graph…')}
        title={t('Unable to verify root problems — Broker API error')}
        onRetry={() => void refetch()}
      >
        {data && (
          <>
            <PaginationBar
              loadedCount={problems.length}
              total={total}
              pageIndex={pageIndex}
              hasPrev={hasPrev}
              hasNext={hasNext}
              canLoadMore={canLoadMore}
              isFetching={isFetching || isFetchingNextPage}
              onPrev={handlePrev}
              onNext={() => void handleNext()}
              onLoadMore={handleLoadMore}
              label={t('root problems')}
            />
            {loadMoreError && (
              <div
                role="alert"
                className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-800 dark:text-rose-300"
              >
                {loadMoreError}
              </div>
            )}

            {problems.length === 0 && filtered ? (
              <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-12 text-center text-sm text-slate-600 dark:text-slate-400 space-y-3">
                <p>{t('No root problem matches these filters. There may be others.')}</p>
                <button
                  type="button"
                  onClick={() => resetFilters()}
                  className="rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
                >
                  {t('Clear filters')}
                </button>
              </div>
            ) : problems.length === 0 ? (
              <div className="rounded-2xl border border-emerald-500/30 bg-emerald-500/5 p-12 text-center text-emerald-800 dark:text-emerald-400">
                {t('Zero root problems detected across the cluster.')}
              </div>
            ) : (
              <div
                ref={scrollRef}
                data-testid="problems-virtual-list"
                className="max-h-[680px] overflow-y-auto pr-1"
              >
                <div style={{ height: `${totalSize}px`, position: 'relative' }}>
                  {virtualItems.map((vItem) => {
                    const p = problems[vItem.index];
                    if (!p) return null;
                    const key = `${p.object_type}:${p.host_name}/${p.service_desc || ''}`;
                    const isOpen = expanded[key] ?? true;
                    const targetLabel = p.service_desc ? `${p.host_name} / ${p.service_desc}` : p.host_name;
                    const isRechecking =
                      forceCheckMutation.isPending &&
                      forceCheckMutation.variables.host_name === p.host_name &&
                      forceCheckMutation.variables.service_desc === p.service_desc;

                    return (
                      <div
                        key={key}
                        ref={virtualizer.measureElement}
                        data-index={vItem.index}
                        style={{
                          position: 'absolute',
                          top: 0,
                          left: 0,
                          width: '100%',
                          transform: `translateY(${vItem.start}px)`,
                        }}
                        className="pb-3"
                      >
                        <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/80 p-4">
                          <div className="flex flex-wrap items-center justify-between gap-3">
                            <div className="flex flex-wrap items-center gap-2.5">
                              <button
                                type="button"
                                aria-expanded={isOpen}
                                aria-label={t(
                                  isOpen ? 'Collapse impacts for {name}' : 'Expand impacts for {name}',
                                  { name: targetLabel },
                                )}
                                onClick={() => setExpanded((prev) => ({ ...prev, [key]: !isOpen }))}
                                className="rounded p-1 text-slate-600 dark:text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800"
                              >
                                {isOpen ? (
                                  <ChevronDown className="h-4 w-4" />
                                ) : (
                                  <ChevronRight className="h-4 w-4" />
                                )}
                              </button>
                              <StateBadge state={p.state} />
                              <StateTypePill stateType={p.state_type} />
                              <StateAge since={p.problem_started_at} />
                              <ImpactTag isProblem />
                              <Link
                                to={objectPath(p.host_name, p.service_desc)}
                                className="font-mono text-sm font-bold text-sky-700 dark:text-sky-400 hover:underline"
                              >
                                {targetLabel}
                              </Link>
                              <span className="rounded bg-slate-200 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px] text-slate-600 dark:text-slate-400">
                                {p.realm}
                              </span>
                              <ObjectFlagPills
                                acknowledged={p.acknowledged}
                                inDowntime={p.in_downtime}
                                flapping={p.flapping}
                                downtimeLabel="DOWNTIME"
                              />
                            </div>

                            <div className="flex flex-wrap items-center gap-4">
                              <BusinessImpactBar
                                value={p.effective_business_impact}
                                base={p.business_impact}
                              />
                              {canOperate && (
                                <div className="flex items-center gap-1.5">
                                  <button
                                    type="button"
                                    disabled={isRechecking}
                                    onClick={() => forceCheckMutation.mutate(p)}
                                    className="rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-1 text-[11px] hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
                                  >
                                    {isRechecking ? t('Checking…') : t('Recheck')}
                                  </button>
                                  <button
                                    type="button"
                                    onClick={() => setModal({ kind: 'ack', target: p })}
                                    className="inline-flex items-center gap-1 rounded-lg border border-sky-500/40 bg-sky-500/10 px-2.5 py-1 text-[11px] font-medium text-sky-700 dark:text-sky-300 hover:bg-sky-500/20"
                                  >
                                    <Check className="h-3 w-3" aria-hidden="true" />{' '}{t('Ack')}
                                  </button>
                                  <button
                                    type="button"
                                    onClick={() => setModal({ kind: 'downtime', target: p })}
                                    className="inline-flex items-center gap-1 rounded-lg border border-amber-500/40 bg-amber-500/10 px-2.5 py-1 text-[11px] font-medium text-amber-800 dark:text-amber-300 hover:bg-amber-500/20"
                                  >
                                    <Clock className="h-3 w-3" aria-hidden="true" />{' '}{t('Downtime')}
                                  </button>
                                </div>
                              )}
                            </div>
                          </div>

                          <div className="mt-2 pl-9 font-mono text-xs text-slate-600 dark:text-slate-400 truncate">
                            {p.output}
                          </div>

                          {isOpen && p.impacts && p.impacts.length > 0 && (
                            <div className="mt-3 ml-9 rounded-xl border border-violet-500/20 bg-violet-500/5 p-3">
                              <div className="mb-1.5 text-[11px] font-semibold uppercase tracking-wider text-violet-700 dark:text-violet-300">
                                {t('Suppressed Downstream Impacts ({count})', { count: p.impacts.length })}
                              </div>
                              <div className="flex flex-wrap gap-2">
                                {p.impacts.map((imp) => (
                                  <Link
                                    key={imp}
                                    to={graphNodePath(imp)}
                                    className="rounded-md border border-violet-500/30 bg-white dark:bg-slate-900 px-2 py-0.5 font-mono text-[11px] text-violet-700 dark:text-violet-200 hover:underline"
                                  >
                                    {imp}
                                  </Link>
                                ))}
                              </div>
                            </div>
                          )}
                        </div>
                      </div>
                    );
                  })}
                </div>
              </div>
            )}
          </>
        )}
      </QueryStateGuard>

      {modal && (
        <CommandModal
          kind={modal.kind}
          objectType={modal.target.object_type}
          hostName={modal.target.host_name}
          serviceDesc={modal.target.service_desc}
          author={user.username}
          currentAck={currentAckOf(modal.target)}
          onClose={() => setModal(null)}
          onSuccess={() => {
            setNotice({ kind: 'success', message: phrase('Command dispatched successfully.') });
            refresh();
          }}
        />
      )}
    </div>
  );
};
