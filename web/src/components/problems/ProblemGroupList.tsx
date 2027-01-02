// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useRef, useState } from 'react';
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { errorText } from '../../api/client';
import {
  exploreApi,
  type ProblemCommand,
  type ProblemGroup,
  type ProblemGroupBy,
  type ProblemSearch,
} from '../../api/explore';
import { AGGREGATE_REFRESH_MS, invalidateAfterCommand, queryKeys } from '../../api/queryKeys';
import type { AuthUser } from '../../api/types';
import { narrowSelection } from '../../explore/selection';
import { problemGroupTarget } from '../../explore/targets';
import { msg, phrase, t } from '../../i18n/i18n';
import { Trans } from '../../i18n/Trans';
import { formatBulkNotice } from '../../utils/bulkActions';
import { formatCount, problemCount, toHandleCount } from '../../utils/numberFormat';
import { BulkActionModal, type BulkModalKind } from '../BulkActionModal';
import { ProblemGroupRow } from '../explore/ProblemGroupRow';
import { inspectObject } from '../inspector/inspectTarget';
import { useInspector } from '../inspector/useInspector';
import { PaginationBar } from '../PaginationBar';
import { QueryStateGuard } from '../QueryStateGuard';
import { ToastBanner, type ToastNotice } from '../ToastBanner';
import { NoProblem } from './NoProblem';
import { isNarrowed } from './problemFilters';
import { useTriageKeyboard } from './useTriageKeyboard';

const PAGE = 50;
const COMMAND_TITLES = {
  acknowledge: msg('Bulk acknowledge'),
  downtime: msg('Bulk downtime'),
  force_check: msg('Bulk recheck'),
} as const;

function groupSearchOf(
  base: ProblemSearch,
  by: ProblemGroupBy,
  group: ProblemGroup,
): ProblemSearch {
  if (by === 'symptom') {
    return { ...base, symptom: group.key };
  }
  return {
    ...base,
    selection: narrowSelection(base.selection ?? {}, by, group.key),
  };
}

/** The problems put together by what they share: a few lines to read, however many there are. */
export const ProblemGroupList: React.FC<{
  by: ProblemGroupBy;
  search: ProblemSearch;
  user?: AuthUser;
  onClear: () => void;
}> = ({ by, search, user, onClear }) => {
  const qc = useQueryClient();
  const { inspect } = useInspector();
  const listRef = useRef<HTMLDivElement | null>(null);
  const [page, setPage] = useState(0);
  const [modal, setModal] = useState<{ kind: BulkModalKind; group: ProblemGroup } | null>(null);
  const [notice, setNotice] = useState<ToastNotice | null>(null);
  const canOperate = Boolean(user && (user.role === 'admin' || user.role === 'operator'));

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
  const items = useMemo(() => data?.items ?? [], [data?.items]);

  const groupCommand = useMutation({
    mutationFn: (payload: { readonly targetSearch: ProblemSearch; readonly command: ProblemCommand }) =>
      exploreApi.command(payload.targetSearch, payload.command),
    onSuccess: ({ succeeded, failed, errors }, { command }) => {
      setModal(null);
      setNotice(
        formatBulkNotice(phrase(COMMAND_TITLES[command.action]), phrase('problem(s)'), {
          succeeded,
          failed,
          errors,
        }),
      );
      void invalidateAfterCommand(qc);
    },
    onError: (err) => {
      setNotice({
        kind: 'error',
        message: errorText(err, phrase('The command was not sent.')),
      });
    },
  });

  const recheckGroup = useMutation({
    mutationFn: (group: ProblemGroup) =>
      exploreApi.command(groupSearchOf(search, shownBy, group), { action: 'force_check' }),
    onSuccess: ({ succeeded, failed, errors }) => {
      if (succeeded + failed === 0) return;
      setNotice(
        formatBulkNotice(phrase('Bulk recheck'), phrase('problem(s)'), {
          succeeded,
          failed,
          errors,
        }),
      );
      void invalidateAfterCommand(qc);
    },
    onError: (err) => {
      setNotice({
        kind: 'error',
        message: errorText(err, phrase('Force check failed')),
      });
    },
  });

  const itemKeys = useMemo(() => items.map((g) => g.key), [items]);

  const { activeIndex } = useTriageKeyboard({
    itemCount: items.length,
    itemKeys,
    resetKey: `${searchKey}:${page}`,
    canOperate,
    onInspect: (idx) => {
      const group = items[idx];
      if (!group) return;
      const only = group.total === 1 ? group.samples[0] : undefined;
      inspect(
        only && shownBy === 'symptom'
          ? inspectObject(only.host_name, only.service_desc)
          : problemGroupTarget(search.selection ?? {}, shownBy, group),
      );
    },
    onAck: (idx) => {
      const group = items[idx];
      if (group) setModal({ kind: 'ack', group });
    },
    onDowntime: (idx) => {
      const group = items[idx];
      if (group) setModal({ kind: 'downtime', group });
    },
    onRecheck: (idx) => {
      const group = items[idx];
      if (group) recheckGroup.mutate(group);
    },
  });

  useEffect(() => {
    if (activeIndex < 0) return;
    const el = listRef.current?.querySelector<HTMLElement>('[data-triage-active="true"]');
    if (el && typeof el.scrollIntoView === 'function') {
      el.scrollIntoView({ block: 'nearest' });
    }
  }, [activeIndex]);

  return (
    <div className="space-y-3">
      <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />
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
              <div className="flex flex-wrap items-center justify-between gap-2">
                <p className="text-sm" data-testid="problem-groups-summary">
                  <Trans
                    message={
                      data.total === 1
                        ? msg('{problems} in one group, {unhandled}')
                        : msg('{problems} in {groups} groups, {unhandled}')
                    }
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
                {canOperate && (
                  <span className="hidden font-mono text-[11px] text-slate-500 sm:inline">
                    {t('j/k navigate · Enter inspect · a ack · d downtime · r recheck')}
                  </span>
                )}
              </div>
              <div
                ref={listRef}
                className="divide-y divide-slate-100 rounded-2xl border border-slate-200 bg-white p-2 dark:divide-slate-800/70 dark:border-slate-800 dark:bg-slate-900/70"
              >
                {items.map((group, idx) => {
                  const isActive = idx === activeIndex;
                  return (
                    <div
                      key={group.key}
                      data-triage-active={isActive ? 'true' : undefined}
                      className={
                        isActive
                          ? 'rounded-lg ring-2 ring-sky-500 ring-offset-1 dark:ring-offset-slate-900'
                          : ''
                      }
                    >
                      <ProblemGroupRow group={group} by={shownBy} selection={search.selection ?? {}} />
                    </div>
                  );
                })}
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

      {modal && (
        <BulkActionModal
          kind={modal.kind}
          count={modal.group.total}
          acknowledgedCount={modal.group.acknowledged}
          objectLabel={t('problem(s)')}
          busy={groupCommand.isPending}
          onClose={() => setModal(null)}
          onSubmitAck={({ comment, sticky, persistent, notify, includeAcknowledged }) =>
            groupCommand.mutate({
              targetSearch: groupSearchOf(search, shownBy, modal.group),
              command: {
                action: 'acknowledge',
                comment,
                sticky,
                persistent,
                notify,
                include_acknowledged: includeAcknowledged,
              },
            })
          }
          onSubmitDowntime={({ comment, startTime, endTime }) =>
            groupCommand.mutate({
              targetSearch: groupSearchOf(search, shownBy, modal.group),
              command: {
                action: 'downtime',
                comment,
                start_time: startTime,
                end_time: endTime,
              },
            })
          }
        />
      )}
    </div>
  );
};
