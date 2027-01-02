// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { AlertTriangle, Database, ShieldAlert, Trash2 } from 'lucide-react';
import { api, errorText } from '../../api/client';
import { queryKeys } from '../../api/queryKeys';
import { useFallbackRefetchInterval } from '../../api/sse';
import type { AuthUser, RetentionPruneRequest, RetentionStats } from '../../api/types';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import { ModalDialog } from '../ModalDialog';
import { QueryStateGuard } from '../QueryStateGuard';
import { ToastBanner, type ToastNotice } from '../ToastBanner';
import {
  buildEffectiveRetentionSummary,
  buildRetentionStorageSegments,
  parseRetentionOverrides,
} from './retentionOverrides';
import { phrase, t } from '../../i18n/i18n';

export const RetentionMaintenanceSection: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const [dateFormat] = useDateFormat();
  const isAdmin = user.role === 'admin';
  const refetchInterval = useFallbackRefetchInterval(30_000);

  const {
    data: retentionStats,
    isLoading: loadingStats,
    isError: isStatsError,
    error: statsError,
    refetch: refetchStats,
  } = useQuery({
    queryKey: queryKeys.maintenanceStats,
    queryFn: api.maintenanceStats,
    enabled: isAdmin,
    retry: false,
    refetchInterval,
  });

  const [showPolicyOverrides, setShowPolicyOverrides] = useState(false);
  const [perfdataDays, setPerfdataDays] = useState('');
  const [rollupDays, setRollupDays] = useState('');
  const [historyDays, setHistoryDays] = useState('');
  const [notifDays, setNotifDays] = useState('');
  const [auditDays, setAuditDays] = useState('');
  const [pendingPrunePayload, setPendingPrunePayload] = useState<RetentionPruneRequest | null>(null);
  const [pruning, setPruning] = useState(false);
  const [notice, setNotice] = useState<ToastNotice | null>(null);

  const effectivePolicy = retentionStats?.effective_policy;
  const policyLoaded = effectivePolicy !== undefined;

  const handleRequestPrune = () => {
    if (!isAdmin || !effectivePolicy) return;
    setNotice(null);
    const parsed = parseRetentionOverrides({
      perfdataDays,
      rollupDays,
      historyDays,
      notifDays,
      auditDays,
    });
    if (!parsed.ok) {
      setNotice({ kind: 'error', message: parsed.error });
      return;
    }
    setPendingPrunePayload(parsed.payload);
  };

  const handleConfirmPrune = async () => {
    if (!isAdmin || pendingPrunePayload === null) return;
    setPruning(true);
    try {
      const updated = await api.runMaintenancePrune(pendingPrunePayload);
      qc.setQueryData<RetentionStats>(queryKeys.maintenanceStats, (prev) => ({
        ...updated,
        effective_policy: updated.effective_policy ?? prev?.effective_policy,
      }));
      setPendingPrunePayload(null);
      setNotice({
        kind: 'success',
        message: phrase(
          'Maintenance complete · rolled up {rolledUp} hourly bucket(s), pruned {pruned} expired row(s).',
          { rolledUp: updated.rolled_up_last_run, pruned: updated.pruned_last_run },
        ),
      });
    } catch (err) {
      setPendingPrunePayload(null);
      setNotice({ kind: 'error', message: errorText(err, phrase('Maintenance prune failed')) });
    } finally {
      setPruning(false);
    }
  };

  const storageSummary = retentionStats ? buildRetentionStorageSegments(retentionStats) : null;
  const confirmPolicies =
    pendingPrunePayload && effectivePolicy
      ? buildEffectiveRetentionSummary(pendingPrunePayload, effectivePolicy)
      : [];
  const hasAggressiveOverride = confirmPolicies.some((policy) => policy.aggressive);

  return (
    <section className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-5">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-2">
          <Database className="h-4 w-4 text-emerald-500" aria-hidden="true" />
          <div>
            <h2 className="text-base font-semibold">{t('SQL Storage Retention & Hourly Rollup')}</h2>
            <p className="text-xs text-slate-600 dark:text-slate-400">
              {t('Live row counts across telemetry tables, hourly downsampling buckets, and TTL pruning.')}
            </p>
          </div>
        </div>

        {isAdmin ? (
          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              aria-expanded={showPolicyOverrides}
              onClick={() => setShowPolicyOverrides((v) => !v)}
              className="rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
            >
              {showPolicyOverrides ? t('Hide TTL Overrides') : t('TTL Overrides')}
            </button>
            <button
              type="button"
              disabled={pruning || !policyLoaded}
              title={!policyLoaded ? t('Loading policy…') : undefined}
              onClick={handleRequestPrune}
              className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-700 px-4 py-2 text-xs font-semibold text-white hover:bg-emerald-800 disabled:opacity-50"
            >
              <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
              {pruning ? t('Running Rollup & Prune…') : t('Run Rollup & Prune Now')}
            </button>
          </div>
        ) : (
          <span className="inline-flex items-center gap-1.5 rounded-md border border-amber-500/30 bg-amber-500/10 px-2.5 py-1 text-[11px] font-medium text-amber-800 dark:text-amber-300">
            <ShieldAlert className="h-3.5 w-3.5" aria-hidden="true" />
            {t('Read-only ({role}): Admin role required to run rollup & pruning', { role: user.role })}
          </span>
        )}
      </div>

      {isAdmin && showPolicyOverrides && (
        <div className="grid grid-cols-1 gap-3 rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/60 p-4 sm:grid-cols-2 lg:grid-cols-5">
          {[
            {
              id: 'ttl-perfdata',
              label: t('Perfdata Days'),
              value: perfdataDays,
              set: setPerfdataDays,
              days: effectivePolicy?.perfdata_days,
            },
            {
              id: 'ttl-rollup',
              label: t('Hourly Rollup Days'),
              value: rollupDays,
              set: setRollupDays,
              days: effectivePolicy?.hourly_rollup_days,
            },
            {
              id: 'ttl-history',
              label: t('State History Days'),
              value: historyDays,
              set: setHistoryDays,
              days: effectivePolicy?.history_days,
            },
            {
              id: 'ttl-notif',
              label: t('Notification Days'),
              value: notifDays,
              set: setNotifDays,
              days: effectivePolicy?.notification_days,
            },
            {
              id: 'ttl-audit',
              label: t('Audit Log Days'),
              value: auditDays,
              set: setAuditDays,
              days: effectivePolicy?.audit_days,
            },
          ].map((f) => (
            <div key={f.id}>
              <label
                htmlFor={f.id}
                className="mb-1 block text-[11px] font-medium text-slate-600 dark:text-slate-400"
              >
                {f.label}
              </label>
              <input
                id={f.id}
                type="number"
                min={1}
                value={f.value}
                onChange={(e) => f.set(e.target.value)}
                placeholder={
                  f.days !== undefined
                    ? t('default ({days}d)', { days: f.days })
                    : t('Loading policy…')
                }
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-1.5 font-mono text-xs focus:border-sky-500 focus:outline-none"
              />
            </div>
          ))}
        </div>
      )}

      <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />

      {isAdmin && (
        <QueryStateGuard
          compact
          isLoading={loadingStats}
          isError={isStatsError}
          error={statsError}
          hasData={retentionStats !== undefined}
          loadingLabel={t('Loading SQL storage retention metrics…')}
          title={t('Unable to load retention stats')}
          onRetry={() => void refetchStats()}
        >
          {retentionStats && storageSummary && (
            <>
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-6">
                {storageSummary.segments.map((item) => (
                  <div
                    key={item.table}
                    className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-950/60 p-4"
                  >
                    <div className="flex items-center gap-1.5 font-mono text-[11px] font-semibold text-sky-700 dark:text-sky-400">
                      <span className={`h-2 w-2 shrink-0 rounded-full ${item.dotClass}`} aria-hidden="true" />
                      <span className="truncate">{item.table}</span>
                    </div>
                    <div className="mt-1.5 font-mono text-2xl font-bold tabular-nums">
                      {item.rows.toLocaleString()}
                    </div>
                    <div className="mt-0.5 flex items-center justify-between gap-2 text-[11px] text-slate-600 dark:text-slate-400">
                      <span>{t(item.label)}</span>
                      {storageSummary.totalRows > 0 && (
                        <span className="font-mono tabular-nums">{item.sharePct.toFixed(1)}%</span>
                      )}
                    </div>
                  </div>
                ))}
              </div>

              <div
                data-testid="storage-distribution-bar"
                className="space-y-2 rounded-xl border border-slate-200 bg-slate-50/70 p-3.5 dark:border-slate-800 dark:bg-slate-950/50"
              >
                <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                  <span className="font-semibold text-slate-700 dark:text-slate-200">
                    {t('Storage Row Distribution')}
                  </span>
                  <span className="font-mono text-slate-600 tabular-nums dark:text-slate-400">
                    {t('{total} total rows', { total: storageSummary.totalRows.toLocaleString() })}
                  </span>
                </div>
                <div
                  role="img"
                  aria-label={t('Proportional row distribution across telemetry tables')}
                  className="flex h-3 w-full overflow-hidden rounded-full bg-slate-200 dark:bg-slate-800"
                >
                  {storageSummary.segments.map(
                    (seg) =>
                      seg.rows > 0 && (
                        <div
                          key={seg.table}
                          title={`${seg.table}: ${seg.rows.toLocaleString()} (${seg.sharePct.toFixed(1)}%)`}
                          className={`${seg.barClass} h-full transition-all`}
                          style={{ width: `${Math.max(seg.sharePct, 0.5)}%` }}
                        />
                      ),
                  )}
                </div>
                <div className="flex flex-wrap gap-x-4 gap-y-1 text-[11px] text-slate-600 dark:text-slate-400">
                  {storageSummary.segments.map((seg) => (
                    <span key={seg.table} className="inline-flex items-center gap-1.5 tabular-nums">
                      <span className={`h-2 w-2 rounded-full ${seg.dotClass}`} aria-hidden="true" />
                      <span>{t(seg.label)}</span>
                      <span className="font-mono">({seg.sharePct.toFixed(1)}%)</span>
                    </span>
                  ))}
                </div>
              </div>

              <div className="flex flex-wrap items-center gap-4 rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-950/50 px-4 py-3 font-mono text-xs text-slate-600 dark:text-slate-300">
                <span>
                  {t('Last Run:')}{' '}
                  <strong className="text-slate-900 dark:text-slate-100">
                    {retentionStats.last_run_at
                      ? formatNagiosDate(retentionStats.last_run_at, dateFormat)
                      : t('Never')}
                  </strong>
                </span>
                <span>
                  {t('Rolled Up Last Run:')}{' '}
                  <strong className="text-sky-700 dark:text-sky-400 tabular-nums">
                    {retentionStats.rolled_up_last_run}
                  </strong>
                </span>
                <span>
                  {t('Pruned Last Run:')}{' '}
                  <strong className="text-emerald-800 dark:text-emerald-400 tabular-nums">
                    {retentionStats.pruned_last_run}
                  </strong>
                </span>
              </div>
            </>
          )}
        </QueryStateGuard>
      )}

      <ModalDialog
        open={pendingPrunePayload !== null && policyLoaded}
        busy={pruning}
        onClose={() => setPendingPrunePayload(null)}
        title={t('Confirm Rollup & Prune')}
        icon={<AlertTriangle className="h-4 w-4 text-amber-500" aria-hidden="true" />}
        maxWidthClass="max-w-lg"
      >
        <div className="space-y-4">
          <p className="text-xs text-slate-600 dark:text-slate-300">
            {t('This will downsample pending raw perfdata into hourly rollups and permanently delete expired rows older than the TTLs below.')}
          </p>

          {hasAggressiveOverride && (
            <div
              role="note"
              className="rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-800 dark:text-amber-300"
            >
              {t('One or more TTL overrides are shorter than the server default and will delete additional historical rows immediately.')}
            </div>
          )}

          <div className="divide-y divide-slate-200 rounded-xl border border-slate-200 bg-slate-50 text-xs dark:divide-slate-800 dark:border-slate-800 dark:bg-slate-950/60">
            {confirmPolicies.map((policy) => (
              <div
                key={policy.key}
                className="flex items-center justify-between gap-2 px-3 py-2"
              >
                <span className="font-medium text-slate-700 dark:text-slate-200">
                  {t(policy.label)}
                </span>
                <div className="flex items-center gap-2 font-mono tabular-nums">
                  {policy.overridden && (
                    <span className="text-[11px] text-slate-500 line-through dark:text-slate-400">
                      {t('{days}d', { days: policy.defaultDays })}
                    </span>
                  )}
                  <span
                    className={
                      policy.overridden
                        ? 'font-bold text-amber-800 dark:text-amber-300'
                        : 'text-slate-700 dark:text-slate-300'
                    }
                  >
                    {t('{days}d', { days: policy.effectiveDays })}
                  </span>
                  <span
                    className={`rounded px-1.5 py-0.5 font-sans text-[10px] font-semibold ${
                      policy.overridden
                        ? 'bg-amber-500/20 text-amber-800 dark:text-amber-300'
                        : 'bg-slate-200 text-slate-600 dark:bg-slate-800 dark:text-slate-400'
                    }`}
                  >
                    {policy.overridden ? t('Override') : t('Default')}
                  </span>
                </div>
              </div>
            ))}
          </div>

          <div className="flex justify-end gap-2 pt-1">
            <button
              type="button"
              disabled={pruning}
              onClick={() => setPendingPrunePayload(null)}
              className="rounded-lg border border-slate-300 px-3 py-1.5 text-xs font-medium text-slate-600 hover:bg-slate-100 disabled:opacity-50 dark:border-slate-700 dark:text-slate-300 dark:hover:bg-slate-800"
            >
              {t('Cancel')}
            </button>
            <button
              type="button"
              disabled={pruning}
              onClick={() => void handleConfirmPrune()}
              className="inline-flex items-center gap-1.5 rounded-lg bg-amber-700 px-4 py-1.5 text-xs font-semibold text-white hover:bg-amber-800 disabled:opacity-50"
            >
              <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
              {pruning ? t('Running Rollup & Prune…') : t('Confirm Rollup & Prune')}
            </button>
          </div>
        </div>
      </ModalDialog>
    </section>
  );
};
