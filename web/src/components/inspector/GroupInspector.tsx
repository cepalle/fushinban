// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { Compass, TriangleAlert } from 'lucide-react';
import { Link } from 'react-router-dom';
import { exploreApi } from '../../api/explore';
import { AGGREGATE_REFRESH_MS, queryKeys } from '../../api/queryKeys';
import {
  LEVEL_LABELS,
  deepestField,
  elementLabel,
  explorePath,
  levelBelow,
  problemsPath,
  type Selection,
} from '../../explore/selection';
import type { AuthUser } from '../../api/types';
import { t } from '../../i18n/i18n';
import { formatCount, hostCount, serviceCount } from '../../utils/numberFormat';
import { DiagnosisSection } from '../diagnosis/DiagnosisPanel';
import { NodeRow } from '../explore/NodeRow';
import { ProblemGroupRow } from '../explore/ProblemGroupRow';
import { StateBar } from '../explore/StateBar';
import { AddToDashboard } from '../portal/AddToDashboard';
import { QueryStateGuard } from '../QueryStateGuard';
import { selectionCrumbs } from './crumbs';
import { Figure, InspectorHeader, PANEL_BUTTON } from './InspectorHeader';

const MEMBERS = 12;
const SYMPTOMS = 8;

/** A part of the installation: how it is doing, what is wrong in it, and where. */
export const GroupInspector: React.FC<{ selection: Selection; user: AuthUser }> = ({ selection, user }) => {
  const last = deepestField(selection);
  const level = last ? levelBelow(last, selection) : 'realm';
  const members = useQuery({
    queryKey: [...queryKeys.explore, level, selection, 'panel'],
    queryFn: () => exploreApi.explore({ groupBy: level, selection, limit: MEMBERS }),
    placeholderData: keepPreviousData,
    refetchInterval: AGGREGATE_REFRESH_MS,
  });
  const symptoms = useQuery({
    queryKey: [...queryKeys.problemGroups, 'symptom', selection, 'panel'],
    queryFn: () => exploreApi.problemGroups({ groupBy: 'symptom', selection, limit: SYMPTOMS }),
    placeholderData: keepPreviousData,
    refetchInterval: AGGREGATE_REFRESH_MS,
  });
  const crumbs = selectionCrumbs(selection);
  const summary = members.data?.summary;

  return (
    <>
      <InspectorHeader
        crumbs={crumbs.slice(0, -1)}
        title={last ? elementLabel(last, selection[last] ?? '') : t('Whole installation')}
      >
        <div className="flex flex-wrap gap-2">
          <Link to={explorePath(selection)} className={PANEL_BUTTON}>
            <Compass className="h-3.5 w-3.5" aria-hidden="true" />
            {t('Open in the explorer')}
          </Link>
          <Link to={problemsPath(selection)} className={PANEL_BUTTON}>
            <TriangleAlert className="h-3.5 w-3.5" aria-hidden="true" />
            {t('Its problems')}
          </Link>
          <AddToDashboard
            user={user}
            widget={{ type: 'status', title: '', width: 6, height: 0, scope: selection, config: { detail: 'tiles', level: 'auto' } }}
            className={PANEL_BUTTON}
          />
        </div>
      </InspectorHeader>

      <QueryStateGuard
        compact
        isLoading={members.isLoading}
        isError={members.isError}
        error={members.error}
        hasData={members.data !== undefined}
        onRetry={() => void members.refetch()}
      >
        {summary && (
          <div className="space-y-3">
            <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
              <Figure
                label={t('to handle')}
                value={formatCount(summary.unhandled)}
                tone={summary.unhandled > 0 ? 'text-rose-800 dark:text-rose-400' : ''}
              />
              <Figure label={t('Handled')} value={formatCount(summary.handled_problems)} />
              <Figure label={t('Hosts down')} value={formatCount(summary.hosts_down)} />
              <Figure label={t('Impacts')} value={formatCount(summary.impacts)} />
            </div>
            <StateBar node={summary} className="h-3" />
            <p className="text-[11px] tabular-nums text-slate-600 dark:text-slate-400">
              {hostCount(summary.hosts_total)} · {serviceCount(summary.services_total)}
            </p>
          </div>
        )}
      </QueryStateGuard>

      {symptoms.data && symptoms.data.total > 0 && (
        <DiagnosisSection title={t('What is wrong')} count={symptoms.data.total}>
          <div>
            {symptoms.data.items.map((group) => (
              <ProblemGroupRow key={group.key} group={group} by="symptom" selection={selection} compact />
            ))}
          </div>
        </DiagnosisSection>
      )}

      {members.data && members.data.total > 0 && (
        <DiagnosisSection
          title={t(LEVEL_LABELS[level])}
          count={members.data.total}
          action={
            members.data.total > members.data.items.length && (
              <Link
                to={explorePath(selection, { level })}
                className="text-[11px] font-semibold text-sky-700 hover:underline dark:text-sky-400"
              >
                {t('See them all')}
              </Link>
            )
          }
        >
          <div>
            {members.data.items.map((node) => (
              <NodeRow key={node.key} node={node} level={level} selection={selection} />
            ))}
          </div>
        </DiagnosisSection>
      )}
    </>
  );
};
