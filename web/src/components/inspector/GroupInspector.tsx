// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Check, Clock, Compass, RefreshCw, TriangleAlert } from 'lucide-react';
import { Link, useLocation } from 'react-router-dom';
import { api, errorText } from '../../api/client';
import { exploreApi } from '../../api/explore';
import { AGGREGATE_REFRESH_MS, invalidateAfterCommand, queryKeys } from '../../api/queryKeys';
import {
  LEVEL_LABELS,
  deepestField,
  elementLabel,
  explorePath,
  isEmptySelection,
  levelBelow,
  problemsPath,
  resolveGroupDowntimeTarget,
  type Selection,
} from '../../explore/selection';
import type { AuthUser } from '../../api/types';
import { phrase, t } from '../../i18n/i18n';
import { formatCount, hostCount, serviceCount } from '../../utils/numberFormat';
import { formatGroupDowntimeToast } from '../../utils/recurringSchedulePure';
import { BulkActionModal, type BulkModalKind } from '../BulkActionModal';
import { DiagnosisSection } from '../diagnosis/DiagnosisPanel';
import { buildDeepLinkUrl } from '../diagnosis/incidentBrief';
import { IncidentBriefMenu } from '../diagnosis/IncidentBriefMenu';
import { NodeRow } from '../explore/NodeRow';
import { ProblemGroupRow } from '../explore/ProblemGroupRow';
import { StateBar } from '../explore/StateBar';
import { AddToDashboard } from '../portal/AddToDashboard';
import { QueryStateGuard } from '../QueryStateGuard';
import { ToastBanner, type ToastNotice } from '../ToastBanner';
import { selectionCrumbs } from './crumbs';
import { Figure, InspectorHeader, PANEL_BUTTON } from './InspectorHeader';
import { useProblemCommand } from './useProblemCommand';

const MEMBERS = 12;
const SYMPTOMS = 8;

/** A part of the installation: how it is doing, what is wrong in it, and where. */
export const GroupInspector: React.FC<{ selection: Selection; user: AuthUser }> = ({ selection, user }) => {
  const qc = useQueryClient();
  const location = useLocation();
  const [modal, setModal] = useState<BulkModalKind>(null);
  const [notice, setNotice] = useState<ToastNotice | null>(null);
  const canOperate = user.role === 'admin' || user.role === 'operator';
  const hasScope = !isEmptySelection(selection);
  const groupDowntimeTarget = resolveGroupDowntimeTarget(selection);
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
  const ackCommand = useProblemCommand({ selection, unhandled: true }, (done) => {
    setModal(null);
    setNotice(done);
  });
  const scopeCommand = useProblemCommand({ selection }, (done) => {
    setModal(null);
    setNotice(done);
  });
  const groupDowntime = useMutation({
    mutationFn: ({ comment, startTime, endTime }: { comment: string; startTime: string; endTime: string }) => {
      if (!groupDowntimeTarget) {
        return Promise.reject(new Error('No group downtime target'));
      }
      return api.scheduleGroupDowntime({
        target_type: groupDowntimeTarget.targetType,
        target_name: groupDowntimeTarget.targetName,
        include_services: groupDowntimeTarget.includeServices,
        comment,
        start_time: startTime,
        end_time: endTime,
      });
    },
    onSuccess: (res) => {
      setModal(null);
      setNotice(formatGroupDowntimeToast(res));
      void qc.invalidateQueries({ queryKey: queryKeys.downtimes });
      void invalidateAfterCommand(qc);
    },
    onError: (err) => {
      setModal(null);
      setNotice({ kind: 'error', message: errorText(err, phrase('Group downtime failed')) });
    },
  });
  const commandBusy = ackCommand.isPending || scopeCommand.isPending || groupDowntime.isPending;
  const crumbs = selectionCrumbs(selection);
  const summary = members.data?.summary;
  const totalProblems = summary
    ? Math.max(summary.root_problems, summary.unhandled + summary.handled_problems)
    : 0;
  const groupDowntimeCount =
    summary && groupDowntimeTarget
      ? groupDowntimeTarget.targetType === 'servicegroup'
        ? summary.services_total
        : summary.hosts_total + summary.services_total
      : 0;
  const deepLinkUrl = buildDeepLinkUrl(
    window.location.origin,
    location,
    `${window.location.origin}${explorePath(selection)}`,
  );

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
          {summary && (
            <IncidentBriefMenu
              input={{
                kind: 'group',
                selection,
                summary,
                topProblems: symptoms.data?.items,
                topProblemsTotal: symptoms.data?.total,
                members: members.data?.items,
                membersLevel: level,
                url: deepLinkUrl,
              }}
            />
          )}
          <AddToDashboard
            user={user}
            widget={{ type: 'status', title: '', width: 6, height: 0, scope: selection, config: { detail: 'tiles', level: 'auto' } }}
            className={PANEL_BUTTON}
          />
        </div>
      </InspectorHeader>

      {canOperate && hasScope && summary && (
        <div className="flex flex-wrap gap-2">
          <button
            type="button"
            disabled={commandBusy || summary.unhandled === 0}
            title={summary.unhandled === 0 ? t('No unhandled problems in this scope') : undefined}
            onClick={() => setModal('ack')}
            className={PANEL_BUTTON}
          >
            <Check className="h-3.5 w-3.5" aria-hidden="true" />
            {t('Ack Unhandled')}
          </button>
          <button
            type="button"
            disabled={commandBusy || totalProblems === 0}
            title={totalProblems === 0 ? t('No active problems in this scope') : undefined}
            onClick={() => scopeCommand.mutate({ action: 'force_check' })}
            className={PANEL_BUTTON}
          >
            <RefreshCw
              className={`h-3.5 w-3.5 ${scopeCommand.isPending ? 'animate-spin' : ''}`}
              aria-hidden="true"
            />
            {t('Force Recheck')}
          </button>
          {groupDowntimeTarget ? (
            <button
              type="button"
              disabled={commandBusy || groupDowntimeCount === 0}
              title={groupDowntimeCount === 0 ? t('No objects in this scope') : undefined}
              onClick={() => setModal('downtime')}
              className={PANEL_BUTTON}
            >
              <Clock className="h-3.5 w-3.5" aria-hidden="true" />
              {t('Schedule Group Downtime')}
            </button>
          ) : (
            <button
              type="button"
              disabled={commandBusy || totalProblems === 0}
              title={totalProblems === 0 ? t('No active problems in this scope') : undefined}
              onClick={() => setModal('downtime')}
              className={PANEL_BUTTON}
            >
              <Clock className="h-3.5 w-3.5" aria-hidden="true" />
              {t('Downtime Active Problems ({count})', { count: formatCount(totalProblems) })}
            </button>
          )}
        </div>
      )}
      <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />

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

      {modal && summary && (
        <BulkActionModal
          kind={modal}
          count={
            modal === 'ack'
              ? summary.unhandled
              : groupDowntimeTarget
                ? groupDowntimeCount
                : totalProblems
          }
          acknowledgedCount={modal === 'ack' ? 0 : summary.acknowledged}
          objectLabel={
            modal === 'downtime' && groupDowntimeTarget
              ? groupDowntimeTarget.targetType === 'servicegroup'
                ? t('service(s)')
                : t('object(s)')
              : t('problem(s)')
          }
          busy={commandBusy}
          onClose={() => setModal(null)}
          onSubmitAck={({ comment, sticky, persistent, notify, includeAcknowledged }) =>
            ackCommand.mutate({
              action: 'acknowledge',
              comment,
              sticky,
              persistent,
              notify,
              include_acknowledged: includeAcknowledged,
            })
          }
          onSubmitDowntime={({ comment, startTime, endTime }) => {
            if (groupDowntimeTarget) {
              groupDowntime.mutate({ comment, startTime, endTime });
            } else {
              scopeCommand.mutate({
                action: 'downtime',
                comment,
                start_time: startTime,
                end_time: endTime,
              });
            }
          }}
        />
      )}
    </>
  );
};
