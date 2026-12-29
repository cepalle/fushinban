// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Database, ShieldAlert, Trash2 } from 'lucide-react';
import { api } from '../../api/client';
import { useFallbackRefetchInterval } from '../../api/sse';
import type { AuthUser, RetentionPruneRequest, RetentionStats } from '../../api/types';

export const RetentionMaintenanceSection: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const isAdmin = user.role === 'admin';
  const refetchInterval = useFallbackRefetchInterval(30_000);

  const {
    data: retentionStats,
    isLoading: loadingStats,
    error: statsError,
  } = useQuery({
    queryKey: ['maintenance-stats'],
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
  const [pruneBanner, setPruneBanner] = useState('');
  const [pruneError, setPruneError] = useState('');

  const handleRunPrune = async () => {
    if (!isAdmin) return;
    setPruneError('');
    setPruneBanner('');
    const payload: RetentionPruneRequest = {};
    const invalidFields: string[] = [];
    const parseOpt = (raw: string, label: string): number | undefined => {
      const trimmed = raw.trim();
      if (!trimmed) return undefined;
      if (!/^\d+$/.test(trimmed)) {
        invalidFields.push(label);
        return undefined;
      }
      const n = Number(trimmed);
      if (!Number.isSafeInteger(n) || n <= 0) {
        invalidFields.push(label);
        return undefined;
      }
      return n;
    };
    const pDays = parseOpt(perfdataDays, 'Perfdata Days');
    const rDays = parseOpt(rollupDays, 'Hourly Rollup Days');
    const hDays = parseOpt(historyDays, 'State History Days');
    const nDays = parseOpt(notifDays, 'Notification Days');
    const aDays = parseOpt(auditDays, 'Audit Log Days');
    if (invalidFields.length > 0) {
      setPruneError(
        `TTL overrides must be positive whole numbers (invalid: ${invalidFields.join(', ')}).`,
      );
      return;
    }
    if (pDays !== undefined) payload.perfdata_days = pDays;
    if (rDays !== undefined) payload.hourly_rollup_days = rDays;
    if (hDays !== undefined) payload.history_days = hDays;
    if (nDays !== undefined) payload.notification_days = nDays;
    if (aDays !== undefined) payload.audit_days = aDays;

    setPruning(true);
    try {
      const updated: RetentionStats = await api.runMaintenancePrune(payload);
      qc.setQueryData(['maintenance-stats'], updated);
      setPruneBanner(
        `Maintenance complete · rolled up ${updated.rolled_up_last_run} hourly bucket(s), pruned ${updated.pruned_last_run} expired row(s).`,
      );
    } catch (err) {
      setPruneError(err instanceof Error ? err.message : 'Maintenance prune failed');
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
            <h2 className="text-base font-semibold">SQL Storage Retention &amp; Hourly Rollup</h2>
            <p className="text-xs text-slate-500 dark:text-slate-400">
              Live row counts across telemetry tables, hourly downsampling buckets, and TTL pruning.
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
              {showPolicyOverrides ? 'Hide TTL Overrides' : 'TTL Overrides'}
            </button>
            <button
              type="button"
              disabled={pruning}
              onClick={() => void handleRunPrune()}
              className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-600 px-4 py-2 text-xs font-semibold text-white hover:bg-emerald-500 disabled:opacity-50"
            >
              <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
              {pruning ? 'Running Rollup & Prune…' : 'Run Rollup & Prune Now'}
            </button>
          </div>
        ) : (
          <span className="inline-flex items-center gap-1.5 rounded-md border border-amber-500/30 bg-amber-500/10 px-2.5 py-1 text-[11px] font-medium text-amber-600 dark:text-amber-300">
            <ShieldAlert className="h-3.5 w-3.5" aria-hidden="true" />
            Read-only ({user.role}): Admin role required to run rollup &amp; pruning
          </span>
        )}
      </div>

      {isAdmin && showPolicyOverrides && (
        <div className="grid gap-3 rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/60 p-4 sm:grid-cols-2 lg:grid-cols-5">
          {[
            { id: 'ttl-perfdata', label: 'Perfdata Days', value: perfdataDays, set: setPerfdataDays, ph: '7' },
            { id: 'ttl-rollup', label: 'Hourly Rollup Days', value: rollupDays, set: setRollupDays, ph: '90' },
            { id: 'ttl-history', label: 'State History Days', value: historyDays, set: setHistoryDays, ph: '90' },
            { id: 'ttl-notif', label: 'Notification Days', value: notifDays, set: setNotifDays, ph: '90' },
            { id: 'ttl-audit', label: 'Audit Log Days', value: auditDays, set: setAuditDays, ph: '365' },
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
                placeholder={`default (${f.ph}d)`}
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-1.5 font-mono text-xs focus:border-sky-500 focus:outline-none"
              />
            </div>
          ))}
        </div>
      )}

      {pruneBanner && (
        <div
          role="status"
          className="rounded-xl border border-emerald-500/35 bg-emerald-500/10 px-4 py-2.5 text-xs text-emerald-700 dark:text-emerald-300"
        >
          {pruneBanner}
        </div>
      )}

      {(statsError || pruneError) && (
        <div
          role="alert"
          className="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 text-xs text-rose-700 dark:text-rose-300"
        >
          {pruneError ||
            (statsError instanceof Error ? statsError.message : 'Failed to load retention stats')}
        </div>
      )}

      {loadingStats && !retentionStats ? (
        <div className="py-6 text-center text-xs text-slate-400">
          Loading SQL storage retention metrics…
        </div>
      ) : retentionStats ? (
        <>
          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-5">
            {[
              { table: 'perfdata_points', label: 'Raw Perfdata', value: retentionStats.perfdata_rows },
              { table: 'perfdata_hourly', label: 'Hourly Rollups', value: retentionStats.hourly_rollup_rows },
              { table: 'state_history', label: 'State History', value: retentionStats.history_rows },
              { table: 'notifications', label: 'Notifications', value: retentionStats.notification_rows },
              { table: 'audit_log', label: 'Audit Log', value: retentionStats.audit_rows },
            ].map((item) => (
              <div
                key={item.table}
                className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-950/60 p-4"
              >
                <div className="font-mono text-[11px] font-semibold text-sky-600 dark:text-sky-400">
                  {item.table}
                </div>
                <div className="mt-1.5 font-mono text-2xl font-bold tabular-nums">
                  {item.value.toLocaleString()}
                </div>
                <div className="mt-0.5 text-[11px] text-slate-500">{item.label}</div>
              </div>
            ))}
          </div>

          <div className="flex flex-wrap items-center gap-4 rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-950/50 px-4 py-3 font-mono text-xs text-slate-600 dark:text-slate-300">
            <span>
              Last Run:{' '}
              <strong className="text-slate-900 dark:text-slate-100">
                {retentionStats.last_run_at
                  ? new Date(retentionStats.last_run_at).toLocaleString()
                  : 'Never'}
              </strong>
            </span>
            <span>
              Rolled Up Last Run:{' '}
              <strong className="text-sky-600 dark:text-sky-400 tabular-nums">
                {retentionStats.rolled_up_last_run}
              </strong>
            </span>
            <span>
              Pruned Last Run:{' '}
              <strong className="text-emerald-600 dark:text-emerald-400 tabular-nums">
                {retentionStats.pruned_last_run}
              </strong>
            </span>
          </div>
        </>
      ) : null}
    </section>
  );
};
