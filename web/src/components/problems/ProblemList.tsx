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
import { useBulkSelection } from '../../hooks/useBulkSelection';
import { useCursorPaginatedList } from '../../hooks/useCursorPaginatedList';
import { useVirtualList } from '../../hooks/useVirtualList';
import { msg, phrase, t, type Message } from '../../i18n/i18n';
import { assertNever } from '../../utils/assertNever';
import { formatBulkNotice, runBounded } from '../../utils/bulkActions';
import { formatCount } from '../../utils/numberFormat';
import { graphNodePath } from '../../utils/objectLink';
import {
  classifyProblemUrgency,
  type ProblemUrgencyTone,
} from '../../utils/triageShortcuts';
import { BulkActionBar } from '../BulkActionBar';
import {
  BulkActionModal,
  type BulkAckParams,
  type BulkDowntimeParams,
  type BulkModalKind,
} from '../BulkActionModal';
import { CommandModal, type ModalKind } from '../CommandModals';
import { currentAckOf } from '../commands/commandModalMachine';
import { InspectLink } from '../inspector/InspectLink';
import { inspectObject } from '../inspector/inspectTarget';
import { useInspector } from '../inspector/useInspector';
import { PaginationBar } from '../PaginationBar';
import { QueryStateGuard } from '../QueryStateGuard';
import { SnoozeMenu } from '../SnoozeMenu';
import { BusinessImpactBar, ImpactTag, ObjectFlagPills, StateBadge, StateTypePill } from '../StateBadge';
import { StateAge } from '../Timestamp';
import { ToastBanner, type ToastNotice } from '../ToastBanner';
import { NoProblem } from './NoProblem';
import { isNarrowed } from './problemFilters';
import { useTriageKeyboard } from './useTriageKeyboard';

const PAGE_SIZE = 100;
const CONCURRENT_COMMANDS = 5;
/** Past that many, the impacts of a problem stay folded: they would fill the screen. */
const MAX_IMPACTS_OPEN = 12;
const MAX_IMPACTS_SHOWN = 30;
const TRUNCATED_OUTPUT_THRESHOLD = 100;

const getProblemKey = (p: ProblemSummary) => `${p.object_type}:${p.host_name}/${p.service_desc || ''}`;
const problemLabel = (p: ProblemSummary) =>
  p.service_desc ? `${p.host_name} / ${p.service_desc}` : p.host_name;

function cardUrgencyClass(tone: ProblemUrgencyTone): string {
  switch (tone) {
    case 'critical':
      return 'border-slate-200 dark:border-slate-800 border-l-[3px] border-l-rose-600 dark:border-l-rose-500 bg-white dark:bg-slate-900/90';
    case 'warning':
      return 'border-slate-200 dark:border-slate-800 border-l-[3px] border-l-amber-500 dark:border-l-amber-400 bg-white dark:bg-slate-900/90';
    case 'unknown':
      return 'border-slate-200 dark:border-slate-800 border-l-[3px] border-l-violet-500 dark:border-l-violet-400 bg-white dark:bg-slate-900/90';
    case 'handled':
      return 'border-slate-200/80 dark:border-slate-800/80 border-l-[3px] border-l-slate-400 dark:border-l-slate-600 bg-slate-50/70 dark:bg-slate-900/50 opacity-85';
    default:
      return assertNever(tone, 'ProblemUrgencyTone');
  }
}

/** The root problems one by one, each with what suffers from it. */
export const ProblemList: React.FC<{
  search: ProblemSearch;
  user: AuthUser;
  onClear: () => void;
}> = ({ search, user, onClear }) => {
  const qc = useQueryClient();
  const { inspect } = useInspector();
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
  const [expandedOutput, setExpandedOutput] = useState<Record<string, boolean>>({});
  const [modal, setModal] = useState<{ kind: ModalKind; target: ProblemSummary } | null>(null);
  const [bulkModal, setBulkModal] = useState<BulkModalKind>(null);
  const [bulkBusy, setBulkBusy] = useState(false);
  const [notice, setNotice] = useState<ToastNotice | null>(null);
  const canOperate = user.role === 'admin' || user.role === 'operator';
  const didMountRef = useRef(false);

  const selection = useBulkSelection(problems, getProblemKey, searchKey);
  const { selectedItems } = selection;
  const unacknowledgedSelected = useMemo(
    () => selectedItems.filter((p) => !p.acknowledged),
    [selectedItems],
  );
  const acknowledgedSelectedCount = selectedItems.length - unacknowledgedSelected.length;

  const refresh = () => {
    void invalidateAfterCommand(qc);
  };

  const forceCheckMutation = useMutation({
    mutationFn: (p: ProblemSummary) => api.forceCheck(p.object_type, p.host_name, p.service_desc),
    onSuccess: (_res, p) => {
      const label = problemLabel(p);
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

  const runBulk = async (
    title: Message,
    targets: readonly ProblemSummary[],
    command: (p: ProblemSummary) => Promise<unknown>,
  ) => {
    if (targets.length === 0) return;
    setBulkBusy(true);
    try {
      const result = await runBounded(targets, CONCURRENT_COMMANDS, command, problemLabel);
      setNotice(formatBulkNotice(phrase(title), phrase('problem(s)'), result));
      setBulkModal(null);
      selection.clear();
      refresh();
    } finally {
      setBulkBusy(false);
    }
  };

  const handleBulkRecheck = () =>
    void runBulk(msg('Bulk recheck'), selectedItems, (p) =>
      api.forceCheck(p.object_type, p.host_name, p.service_desc),
    );

  const handleBulkAck = ({ includeAcknowledged, ...options }: BulkAckParams) =>
    void runBulk(
      msg('Bulk acknowledge'),
      includeAcknowledged ? selectedItems : unacknowledgedSelected,
      (p) =>
        api.acknowledge({
          object_type: p.object_type,
          host_name: p.host_name,
          service_desc: p.service_desc,
          ...options,
        }),
    );

  const handleBulkDowntime = ({ comment, startTime, endTime }: BulkDowntimeParams) =>
    void runBulk(msg('Bulk downtime'), selectedItems, (p) =>
      api.scheduleDowntime({
        object_type: p.object_type,
        host_name: p.host_name,
        service_desc: p.service_desc,
        comment,
        start_time: startTime,
        end_time: endTime,
      }),
    );

  const { scrollRef, virtualizer, virtualItems, totalSize } = useVirtualList({
    count: problems.length,
    estimateSize: 132,
    overscan: 6,
  });

  const problemKeys = useMemo(() => problems.map(getProblemKey), [problems]);

  const { activeIndex } = useTriageKeyboard({
    itemCount: problems.length,
    itemKeys: problemKeys,
    resetKey: searchKey,
    canOperate,
    onMove: (idx) => {
      virtualizer.scrollToIndex(idx, { align: 'auto' });
    },
    onInspect: (idx) => {
      const p = problems[idx];
      if (p) inspect(inspectObject(p.host_name, p.service_desc));
    },
    onAck: (idx) => {
      const p = problems[idx];
      if (p) setModal({ kind: 'ack', target: p });
    },
    onDowntime: (idx) => {
      const p = problems[idx];
      if (p) setModal({ kind: 'downtime', target: p });
    },
    onRecheck: (idx) => {
      const p = problems[idx];
      if (p) forceCheckMutation.mutate(p);
    },
  });

  useEffect(() => {
    if (activeIndex < 0) return;
    const el = scrollRef.current?.querySelector<HTMLElement>('[data-triage-active="true"]');
    if (el && typeof el.scrollIntoView === 'function') {
      el.scrollIntoView({ block: 'nearest' });
    }
  }, [activeIndex, scrollRef]);

  useEffect(() => {
    if (!didMountRef.current) {
      didMountRef.current = true;
      return;
    }
    virtualizer.measure();
  }, [expanded, expandedOutput, virtualizer]);

  return (
    <div className="space-y-3">
      <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />
      {canOperate && (
        <BulkActionBar
          ariaLabel={t('Bulk problem actions')}
          count={selection.selectedCount}
          problemCount={selection.selectedCount}
          objectLabel={t('problem(s)')}
          busy={bulkBusy}
          onRecheck={handleBulkRecheck}
          onAck={() => setBulkModal('ack')}
          onDowntime={() => setBulkModal('downtime')}
          onClear={selection.clear}
        />
      )}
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

            {canOperate && problems.length > 0 && (
              <div className="flex items-center justify-between px-1 text-xs text-slate-600 dark:text-slate-400">
                <label className="inline-flex items-center gap-2 font-medium">
                  <input
                    type="checkbox"
                    checked={selection.allVisibleSelected}
                    onChange={selection.toggleAll}
                    aria-label={t('Select all visible problems')}
                    className="h-3.5 w-3.5 accent-sky-700"
                  />
                  {t('Select all visible')}
                </label>
                <span className="hidden font-mono text-[11px] text-slate-500 sm:inline">
                  {t('j/k navigate · Enter inspect · a ack · d downtime · r recheck')}
                </span>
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
                    const key = getProblemKey(p);
                    const impacts = p.impacts ?? [];
                    const isOpen = expanded[key] ?? impacts.length <= MAX_IMPACTS_OPEN;
                    const targetLabel = problemLabel(p);
                    const isRechecking =
                      forceCheckMutation.isPending &&
                      forceCheckMutation.variables.host_name === p.host_name &&
                      forceCheckMutation.variables.service_desc === p.service_desc;
                    const isTriageActive = vItem.index === activeIndex;
                    const urgency = classifyProblemUrgency(p);
                    const canExpandOutput =
                      p.output.length > TRUNCATED_OUTPUT_THRESHOLD || p.output.includes('\n');
                    const isOutputExpanded = Boolean(expandedOutput[key]);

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
                        <div
                          data-triage-active={isTriageActive ? 'true' : undefined}
                          data-urgency={urgency}
                          className={`rounded-2xl border p-4 transition-shadow ${cardUrgencyClass(urgency)} ${
                            isTriageActive
                              ? 'ring-2 ring-sky-500 ring-offset-1 dark:ring-offset-slate-950'
                              : ''
                          }`}
                        >
                          <div className="flex flex-wrap items-center justify-between gap-3">
                            <div className="flex flex-wrap items-center gap-2.5">
                              {canOperate && (
                                <input
                                  type="checkbox"
                                  checked={selection.isSelected(key)}
                                  onChange={() => selection.toggleOne(p)}
                                  aria-label={t('Select {name}', { name: targetLabel })}
                                  className="h-3.5 w-3.5 shrink-0 accent-sky-700"
                                />
                              )}
                              <button
                                type="button"
                                aria-expanded={isOpen}
                                aria-label={t(
                                  isOpen ? 'Collapse impacts for {name}' : 'Expand impacts for {name}',
                                  { name: targetLabel },
                                )}
                                onClick={() => setExpanded((prev) => ({ ...prev, [key]: !isOpen }))}
                                className="rounded p-1 text-slate-600 hover:bg-slate-100 dark:text-slate-400 dark:hover:bg-slate-800"
                              >
                                {isOpen ? (
                                  <ChevronDown className="h-4 w-4" />
                                ) : (
                                  <ChevronRight className="h-4 w-4" />
                                )}
                              </button>
                              <StateBadge state={p.state} />
                              <StateTypePill stateType={p.state_type} />
                              <StateAge since={p.problem_started_at} problem />
                              <ImpactTag isProblem />
                              <InspectLink
                                target={inspectObject(p.host_name, p.service_desc)}
                                className="font-mono text-sm font-bold text-sky-700 hover:underline dark:text-sky-400"
                              >
                                {targetLabel}
                              </InspectLink>
                              <span className="rounded bg-slate-200 px-1.5 py-0.5 font-mono text-[10px] text-slate-600 dark:bg-slate-800 dark:text-slate-400">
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
                                <div className="flex flex-wrap items-center gap-1.5">
                                  <button
                                    type="button"
                                    disabled={isRechecking}
                                    onClick={() => forceCheckMutation.mutate(p)}
                                    className="rounded-lg border border-slate-300 px-2.5 py-1 text-[11px] hover:bg-slate-100 disabled:opacity-50 dark:border-slate-700 dark:hover:bg-slate-800"
                                  >
                                    {isRechecking ? t('Checking…') : t('Recheck')}
                                  </button>
                                  <button
                                    type="button"
                                    onClick={() => setModal({ kind: 'ack', target: p })}
                                    className="inline-flex items-center gap-1 rounded-lg border border-sky-500/40 bg-sky-500/10 px-2.5 py-1 text-[11px] font-medium text-sky-700 hover:bg-sky-500/20 dark:text-sky-300"
                                  >
                                    <Check className="h-3 w-3" aria-hidden="true" />{' '}
                                    {t('Ack')}
                                  </button>
                                  <SnoozeMenu
                                    objectType={p.object_type}
                                    hostName={p.host_name}
                                    serviceDesc={p.service_desc}
                                    onSuccess={(preset) => {
                                      setNotice({
                                        kind: 'success',
                                        message: phrase('Snoozed {label} for {duration}.', {
                                          label: targetLabel,
                                          duration: preset.label,
                                        }),
                                      });
                                    }}
                                    onError={(err) => {
                                      setNotice({
                                        kind: 'error',
                                        message: errorText(err, phrase('Quick snooze failed')),
                                      });
                                    }}
                                  />
                                  <button
                                    type="button"
                                    onClick={() => setModal({ kind: 'downtime', target: p })}
                                    className="inline-flex items-center gap-1 rounded-lg border border-amber-500/40 bg-amber-500/10 px-2.5 py-1 text-[11px] font-medium text-amber-800 hover:bg-amber-500/20 dark:text-amber-300"
                                  >
                                    <Clock className="h-3 w-3" aria-hidden="true" />{' '}
                                    {t('Downtime')}
                                  </button>
                                </div>
                              )}
                            </div>
                          </div>

                          <div className="mt-2 flex items-start gap-2 pl-9">
                            <div
                              title={p.output}
                              className={`min-w-0 flex-1 font-mono text-xs text-slate-600 dark:text-slate-400 ${
                                isOutputExpanded ? 'whitespace-pre-wrap break-words' : 'truncate'
                              }`}
                            >
                              {p.output}
                            </div>
                            {canExpandOutput && (
                              <button
                                type="button"
                                aria-expanded={isOutputExpanded}
                                onClick={() =>
                                  setExpandedOutput((prev) => ({
                                    ...prev,
                                    [key]: !isOutputExpanded,
                                  }))
                                }
                                className="shrink-0 rounded px-1.5 py-0.5 text-[11px] font-medium text-sky-700 hover:bg-sky-500/10 hover:underline dark:text-sky-400"
                              >
                                {isOutputExpanded ? t('Less') : t('More')}
                              </button>
                            )}
                          </div>

                          {impacts.length > 0 && (
                            <div className="mt-3 ml-9 rounded-xl border border-violet-500/20 bg-violet-500/5 p-3">
                              <div className="text-[11px] font-semibold uppercase tracking-wider text-violet-700 dark:text-violet-300">
                                {t('Suppressed Downstream Impacts ({count})', {
                                  count: formatCount(impacts.length),
                                })}
                              </div>
                              {isOpen && (
                                <div className="mt-1.5 flex flex-wrap items-center gap-2">
                                  {impacts.slice(0, MAX_IMPACTS_SHOWN).map((imp) => (
                                    <Link
                                      key={imp}
                                      to={graphNodePath(imp)}
                                      className="rounded-md border border-violet-500/30 bg-white px-2 py-0.5 font-mono text-[11px] text-violet-700 hover:underline dark:bg-slate-900 dark:text-violet-200"
                                    >
                                      {imp}
                                    </Link>
                                  ))}
                                  {impacts.length > MAX_IMPACTS_SHOWN && (
                                    <InspectLink
                                      target={inspectObject(p.host_name, p.service_desc)}
                                      className="text-[11px] font-semibold text-sky-700 hover:underline dark:text-sky-400"
                                    >
                                      {t('and {count} more', {
                                        count: formatCount(impacts.length - MAX_IMPACTS_SHOWN),
                                      })}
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

      <BulkActionModal
        kind={bulkModal}
        count={selection.selectedCount}
        acknowledgedCount={acknowledgedSelectedCount}
        objectLabel={t('problem(s)')}
        busy={bulkBusy}
        onClose={() => setBulkModal(null)}
        onSubmitAck={handleBulkAck}
        onSubmitDowntime={handleBulkDowntime}
      />
    </div>
  );
};
