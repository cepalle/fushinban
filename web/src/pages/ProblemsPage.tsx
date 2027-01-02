// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { Download, RefreshCw, Search, X } from 'lucide-react';
import { errorText } from '../api/client';
import { exploreApi } from '../api/explore';
import { invalidateAfterCommand } from '../api/queryKeys';
import type { AuthUser } from '../api/types';
import { FilterCombobox } from '../components/FilterCombobox';
import { ProblemGroupList } from '../components/problems/ProblemGroupList';
import { ProblemList } from '../components/problems/ProblemList';
import {
  GROUPING_LABELS,
  PROBLEMS_FILTER_SCHEMA,
  PROBLEM_GROUPINGS,
  PROBLEM_STATES,
  problemSearchOf,
  problemSelection,
} from '../components/problems/problemFilters';
import { AddToDashboard } from '../components/portal/AddToDashboard';
import { SavedFiltersMenu } from '../components/SavedFiltersMenu';
import { SegmentedControl } from '../components/SegmentedControl';
import { ToastBanner, type ToastNotice } from '../components/ToastBanner';
import { WallModeButton } from '../components/WallModeButton';
import { FIELD_LABELS, elementLabel } from '../explore/selection';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useFilterValues } from '../hooks/useFilterValues';
import { useUrlSyncedFilters } from '../hooks/useUrlSyncedFilters';
import { phrase, t } from '../i18n/i18n';
import { buildProblemsCsv, downloadCsvFile } from '../utils/bulkActions';

const MAX_EXPORTED = 5000;
const BUTTON =
  'inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-40';

export const ProblemsPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const { filters, setFilter, setFilters } = useUrlSyncedFilters(PROBLEMS_FILTER_SCHEMA);
  const filterValues = useFilterValues();
  const [notice, setNotice] = useState<ToastNotice | null>(null);
  const settled = useDebouncedValue(filters, 250);
  const search = useMemo(() => problemSearchOf(settled), [settled]);

  const exportCsv = useMutation({
    mutationFn: () => exploreApi.problems({ ...search, limit: MAX_EXPORTED }),
    onSuccess: ({ items }) => downloadCsvFile('fushinban-problems.csv', buildProblemsCsv(items)),
    onError: (err) => setNotice({ kind: 'error', message: errorText(err, phrase('The problems could not be exported.')) }),
  });

  const clear = () =>
    setFilters({
      q: '',
      realm: '',
      hostgroup: '',
      servicegroup: '',
      business_impact: '',
      check: '',
      host: '',
      symptom: '',
      state: '',
      unhandled: false,
      handled: false,
    });

  // What a link from elsewhere narrowed the page to, and has no field of its own here.
  const chips = [
    ...(['host', 'check', 'business_impact'] as const).flatMap((field) =>
      filters[field] ? [{ field, text: `${t(FIELD_LABELS[field])}: ${elementLabel(field, filters[field])}` }] : [],
    ),
    ...(filters.symptom ? [{ field: 'symptom' as const, text: t('Same symptom') }] : []),
  ];

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">{t('Root Problems')}</h1>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t('What has to be repaired, the most important first. What only suffers from another problem is counted under it.')}
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <SavedFiltersMenu page="problems" user={user} />
          <AddToDashboard
            user={user}
            widget={{
              type: 'problems',
              title: '',
              width: 6,
              height: 0,
              scope: problemSelection(filters),
              config: { group_by: filters.group, unhandled: filters.unhandled, limit: 10 },
            }}
          />
          <button type="button" disabled={exportCsv.isPending} onClick={() => exportCsv.mutate()} className={BUTTON}>
            <Download className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Export CSV')}
          </button>
          <WallModeButton />
          <button type="button" onClick={() => void invalidateAfterCommand(qc)} className={BUTTON}>
            <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Refresh')}
          </button>
        </div>
      </div>

      <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />

      <div className="space-y-2.5 rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-2.5">
        <div className="flex flex-wrap items-center gap-2">
          <span className="pl-1 text-xs text-slate-600 dark:text-slate-400">{t('Group by')}</span>
          <SegmentedControl
            label={t('Group by')}
            value={filters.group}
            segments={PROBLEM_GROUPINGS.map((value) => ({ value, label: t(GROUPING_LABELS[value]) }))}
            onChange={(group) => setFilter('group', group)}
          />
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <div className="relative min-w-[180px] flex-1">
            <Search className="pointer-events-none absolute left-2.5 top-2 h-3.5 w-3.5 text-slate-400" aria-hidden="true" />
            <input
              type="search"
              value={filters.q}
              onChange={(e) => setFilter('q', e.target.value)}
              aria-label={t('Filter root problems')}
              placeholder={t('Filter root problems by host, service, output…')}
              className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent py-1.5 pl-8 pr-3 text-xs"
            />
          </div>
          <FilterCombobox
            label={t('Filter problems by realm')}
            placeholder={t('Realm…')}
            value={filters.realm}
            options={filterValues.realms}
            onChange={(value) => setFilter('realm', value)}
          />
          <FilterCombobox
            label={t('Filter problems by host group')}
            placeholder={t('Host group…')}
            value={filters.hostgroup}
            options={filterValues.hostGroups}
            onChange={(value) => setFilter('hostgroup', value)}
          />
          <FilterCombobox
            label={t('Filter problems by service group')}
            placeholder={t('Service group…')}
            value={filters.servicegroup}
            options={filterValues.serviceGroups}
            onChange={(value) => setFilter('servicegroup', value)}
          />
          <select
            aria-label={t('Filter problems by state')}
            value={filters.state.toUpperCase()}
            onChange={(e) => setFilter('state', e.target.value)}
            className="rounded-lg border border-slate-300 bg-slate-50 px-2.5 py-1.5 font-mono text-xs dark:border-slate-700 dark:bg-slate-950"
          >
            <option value="">{t('All states')}</option>
            {PROBLEM_STATES.map((state) => (
              <option key={state} value={state}>
                {state}
              </option>
            ))}
          </select>
          <label className="inline-flex items-center gap-1.5 px-1 text-xs">
            <input
              type="checkbox"
              checked={filters.unhandled}
              onChange={(e) =>
                setFilters({
                  unhandled: e.target.checked,
                  ...(e.target.checked ? { handled: false } : {}),
                })
              }
              className="h-3.5 w-3.5 accent-sky-700"
            />
            {t('Only what nobody handles')}
          </label>
          <label className="inline-flex items-center gap-1.5 px-1 text-xs">
            <input
              type="checkbox"
              checked={filters.handled}
              onChange={(e) =>
                setFilters({
                  handled: e.target.checked,
                  ...(e.target.checked ? { unhandled: false } : {}),
                })
              }
              className="h-3.5 w-3.5 accent-sky-700"
            />
            {t('Handled only')}
          </label>
        </div>
        {chips.length > 0 && (
          <div className="flex flex-wrap gap-1.5">
            {chips.map(({ field, text }) => (
              <button
                key={field}
                type="button"
                onClick={() => setFilter(field, '')}
                className="inline-flex items-center gap-1 rounded-lg border border-sky-500/40 bg-sky-500/10 px-2 py-1 text-xs text-sky-800 dark:text-sky-300"
              >
                {text}
                <X className="h-3.5 w-3.5" aria-hidden="true" />
                <span className="sr-only">{t('Remove this filter')}</span>
              </button>
            ))}
          </div>
        )}
      </div>

      {filters.group === 'none' ? (
        <ProblemList search={search} user={user} onClear={clear} />
      ) : (
        <ProblemGroupList by={filters.group} search={search} user={user} onClear={clear} />
      )}
    </div>
  );
};
