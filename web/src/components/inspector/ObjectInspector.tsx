// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { BellRing, Check, Clock, Maximize2, MessageSquare, RefreshCw, XCircle } from 'lucide-react';
import { Link, useLocation } from 'react-router-dom';
import { api, errorText } from '../../api/client';
import { exploreApi } from '../../api/explore';
import { AGGREGATE_REFRESH_MS, invalidateObject, queryKeys } from '../../api/queryKeys';
import type { AuthUser, HostDetailResponse, ServiceDetailResponse } from '../../api/types';
import { explorePath } from '../../explore/selection';
import { phrase, t } from '../../i18n/i18n';
import { objectLabel, objectPath } from '../../utils/objectLink';
import { CommandModal } from '../CommandModals';
import {
  CauseChain,
  DiagnosisSection,
  EventTimeline,
  Findings,
  RelatedObjects,
} from '../diagnosis/DiagnosisPanel';
import { buildDeepLinkUrl, type ObjectBriefAnnotations } from '../diagnosis/incidentBrief';
import { IncidentBriefMenu } from '../diagnosis/IncidentBriefMenu';
import { useDiagnosis } from '../diagnosis/useDiagnosis';
import { ObjectRow } from '../explore/ObjectRow';
import { ExtInfoCard } from '../ExtInfoCard';
import { buildNotifySimulatorLink } from '../operations/notifyDiagPure';
import { QueryStateGuard } from '../QueryStateGuard';
import { SnoozeMenu } from '../SnoozeMenu';
import { BusinessImpactBar, ImpactTag, ObjectFlagPills, StateBadge, StateTypePill } from '../StateBadge';
import { StateAge, Timestamp } from '../Timestamp';
import { ToastBanner, type ToastNotice } from '../ToastBanner';
import type { Crumb } from './crumbs';
import { InspectorHeader, PANEL_BUTTON } from './InspectorHeader';
import { MetricSection } from './MetricSection';
import { SymptomLink } from './SymptomLink';
import { inspectObject } from './inspectTarget';

const SERVICES = 15;

/** The services of a host, those in trouble first. */
const HostServices: React.FC<{ host: string }> = ({ host }) => {
  const { data } = useQuery({
    queryKey: [...queryKeys.explore, 'service', { host }, 'panel'],
    queryFn: () => exploreApi.explore({ groupBy: 'service', selection: { host }, limit: SERVICES }),
    placeholderData: keepPreviousData,
    refetchInterval: AGGREGATE_REFRESH_MS,
  });
  if (!data || data.total === 0) return null;
  return (
    <DiagnosisSection
      title={t('Services')}
      count={data.total}
      action={
        data.total > data.items.length && (
          <Link
            to={explorePath({ host }, { level: 'service' })}
            className="text-[11px] font-semibold text-sky-700 hover:underline dark:text-sky-400"
          >
            {t('See them all')}
          </Link>
        )
      }
    >
      <div>
        {data.items.map(({ key, object }) => object && <ObjectRow key={key} object={object} withinHost />)}
      </div>
    </DiagnosisSection>
  );
};

/** One host or service: how it is, why, since when, and what to do about it. */
export const ObjectInspector: React.FC<{
  host: string;
  service?: string;
  metric?: string;
  user: AuthUser;
}> = ({ host, service, metric, user }) => {
  const qc = useQueryClient();
  const location = useLocation();
  const [modal, setModal] = useState<'ack' | 'downtime' | 'comment' | null>(null);
  const [notice, setNotice] = useState<ToastNotice | null>(null);
  const diagnosis = useDiagnosis(host, service);
  const canOperate = user.role === 'admin' || user.role === 'operator';
  const objectType = service ? 'service' : 'host';

  const refresh = () => {
    void invalidateObject(qc, objectType, host, service);
    void qc.invalidateQueries({ queryKey: queryKeys.comments });
    void qc.invalidateQueries({ queryKey: queryKeys.acknowledgements });
  };
  const recheck = useMutation({
    mutationFn: () => api.forceCheck(objectType, host, service),
    onSuccess: () => {
      setNotice({ kind: 'success', message: phrase('Check asked for: the result follows.') });
      refresh();
    },
    onError: (err) => setNotice({ kind: 'error', message: errorText(err, phrase('Force check failed')) }),
  });
  const removeAck = useMutation({
    mutationFn: () => api.removeAck(objectType, host, service),
    onSuccess: () => {
      setNotice({ kind: 'success', message: phrase('Acknowledgement removed.') });
      refresh();
    },
    onError: (err) =>
      setNotice({ kind: 'error', message: errorText(err, phrase('Failed to remove acknowledgement')) }),
  });

  const data = diagnosis.data;
  const target = data?.target;
  const cachedDetail = service
    ? qc.getQueryData<ServiceDetailResponse>(queryKeys.service(host, service))
    : qc.getQueryData<HostDetailResponse>(queryKeys.host(host));
  const cachedAnnotations: ObjectBriefAnnotations | undefined = cachedDetail
    ? {
        acknowledgements: cachedDetail.acknowledgements,
        downtimes: cachedDetail.downtimes,
        comments: cachedDetail.comments,
      }
    : undefined;
  const deepLinkUrl = buildDeepLinkUrl(
    window.location.origin,
    location,
    `${window.location.origin}${objectPath(host, service)}`,
  );
  const crumbs: Crumb[] = [
    ...(target?.realm ? [{ label: target.realm, target: { kind: 'group', selection: { realm: target.realm } } } as const] : []),
    ...(target?.host_groups.slice(0, 3) ?? []).map((hostgroup): Crumb => ({ label: hostgroup, target: { kind: 'group', selection: { hostgroup } } })),
    ...(service ? [{ label: host, target: inspectObject(host) }] : []),
  ];

  return (
    <>
      <InspectorHeader crumbs={crumbs} title={service ?? host} mono>
        {target && (
          <div className="flex flex-wrap items-center gap-2">
            <StateBadge state={target.state} />
            <StateTypePill stateType={target.state_type} />
            <StateAge since={data.since ?? target.since} problem={!data.healthy} />
            <ImpactTag isProblem={target.is_problem} isImpact={target.is_impact} isBP={Boolean(target.bp_rule)} />
            <ObjectFlagPills
              acknowledged={target.acknowledged}
              inDowntime={target.in_downtime}
              flapping={target.flapping}
              downtimeLabel="DOWNTIME"
            />
            <BusinessImpactBar value={target.effective_business_impact} />
          </div>
        )}
      </InspectorHeader>

      <QueryStateGuard
        compact
        isLoading={diagnosis.isLoading}
        isError={diagnosis.isError}
        error={diagnosis.error}
        hasData={data !== undefined}
        loadingLabel={t('Looking for the cause…')}
        title={t('Unable to load {object}', { object: objectLabel(host, service) })}
        onRetry={() => void diagnosis.refetch()}
      >
        {data && target && (
          <>
            <div className="space-y-1.5">
              <p className="max-h-32 overflow-y-auto whitespace-pre-wrap break-words rounded-lg bg-slate-100 px-3 py-2 font-mono text-xs dark:bg-slate-950">
                {target.output || t('No output')}
              </p>
              {target.last_check && (
                <p className="text-[11px] text-slate-600 dark:text-slate-400">
                  {t('Last check')} <Timestamp value={target.last_check} />
                </p>
              )}
            </div>

            <div className="flex flex-wrap gap-2">
              {canOperate && (
                <>
                  <button type="button" disabled={recheck.isPending} onClick={() => recheck.mutate()} className={PANEL_BUTTON}>
                    <RefreshCw className={`h-3.5 w-3.5 ${recheck.isPending ? 'animate-spin' : ''}`} aria-hidden="true" />
                    {t('Check now')}
                  </button>
                  {!data.healthy && (
                    <>
                      <button type="button" onClick={() => setModal('ack')} className={PANEL_BUTTON}>
                        <Check className="h-3.5 w-3.5" aria-hidden="true" />
                        {t('Acknowledge')}
                      </button>
                      <SnoozeMenu
                        objectType={objectType}
                        hostName={host}
                        serviceDesc={service}
                        buttonClassName={PANEL_BUTTON}
                        onSuccess={(preset) => {
                          setNotice({
                            kind: 'success',
                            message: phrase('Snoozed {label} for {duration}.', {
                              label: objectLabel(host, service),
                              duration: preset.label,
                            }),
                          });
                          refresh();
                        }}
                        onError={(err) => {
                          setNotice({
                            kind: 'error',
                            message: errorText(err, phrase('Quick snooze failed')),
                          });
                        }}
                      />
                    </>
                  )}
                  {target.acknowledged && (
                    <button
                      type="button"
                      disabled={removeAck.isPending}
                      onClick={() => removeAck.mutate()}
                      className="inline-flex items-center gap-1.5 rounded-lg border border-rose-500/40 bg-rose-500/10 px-2.5 py-1.5 text-xs font-medium text-rose-800 hover:bg-rose-500/20 disabled:cursor-not-allowed disabled:opacity-50 dark:text-rose-300"
                    >
                      <XCircle className="h-3.5 w-3.5" aria-hidden="true" />
                      {removeAck.isPending ? t('Removing…') : t('Remove Ack')}
                    </button>
                  )}
                  <button type="button" onClick={() => setModal('downtime')} className={PANEL_BUTTON}>
                    <Clock className="h-3.5 w-3.5" aria-hidden="true" />
                    {t('Downtime')}
                  </button>
                  <button type="button" onClick={() => setModal('comment')} className={PANEL_BUTTON}>
                    <MessageSquare className="h-3.5 w-3.5" aria-hidden="true" />
                    {t('Add Comment')}
                  </button>
                </>
              )}
              <IncidentBriefMenu
                input={{
                  kind: 'object',
                  diagnosis: data,
                  url: deepLinkUrl,
                  annotations: cachedAnnotations,
                }}
              />
              <Link to={buildNotifySimulatorLink(host, service)} className={PANEL_BUTTON}>
                <BellRing className="h-3.5 w-3.5 text-sky-600 dark:text-sky-400" aria-hidden="true" />
                {t('Simulate Alerts')}
              </Link>
              <Link to={objectPath(host, service)} className={PANEL_BUTTON}>
                <Maximize2 className="h-3.5 w-3.5" aria-hidden="true" />
                {t('Full page')}
              </Link>
            </div>
            <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />

            {(!data.healthy || data.findings.length > 0) && (
              <DiagnosisSection title={data.healthy ? t('Good to know') : t('Where it comes from')}>
                <Findings diagnosis={data} />
              </DiagnosisSection>
            )}
            <ExtInfoCard info={target} />
            {data.chain.length > 1 && (
              <DiagnosisSection title={t('From the cause to here')}>
                <CauseChain chain={data.chain} />
              </DiagnosisSection>
            )}
            <MetricSection host={host} service={service} metric={metric} measures={data.measures} user={user} />
            {!service && <HostServices host={host} />}
            <RelatedObjects title={t('What suffers from it')} total={data.impacts.total} items={data.impacts.items} />
            <RelatedObjects
              title={t('Same symptom elsewhere')}
              total={data.similar.total}
              items={data.similar.items}
              action={data.similar.symptom && <SymptomLink symptom={data.similar.symptom} />}
            />
            <RelatedObjects title={t('Began at the same time')} total={data.same_time.total} items={data.same_time.items} />
            {data.events.length > 0 && (
              <DiagnosisSection title={t('Around the start')}>
                <EventTimeline events={data.events} />
              </DiagnosisSection>
            )}
          </>
        )}
      </QueryStateGuard>

      {modal && (
        <CommandModal
          kind={modal}
          objectType={objectType}
          hostName={host}
          serviceDesc={service}
          author={user.username}
          currentAck={target?.acknowledged ? {} : undefined}
          onClose={() => setModal(null)}
          onSuccess={() => {
            setNotice({ kind: 'success', message: phrase('Command dispatched successfully.') });
            refresh();
          }}
        />
      )}
    </>
  );
};
