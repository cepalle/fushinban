// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { DiscoveryRun } from '../../api/types';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import { t } from '../../i18n/i18n';

export const DiscoveryScanResultsTable: React.FC<{ run: DiscoveryRun }> = ({ run }) => {
  const [dateFormat] = useDateFormat();

  return (
    <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 overflow-hidden">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-200 dark:border-slate-800 px-5 py-4">
        <div>
          <h2 className="text-base font-semibold">
            {t('Scan Results')} ·{' '}<span className="font-mono text-sky-700 dark:text-sky-400">{run.targets}</span>
          </h2>
          <div className="mt-0.5 font-mono text-[11px] text-slate-600 dark:text-slate-400">
            {[
              `run=${run.id}`,
              t('triggered by {name}', { name: run.triggered_by }),
              `ports=[${run.ports.join(', ')}]`,
              formatNagiosDate(run.started_at, dateFormat),
            ].join(' · ')}
          </div>
        </div>
        <span className="rounded-full border border-emerald-500/30 bg-emerald-500/10 px-3 py-1 font-mono text-xs font-semibold text-emerald-800 dark:text-emerald-400 tabular-nums">
          {t(run.hosts_found === 1 ? '{count} host found' : '{count} hosts found', { count: run.hosts_found })}
        </span>
      </div>

      <div tabIndex={0} className="overflow-x-auto">
        <table className="card-table w-full text-left text-xs">
          <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-600 dark:text-slate-400">
            <tr>
              <th className="px-4 py-2.5">{t('Host')}</th>
              <th className="px-4 py-2.5">IP</th>
              <th className="px-4 py-2.5">{t('Open Ports')}</th>
              <th className="px-4 py-2.5">{t('HTTP Title')}</th>
              <th className="px-4 py-2.5">{t('Matched Rules')}</th>
              <th className="px-4 py-2.5">{t('Template & Services')}</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70">
            {run.results.length === 0 ? (
              <tr>
                <td colSpan={6} className="px-4 py-8 text-center text-slate-600 dark:text-slate-400">
                  {t('No responsive hosts discovered for this run.')}
                </td>
              </tr>
            ) : (
              run.results.map((host) => (
                <tr
                  key={`${host.address}-${host.hostname}`}
                  className="hover:bg-slate-50 dark:hover:bg-slate-800/40"
                >
                  <td data-card="title" className="px-4 py-3 font-mono font-semibold text-slate-900 dark:text-slate-100">
                    {host.hostname || host.address}
                  </td>
                  <td data-label="IP" className="px-4 py-3 font-mono text-slate-600 dark:text-slate-400">
                    {host.address}
                  </td>
                  <td data-label={t('Open Ports')} className="px-4 py-3">
                    <div className="flex flex-wrap gap-1">
                      {host.open_ports.map((p) => (
                        <span
                          key={p}
                          className="rounded border border-emerald-500/30 bg-emerald-500/10 px-1.5 py-0.5 font-mono text-[11px] font-semibold text-emerald-800 dark:text-emerald-300 tabular-nums"
                        >
                          {p}
                        </span>
                      ))}
                    </div>
                  </td>
                  <td data-label={t('HTTP Title')} className="px-4 py-3 max-w-[200px] truncate text-slate-700 dark:text-slate-300">
                    {host.http_title || '—'}
                  </td>
                  <td data-label={t('Matched Rules')} className="px-4 py-3">
                    {host.matched_rules && host.matched_rules.length > 0 ? (
                      <div className="flex flex-wrap gap-1">
                        {host.matched_rules.map((rule) => (
                          <span
                            key={rule}
                            className="rounded border border-violet-500/30 bg-violet-500/10 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-violet-700 dark:text-violet-300"
                          >
                            {rule}
                          </span>
                        ))}
                      </div>
                    ) : (
                      <span className="text-slate-600 dark:text-slate-400">—</span>
                    )}
                  </td>
                  <td data-label={t('Template & Services')} className="px-4 py-3 space-y-1">
                    {host.host_template && (
                      <div>
                        <span className="rounded border border-sky-500/30 bg-sky-500/10 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-sky-700 dark:text-sky-300">
                          {t('tpl: {name}', { name: host.host_template })}
                        </span>
                      </div>
                    )}
                    {host.suggested_groups && host.suggested_groups.length > 0 && (
                      <div className="flex flex-wrap gap-1">
                        {host.suggested_groups.map((grp) => (
                          <span
                            key={grp}
                            className="rounded bg-slate-200 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px] text-slate-700 dark:text-slate-300"
                          >
                            @{grp}
                          </span>
                        ))}
                      </div>
                    )}
                    {host.suggested_services && host.suggested_services.length > 0 && (
                      <div className="flex flex-wrap gap-1">
                        {host.suggested_services.map((svc) => (
                          <span
                            key={svc}
                            className="rounded border border-amber-500/30 bg-amber-500/10 px-1.5 py-0.5 font-mono text-[10px] text-amber-800 dark:text-amber-300"
                          >
                            {svc}
                          </span>
                        ))}
                      </div>
                    )}
                    {!host.host_template &&
                      (!host.suggested_groups || host.suggested_groups.length === 0) &&
                      (!host.suggested_services || host.suggested_services.length === 0) && (
                        <span className="text-slate-600 dark:text-slate-400">—</span>
                      )}
                  </td>
                </tr>
              ))
            )}
          </tbody>
        </table>
      </div>
    </div>
  );
};
