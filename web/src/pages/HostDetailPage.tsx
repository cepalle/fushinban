// SPDX-License-Identifier: AGPL-3.0-or-later

import React, { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { ArrowLeft, Check, Clock, MessageSquare, RefreshCw, Send } from 'lucide-react';
import { api } from '../api/client';
import { hostStateName, serviceStateName, type AuthUser } from '../api/types';
import { BusinessImpactBar, ImpactTag, StateBadge, StateTypePill } from '../components/StateBadge';
import { PerfdataChart } from '../components/PerfdataChart';
import { CommandModal, type ModalKind } from '../components/CommandModals';
import { ExtInfoCard } from '../components/ExtInfoCard';
import { ObjectAnnotationsSection, RuntimeControlsStrip } from '../components/ObjectAnnotations';

export const HostDetailPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const { name = '' } = useParams();
  const qc = useQueryClient();
  const [selectedMetric, setSelectedMetric] = useState('');
  const [range, setRange] = useState('1h');
  const [modal, setModal] = useState<ModalKind>(null);
  const canOperate = user.role === 'admin' || user.role === 'operator';

  const { data, isLoading } = useQuery({
    queryKey: ['host', name],
    queryFn: () => api.hostDetail(name),
    refetchInterval: 4000,
  });

  const metric = selectedMetric || data?.metrics?.[0] || '';
  const { data: perf } = useQuery({
    queryKey: ['perfdata', name, '', metric, range],
    queryFn: () => api.perfdata(name, '', metric, range),
    enabled: Boolean(metric),
    refetchInterval: 6000,
  });

  const refresh = () => {
    void qc.invalidateQueries({ queryKey: ['host', name] });
    void qc.invalidateQueries({ queryKey: ['perfdata', name] });
  };

  if (isLoading || !data) {
    return <div className="py-12 text-center text-sm text-slate-400">Loading host details…</div>;
  }
  const h = data.host;

  return (
    <div className="space-y-6">
      <Link to="/hosts" className="inline-flex items-center gap-1.5 text-xs font-medium text-slate-500 dark:text-slate-400 hover:text-sky-400">
        <ArrowLeft className="h-3.5 w-3.5" /> Back to Hosts
      </Link>

      <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-4">
        <div className="flex flex-wrap items-start justify-between gap-4">
          <div className="space-y-2">
            <div className="flex flex-wrap items-center gap-2.5">
              <h1 className="font-mono text-2xl font-bold">{h.name}</h1>
              <StateBadge state={hostStateName(h.state)} />
              <StateTypePill stateType={h.state_type} />
              <ImpactTag isProblem={h.is_problem} isImpact={h.is_impact} />
              <BusinessImpactBar value={h.effective_business_impact} base={h.business_impact} />
            </div>
            <div className="font-mono text-xs text-slate-500 dark:text-slate-400">
              {h.alias} · {h.address} · realm={h.realm} · attempt {h.attempt}/{h.max_attempts}
            </div>
            <div className="rounded-lg bg-slate-100 dark:bg-slate-950 px-3 py-2 font-mono text-xs text-slate-800 dark:text-slate-200">
              {h.output}
            </div>
            {h.source_problems && h.source_problems.length > 0 && (
              <div className="text-xs text-violet-500 dark:text-violet-400">
                Caused by root problem: <span className="font-mono font-semibold">{h.source_problems.join(', ')}</span>
              </div>
            )}
          </div>

          {canOperate && (
            <div className="flex flex-wrap gap-2">
              <button
                type="button"
                onClick={async () => {
                  await api.forceCheck('host', h.name);
                  refresh();
                }}
                className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs hover:bg-slate-100 dark:hover:bg-slate-800"
              >
                <RefreshCw className="h-3.5 w-3.5" /> Force Check
              </button>
              <button
                type="button"
                onClick={() => setModal('ack')}
                className="inline-flex items-center gap-1.5 rounded-lg border border-sky-500/40 bg-sky-500/10 px-3 py-1.5 text-xs text-sky-700 dark:text-sky-300"
              >
                <Check className="h-3.5 w-3.5" /> Ack
              </button>
              <button
                type="button"
                onClick={() => setModal('downtime')}
                className="inline-flex items-center gap-1.5 rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-1.5 text-xs text-amber-700 dark:text-amber-300"
              >
                <Clock className="h-3.5 w-3.5" /> Downtime
              </button>
              <button
                type="button"
                onClick={() => setModal('comment')}
                className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs hover:bg-slate-100 dark:hover:bg-slate-800"
              >
                <MessageSquare className="h-3.5 w-3.5" /> Comment
              </button>
              <button
                type="button"
                onClick={() => setModal('passive')}
                className="inline-flex items-center gap-1.5 rounded-lg border border-indigo-500/40 bg-indigo-500/10 px-3 py-1.5 text-xs text-indigo-700 dark:text-indigo-300"
              >
                <Send className="h-3.5 w-3.5" /> Passive
              </button>
            </div>
          )}
        </div>

        <div className="border-t border-slate-200 dark:border-slate-800 pt-3 space-y-3">
          <ExtInfoCard info={h} />
          <RuntimeControlsStrip
            objectType="host"
            hostName={h.name}
            canOperate={canOperate}
            activeChecksEnabled={h.active_checks_enabled}
            notificationsEnabled={h.notifications_enabled}
            eventHandler={h.event_handler}
            eventHandlerEnabled={h.event_handler_enabled}
            activeModulations={h.active_modulations}
            onRefresh={refresh}
          />
        </div>
      </div>

      {data.metrics.length > 0 && (
        <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap gap-1.5">
              {data.metrics.map((m) => (
                <button
                  key={m}
                  type="button"
                  onClick={() => setSelectedMetric(m)}
                  className={`rounded-lg px-2.5 py-1 font-mono text-xs ${m === metric ? 'bg-sky-600 text-white' : 'bg-slate-200 dark:bg-slate-800 text-slate-700 dark:text-slate-300'}`}
                >
                  {m}
                </button>
              ))}
            </div>
            <div className="flex gap-1">
              {['15m', '1h', '6h', '24h'].map((r) => (
                <button
                  key={r}
                  type="button"
                  onClick={() => setRange(r)}
                  className={`rounded px-2 py-0.5 font-mono text-[11px] ${range === r ? 'bg-slate-700 text-white' : 'text-slate-400'}`}
                >
                  {r}
                </button>
              ))}
            </div>
          </div>
          <PerfdataChart points={perf?.points ?? []} metric={metric} />
        </div>
      )}

      <ObjectAnnotationsSection
        objectType="host"
        hostName={h.name}
        canOperate={canOperate}
        acknowledged={h.acknowledged}
        acknowledgements={data.acknowledgements ?? []}
        downtimes={data.downtimes ?? []}
        comments={data.comments ?? []}
        onRefresh={refresh}
      />

      <div className="grid gap-6 xl:grid-cols-2">
        <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5">
          <h2 className="mb-3 text-base font-semibold">Services ({data.services.length})</h2>
          <div className="divide-y divide-slate-200 dark:divide-slate-800">
            {data.services.map((s) => (
              <div key={s.description} className="flex items-center justify-between gap-3 py-2.5">
                <div className="min-w-0">
                  <Link
                    to={`/services/${encodeURIComponent(s.host_name)}/${encodeURIComponent(s.description)}`}
                    className="font-mono text-xs font-semibold text-sky-600 dark:text-sky-400 hover:underline"
                  >
                    {s.description}
                  </Link>
                  <div className="truncate font-mono text-[11px] text-slate-500 dark:text-slate-400">{s.output}</div>
                </div>
                <StateBadge state={serviceStateName(s.state)} />
              </div>
            ))}
          </div>
        </div>

        <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-4">
          <h2 className="text-base font-semibold">Recent State History</h2>
          <div className="space-y-2 max-h-64 overflow-y-auto">
            {data.history.length === 0 ? (
              <div className="text-xs text-slate-500">No transitions yet.</div>
            ) : (
              data.history.map((e) => (
                <div
                  key={e.id}
                  className="flex items-center justify-between gap-3 rounded-lg bg-slate-100 dark:bg-slate-950/60 px-3 py-2 text-xs"
                >
                  <div className="flex items-center gap-2 min-w-0">
                    <StateBadge state={e.state} />
                    <StateTypePill stateType={e.state_type} />
                    <span className="truncate font-mono text-slate-700 dark:text-slate-300">{e.output}</span>
                  </div>
                  <span className="font-mono text-[10px] text-slate-500 tabular-nums shrink-0">
                    {new Date(e.occurred_at).toLocaleTimeString()}
                  </span>
                </div>
              ))
            )}
          </div>
        </div>
      </div>

      <CommandModal kind={modal} objectType="host" hostName={h.name} onClose={() => setModal(null)} onSuccess={refresh} />
    </div>
  );
};
