// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import {
  CheckCircle2,
  Clock,
  MessageSquare,
  Plus,
  Trash2,
  XCircle,
} from 'lucide-react';
import { api, getErrorMessage } from '../api/client';
import type { Acknowledgement, Comment, Downtime, ObjectType } from '../api/types';
import { useNow } from '../hooks/useNow';
import { formatDurationMs } from '../utils/chartGeometry';
import { formatNagiosDate, useDateFormat } from '../utils/dateFormat';
import { classifyAckExpiry } from '../utils/downtimeTimeline';
import { DowntimeStatusBadge } from './StateBadge';
import { Timestamp } from './Timestamp';
import { t } from '../i18n/i18n';

interface ObjectAnnotationsProps {
  objectType: ObjectType;
  hostName: string;
  serviceDesc?: string;
  canOperate: boolean;
  acknowledged: boolean;
  acknowledgements: Acknowledgement[];
  downtimes: Downtime[];
  comments: Comment[];
  onRefresh: () => void;
  onScheduleDowntime?: () => void;
  onAddComment?: () => void;
}

export const ObjectAnnotationsSection: React.FC<ObjectAnnotationsProps> = ({
  objectType,
  hostName,
  serviceDesc,
  canOperate,
  acknowledged,
  acknowledgements,
  downtimes,
  comments,
  onRefresh,
  onScheduleDowntime,
  onAddComment,
}) => {
  const [dateFormat] = useDateFormat();
  const nowMs = useNow();
  const [busyKey, setBusyKey] = useState<string | null>(null);
  const [error, setError] = useState('');

  const visibleDowntimes = downtimes.filter((d) => !d.cancelled);

  const runAction = async (key: string, fn: () => Promise<unknown>) => {
    setBusyKey(key);
    setError('');
    try {
      await fn();
      onRefresh();
    } catch (err) {
      setError(getErrorMessage(err, t('Action failed')));
    } finally {
      setBusyKey(null);
    }
  };

  return (
    <div className="space-y-3">
      {error && (
        <div
          role="alert"
          className="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 text-xs text-rose-800 dark:text-rose-300"
        >
          {error}
        </div>
      )}

      <div className="grid grid-cols-1 gap-6 lg:grid-cols-3">
        {/* Active Acknowledgements */}
        <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
          <div className="flex items-center justify-between gap-2">
            <h2 className="inline-flex items-center gap-2 text-sm font-semibold">
              <CheckCircle2 className="h-4 w-4 text-sky-500" aria-hidden="true" />
              {t('Active Acknowledgements ({count})', { count: acknowledgements.length })}
            </h2>
            {canOperate && (acknowledgements.length > 0 || acknowledged) && (
              <button
                type="button"
                disabled={busyKey !== null}
                title={t('Remove acknowledgement')}
                onClick={() =>
                  void runAction('remove-ack', () =>
                    api.removeAck(objectType, hostName, serviceDesc),
                  )
                }
                className="inline-flex items-center gap-1 rounded-lg border border-rose-500/40 bg-rose-500/10 px-2.5 py-1 text-[11px] font-medium text-rose-800 dark:text-rose-300 transition-colors hover:bg-rose-500/20 disabled:opacity-50"
              >
                <XCircle className="h-3 w-3" aria-hidden="true" />{' '}{t('Remove')}
              </button>
            )}
          </div>

          {acknowledgements.length === 0 ? (
            <div className="text-xs text-slate-600 dark:text-slate-400">
              {acknowledged
                ? t('Acknowledged (no detailed entry recorded).')
                : t('No active acknowledgements.')}
            </div>
          ) : (
            <div className="space-y-2.5">
              {acknowledgements.map((ack) => {
                const expiry = classifyAckExpiry(ack.expires_at, nowMs);
                return (
                  <div
                    key={ack.id}
                    className="rounded-xl border border-sky-500/20 bg-sky-500/5 p-3 text-xs space-y-1.5"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="font-mono font-semibold text-sky-700 dark:text-sky-300">
                        {ack.author}
                      </span>
                      <div className="flex flex-wrap items-center gap-1">
                        {ack.sticky && (
                          <span className="rounded bg-sky-500/20 px-1.5 py-0.5 text-[10px] font-semibold uppercase text-sky-700 dark:text-sky-300">
                            {t('sticky')}
                          </span>
                        )}
                        {ack.persistent && (
                          <span className="rounded bg-indigo-500/20 px-1.5 py-0.5 text-[10px] font-semibold uppercase text-indigo-700 dark:text-indigo-300">
                            {t('persistent')}
                          </span>
                        )}
                        {expiry?.kind === 'active' && (
                          <span
                            data-testid="ack-expiry-badge"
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
                          <span
                            data-testid="ack-expiry-badge"
                            className="rounded border border-slate-400/40 bg-slate-500/15 px-1.5 py-0.5 text-[10px] font-semibold text-slate-600 dark:text-slate-400"
                          >
                            {t('Expired')}
                          </span>
                        )}
                      </div>
                    </div>
                    <p className="text-slate-700 dark:text-slate-300">
                      {ack.comment || t('Acknowledged')}
                    </p>
                    <div className="font-mono text-[10px] text-slate-600 dark:text-slate-400 tabular-nums">
                      <Timestamp value={ack.created_at} />
                    </div>
                  </div>
                );
              })}
            </div>
          )}
        </div>

        {/* Active & Scheduled Downtimes */}
        <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h2 className="inline-flex items-center gap-2 text-sm font-semibold">
              <Clock className="h-4 w-4 text-amber-500" aria-hidden="true" />
              {t('Downtimes ({count})', { count: visibleDowntimes.length })}
            </h2>
            {canOperate && onScheduleDowntime && (
              <button
                type="button"
                onClick={onScheduleDowntime}
                className="inline-flex items-center gap-1 rounded-lg border border-amber-500/40 bg-amber-500/10 px-2.5 py-1 text-[11px] font-medium text-amber-800 transition-colors hover:bg-amber-500/20 dark:text-amber-300"
              >
                <Plus className="h-3 w-3" aria-hidden="true" />
                {t('Schedule Downtime')}
              </button>
            )}
          </div>

          {visibleDowntimes.length === 0 ? (
            <div className="text-xs text-slate-600 dark:text-slate-400">{t('No active or scheduled downtimes.')}</div>
          ) : (
            <div className="space-y-2.5">
              {visibleDowntimes.map((dt) => (
                <div
                  key={dt.id}
                  className="rounded-xl border border-amber-500/25 bg-amber-500/5 p-3 text-xs space-y-1.5"
                >
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-1.5">
                      <DowntimeStatusBadge
                        cancelled={dt.cancelled}
                        active={dt.active}
                        endTime={dt.end_time}
                        nowMs={nowMs}
                      />
                      <span className="font-mono font-semibold text-slate-700 dark:text-slate-200">
                        {dt.author}
                      </span>
                    </div>
                    {canOperate && (
                      <button
                        type="button"
                        disabled={busyKey !== null}
                        onClick={() =>
                          void runAction(`dt-${dt.id}`, () => api.cancelDowntime(dt.id, hostName))
                        }
                        className="inline-flex items-center gap-1 rounded-md border border-rose-500/40 bg-rose-500/10 px-2 py-0.5 text-[10px] font-medium text-rose-800 dark:text-rose-300 transition-colors hover:bg-rose-500/20 disabled:opacity-50"
                      >
                        <XCircle className="h-3 w-3" aria-hidden="true" />{' '}{t('Cancel Downtime')}
                      </button>
                    )}
                  </div>
                  <p className="text-slate-700 dark:text-slate-300">
                    {dt.comment || t('Scheduled maintenance')}
                  </p>
                  <div className="font-mono text-[10px] text-slate-600 dark:text-slate-400 tabular-nums">
                    {formatNagiosDate(dt.start_time, dateFormat)} →{' '}
                    <Timestamp value={dt.end_time} />
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>

        {/* Comments */}
        <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h2 className="inline-flex items-center gap-2 text-sm font-semibold">
              <MessageSquare
                className="h-4 w-4 text-slate-500 dark:text-slate-400"
                aria-hidden="true"
              />
              {t('Comments ({count})', { count: comments.length })}
            </h2>
            {canOperate && onAddComment && (
              <button
                type="button"
                onClick={onAddComment}
                className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-1 text-[11px] font-medium text-slate-700 dark:text-slate-200 transition-colors hover:bg-slate-100 dark:hover:bg-slate-800"
              >
                <Plus className="h-3 w-3" aria-hidden="true" />
                {t('Add Comment')}
              </button>
            )}
          </div>

          {comments.length === 0 ? (
            <div className="text-xs text-slate-600 dark:text-slate-400">{t('No operator comments yet.')}</div>
          ) : (
            <div className="space-y-2.5">
              {comments.map((c) => (
                <div
                  key={c.id}
                  className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/60 p-3 text-xs space-y-1.5"
                >
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-1.5">
                      <span className="font-mono font-semibold text-slate-700 dark:text-slate-200">
                        {c.author}
                      </span>
                      {c.persistent && (
                        <span className="rounded bg-slate-500/20 px-1.5 py-0.5 text-[10px] font-semibold uppercase text-slate-600 dark:text-slate-300">
                          {t('persistent')}
                        </span>
                      )}
                    </div>
                    {canOperate && (
                      <button
                        type="button"
                        disabled={busyKey !== null}
                        onClick={() =>
                          void runAction(`comment-${c.id}`, () =>
                            api.deleteComment(c.id, hostName),
                          )
                        }
                        className="inline-flex items-center gap-1 rounded-md border border-rose-500/40 bg-rose-500/10 px-2 py-0.5 text-[10px] font-medium text-rose-800 dark:text-rose-300 transition-colors hover:bg-rose-500/20 disabled:opacity-50"
                      >
                        <Trash2 className="h-3 w-3" aria-hidden="true" />{' '}{t('Delete Comment')}
                      </button>
                    )}
                  </div>
                  <p className="text-slate-700 dark:text-slate-300">{c.content}</p>
                  <div className="font-mono text-[10px] text-slate-600 dark:text-slate-400 tabular-nums">
                    <Timestamp value={c.created_at} />
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      </div>
    </div>
  );
};
