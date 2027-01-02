// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { CheckCircle2, Clock, MessageSquare, RefreshCw, Trash2, XCircle } from 'lucide-react';
import { api, errorText } from '../api/client';
import { queryKeys } from '../api/queryKeys';
import type { AuthUser } from '../api/types';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { DowntimeStatusBadge } from '../components/StateBadge';
import { TabBar } from '../components/TabBar';
import { tabPanelProps } from '../components/tabBarLogic';
import { ToastBanner, type ToastNotice } from '../components/ToastBanner';
import { Timestamp } from '../components/Timestamp';
import { InspectLink } from '../components/inspector/InspectLink';
import { inspectObject } from '../components/inspector/inspectTarget';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useUrlSyncedFilters, type UrlFilterSchema } from '../hooks/useUrlSyncedFilters';
import { formatNagiosDate, useDateFormat } from '../utils/dateFormat';
import { DataTable } from '../components/DataTable';
import { objectLabel } from '../utils/objectLink';
import { type DisplayText, phrase, t } from '../i18n/i18n';

const DOWNTIMES_URL_SCHEMA = {
  tab: {
    kind: 'enum',
    values: ['downtimes', 'comments', 'acknowledgements'],
    defaultValue: 'downtimes',
  },
  host: { kind: 'string' },
  active: { kind: 'boolean' },
} as const satisfies UrlFilterSchema;

export const DowntimesPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const [dateFormat] = useDateFormat();
  const canOperate = user.role === 'admin' || user.role === 'operator';
  const { filters, setFilter } = useUrlSyncedFilters(DOWNTIMES_URL_SCHEMA);
  const { tab, host: hostFilter, active: activeOnly } = filters;
  const debouncedHostFilter = useDebouncedValue(hostFilter.trim(), 250);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [notice, setNotice] = useState<ToastNotice | null>(null);

  const downtimesQuery = useQuery({
    queryKey: [...queryKeys.downtimes, debouncedHostFilter, activeOnly],
    queryFn: () =>
      api.listDowntimes({ host: debouncedHostFilter || undefined, active: activeOnly }),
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

  const refresh = () => {
    void qc.invalidateQueries({ queryKey: queryKeys.downtimes });
    void qc.invalidateQueries({ queryKey: queryKeys.comments });
    void qc.invalidateQueries({ queryKey: queryKeys.acknowledgements });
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

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">{t('Downtimes & Comments')}</h1>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t('Global view of scheduled maintenance windows, operator comments, and active acknowledgements.')}
          </p>
        </div>
        <button
          type="button"
          onClick={refresh}
          className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
        >
          <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Refresh')}
        </button>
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
          ]}
        />

        <div className="flex items-center gap-3">
          <input
            aria-label={t('Filter by host')}
            value={hostFilter}
            onChange={(e) => setFilter('host', e.target.value)}
            placeholder={t('Filter host…')}
            className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-1.5 font-mono text-xs"
          />
          {tab === 'downtimes' && (
            <label className="inline-flex items-center gap-1.5 text-xs text-slate-600 dark:text-slate-400">
              <input
                type="checkbox"
                checked={activeOnly}
                onChange={(e) => setFilter('active', e.target.checked)}
              />
              {t('Active only')}
            </label>
          )}
        </div>
      </div>

      <div {...tabPanelProps('downtimes', tab)}>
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
          <div tabIndex={0} className="overflow-x-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70">
            <DataTable
              items={downtimesQuery.data ?? []}
              rowKey={(dt) => dt.id}
              empty={t('No downtimes found.')}
              className="min-w-[760px] text-xs"
              rowClassName="font-mono"
              columns={[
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
                  cell: (dt) => (
                    !dt.cancelled && (
                      <button
                        type="button"
                        disabled={busyId !== null}
                        onClick={() =>
                          void runAction(`dt-${dt.id}`, phrase('Cancel downtime'), () =>
                            api.cancelDowntime(dt.id, dt.host_name),
                          )
                        }
                        className="inline-flex items-center gap-1 rounded border border-rose-500/40 bg-rose-500/10 px-2 py-0.5 text-[10px] font-sans font-medium text-rose-800 dark:text-rose-300 disabled:opacity-50"
                      >
                        <XCircle className="h-3 w-3" />{' '}{t('Cancel')}
                      </button>
                    )
                  ),
                },
              ]}
            />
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
          <div tabIndex={0} className="overflow-x-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70">
            <DataTable
              items={commentsQuery.data ?? []}
              rowKey={(c) => c.id}
              empty={t('No comments found.')}
              className="min-w-[760px] text-xs"
              rowClassName="font-mono"
              columns={[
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
                  cell: (c) => c.content,
                },
                canOperate && {
                  label: t('Action'),
                  card: 'actions',
                  cell: (c) => (
                    <button
                      type="button"
                      disabled={busyId !== null}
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
          <div tabIndex={0} className="overflow-x-auto rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70">
            <DataTable
              items={acksQuery.data ?? []}
              rowKey={(ack) => ack.id}
              empty={t('No active acknowledgements.')}
              className="min-w-[760px] text-xs"
              rowClassName="font-mono"
              columns={[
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
                      disabled={busyId !== null}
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
        </QueryStateGuard>
      )}
      </div>
    </div>
  );
};
