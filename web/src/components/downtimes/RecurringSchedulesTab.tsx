// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Pause, Pencil, Play, Plus, Repeat, Trash2 } from 'lucide-react';
import { api, errorText } from '../../api/client';
import { queryKeys } from '../../api/queryKeys';
import type { RecurringDowntime, RecurringDowntimeTargetType } from '../../api/types';
import { useNow } from '../../hooks/useNow';
import { phrase, show, t } from '../../i18n/i18n';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import {
  buildToggleEnabledRequest,
  filterRecurringSchedules,
  formatCadenceSummary,
  formatRecurringTarget,
  getNextOccurrence,
} from '../../utils/recurringSchedulePure';
import { relativeTimeLabel } from '../../utils/relativeTime';
import { DataTable } from '../DataTable';
import { InspectLink } from '../inspector/InspectLink';
import { inspectObject } from '../inspector/inspectTarget';
import { ModalDialog } from '../ModalDialog';
import { QueryStateGuard } from '../QueryStateGuard';
import type { ToastNotice } from '../ToastBanner';
import { RecurringScheduleModal } from './RecurringScheduleModal';

interface RecurringSchedulesTabProps {
  readonly canOperate: boolean;
  readonly onNotice: (notice: ToastNotice) => void;
  readonly onMutated: () => void;
}

function targetTypeBadgeStyle(targetType: RecurringDowntimeTargetType): string {
  switch (targetType) {
    case 'hostgroup':
      return 'border-indigo-500/35 bg-indigo-500/10 text-indigo-800 dark:text-indigo-300';
    case 'servicegroup':
      return 'border-violet-500/35 bg-violet-500/10 text-violet-800 dark:text-violet-300';
    case 'realm':
      return 'border-emerald-500/35 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300';
    case 'host':
    case 'service':
      return 'border-sky-500/35 bg-sky-500/10 text-sky-800 dark:text-sky-300';
  }
}

/**
 * First-class Recurring Maintenance Schedules management tab on DowntimesPage.
 * Supports listing, search/enabled filtering, 1-click Pause/Resume, create/edit modal with
 * live Next-5-Occurrences preview, and confirmed deletion (strictly gated by `canOperate`).
 */
export const RecurringSchedulesTab: React.FC<RecurringSchedulesTabProps> = ({
  canOperate,
  onNotice,
  onMutated,
}) => {
  const qc = useQueryClient();
  const [dateFormat] = useDateFormat();
  const nowMs = useNow();

  const [search, setSearch] = useState('');
  const [enabledOnly, setEnabledOnly] = useState(false);
  const [modalOpen, setModalOpen] = useState(false);
  const [editing, setEditing] = useState<RecurringDowntime | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<RecurringDowntime | null>(null);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);

  const schedulesQuery = useQuery({
    queryKey: queryKeys.recurringDowntimes,
    queryFn: api.listRecurringDowntimes,
  });

  const allSchedules = useMemo(() => schedulesQuery.data ?? [], [schedulesQuery.data]);
  const visibleSchedules = useMemo(
    () => filterRecurringSchedules(allSchedules, search, enabledOnly, nowMs),
    [allSchedules, search, enabledOnly, nowMs],
  );
  const enabledCount = useMemo(
    () => allSchedules.filter((s) => s.enabled).length,
    [allSchedules],
  );

  const invalidateSchedules = () => {
    void qc.invalidateQueries({ queryKey: queryKeys.recurringDowntimes });
    onMutated();
  };

  const handleToggleEnabled = async (item: RecurringDowntime) => {
    const nextEnabled = !item.enabled;
    setBusyId(item.id);
    try {
      await api.updateRecurringDowntime(item.id, buildToggleEnabledRequest(item, nextEnabled));
      onNotice({
        kind: 'success',
        message: nextEnabled
          ? phrase('Resumed recurring schedule "{name}".', { name: item.name })
          : phrase('Paused recurring schedule "{name}".', { name: item.name }),
      });
      invalidateSchedules();
    } catch (err) {
      onNotice({
        kind: 'error',
        message: errorText(err, phrase('Failed to update recurring schedule')),
      });
    } finally {
      setBusyId(null);
    }
  };

  const handleConfirmDelete = async () => {
    if (!deleteTarget) return;
    setDeleteBusy(true);
    try {
      await api.deleteRecurringDowntime(deleteTarget.id);
      onNotice({
        kind: 'success',
        message: phrase('Deleted recurring schedule "{name}".', { name: deleteTarget.name }),
      });
      setDeleteTarget(null);
      invalidateSchedules();
    } catch (err) {
      onNotice({
        kind: 'error',
        message: errorText(err, phrase('Failed to delete recurring schedule')),
      });
    } finally {
      setDeleteBusy(false);
    }
  };

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-slate-200 bg-white px-4 py-3 dark:border-slate-800 dark:bg-slate-900/70">
        <div className="flex flex-wrap items-center gap-2.5">
          <Repeat className="h-4 w-4 text-sky-600 dark:text-sky-400" aria-hidden="true" />
          <h2 className="text-sm font-semibold text-slate-900 dark:text-slate-100">
            {t('Recurring Maintenance Schedules')}
          </h2>
          <span className="rounded-full bg-slate-200/80 px-2 py-0.5 font-mono text-[11px] tabular-nums text-slate-700 dark:bg-slate-800 dark:text-slate-300">
            {t('{enabled}/{total} enabled', { enabled: enabledCount, total: allSchedules.length })}
          </span>
        </div>

        <div className="flex flex-wrap items-center gap-3">
          <input
            type="search"
            aria-label={t('Search recurring schedules')}
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder={t('Filter by name, target, comment…')}
            className="h-8 w-56 rounded-lg border border-slate-300 bg-white px-3 text-xs focus:border-sky-500 focus:outline-none dark:border-slate-700 dark:bg-slate-950"
          />
          <label className="inline-flex items-center gap-1.5 text-xs text-slate-600 dark:text-slate-400">
            <input
              type="checkbox"
              checked={enabledOnly}
              onChange={(e) => setEnabledOnly(e.target.checked)}
            />
            {t('Enabled only')}
          </label>
          {canOperate && (
            <button
              type="button"
              onClick={() => {
                setEditing(null);
                setModalOpen(true);
              }}
              className="inline-flex h-8 items-center gap-1.5 rounded-lg bg-sky-700 px-3 text-xs font-semibold text-white hover:bg-sky-800"
            >
              <Plus className="h-3.5 w-3.5" aria-hidden="true" />
              {t('New Recurring Schedule')}
            </button>
          )}
        </div>
      </div>

      <QueryStateGuard
        isLoading={schedulesQuery.isLoading}
        isError={schedulesQuery.isError}
        error={schedulesQuery.error}
        hasData={schedulesQuery.data !== undefined}
        loadingLabel={t('Loading recurring schedules…')}
        title={t('Unable to load recurring schedules')}
        onRetry={() => void schedulesQuery.refetch()}
      >
        <div
          tabIndex={0}
          className="overflow-x-auto rounded-2xl border border-slate-200 bg-white dark:border-slate-800 dark:bg-slate-900/70"
        >
          <DataTable
            items={visibleSchedules}
            rowKey={(item) => item.id}
            empty={
              allSchedules.length === 0
                ? t('No recurring maintenance schedules configured yet.')
                : t('No recurring schedules match the current filter.')
            }
            className="min-w-[820px] text-xs"
            columns={[
              {
                label: t('Schedule'),
                card: 'title',
                cell: (item) => (
                  <div className="space-y-0.5">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="font-semibold text-slate-900 dark:text-slate-100">
                        {item.name}
                      </span>
                      {!item.fixed && (
                        <span className="rounded border border-slate-400/35 bg-slate-500/10 px-1.5 py-0.5 text-[10px] font-medium text-slate-600 dark:text-slate-300">
                          {t('Flexible')}
                        </span>
                      )}
                    </div>
                    <div className="font-mono text-[11px] text-slate-600 dark:text-slate-400">
                      {show(formatCadenceSummary(item))}
                    </div>
                    {item.comment && (
                      <div className="text-[11px] text-slate-500 dark:text-slate-400">
                        {item.comment}
                      </div>
                    )}
                  </div>
                ),
              },
              {
                label: t('Target'),
                cell: (item) => {
                  const target = formatRecurringTarget(item);
                  const isInspectable =
                    (target.targetType === 'host' || target.targetType === 'service') &&
                    Boolean(item.host_name);
                  return (
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span
                        className={`inline-flex items-center gap-1 rounded-md border px-2 py-0.5 font-mono text-[11px] font-medium ${targetTypeBadgeStyle(target.targetType)}`}
                      >
                        <span className="opacity-75">{target.targetType}:</span>
                        {isInspectable && item.host_name ? (
                          <InspectLink
                            target={inspectObject(item.host_name, item.service_desc)}
                            className="font-semibold hover:underline"
                          >
                            {target.targetLabel}
                          </InspectLink>
                        ) : (
                          <span className="font-semibold">{target.targetLabel}</span>
                        )}
                      </span>
                      {target.includeServices && (
                        <span className="rounded border border-sky-500/30 bg-sky-500/10 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-sky-800 dark:text-sky-300">
                          {t('+services')}
                        </span>
                      )}
                    </div>
                  );
                },
              },
              {
                label: t('Next Occurrence'),
                className: 'font-mono tabular-nums',
                cell: (item) => {
                  if (!item.enabled) {
                    return (
                      <span className="font-sans text-slate-400 dark:text-slate-500">—</span>
                    );
                  }
                  const next = getNextOccurrence(item, nowMs);
                  if (!next) {
                    return (
                      <span className="font-sans text-slate-400 dark:text-slate-500">—</span>
                    );
                  }
                  const rel = relativeTimeLabel(next.iso, nowMs);
                  return (
                    <div className="space-y-0.5">
                      {rel && (
                        <div className="font-sans text-xs font-semibold text-sky-800 dark:text-sky-300">
                          {rel}
                        </div>
                      )}
                      <time
                        dateTime={next.iso}
                        className="block text-[11px] text-slate-600 dark:text-slate-400"
                      >
                        {formatNagiosDate(next.iso, dateFormat)}
                      </time>
                    </div>
                  );
                },
              },
              {
                label: t('Status'),
                cell: (item) =>
                  item.enabled ? (
                    <span className="inline-flex items-center rounded-md border border-emerald-500/35 bg-emerald-500/15 px-2 py-0.5 text-[11px] font-semibold text-emerald-800 dark:text-emerald-300">
                      {t('Enabled')}
                    </span>
                  ) : (
                    <span className="inline-flex items-center rounded-md border border-amber-500/35 bg-amber-500/15 px-2 py-0.5 text-[11px] font-semibold text-amber-800 dark:text-amber-300">
                      {t('Paused')}
                    </span>
                  ),
              },
              canOperate && {
                label: t('Actions'),
                card: 'actions',
                align: 'right',
                cell: (item) => {
                  const rowBusy = busyId === item.id || deleteBusy;
                  return (
                    <div className="inline-flex flex-wrap items-center justify-end gap-1.5">
                      <button
                        type="button"
                        disabled={rowBusy}
                        onClick={() => void handleToggleEnabled(item)}
                        className={`inline-flex items-center gap-1 rounded border px-2 py-1 text-[11px] font-medium disabled:opacity-50 ${
                          item.enabled
                            ? 'border-amber-500/40 bg-amber-500/10 text-amber-800 hover:bg-amber-500/20 dark:text-amber-300'
                            : 'border-emerald-500/40 bg-emerald-500/10 text-emerald-800 hover:bg-emerald-500/20 dark:text-emerald-300'
                        }`}
                      >
                        {item.enabled ? (
                          <>
                            <Pause className="h-3 w-3" aria-hidden="true" />
                            {t('Pause')}
                          </>
                        ) : (
                          <>
                            <Play className="h-3 w-3" aria-hidden="true" />
                            {t('Resume')}
                          </>
                        )}
                      </button>
                      <button
                        type="button"
                        disabled={rowBusy}
                        onClick={() => {
                          setEditing(item);
                          setModalOpen(true);
                        }}
                        className="inline-flex items-center gap-1 rounded border border-slate-300 bg-white px-2 py-1 text-[11px] font-medium text-slate-700 hover:bg-slate-100 disabled:opacity-50 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-300 dark:hover:bg-slate-800"
                      >
                        <Pencil className="h-3 w-3" aria-hidden="true" />
                        {t('Edit')}
                      </button>
                      <button
                        type="button"
                        disabled={rowBusy}
                        onClick={() => setDeleteTarget(item)}
                        className="inline-flex items-center gap-1 rounded border border-rose-500/40 bg-rose-500/10 px-2 py-1 text-[11px] font-medium text-rose-800 hover:bg-rose-500/20 disabled:opacity-50 dark:text-rose-300"
                      >
                        <Trash2 className="h-3 w-3" aria-hidden="true" />
                        {t('Delete')}
                      </button>
                    </div>
                  );
                },
              },
            ]}
          />
        </div>
      </QueryStateGuard>

      {canOperate && (
        <>
          <RecurringScheduleModal
            open={modalOpen}
            editing={editing}
            onClose={() => {
              setModalOpen(false);
              setEditing(null);
            }}
            onSaved={(saved, wasEdit) => {
              onNotice({
                kind: 'success',
                message: wasEdit
                  ? phrase('Updated recurring schedule "{name}".', { name: saved.name })
                  : phrase('Created recurring schedule "{name}".', { name: saved.name }),
              });
              invalidateSchedules();
            }}
          />

          <ModalDialog
            open={deleteTarget !== null}
            busy={deleteBusy}
            onClose={() => setDeleteTarget(null)}
            title={t('Confirm Delete Recurring Schedule')}
            titleClassName="text-rose-700 dark:text-rose-300"
          >
            <div className="space-y-4">
              <p className="text-sm text-slate-700 dark:text-slate-300">
                {t(
                  'Delete recurring schedule "{name}"? Scheduled future maintenance windows from this schedule will be cancelled and no new windows will be materialized.',
                  { name: deleteTarget?.name ?? '' },
                )}
              </p>
              <div className="flex justify-end gap-2 pt-2">
                <button
                  type="button"
                  disabled={deleteBusy}
                  onClick={() => setDeleteTarget(null)}
                  className="rounded-lg border border-slate-300 px-3 py-1.5 text-xs font-medium text-slate-700 hover:bg-slate-100 disabled:opacity-50 dark:border-slate-700 dark:text-slate-300 dark:hover:bg-slate-800"
                >
                  {t('Cancel')}
                </button>
                <button
                  type="button"
                  disabled={deleteBusy}
                  onClick={() => void handleConfirmDelete()}
                  className="rounded-lg bg-rose-700 px-4 py-1.5 text-xs font-semibold text-white hover:bg-rose-800 disabled:opacity-50"
                >
                  {deleteBusy ? t('Deleting…') : t('Delete Schedule')}
                </button>
              </div>
            </div>
          </ModalDialog>
        </>
      )}
    </div>
  );
};
