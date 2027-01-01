// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Clock, UserX, XCircle } from 'lucide-react';
import { ApiError, api } from '../../api/client';
import { useFallbackRefetchInterval } from '../../api/sse';
import type { AuthUser } from '../../api/types';

type DurationPreset = '0.5' | '2' | '8' | '24' | 'custom';

function toLocalDateTimeInput(date: Date): string {
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(
    date.getMinutes(),
  )}`;
}

export const ContactDowntimesSection: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const canOperate = user.role === 'admin' || user.role === 'operator';
  const refetchInterval = useFallbackRefetchInterval(15_000);

  const {
    data: contactDowntimes = [],
    isLoading: loadingDowntimes,
    isError: isDowntimesError,
    error: downtimesError,
    refetch: refetchDowntimes,
  } = useQuery({
    queryKey: ['contact-downtimes'],
    queryFn: api.listContactDowntimes,
    refetchInterval,
  });

  const { data: contactSuggestions = [] } = useQuery({
    queryKey: ['config-contacts'],
    queryFn: async () => {
      try {
        return await api.getConfigContacts();
      } catch (err) {
        if (err instanceof ApiError && (err.status === 404 || err.status === 405)) {
          return [];
        }
        throw err;
      }
    },
  });

  const [contactName, setContactName] = useState('');
  const [durationPreset, setDurationPreset] = useState<DurationPreset>('2');
  const [customStart, setCustomStart] = useState(() => toLocalDateTimeInput(new Date()));
  const [customEnd, setCustomEnd] = useState(() =>
    toLocalDateTimeInput(new Date(Date.now() + 2 * 3600 * 1000)),
  );
  const [dtComment, setDtComment] = useState('');
  const [dtBusy, setDtBusy] = useState(false);
  const [cancellingId, setCancellingId] = useState<string | null>(null);
  const [dtSuccess, setDtSuccess] = useState('');
  const [dtError, setDtError] = useState('');

  const handleScheduleContactDowntime = async (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    if (!canOperate) return;
    setDtError('');
    setDtSuccess('');

    const targetContact = contactName.trim();
    if (!targetContact) {
      setDtError('Contact name is required.');
      return;
    }

    let start: Date;
    let end: Date;
    if (durationPreset === 'custom') {
      start = new Date(customStart);
      end = new Date(customEnd);
      if (Number.isNaN(start.getTime()) || Number.isNaN(end.getTime()) || end <= start) {
        setDtError('End time must be after start time.');
        return;
      }
    } else {
      start = new Date();
      end = new Date(start.getTime() + Number(durationPreset) * 3600 * 1000);
    }

    setDtBusy(true);
    try {
      await api.scheduleContactDowntime({
        contact_name: targetContact,
        comment: dtComment.trim() || 'Scheduled contact downtime',
        start_time: start.toISOString(),
        end_time: end.toISOString(),
      });
      setDtSuccess(`Scheduled downtime for contact ${targetContact}.`);
      setDtComment('');
      await qc.invalidateQueries({ queryKey: ['contact-downtimes'] });
    } catch (err) {
      setDtError(err instanceof Error ? err.message : 'Failed to schedule contact downtime');
    } finally {
      setDtBusy(false);
    }
  };

  const handleCancelContactDowntime = async (id: string) => {
    setCancellingId(id);
    setDtError('');
    setDtSuccess('');
    try {
      await api.cancelContactDowntime(id);
      setDtSuccess(`Cancelled contact downtime ${id}.`);
      await qc.invalidateQueries({ queryKey: ['contact-downtimes'] });
    } catch (err) {
      setDtError(err instanceof Error ? err.message : 'Failed to cancel contact downtime');
    } finally {
      setCancellingId(null);
    }
  };

  const activeDowntimes = contactDowntimes.filter((d) => !d.cancelled);

  return (
    <section className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-5">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <UserX className="h-4 w-4 text-amber-500" aria-hidden="true" />
          <h2 className="text-base font-semibold">
            Contact Downtimes ({activeDowntimes.length} active/scheduled)
          </h2>
        </div>
        {!canOperate && (
          <span className="rounded-md border border-amber-500/30 bg-amber-500/10 px-2.5 py-0.5 text-[11px] font-medium text-amber-600 dark:text-amber-300">
            Read-only ({user.role}): Operator or Admin role required to manage contact downtimes
          </span>
        )}
      </div>

      <form
        onSubmit={(e) => {
          void handleScheduleContactDowntime(e);
        }}
        className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-950/60 p-4 space-y-4"
      >
        <div className="grid gap-4 md:grid-cols-3">
          <div>
            <label
              htmlFor="contact-dt-name"
              className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
            >
              Contact Name
            </label>
            <input
              id="contact-dt-name"
              list="fushinban-contacts-datalist"
              value={contactName}
              onChange={(e) => setContactName(e.target.value)}
              placeholder="oncall-sre"
              disabled={!canOperate}
              required
              className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-2 font-mono text-sm focus:border-sky-500 focus:outline-none disabled:opacity-60"
            />
            <datalist id="fushinban-contacts-datalist">
              {contactSuggestions.map((c) => (
                <option key={c} value={c} />
              ))}
            </datalist>
          </div>

          <div>
            <span className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
              Duration
            </span>
            <div className="flex flex-wrap gap-1.5" role="group" aria-label="Contact downtime duration">
              {(
                [
                  { id: '0.5', label: '30m' },
                  { id: '2', label: '2h' },
                  { id: '8', label: '8h' },
                  { id: '24', label: '24h' },
                  { id: 'custom', label: 'Custom' },
                ] as const
              ).map((p) => (
                <button
                  key={p.id}
                  type="button"
                  aria-pressed={durationPreset === p.id}
                  disabled={!canOperate}
                  onClick={() => setDurationPreset(p.id)}
                  className={`rounded-lg border px-2.5 py-2 text-xs font-medium transition-colors disabled:opacity-50 ${
                    durationPreset === p.id
                      ? 'border-sky-500 bg-sky-500/15 text-sky-700 dark:text-sky-300'
                      : 'border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 text-slate-600 dark:text-slate-300'
                  }`}
                >
                  {p.label}
                </button>
              ))}
            </div>
          </div>

          <div>
            <label
              htmlFor="contact-dt-comment"
              className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
            >
              Comment
            </label>
            <input
              id="contact-dt-comment"
              value={dtComment}
              onChange={(e) => setDtComment(e.target.value)}
              placeholder="On-call handoff / PTO window"
              disabled={!canOperate}
              className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-2 text-sm focus:border-sky-500 focus:outline-none disabled:opacity-60"
            />
          </div>
        </div>

        {durationPreset === 'custom' && (
          <div className="grid gap-4 md:grid-cols-2">
            <div>
              <label
                htmlFor="contact-dt-start"
                className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
              >
                Start Time
              </label>
              <input
                id="contact-dt-start"
                type="datetime-local"
                value={customStart}
                onChange={(e) => setCustomStart(e.target.value)}
                disabled={!canOperate}
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-2 font-mono text-xs focus:border-sky-500 focus:outline-none"
              />
            </div>
            <div>
              <label
                htmlFor="contact-dt-end"
                className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
              >
                End Time
              </label>
              <input
                id="contact-dt-end"
                type="datetime-local"
                value={customEnd}
                onChange={(e) => setCustomEnd(e.target.value)}
                disabled={!canOperate}
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-2 font-mono text-xs focus:border-sky-500 focus:outline-none"
              />
            </div>
          </div>
        )}

        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="text-xs text-slate-500">
            Silences Reactionner alert deliveries for the selected contact while preserving checks
            and state history.
          </div>
          <button
            type="submit"
            disabled={!canOperate || dtBusy}
            className="inline-flex items-center gap-1.5 rounded-lg bg-amber-600 px-4 py-2 text-xs font-semibold text-white hover:bg-amber-500 disabled:cursor-not-allowed disabled:opacity-50"
          >
            <Clock className="h-3.5 w-3.5" aria-hidden="true" />
            {dtBusy ? 'Scheduling…' : 'Schedule Contact Downtime'}
          </button>
        </div>
      </form>

      {dtSuccess && (
        <div
          role="status"
          className="rounded-lg border border-emerald-500/35 bg-emerald-500/10 px-3 py-2 text-xs text-emerald-700 dark:text-emerald-300"
        >
          {dtSuccess}
        </div>
      )}
      {dtError && (
        <div
          role="alert"
          className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-700 dark:text-rose-300"
        >
          {dtError}
        </div>
      )}
      {isDowntimesError && (
        <div
          role="alert"
          className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-700 dark:text-rose-300"
        >
          <span>
            {downtimesError instanceof Error
              ? downtimesError.message
              : 'Failed to load contact downtimes.'}
          </span>
          <button
            type="button"
            onClick={() => void refetchDowntimes()}
            className="rounded-md border border-rose-500/40 px-2 py-0.5 font-medium hover:bg-rose-500/20"
          >
            Retry
          </button>
        </div>
      )}

      <div className="overflow-x-auto rounded-xl border border-slate-200 dark:border-slate-800">
        <table className="w-full text-left text-xs">
          <thead className="border-b border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/40 text-[11px] uppercase tracking-wider text-slate-500">
            <tr>
              <th className="px-4 py-2.5">Contact</th>
              <th className="px-4 py-2.5">Status</th>
              <th className="px-4 py-2.5">Window</th>
              <th className="px-4 py-2.5">Author</th>
              <th className="px-4 py-2.5">Comment</th>
              <th className="px-4 py-2.5 text-right">Actions</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70">
            {loadingDowntimes ? (
              <tr>
                <td colSpan={6} className="px-4 py-6 text-center text-slate-400">
                  Loading contact downtimes…
                </td>
              </tr>
            ) : isDowntimesError && contactDowntimes.length === 0 ? (
              <tr>
                <td colSpan={6} className="px-4 py-6 text-center text-rose-600 dark:text-rose-300">
                  Unable to load contact downtimes.
                </td>
              </tr>
            ) : contactDowntimes.length === 0 ? (
              <tr>
                <td colSpan={6} className="px-4 py-6 text-center text-slate-500">
                  No contact downtimes scheduled.
                </td>
              </tr>
            ) : (
              contactDowntimes.map((dt) => {
                const statusLabel = dt.cancelled
                  ? 'CANCELLED'
                  : dt.active
                    ? 'ACTIVE'
                    : new Date(dt.end_time).getTime() > Date.now()
                      ? 'SCHEDULED'
                      : 'ENDED';
                const statusCls = dt.cancelled
                  ? 'bg-slate-500/15 text-slate-500'
                  : dt.active
                    ? 'bg-amber-500/20 text-amber-700 dark:text-amber-300'
                    : statusLabel === 'SCHEDULED'
                      ? 'bg-sky-500/20 text-sky-700 dark:text-sky-300'
                      : 'bg-slate-500/15 text-slate-500';
                return (
                  <tr key={dt.id} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                    <td className="px-4 py-2.5 font-mono font-semibold text-sky-600 dark:text-sky-400">
                      {dt.contact_name}
                    </td>
                    <td className="px-4 py-2.5">
                      <span
                        className={`rounded px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase ${statusCls}`}
                      >
                        {statusLabel}
                      </span>
                    </td>
                    <td className="px-4 py-2.5 font-mono text-[11px] tabular-nums text-slate-600 dark:text-slate-300">
                      {new Date(dt.start_time).toLocaleString()} →{' '}
                      {new Date(dt.end_time).toLocaleString()}
                    </td>
                    <td className="px-4 py-2.5 font-mono text-slate-500">{dt.author}</td>
                    <td className="px-4 py-2.5 text-slate-700 dark:text-slate-300">
                      {dt.comment || '—'}
                    </td>
                    <td className="px-4 py-2.5 text-right">
                      {canOperate && !dt.cancelled && (
                        <button
                          type="button"
                          disabled={cancellingId === dt.id}
                          onClick={() => void handleCancelContactDowntime(dt.id)}
                          className="inline-flex items-center gap-1 rounded-md border border-rose-500/40 bg-rose-500/10 px-2.5 py-1 text-[11px] font-medium text-rose-600 dark:text-rose-300 hover:bg-rose-500/20 disabled:opacity-50"
                        >
                          <XCircle className="h-3 w-3" aria-hidden="true" />
                          {cancellingId === dt.id ? 'Cancelling…' : 'Cancel'}
                        </button>
                      )}
                    </td>
                  </tr>
                );
              })
            )}
          </tbody>
        </table>
      </div>
    </section>
  );
};
