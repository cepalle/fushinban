// SPDX-License-Identifier: AGPL-3.0-or-later

import React, { useMemo, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  CheckCircle2,
  Clock,
  Database,
  Play,
  RefreshCw,
  ShieldAlert,
  Terminal,
  Trash2,
  UserX,
  XCircle,
} from 'lucide-react';
import { api } from '../api/client';
import type { AuthUser, RetentionPruneRequest, RetentionStats } from '../api/types';

type DurationPreset = '0.5' | '2' | '8' | '24' | 'custom';

interface CommandPreset {
  label: string;
  build: (nowSec: number) => string;
}

const rawCommandPresets: CommandPreset[] = [
  {
    label: 'Add Host Comment',
    build: (ts) => `[${ts}] ADD_HOST_COMMENT;web-01;1;admin;Maintenance note`,
  },
  {
    label: 'Force Host Check',
    build: (ts) => `[${ts}] SCHEDULE_FORCED_HOST_CHECK;web-01;${ts}`,
  },
  {
    label: 'Passive Service Result',
    build: (ts) => `[${ts}] PROCESS_SERVICE_CHECK_RESULT;web-01;HTTP Latency;0;OK - Pipe check | http_ms=19ms;200;500;0`,
  },
  {
    label: 'Acknowledge Host',
    build: (ts) => `[${ts}] ACKNOWLEDGE_HOST_PROBLEM;payment-gw-01;1;1;0;admin;Investigating via pipe`,
  },
  {
    label: 'Contact Downtime',
    build: (ts) => `[${ts}] SCHEDULE_CONTACT_DOWNTIME;oncall-sre;${ts};${ts + 3600};admin;Shift handoff`,
  },
];

function toLocalDateTimeInput(date: Date): string {
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(
    date.getMinutes(),
  )}`;
}

export const OperationsPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const canOperate = user.role === 'admin' || user.role === 'operator';
  const isAdmin = user.role === 'admin';

  // Section 1: Contact Downtimes
  const { data: contactDowntimes = [], isLoading: loadingDowntimes } = useQuery({
    queryKey: ['contact-downtimes'],
    queryFn: api.listContactDowntimes,
    refetchInterval: 5000,
  });

  const { data: cfg } = useQuery({
    queryKey: ['config'],
    queryFn: api.configObjects,
  });

  const contactSuggestions = useMemo(() => (cfg?.contacts ?? []).map((c) => c.name), [cfg]);

  const [contactName, setContactName] = useState('');
  const [durationPreset, setDurationPreset] = useState<DurationPreset>('2');
  const [customStart, setCustomStart] = useState(() => toLocalDateTimeInput(new Date()));
  const [customEnd, setCustomEnd] = useState(() => toLocalDateTimeInput(new Date(Date.now() + 2 * 3600 * 1000)));
  const [dtComment, setDtComment] = useState('');
  const [dtBusy, setDtBusy] = useState(false);
  const [cancellingId, setCancellingId] = useState<string | null>(null);
  const [dtSuccess, setDtSuccess] = useState('');
  const [dtError, setDtError] = useState('');

  // Section 2: Raw Nagios/Shinken External Command Pipe
  const [rawCommand, setRawCommand] = useState(() => rawCommandPresets[0].build(Math.floor(Date.now() / 1000)));
  const [rawBusy, setRawBusy] = useState(false);
  const [rawResult, setRawResult] = useState<{ command: string; parsed_kind: string; at: string } | null>(null);
  const [rawHistory, setRawHistory] = useState<Array<{ command: string; parsed_kind: string; at: string }>>([]);
  const [rawError, setRawError] = useState('');

  // Section 3: PostgreSQL Retention & Hourly Rollup Maintenance
  const {
    data: retentionStats,
    isLoading: loadingStats,
    error: statsError,
  } = useQuery({
    queryKey: ['maintenance-stats'],
    queryFn: api.maintenanceStats,
    refetchInterval: 15000,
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

  const handleScheduleContactDowntime = async (e: React.FormEvent) => {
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

  const handleRunRawCommand = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!canOperate) return;
    const cmd = rawCommand.trim();
    if (!cmd) {
      setRawError('Enter an external command line.');
      return;
    }
    setRawBusy(true);
    setRawError('');
    try {
      const res = await api.sendRawCommand(cmd);
      const entry = { command: cmd, parsed_kind: res.parsed_kind, at: new Date().toISOString() };
      setRawResult(entry);
      setRawHistory((prev) => [entry, ...prev].slice(0, 6));
      void qc.invalidateQueries({ queryKey: ['contact-downtimes'] });
    } catch (err) {
      setRawError(err instanceof Error ? err.message : 'External command rejected');
      setRawResult(null);
    } finally {
      setRawBusy(false);
    }
  };

  const handleRunPrune = async () => {
    if (!isAdmin) return;
    setPruning(true);
    setPruneError('');
    setPruneBanner('');
    const payload: RetentionPruneRequest = {};
    const parseOpt = (raw: string): number | undefined => {
      const trimmed = raw.trim();
      if (!trimmed) return undefined;
      const n = Number(trimmed);
      return Number.isFinite(n) && n > 0 ? Math.floor(n) : undefined;
    };
    const pDays = parseOpt(perfdataDays);
    const rDays = parseOpt(rollupDays);
    const hDays = parseOpt(historyDays);
    const nDays = parseOpt(notifDays);
    const aDays = parseOpt(auditDays);
    if (pDays !== undefined) payload.perfdata_days = pDays;
    if (rDays !== undefined) payload.hourly_rollup_days = rDays;
    if (hDays !== undefined) payload.history_days = hDays;
    if (nDays !== undefined) payload.notification_days = nDays;
    if (aDays !== undefined) payload.audit_days = aDays;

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

  const activeDowntimes = contactDowntimes.filter((d) => !d.cancelled);

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">Operations &amp; Maintenance</h1>
          <p className="text-sm text-slate-500 dark:text-slate-400">
            Contact alert silences, Nagios/Shinken external command pipe, and PostgreSQL retention maintenance.
          </p>
        </div>
        <button
          type="button"
          onClick={() => {
            void qc.invalidateQueries({ queryKey: ['contact-downtimes'] });
            void qc.invalidateQueries({ queryKey: ['maintenance-stats'] });
          }}
          className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
        >
          <RefreshCw className="h-3.5 w-3.5" /> Refresh All
        </button>
      </div>

      {/* Section 1: Contact Downtimes */}
      <section className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <UserX className="h-4 w-4 text-amber-500" />
            <h2 className="text-base font-semibold">Contact Downtimes ({activeDowntimes.length} active/scheduled)</h2>
          </div>
          {!canOperate && (
            <span className="rounded-md border border-amber-500/30 bg-amber-500/10 px-2.5 py-0.5 text-[11px] font-medium text-amber-600 dark:text-amber-300">
              Read-only ({user.role}): Operator or Admin role required to manage contact downtimes
            </span>
          )}
        </div>

        <form onSubmit={handleScheduleContactDowntime} className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-950/60 p-4 space-y-4">
          <div className="grid gap-4 md:grid-cols-3">
            <div>
              <label htmlFor="contact-dt-name" className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
                Contact Name
              </label>
              <input
                id="contact-dt-name"
                list="shinken-contacts-datalist"
                value={contactName}
                onChange={(e) => setContactName(e.target.value)}
                placeholder="oncall-sre"
                disabled={!canOperate}
                required
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-2 font-mono text-sm focus:border-sky-500 focus:outline-none disabled:opacity-60"
              />
              <datalist id="shinken-contacts-datalist">
                {contactSuggestions.map((c) => (
                  <option key={c} value={c} />
                ))}
              </datalist>
            </div>

            <div>
              <span className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">Duration</span>
              <div className="flex flex-wrap gap-1.5">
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
              <label htmlFor="contact-dt-comment" className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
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
                <label htmlFor="contact-dt-start" className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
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
                <label htmlFor="contact-dt-end" className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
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
              Silences Reactionner alert deliveries for the selected contact while preserving checks and state history.
            </div>
            <button
              type="submit"
              disabled={!canOperate || dtBusy}
              className="inline-flex items-center gap-1.5 rounded-lg bg-amber-600 px-4 py-2 text-xs font-semibold text-white hover:bg-amber-500 disabled:cursor-not-allowed disabled:opacity-50"
            >
              <Clock className="h-3.5 w-3.5" />
              {dtBusy ? 'Scheduling…' : 'Schedule Contact Downtime'}
            </button>
          </div>
        </form>

        {dtSuccess && (
          <div className="rounded-lg border border-emerald-500/35 bg-emerald-500/10 px-3 py-2 text-xs text-emerald-700 dark:text-emerald-300">
            {dtSuccess}
          </div>
        )}
        {dtError && (
          <div className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-700 dark:text-rose-300">
            {dtError}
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
                        <span className={`rounded px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase ${statusCls}`}>
                          {statusLabel}
                        </span>
                      </td>
                      <td className="px-4 py-2.5 font-mono text-[11px] tabular-nums text-slate-600 dark:text-slate-300">
                        {new Date(dt.start_time).toLocaleString()} → {new Date(dt.end_time).toLocaleString()}
                      </td>
                      <td className="px-4 py-2.5 font-mono text-slate-500">{dt.author}</td>
                      <td className="px-4 py-2.5 text-slate-700 dark:text-slate-300">{dt.comment || '—'}</td>
                      <td className="px-4 py-2.5 text-right">
                        {canOperate && !dt.cancelled && (
                          <button
                            type="button"
                            disabled={cancellingId === dt.id}
                            onClick={() => void handleCancelContactDowntime(dt.id)}
                            className="inline-flex items-center gap-1 rounded-md border border-rose-500/40 bg-rose-500/10 px-2.5 py-1 text-[11px] font-medium text-rose-600 dark:text-rose-300 hover:bg-rose-500/20 disabled:opacity-50"
                          >
                            <XCircle className="h-3 w-3" />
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

      {/* Section 2: Classic Nagios/Shinken External Command Pipe */}
      <section className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <Terminal className="h-4 w-4 text-sky-500" />
            <h2 className="text-base font-semibold">Nagios / Shinken External Command Pipe</h2>
          </div>
          <span className="font-mono text-[11px] text-slate-500">POST /api/v1/commands/raw</span>
        </div>

        <div className="flex flex-wrap gap-2">
          {rawCommandPresets.map((preset) => (
            <button
              key={preset.label}
              type="button"
              onClick={() => {
                setRawCommand(preset.build(Math.floor(Date.now() / 1000)));
                setRawError('');
              }}
              className="rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-1.5 text-xs font-medium text-slate-700 dark:text-slate-200 hover:border-sky-500"
            >
              {preset.label}
            </button>
          ))}
        </div>

        <form onSubmit={handleRunRawCommand} className="space-y-3">
          <div>
            <label htmlFor="raw-command-input" className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
              External Command Line
            </label>
            <textarea
              id="raw-command-input"
              rows={2}
              value={rawCommand}
              onChange={(e) => setRawCommand(e.target.value)}
              disabled={!canOperate}
              placeholder="[1700000000] ADD_HOST_COMMENT;web-01;1;admin;Maintenance note"
              className="w-full rounded-xl border border-slate-700 bg-slate-950 p-3 font-mono text-xs text-sky-300 focus:border-sky-500 focus:outline-none disabled:opacity-60"
            />
          </div>

          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-xs text-slate-500">
              Format: <code className="font-mono">[unix_timestamp] COMMAND_NAME;arg1;arg2;...</code>
            </span>
            <button
              type="submit"
              disabled={!canOperate || rawBusy}
              className="inline-flex items-center gap-1.5 rounded-lg bg-sky-600 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-500 disabled:cursor-not-allowed disabled:opacity-50"
            >
              <Play className="h-3.5 w-3.5" />
              {rawBusy ? 'Dispatching…' : 'Execute Command'}
            </button>
          </div>
        </form>

        {rawError && (
          <div className="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 font-mono text-xs text-rose-700 dark:text-rose-300">
            {rawError}
          </div>
        )}

        {rawResult && (
          <div
            role="status"
            className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-emerald-500/35 bg-emerald-500/10 px-4 py-3 text-xs"
          >
            <div className="flex items-center gap-2 text-emerald-700 dark:text-emerald-300">
              <CheckCircle2 className="h-4 w-4 shrink-0" />
              <span>Command accepted</span>
              <span className="rounded-md border border-emerald-500/40 bg-emerald-500/20 px-2 py-0.5 font-mono text-[11px] font-bold">
                {rawResult.parsed_kind}
              </span>
            </div>
            <span className="font-mono text-[11px] text-slate-500 tabular-nums">
              {new Date(rawResult.at).toLocaleTimeString()}
            </span>
          </div>
        )}

        {rawHistory.length > 1 && (
          <div className="space-y-1.5 pt-1">
            <div className="text-[11px] font-semibold uppercase tracking-wider text-slate-500">Recent Pipe Commands</div>
            <div className="space-y-1">
              {rawHistory.map((item, idx) => (
                <div
                  key={`${item.at}-${idx}`}
                  className="flex flex-wrap items-center justify-between gap-2 rounded-lg bg-slate-50 dark:bg-slate-950/60 px-3 py-1.5 font-mono text-[11px]"
                >
                  <span className="truncate text-slate-700 dark:text-slate-300">{item.command}</span>
                  <span className="shrink-0 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] font-semibold text-sky-600 dark:text-sky-300">
                    {item.parsed_kind}
                  </span>
                </div>
              ))}
            </div>
          </div>
        )}
      </section>

      {/* Section 3: PostgreSQL Retention & Hourly Rollup Dashboard */}
      <section className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-5">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2">
            <Database className="h-4 w-4 text-emerald-500" />
            <div>
              <h2 className="text-base font-semibold">PostgreSQL Retention &amp; Hourly Rollup</h2>
              <p className="text-xs text-slate-500 dark:text-slate-400">
                Live row counts across telemetry tables, hourly downsampling buckets, and TTL pruning.
              </p>
            </div>
          </div>

          {isAdmin ? (
            <div className="flex flex-wrap items-center gap-2">
              <button
                type="button"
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
                <Trash2 className="h-3.5 w-3.5" />
                {pruning ? 'Running Rollup & Prune…' : 'Run Rollup & Prune Now'}
              </button>
            </div>
          ) : (
            <span className="inline-flex items-center gap-1.5 rounded-md border border-amber-500/30 bg-amber-500/10 px-2.5 py-1 text-[11px] font-medium text-amber-600 dark:text-amber-300">
              <ShieldAlert className="h-3.5 w-3.5" />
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
                <label htmlFor={f.id} className="mb-1 block text-[11px] font-medium text-slate-600 dark:text-slate-400">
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
          <div className="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 text-xs text-rose-700 dark:text-rose-300">
            {pruneError || (statsError instanceof Error ? statsError.message : 'Failed to load retention stats')}
          </div>
        )}

        {loadingStats && !retentionStats ? (
          <div className="py-6 text-center text-xs text-slate-400">Loading PostgreSQL retention metrics…</div>
        ) : (
          <>
            <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-5">
              {[
                { table: 'perfdata_points', label: 'Raw Perfdata', value: retentionStats?.perfdata_rows ?? 0 },
                { table: 'perfdata_hourly', label: 'Hourly Rollups', value: retentionStats?.hourly_rollup_rows ?? 0 },
                { table: 'state_history', label: 'State History', value: retentionStats?.history_rows ?? 0 },
                { table: 'notifications', label: 'Notifications', value: retentionStats?.notification_rows ?? 0 },
                { table: 'audit_log', label: 'Audit Log', value: retentionStats?.audit_rows ?? 0 },
              ].map((item) => (
                <div
                  key={item.table}
                  className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-950/60 p-4"
                >
                  <div className="font-mono text-[11px] font-semibold text-sky-600 dark:text-sky-400">{item.table}</div>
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
                  {retentionStats?.last_run_at ? new Date(retentionStats.last_run_at).toLocaleString() : 'Never'}
                </strong>
              </span>
              <span>
                Rolled Up Last Run:{' '}
                <strong className="text-sky-600 dark:text-sky-400 tabular-nums">
                  {retentionStats?.rolled_up_last_run ?? 0}
                </strong>
              </span>
              <span>
                Pruned Last Run:{' '}
                <strong className="text-emerald-600 dark:text-emerald-400 tabular-nums">
                  {retentionStats?.pruned_last_run ?? 0}
                </strong>
              </span>
            </div>
          </>
        )}
      </section>
    </div>
  );
};
