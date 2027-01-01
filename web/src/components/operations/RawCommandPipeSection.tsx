// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { CheckCircle2, Play, Terminal } from 'lucide-react';
import { api, getErrorMessage } from '../../api/client';
import { invalidateAfterCommand } from '../../api/queryKeys';
import type { AuthUser } from '../../api/types';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import { type Message, msg, t } from '../../i18n/i18n';

interface CommandPreset {
  label: Message;
  build: (nowSec: number) => string;
}

const rawCommandPresets: readonly CommandPreset[] = [
  {
    label: msg('Add Host Comment'),
    build: (ts) => `[${ts}] ADD_HOST_COMMENT;web-01;1;admin;Maintenance note`,
  },
  {
    label: msg('Force Host Check'),
    build: (ts) => `[${ts}] SCHEDULE_FORCED_HOST_CHECK;web-01;${ts}`,
  },
  {
    label: msg('Passive Service Result'),
    build: (ts) =>
      `[${ts}] PROCESS_SERVICE_CHECK_RESULT;web-01;HTTP Latency;0;OK - Pipe check | http_ms=19ms;200;500;0`,
  },
  {
    label: msg('Acknowledge Host'),
    build: (ts) =>
      `[${ts}] ACKNOWLEDGE_HOST_PROBLEM;payment-gw-01;1;1;0;admin;Investigating via pipe`,
  },
  {
    label: msg('Contact Downtime'),
    build: (ts) =>
      `[${ts}] SCHEDULE_CONTACT_DOWNTIME;oncall-sre;${ts};${ts + 3600};admin;Shift handoff`,
  },
];

export const RawCommandPipeSection: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const [dateFormat] = useDateFormat();
  const canOperate = user.role === 'admin' || user.role === 'operator';

  const [rawCommand, setRawCommand] = useState(
    () => rawCommandPresets[0]?.build(Math.floor(Date.now() / 1000)) ?? '',
  );
  const [rawBusy, setRawBusy] = useState(false);
  const [rawResult, setRawResult] = useState<{
    command: string;
    parsed_kind: string;
    at: string;
  } | null>(null);
  const [rawHistory, setRawHistory] = useState<
    Array<{ command: string; parsed_kind: string; at: string }>
  >([]);
  const [rawError, setRawError] = useState('');

  const handleRunRawCommand = async (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    if (!canOperate) return;
    const cmd = rawCommand.trim();
    if (!cmd) {
      setRawError(t('Enter an external command line.'));
      return;
    }
    setRawBusy(true);
    setRawError('');
    try {
      const res = await api.sendRawCommand(cmd);
      const entry = { command: cmd, parsed_kind: res.parsed_kind, at: new Date().toISOString() };
      setRawResult(entry);
      setRawHistory((prev) => [entry, ...prev].slice(0, 6));
      void invalidateAfterCommand(qc);
    } catch (err) {
      setRawError(getErrorMessage(err, t('External command rejected')));
      setRawResult(null);
    } finally {
      setRawBusy(false);
    }
  };

  return (
    <section className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <Terminal className="h-4 w-4 text-sky-500" aria-hidden="true" />
          <h2 className="text-base font-semibold">{t('Nagios / Shinken External Command Pipe')}</h2>
        </div>
        <span className="font-mono text-[11px] text-slate-600 dark:text-slate-400">POST /api/v1/commands/raw</span>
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
            {t(preset.label)}
          </button>
        ))}
      </div>

      <form
        onSubmit={(e) => {
          void handleRunRawCommand(e);
        }}
        className="space-y-3"
      >
        <div>
          <label
            htmlFor="raw-command-input"
            className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
          >
            {t('External Command Line')}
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
          <span className="text-xs text-slate-600 dark:text-slate-400">
            {t('Format:')}{' '}<code className="font-mono">[unix_timestamp] COMMAND_NAME;arg1;arg2;...</code>
          </span>
          <button
            type="submit"
            disabled={!canOperate || rawBusy}
            className="inline-flex items-center gap-1.5 rounded-lg bg-sky-700 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-800 disabled:cursor-not-allowed disabled:opacity-50"
          >
            <Play className="h-3.5 w-3.5" aria-hidden="true" />
            {rawBusy ? t('Dispatching…') : t('Execute Command')}
          </button>
        </div>
      </form>

      {rawError && (
        <div
          role="alert"
          className="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 font-mono text-xs text-rose-800 dark:text-rose-300"
        >
          {rawError}
        </div>
      )}

      {rawResult && (
        <div
          role="status"
          className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-emerald-500/35 bg-emerald-500/10 px-4 py-3 text-xs"
        >
          <div className="flex items-center gap-2 text-emerald-800 dark:text-emerald-300">
            <CheckCircle2 className="h-4 w-4 shrink-0" aria-hidden="true" />
            <span>{t('Command accepted')}</span>
            <span className="rounded-md border border-emerald-500/40 bg-emerald-500/20 px-2 py-0.5 font-mono text-[11px] font-bold">
              {rawResult.parsed_kind}
            </span>
          </div>
          <span className="font-mono text-[11px] text-slate-600 dark:text-slate-400 tabular-nums">
            {formatNagiosDate(rawResult.at, dateFormat)}
          </span>
        </div>
      )}

      {rawHistory.length > 1 && (
        <div className="space-y-1.5 pt-1">
          <div className="text-[11px] font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
            {t('Recent Pipe Commands')}
          </div>
          <div className="space-y-1">
            {rawHistory.map((item, idx) => (
              <div
                key={`${item.at}-${idx}`}
                className="flex flex-wrap items-center justify-between gap-2 rounded-lg bg-slate-50 dark:bg-slate-950/60 px-3 py-1.5 font-mono text-[11px]"
              >
                <span className="truncate text-slate-700 dark:text-slate-300">{item.command}</span>
                <span className="shrink-0 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] font-semibold text-sky-700 dark:text-sky-300">
                  {item.parsed_kind}
                </span>
              </div>
            ))}
          </div>
        </div>
      )}
    </section>
  );
};
