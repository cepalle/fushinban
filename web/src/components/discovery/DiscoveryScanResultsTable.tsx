// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { DiscoveryRun } from '../../api/types';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import { discoveryHostKey } from '../../utils/discoveryParsers';
import { DataTable, type TableColumn } from '../DataTable';
import { t } from '../../i18n/i18n';

interface Props {
  run: DiscoveryRun;
  selectedKeys?: ReadonlySet<string>;
  onToggleHost?: (key: string) => void;
  onToggleAll?: (selectAll: boolean) => void;
}

export const DiscoveryScanResultsTable: React.FC<Props> = ({
  run,
  selectedKeys,
  onToggleHost,
  onToggleAll,
}) => {
  const [dateFormat] = useDateFormat();
  const selectable =
    selectedKeys !== undefined &&
    onToggleHost !== undefined &&
    onToggleAll !== undefined &&
    run.results.length > 0;
  const allSelected =
    selectable && run.results.every((host) => selectedKeys.has(discoveryHostKey(host)));
  const selectedCount = selectable
    ? run.results.filter((host) => selectedKeys.has(discoveryHostKey(host))).length
    : run.results.length;

  const columns: Array<TableColumn<DiscoveryRun['results'][number]> | false> = [
    selectable && {
      id: 'select',
      label: t('Select'),
      card: 'select',
      width: 'w-10',
      header: (
        <input
          type="checkbox"
          aria-label={t('Select all discovered hosts')}
          checked={allSelected}
          onChange={(e) => onToggleAll(e.target.checked)}
        />
      ),
      cell: (host) => {
        const key = discoveryHostKey(host);
        const label = host.config_host_name || host.hostname || host.address;
        return (
          <input
            type="checkbox"
            aria-label={t('Include host {name} in generated config', { name: label })}
            checked={selectedKeys.has(key)}
            onChange={() => onToggleHost(key)}
          />
        );
      },
    },
    {
      label: t('Host'),
      card: 'title',
      className: 'font-mono font-semibold text-slate-900 dark:text-slate-100',
      cell: (host) =>
        host.config_host_name && host.config_host_name !== host.hostname ? (
          <span>
            {host.hostname || host.address}{' '}
            <span className="font-normal text-[11px] text-slate-500 dark:text-slate-400">
              ({host.config_host_name})
            </span>
          </span>
        ) : (
          host.hostname || host.address
        ),
    },
    {
      label: 'IP',
      className: 'font-mono text-slate-600 dark:text-slate-400',
      cell: (host) => host.address,
    },
    {
      label: t('Open Ports'),
      cell: (host) => (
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
      ),
    },
    {
      label: t('HTTP Title'),
      className: 'max-w-[200px] truncate text-slate-700 dark:text-slate-300',
      cell: (host) => host.http_title || '—',
    },
    {
      label: t('Matched Rules'),
      cell: (host) =>
        host.matched_rules && host.matched_rules.length > 0 ? (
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
        ),
    },
    {
      label: t('Template & Services'),
      className: 'space-y-1',
      cell: (host) => (
        <>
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
        </>
      ),
    },
  ];

  return (
    <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 overflow-hidden">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-200 dark:border-slate-800 px-5 py-4">
        <div>
          <h2 className="text-base font-semibold">
            {t('Scan Results')} ·{' '}
            <span className="font-mono text-sky-700 dark:text-sky-400">{run.targets}</span>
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
        <div className="flex flex-wrap items-center gap-2">
          {selectable && (
            <span className="rounded-full border border-sky-500/30 bg-sky-500/10 px-3 py-1 font-mono text-xs font-semibold text-sky-800 dark:text-sky-300 tabular-nums">
              {t('{selected} / {total} selected', {
                selected: selectedCount,
                total: run.results.length,
              })}
            </span>
          )}
          <span className="rounded-full border border-emerald-500/30 bg-emerald-500/10 px-3 py-1 font-mono text-xs font-semibold text-emerald-800 dark:text-emerald-400 tabular-nums">
            {t(run.hosts_found === 1 ? '{count} host found' : '{count} hosts found', {
              count: run.hosts_found,
            })}
          </span>
        </div>
      </div>

      <div tabIndex={0} className="overflow-x-auto">
        <DataTable
          items={run.results}
          rowKey={(host) => discoveryHostKey(host)}
          empty={t('No responsive hosts discovered for this run.')}
          cellPadding="px-4 py-3"
          columns={columns}
        />
      </div>
    </div>
  );
};
