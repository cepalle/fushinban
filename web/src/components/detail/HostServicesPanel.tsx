// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useState } from 'react';
import { Link } from 'react-router-dom';
import { Check, PanelRightOpen, RefreshCw, Search, X } from 'lucide-react';
import { serviceHasProblem, serviceStateName, type ServiceStatus } from '../../api/types';
import { explorePath } from '../../explore/selection';
import { msg, t, type Message } from '../../i18n/i18n';
import { formatCount } from '../../utils/numberFormat';
import { InspectLink } from '../inspector/InspectLink';
import { inspectObject } from '../inspector/inspectTarget';
import { ObjectFlagPills, StateBadge } from '../StateBadge';
import {
  HOST_SERVICE_FILTERS,
  countHostServices,
  filterHostServices,
  type HostServiceFilter,
} from './detailWorkbenchPure';

/** A host may have thousands of services: its page shows those that matter most. */
const SHOWN_SERVICES = 50;

const FILTER_LABELS: Readonly<Record<HostServiceFilter, Message | 'OK'>> = {
  all: msg('All'),
  problems: msg('Problems'),
  ok: 'OK',
};

interface HostServicesPanelProps {
  readonly hostName: string;
  readonly services: readonly ServiceStatus[];
  readonly canOperate: boolean;
  readonly recheckingService: string | null;
  readonly onRecheckService: (service: ServiceStatus) => void;
  readonly onAckService: (service: ServiceStatus) => void;
}

export const HostServicesPanel: React.FC<HostServicesPanelProps> = ({
  hostName,
  services,
  canOperate,
  recheckingService,
  onRecheckService,
  onAckService,
}) => {
  const [query, setQuery] = useState('');
  const [stateFilter, setStateFilter] = useState<HostServiceFilter>('all');

  useEffect(() => {
    setQuery('');
    setStateFilter('all');
  }, [hostName]);

  const counts = useMemo(() => countHostServices(services), [services]);
  const filtered = useMemo(
    () => filterHostServices(services, stateFilter, query),
    [services, stateFilter, query],
  );
  const visible = filtered.slice(0, SHOWN_SERVICES);

  return (
    <div
      data-testid="host-services-panel"
      className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h2 className="text-base font-semibold">
          {t('Services ({count})', { count: services.length })}
        </h2>
        {services.length > 0 && (
          <div
            role="group"
            aria-label={t('Filter host services by state')}
            className="inline-flex items-center rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-100/80 dark:bg-slate-950 p-0.5"
          >
            {HOST_SERVICE_FILTERS.map((key) => {
              const active = stateFilter === key;
              const rawLabel = FILTER_LABELS[key];
              const label = rawLabel === 'OK' ? 'OK' : t(rawLabel);
              const count = counts[key];
              return (
                <button
                  key={key}
                  type="button"
                  aria-pressed={active}
                  onClick={() => setStateFilter(key)}
                  className={`inline-flex items-center gap-1 rounded-md px-2 py-0.5 text-[11px] font-medium transition-colors ${
                    active
                      ? 'bg-white text-slate-900 shadow-xs dark:bg-slate-800 dark:text-white'
                      : 'text-slate-600 hover:text-slate-900 dark:text-slate-400 dark:hover:text-slate-200'
                  }`}
                >
                  <span>{label}</span>
                  <span className="font-mono text-[10px] tabular-nums opacity-75">{count}</span>
                </button>
              );
            })}
          </div>
        )}
      </div>

      {services.length > 0 && (
        <div className="relative">
          <Search
            className="pointer-events-none absolute left-2.5 top-2 h-3.5 w-3.5 text-slate-400"
            aria-hidden="true"
          />
          <input
            type="text"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            aria-label={t('Filter host services')}
            placeholder={t('Filter services by name or output…')}
            className="h-8 w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950/70 pl-8 pr-8 font-mono text-xs placeholder:font-sans focus:border-sky-500 focus:outline-none"
          />
          {query && (
            <button
              type="button"
              onClick={() => setQuery('')}
              aria-label={t('Clear service search')}
              className="absolute right-2 top-1.5 rounded p-0.5 text-slate-400 hover:bg-slate-200 hover:text-slate-700 dark:hover:bg-slate-800 dark:hover:text-slate-200"
            >
              <X className="h-3.5 w-3.5" aria-hidden="true" />
            </button>
          )}
        </div>
      )}

      {services.length === 0 ? (
        <p className="text-xs text-slate-600 dark:text-slate-400">
          {t('No service is defined on this host.')}
        </p>
      ) : visible.length === 0 ? (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-dashed border-slate-300 dark:border-slate-800 px-3 py-4 text-xs text-slate-600 dark:text-slate-400">
          <span>{t('No services match current filters.')}</span>
          <button
            type="button"
            onClick={() => {
              setQuery('');
              setStateFilter('all');
            }}
            className="rounded-md border border-slate-300 dark:border-slate-700 px-2.5 py-1 text-[11px] font-medium text-sky-700 hover:bg-slate-100 dark:text-sky-400 dark:hover:bg-slate-800"
          >
            {t('Clear filters')}
          </button>
        </div>
      ) : (
        <div className="divide-y divide-slate-200 dark:divide-slate-800">
          {visible.map((s) => {
            const hasProblem = serviceHasProblem(s.state);
            const isRechecking = recheckingService === s.description;
            return (
              <div
                key={s.description}
                className="group flex items-center justify-between gap-3 py-2.5"
              >
                <div className="min-w-0 flex-1 space-y-0.5">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <Link
                      to={`/services/${encodeURIComponent(s.host_name)}/${encodeURIComponent(s.description)}`}
                      className="font-mono text-xs font-semibold text-sky-700 dark:text-sky-400 hover:underline"
                    >
                      {s.description}
                    </Link>
                    <ObjectFlagPills
                      acknowledged={s.acknowledged}
                      inDowntime={s.in_downtime}
                      flapping={s.flapping}
                      checksDisabled={!s.active_checks_enabled}
                      notificationsDisabled={!s.notifications_enabled}
                    />
                  </div>
                  <div
                    title={s.output}
                    className="truncate font-mono text-[11px] text-slate-600 dark:text-slate-400"
                  >
                    {s.output}
                  </div>
                </div>

                <div className="flex shrink-0 items-center gap-1.5">
                  {canOperate && (
                    <div className="flex items-center gap-1 opacity-100 transition-opacity sm:opacity-0 sm:group-hover:opacity-100 sm:group-focus-within:opacity-100">
                      <button
                        type="button"
                        disabled={isRechecking}
                        onClick={() => onRecheckService(s)}
                        aria-label={t('Recheck {service}', { service: s.description })}
                        title={t('Force Check')}
                        className="inline-flex items-center gap-1 rounded-md border border-slate-300 dark:border-slate-700 px-2 py-0.5 text-[11px] font-medium text-slate-700 dark:text-slate-200 transition-colors hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
                      >
                        <RefreshCw
                          className={`h-3 w-3 ${isRechecking ? 'animate-spin' : ''}`}
                          aria-hidden="true"
                        />
                        {t('Recheck')}
                      </button>
                      {hasProblem && (
                        <button
                          type="button"
                          onClick={() => onAckService(s)}
                          aria-label={t('Acknowledge {service}', { service: s.description })}
                          title={t('Ack')}
                          className="inline-flex items-center gap-1 rounded-md border border-sky-500/40 bg-sky-500/10 px-2 py-0.5 text-[11px] font-medium text-sky-700 dark:text-sky-300 transition-colors hover:bg-sky-500/20"
                        >
                          <Check className="h-3 w-3" aria-hidden="true" />
                          {t('Ack')}
                        </button>
                      )}
                    </div>
                  )}
                  <InspectLink
                    target={inspectObject(s.host_name, s.description)}
                    aria-label={t('Inspect {name}', { name: s.description })}
                    title={t('Open in inspector')}
                    className="rounded-md p-1 text-slate-500 transition-colors hover:bg-slate-100 hover:text-sky-700 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-sky-400"
                  >
                    <PanelRightOpen className="h-3.5 w-3.5" aria-hidden="true" />
                  </InspectLink>
                  <StateBadge state={serviceStateName(s.state)} />
                </div>
              </div>
            );
          })}
        </div>
      )}

      {filtered.length > SHOWN_SERVICES && (
        <Link
          to={explorePath({ host: hostName }, { level: 'service' })}
          className="mt-3 block text-xs font-semibold text-sky-700 hover:underline dark:text-sky-400"
        >
          {t('{shown} of {total} shown: see them all', {
            shown: formatCount(SHOWN_SERVICES),
            total: formatCount(filtered.length),
          })}
        </Link>
      )}
    </div>
  );
};
