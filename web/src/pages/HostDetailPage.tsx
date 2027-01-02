// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useLocation, useParams } from 'react-router-dom';
import { ArrowLeft, BellRing } from 'lucide-react';
import { api, errorText } from '../api/client';
import { invalidateObject, queryKeys } from '../api/queryKeys';
import { useFallbackRefetchInterval } from '../api/sse';
import { hostHasProblem, hostStateName, serviceStateName, type AuthUser } from '../api/types';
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
import { explorePath } from '../explore/selection';
import { phrase, t } from '../i18n/i18n';
import { formatCount } from '../utils/numberFormat';
import { worstFirst } from '../utils/serviceOrder';

/** A host may have thousands of services: its page shows those that matter most. */
const SHOWN_SERVICES = 50;

export const HostDetailPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const { name = '' } = useParams();
  const location = useLocation();
  const qc = useQueryClient();
  const [selectedMetric, setSelectedMetric] = useState('');
  const [range, setRange] = useState<PerfdataRange>('1h');
  const [modal, setModal] = useState<ModalKind>(null);
  const [notice, setNotice] = useState<ToastNotice | null>(null);
  const canOperate = user.role === 'admin' || user.role === 'operator';
  const refetchInterval = useFallbackRefetchInterval(15_000, 30_000);

  // Reset selected metric and open modal whenever navigating to a different host.
  useEffect(() => {
    setSelectedMetric('');
    setModal(null);
    setNotice(null);
  }, [name]);

  const { data, isLoading, isError, error, refetch } = useQuery({
    queryKey: queryKeys.host(name),
    queryFn: () => api.hostDetail(name),
    refetchInterval,
  });

  const metric = selectedMetric || data?.metrics[0] || '';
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
          return (
            <>
              <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-4">
                <div className="flex flex-wrap items-start justify-between gap-4">
                  <div className="space-y-2">
                    <div className="flex flex-wrap items-center gap-2.5">
                      <h1 className="font-mono text-2xl font-bold">{h.name}</h1>
                      <StateBadge state={hostStateName(h.state)} />
                      <StateTypePill stateType={h.state_type} />
                      <StateAge since={h.last_state_change} />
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
                        hasProblem={hostHasProblem(h.state)}
                        isForceCheckPending={forceCheckMutation.isPending}
                        onForceCheck={() => forceCheckMutation.mutate()}
                        onOpenModal={(kind) => setModal(kind)}
                      />
                    )}
                    <Link
                      to={buildNotifySimulatorLink(h.name)}
                      className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium text-slate-700 dark:text-slate-200 hover:bg-slate-100 dark:hover:bg-slate-800"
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
                objectType="host"
                hostName={h.name}
                canOperate={canOperate}
                acknowledged={h.acknowledged}
                acknowledgements={data.acknowledgements}
                downtimes={data.downtimes}
                comments={data.comments}
                onRefresh={refresh}
              />

              <div className="grid grid-cols-1 gap-6 xl:grid-cols-2">
                <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5">
                  <h2 className="mb-3 text-base font-semibold">{t('Services ({count})', { count: data.services.length })}</h2>
                  {data.services.length === 0 && (
                    <p className="text-xs text-slate-600 dark:text-slate-400">
                      {t('No service is defined on this host.')}
                    </p>
                  )}
                  <div className="divide-y divide-slate-200 dark:divide-slate-800">
                    {worstFirst(data.services).slice(0, SHOWN_SERVICES).map((s) => (
                      <div key={s.description} className="flex items-center justify-between gap-3 py-2.5">
                        <div className="min-w-0">
                          <Link
                            to={`/services/${encodeURIComponent(s.host_name)}/${encodeURIComponent(s.description)}`}
                            className="font-mono text-xs font-semibold text-sky-700 dark:text-sky-400 hover:underline"
                          >
                            {s.description}
                          </Link>
                          <div className="truncate font-mono text-[11px] text-slate-600 dark:text-slate-400">
                            {s.output}
                          </div>
                        </div>
                        <StateBadge state={serviceStateName(s.state)} />
                      </div>
                    ))}
                  </div>
                  {data.services.length > SHOWN_SERVICES && (
                    <Link
                      to={explorePath({ host: h.name }, { level: 'service' })}
                      className="mt-3 block text-xs font-semibold text-sky-700 hover:underline dark:text-sky-400"
                    >
                      {t('{shown} of {total} shown: see them all', {
                        shown: formatCount(SHOWN_SERVICES),
                        total: formatCount(data.services.length),
                      })}
                    </Link>
                  )}
                </div>

                <StateHistoryCard
                  title={t('Recent State History')}
                  emptyLabel={t('No transitions yet.')}
                  history={data.history}
                  ownHistory={data.host_history}
                  maxHeightClass="max-h-64"
                />
              </div>

              {modal && (
                <CommandModal
                  kind={modal}
                  objectType="host"
                  hostName={h.name}
                  author={user.username}
                  currentAck={currentAckOf(h)}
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
