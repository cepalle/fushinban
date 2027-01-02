// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import { useInRouterContext } from 'react-router-dom';
import {
  ArrowDown,
  ArrowUp,
  ArrowUpDown,
  BookOpen,
  ChevronDown,
  ChevronRight,
  Clock,
  Download,
  FileJson,
  Play,
  Search,
  Trash2,
} from 'lucide-react';
import { api, getErrorMessage } from '../api/client';
import type { LivestatusResult } from '../api/types';
import { HelpLink } from '../components/HelpLink';
import { InspectLink } from '../components/inspector/InspectLink';
import { useVirtualList } from '../hooks/useVirtualList';
import { downloadCsvFile, downloadTextFile } from '../utils/bulkActions';
import { formatNagiosDate, useDateFormat } from '../utils/dateFormat';
import {
  LQL_HISTORY_STORAGE_KEY,
  LQL_SCHEMA_TABLES,
  buildLivestatusCsv,
  buildLivestatusJson,
  detectLqlTable,
  detectRowInspectTarget,
  filterAndSortLivestatusRows,
  formatLivestatusCell,
  insertLqlSnippet,
  parseLqlHistoryJson,
  pushLqlHistory,
  toggleLivestatusSort,
  type LivestatusHistoryEntry,
  type LivestatusSortState,
} from '../utils/livestatusWorkbench';
import { msg, t } from '../i18n/i18n';

const presets = [
  {
    label: msg('Root Problem Hosts'),
    query:
      'GET hosts\nColumns: name state_name effective_business_impact realm output\nFilter: is_problem = 1',
  },
  {
    label: msg('Critical / Warning Services'),
    query:
      'GET services\nColumns: host_name description state_name effective_business_impact output\nFilter: state != 0',
  },
  {
    label: msg('BP Rule Services'),
    query: 'GET services\nColumns: host_name description state_name bp_rule output\nFilter: bp_rule != ',
  },
  {
    label: msg('Stats by Service State'),
    query: 'GET services\nStats: state = 0\nStats: state = 1\nStats: state = 2',
  },
  { label: msg('Cluster Status'), query: 'GET status' },
] as const;

function readStoredLqlHistory(): LivestatusHistoryEntry[] {
  try {
    return parseLqlHistoryJson(localStorage.getItem(LQL_HISTORY_STORAGE_KEY));
  } catch {
    return [];
  }
}

function writeStoredLqlHistory(entries: readonly LivestatusHistoryEntry[]): void {
  try {
    localStorage.setItem(LQL_HISTORY_STORAGE_KEY, JSON.stringify(entries));
  } catch {
    // ignore storage quota errors
  }
}

export const LivestatusPage: React.FC = () => {
  const inRouter = useInRouterContext();
  const [dateFormat] = useDateFormat();
  const [query, setQuery] = useState<string>(presets[0].query);
  const [lastExecutedQuery, setLastExecutedQuery] = useState<string>(presets[0].query);
  const [result, setResult] = useState<LivestatusResult | null>(null);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [showJSON, setShowJSON] = useState(false);
  const [showSchema, setShowSchema] = useState(false);
  const [showHistory, setShowHistory] = useState(false);
  const [history, setHistory] = useState<LivestatusHistoryEntry[]>(readStoredLqlHistory);
  const [resultFilter, setResultFilter] = useState('');
  const [sortState, setSortState] = useState<LivestatusSortState | null>(null);

  const activeTable = useMemo(() => detectLqlTable(query), [query]);
  const activeSchema = useMemo(
    () =>
      LQL_SCHEMA_TABLES.find((entry) => entry.table === activeTable) ??
      LQL_SCHEMA_TABLES[0],
    [activeTable],
  );

  const displayedRows = useMemo(
    () => filterAndSortLivestatusRows(result?.rows ?? [], resultFilter, sortState),
    [result?.rows, resultFilter, sortState],
  );

  const { scrollRef, virtualItems, paddingTop, paddingBottom } = useVirtualList({
    count: displayedRows.length,
    estimateSize: 36,
    overscan: 10,
  });

  const run = async (q = query) => {
    setError('');
    setBusy(true);
    try {
      const res = await api.livestatus(q);
      setResult(res);
      setLastExecutedQuery(q);
      setResultFilter('');
      setSortState(null);
      const nowIso = new Date().toISOString();
      setHistory((prev) => {
        const next = pushLqlHistory(prev, {
          id: `${nowIso}-${res.count}`,
          query: q,
          ranAt: nowIso,
          count: res.count,
          durationMs: res.duration_ms,
        });
        writeStoredLqlHistory(next);
        return next;
      });
    } catch (err) {
      setError(getErrorMessage(err, t('Query failed')));
      setResult(null);
    } finally {
      setBusy(false);
    }
  };

  const clearHistory = () => {
    setHistory([]);
    writeStoredLqlHistory([]);
  };

  const totalRows = result?.rows.length ?? 0;

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <div className="flex items-center gap-2">
            <h1 className="text-2xl font-bold tracking-tight">{t('Livestatus Query Console')}</h1>
            <HelpLink
              page="integrations"
              anchor={{ en: 'livestatus', fr: 'livestatus' }}
              topic={t('Livestatus Query Console')}
            />
          </div>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t('Run live Nagios/Shinken Livestatus queries against the cluster state store.')}
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            aria-expanded={showSchema}
            onClick={() => setShowSchema((v) => !v)}
            className="inline-flex h-8 items-center gap-1.5 rounded-lg border border-slate-300 bg-white px-3 text-xs font-medium hover:bg-slate-100 dark:border-slate-700 dark:bg-slate-900 dark:hover:bg-slate-800"
          >
            <BookOpen className="h-3.5 w-3.5 text-sky-500" aria-hidden="true" />
            {t('LQL Schema Assist')}
            {showSchema ? (
              <ChevronDown className="h-3.5 w-3.5" aria-hidden="true" />
            ) : (
              <ChevronRight className="h-3.5 w-3.5" aria-hidden="true" />
            )}
          </button>

          <button
            type="button"
            aria-expanded={showHistory}
            onClick={() => setShowHistory((v) => !v)}
            className="inline-flex h-8 items-center gap-1.5 rounded-lg border border-slate-300 bg-white px-3 text-xs font-medium hover:bg-slate-100 dark:border-slate-700 dark:bg-slate-900 dark:hover:bg-slate-800"
          >
            <Clock className="h-3.5 w-3.5 text-sky-500" aria-hidden="true" />
            {t('Query History ({count})', { count: history.length })}
          </button>
        </div>
      </div>

      <div className="flex flex-wrap gap-2">
        {presets.map((p) => (
          <button
            key={p.label}
            type="button"
            onClick={() => {
              setQuery(p.query);
              void run(p.query);
            }}
            className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-1.5 text-xs font-medium hover:border-sky-500"
          >
            {t(p.label)}
          </button>
        ))}
      </div>

      {showSchema && activeSchema && (
        <div
          data-testid="lql-schema-assist"
          className="rounded-2xl border border-slate-200 bg-white p-4 space-y-3 dark:border-slate-800 dark:bg-slate-900/70"
        >
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="text-[11px] font-semibold uppercase tracking-wider text-slate-500 dark:text-slate-400">
              {t('Tables:')}
            </span>
            {LQL_SCHEMA_TABLES.map((tbl) => (
              <button
                key={tbl.table}
                type="button"
                aria-pressed={tbl.table === activeSchema.table}
                onClick={() => setQuery((prev) => insertLqlSnippet(prev, tbl.table, 'replace_get'))}
                className={`rounded-md px-2.5 py-1 font-mono text-xs transition-colors ${
                  tbl.table === activeSchema.table
                    ? 'bg-sky-700 text-white'
                    : 'bg-slate-100 text-slate-700 hover:bg-slate-200 dark:bg-slate-800 dark:text-slate-300 dark:hover:bg-slate-700'
                }`}
              >
                GET {tbl.table}
              </button>
            ))}
          </div>

          <div className="space-y-1.5">
            <div className="text-[11px] font-semibold uppercase tracking-wider text-slate-500 dark:text-slate-400">
              {t('Columns (click to append):')}
            </div>
            <div className="flex flex-wrap gap-1.5">
              {activeSchema.columns.map((col) => (
                <button
                  key={col}
                  type="button"
                  onClick={() => setQuery((prev) => insertLqlSnippet(prev, col, 'append_column'))}
                  className="rounded border border-slate-300 bg-slate-50 px-2 py-0.5 font-mono text-[11px] text-slate-700 hover:border-sky-500 hover:text-sky-700 dark:border-slate-700 dark:bg-slate-950 dark:text-slate-300 dark:hover:text-sky-300"
                >
                  +{col}
                </button>
              ))}
            </div>
          </div>

          {activeSchema.snippets.length > 0 && (
            <div className="space-y-1.5">
              <div className="text-[11px] font-semibold uppercase tracking-wider text-slate-500 dark:text-slate-400">
                {t('Snippets (Filter / Stats):')}
              </div>
              <div className="flex flex-wrap gap-1.5">
                {activeSchema.snippets.map((snippet) => (
                  <button
                    key={snippet}
                    type="button"
                    onClick={() => setQuery((prev) => insertLqlSnippet(prev, snippet, 'append_line'))}
                    className="rounded border border-sky-500/30 bg-sky-500/5 px-2 py-0.5 font-mono text-[11px] text-sky-800 hover:bg-sky-500/15 dark:text-sky-300"
                  >
                    {snippet}
                  </button>
                ))}
              </div>
            </div>
          )}
        </div>
      )}

      {showHistory && (
        <div
          data-testid="lql-query-history"
          className="rounded-2xl border border-slate-200 bg-white p-4 space-y-2.5 dark:border-slate-800 dark:bg-slate-900/70"
        >
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-semibold text-slate-700 dark:text-slate-200">
              {t('Recent LQL Queries')}
            </span>
            {history.length > 0 && (
              <button
                type="button"
                onClick={clearHistory}
                className="inline-flex items-center gap-1 text-xs font-medium text-rose-700 hover:underline dark:text-rose-400"
              >
                <Trash2 className="h-3 w-3" aria-hidden="true" />
                {t('Clear history')}
              </button>
            )}
          </div>
          {history.length === 0 ? (
            <p className="text-xs text-slate-600 dark:text-slate-400">
              {t('No recent queries yet. Run a query to record it here.')}
            </p>
          ) : (
            <div className="max-h-56 space-y-1.5 overflow-y-auto">
              {history.map((item) => (
                <button
                  key={item.id}
                  type="button"
                  onClick={() => setQuery(item.query)}
                  className="flex w-full items-center justify-between gap-3 rounded-lg border border-slate-200 bg-slate-50 px-3 py-2 text-left hover:border-sky-500 dark:border-slate-800 dark:bg-slate-950/60"
                >
                  <span className="truncate font-mono text-[11px] text-slate-800 dark:text-slate-200">
                    {item.query.replace(/\s+/g, ' ')}
                  </span>
                  <span className="shrink-0 font-mono text-[10px] text-slate-500 tabular-nums dark:text-slate-400">
                    {t('{count} rows · {ms}ms', {
                      count: item.count,
                      ms: item.durationMs.toFixed(1),
                    })}{' '}
                    · {formatNagiosDate(item.ranAt, dateFormat)}
                  </span>
                </button>
              ))}
            </div>
          )}
        </div>
      )}

      <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4 space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <label htmlFor="livestatus-query" className="block text-xs font-medium text-slate-600 dark:text-slate-300">
            {t('Livestatus Query')}
          </label>
          <span className="text-[11px] text-slate-500 dark:text-slate-400">
            {t('Press Ctrl+Enter to execute')}
          </span>
        </div>
        <textarea
          id="livestatus-query"
          rows={5}
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          onKeyDown={(e) => {
            if ((e.ctrlKey || e.metaKey) && e.key === 'Enter' && !busy) {
              e.preventDefault();
              void run();
            }
          }}
          className="w-full rounded-xl border border-slate-700 bg-slate-950 p-3 font-mono text-xs text-sky-300 focus:border-sky-500 focus:outline-none"
        />
        <div className="flex flex-wrap items-center justify-between gap-2">
          <button
            type="button"
            disabled={busy}
            onClick={() => void run()}
            className="inline-flex items-center gap-1.5 rounded-lg bg-sky-700 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
          >
            <Play className="h-3.5 w-3.5" aria-hidden="true" />{' '}
            {busy ? t('Running…') : t('Execute Query')}
          </button>
          {result && (
            <div className="flex flex-wrap items-center gap-3 font-mono text-xs text-slate-600 dark:text-slate-400 tabular-nums">
              <span>
                {t('{count} row(s) in {ms}ms', { count: result.count, ms: result.duration_ms.toFixed(2) })}
              </span>
              <button
                type="button"
                disabled={displayedRows.length === 0}
                onClick={() =>
                  downloadCsvFile(
                    `fushinban-lql-${detectLqlTable(lastExecutedQuery)}.csv`,
                    buildLivestatusCsv(result.columns, displayedRows),
                  )
                }
                className="inline-flex items-center gap-1 rounded-lg border border-slate-300 px-2.5 py-1 font-sans font-medium text-slate-700 hover:bg-slate-100 disabled:opacity-40 dark:border-slate-700 dark:text-slate-200 dark:hover:bg-slate-800"
              >
                <Download className="h-3.5 w-3.5" aria-hidden="true" />
                {t('Export CSV')}
              </button>
              <button
                type="button"
                disabled={displayedRows.length === 0}
                onClick={() =>
                  downloadTextFile(
                    `fushinban-lql-${detectLqlTable(lastExecutedQuery)}.json`,
                    buildLivestatusJson(result.columns, displayedRows),
                    'application/json;charset=utf-8',
                  )
                }
                className="inline-flex items-center gap-1 rounded-lg border border-slate-300 px-2.5 py-1 font-sans font-medium text-slate-700 hover:bg-slate-100 disabled:opacity-40 dark:border-slate-700 dark:text-slate-200 dark:hover:bg-slate-800"
              >
                <FileJson className="h-3.5 w-3.5" aria-hidden="true" />
                {t('Export JSON')}
              </button>
              <button
                type="button"
                onClick={() => setShowJSON((v) => !v)}
                className="font-sans text-sky-700 dark:text-sky-400 hover:underline"
              >
                {showJSON ? t('Table view') : t('JSON view')}
              </button>
            </div>
          )}
        </div>
      </div>

      {error && (
        <div
          role="alert"
          className="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-3 font-mono text-xs text-rose-800 dark:text-rose-300"
        >
          {error}
        </div>
      )}

      {result && !showJSON && (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="relative w-full max-w-xs">
            <Search
              className="pointer-events-none absolute left-2.5 top-2 h-3.5 w-3.5 text-slate-400"
              aria-hidden="true"
            />
            <input
              type="search"
              aria-label={t('Filter query results')}
              value={resultFilter}
              onChange={(e) => setResultFilter(e.target.value)}
              placeholder={t('Filter returned rows…')}
              className="h-8 w-full rounded-lg border border-slate-300 bg-white pl-8 pr-3 text-xs focus:border-sky-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900"
            />
          </div>
          {resultFilter.trim() !== '' && (
            <span className="font-mono text-xs text-slate-600 tabular-nums dark:text-slate-400">
              {t('Showing {shown} of {total} rows', {
                shown: displayedRows.length,
                total: totalRows,
              })}
            </span>
          )}
        </div>
      )}

      {result &&
        (showJSON ? (
          <pre
            tabIndex={0}
            className="max-h-[70vh] overflow-auto rounded-2xl border border-slate-800 bg-slate-950 p-4 font-mono text-xs text-emerald-300 md:max-h-none md:h-[calc(100vh-20rem)] md:min-h-[24rem]"
          >
            {JSON.stringify(result, null, 2)}
          </pre>
        ) : (
          <div
            ref={scrollRef}
            data-testid="livestatus-virtual-scroll"
            tabIndex={0}
            className="max-h-[70vh] overflow-auto rounded-2xl border border-slate-200 bg-white dark:border-slate-800 dark:bg-slate-900/70 md:max-h-none md:h-[calc(100vh-22rem)] md:min-h-[24rem]"
          >
            <table
              className="w-full table-fixed text-left text-xs font-mono"
              style={{ minWidth: `${result.columns.length * 110}px` }}
            >
              <colgroup>
                {result.columns.map((c) => (
                  <col
                    key={c}
                    style={{ width: `${Math.max(10, Math.floor(100 / Math.max(result.columns.length, 1)))}%` }}
                  />
                ))}
              </colgroup>
              <thead className="sticky top-0 z-10 border-b border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 text-[11px] uppercase tracking-wider text-slate-600 dark:text-slate-400">
                <tr>
                  {result.columns.map((c, ci) => {
                    const isSorted = sortState?.columnIndex === ci;
                    const ariaSort = isSorted
                      ? sortState.direction === 'asc'
                        ? 'ascending'
                        : 'descending'
                      : 'none';
                    return (
                      <th key={c} aria-sort={ariaSort} className="px-4 py-2.5 truncate">
                        <button
                          type="button"
                          onClick={() => setSortState((prev) => toggleLivestatusSort(prev, ci))}
                          className="inline-flex max-w-full items-center gap-1 uppercase tracking-wider hover:text-slate-900 dark:hover:text-slate-100"
                        >
                          <span className="truncate">{c}</span>
                          {isSorted ? (
                            sortState.direction === 'asc' ? (
                              <ArrowUp className="h-3 w-3 shrink-0 text-sky-500" aria-hidden="true" />
                            ) : (
                              <ArrowDown className="h-3 w-3 shrink-0 text-sky-500" aria-hidden="true" />
                            )
                          ) : (
                            <ArrowUpDown className="h-3 w-3 shrink-0 opacity-40" aria-hidden="true" />
                          )}
                        </button>
                      </th>
                    );
                  })}
                </tr>
              </thead>
              <tbody>
                {paddingTop > 0 && (
                  <tr aria-hidden="true">
                    <td
                      colSpan={Math.max(result.columns.length, 1)}
                      style={{ height: `${paddingTop}px`, padding: 0 }}
                    />
                  </tr>
                )}
                {virtualItems.map((vItem) => {
                  const row = displayedRows[vItem.index];
                  if (!row) return null;
                  return (
                    <tr
                      key={vItem.index}
                      className="border-b border-slate-200 dark:border-slate-800/70 hover:bg-slate-50 dark:hover:bg-slate-800/40"
                    >
                      {row.map((cell, ci) => {
                        const text = formatLivestatusCell(cell);
                        const inspectTarget = inRouter
                          ? detectRowInspectTarget(result.columns, row, ci, lastExecutedQuery)
                          : null;
                        return (
                          <td
                            key={ci}
                            title={text === '—' ? undefined : text}
                            className="px-4 py-2 truncate text-slate-700 dark:text-slate-300"
                          >
                            {inspectTarget ? (
                              <InspectLink
                                target={inspectTarget}
                                className="font-semibold text-sky-700 hover:underline dark:text-sky-400"
                              >
                                {text}
                              </InspectLink>
                            ) : (
                              text
                            )}
                          </td>
                        );
                      })}
                    </tr>
                  );
                })}
                {paddingBottom > 0 && (
                  <tr aria-hidden="true">
                    <td
                      colSpan={Math.max(result.columns.length, 1)}
                      style={{ height: `${paddingBottom}px`, padding: 0 }}
                    />
                  </tr>
                )}
              </tbody>
            </table>
          </div>
        ))}
    </div>
  );
};
