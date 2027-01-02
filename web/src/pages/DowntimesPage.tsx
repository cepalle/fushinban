// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  CheckCircle2,
  Clock,
  MessageSquare,
  Plus,
  RefreshCw,
  Repeat,
  Trash2,
  XCircle,
} from 'lucide-react';
import { api, errorText } from '../api/client';
import { invalidateAfterCommand, queryKeys } from '../api/queryKeys';
import type { Acknowledgement, AuthUser, Comment, Downtime } from '../api/types';
import { DataTable } from '../components/DataTable';
import {
  CreateAnnotationModal,
  type AnnotationModalKind,
} from '../components/downtimes/CreateAnnotationModal';
import { DowntimeTimelineBar } from '../components/downtimes/DowntimeTimelineBar';
import { RecurringSchedulesTab } from '../components/downtimes/RecurringSchedulesTab';
import { InspectLink } from '../components/inspector/InspectLink';
import { inspectObject } from '../components/inspector/inspectTarget';
import { useInspector } from '../components/inspector/useInspector';
import { ModalDialog } from '../components/ModalDialog';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { DowntimeStatusBadge } from '../components/StateBadge';
import { TabBar } from '../components/TabBar';
import { tabPanelProps } from '../components/tabBarLogic';
import { Timestamp } from '../components/Timestamp';
import { ToastBanner, type ToastNotice } from '../components/ToastBanner';
import { useBulkSelection } from '../hooks/useBulkSelection';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useNow } from '../hooks/useNow';
import { useUrlSyncedFilters, type UrlFilterSchema } from '../hooks/useUrlSyncedFilters';
import { type DisplayText, type Message, msg, phrase, t } from '../i18n/i18n';
import { formatBulkNotice, runBounded } from '../utils/bulkActions';
import { formatDurationMs } from '../utils/chartGeometry';
import { formatNagiosDate, useDateFormat } from '../utils/dateFormat';
import {
  DOWNTIME_STATUS_FILTERS,
  classifyAckExpiry,
  computeDowntimeStatusCounts,
  filterDowntimesByStatus,
  isDowntimeCancellable,
  type DowntimeStatusFilter,
  type TimelineWindowId,
} from '../utils/downtimeTimeline';
import { objectLabel } from '../utils/objectLink';
import { formatGroupDowntimeToast } from '../utils/recurringSchedulePure';

const CONCURRENT_COMMANDS = 5;

const DOWNTIMES_URL_SCHEMA = {
  tab: {
    kind: 'enum',
    values: ['downtimes', 'comments', 'acknowledgements', 'recurring'],
    defaultValue: 'downtimes',
  },
  host: { kind: 'string' },
  active: { kind: 'boolean' },
  status: {
    kind: 'enum',
    values: DOWNTIME_STATUS_FILTERS,
    defaultValue: 'all',
  },
} as const satisfies UrlFilterSchema;

const STATUS_PILL_LABELS: Readonly<Record<DowntimeStatusFilter, Message>> = {
  all: msg('All'),
  active: msg('Active'),
  scheduled: msg('Scheduled'),
  ended: msg('Ended'),
  cancelled: msg('Cancelled'),
};

export const DowntimesPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const [dateFormat] = useDateFormat();
  const nowMs = useNow();
  const { inspect } = useInspector();
  const canOperate = user.role === 'admin' || user.role === 'operator';
  const { filters, setFilter, setFilters } = useUrlSyncedFilters(DOWNTIMES_URL_SCHEMA);
  const { tab, host: hostFilter, active: activeOnly, status } = filters;
  const effectiveStatus: DowntimeStatusFilter =
    status !== 'all' ? status : activeOnly ? 'active' : 'all';

  const debouncedHostFilter = useDebouncedValue(hostFilter.trim(), 250);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [bulkBusy, setBulkBusy] = useState(false);
  const [notice, setNotice] = useState<ToastNotice | null>(null);
  const [timelineWindow, setTimelineWindow] = useState<TimelineWindowId>('24h');
  const [modalKind, setModalKind] = useState<AnnotationModalKind>(null);
  const [bulkConfirm, setBulkConfirm] = useState<'downtimes' | 'comments' | 'acknowledgements' | null>(null);

  const downtimesQuery = useQuery({
    queryKey: [...queryKeys.downtimes, debouncedHostFilter],
    queryFn: () => api.listDowntimes({ host: debouncedHostFilter || undefined }),
    enabled: tab === 'downtimes',
  });

  const commentsQuery = useQuery({
    queryKey: [...queryKeys.comments, debouncedHostFilter],
    queryFn: () => api.listComments({ host: debouncedHostFilter || undefined }),
    enabled: tab === 'comments',
  });

  const acksQuery = useQuery({
    queryKey: [...queryKeys.acknowledgements, debouncedHostFilter],
    queryFn: () => api.listAcknowledgements({ host: debouncedHostFilter || undefined, active: true }),
    enabled: tab === 'acknowledgements',
  });

  const allDowntimes = useMemo(() => downtimesQuery.data ?? [], [downtimesQuery.data]);
  const statusCounts = useMemo(
    () => computeDowntimeStatusCounts(allDowntimes, nowMs),
    [allDowntimes, nowMs],
  );
  const visibleDowntimes = useMemo(
    () => filterDowntimesByStatus(allDowntimes, effectiveStatus, nowMs),
    [allDowntimes, effectiveStatus, nowMs],
  );
  const cancellableDowntimes = useMemo(
    () => visibleDowntimes.filter((dt) => isDowntimeCancellable(dt, nowMs)),
    [visibleDowntimes, nowMs],
  );
  const comments = useMemo(() => commentsQuery.data ?? [], [commentsQuery.data]);
  const acks = useMemo(() => acksQuery.data ?? [], [acksQuery.data]);

  const dtResetKey = `${debouncedHostFilter}:${effectiveStatus}`;
  const dtSelection = useBulkSelection<Downtime>(cancellableDowntimes, (dt) => dt.id, dtResetKey);
  const commentSelection = useBulkSelection<Comment>(comments, (c) => c.id, debouncedHostFilter);
  const ackSelection = useBulkSelection<Acknowledgement>(acks, (a) => a.id, debouncedHostFilter);

  const refresh = () => {
    void qc.invalidateQueries({ queryKey: queryKeys.downtimes });
    void qc.invalidateQueries({ queryKey: queryKeys.recurringDowntimes });
    void qc.invalidateQueries({ queryKey: queryKeys.comments });
    void qc.invalidateQueries({ queryKey: queryKeys.acknowledgements });
    void invalidateAfterCommand(qc);
  };

  const runAction = async (key: string, label: DisplayText, fn: () => Promise<unknown>) => {
    setBusyId(key);
    try {
      await fn();
      setNotice({ kind: 'success', message: phrase('{label} succeeded.', { label }) });
      refresh();
    } catch (err) {
      setNotice({ kind: 'error', message: errorText(err, phrase('{label} failed', { label })) });
    } finally {
      setBusyId(null);
    }
  };

  const handleBulkCancelDowntimes = async () => {
    const targets = dtSelection.selectedItems.filter((dt) => isDowntimeCancellable(dt, nowMs));
    if (targets.length === 0) {
      setBulkConfirm(null);
      return;
    }
    setBulkBusy(true);
    try {
      const res = await runBounded(
        targets,
        CONCURRENT_COMMANDS,
        (dt) => api.cancelDowntime(dt.id, dt.host_name),
        (dt) => objectLabel(dt.host_name, dt.service_desc),
      );
      setNotice(formatBulkNotice(phrase('Bulk cancel downtime'), phrase('downtime(s)'), res));
      dtSelection.clear();
      refresh();
    } finally {
      setBulkBusy(false);
      setBulkConfirm(null);
    }
  };

  const handleBulkDeleteComments = async () => {
    const targets = commentSelection.selectedItems;
    if (targets.length === 0) {
      setBulkConfirm(null);
      return;
    }
    setBulkBusy(true);
    try {
      const res = await runBounded(
        targets,
        CONCURRENT_COMMANDS,
        (c) => api.deleteComment(c.id, c.host_name ?? ''),
        (c) => objectLabel(c.host_name ?? '', c.service_desc),
      );
      setNotice(formatBulkNotice(phrase('Bulk delete comment'), phrase('comment(s)'), res));
      commentSelection.clear();
      refresh();
    } finally {
      setBulkBusy(false);
      setBulkConfirm(null);
    }
  };

  const handleBulkRemoveAcks = async () => {
    const targets = ackSelection.selectedItems;
    if (targets.length === 0) {
      setBulkConfirm(null);
      return;
    }
    setBulkBusy(true);
    try {
      const res = await runBounded(
        targets,
        CONCURRENT_COMMANDS,
        (ack) =>
          api.removeAck(
            ack.object_type ?? (ack.service_desc ? 'service' : 'host'),
            ack.host_name ?? '',
            ack.service_desc,
          ),
        (ack) => objectLabel(ack.host_name ?? '', ack.service_desc),
      );
      setNotice(
        formatBulkNotice(phrase('Bulk remove acknowledgement'), phrase('acknowledgement(s)'), res),
      );
      ackSelection.clear();
      refresh();
    } finally {
      setBulkBusy(false);
      setBulkConfirm(null);
    }
  };

  const selectStatus = (next: DowntimeStatusFilter) => {
    setFilters({ status: next, active: next === 'active' });
  };

  const isAnyBusy = busyId !== null || bulkBusy;

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">{t('Downtimes & Comments')}</h1>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t('Global view of scheduled maintenance windows, operator comments, and active acknowledgements.')}
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {canOperate && (
            <>
              <button
                type="button"
                onClick={() => setModalKind('downtime')}
                className="inline-flex h-8 items-center gap-1.5 rounded-lg bg-sky-700 px-3 text-xs font-semibold text-white hover:bg-sky-800"
              >
                <Plus className="h-3.5 w-3.5" aria-hidden="true" />
                {t('Schedule Downtime')}
              </button>
              <button
                type="button"
                onClick={() => setModalKind('comment')}
                className="inline-flex h-8 items-center gap-1.5 rounded-lg border border-sky-500/40 bg-sky-500/10 px-3 text-xs font-medium text-sky-800 hover:bg-sky-500/20 dark:text-sky-200"
              >
                <Plus className="h-3.5 w-3.5" aria-hidden="true" />
                {t('Add Comment')}
              </button>
            </>
          )}
          <button
            type="button"
            onClick={refresh}
            className="inline-flex h-8 items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Refresh')}
          </button>
        </div>
      </div>

      <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />

      <div className="flex flex-wrap items-center justify-between gap-3">
        <TabBar
          label={t('Annotation category')}
          idPrefix="downtimes"
          activeId={tab}
          onChange={(id) => setFilter('tab', id, { replace: false })}
          tabs={[
            { id: 'downtimes', label: t('Downtimes'), icon: Clock },
            { id: 'comments', label: t('Comments'), icon: MessageSquare },
            { id: 'acknowledgements', label: t('Acknowledgements'), icon: CheckCircle2 },
            { id: 'recurring', label: t('Recurring Schedules'), icon: Repeat },
          ]}
        />

        {tab !== 'recurring' && (
          <div className="flex items-center gap-3">
            <input
              aria-label={t('Filter by host')}
              value={hostFilter}
              onChange={(e) => setFilter('host', e.target.value)}
              placeholder={t('Filter host…')}
              className="h-8 rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 font-mono text-xs"
            />
            {tab === 'downtimes' && (
              <label className="inline-flex items-center gap-1.5 text-xs text-slate-600 dark:text-slate-400">
                <input
                  type="checkbox"
                  checked={effectiveStatus === 'active'}
                  onChange={(e) => selectStatus(e.target.checked ? 'active' : 'all')}
                />
                {t('Active only')}
              </label>
            )}
          </div>
        )}
      </div>

      <div {...tabPanelProps('downtimes', tab)} className="space-y-4">
        {tab === 'downtimes' && (
          <QueryStateGuard
            isLoading={downtimesQuery.isLoading}
            isError={downtimesQuery.isError}
            error={downtimesQuery.error}
            hasData={downtimesQuery.data !== undefined}
            loadingLabel={t('Loading downtimes…')}
            title={t('Unable to load downtimes')}
            onRetry={() => void downtimesQuery.refetch()}
          >
            <div className="space-y-4">
              {/* Summary status count pills */}
              <div
                role="group"
                aria-label={t('Downtime status filter')}
                className="flex flex-wrap items-center gap-1.5"
              >
                {DOWNTIME_STATUS_FILTERS.map((key) => {
                  const active = effectiveStatus === key;
                  const count = statusCounts[key];
                  return (
                    <button
                      key={key}
                      type="button"
                      aria-pressed={active}
                      onClick={() => selectStatus(key)}
                      className={`inline-flex h-8 items-center gap-1.5 rounded-lg border px-2.5 text-xs font-medium transition-colors ${
                        active
                          ? 'border-sky-500/60 bg-sky-500/15 text-sky-800 dark:text-sky-200'
                          : 'border-slate-300 bg-white text-slate-700 hover:bg-slate-100 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-300 dark:hover:bg-slate-800'
                      }`}
                    >
                      <span>{t(STATUS_PILL_LABELS[key])}</span>
                      <span className="rounded-full bg-slate-200/80 px-1.5 py-0.5 font-mono text-[10px] tabular-nums text-slate-700 dark:bg-slate-800 dark:text-slate-300">
                        {count}
                      </span>
                    </button>
                  );
                })}
              </div>

              <DowntimeTimelineBar
                downtimes={visibleDowntimes}
                nowMs={nowMs}
                windowId={timelineWindow}
                onChangeWindow={setTimelineWindow}
                onSelectDowntime={(dt) => {
                  if (dt.host_name) inspect(inspectObject(dt.host_name, dt.service_desc));
                }}
              />

              {canOperate && dtSelection.selectedCount > 0 && (
                <div
                  role="region"
                  aria-label={t('Bulk downtime actions')}
                  className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-sky-500/40 bg-sky-500/10 px-3 py-2 text-xs"
                >
                  <span className="font-medium text-sky-900 dark:text-sky-200">
                    {t('{count} downtime(s) selected', { count: dtSelection.selectedCount })}
                  </span>
                  <div className="flex items-center gap-2">
                    <button
                      type="button"
                      disabled={isAnyBusy}
                      onClick={() => setBulkConfirm('downtimes')}
                      className="inline-flex items-center gap-1 rounded-lg border border-rose-500/40 bg-rose-500/15 px-2.5 py-1 font-medium text-rose-800 hover:bg-rose-500/25 disabled:opacity-50 dark:text-rose-200"
                    >
                      <XCircle className="h-3.5 w-3.5" aria-hidden="true" />
                      {t('Bulk Cancel')}
                    </button>
                    <button
                      type="button"
                      disabled={isAnyBusy}
                      onClick={dtSelection.clear}
                      className="rounded-lg border border-slate-300 px-2.5 py-1 text-slate-700 hover:bg-slate-100 dark:border-slate-700 dark:text-slate-300 dark:hover:bg-slate-800"
                    >
                      {t('Clear')}
                    </button>
                  </div>
                </div>
              )}

              <div tabIndex={0} className="overflow-x-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70">
                <DataTable
                  items={visibleDowntimes}
                  rowKey={(dt) => dt.id}
                  empty={t('No downtimes found.')}
                  className="min-w-[760px] text-xs"
                  rowClassName="font-mono"
                  columns={[
                    canOperate && {
                      label: t('Select'),
                      header: (
                        <input
                          type="checkbox"
                          aria-label={t('Select all cancellable downtimes')}
                          checked={
                            cancellableDowntimes.length > 0 && dtSelection.allVisibleSelected
                          }
                          disabled={cancellableDowntimes.length === 0}
                          onChange={dtSelection.toggleAll}
                        />
                      ),
                      width: 'w-[40px]',
                      card: 'select',
                      padding: 'px-3 py-2.5',
                      cell: (dt) =>
                        isDowntimeCancellable(dt, nowMs) ? (
                          <input
                            type="checkbox"
                            aria-label={t('Select downtime for {target}', {
                              target: objectLabel(dt.host_name, dt.service_desc),
                            })}
                            checked={dtSelection.isSelected(dt.id)}
                            onChange={() => dtSelection.toggleOne(dt)}
                          />
                        ) : null,
                    },
                    {
                      label: t('Target'),
                      card: 'title',
                      cell: (dt) =>
                        dt.host_name ? (
                          <InspectLink
                            target={inspectObject(dt.host_name, dt.service_desc)}
                            className="font-semibold text-sky-700 hover:underline dark:text-sky-400"
                          >
                            {objectLabel(dt.host_name, dt.service_desc)}
                          </InspectLink>
                        ) : (
                          objectLabel(dt.host_name, dt.service_desc)
                        ),
                    },
                    {
                      label: t('Status'),
                      cell: (dt) => (
                        <DowntimeStatusBadge
                          cancelled={dt.cancelled}
                          active={dt.active}
                          endTime={dt.end_time}
                          nowMs={nowMs}
                        />
                      ),
                    },
                    { label: t('Author'), cell: (dt) => dt.author },
                    {
                      label: t('Window'),
                      className: 'text-slate-600 dark:text-slate-400 tabular-nums',
                      cell: (dt) => (
                        <>
                          {formatNagiosDate(dt.start_time, dateFormat)} →{' '}
                          <Timestamp value={dt.end_time} />
                        </>
                      ),
                    },
                    {
                      label: t('Comment'),
                      className: 'text-slate-600 dark:text-slate-400',
                      cell: (dt) => dt.comment || '—',
                    },
                    canOperate && {
                      label: t('Action'),
                      card: 'actions',
                      cell: (dt) =>
                        isDowntimeCancellable(dt, nowMs) && (
                          <button
                            type="button"
                            disabled={isAnyBusy}
                            onClick={() =>
                              void runAction(`dt-${dt.id}`, phrase('Cancel downtime'), () =>
                                api.cancelDowntime(dt.id, dt.host_name),
                              )
                            }
                            className="inline-flex items-center gap-1 rounded border border-rose-500/40 bg-rose-500/10 px-2 py-0.5 text-[10px] font-sans font-medium text-rose-800 dark:text-rose-300 disabled:opacity-50"
                          >
                            <XCircle className="h-3 w-3" />{' '}{t('Cancel')}
                          </button>
                        ),
                    },
                  ]}
                />
              </div>
            </div>
          </QueryStateGuard>
        )}

        {tab === 'comments' && (
          <QueryStateGuard
            isLoading={commentsQuery.isLoading}
            isError={commentsQuery.isError}
            error={commentsQuery.error}
            hasData={commentsQuery.data !== undefined}
            loadingLabel={t('Loading comments…')}
            title={t('Unable to load comments')}
            onRetry={() => void commentsQuery.refetch()}
          >
            <div className="space-y-3">
              {canOperate && commentSelection.selectedCount > 0 && (
                <div
                  role="region"
                  aria-label={t('Bulk comment actions')}
                  className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-sky-500/40 bg-sky-500/10 px-3 py-2 text-xs"
                >
                  <span className="font-medium text-sky-900 dark:text-sky-200">
                    {t('{count} comment(s) selected', { count: commentSelection.selectedCount })}
                  </span>
                  <div className="flex items-center gap-2">
                    <button
                      type="button"
                      disabled={isAnyBusy}
                      onClick={() => setBulkConfirm('comments')}
                      className="inline-flex items-center gap-1 rounded-lg border border-rose-500/40 bg-rose-500/15 px-2.5 py-1 font-medium text-rose-800 hover:bg-rose-500/25 disabled:opacity-50 dark:text-rose-200"
                    >
                      <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                      {t('Bulk Remove')}
                    </button>
                    <button
                      type="button"
                      disabled={isAnyBusy}
                      onClick={commentSelection.clear}
                      className="rounded-lg border border-slate-300 px-2.5 py-1 text-slate-700 hover:bg-slate-100 dark:border-slate-700 dark:text-slate-300 dark:hover:bg-slate-800"
                    >
                      {t('Clear')}
                    </button>
                  </div>
                </div>
              )}

              <div tabIndex={0} className="overflow-x-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70">
                <DataTable
                  items={comments}
                  rowKey={(c) => c.id}
                  empty={t('No comments found.')}
                  className="min-w-[760px] text-xs"
                  rowClassName="font-mono"
                  columns={[
                    canOperate && {
                      label: t('Select'),
                      header: (
                        <input
                          type="checkbox"
                          aria-label={t('Select all visible comments')}
                          checked={comments.length > 0 && commentSelection.allVisibleSelected}
                          disabled={comments.length === 0}
                          onChange={commentSelection.toggleAll}
                        />
                      ),
                      width: 'w-[40px]',
                      card: 'select',
                      padding: 'px-3 py-2.5',
                      cell: (c) => (
                        <input
                          type="checkbox"
                          aria-label={t('Select comment on {target}', {
                            target: objectLabel(c.host_name ?? '', c.service_desc),
                          })}
                          checked={commentSelection.isSelected(c.id)}
                          onChange={() => commentSelection.toggleOne(c)}
                        />
                      ),
                    },
                    {
                      label: t('Target'),
                      card: 'title',
                      cell: (c) =>
                        c.host_name ? (
                          <InspectLink
                            target={inspectObject(c.host_name, c.service_desc)}
                            className="font-semibold text-sky-700 hover:underline dark:text-sky-400"
                          >
                            {objectLabel(c.host_name, c.service_desc)}
                          </InspectLink>
                        ) : (
                          objectLabel(c.host_name ?? '', c.service_desc)
                        ),
                    },
                    { label: t('Author'), cell: (c) => c.author },
                    {
                      label: t('Created'),
                      className: 'text-slate-600 dark:text-slate-400 tabular-nums',
                      cell: (c) => <Timestamp value={c.created_at} />,
                    },
                    {
                      label: t('Content'),
                      className: 'text-slate-600 dark:text-slate-400',
                      cell: (c) => (
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span>{c.content}</span>
                          {c.persistent && (
                            <span className="rounded bg-slate-500/15 px-1.5 py-0.5 font-sans text-[10px] font-semibold text-slate-700 dark:text-slate-300">
                              {t('Persistent')}
                            </span>
                          )}
                        </div>
                      ),
                    },
                    canOperate && {
                      label: t('Action'),
                      card: 'actions',
                      cell: (c) => (
                        <button
                          type="button"
                          disabled={isAnyBusy}
                          onClick={() =>
                            void runAction(`cmt-${c.id}`, phrase('Delete comment'), () =>
                              api.deleteComment(c.id, c.host_name ?? ''),
                            )
                          }
                          className="inline-flex items-center gap-1 rounded border border-rose-500/40 bg-rose-500/10 px-2 py-0.5 text-[10px] font-sans font-medium text-rose-800 dark:text-rose-300 disabled:opacity-50"
                        >
                          <Trash2 className="h-3 w-3" />{' '}{t('Delete')}
                        </button>
                      ),
                    },
                  ]}
                />
              </div>
            </div>
          </QueryStateGuard>
        )}

        {tab === 'acknowledgements' && (
          <QueryStateGuard
            isLoading={acksQuery.isLoading}
            isError={acksQuery.isError}
            error={acksQuery.error}
            hasData={acksQuery.data !== undefined}
            loadingLabel={t('Loading acknowledgements…')}
            title={t('Unable to load acknowledgements')}
            onRetry={() => void acksQuery.refetch()}
          >
            <div className="space-y-3">
              {canOperate && ackSelection.selectedCount > 0 && (
                <div
                  role="region"
                  aria-label={t('Bulk acknowledgement actions')}
                  className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-sky-500/40 bg-sky-500/10 px-3 py-2 text-xs"
                >
                  <span className="font-medium text-sky-900 dark:text-sky-200">
                    {t('{count} acknowledgement(s) selected', {
                      count: ackSelection.selectedCount,
                    })}
                  </span>
                  <div className="flex items-center gap-2">
                    <button
                      type="button"
                      disabled={isAnyBusy}
                      onClick={() => setBulkConfirm('acknowledgements')}
                      className="inline-flex items-center gap-1 rounded-lg border border-rose-500/40 bg-rose-500/15 px-2.5 py-1 font-medium text-rose-800 hover:bg-rose-500/25 disabled:opacity-50 dark:text-rose-200"
                    >
                      <XCircle className="h-3.5 w-3.5" aria-hidden="true" />
                      {t('Bulk Remove')}
                    </button>
                    <button
                      type="button"
                      disabled={isAnyBusy}
                      onClick={ackSelection.clear}
                      className="rounded-lg border border-slate-300 px-2.5 py-1 text-slate-700 hover:bg-slate-100 dark:border-slate-700 dark:text-slate-300 dark:hover:bg-slate-800"
                    >
                      {t('Clear')}
                    </button>
                  </div>
                </div>
              )}

              <div tabIndex={0} className="overflow-x-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70">
                <DataTable
                  items={acks}
                  rowKey={(ack) => ack.id}
                  empty={t('No active acknowledgements.')}
                  className="min-w-[760px] text-xs"
                  rowClassName="font-mono"
                  columns={[
                    canOperate && {
                      label: t('Select'),
                      header: (
                        <input
                          type="checkbox"
                          aria-label={t('Select all visible acknowledgements')}
                          checked={acks.length > 0 && ackSelection.allVisibleSelected}
                          disabled={acks.length === 0}
                          onChange={ackSelection.toggleAll}
                        />
                      ),
                      width: 'w-[40px]',
                      card: 'select',
                      padding: 'px-3 py-2.5',
                      cell: (ack) => (
                        <input
                          type="checkbox"
                          aria-label={t('Select acknowledgement for {target}', {
                            target: objectLabel(ack.host_name ?? '', ack.service_desc),
                          })}
                          checked={ackSelection.isSelected(ack.id)}
                          onChange={() => ackSelection.toggleOne(ack)}
                        />
                      ),
                    },
                    {
                      label: t('Target'),
                      card: 'title',
                      cell: (ack) =>
                        ack.host_name ? (
                          <InspectLink
                            target={inspectObject(ack.host_name, ack.service_desc)}
                            className="font-semibold text-sky-700 hover:underline dark:text-sky-400"
                          >
                            {objectLabel(ack.host_name, ack.service_desc)}
                          </InspectLink>
                        ) : (
                          objectLabel(ack.host_name ?? '', ack.service_desc)
                        ),
                    },
                    { label: t('Author'), cell: (ack) => ack.author },
                    {
                      label: t('Created'),
                      className: 'text-slate-600 dark:text-slate-400 tabular-nums',
                      cell: (ack) => <Timestamp value={ack.created_at} />,
                    },
                    {
                      label: t('Flags'),
                      cell: (ack) => {
                        const expiry = classifyAckExpiry(ack.expires_at, nowMs);
                        return (
                          <div className="flex flex-wrap items-center gap-1 font-sans">
                            {ack.sticky && (
                              <span className="rounded border border-sky-500/30 bg-sky-500/15 px-1.5 py-0.5 text-[10px] font-semibold text-sky-800 dark:text-sky-300">
                                {t('Sticky')}
                              </span>
                            )}
                            {ack.persistent && (
                              <span className="rounded border border-indigo-500/30 bg-indigo-500/15 px-1.5 py-0.5 text-[10px] font-semibold text-indigo-800 dark:text-indigo-300">
                                {t('Persistent')}
                              </span>
                            )}
                            {expiry?.kind === 'active' && (
                              <span
                                title={
                                  ack.expires_at
                                    ? formatNagiosDate(ack.expires_at, dateFormat)
                                    : undefined
                                }
                                className="rounded border border-amber-500/40 bg-amber-500/15 px-1.5 py-0.5 text-[10px] font-semibold text-amber-800 tabular-nums dark:text-amber-300"
                              >
                                {t('Expires in {duration}', {
                                  duration: formatDurationMs(expiry.remainingMs),
                                })}
                              </span>
                            )}
                            {expiry?.kind === 'expired' && (
                              <span className="rounded border border-slate-400/40 bg-slate-500/15 px-1.5 py-0.5 text-[10px] font-semibold text-slate-600 dark:text-slate-400">
                                {t('Expired')}
                              </span>
                            )}
                            {!ack.sticky && !ack.persistent && expiry === null && (
                              <span className="text-slate-400">—</span>
                            )}
                          </div>
                        );
                      },
                    },
                    {
                      label: t('Comment'),
                      className: 'text-slate-600 dark:text-slate-400',
                      cell: (ack) => ack.comment || '—',
                    },
                    canOperate && {
                      label: t('Action'),
                      card: 'actions',
                      cell: (ack) => (
                        <button
                          type="button"
                          disabled={isAnyBusy}
                          onClick={() =>
                            void runAction(`ack-${ack.id}`, phrase('Remove acknowledgement'), () =>
                              api.removeAck(
                                ack.object_type ?? (ack.service_desc ? 'service' : 'host'),
                                ack.host_name ?? '',
                                ack.service_desc,
                              ),
                            )
                          }
                          className="inline-flex items-center gap-1 rounded border border-rose-500/40 bg-rose-500/10 px-2 py-0.5 text-[10px] font-sans font-medium text-rose-800 dark:text-rose-300 disabled:opacity-50"
                        >
                          <XCircle className="h-3 w-3" />{' '}{t('Remove')}
                        </button>
                      ),
                    },
                  ]}
                />
              </div>
            </div>
          </QueryStateGuard>
        )}
        {tab === 'recurring' && (
          <RecurringSchedulesTab
            canOperate={canOperate}
            onNotice={setNotice}
            onMutated={refresh}
          />
        )}
      </div>

      <CreateAnnotationModal
        kind={modalKind}
        initialHost={hostFilter.trim()}
        onClose={() => setModalKind(null)}
        onSuccess={(result) => {
          if (result.kind === 'comment') {
            setNotice({ kind: 'success', message: phrase('Comment added successfully.') });
          } else if (result.groupResult) {
            setNotice(formatGroupDowntimeToast(result.groupResult));
          } else {
            setNotice({ kind: 'success', message: phrase('Downtime scheduled successfully.') });
          }
          refresh();
        }}
      />

      <ModalDialog
        open={bulkConfirm !== null}
        busy={bulkBusy}
        onClose={() => setBulkConfirm(null)}
        title={
          bulkConfirm === 'downtimes'
            ? t('Confirm Bulk Cancel Downtimes')
            : bulkConfirm === 'comments'
              ? t('Confirm Bulk Remove Comments')
              : t('Confirm Bulk Remove Acknowledgements')
        }
        titleClassName="text-rose-700 dark:text-rose-300"
      >
        <div className="space-y-4">
          <p className="text-sm text-slate-700 dark:text-slate-300">
            {bulkConfirm === 'downtimes'
              ? t(
                  'Cancel {count} selected downtime(s)? Active maintenance windows will stop suppressing alerts immediately.',
                  { count: dtSelection.selectedCount },
                )
              : bulkConfirm === 'comments'
                ? t(
                    'Permanently delete {count} selected comment(s)? This action cannot be undone.',
                    { count: commentSelection.selectedCount },
                  )
                : t(
                    'Remove {count} selected acknowledgement(s)? Notifications may resume for unrecovered problems.',
                    { count: ackSelection.selectedCount },
                  )}
          </p>
          <div className="flex justify-end gap-2 pt-2">
            <button
              type="button"
              disabled={bulkBusy}
              onClick={() => setBulkConfirm(null)}
              className="rounded-lg border border-slate-300 px-3 py-1.5 text-xs font-medium text-slate-700 hover:bg-slate-100 disabled:opacity-50 dark:border-slate-700 dark:text-slate-300 dark:hover:bg-slate-800"
            >
              {t('Cancel')}
            </button>
            <button
              type="button"
              disabled={
                bulkBusy ||
                (bulkConfirm === 'downtimes'
                  ? dtSelection.selectedCount === 0
                  : bulkConfirm === 'comments'
                    ? commentSelection.selectedCount === 0
                    : ackSelection.selectedCount === 0)
              }
              onClick={() => {
                if (bulkConfirm === 'downtimes') void handleBulkCancelDowntimes();
                else if (bulkConfirm === 'comments') void handleBulkDeleteComments();
                else if (bulkConfirm === 'acknowledgements') void handleBulkRemoveAcks();
              }}
              className="rounded-lg bg-rose-700 px-4 py-1.5 text-xs font-semibold text-white hover:bg-rose-800 disabled:opacity-50"
            >
              {bulkConfirm === 'downtimes'
                ? bulkBusy
                  ? t('Cancelling…')
                  : t('Cancel {count} downtime(s)', { count: dtSelection.selectedCount })
                : bulkConfirm === 'comments'
                  ? bulkBusy
                    ? t('Removing…')
                    : t('Remove {count} comment(s)', { count: commentSelection.selectedCount })
                  : bulkBusy
                    ? t('Removing…')
                    : t('Remove {count} acknowledgement(s)', { count: ackSelection.selectedCount })}
            </button>
          </div>
        </div>
      </ModalDialog>
    </div>
  );
};
