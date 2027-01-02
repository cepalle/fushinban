// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useRef, useState } from 'react';
import { useInfiniteQuery, useMutation, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { Check, ChevronDown, ChevronRight, Clock } from 'lucide-react';
import { api, errorText } from '../../api/client';
import { exploreApi, type ProblemSearch } from '../../api/explore';
import { invalidateAfterCommand, queryKeys } from '../../api/queryKeys';
import { useFallbackRefetchInterval } from '../../api/sse';
import type { AuthUser, ProblemSummary } from '../../api/types';
import { useCursorPaginatedList } from '../../hooks/useCursorPaginatedList';
import { useVirtualList } from '../../hooks/useVirtualList';
import { phrase, t } from '../../i18n/i18n';
import { formatCount } from '../../utils/numberFormat';
import { graphNodePath } from '../../utils/objectLink';
import { CommandModal, type ModalKind } from '../CommandModals';
import { currentAckOf } from '../commands/commandModalMachine';
import { InspectLink } from '../inspector/InspectLink';
import { inspectObject } from '../inspector/inspectTarget';
import { PaginationBar } from '../PaginationBar';
import { QueryStateGuard } from '../QueryStateGuard';
import { BusinessImpactBar, ImpactTag, ObjectFlagPills, StateBadge, StateTypePill } from '../StateBadge';
import { StateAge } from '../Timestamp';
import { ToastBanner, type ToastNotice } from '../ToastBanner';
import { NoProblem } from './NoProblem';
import { isNarrowed } from './problemFilters';

const PAGE_SIZE = 100;
/** Past that many, the impacts of a problem stay folded: they would fill the screen. */
const MAX_IMPACTS_OPEN = 12;
const MAX_IMPACTS_SHOWN = 30;

const getProblemKey = (p: ProblemSummary) => `${p.object_type}:${p.host_name}/${p.service_desc || ''}`;

/** The root problems one by one, each with what suffers from it. */
export const ProblemList: React.FC<{
  search: ProblemSearch;
  user: AuthUser;
  onClear: () => void;
}> = ({ search, user, onClear }) => {
  const qc = useQueryClient();
  const refetchInterval = useFallbackRefetchInterval(15_000);
  const searchKey = JSON.stringify(search);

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
    queryKey: [...queryKeys.problems, search],
    initialPageParam: '',
    queryFn: ({ pageParam }) => exploreApi.problems({ ...search, limit: PAGE_SIZE, cursor: pageParam }),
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
    resetKey: searchKey,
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
    <div className="space-y-3">
      <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />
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

            {problems.length === 0 ? (
              <NoProblem narrowed={isNarrowed(search)} onClear={onClear} />
            ) : (
              <div
                ref={scrollRef}
                data-testid="problems-virtual-list"
                className="max-h-[70vh] overflow-y-auto pr-1 md:max-h-none md:h-[calc(100vh-20rem)] md:min-h-[24rem]"
              >
                <div style={{ height: `${totalSize}px`, position: 'relative' }}>
                  {virtualItems.map((vItem) => {
                    const p = problems[vItem.index];
                    if (!p) return null;
                    const key = `${p.object_type}:${p.host_name}/${p.service_desc || ''}`;
                    const impacts = p.impacts ?? [];
                    const isOpen = expanded[key] ?? impacts.length <= MAX_IMPACTS_OPEN;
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
                              <InspectLink
                                target={inspectObject(p.host_name, p.service_desc)}
                                className="font-mono text-sm font-bold text-sky-700 dark:text-sky-400 hover:underline"
                              >
                                {targetLabel}
                              </InspectLink>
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

                          {impacts.length > 0 && (
                            <div className="mt-3 ml-9 rounded-xl border border-violet-500/20 bg-violet-500/5 p-3">
                              <div className="text-[11px] font-semibold uppercase tracking-wider text-violet-700 dark:text-violet-300">
                                {t('Suppressed Downstream Impacts ({count})', { count: formatCount(impacts.length) })}
                              </div>
                              {isOpen && (
                                <div className="mt-1.5 flex flex-wrap items-center gap-2">
                                  {impacts.slice(0, MAX_IMPACTS_SHOWN).map((imp) => (
                                    <Link
                                      key={imp}
                                      to={graphNodePath(imp)}
                                      className="rounded-md border border-violet-500/30 bg-white dark:bg-slate-900 px-2 py-0.5 font-mono text-[11px] text-violet-700 dark:text-violet-200 hover:underline"
                                    >
                                      {imp}
                                    </Link>
                                  ))}
                                  {impacts.length > MAX_IMPACTS_SHOWN && (
                                    <InspectLink
                                      target={inspectObject(p.host_name, p.service_desc)}
                                      className="text-[11px] font-semibold text-sky-700 hover:underline dark:text-sky-400"
                                    >
                                      {t('and {count} more', { count: formatCount(impacts.length - MAX_IMPACTS_SHOWN) })}
                                    </InspectLink>
                                  )}
                                </div>
                              )}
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
