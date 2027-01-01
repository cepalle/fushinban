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
import { ToastBanner, type ToastNotice } from '../components/ToastBanner';
import { Timestamp } from '../components/Timestamp';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useUrlSyncedFilters, type UrlFilterSchema } from '../hooks/useUrlSyncedFilters';
import { formatNagiosDate, useDateFormat } from '../utils/dateFormat';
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
        <div
          role="tablist"
          aria-label={t('Annotation category')}
          className="flex flex-wrap rounded-lg border border-slate-300 dark:border-slate-700 p-0.5 text-xs"
        >
          {(
            [
              ['downtimes', t('Downtimes'), Clock],
              ['comments', t('Comments'), MessageSquare],
              ['acknowledgements', t('Acknowledgements'), CheckCircle2],
            ] as const
          ).map(([id, label, Icon]) => (
            <button
              key={id}
              type="button"
              role="tab"
              aria-selected={tab === id}
              onClick={() => setFilter('tab', id, { replace: false })}
              className={`inline-flex items-center gap-1.5 rounded-md px-3 py-1.5 font-medium ${
                tab === id ? 'bg-sky-700 text-white' : 'text-slate-600 dark:text-slate-400'
              }`}
            >
              <Icon className="h-3.5 w-3.5" aria-hidden="true" /> {label}
            </button>
          ))}
        </div>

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
            <table className="card-table w-full min-w-[760px] text-left text-xs">
              <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-600 dark:text-slate-400">
                <tr>
                  <th className="px-4 py-2.5">{t('Target')}</th>
                  <th className="px-4 py-2.5">{t('Status')}</th>
                  <th className="px-4 py-2.5">{t('Author')}</th>
                  <th className="px-4 py-2.5">{t('Window')}</th>
                  <th className="px-4 py-2.5">{t('Comment')}</th>
                  {canOperate && <th className="px-4 py-2.5">{t('Action')}</th>}
                </tr>
              </thead>
              <tbody className="font-mono">
                {downtimesQuery.data?.length === 0 ? (
                  <tr>
                    <td colSpan={canOperate ? 6 : 5} className="py-10 text-center font-sans text-slate-600 dark:text-slate-400">
                      {t('No downtimes found.')}
                    </td>
                  </tr>
                ) : (
                  downtimesQuery.data?.map((dt) => (
                    <tr key={dt.id} className="border-b border-slate-200 dark:border-slate-800/70">
                      <td data-card="title" className="px-4 py-2.5 font-semibold text-sky-700 dark:text-sky-400">
                        {dt.host_name}
                        {dt.service_desc ? ` / ${dt.service_desc}` : ''}
                      </td>
                      <td data-label={t('Status')} className="px-4 py-2.5">
                        <DowntimeStatusBadge
                          cancelled={dt.cancelled}
                          active={dt.active}
                          endTime={dt.end_time}
                        />
                      </td>
                      <td data-label={t('Author')} className="px-4 py-2.5">{dt.author}</td>
                      <td data-label={t('Window')} className="px-4 py-2.5 text-slate-600 dark:text-slate-400 tabular-nums">
                        {formatNagiosDate(dt.start_time, dateFormat)} →{' '}
                        <Timestamp value={dt.end_time} />
                      </td>
                      <td data-label={t('Comment')} className="px-4 py-2.5 text-slate-600 dark:text-slate-400">
                        {dt.comment || '—'}
                      </td>
                      {canOperate && (
                        <td data-card="actions" className="px-4 py-2.5">
                          {!dt.cancelled && (
                            <button
                              type="button"
                              disabled={busyId !== null}
                              onClick={() =>
                                void runAction(`dt-${dt.id}`, t('Cancel downtime'), () =>
                                  api.cancelDowntime(dt.id, dt.host_name),
                                )
                              }
                              className="inline-flex items-center gap-1 rounded border border-rose-500/40 bg-rose-500/10 px-2 py-0.5 text-[10px] font-sans font-medium text-rose-800 dark:text-rose-300 disabled:opacity-50"
                            >
                              <XCircle className="h-3 w-3" />{' '}{t('Cancel')}
                            </button>
                          )}
                        </td>
                      )}
                    </tr>
                  ))
                )}
              </tbody>
            </table>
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
            <table className="card-table w-full min-w-[760px] text-left text-xs">
              <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-600 dark:text-slate-400">
                <tr>
                  <th className="px-4 py-2.5">{t('Target')}</th>
                  <th className="px-4 py-2.5">{t('Author')}</th>
                  <th className="px-4 py-2.5">{t('Created')}</th>
                  <th className="px-4 py-2.5">{t('Content')}</th>
                  {canOperate && <th className="px-4 py-2.5">{t('Action')}</th>}
                </tr>
              </thead>
              <tbody className="font-mono">
                {commentsQuery.data?.length === 0 ? (
                  <tr>
                    <td colSpan={canOperate ? 5 : 4} className="py-10 text-center font-sans text-slate-600 dark:text-slate-400">
                      {t('No comments found.')}
                    </td>
                  </tr>
                ) : (
                  commentsQuery.data?.map((c) => (
                    <tr key={c.id} className="border-b border-slate-200 dark:border-slate-800/70">
                      <td data-card="title" className="px-4 py-2.5 font-semibold text-sky-700 dark:text-sky-400">
                        {c.host_name}
                        {c.service_desc ? ` / ${c.service_desc}` : ''}
                      </td>
                      <td data-label={t('Author')} className="px-4 py-2.5">{c.author}</td>
                      <td data-label={t('Created')} className="px-4 py-2.5 text-slate-600 dark:text-slate-400 tabular-nums">
                        <Timestamp value={c.created_at} />
                      </td>
                      <td data-label={t('Content')} className="px-4 py-2.5 text-slate-600 dark:text-slate-400">{c.content}</td>
                      {canOperate && (
                        <td data-card="actions" className="px-4 py-2.5">
                          <button
                            type="button"
                            disabled={busyId !== null}
                            onClick={() =>
                              void runAction(`cmt-${c.id}`, t('Delete comment'), () =>
                                api.deleteComment(c.id, c.host_name ?? ''),
                              )
                            }
                            className="inline-flex items-center gap-1 rounded border border-rose-500/40 bg-rose-500/10 px-2 py-0.5 text-[10px] font-sans font-medium text-rose-800 dark:text-rose-300 disabled:opacity-50"
                          >
                            <Trash2 className="h-3 w-3" />{' '}{t('Delete')}
                          </button>
                        </td>
                      )}
                    </tr>
                  ))
                )}
              </tbody>
            </table>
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
            <table className="card-table w-full min-w-[760px] text-left text-xs">
              <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-600 dark:text-slate-400">
                <tr>
                  <th className="px-4 py-2.5">{t('Target')}</th>
                  <th className="px-4 py-2.5">{t('Author')}</th>
                  <th className="px-4 py-2.5">{t('Created')}</th>
                  <th className="px-4 py-2.5">{t('Comment')}</th>
                  {canOperate && <th className="px-4 py-2.5">{t('Action')}</th>}
                </tr>
              </thead>
              <tbody className="font-mono">
                {acksQuery.data?.length === 0 ? (
                  <tr>
                    <td colSpan={canOperate ? 5 : 4} className="py-10 text-center font-sans text-slate-600 dark:text-slate-400">
                      {t('No active acknowledgements.')}
                    </td>
                  </tr>
                ) : (
                  acksQuery.data?.map((ack) => (
                    <tr key={ack.id} className="border-b border-slate-200 dark:border-slate-800/70">
                      <td data-card="title" className="px-4 py-2.5 font-semibold text-sky-700 dark:text-sky-400">
                        {ack.host_name}
                        {ack.service_desc ? ` / ${ack.service_desc}` : ''}
                      </td>
                      <td data-label={t('Author')} className="px-4 py-2.5">{ack.author}</td>
                      <td data-label={t('Created')} className="px-4 py-2.5 text-slate-600 dark:text-slate-400 tabular-nums">
                        <Timestamp value={ack.created_at} />
                      </td>
                      <td data-label={t('Comment')} className="px-4 py-2.5 text-slate-600 dark:text-slate-400">
                        {ack.comment || '—'}
                      </td>
                      {canOperate && (
                        <td data-card="actions" className="px-4 py-2.5">
                          <button
                            type="button"
                            disabled={busyId !== null}
                            onClick={() =>
                              void runAction(`ack-${ack.id}`, t('Remove acknowledgement'), () =>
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
                        </td>
                      )}
                    </tr>
                  ))
                )}
              </tbody>
            </table>
          </div>
        </QueryStateGuard>
      )}
    </div>
  );
};
