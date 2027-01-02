// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useRef, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Clock, UserX, XCircle } from 'lucide-react';
import { ApiError, api, getErrorMessage } from '../../api/client';
import { queryKeys } from '../../api/queryKeys';
import { useFallbackRefetchInterval } from '../../api/sse';
import type { AuthUser } from '../../api/types';
import { resolveDowntimePreset, toLocalDateTimeInput } from '../../utils/commandBuilder';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import { DataTable } from '../DataTable';
import { FilterCombobox } from '../FilterCombobox';
import { QueryStateGuard } from '../QueryStateGuard';
import { DowntimeStatusBadge } from '../StateBadge';
import { Timestamp } from '../Timestamp';
import { ToastBanner, type ToastNotice } from '../ToastBanner';
import {
  DowntimeCustomRangeInputs,
  DowntimePresetButtons,
} from '../commands/DowntimeWindowFields';
import {
  CONTACT_DOWNTIME_PRESETS,
  type DowntimePresetId,
} from '../commands/commandModalMachine';
import { t } from '../../i18n/i18n';

export const ContactDowntimesSection: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const [dateFormat] = useDateFormat();
  const canOperate = user.role === 'admin' || user.role === 'operator';
  const refetchInterval = useFallbackRefetchInterval(15_000);
  const contactWrapRef = useRef<HTMLDivElement | null>(null);

  const {
    data: contactDowntimes,
    isLoading: loadingDowntimes,
    isError: isDowntimesError,
    error: downtimesError,
    refetch: refetchDowntimes,
  } = useQuery({
    queryKey: queryKeys.contactDowntimes,
    queryFn: api.listContactDowntimes,
    refetchInterval,
  });

  const { data: contactSuggestions = [] } = useQuery({
    queryKey: queryKeys.configContacts,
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
  const [durationPreset, setDurationPreset] = useState<DowntimePresetId>('2');
  const [customStart, setCustomStart] = useState(() => toLocalDateTimeInput(Date.now()));
  const [customEnd, setCustomEnd] = useState(() =>
    toLocalDateTimeInput(Date.now() + 2 * 3600 * 1000),
  );
  const [dtComment, setDtComment] = useState('');
  const [dtBusy, setDtBusy] = useState(false);
  const [cancellingId, setCancellingId] = useState<string | null>(null);
  const [activeOnly, setActiveOnly] = useState(false);
  const [notice, setNotice] = useState<ToastNotice | null>(null);

  const handleScheduleContactDowntime = async (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    if (!canOperate) return;
    setNotice(null);

    const liveInputValue =
      contactWrapRef.current?.querySelector('input')?.value.trim() ?? '';
    const targetContact = liveInputValue || contactName.trim();
    if (!targetContact) {
      setNotice({ kind: 'error', message: t('Contact name is required.') });
      return;
    }

    const windowRes = resolveDowntimePreset(durationPreset, customStart, customEnd, Date.now());
    if (!windowRes.ok) {
      setNotice({ kind: 'error', message: windowRes.error });
      return;
    }

    setDtBusy(true);
    try {
      await api.scheduleContactDowntime({
        contact_name: targetContact,
        comment: dtComment.trim() || 'Scheduled contact downtime',
        start_time: windowRes.value.startTime,
        end_time: windowRes.value.endTime,
      });
      setNotice({
        kind: 'success',
        message: t('Scheduled downtime for contact {name}.', { name: targetContact }),
      });
      setContactName(targetContact);
      setDtComment('');
      await qc.invalidateQueries({ queryKey: queryKeys.contactDowntimes });
    } catch (err) {
      setNotice({
        kind: 'error',
        message: getErrorMessage(err, t('Failed to schedule contact downtime')),
      });
    } finally {
      setDtBusy(false);
    }
  };

  const handleCancelContactDowntime = async (id: string) => {
    setCancellingId(id);
    setNotice(null);
    try {
      await api.cancelContactDowntime(id);
      setNotice({ kind: 'success', message: t('Cancelled contact downtime {id}.', { id }) });
      await qc.invalidateQueries({ queryKey: queryKeys.contactDowntimes });
    } catch (err) {
      setNotice({
        kind: 'error',
        message: getErrorMessage(err, t('Failed to cancel contact downtime')),
      });
    } finally {
      setCancellingId(null);
    }
  };

  const downtimesList = useMemo(() => contactDowntimes ?? [], [contactDowntimes]);
  const activeDowntimes = useMemo(
    () => downtimesList.filter((d) => !d.cancelled),
    [downtimesList],
  );
  const visibleDowntimes = useMemo(
    () => (activeOnly ? downtimesList.filter((d) => !d.cancelled && d.active) : downtimesList),
    [activeOnly, downtimesList],
  );

  return (
    <section className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-5">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <UserX className="h-4 w-4 text-amber-500" aria-hidden="true" />
          <h2 className="text-base font-semibold">
            {t('Contact Downtimes ({count} active/scheduled)', { count: activeDowntimes.length })}
          </h2>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            aria-pressed={activeOnly}
            onClick={() => setActiveOnly((v) => !v)}
            className={`h-8 rounded-lg border px-3 text-xs font-medium transition-colors ${
              activeOnly
                ? 'border-sky-500 bg-sky-500/15 text-sky-800 dark:text-sky-300'
                : 'border-slate-300 bg-slate-50 text-slate-700 hover:bg-slate-100 dark:border-slate-700 dark:bg-slate-950 dark:text-slate-300 dark:hover:bg-slate-800'
            }`}
          >
            {t('Active only')}
          </button>
          {!canOperate && (
            <span className="rounded-md border border-amber-500/30 bg-amber-500/10 px-2.5 py-0.5 text-[11px] font-medium text-amber-800 dark:text-amber-300">
              {t('Read-only ({role}): Operator or Admin role required to manage contact downtimes', {
                role: user.role,
              })}
            </span>
          )}
        </div>
      </div>

      <form
        onSubmit={(e) => {
          void handleScheduleContactDowntime(e);
        }}
        className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-950/60 p-4 space-y-4"
      >
        <div className="grid grid-cols-1 gap-4 md:grid-cols-3">
          <div>
            <span className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
              {t('Contact Name')}
            </span>
            <fieldset disabled={!canOperate} className="min-w-0">
              <div ref={contactWrapRef}>
                <FilterCombobox
                  label={t('Contact Name')}
                  placeholder="oncall-sre"
                  value={contactName}
                  options={contactSuggestions}
                  onChange={setContactName}
                  className="h-8 w-full bg-white dark:bg-slate-900"
                />
              </div>
            </fieldset>
          </div>

          <div>
            <span className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
              {t('Duration')}
            </span>
            <DowntimePresetButtons
              durationPreset={durationPreset}
              onSelectPreset={setDurationPreset}
              presets={CONTACT_DOWNTIME_PRESETS}
              groupAriaLabel={t('Contact downtime duration')}
              disabled={!canOperate}
            />
          </div>

          <div>
            <label
              htmlFor="contact-dt-comment"
              className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
            >
              {t('Comment')}
            </label>
            <input
              id="contact-dt-comment"
              value={dtComment}
              onChange={(e) => setDtComment(e.target.value)}
              placeholder={t('On-call handoff / PTO window')}
              disabled={!canOperate}
              className="h-8 w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 text-xs focus:border-sky-500 focus:outline-none disabled:opacity-60"
            />
          </div>
        </div>

        {durationPreset === 'custom' && (
          <DowntimeCustomRangeInputs
            idPrefix="contact-dt"
            customStart={customStart}
            customEnd={customEnd}
            onChangeCustomStart={setCustomStart}
            onChangeCustomEnd={setCustomEnd}
            disabled={!canOperate}
          />
        )}

        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="text-xs text-slate-600 dark:text-slate-400">
            {t('Silences Reactionner alert deliveries for the selected contact while preserving checks and state history.')}
          </div>
          <button
            type="submit"
            disabled={!canOperate || dtBusy}
            className="inline-flex h-8 items-center gap-1.5 rounded-lg bg-amber-700 px-4 text-xs font-semibold text-white hover:bg-amber-800 disabled:cursor-not-allowed disabled:opacity-50"
          >
            <Clock className="h-3.5 w-3.5" aria-hidden="true" />
            {dtBusy ? t('Scheduling…') : t('Schedule Contact Downtime')}
          </button>
        </div>
      </form>

      <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />

      <QueryStateGuard
        compact
        isLoading={loadingDowntimes}
        isError={isDowntimesError}
        error={downtimesError}
        hasData={contactDowntimes !== undefined}
        loadingLabel={t('Loading contact downtimes…')}
        title={t('Unable to load contact downtimes')}
        onRetry={() => void refetchDowntimes()}
      >
        <div tabIndex={0} className="overflow-x-auto rounded-xl border border-slate-200 dark:border-slate-800">
          <DataTable
            items={visibleDowntimes}
            rowKey={(dt) => dt.id}
            empty={
              activeOnly
                ? t('No active contact downtimes right now.')
                : t('No contact downtimes scheduled.')
            }
            columns={[
              {
                label: t('Contact'),
                card: 'title',
                className: 'font-mono font-semibold text-sky-700 dark:text-sky-400',
                cell: (dt) => dt.contact_name,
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
              {
                label: t('Window'),
                className: 'font-mono text-[11px] tabular-nums text-slate-600 dark:text-slate-300',
                cell: (dt) => (
                  <>
                    {formatNagiosDate(dt.start_time, dateFormat)} →{' '}
                    <Timestamp value={dt.end_time} />
                  </>
                ),
              },
              {
                label: t('Author'),
                className: 'font-mono text-slate-600 dark:text-slate-400',
                cell: (dt) => dt.author,
              },
              {
                label: t('Comment'),
                className: 'text-slate-700 dark:text-slate-300',
                cell: (dt) => dt.comment || '—',
              },
              {
                label: t('Actions'),
                card: 'actions',
                align: 'right',
                cell: (dt) =>
                  canOperate &&
                  !dt.cancelled && (
                    <button
                      type="button"
                      disabled={cancellingId === dt.id}
                      onClick={() => void handleCancelContactDowntime(dt.id)}
                      className="inline-flex items-center gap-1 rounded-md border border-rose-500/40 bg-rose-500/10 px-2.5 py-1 text-[11px] font-medium text-rose-800 dark:text-rose-300 hover:bg-rose-500/20 disabled:opacity-50"
                    >
                      <XCircle className="h-3 w-3" aria-hidden="true" />
                      {cancellingId === dt.id ? t('Cancelling…') : t('Cancel')}
                    </button>
                  ),
              },
            ]}
          />
        </div>
      </QueryStateGuard>
    </section>
  );
};
