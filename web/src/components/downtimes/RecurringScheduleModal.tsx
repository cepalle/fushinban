// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useState } from 'react';
import { useMutation, useQuery } from '@tanstack/react-query';
import { CalendarClock, Globe, Repeat } from 'lucide-react';
import { api, getErrorMessage } from '../../api/client';
import { queryKeys } from '../../api/queryKeys';
import type {
  RecurringDowntime,
  RecurringDowntimePreviewRequest,
  RecurringDowntimeTargetType,
  RecurringScheduleKind,
} from '../../api/types';
import { useDebouncedValue } from '../../hooks/useDebouncedValue';
import { useNow } from '../../hooks/useNow';
import { show, t } from '../../i18n/i18n';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import {
  RECURRING_DURATION_PRESETS,
  WEEKDAY_SPECS,
  buildPreviewRequest,
  buildRecurringDowntimeRequest,
  buildTimezoneOptions,
  createInitialRecurringDraft,
  detectBrowserTimezone,
  isGroupDowntimeTargetType,
  supportsIncludeServices,
  toggleWeekday,
  type RecurringScheduleDraft,
} from '../../utils/recurringSchedulePure';
import { relativeTimeLabel } from '../../utils/relativeTime';
import { FilterCombobox } from '../FilterCombobox';
import { ModalDialog } from '../ModalDialog';
import { SegmentedControl } from '../SegmentedControl';

interface RecurringScheduleModalProps {
  readonly open: boolean;
  readonly editing: RecurringDowntime | null;
  readonly onClose: () => void;
  readonly onSaved: (schedule: RecurringDowntime, isEdit: boolean) => void;
}

/**
 * Create/edit modal for first-class recurring maintenance schedules with target pickers,
 * Daily/Weekly/Monthly recurrence controls, IANA timezone selector, and live debounced
 * Next-5-Occurrences preview backed by `/api/v1/recurring-downtimes/preview`.
 */
export const RecurringScheduleModal: React.FC<RecurringScheduleModalProps> = ({
  open,
  editing,
  onClose,
  onSaved,
}) => {
  const [dateFormat] = useDateFormat();
  const nowMs = useNow();
  const browserTimezone = useMemo(() => detectBrowserTimezone(), []);
  const [draft, setDraft] = useState<RecurringScheduleDraft>(() =>
    createInitialRecurringDraft(editing, browserTimezone),
  );
  const [hostSearch, setHostSearch] = useState('');
  const [serviceSearch, setServiceSearch] = useState('');
  const [groupSearch, setGroupSearch] = useState('');
  const [tzSearch, setTzSearch] = useState(browserTimezone);
  const [validationError, setValidationError] = useState('');

  useEffect(() => {
    if (!open) return;
    const initial = createInitialRecurringDraft(editing, browserTimezone);
    setDraft(initial);
    setHostSearch(initial.hostName);
    setServiceSearch(initial.serviceDesc);
    setGroupSearch(initial.targetName);
    setTzSearch(initial.timezone);
    setValidationError('');
  }, [open, editing, browserTimezone]);

  const isEdit = editing !== null;
  const isGroupTarget = isGroupDowntimeTargetType(draft.targetType);
  const showIncludeServices =
    supportsIncludeServices(draft.targetType) ||
    (draft.targetType === 'host' && draft.includeServices);

  // Target combobox data sources
  const trimmedHostSearch = hostSearch.trim();
  const debouncedHost = useDebouncedValue(trimmedHostSearch, 200);
  const hostsQuery = useQuery({
    queryKey: [...queryKeys.hosts, 'recurring-modal-picker', debouncedHost],
    queryFn: () => api.hostsPage({ q: debouncedHost || undefined, limit: 100 }),
    enabled: open && !isGroupTarget,
    staleTime: 60_000,
  });

  const effectiveHost = hostSearch.trim();
  const trimmedServiceSearch = serviceSearch.trim();
  const debouncedService = useDebouncedValue(trimmedServiceSearch, 200);
  const servicesQuery = useQuery({
    queryKey: [...queryKeys.services, 'recurring-modal-picker', effectiveHost, debouncedService],
    queryFn: () =>
      api.servicesPage({
        host: effectiveHost,
        q: debouncedService || undefined,
        limit: 100,
      }),
    enabled: open && draft.targetType === 'service' && effectiveHost.length > 0,
    staleTime: 60_000,
  });

  const filterValuesQuery = useQuery({
    queryKey: queryKeys.filterValues,
    queryFn: api.getFilterValues,
    enabled: open && isGroupTarget,
    staleTime: 5 * 60_000,
  });

  const hostOptions = (hostsQuery.data?.items ?? []).map((h) => h.name);
  const serviceOptions = (servicesQuery.data?.items ?? []).map((s) => s.description);
  const groupOptions =
    draft.targetType === 'hostgroup'
      ? (filterValuesQuery.data?.host_groups ?? [])
      : draft.targetType === 'servicegroup'
        ? (filterValuesQuery.data?.service_groups ?? [])
        : draft.targetType === 'realm'
          ? (filterValuesQuery.data?.realms ?? [])
          : [];
  const effectiveTimezone = tzSearch.trim() || draft.timezone.trim();
  const timezoneOptions = useMemo(
    () => buildTimezoneOptions(browserTimezone, draft.timezone),
    [browserTimezone, draft.timezone],
  );

  // Debounced live Next-5-Occurrences preview (uses the exact same trimmed timezone as submit)
  const previewDraft = useMemo<RecurringScheduleDraft>(
    () => ({ ...draft, timezone: effectiveTimezone }),
    [draft, effectiveTimezone],
  );
  const previewSpecRes = useMemo(() => buildPreviewRequest(previewDraft), [previewDraft]);
  const previewPayloadKey = previewSpecRes.ok ? JSON.stringify(previewSpecRes.value) : '';
  const debouncedPreviewKey = useDebouncedValue(previewPayloadKey, 250);
  const debouncedPreviewPayload = useMemo<RecurringDowntimePreviewRequest | null>(() => {
    if (!debouncedPreviewKey) return null;
    try {
      return JSON.parse(debouncedPreviewKey) as RecurringDowntimePreviewRequest;
    } catch {
      return null;
    }
  }, [debouncedPreviewKey]);

  const previewQuery = useQuery({
    queryKey: [...queryKeys.recurringDowntimes, 'preview', debouncedPreviewKey],
    queryFn: ({ signal }) => {
      if (!debouncedPreviewPayload) {
        return Promise.resolve({ timezone: 'UTC', occurrences: [] });
      }
      return api.previewRecurringDowntime(debouncedPreviewPayload, { signal });
    },
    enabled: open && debouncedPreviewPayload !== null,
    staleTime: 30_000,
    retry: false,
  });

  const mutation = useMutation({
    mutationFn: async (currentDraft: RecurringScheduleDraft) => {
      const built = buildRecurringDowntimeRequest(currentDraft);
      if (!built.ok) {
        throw new Error(show(built.error));
      }
      if (editing) {
        return api.updateRecurringDowntime(editing.id, built.value);
      }
      return api.createRecurringDowntime(built.value);
    },
    onSuccess: (saved) => {
      onSaved(saved, isEdit);
      onClose();
    },
  });

  if (!open) return null;
  const busy = mutation.isPending;

  const updateDraft = (patch: Partial<RecurringScheduleDraft>) => {
    setDraft((prev) => ({ ...prev, ...patch }));
    setValidationError('');
  };

  const handleSubmit = (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    setValidationError('');
    const submissionDraft: RecurringScheduleDraft = {
      ...draft,
      hostName: isGroupTarget ? '' : hostSearch.trim(),
      serviceDesc: draft.targetType === 'service' ? serviceSearch.trim() : '',
      targetName: isGroupTarget ? groupSearch.trim() : '',
      timezone: effectiveTimezone,
    };
    const res = buildRecurringDowntimeRequest(submissionDraft);
    if (!res.ok) {
      setValidationError(show(res.error));
      return;
    }
    mutation.mutate(submissionDraft);
  };

  const errMsg =
    validationError ||
    (mutation.error ? getErrorMessage(mutation.error, t('Failed to save recurring schedule')) : '');

  const groupFieldLabel =
    draft.targetType === 'hostgroup'
      ? t('Hostgroup')
      : draft.targetType === 'servicegroup'
        ? t('Servicegroup')
        : t('Realm');
  const groupFieldPlaceholder =
    draft.targetType === 'hostgroup'
      ? t('Select or enter hostgroup…')
      : draft.targetType === 'servicegroup'
        ? t('Select or enter servicegroup…')
        : t('Select or enter realm…');

  const previewBusy =
    previewSpecRes.ok &&
    (previewPayloadKey !== debouncedPreviewKey || previewQuery.isFetching);

  return (
    <ModalDialog
      open={open}
      busy={busy}
      onClose={onClose}
      maxWidthClass="max-w-2xl"
      icon={<Repeat className="h-4 w-4 text-sky-600 dark:text-sky-400" aria-hidden="true" />}
      title={isEdit ? t('Edit Recurring Schedule') : t('New Recurring Schedule')}
      subtitle={t('Materializes concrete maintenance windows automatically ahead of each occurrence.')}
    >
      <form onSubmit={handleSubmit} className="space-y-4">
        {/* Name */}
        <div className="space-y-1">
          <label
            htmlFor="recurring-name"
            className="block text-xs font-medium text-slate-700 dark:text-slate-300"
          >
            {t('Schedule Name')}
          </label>
          <input
            id="recurring-name"
            type="text"
            value={draft.name}
            disabled={busy}
            onChange={(e) => updateDraft({ name: e.target.value })}
            placeholder={t('e.g. Weekly DB Patching')}
            className="h-9 w-full rounded-lg border border-slate-300 bg-white px-3 text-sm focus:border-sky-500 focus:outline-none disabled:opacity-50 dark:border-slate-700 dark:bg-slate-950"
          />
        </div>

        {/* Target type + searchable picker */}
        <div className="space-y-3 rounded-xl border border-slate-200 bg-slate-50/70 p-3.5 dark:border-slate-800 dark:bg-slate-950/50">
          <div className="space-y-1.5">
            <span className="block text-xs font-medium text-slate-700 dark:text-slate-300">
              {t('Target type')}
            </span>
            <SegmentedControl<RecurringDowntimeTargetType>
              label={t('Target type')}
              value={draft.targetType}
              onChange={(next) => {
                setHostSearch('');
                setServiceSearch('');
                setGroupSearch('');
                updateDraft({
                  targetType: next,
                  hostName: '',
                  serviceDesc: '',
                  targetName: '',
                  includeServices: supportsIncludeServices(next) ? draft.includeServices : false,
                });
              }}
              segments={[
                { value: 'host', label: t('Host') },
                { value: 'service', label: t('Service') },
                { value: 'hostgroup', label: t('Hostgroup') },
                { value: 'servicegroup', label: t('Servicegroup') },
                { value: 'realm', label: t('Realm') },
              ]}
            />
          </div>

          {isGroupTarget ? (
            <div className="space-y-2.5">
              <div className="space-y-1">
                <label
                  htmlFor="recurring-target-group"
                  className="block text-xs font-medium text-slate-700 dark:text-slate-300"
                >
                  {groupFieldLabel}
                </label>
                <FilterCombobox
                  id="recurring-target-group"
                  label={groupFieldLabel}
                  placeholder={groupFieldPlaceholder}
                  value={draft.targetName}
                  options={groupOptions}
                  loading={filterValuesQuery.isFetching}
                  onInputChange={(typed) => {
                    setGroupSearch(typed);
                    setValidationError('');
                  }}
                  onChange={(val) => {
                    setGroupSearch(val);
                    updateDraft({ targetName: val });
                  }}
                  disabled={busy}
                  className="w-full"
                />
              </div>
              {showIncludeServices && (
                <label className="flex items-center gap-2 text-xs text-slate-700 dark:text-slate-300">
                  <input
                    type="checkbox"
                    checked={draft.includeServices}
                    disabled={busy}
                    onChange={(e) => updateDraft({ includeServices: e.target.checked })}
                  />
                  <span>{t('Include services on matching hosts')}</span>
                </label>
              )}
            </div>
          ) : (
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <div className="space-y-1">
                <label
                  htmlFor="recurring-target-host"
                  className="block text-xs font-medium text-slate-700 dark:text-slate-300"
                >
                  {t('Host')}
                </label>
                <FilterCombobox
                  id="recurring-target-host"
                  label={t('Target host')}
                  placeholder={t('Select or enter host name…')}
                  value={draft.hostName}
                  options={hostOptions}
                  loading={hostsQuery.isFetching || trimmedHostSearch !== debouncedHost}
                  onInputChange={(typed) => {
                    setHostSearch(typed);
                    setValidationError('');
                  }}
                  onChange={(val) => {
                    setHostSearch(val);
                    setServiceSearch('');
                    updateDraft({ hostName: val, serviceDesc: '' });
                  }}
                  disabled={busy}
                  className="w-full"
                />
              </div>

              {draft.targetType === 'service' && (
                <div className="space-y-1">
                  <label
                    htmlFor="recurring-target-service"
                    className="block text-xs font-medium text-slate-700 dark:text-slate-300"
                  >
                    {t('Service')}
                  </label>
                  <FilterCombobox
                    id="recurring-target-service"
                    label={t('Target service')}
                    placeholder={t('Select or enter service description…')}
                    value={draft.serviceDesc}
                    options={serviceOptions}
                    loading={servicesQuery.isFetching || trimmedServiceSearch !== debouncedService}
                    onInputChange={(typed) => {
                      setServiceSearch(typed);
                      setValidationError('');
                    }}
                    onChange={(val) => {
                      setServiceSearch(val);
                      updateDraft({ serviceDesc: val });
                    }}
                    disabled={busy || !effectiveHost}
                    className="w-full"
                  />
                </div>
              )}

              {showIncludeServices && draft.targetType === 'host' && (
                <label className="sm:col-span-2 flex items-center gap-2 text-xs text-slate-700 dark:text-slate-300">
                  <input
                    type="checkbox"
                    checked={draft.includeServices}
                    disabled={busy}
                    onChange={(e) => updateDraft({ includeServices: e.target.checked })}
                  />
                  <span>{t('Include services on matching hosts')}</span>
                </label>
              )}
            </div>
          )}
        </div>

        {/* Cadence, Start time, Timezone, Duration */}
        <div className="space-y-3 rounded-xl border border-slate-200 bg-slate-50/70 p-3.5 dark:border-slate-800 dark:bg-slate-950/50">
          <div className="space-y-1.5">
            <span className="block text-xs font-medium text-slate-700 dark:text-slate-300">
              {t('Cadence')}
            </span>
            <SegmentedControl<RecurringScheduleKind>
              label={t('Cadence')}
              value={draft.scheduleKind}
              onChange={(next) => updateDraft({ scheduleKind: next })}
              segments={[
                { value: 'daily', label: t('Daily') },
                { value: 'weekly', label: t('Weekly') },
                { value: 'monthly', label: t('Monthly') },
              ]}
            />
          </div>

          {draft.scheduleKind === 'weekly' && (
            <div className="space-y-1.5">
              <span className="block text-xs font-medium text-slate-700 dark:text-slate-300">
                {t('Weekdays')}
              </span>
              <div
                role="group"
                aria-label={t('Weekdays')}
                className="flex flex-wrap gap-1.5"
              >
                {WEEKDAY_SPECS.map((day) => {
                  const selected = draft.weekdays.includes(day.value);
                  return (
                    <button
                      key={day.value}
                      type="button"
                      disabled={busy}
                      aria-pressed={selected}
                      aria-label={t(day.fullLabel)}
                      onClick={() =>
                        updateDraft({ weekdays: toggleWeekday(draft.weekdays, day.value) })
                      }
                      className={`h-8 min-w-[2.75rem] rounded-lg border px-2.5 text-xs font-semibold transition-colors disabled:opacity-50 ${
                        selected
                          ? 'border-sky-600 bg-sky-700 text-white'
                          : 'border-slate-300 bg-white text-slate-700 hover:bg-slate-100 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-300 dark:hover:bg-slate-800'
                      }`}
                    >
                      {t(day.shortLabel)}
                    </button>
                  );
                })}
              </div>
            </div>
          )}

          {draft.scheduleKind === 'monthly' && (
            <div className="space-y-1">
              <label
                htmlFor="recurring-day-of-month"
                className="block text-xs font-medium text-slate-700 dark:text-slate-300"
              >
                {t('Day of month (1–31)')}
              </label>
              <div className="flex flex-wrap items-center gap-3">
                <input
                  id="recurring-day-of-month"
                  type="number"
                  min={1}
                  max={31}
                  value={draft.dayOfMonth}
                  disabled={busy}
                  onChange={(e) => updateDraft({ dayOfMonth: e.target.value })}
                  className="h-8 w-24 rounded-lg border border-slate-300 bg-white px-3 font-mono text-xs focus:border-sky-500 focus:outline-none disabled:opacity-50 dark:border-slate-700 dark:bg-slate-900"
                />
                <span className="text-[11px] text-slate-500 dark:text-slate-400">
                  {t('Shorter months run on their last calendar day.')}
                </span>
              </div>
            </div>
          )}

          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <div className="space-y-1">
              <label
                htmlFor="recurring-start-time"
                className="block text-xs font-medium text-slate-700 dark:text-slate-300"
              >
                {t('Start Time (HH:MM)')}
              </label>
              <input
                id="recurring-start-time"
                type="time"
                value={draft.startTime}
                disabled={busy}
                onChange={(e) => updateDraft({ startTime: e.target.value })}
                className="h-8 w-full rounded-lg border border-slate-300 bg-white px-3 font-mono text-xs focus:border-sky-500 focus:outline-none disabled:opacity-50 dark:border-slate-700 dark:bg-slate-900"
              />
            </div>

            <div className="space-y-1">
              <label
                htmlFor="recurring-timezone"
                className="block text-xs font-medium text-slate-700 dark:text-slate-300"
              >
                {t('IANA Timezone')}
              </label>
              <FilterCombobox
                id="recurring-timezone"
                label={t('IANA Timezone')}
                placeholder="UTC"
                value={draft.timezone}
                options={timezoneOptions}
                onInputChange={(typed) => {
                  setTzSearch(typed);
                  setValidationError('');
                }}
                onChange={(val) => {
                  setTzSearch(val);
                  updateDraft({ timezone: val });
                }}
                disabled={busy}
                className="w-full"
              />
            </div>
          </div>

          <div className="space-y-2">
            <span className="block text-xs font-medium text-slate-700 dark:text-slate-300">
              {t('Duration')}
            </span>
            <div
              role="group"
              aria-label={t('Schedule duration')}
              className="flex flex-wrap items-center gap-1.5"
            >
              {RECURRING_DURATION_PRESETS.map((opt) => {
                const active = draft.durationPreset === opt.id;
                return (
                  <button
                    key={opt.id}
                    type="button"
                    disabled={busy}
                    aria-pressed={active}
                    onClick={() => updateDraft({ durationPreset: opt.id })}
                    className={`rounded-lg border px-3 py-1.5 text-xs font-medium transition-colors disabled:opacity-50 ${
                      active
                        ? 'border-sky-500 bg-sky-500/15 text-sky-800 dark:text-sky-300'
                        : 'border-slate-300 bg-white text-slate-600 hover:bg-slate-100 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-300 dark:hover:bg-slate-800'
                    }`}
                  >
                    {show(opt.label)}
                  </button>
                );
              })}
              {draft.durationPreset === 'custom' && (
                <div className="inline-flex items-center gap-1.5">
                  <input
                    id="recurring-custom-duration"
                    aria-label={t('Custom duration in minutes')}
                    type="number"
                    min={1}
                    max={43200}
                    value={draft.customDurationMinutes}
                    disabled={busy}
                    onChange={(e) => updateDraft({ customDurationMinutes: e.target.value })}
                    className="h-8 w-24 rounded-lg border border-slate-300 bg-white px-2.5 font-mono text-xs focus:border-sky-500 focus:outline-none disabled:opacity-50 dark:border-slate-700 dark:bg-slate-900"
                  />
                  <span className="text-xs text-slate-600 dark:text-slate-400">
                    {t('minutes')}
                  </span>
                </div>
              )}
            </div>
          </div>

          <div className="flex flex-wrap items-center justify-between gap-3 pt-1">
            <div className="space-y-1">
              <span className="block text-xs font-medium text-slate-700 dark:text-slate-300">
                {t('Window Mode')}
              </span>
              <SegmentedControl<'fixed' | 'flexible'>
                label={t('Window Mode')}
                value={draft.fixed ? 'fixed' : 'flexible'}
                onChange={(mode) => updateDraft({ fixed: mode === 'fixed' })}
                segments={[
                  { value: 'fixed', label: t('Fixed') },
                  { value: 'flexible', label: t('Flexible') },
                ]}
              />
            </div>

            <label className="inline-flex items-center gap-2 text-xs font-medium text-slate-700 dark:text-slate-300">
              <input
                type="checkbox"
                checked={draft.enabled}
                disabled={busy}
                onChange={(e) => updateDraft({ enabled: e.target.checked })}
              />
              <span>{t('Enabled')}</span>
            </label>
          </div>
        </div>

        {/* Live Next-5-Occurrences Preview */}
        <div
          data-testid="recurring-preview-panel"
          className="rounded-xl border border-sky-500/30 bg-sky-500/5 p-3.5 space-y-2"
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-1.5 text-xs font-semibold text-sky-900 dark:text-sky-200">
              <CalendarClock className="h-3.5 w-3.5" aria-hidden="true" />
              <span>{t('Next 5 Occurrences')}</span>
            </div>
            <span className="inline-flex items-center gap-1 rounded-md border border-sky-500/30 bg-white/80 px-2 py-0.5 font-mono text-[11px] text-slate-700 dark:bg-slate-900/80 dark:text-slate-300">
              <Globe className="h-3 w-3 text-sky-600 dark:text-sky-400" aria-hidden="true" />
              {previewQuery.data?.timezone ?? (effectiveTimezone || 'UTC')}
            </span>
          </div>

          {!previewSpecRes.ok ? (
            <p className="text-xs text-amber-800 dark:text-amber-300">
              {show(previewSpecRes.error)}
            </p>
          ) : previewQuery.isError ? (
            <p className="text-xs text-rose-700 dark:text-rose-300">
              {getErrorMessage(previewQuery.error, t('Unable to preview upcoming occurrences'))}
            </p>
          ) : previewBusy && !previewQuery.data ? (
            <p className="text-xs text-slate-500 dark:text-slate-400">
              {t('Computing upcoming windows…')}
            </p>
          ) : (previewQuery.data?.occurrences.length ?? 0) === 0 ? (
            <p className="text-xs text-slate-500 dark:text-slate-400">
              {t('No upcoming occurrences.')}
            </p>
          ) : (
            <ol className="space-y-1">
              {(previewQuery.data?.occurrences ?? []).map((occ, idx) => {
                const rel = idx === 0 ? relativeTimeLabel(occ.start_time, nowMs) : null;
                return (
                  <li
                    key={`${occ.start_time}-${occ.end_time}`}
                    className="flex flex-wrap items-center justify-between gap-2 rounded-lg bg-white/80 px-2.5 py-1.5 font-mono text-[11px] tabular-nums text-slate-700 dark:bg-slate-900/70 dark:text-slate-300"
                  >
                    <span>
                      <span className="mr-2 text-slate-400">#{idx + 1}</span>
                      {formatNagiosDate(occ.start_time, dateFormat)} →{' '}
                      {formatNagiosDate(occ.end_time, dateFormat)}
                    </span>
                    {rel && (
                      <span className="rounded bg-sky-500/15 px-1.5 py-0.5 font-sans text-[10px] font-semibold text-sky-800 dark:text-sky-300">
                        {rel}
                      </span>
                    )}
                  </li>
                );
              })}
            </ol>
          )}
        </div>

        {/* Comment */}
        <div>
          <label
            htmlFor="recurring-comment"
            className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300"
          >
            {t('Comment')}
          </label>
          <textarea
            id="recurring-comment"
            rows={2}
            value={draft.comment}
            disabled={busy}
            onChange={(e) => updateDraft({ comment: e.target.value })}
            placeholder={t('Reason or ticket reference...')}
            className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm focus:border-sky-500 focus:outline-none disabled:opacity-50 dark:border-slate-700 dark:bg-slate-950"
          />
        </div>

        {errMsg && (
          <div
            role="alert"
            className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-800 dark:text-rose-300"
          >
            {errMsg}
          </div>
        )}

        <div className="flex justify-end gap-2 pt-2">
          <button
            type="button"
            disabled={busy}
            onClick={onClose}
            className="rounded-lg border border-slate-300 px-3 py-1.5 text-xs font-medium text-slate-700 hover:bg-slate-100 disabled:opacity-50 dark:border-slate-700 dark:text-slate-300 dark:hover:bg-slate-800"
          >
            {t('Cancel')}
          </button>
          <button
            type="submit"
            disabled={busy}
            className="rounded-lg bg-sky-700 px-4 py-1.5 text-xs font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
          >
            {busy
              ? isEdit
                ? t('Saving…')
                : t('Creating…')
              : isEdit
                ? t('Save Changes')
                : t('Create Schedule')}
          </button>
        </div>
      </form>
    </ModalDialog>
  );
};
