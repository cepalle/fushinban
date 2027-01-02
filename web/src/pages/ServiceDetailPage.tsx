// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useLocation, useParams } from 'react-router-dom';
import { ArrowLeft, BellRing } from 'lucide-react';
import { api, errorText } from '../api/client';
import { invalidateObject, queryKeys } from '../api/queryKeys';
import { useFallbackRefetchInterval } from '../api/sse';
import { serviceHasProblem, serviceStateName, type AuthUser } from '../api/types';
import { BusinessImpactBar, ImpactTag, StateBadge, StateTypePill } from '../components/StateBadge';
import { CommandModal, type ModalKind } from '../components/CommandModals';
import { currentAckOf } from '../components/commands/commandModalMachine';
import { DiagnosisCard, PlaceLinks } from '../components/diagnosis/DiagnosisCard';
import { ExtInfoCard } from '../components/ExtInfoCard';
import { ObjectAnnotationsSection, RuntimeControlsStrip } from '../components/ObjectAnnotations';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { ToastBanner, type ToastNotice } from '../components/ToastBanner';
import { ObjectCommandBar } from '../components/detail/ObjectCommandBar';
import { buildNotifySimulatorLink } from '../components/operations/notifyDiagPure';
import { LongOutputPanel } from '../components/detail/LongOutputPanel';
import { PerfdataPanel, type PerfdataRange } from '../components/detail/PerfdataPanel';
import { StateHistoryCard } from '../components/detail/StateHistoryCard';
import { StateAge, Timestamp } from '../components/Timestamp';
import { graphNodePath, listReturnPath } from '../utils/objectLink';
import { phrase, t } from '../i18n/i18n';

export const ServiceDetailPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const { host = '', service = '' } = useParams();
  const location = useLocation();
  const qc = useQueryClient();
  const [selectedMetric, setSelectedMetric] = useState('');
  const [range, setRange] = useState<PerfdataRange>('1h');
  const [modal, setModal] = useState<ModalKind>(null);
  const [notice, setNotice] = useState<ToastNotice | null>(null);
  const canOperate = user.role === 'admin' || user.role === 'operator';
  const refetchInterval = useFallbackRefetchInterval(15_000, 30_000);

  // Reset selected metric and open modal whenever navigating between different services/hosts.
  useEffect(() => {
    setSelectedMetric('');
    setModal(null);
    setNotice(null);
  }, [host, service]);

  const { data, isLoading, isError, error, refetch } = useQuery({
    queryKey: queryKeys.service(host, service),
    queryFn: () => api.serviceDetail(host, service),
    refetchInterval,
  });

  const metric = selectedMetric || data?.metrics[0] || '';
  const {
    data: perf,
    isError: perfIsError,
    error: perfError,
    refetch: refetchPerf,
  } = useQuery({
    queryKey: queryKeys.perfdata(host, service, metric, range),
    queryFn: () => api.perfdata(host, service, metric, range),
    enabled: Boolean(metric),
    refetchInterval,
  });

  const refresh = () => {
    void invalidateObject(qc, 'service', host, service);
  };

  const forceCheckMutation = useMutation({
    mutationFn: () => api.forceCheck('service', host, service),
    onSuccess: () => {
      setNotice({ kind: 'success', message: phrase('Forced check scheduled for {host} / {service}.', { host, service }) });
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
        to={listReturnPath('/services', location.state)}
        className="inline-flex items-center gap-1.5 text-xs font-medium text-slate-600 dark:text-slate-400 hover:text-sky-500"
      >
        <ArrowLeft className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Back to Services')}
      </Link>

      <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />

      <QueryStateGuard
        isLoading={isLoading}
        isError={isError}
        error={error}
        hasData={Boolean(data)}
        loadingLabel={t('Loading service details…')}
        title={t('Unable to load service {host} / {service}', { host, service })}
        onRetry={() => void refetch()}
      >
        {data && (() => {
          const s = data.service;
          return (
            <>
              <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-4">
                <div className="flex flex-wrap items-start justify-between gap-4">
                  <div className="space-y-2 max-w-3xl">
                    <div className="flex flex-wrap items-center gap-2.5">
                      <h1 className="font-mono text-2xl font-bold">{s.description}</h1>
                      <StateBadge state={serviceStateName(s.state)} />
                      <StateTypePill stateType={s.state_type} />
                      <StateAge since={s.last_state_change} />
                      <ImpactTag
                        isProblem={s.is_problem}
                        isImpact={s.is_impact}
                        isBP={Boolean(s.bp_rule)}
                      />
                      <BusinessImpactBar
                        value={s.effective_business_impact}
                        base={s.business_impact}
                      />
                    </div>
                    <div className="font-mono text-xs text-slate-600 dark:text-slate-400">
                      {t('host:')}{' '}
                      <Link
                        to={`/hosts/${encodeURIComponent(s.host_name)}`}
                        className="text-sky-700 dark:text-sky-400 underline"
                      >
                        {s.host_name}
                      </Link>{' '}· realm={s.realm} ·{' '}
                      {t('attempt {attempt}/{max}', { attempt: s.attempt, max: s.max_attempts })}
                      {s.last_check && (
                        <>
                          {' · '}
                          {t('last check')}{' '}
                          <Timestamp value={s.last_check} />
                        </>
                      )}
                    </div>
                    <PlaceLinks host={s.host_name} service={s.description} />
                    <div className="rounded-lg bg-slate-100 dark:bg-slate-950 px-3 py-2 font-mono text-xs text-slate-800 dark:text-slate-200">
                      {s.output}
                    </div>
                    <LongOutputPanel
                      longOutput={s.long_output}
                      resetKey={`${s.host_name}/${s.description}`}
                    />

                    {s.bp_rule && (
                      <div className="rounded-xl border border-sky-500/30 bg-sky-500/10 p-3 text-xs space-y-1">
                        <div className="font-semibold uppercase tracking-wider text-sky-700 dark:text-sky-300 text-[10px]">
                          {t('Business Process Rule')}
                        </div>
                        <div className="font-mono text-sky-900 dark:text-sky-100">{s.bp_rule}</div>
                        {s.bp_explanation && (
                          <div className="font-mono text-[11px] text-slate-600 dark:text-slate-300">
                            {s.bp_explanation}
                          </div>
                        )}
                      </div>
                    )}

                    {s.source_problems && s.source_problems.length > 0 && (
                      <div className="text-xs text-violet-700 dark:text-violet-400">
                        {t('Root cause:')}{' '}
                        {s.source_problems.map((node, i) => (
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
                        hasProblem={serviceHasProblem(s.state)}
                        isForceCheckPending={forceCheckMutation.isPending}
                        onForceCheck={() => forceCheckMutation.mutate()}
                        onOpenModal={(kind) => setModal(kind)}
                      />
                    )}
                    <Link
                      to={buildNotifySimulatorLink(s.host_name, s.description)}
                      className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium text-slate-700 dark:text-slate-200 hover:bg-slate-100 dark:hover:bg-slate-800"
                    >
                      <BellRing className="h-3.5 w-3.5 text-sky-600 dark:text-sky-400" aria-hidden="true" />
                      {t('Simulate Alerts')}
                    </Link>
                  </div>
                </div>

                <div className="border-t border-slate-200 dark:border-slate-800 pt-3 space-y-3">
                  <ExtInfoCard info={s} />
                  <RuntimeControlsStrip
                    objectType="service"
                    hostName={s.host_name}
                    serviceDesc={s.description}
                    canOperate={canOperate}
                    activeChecksEnabled={s.active_checks_enabled}
                    passiveChecksEnabled={s.passive_checks_enabled}
                    notificationsEnabled={s.notifications_enabled}
                    eventHandler={s.event_handler}
                    eventHandlerEnabled={s.event_handler_enabled}
                    activeModulations={s.active_modulations}
                    onRefresh={refresh}
                  />
                </div>
              </div>

              <DiagnosisCard host={s.host_name} service={s.description} />

              <PerfdataPanel
                host={s.host_name}
                service={s.description}
                metrics={data.metrics}
                selectedMetric={metric}
                onSelectMetric={setSelectedMetric}
                range={range}
                onSelectRange={setRange}
                points={perf?.points ?? []}
                isError={perfIsError}
                error={perfError}
                onRetry={() => void refetchPerf()}
              />

              <ObjectAnnotationsSection
                objectType="service"
                hostName={s.host_name}
                serviceDesc={s.description}
                canOperate={canOperate}
                acknowledged={s.acknowledged}
                acknowledgements={data.acknowledgements}
                downtimes={data.downtimes}
                comments={data.comments}
                onRefresh={refresh}
              />

              <StateHistoryCard
                title={t('State Transitions')}
                emptyLabel={t('No state transitions recorded yet.')}
                history={data.history}
                maxHeightClass="max-h-72"
              />

              {modal && (
                <CommandModal
                  kind={modal}
                  objectType="service"
                  hostName={s.host_name}
                  serviceDesc={s.description}
                  author={user.username}
                  currentAck={currentAckOf(s)}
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
