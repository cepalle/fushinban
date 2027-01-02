// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { keepPreviousData, useInfiniteQuery, useQuery } from '@tanstack/react-query';
import { Check, Clock, RefreshCw, TriangleAlert } from 'lucide-react';
import { Link, useLocation } from 'react-router-dom';
import { exploreApi, type ProblemSearch } from '../../api/explore';
import { AGGREGATE_REFRESH_MS, queryKeys } from '../../api/queryKeys';
import { problemsPath, type Selection } from '../../explore/selection';
import { problemGroupLabel } from '../../explore/targets';
import { t } from '../../i18n/i18n';
import { formatCount, problemCount } from '../../utils/numberFormat';
import { buildSnoozeDowntimePayload } from '../../utils/triageShortcuts';
import { BulkActionModal, type BulkModalKind } from '../BulkActionModal';
import { DiagnosisSection } from '../diagnosis/DiagnosisPanel';
import { buildDeepLinkUrl } from '../diagnosis/incidentBrief';
import { IncidentBriefMenu } from '../diagnosis/IncidentBriefMenu';
import { useDiagnosis } from '../diagnosis/useDiagnosis';
import { ObjectRow } from '../explore/ObjectRow';
import { QueryStateGuard } from '../QueryStateGuard';
import { SnoozeMenu } from '../SnoozeMenu';
import { StateBadge } from '../StateBadge';
import { Timestamp } from '../Timestamp';
import { ToastBanner, type ToastNotice } from '../ToastBanner';
import { InspectLink } from './InspectLink';
import { selectionCrumbs } from './crumbs';
import { Figure, InspectorHeader, PANEL_BUTTON } from './InspectorHeader';
import { useProblemCommand } from './useProblemCommand';

const PAGE = 50;
const NO_SELECTION: Selection = {};

/** Every problem that says the same thing: what they share, and one answer for all of them. */
export const SymptomInspector: React.FC<{
  symptom: string;
  selection?: Selection;
  canOperate: boolean;
}> = ({ symptom, selection = NO_SELECTION, canOperate }) => {
  const location = useLocation();
  const [modal, setModal] = useState<BulkModalKind>(null);
  const [notice, setNotice] = useState<ToastNotice | null>(null);
  const search: ProblemSearch = { selection, symptom };
  const summary = useQuery({
    queryKey: [...queryKeys.problemGroups, 'symptom', selection, symptom],
    queryFn: () => exploreApi.problemGroups({ groupBy: 'symptom', ...search, limit: 1 }),
    placeholderData: keepPreviousData,
    refetchInterval: AGGREGATE_REFRESH_MS,
  });
  const places = useQuery({
    queryKey: [...queryKeys.problemGroups, 'hostgroup', selection, symptom],
    queryFn: () => exploreApi.problemGroups({ groupBy: 'hostgroup', ...search, limit: 8 }),
    placeholderData: keepPreviousData,
    refetchInterval: AGGREGATE_REFRESH_MS,
  });
  const members = useInfiniteQuery({
    queryKey: [...queryKeys.problemGroups, 'members', selection, symptom],
    queryFn: ({ pageParam }) => exploreApi.problems({ ...search, limit: PAGE, cursor: pageParam }),
    initialPageParam: '',
    getNextPageParam: (page) => page.next_cursor || undefined,
    refetchInterval: AGGREGATE_REFRESH_MS,
  });
  const command = useProblemCommand(search, (done) => {
    setModal(null);
    setNotice(done);
  });

  const group = summary.data?.items[0];
  const problems = members.data?.pages.flatMap((page) => page.items) ?? [];
  const sampleTarget =
    group?.samples[0] ??
    (problems[0]
      ? { host_name: problems[0].host_name, service_desc: problems[0].service_desc }
      : undefined);
  const sampleDiagnosis = useDiagnosis(
    sampleTarget?.host_name ?? '',
    sampleTarget?.service_desc,
    Boolean(sampleTarget),
  );
  const common = group ? [...group.common.host_groups, ...group.common.service_groups, ...group.common.realms] : [];
  const deepLinkUrl = buildDeepLinkUrl(
    window.location.origin,
    location,
    `${window.location.origin}${problemsPath(selection, symptom)}`,
  );

  return (
    <>
      <InspectorHeader
        crumbs={selectionCrumbs(selection)}
        title={group ? problemGroupLabel('symptom', group) : t('Same symptom')}
      >
        {group && (
          <div className="flex flex-wrap items-center gap-2 text-[11px] text-slate-600 dark:text-slate-400">
            <StateBadge state={group.state} />
            {t('{problems} with the same symptom', { problems: problemCount(group.total) })}
          </div>
        )}
      </InspectorHeader>
      <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />

      <QueryStateGuard
        compact
        isLoading={summary.isLoading}
        isError={summary.isError}
        error={summary.error}
        hasData={summary.data !== undefined}
        onRetry={() => void summary.refetch()}
      >
        {group ? (
          <>
            <p className="break-words rounded-lg bg-slate-100 px-3 py-2 font-mono text-xs dark:bg-slate-950">{group.output}</p>
            <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
              <Figure
                label={t('to handle')}
                value={formatCount(group.unhandled)}
                tone={group.unhandled > 0 ? 'text-rose-800 dark:text-rose-400' : ''}
              />
              <Figure label={t('Acknowledged')} value={formatCount(group.acknowledged)} />
              <Figure label={t('Hosts')} value={formatCount(group.hosts)} />
              <Figure label={t('Impacts')} value={formatCount(group.impacts)} />
            </div>
            <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 text-xs">
              <dt className="text-slate-600 dark:text-slate-400">{t('First one')}</dt>
              <dd className="font-mono"><Timestamp value={group.first_started_at} /></dd>
              <dt className="text-slate-600 dark:text-slate-400">{t('Latest one')}</dt>
              <dd className="font-mono"><Timestamp value={group.last_started_at} /></dd>
              {group.total > 1 && common.length > 0 && (
                <>
                  <dt className="text-slate-600 dark:text-slate-400">{t('In common:')}</dt>
                  <dd className="font-mono">{common.join(' · ')}</dd>
                </>
              )}
            </dl>
            <div className="flex flex-wrap gap-2">
              {canOperate && (
                <>
                  <button
                    type="button"
                    disabled={command.isPending}
                    onClick={() => command.mutate({ action: 'force_check' })}
                    className={PANEL_BUTTON}
                  >
                    <RefreshCw
                      className={`h-3.5 w-3.5 ${command.isPending ? 'animate-spin' : ''}`}
                      aria-hidden="true"
                    />
                    {t('Force Recheck All')}
                  </button>
                  <button
                    type="button"
                    disabled={command.isPending}
                    onClick={() => setModal('ack')}
                    className={PANEL_BUTTON}
                  >
                    <Check className="h-3.5 w-3.5" aria-hidden="true" />
                    {t('Acknowledge them all')}
                  </button>
                  <SnoozeMenu
                    label={t('Quick Snooze All')}
                    ariaLabel={t('Quick snooze all problems with this symptom')}
                    pending={command.isPending}
                    disabled={command.isPending}
                    buttonClassName={PANEL_BUTTON}
                    onSelectPreset={(preset) =>
                      command.mutate(buildSnoozeDowntimePayload(preset, Date.now()))
                    }
                  />
                  <button
                    type="button"
                    disabled={command.isPending}
                    onClick={() => setModal('downtime')}
                    className={PANEL_BUTTON}
                  >
                    <Clock className="h-3.5 w-3.5" aria-hidden="true" />
                    {t('Put them all in downtime')}
                  </button>
                </>
              )}
              <IncidentBriefMenu
                input={{
                  kind: 'symptom',
                  symptomKey: symptom,
                  group,
                  selection,
                  problems,
                  places: places.data?.items,
                  sampleDiagnosis: sampleDiagnosis.data ?? null,
                  url: deepLinkUrl,
                }}
              />
              <Link to={problemsPath(selection, symptom)} className={PANEL_BUTTON}>
                <TriangleAlert className="h-3.5 w-3.5" aria-hidden="true" />
                {t('Open in the problems')}
              </Link>
            </div>
          </>
        ) : (
          <p className="text-xs text-slate-600 dark:text-slate-400">{t('Nobody has this symptom any more.')}</p>
        )}
      </QueryStateGuard>

      {places.data && places.data.total > 1 && (
        <DiagnosisSection title={t('Where')} count={places.data.total}>
          <ul className="space-y-1">
            {[...places.data.items].sort((a, b) => b.total - a.total).map((place) => (
              <li key={place.key} className="flex items-center gap-2 text-xs">
                <InspectLink
                  target={{ kind: 'symptom', symptom, selection: { ...selection, hostgroup: place.key } }}
                  className="w-40 shrink-0 truncate font-mono text-sky-700 hover:underline dark:text-sky-400"
                >
                  {problemGroupLabel('hostgroup', place)}
                </InspectLink>
                <span className="h-2 flex-1 rounded bg-slate-200 dark:bg-slate-800">
                  <span
                    className="block h-full min-w-0.5 rounded bg-sky-600"
                    style={{ width: `${(place.total / Math.max(group?.total ?? place.total, 1)) * 100}%` }}
                  />
                </span>
                <span className="w-12 shrink-0 text-right font-mono tabular-nums">{formatCount(place.total)}</span>
              </li>
            ))}
          </ul>
        </DiagnosisSection>
      )}

      {problems.length > 0 && (
        <DiagnosisSection title={t('Problems')} count={group?.total ?? problems.length}>
          <div>
            {problems.map((p) => (
              <ObjectRow
                key={`${p.host_name}/${p.service_desc ?? ''}`}
                object={{ ...p, since: p.problem_started_at }}
                showOutput={false}
              />
            ))}
            {members.hasNextPage && (
              <button
                type="button"
                disabled={members.isFetchingNextPage}
                onClick={() => void members.fetchNextPage()}
                className={`${PANEL_BUTTON} mt-2`}
              >
                {t('Show more')}
              </button>
            )}
          </div>
        </DiagnosisSection>
      )}

      {modal && group && (
        <BulkActionModal
          kind={modal}
          count={group.total}
          acknowledgedCount={group.acknowledged}
          objectLabel={t('problem(s)')}
          busy={command.isPending}
          onClose={() => setModal(null)}
          onSubmitAck={({ comment, sticky, persistent, notify, includeAcknowledged }) =>
            command.mutate({
              action: 'acknowledge',
              comment,
              sticky,
              persistent,
              notify,
              include_acknowledged: includeAcknowledged,
            })
          }
          onSubmitDowntime={({ comment, startTime, endTime }) =>
            command.mutate({ action: 'downtime', comment, start_time: startTime, end_time: endTime })
          }
        />
      )}
    </>
  );
};
