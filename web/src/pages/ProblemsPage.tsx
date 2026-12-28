// SPDX-License-Identifier: AGPL-3.0-or-later

import React, { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { Check, ChevronDown, ChevronRight, Clock, RefreshCw } from 'lucide-react';
import { api } from '../api/client';
import type { AuthUser, ProblemSummary } from '../api/types';
import { BusinessImpactBar, ImpactTag, StateBadge, StateTypePill } from '../components/StateBadge';
import { CommandModal, type ModalKind } from '../components/CommandModals';

export const ProblemsPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const { data: problems = [], isLoading } = useQuery({
    queryKey: ['problems'],
    queryFn: api.problems,
    refetchInterval: 4000,
  });
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  const [modal, setModal] = useState<{ kind: ModalKind; target: ProblemSummary } | null>(null);
  const canOperate = user.role === 'admin' || user.role === 'operator';

  const refresh = () => {
    void qc.invalidateQueries({ queryKey: ['problems'] });
    void qc.invalidateQueries({ queryKey: ['overview'] });
  };

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">Root Problems</h1>
          <p className="text-sm text-slate-500 dark:text-slate-400">
            Noise-reduced incident triage — downstream impacts are grouped beneath their causal root problem and ranked by effective business impact.
          </p>
        </div>
        <button onClick={refresh} className="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-800">
          <RefreshCw className="h-3.5 w-3.5" /> Refresh
        </button>
      </div>

      {isLoading ? (
        <div className="py-12 text-center text-sm text-slate-400">Analyzing causal graph…</div>
      ) : problems.length === 0 ? (
        <div className="rounded-2xl border border-emerald-500/30 bg-emerald-500/5 p-12 text-center text-emerald-400">
          Zero root problems detected across the cluster.
        </div>
      ) : (
        <div className="space-y-3">
          {problems.map((p) => {
            const key = `${p.object_type}:${p.host_name}/${p.service_desc || ''}`;
            const isOpen = expanded[key] ?? true;
            const link =
              p.object_type === 'host'
                ? `/hosts/${encodeURIComponent(p.host_name)}`
                : `/services/${encodeURIComponent(p.host_name)}/${encodeURIComponent(p.service_desc || '')}`;
            return (
              <div key={key} className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/80 p-4">
                <div className="flex flex-wrap items-center justify-between gap-3">
                  <div className="flex items-center gap-3">
                    <button
                      onClick={() => setExpanded((prev) => ({ ...prev, [key]: !isOpen }))}
                      className="rounded p-1 text-slate-400 hover:bg-slate-800"
                    >
                      {isOpen ? <ChevronDown className="h-4 w-4" /> : <ChevronRight className="h-4 w-4" />}
                    </button>
                    <StateBadge state={p.state} />
                    <StateTypePill stateType={p.state_type} />
                    <ImpactTag isProblem />
                    <Link to={link} className="font-mono text-sm font-bold text-sky-400 hover:underline">
                      {p.host_name}{p.service_desc ? ` / ${p.service_desc}` : ''}
                    </Link>
                    <span className="rounded bg-slate-800 px-1.5 py-0.5 font-mono text-[10px] text-slate-400">{p.realm}</span>
                    {p.acknowledged && <span className="rounded bg-sky-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-sky-300">ACK</span>}
                    {p.in_downtime && <span className="rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-amber-300">DOWNTIME</span>}
                  </div>

                  <div className="flex items-center gap-4">
                    <BusinessImpactBar value={p.effective_business_impact} base={p.business_impact} />
                    {canOperate && (
                      <div className="flex items-center gap-1.5">
                        <button
                          onClick={async () => {
                            await api.forceCheck(p.object_type, p.host_name, p.service_desc);
                            refresh();
                          }}
                          className="rounded-lg border border-slate-700 px-2.5 py-1 text-[11px] hover:bg-slate-800"
                        >
                          Recheck
                        </button>
                        <button
                          onClick={() => setModal({ kind: 'ack', target: p })}
                          className="inline-flex items-center gap-1 rounded-lg border border-sky-500/40 bg-sky-500/10 px-2.5 py-1 text-[11px] font-medium text-sky-300 hover:bg-sky-500/20"
                        >
                          <Check className="h-3 w-3" /> Ack
                        </button>
                        <button
                          onClick={() => setModal({ kind: 'downtime', target: p })}
                          className="inline-flex items-center gap-1 rounded-lg border border-amber-500/40 bg-amber-500/10 px-2.5 py-1 text-[11px] font-medium text-amber-300 hover:bg-amber-500/20"
                        >
                          <Clock className="h-3 w-3" /> Downtime
                        </button>
                      </div>
                    )}
                  </div>
                </div>

                <div className="mt-2 pl-9 font-mono text-xs text-slate-400">{p.output}</div>

                {isOpen && p.impacts && p.impacts.length > 0 && (
                  <div className="mt-3 ml-9 rounded-xl border border-violet-500/20 bg-violet-500/5 p-3">
                    <div className="mb-1.5 text-[11px] font-semibold uppercase tracking-wider text-violet-300">
                      Suppressed Downstream Impacts ({p.impacts.length})
                    </div>
                    <div className="flex flex-wrap gap-2">
                      {p.impacts.map((imp) => (
                        <span key={imp} className="rounded-md border border-violet-500/30 bg-slate-900 px-2 py-0.5 font-mono text-[11px] text-violet-200">
                          {imp}
                        </span>
                      ))}
                    </div>
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}

      {modal && (
        <CommandModal
          kind={modal.kind}
          objectType={modal.target.object_type}
          hostName={modal.target.host_name}
          serviceDesc={modal.target.service_desc}
          onClose={() => setModal(null)}
          onSuccess={refresh}
        />
      )}
    </div>
  );
};
