// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Database, ShieldAlert, Trash2 } from 'lucide-react';
import { api, errorText } from '../../api/client';
import { queryKeys } from '../../api/queryKeys';
import { useFallbackRefetchInterval } from '../../api/sse';
import type { AuthUser } from '../../api/types';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import { QueryStateGuard } from '../QueryStateGuard';
import { ToastBanner, type ToastNotice } from '../ToastBanner';
import { parseRetentionOverrides } from './retentionOverrides';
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
  const [pruning, setPruning] = useState(false);
  const [notice, setNotice] = useState<ToastNotice | null>(null);

  const handleRunPrune = async () => {
    if (!isAdmin) return;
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

    setPruning(true);
    try {
      const updated = await api.runMaintenancePrune(parsed.payload);
      qc.setQueryData(queryKeys.maintenanceStats, updated);
      setNotice({
        kind: 'success',
        message: phrase('Maintenance complete · rolled up {rolledUp} hourly bucket(s), pruned {pruned} expired row(s).', { rolledUp: updated.rolled_up_last_run, pruned: updated.pruned_last_run }),
      });
    } catch (err) {
      setNotice({ kind: 'error', message: errorText(err, phrase('Maintenance prune failed')) });
    } finally {
      setPruning(false);
    }
  };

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
              disabled={pruning}
              onClick={() => void handleRunPrune()}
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
            { id: 'ttl-perfdata', label: t('Perfdata Days'), value: perfdataDays, set: setPerfdataDays, ph: '7' },
            { id: 'ttl-rollup', label: t('Hourly Rollup Days'), value: rollupDays, set: setRollupDays, ph: '90' },
            { id: 'ttl-history', label: t('State History Days'), value: historyDays, set: setHistoryDays, ph: '90' },
            { id: 'ttl-notif', label: t('Notification Days'), value: notifDays, set: setNotifDays, ph: '90' },
            { id: 'ttl-audit', label: t('Audit Log Days'), value: auditDays, set: setAuditDays, ph: '365' },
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
                placeholder={t('default ({days}d)', { days: f.ph })}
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
          {retentionStats && (
            <>
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-5">
                {[
                  { table: 'perfdata_points', label: t('Raw Perfdata'), value: retentionStats.perfdata_rows },
                  { table: 'perfdata_hourly', label: t('Hourly Rollups'), value: retentionStats.hourly_rollup_rows },
                  { table: 'state_history', label: t('State History'), value: retentionStats.history_rows },
                  { table: 'notifications', label: t('Notifications'), value: retentionStats.notification_rows },
                  { table: 'audit_log', label: t('Audit Log'), value: retentionStats.audit_rows },
                ].map((item) => (
                  <div
                    key={item.table}
                    className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-950/60 p-4"
                  >
                    <div className="font-mono text-[11px] font-semibold text-sky-700 dark:text-sky-400">
                      {item.table}
                    </div>
                    <div className="mt-1.5 font-mono text-2xl font-bold tabular-nums">
                      {item.value.toLocaleString()}
                    </div>
                    <div className="mt-0.5 text-[11px] text-slate-600 dark:text-slate-400">{item.label}</div>
                  </div>
                ))}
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
    </section>
  );
};
