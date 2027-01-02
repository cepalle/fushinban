// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useId, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Plus, X } from 'lucide-react';
import { api } from '../../api/client';
import type { PerfdataBatchTarget } from '../../api/enterprise';
import { queryKeys } from '../../api/queryKeys';
import { useDebouncedValue } from '../../hooks/useDebouncedValue';
import { t } from '../../i18n/i18n';
import { Field } from './Field';
import { BUTTON, ICON_BUTTON, INPUT } from './formStyles';
import { MAX_TARGETS, formatBatchTargetsInput, formatTarget, parseBatchTargets, seriesInk } from './measureSeries';

const SUGGESTIONS = 12;
const MAX_SERVICES = 500;

/** Chooses measures: a host, then one of its services, then one of its measures. */
export const MeasurePicker: React.FC<{
  targets: unknown;
  onChange: (targets: readonly PerfdataBatchTarget[] | string) => void;
}> = ({ targets: raw, onChange }) => {
  const listId = useId();
  const [host, setHost] = useState('');
  const [service, setService] = useState('');
  const [metric, setMetric] = useState('');
  const typed = useDebouncedValue(host.trim());
  const targets = parseBatchTargets(raw);

  const hosts = useQuery({
    queryKey: [...queryKeys.globalSearchHosts, 'measures', typed],
    queryFn: () => api.hostsPage({ q: typed, limit: SUGGESTIONS, sort: 'name' }),
    enabled: typed !== '',
  });
  const names = hosts.data?.items.map(({ name }) => name) ?? [];
  const chosen = names.includes(host.trim()) ? host.trim() : '';
  const services = useQuery({
    queryKey: [...queryKeys.globalSearchServices, 'measures', chosen],
    queryFn: () => api.servicesPage({ host: chosen, limit: MAX_SERVICES, sort: 'name' }),
    enabled: chosen !== '',
  });
  const metrics = useQuery({
    queryKey: queryKeys.perfdata(chosen, service, '', '24h'),
    queryFn: () => api.perfdata(chosen, service, '', '24h'),
    enabled: chosen !== '',
  });
  const measures = metrics.data?.metrics ?? [];
  const shown = measures.includes(metric) ? metric : (measures[0] ?? '');

  return (
    <div className="space-y-3">
      <Field label={t('Measures shown')} group>
        {targets.length === 0 ? (
          <p className="text-[11px] text-slate-600 dark:text-slate-400">{t('None yet.')}</p>
        ) : (
          <ul className="space-y-1">
            {targets.map((target, i) => (
              <li key={`${i}-${formatTarget(target)}`} className="flex items-center gap-2 text-[11px]">
                <span className={`h-0.5 w-4 shrink-0 rounded bg-current ${seriesInk(i)}`} aria-hidden="true" />
                <span className="min-w-0 flex-1 truncate font-mono" title={formatTarget(target)}>
                  {target.label || formatTarget(target)}
                </span>
                <button
                  type="button"
                  aria-label={t('Remove {name}', { name: formatTarget(target) })}
                  onClick={() => onChange(targets.filter((_, at) => at !== i))}
                  className={ICON_BUTTON}
                >
                  <X className="h-3.5 w-3.5" aria-hidden="true" />
                </button>
              </li>
            ))}
          </ul>
        )}
      </Field>

      {targets.length < MAX_TARGETS && (
        <form
          className="space-y-2 rounded-xl border border-slate-200 p-3 dark:border-slate-800"
          onSubmit={(e) => {
            e.preventDefault();
            if (!chosen || !shown) return;
            onChange([...targets, { host: chosen, service: service || undefined, metric: shown }]);
            setMetric('');
          }}
        >
          <Field label={t('Host')}>
            <input
              type="search"
              list={listId}
              value={host}
              autoComplete="off"
              placeholder={t('Type a few letters…')}
              onChange={(e) => {
                setHost(e.target.value);
                setService('');
                setMetric('');
              }}
              className={`${INPUT} font-mono`}
            />
            <datalist id={listId}>
              {names.map((name) => (
                <option key={name} value={name} />
              ))}
            </datalist>
          </Field>
          <Field label={t('Service')}>
            <select
              value={service}
              disabled={!chosen}
              onChange={(e) => {
                setService(e.target.value);
                setMetric('');
              }}
              className={INPUT}
            >
              <option value="">{t('Host check')}</option>
              {services.data?.items.map(({ description }) => (
                <option key={description} value={description}>{description}</option>
              ))}
            </select>
          </Field>
          <Field label={t('Measure')} hint={chosen && metrics.data && measures.length === 0 ? t('This check gives no measure.') : undefined}>
            <select value={shown} disabled={measures.length === 0} onChange={(e) => setMetric(e.target.value)} className={INPUT}>
              {measures.map((name) => (
                <option key={name} value={name}>{name}</option>
              ))}
            </select>
          </Field>
          <button type="submit" disabled={!chosen || !shown} className={`${BUTTON} w-full`}>
            <Plus className="h-3.5 w-3.5" aria-hidden="true" />
            {t('Add this measure')}
          </button>
        </form>
      )}

      <details className="text-xs">
        <summary className="cursor-pointer text-[11px] font-semibold text-slate-700 dark:text-slate-300">
          {t('Write them as text')}
        </summary>
        <div className="mt-2">
          <Field label={t('One measure per line')} hint="host/service/metric">
            <textarea
              rows={5}
              value={formatBatchTargetsInput(raw)}
              onChange={(e) => onChange(e.target.value)}
              placeholder={'web-01/HTTP/time\nweb-02/HTTP/time'}
              className={`${INPUT} font-mono text-[11px]`}
            />
          </Field>
        </div>
      </details>
    </div>
  );
};
