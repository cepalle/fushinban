// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useLocation, useParams } from 'react-router-dom';
import { ArrowLeft, BellRing, Terminal } from 'lucide-react';
import { api, errorText } from '../api/client';
import { invalidateObject, queryKeys } from '../api/queryKeys';
import { useFallbackRefetchInterval } from '../api/sse';
import { hostHasProblem, hostStateName, type AuthUser, type ServiceStatus } from '../api/types';
import { BusinessImpactBar, ImpactTag, StateBadge, StateTypePill } from '../components/StateBadge';
import { CommandModal, type ModalKind } from '../components/CommandModals';
import { currentAckOf } from '../components/commands/commandModalMachine';
import { DiagnosisCard, PlaceLinks } from '../components/diagnosis/DiagnosisCard';
import { ExtInfoCard } from '../components/ExtInfoCard';
import { ObjectAnnotationsSection, RuntimeControlsStrip } from '../components/ObjectAnnotations';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { ToastBanner, type ToastNotice } from '../components/ToastBanner';
import {
  DETAIL_CHART_URL_SCHEMA,
  historyToStateMarkers,
  severityBorderClass,
} from '../components/detail/detailWorkbenchPure';
import { HostServicesPanel } from '../components/detail/HostServicesPanel';
import { ObjectCommandBar } from '../components/detail/ObjectCommandBar';
import { buildCheckDiagnosticsLink } from '../components/operations/checkDiagPure';
import { buildNotifySimulatorLink } from '../components/operations/notifyDiagPure';
import { LongOutputPanel } from '../components/detail/LongOutputPanel';
import { PerfdataPanel } from '../components/detail/PerfdataPanel';
import { StateHistoryCard } from '../components/detail/StateHistoryCard';
import { StateAge, Timestamp } from '../components/Timestamp';
import { useUrlSyncedFilters } from '../hooks/useUrlSyncedFilters';
import { outageHistoryPath } from '../utils/chartGeometry';
import { graphNodePath, listReturnPath } from '../utils/objectLink';
import { phrase, t } from '../i18n/i18n';

type HostPageModal =
  | { readonly kind: NonNullable<ModalKind>; readonly objectType: 'host' }
  | { readonly kind: 'ack'; readonly objectType: 'service'; readonly service: ServiceStatus };

export const HostDetailPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const { name = '' } = useParams();
  const location = useLocation();
  const qc = useQueryClient();
  const { filters, setFilter } = useUrlSyncedFilters(DETAIL_CHART_URL_SCHEMA);
  const range = filters.range;
  const [modal, setModal] = useState<HostPageModal | null>(null);
  const [notice, setNotice] = useState<ToastNotice | null>(null);
  const canOperate = user.role === 'admin' || user.role === 'operator';
  const refetchInterval = useFallbackRefetchInterval(15_000, 30_000);

  // Reset open modal and transient notice whenever navigating to a different host.
  useEffect(() => {
    setModal(null);
    setNotice(null);
  }, [name]);

  const { data, isLoading, isError, error, refetch } = useQuery({
    queryKey: queryKeys.host(name),
    queryFn: () => api.hostDetail(name),
    refetchInterval,
  });

  const metric = data
    ? filters.metric && data.metrics.includes(filters.metric)
      ? filters.metric
      : data.metrics[0] || ''
    : filters.metric;

  const {
    data: perf,
    isError: perfIsError,
    error: perfError,
    refetch: refetchPerf,
  } = useQuery({
    queryKey: queryKeys.perfdata(name, '', metric, range),
    queryFn: () => api.perfdata(name, '', metric, range),
    enabled: Boolean(metric),
    refetchInterval,
  });

  const stateMarkers = useMemo(() => {
    if (!data) return [];
    const source = data.host_history.length > 0 ? data.host_history : data.history;
    return historyToStateMarkers(source);
  }, [data]);

  const refresh = () => {
    void invalidateObject(qc, 'host', name);
  };

  const forceCheckMutation = useMutation({
    mutationFn: () => api.forceCheck('host', name),
    onSuccess: () => {
      setNotice({ kind: 'success', message: phrase('Forced check scheduled for host {name}.', { name }) });
      refresh();
    },
    onError: (err) => {
      setNotice({
        kind: 'error',
        message: errorText(err, phrase('Force check failed')),
      });
    },
  });

  const removeAckMutation = useMutation({
    mutationFn: () => api.removeAck('host', name, undefined),
    onSuccess: () => {
      setNotice({ kind: 'success', message: phrase('Acknowledgement removed.') });
      refresh();
    },
    onError: (err) => {
      setNotice({
        kind: 'error',
        message: errorText(err, phrase('Failed to remove acknowledgement')),
      });
    },
  });

  const serviceForceCheckMutation = useMutation({
    mutationFn: (svc: ServiceStatus) => api.forceCheck('service', svc.host_name, svc.description),
    onSuccess: (_res, svc) => {
      setNotice({
        kind: 'success',
        message: phrase('Forced check scheduled for {host} / {service}.', {
          host: svc.host_name,
          service: svc.description,
        }),
      });
      refresh();
    },
    onError: (err) => {
      setNotice({
        kind: 'error',
        message: errorText(err, phrase('Force check failed')),
      });
    },
  });

  return (
    <div className="space-y-6">
      <Link
        to={listReturnPath('/hosts', location.state)}
        className="inline-flex items-center gap-1.5 text-xs font-medium text-slate-600 dark:text-slate-400 hover:text-sky-500"
      >
        <ArrowLeft className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Back to Hosts')}
      </Link>

      <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />

      <QueryStateGuard
        isLoading={isLoading}
        isError={isError}
        error={error}
        hasData={Boolean(data)}
        loadingLabel={t('Loading host details…')}
        title={t('Unable to load host {name}', { name })}
        onRetry={() => void refetch()}
      >
        {data && (() => {
          const h = data.host;
          const stateLabel = hostStateName(h.state);
          const hasProblem = hostHasProblem(h.state);
          return (
            <>
              <div
                data-testid="detail-header-card"
                data-state={stateLabel}
                className={`rounded-2xl border border-slate-200 dark:border-slate-800 ${severityBorderClass(stateLabel)} bg-white dark:bg-slate-900/70 p-5 space-y-4`}
              >
                <div className="flex flex-wrap items-start justify-between gap-4">
                  <div className="space-y-2">
                    <div className="flex flex-wrap items-center gap-2.5">
                      <h1 className="font-mono text-2xl font-bold">{h.name}</h1>
                      <StateBadge state={stateLabel} />
                      <StateTypePill stateType={h.state_type} />
                      <StateAge since={h.last_state_change} problem={hasProblem} />
                      <ImpactTag isProblem={h.is_problem} isImpact={h.is_impact} />
                      <BusinessImpactBar
                        value={h.effective_business_impact}
                        base={h.business_impact}
                      />
                    </div>
                    <div className="font-mono text-xs text-slate-600 dark:text-slate-400">
                      {h.alias} · {h.address} · realm={h.realm} ·{' '}
                      {t('attempt {attempt}/{max}', { attempt: h.attempt, max: h.max_attempts })}
                      {h.last_check && (
                        <>
                          {' · '}
                          {t('last check')}{' '}
                          <Timestamp value={h.last_check} />
                        </>
                      )}
                    </div>
                    <PlaceLinks host={h.name} />
                    <div className="rounded-lg bg-slate-100 dark:bg-slate-950 px-3 py-2 font-mono text-xs text-slate-800 dark:text-slate-200">
                      {h.output}
                    </div>
                    <LongOutputPanel longOutput={h.long_output} resetKey={h.name} />
                    {h.source_problems && h.source_problems.length > 0 && (
                      <div className="text-xs text-violet-700 dark:text-violet-400">
                        {t('Caused by root problem:')}{' '}
                        {h.source_problems.map((node, i) => (
                          <span key={node}>
                            {i > 0 && ', '}
                            <Link
                              to={graphNodePath(node)}
                              className="font-mono font-semibold underline"
                            >
                              {node}
                            </Link>
                          </span>
                        ))}
                      </div>
                    )}
                  </div>

                  <div className="flex flex-wrap items-center gap-2">
                    {canOperate && (
                      <ObjectCommandBar
                        objectType="host"
                        hostName={h.name}
                        hasProblem={hasProblem}
                        acknowledged={h.acknowledged}
                        isForceCheckPending={forceCheckMutation.isPending}
                        isRemoveAckPending={removeAckMutation.isPending}
                        onForceCheck={() => forceCheckMutation.mutate()}
                        onRemoveAck={() => removeAckMutation.mutate()}
                        onOpenModal={(kind) => setModal({ kind, objectType: 'host' })}
                        onSnoozeSuccess={(preset) => {
                          setNotice({
                            kind: 'success',
                            message: phrase('Snoozed {label} for {duration}.', {
                              label: h.name,
                              duration: preset.label,
                            }),
                          });
                          refresh();
                        }}
                        onSnoozeError={(err) => {
                          setNotice({
                            kind: 'error',
                            message: errorText(err, phrase('Quick snooze failed')),
                          });
                        }}
                      />
                    )}
                    <Link
                      to={buildCheckDiagnosticsLink(h.name)}
                      className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium text-slate-700 dark:text-slate-200 transition-colors hover:bg-slate-100 dark:hover:bg-slate-800"
                    >
                      <Terminal className="h-3.5 w-3.5 text-emerald-600 dark:text-emerald-400" aria-hidden="true" />
                      {t('Inspect Check')}
                    </Link>
                    <Link
                      to={buildNotifySimulatorLink(h.name)}
                      className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium text-slate-700 dark:text-slate-200 transition-colors hover:bg-slate-100 dark:hover:bg-slate-800"
                    >
                      <BellRing className="h-3.5 w-3.5 text-sky-600 dark:text-sky-400" aria-hidden="true" />
                      {t('Simulate Alerts')}
                    </Link>
                  </div>
                </div>

                <div className="border-t border-slate-200 dark:border-slate-800 pt-3 space-y-3">
                  <ExtInfoCard info={h} />
                  <RuntimeControlsStrip
                    objectType="host"
                    hostName={h.name}
                    canOperate={canOperate}
                    activeChecksEnabled={h.active_checks_enabled}
                    passiveChecksEnabled={h.passive_checks_enabled}
                    notificationsEnabled={h.notifications_enabled}
                    eventHandler={h.event_handler}
                    eventHandlerEnabled={h.event_handler_enabled}
                    activeModulations={h.active_modulations}
                    onRefresh={refresh}
                  />
                </div>
              </div>

              <DiagnosisCard host={h.name} />

              <PerfdataPanel
                host={h.name}
                user={user}
                metrics={data.metrics}
                selectedMetric={metric}
                onSelectMetric={(next) => setFilter('metric', next)}
                range={range}
                onSelectRange={(next) => setFilter('range', next)}
                points={perf?.points ?? []}
                stateMarkers={stateMarkers}
                isError={perfIsError}
                error={perfError}
                onRetry={() => void refetchPerf()}
              />

              <ObjectAnnotationsSection
                objectType="host"
                hostName={h.name}
                canOperate={canOperate}
                acknowledged={h.acknowledged}
                acknowledgements={data.acknowledgements}
                downtimes={data.downtimes}
                comments={data.comments}
                onRefresh={refresh}
                onScheduleDowntime={() => setModal({ kind: 'downtime', objectType: 'host' })}
                onAddComment={() => setModal({ kind: 'comment', objectType: 'host' })}
              />

              <div className="grid grid-cols-1 gap-6 xl:grid-cols-2">
                <HostServicesPanel
                  hostName={h.name}
                  services={data.services}
                  canOperate={canOperate}
                  recheckingService={
                    serviceForceCheckMutation.isPending
                      ? serviceForceCheckMutation.variables.description
                      : null
                  }
                  onRecheckService={(svc) => serviceForceCheckMutation.mutate(svc)}
                  onAckService={(svc) => setModal({ kind: 'ack', objectType: 'service', service: svc })}
                />

                <StateHistoryCard
                  title={t('Recent State History')}
                  emptyLabel={t('No transitions yet.')}
                  history={data.history}
                  ownHistory={data.host_history}
                  maxHeightClass="max-h-64"
                  historyLinkTo={outageHistoryPath({ host: h.name })}
                />
              </div>

              {modal && (
                <CommandModal
                  kind={modal.kind}
                  objectType={modal.objectType}
                  hostName={modal.objectType === 'service' ? modal.service.host_name : h.name}
                  serviceDesc={modal.objectType === 'service' ? modal.service.description : undefined}
                  author={user.username}
                  currentAck={
                    modal.objectType === 'service'
                      ? currentAckOf(modal.service)
                      : currentAckOf(h)
                  }
                  onClose={() => setModal(null)}
                  onSuccess={() => {
                    setNotice({ kind: 'success', message: phrase('Command dispatched successfully.') });
                    refresh();
                  }}
                />
              )}
            </>
          );
        })()}
      </QueryStateGuard>
    </div>
  );
};
