// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { Play } from 'lucide-react';
import { api, getErrorMessage } from '../api/client';
import type { LivestatusCell, LivestatusResult } from '../api/types';
import { HelpLink } from '../components/HelpLink';
import { useVirtualList } from '../hooks/useVirtualList';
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

function formatCell(cell: LivestatusCell | undefined): string {
  if (cell === null || cell === undefined) return '—';
  if (Array.isArray(cell)) {
    return cell.length === 0 ? '[]' : cell.map((v) => (v === null ? 'null' : String(v))).join(', ');
  }
  return String(cell);
}

export const LivestatusPage: React.FC = () => {
  const [query, setQuery] = useState<string>(presets[0].query);
  const [result, setResult] = useState<LivestatusResult | null>(null);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [showJSON, setShowJSON] = useState(false);

  const rows = result?.rows ?? [];
  const { scrollRef, virtualItems, paddingTop, paddingBottom } = useVirtualList({
    count: rows.length,
    estimateSize: 36,
    overscan: 10,
  });

  const run = async (q = query) => {
    setError('');
    setBusy(true);
    try {
      setResult(await api.livestatus(q));
    } catch (err) {
      setError(getErrorMessage(err, t('Query failed')));
      setResult(null);
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="space-y-5">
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

      <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4 space-y-3">
        <label htmlFor="livestatus-query" className="block text-xs font-medium text-slate-600 dark:text-slate-300">
          {t('Livestatus Query')}
        </label>
        <textarea
          id="livestatus-query"
          rows={5}
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          className="w-full rounded-xl border border-slate-700 bg-slate-950 p-3 font-mono text-xs text-sky-300 focus:border-sky-500 focus:outline-none"
        />
        <div className="flex items-center justify-between">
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
            <div className="flex items-center gap-3 font-mono text-xs text-slate-600 dark:text-slate-400 tabular-nums">
              <span>
                {t('{count} row(s) in {ms}ms', { count: result.count, ms: result.duration_ms.toFixed(2) })}
              </span>
              <button
                type="button"
                onClick={() => setShowJSON((v) => !v)}
                className="text-sky-700 dark:text-sky-400 hover:underline"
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

      {result &&
        (showJSON ? (
          <pre tabIndex={0} className="max-h-[70vh] overflow-auto rounded-2xl border border-slate-800 bg-slate-950 p-4 font-mono text-xs text-emerald-300 md:max-h-none md:h-[calc(100vh-20rem)] md:min-h-[24rem]">
            {JSON.stringify(result, null, 2)}
          </pre>
        ) : (
          <div
            ref={scrollRef}
            data-testid="livestatus-virtual-scroll"
            tabIndex={0}
            className="max-h-[70vh] overflow-auto rounded-2xl border border-slate-200 bg-white dark:border-slate-800 dark:bg-slate-900/70 md:max-h-none md:h-[calc(100vh-20rem)] md:min-h-[24rem]"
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
                  {result.columns.map((c) => (
                    <th key={c} className="px-4 py-2.5 truncate">
                      {c}
                    </th>
                  ))}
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
                  const row = rows[vItem.index];
                  if (!row) return null;
                  return (
                    <tr
                      key={vItem.index}
                      className="border-b border-slate-200 dark:border-slate-800/70 hover:bg-slate-50 dark:hover:bg-slate-800/40"
                    >
                      {row.map((cell, ci) => (
                        <td key={ci} className="px-4 py-2 truncate text-slate-700 dark:text-slate-300">
                          {formatCell(cell)}
                        </td>
                      ))}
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
