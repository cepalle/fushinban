// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useRef, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { BookOpen, CheckCircle2, ChevronDown, ChevronRight, Play, Search, Terminal } from 'lucide-react';
import { api, getErrorMessage } from '../../api/client';
import { invalidateAfterCommand, queryKeys } from '../../api/queryKeys';
import type { AuthUser } from '../../api/types';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import { filterCommandPipeCatalog } from './commandPipeCatalog';
import { type Message, msg, t } from '../../i18n/i18n';

interface SampleTargets {
  readonly host: string;
  readonly serviceHost: string;
  readonly service: string;
}

const FALLBACK_TARGETS: SampleTargets = {
  host: '<host>',
  serviceHost: '<host>',
  service: '<service>',
};

function applySampleTargets(template: string, targets: SampleTargets): string {
  if (template.includes('<service>')) {
    return template
      .replaceAll('<host>', targets.serviceHost)
      .replaceAll('<service>', targets.service);
  }
  return template.replaceAll('<host>', targets.host);
}

interface CommandPreset {
  label: Message;
  build: (nowSec: number, targets: SampleTargets) => string;
}

const rawCommandPresets: readonly CommandPreset[] = [
  {
    label: msg('Add Host Comment'),
    build: (ts, targets) => `[${ts}] ADD_HOST_COMMENT;${targets.host};1;admin;Maintenance note`,
  },
  {
    label: msg('Force Host Check'),
    build: (ts, targets) => `[${ts}] SCHEDULE_FORCED_HOST_CHECK;${targets.host};${ts}`,
  },
  {
    label: msg('Passive Service Result'),
    build: (ts, targets) =>
      `[${ts}] PROCESS_SERVICE_CHECK_RESULT;${targets.serviceHost};${targets.service};0;OK - Pipe check | latency_ms=19ms;200;500;0`,
  },
  {
    label: msg('Acknowledge Host'),
    build: (ts, targets) =>
      `[${ts}] ACKNOWLEDGE_HOST_PROBLEM;${targets.host};1;1;0;admin;Investigating via pipe`,
  },
  {
    label: msg('Contact Downtime'),
    build: (ts) =>
      `[${ts}] SCHEDULE_CONTACT_DOWNTIME;<contact>;${ts};${ts + 3600};admin;Shift handoff`,
  },
];

export const RawCommandPipeSection: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const [dateFormat] = useDateFormat();
  const canOperate = user.role === 'admin' || user.role === 'operator';

  const { data: sampleHostPage } = useQuery({
    queryKey: [...queryKeys.hosts, 'pipe-sample'] as const,
    queryFn: () => api.hostsPage({ limit: 1 }),
    enabled: canOperate,
    staleTime: 60_000,
    retry: false,
  });

  const { data: sampleServicePage } = useQuery({
    queryKey: [...queryKeys.services, 'pipe-sample'] as const,
    queryFn: () => api.servicesPage({ limit: 1 }),
    enabled: canOperate,
    staleTime: 60_000,
    retry: false,
  });

  const sampleHost = sampleHostPage?.items[0]?.name;
  const sampleService = sampleServicePage?.items[0];
  const sampleTargets = useMemo<SampleTargets>(
    () => ({
      host: sampleHost || sampleService?.host_name || FALLBACK_TARGETS.host,
      serviceHost: sampleService?.host_name || sampleHost || FALLBACK_TARGETS.serviceHost,
      service: sampleService?.description || FALLBACK_TARGETS.service,
    }),
    [sampleHost, sampleService?.host_name, sampleService?.description],
  );

  const userEditedRef = useRef(false);
  const [rawCommand, setRawCommand] = useState(
    () => rawCommandPresets[0]?.build(Math.floor(Date.now() / 1000), sampleTargets) ?? '',
  );

  useEffect(() => {
    if (userEditedRef.current) return;
    setRawCommand((prev) => {
      if (prev.includes('<service>')) {
        if (sampleTargets.service === FALLBACK_TARGETS.service) return prev;
        return prev
          .replaceAll('<host>', sampleTargets.serviceHost)
          .replaceAll('<service>', sampleTargets.service);
      }
      if (prev.includes('<host>') && sampleTargets.host !== FALLBACK_TARGETS.host) {
        return prev.replaceAll('<host>', sampleTargets.host);
      }
      return prev;
    });
  }, [sampleTargets]);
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
  const [showCatalog, setShowCatalog] = useState(false);
  const [catalogQuery, setCatalogQuery] = useState('');

  const filteredCatalog = useMemo(
    () => filterCommandPipeCatalog(catalogQuery, (entry) => t(entry.summary)),
    [catalogQuery],
  );

  const executeRawCommand = async () => {
    if (!canOperate || rawBusy) return;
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
      setRawHistory((prev) => [entry, ...prev.filter((item) => item.command !== cmd)].slice(0, 8));
      void invalidateAfterCommand(qc);
    } catch (err) {
      setRawError(getErrorMessage(err, t('External command rejected')));
      setRawResult(null);
    } finally {
      setRawBusy(false);
    }
  };

  const handleRunRawCommand = async (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    await executeRawCommand();
  };

  return (
    <section className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <Terminal className="h-4 w-4 text-sky-500" aria-hidden="true" />
          <h2 className="text-base font-semibold">{t('Nagios / Shinken External Command Pipe')}</h2>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            aria-expanded={showCatalog}
            onClick={() => setShowCatalog((v) => !v)}
            className="inline-flex h-8 items-center gap-1.5 rounded-lg border border-slate-300 px-3 text-xs font-medium hover:bg-slate-100 dark:border-slate-700 dark:hover:bg-slate-800"
          >
            <BookOpen className="h-3.5 w-3.5 text-sky-500" aria-hidden="true" />
            {t('Command Catalog')}
            {showCatalog ? (
              <ChevronDown className="h-3.5 w-3.5" aria-hidden="true" />
            ) : (
              <ChevronRight className="h-3.5 w-3.5" aria-hidden="true" />
            )}
          </button>
          <span className="font-mono text-[11px] text-slate-600 dark:text-slate-400">
            POST /api/v1/commands/raw
          </span>
        </div>
      </div>

      <div className="flex flex-wrap gap-2">
        {rawCommandPresets.map((preset) => (
          <button
            key={preset.label}
            type="button"
            onClick={() => {
              setRawCommand(preset.build(Math.floor(Date.now() / 1000), sampleTargets));
              setRawError('');
            }}
            className="rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-1.5 text-xs font-medium text-slate-700 dark:text-slate-200 hover:border-sky-500"
          >
            {t(preset.label)}
          </button>
        ))}
      </div>

      {showCatalog && (
        <div
          data-testid="command-pipe-catalog"
          className="space-y-3 rounded-xl border border-slate-200 bg-slate-50/70 p-3.5 dark:border-slate-800 dark:bg-slate-950/60"
        >
          <div className="relative max-w-sm">
            <Search
              className="pointer-events-none absolute left-2.5 top-2 h-3.5 w-3.5 text-slate-400"
              aria-hidden="true"
            />
            <input
              type="search"
              aria-label={t('Search external commands')}
              value={catalogQuery}
              onChange={(e) => setCatalogQuery(e.target.value)}
              placeholder={t('Search Nagios/Shinken command syntax…')}
              className="h-8 w-full rounded-lg border border-slate-300 bg-white pl-8 pr-3 text-xs focus:border-sky-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900"
            />
          </div>

          {filteredCatalog.length === 0 ? (
            <p className="text-xs text-slate-600 dark:text-slate-400">
              {t('No external commands match your search.')}
            </p>
          ) : (
            <div className="grid max-h-60 grid-cols-1 gap-1.5 overflow-y-auto md:grid-cols-2">
              {filteredCatalog.map((entry) => (
                <button
                  key={entry.command}
                  type="button"
                  onClick={() => {
                    setRawCommand(
                      applySampleTargets(
                        entry.buildTemplate(Math.floor(Date.now() / 1000)),
                        sampleTargets,
                      ),
                    );
                    setRawError('');
                  }}
                  className="flex flex-col items-start gap-0.5 rounded-lg border border-slate-200 bg-white p-2.5 text-left hover:border-sky-500 dark:border-slate-800 dark:bg-slate-900/80"
                >
                  <div className="flex w-full items-center justify-between gap-2">
                    <span className="truncate font-mono text-[11px] font-bold text-sky-700 dark:text-sky-400">
                      {entry.command}
                    </span>
                    <span className="shrink-0 rounded bg-slate-200 px-1.5 py-0.5 font-mono text-[10px] uppercase text-slate-700 dark:bg-slate-800 dark:text-slate-300">
                      {entry.category}
                    </span>
                  </div>
                  <span className="text-[11px] text-slate-600 dark:text-slate-300">
                    {t(entry.summary)}
                  </span>
                  <code className="w-full truncate font-mono text-[10px] text-slate-500 dark:text-slate-400">
                    {entry.syntax}
                  </code>
                </button>
              ))}
            </div>
          )}
        </div>
      )}

      <form
        onSubmit={(e) => {
          void handleRunRawCommand(e);
        }}
        className="space-y-3"
      >
        <div>
          <div className="mb-1 flex flex-wrap items-center justify-between gap-2">
            <label
              htmlFor="raw-command-input"
              className="block text-xs font-medium text-slate-600 dark:text-slate-300"
            >
              {t('External Command Line')}
            </label>
            <span className="text-[11px] text-slate-500 dark:text-slate-400">
              {t('Press Ctrl+Enter to execute')}
            </span>
          </div>
          <textarea
            id="raw-command-input"
            rows={2}
            value={rawCommand}
            onChange={(e) => {
              userEditedRef.current = true;
              setRawCommand(e.target.value);
            }}
            onKeyDown={(e) => {
              if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') {
                e.preventDefault();
                void executeRawCommand();
              }
            }}
            disabled={!canOperate}
            placeholder="[1700000000] ADD_HOST_COMMENT;web-01;1;admin;Maintenance note"
            className="w-full rounded-xl border border-slate-700 bg-slate-950 p-3 font-mono text-xs text-sky-300 focus:border-sky-500 focus:outline-none disabled:opacity-60"
          />
        </div>

        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="text-xs text-slate-600 dark:text-slate-400">
            {t('Format:')}{' '}
            <code className="font-mono">[unix_timestamp] COMMAND_NAME;arg1;arg2;...</code>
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

      {rawHistory.length > 0 && (
        <div className="space-y-1.5 pt-1">
          <div className="text-[11px] font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
            {t('Recent Pipe Commands')}
          </div>
          <div className="space-y-1">
            {rawHistory.map((item, idx) => (
              <button
                key={`${item.at}-${idx}`}
                type="button"
                title={t('Click to load into command editor')}
                onClick={() => {
                  userEditedRef.current = true;
                  setRawCommand(item.command);
                  setRawError('');
                }}
                className="flex w-full items-center justify-between gap-2 rounded-lg border border-transparent bg-slate-50 px-3 py-1.5 text-left font-mono text-[11px] hover:border-sky-500/50 dark:bg-slate-950/60"
              >
                <span className="truncate text-slate-700 dark:text-slate-300">{item.command}</span>
                <span className="shrink-0 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] font-semibold text-sky-700 tabular-nums dark:text-sky-300">
                  {item.parsed_kind} · {formatNagiosDate(item.at, dateFormat)}
                </span>
              </button>
            ))}
          </div>
        </div>
      )}
    </section>
  );
};
