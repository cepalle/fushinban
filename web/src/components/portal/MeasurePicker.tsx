// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useId, useMemo, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Plus, X } from 'lucide-react';
import { api } from '../../api/client';
import type { PerfdataBatchTarget } from '../../api/enterprise';
import { queryKeys } from '../../api/queryKeys';
import { useDebouncedValue } from '../../hooks/useDebouncedValue';
import { t } from '../../i18n/i18n';
import { Field } from './Field';
import { BUTTON, ICON_BUTTON, INPUT } from './formStyles';
import {
  MAX_TARGETS,
  formatBatchTargetsInput,
  formatTarget,
  parseBatchTargets,
  seriesInk,
} from './measureSeries';

const SUGGESTIONS = 12;
const MAX_SERVICES = 500;

/** Chooses measures: a host, then one of its services, then one or more of its measures. */
export const MeasurePicker: React.FC<{
  targets: unknown;
  onChange: (targets: readonly PerfdataBatchTarget[] | string) => void;
}> = ({ targets: raw, onChange }) => {
  const hostListId = useId();
  const [host, setHost] = useState('');
  const [hostMenuOpen, setHostMenuOpen] = useState(false);
  const [hostActiveIdx, setHostActiveIdx] = useState(0);
  const [service, setService] = useState('');
  const [selectedMetrics, setSelectedMetrics] = useState<readonly string[]>([]);
  const typed = useDebouncedValue(host.trim());
  const targets = parseBatchTargets(raw);
  const remainingSlots = Math.max(0, MAX_TARGETS - targets.length);

  const hosts = useQuery({
    queryKey: [...queryKeys.globalSearchHosts, 'measures', typed],
    queryFn: () => api.hostsPage({ q: typed, limit: SUGGESTIONS, sort: 'name' }),
    enabled: typed !== '',
  });
  const names = useMemo(() => hosts.data?.items.map(({ name }) => name) ?? [], [hosts.data?.items]);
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
  const measures = useMemo(() => metrics.data?.metrics ?? [], [metrics.data?.metrics]);

  const existingKeys = useMemo(
    () => new Set(targets.map((item) => formatTarget(item))),
    [targets],
  );
  const isAlreadyAdded = (metricName: string): boolean =>
    existingKeys.has(
      formatTarget({ host: chosen, service: service || undefined, metric: metricName }),
    );

  const validSelected = useMemo(
    () => selectedMetrics.filter((m) => measures.includes(m) && !isAlreadyAdded(m)),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [selectedMetrics, measures, chosen, service, existingKeys],
  );

  const addableMeasures = useMemo(
    () => measures.filter((m) => !isAlreadyAdded(m)),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [measures, chosen, service, existingKeys],
  );

  const pickHost = (name: string) => {
    setHost(name);
    setHostMenuOpen(false);
    setHostActiveIdx(0);
    setService('');
    setSelectedMetrics([]);
  };

  const toggleMetric = (name: string) => {
    setSelectedMetrics((prev) => {
      if (prev.includes(name)) return prev.filter((m) => m !== name);
      if (prev.length >= remainingSlots) return prev;
      return [...prev, name];
    });
  };

  const safeHostIdx = names.length > 0 ? Math.min(hostActiveIdx, names.length - 1) : 0;

  return (
    <div className="space-y-3">
      <Field label={t('Measures shown')} group>
        {targets.length === 0 ? (
          <p className="text-[11px] text-slate-600 dark:text-slate-400">{t('None yet.')}</p>
        ) : (
          <ul className="space-y-1">
            {targets.map((target, i) => (
              <li key={`${i}-${formatTarget(target)}`} className="flex items-center gap-2 text-[11px]">
                <span
                  className={`h-0.5 w-4 shrink-0 rounded bg-current ${seriesInk(i)}`}
                  aria-hidden="true"
                />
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

      {remainingSlots > 0 && (
        <form
          className="space-y-2.5 rounded-xl border border-slate-200 p-3 dark:border-slate-800"
          onSubmit={(e) => {
            e.preventDefault();
            if (!chosen || validSelected.length === 0) return;
            const added: PerfdataBatchTarget[] = validSelected
              .slice(0, remainingSlots)
              .map((metric) => ({
                host: chosen,
                service: service || undefined,
                metric,
              }));
            onChange([...targets, ...added]);
            setSelectedMetrics([]);
          }}
        >
          <Field label={t('Host')}>
            <div className="relative">
              <input
                type="search"
                role="combobox"
                aria-expanded={hostMenuOpen && names.length > 0}
                aria-controls={hostListId}
                aria-autocomplete="list"
                value={host}
                autoComplete="off"
                placeholder={t('Type a few letters…')}
                onFocus={() => setHostMenuOpen(true)}
                onBlur={() => setHostMenuOpen(false)}
                onChange={(e) => {
                  setHost(e.target.value);
                  setHostMenuOpen(true);
                  setHostActiveIdx(0);
                  setService('');
                  setSelectedMetrics([]);
                }}
                onKeyDown={(e) => {
                  if (e.key === 'ArrowDown' && names.length > 0) {
                    e.preventDefault();
                    setHostMenuOpen(true);
                    setHostActiveIdx((prev) => (prev + 1) % names.length);
                  } else if (e.key === 'ArrowUp' && names.length > 0) {
                    e.preventDefault();
                    setHostMenuOpen(true);
                    setHostActiveIdx((prev) => (prev - 1 + names.length) % names.length);
                  } else if (e.key === 'Enter' && hostMenuOpen && names[safeHostIdx] && !chosen) {
                    e.preventDefault();
                    pickHost(names[safeHostIdx]);
                  } else if (e.key === 'Escape') {
                    setHostMenuOpen(false);
                  }
                }}
                className={`${INPUT} font-mono`}
              />
              {hostMenuOpen && names.length > 0 && (
                <ul
                  id={hostListId}
                  role="listbox"
                  aria-label={t('Matching hosts')}
                  className="absolute left-0 right-0 top-full z-30 mt-1 max-h-44 overflow-y-auto rounded-lg border border-slate-200 bg-white py-1 shadow-lg dark:border-slate-700 dark:bg-slate-900"
                >
                  {names.map((name, idx) => (
                    <li key={name} role="option" aria-selected={idx === safeHostIdx}>
                      <button
                        type="button"
                        onMouseDown={(e) => e.preventDefault()}
                        onClick={() => pickHost(name)}
                        className={`block w-full px-2.5 py-1.5 text-left font-mono text-xs ${
                          idx === safeHostIdx
                            ? 'bg-sky-500/15 text-sky-800 dark:text-sky-300'
                            : 'text-slate-700 hover:bg-slate-100 dark:text-slate-200 dark:hover:bg-slate-800'
                        }`}
                      >
                        {name}
                      </button>
                    </li>
                  ))}
                </ul>
              )}
            </div>
          </Field>

          <Field label={t('Service')}>
            <select
              value={service}
              disabled={!chosen}
              onChange={(e) => {
                setService(e.target.value);
                setSelectedMetrics([]);
              }}
              className={INPUT}
            >
              <option value="">{t('Host check')}</option>
              {services.data?.items.map(({ description }) => (
                <option key={description} value={description}>
                  {description}
                </option>
              ))}
            </select>
          </Field>

          <Field
            label={t('Measures')}
            hint={
              chosen && metrics.data && measures.length === 0
                ? t('This check gives no measure.')
                : undefined
            }
            group
          >
            {!chosen ? (
              <p className="text-[11px] text-slate-500 dark:text-slate-400">
                {t('Pick a host first to see its available measures.')}
              </p>
            ) : measures.length > 0 ? (
              <div className="space-y-1.5">
                {addableMeasures.length > 1 && (
                  <div className="flex items-center justify-between text-[11px]">
                    <button
                      type="button"
                      onClick={() =>
                        setSelectedMetrics(addableMeasures.slice(0, remainingSlots))
                      }
                      className="font-semibold text-sky-700 hover:underline dark:text-sky-400"
                    >
                      {t('Select all')}
                    </button>
                    {validSelected.length > 0 && (
                      <button
                        type="button"
                        onClick={() => setSelectedMetrics([])}
                        className="text-slate-600 hover:underline dark:text-slate-400"
                      >
                        {t('Clear')}
                      </button>
                    )}
                  </div>
                )}
                <div className="max-h-36 space-y-1 overflow-y-auto rounded-lg border border-slate-200 bg-slate-50 p-2 dark:border-slate-800 dark:bg-slate-950">
                  {measures.map((name) => {
                    const already = isAlreadyAdded(name);
                    const checked = already || validSelected.includes(name);
                    const atLimit = !checked && validSelected.length >= remainingSlots;
                    return (
                      <label
                        key={name}
                        className={`flex items-center gap-2 rounded px-1.5 py-0.5 font-mono text-[11px] ${
                          already || atLimit
                            ? 'cursor-not-allowed opacity-55'
                            : 'cursor-pointer hover:bg-slate-200/60 dark:hover:bg-slate-800/70'
                        }`}
                      >
                        <input
                          type="checkbox"
                          checked={checked}
                          disabled={already || atLimit}
                          onChange={() => toggleMetric(name)}
                          className="h-3.5 w-3.5 accent-sky-600"
                        />
                        <span className="min-w-0 flex-1 truncate">{name}</span>
                        {already && (
                          <span className="shrink-0 font-sans text-[10px] text-slate-500">
                            {t('added')}
                          </span>
                        )}
                      </label>
                    );
                  })}
                </div>
              </div>
            ) : null}
          </Field>

          <button
            type="submit"
            disabled={!chosen || validSelected.length === 0}
            className={`${BUTTON} w-full`}
          >
            <Plus className="h-3.5 w-3.5" aria-hidden="true" />
            {validSelected.length > 1
              ? t('Add {count} measures', { count: validSelected.length })
              : t('Add this measure')}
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
