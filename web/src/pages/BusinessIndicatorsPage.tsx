// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useRef, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { Check, Copy, FilePlus2, Layers, Play } from 'lucide-react';
import { api } from '../api/client';
import { enterpriseApi, type BPRulePreviewResponse } from '../api/enterprise';
import { queryKeys } from '../api/queryKeys';
import { serviceStateName, type AuthUser } from '../api/types';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { StateBadge } from '../components/StateBadge';

export const BusinessIndicatorsPage: React.FC<{ user?: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const canEditConfig =
    user === undefined ? true : user.role === 'admin' || user.can_manage_config === true;

  const [hostName, setHostName] = useState('business-services');
  const [serviceDesc, setServiceDesc] = useState('E-Commerce-Platform');
  const [expression, setExpression] = useState(
    '(web-01,HTTP Latency | web-02,HTTP Latency) & db-primary,PostgreSQL Connections',
  );
  const [impact, setImpact] = useState(5);
  const [interval, setInterval] = useState(60);
  const [preview, setPreview] = useState<BPRulePreviewResponse | null>(null);
  const [errorMsg, setErrorMsg] = useState('');
  const [copied, setCopied] = useState(false);
  const [copyError, setCopyError] = useState('');
  const [draftMsg, setDraftMsg] = useState('');
  const copyTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(() => {
    return () => {
      if (copyTimerRef.current !== null) {
        clearTimeout(copyTimerRef.current);
        copyTimerRef.current = null;
      }
    };
  }, []);

  const stageDraftMutation = useMutation({
    mutationFn: async () => {
      if (!canEditConfig) {
        throw new Error('Administrator or delegated config editor access is required to stage drafts.');
      }
      if (!preview) throw new Error('Run preview first');
      const rendered = await enterpriseApi.renderConfigBlock({
        path: 'business-indicators.cfg',
        action: 'upsert',
        object_type: 'service',
        host_name: hostName.trim(),
        service_description: serviceDesc.trim(),
        directives: {
          host_name: hostName.trim(),
          service_description: serviceDesc.trim(),
          bp_rule: preview.normalized,
          business_impact: String(impact),
          check_interval: `${interval}s`,
        },
      });
      return enterpriseApi.createConfigDraft({
        title: `Add Business Indicator ${hostName.trim()} / ${serviceDesc.trim()}`,
        changes: [
          {
            path: rendered.path,
            action: 'upsert',
            content: rendered.content,
            previous_content: rendered.previous_content,
            expected_sha256: rendered.expected_sha256,
            summary: `BP rule ${serviceDesc.trim()}`,
          },
        ],
      });
    },
    onSuccess: (d) => {
      setErrorMsg('');
      setDraftMsg(`Staged into draft ${d.id}.`);
      void qc.invalidateQueries({ queryKey: queryKeys.configDrafts });
    },
    onError: (err) => {
      setDraftMsg('');
      setErrorMsg(err instanceof Error ? err.message : 'Staging draft failed');
    },
  });

  const bpServicesQuery = useQuery({
    queryKey: [...queryKeys.services, { bp_only: true }],
    queryFn: () => api.servicesPage({ bp_only: true, limit: 100 }),
  });

  const previewMutation = useMutation({
    mutationFn: () =>
      enterpriseApi.previewBPRule({
        host_name: hostName.trim(),
        service_description: serviceDesc.trim(),
        expression: expression.trim(),
        business_impact: impact,
        check_interval: interval,
      }),
    onSuccess: (res) => {
      setErrorMsg('');
      setCopyError('');
      setPreview(res);
    },
    onError: (err) => {
      setPreview(null);
      setErrorMsg(err instanceof Error ? err.message : 'Preview failed');
    },
  });

  const copyCfg = async () => {
    if (!preview) return;
    setCopyError('');
    try {
      const clipboard: unknown = Reflect.get(navigator, 'clipboard');
      if (
        typeof clipboard !== 'object' ||
        clipboard === null ||
        typeof Reflect.get(clipboard, 'writeText') !== 'function'
      ) {
        throw new Error('Clipboard API unavailable');
      }
      await navigator.clipboard.writeText(preview.generated_cfg);
      setCopied(true);
      if (copyTimerRef.current !== null) {
        clearTimeout(copyTimerRef.current);
      }
      copyTimerRef.current = setTimeout(() => {
        copyTimerRef.current = null;
        setCopied(false);
      }, 1500);
    } catch (err) {
      setCopied(false);
      setCopyError(
        err instanceof Error
          ? `Unable to copy to clipboard: ${err.message}`
          : 'Unable to copy to clipboard. Please copy the generated .cfg manually.',
      );
    }
  };

  const insertSnippet = (snippet: string) => {
    setExpression((prev) => (prev.trim() ? `${prev.trim()} ${snippet}` : snippet));
  };

  const bpServices = bpServicesQuery.data?.items ?? [];

  return (
    <div className="space-y-6">
      <div>
        <h1 className="inline-flex items-center gap-2 text-2xl font-bold tracking-tight">
          <Layers className="h-6 w-6 text-sky-500" aria-hidden="true" />
          Business Indicators &amp; Clusters
        </h1>
        <p className="text-sm text-slate-500 dark:text-slate-400">
          Combine host and service checks into high-level business indicators using Shinken bp_rule expressions, with live evaluation.
        </p>
      </div>

      <div className="grid gap-6 lg:grid-cols-2">
        <div className="space-y-4 rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5">
          <h2 className="text-base font-semibold">Cluster Rule Builder</h2>
          <div className="grid gap-3 sm:grid-cols-2">
            <label className="space-y-1 text-xs">
              <span className="text-slate-500">Virtual Host</span>
              <input
                type="text"
                value={hostName}
                onChange={(e) => setHostName(e.target.value)}
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5"
              />
            </label>
            <label className="space-y-1 text-xs">
              <span className="text-slate-500">Indicator Name</span>
              <input
                type="text"
                value={serviceDesc}
                onChange={(e) => setServiceDesc(e.target.value)}
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5"
              />
            </label>
            <label className="space-y-1 text-xs">
              <span className="text-slate-500">Business Impact (0–5)</span>
              <input
                type="number"
                min={0}
                max={5}
                value={impact}
                onChange={(e) => setImpact(Number(e.target.value))}
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5"
              />
            </label>
            <label className="space-y-1 text-xs">
              <span className="text-slate-500">Check Interval (s)</span>
              <input
                type="number"
                min={10}
                value={interval}
                onChange={(e) => setInterval(Number(e.target.value))}
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5"
              />
            </label>
          </div>

          <div className="space-y-1.5">
            <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
              <span className="text-slate-500">Expression (bp_rule)</span>
              <div className="flex flex-wrap gap-1">
                {(['&', '|', '2 of: h1,s1, h2,s2, h3,s3', 'h:web,HTTP'] as const).map((op) => (
                  <button
                    key={op}
                    type="button"
                    onClick={() => insertSnippet(op)}
                    className="rounded border border-slate-300 dark:border-slate-700 px-2 py-0.5 font-mono text-[10px] hover:bg-slate-100 dark:hover:bg-slate-800"
                  >
                    + {op}
                  </button>
                ))}
              </div>
            </div>
            <textarea
              rows={4}
              value={expression}
              onChange={(e) => setExpression(e.target.value)}
              className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950/60 p-3 font-mono text-xs"
            />
          </div>

          {errorMsg && (
            <div
              role="alert"
              className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-600 dark:text-rose-400"
            >
              {errorMsg}
            </div>
          )}

          <button
            type="button"
            disabled={previewMutation.isPending || !expression.trim()}
            onClick={() => previewMutation.mutate()}
            className="inline-flex items-center gap-1.5 rounded-lg bg-sky-600 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-50"
          >
            <Play className="h-3.5 w-3.5" aria-hidden="true" />
            Evaluate Live Preview
          </button>
        </div>

        <div className="space-y-4 rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5">
          <div className="flex items-center justify-between gap-2">
            <h2 className="text-base font-semibold">Live Result &amp; Generated Config</h2>
            {preview && <StateBadge state={preview.state} />}
          </div>
          <QueryStateGuard
            isLoading={previewMutation.isPending}
            isError={previewMutation.isError}
            error={previewMutation.error}
            hasData={preview !== null}
            loadingLabel="Evaluating cluster expression…"
            title="Unable to evaluate cluster expression"
            onRetry={() => {
              if (expression.trim()) previewMutation.mutate();
            }}
          >
            {!preview ? (
              <div className="py-12 text-center text-xs text-slate-500">
                Click “Evaluate Live Preview” to test your cluster expression against live states.
              </div>
            ) : (
              <div className="space-y-3 text-xs">
                <div className="rounded-lg bg-slate-50 dark:bg-slate-950/60 p-3 font-mono">
                  <div className="text-[10px] uppercase text-slate-500">Normalized Expression</div>
                  <div className="mt-0.5">{preview.normalized}</div>
                </div>
                <div className="rounded-lg bg-slate-50 dark:bg-slate-950/60 p-3">
                  <div className="text-[10px] uppercase text-slate-500">Explanation</div>
                  <div className="mt-0.5 font-mono">{preview.explanation || '—'}</div>
                </div>
                <div>
                  <div className="mb-1.5 flex items-center justify-between">
                    <span className="text-[10px] uppercase text-slate-500">Generated .cfg block</span>
                    <div className="flex items-center gap-1.5">
                      {canEditConfig && (
                        <button
                          type="button"
                          disabled={stageDraftMutation.isPending}
                          onClick={() => stageDraftMutation.mutate()}
                          className="inline-flex items-center gap-1 rounded border border-sky-500/40 bg-sky-500/10 px-2 py-0.5 text-[11px] font-medium text-sky-700 dark:text-sky-300 disabled:opacity-50"
                        >
                          <FilePlus2 className="h-3 w-3" aria-hidden="true" />
                          Stage to Draft
                        </button>
                      )}
                      <button
                        type="button"
                        onClick={() => void copyCfg()}
                        className="inline-flex items-center gap-1 rounded border border-slate-300 dark:border-slate-700 px-2 py-0.5 text-[11px]"
                      >
                        {copied ? <Check className="h-3 w-3 text-emerald-500" /> : <Copy className="h-3 w-3" />}
                        {copied ? 'Copied' : 'Copy'}
                      </button>
                    </div>
                  </div>
                  {copyError && (
                    <div
                      role="alert"
                      className="mb-2 rounded border border-amber-500/40 bg-amber-500/10 px-2.5 py-1 text-[11px] text-amber-800 dark:text-amber-300"
                    >
                      {copyError}
                    </div>
                  )}
                  {draftMsg && (
                    <div
                      role="status"
                      className="mb-2 rounded border border-emerald-500/30 bg-emerald-500/10 px-2.5 py-1 text-[11px] text-emerald-700 dark:text-emerald-300"
                    >
                      {draftMsg}{' '}
                      <Link to="/config?section=drafts" className="underline font-semibold">
                        Open Change Drafts
                      </Link>
                    </div>
                  )}
                  <pre className="overflow-x-auto rounded-lg bg-slate-950 p-3 font-mono text-[11px] text-slate-200">
                    {preview.generated_cfg}
                  </pre>
                </div>
              </div>
            )}
          </QueryStateGuard>
        </div>
      </div>

      <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5">
        <h2 className="mb-3 text-base font-semibold">Active Business Indicators ({bpServices.length})</h2>
        <QueryStateGuard
          isLoading={bpServicesQuery.isLoading}
          isError={bpServicesQuery.isError}
          error={bpServicesQuery.error}
          hasData={bpServicesQuery.data !== undefined}
          loadingLabel="Loading active business indicators…"
          title="Unable to load active business indicators"
          onRetry={() => void bpServicesQuery.refetch()}
        >
          {bpServices.length === 0 ? (
            <p className="text-xs text-slate-500">No bp_rule services configured yet.</p>
          ) : (
            <div className="divide-y divide-slate-100 dark:divide-slate-800/70 text-xs">
              {bpServices.map((svc) => (
                <div key={`${svc.host_name}/${svc.description}`} className="flex flex-wrap items-center justify-between gap-2 py-2.5">
                  <div>
                    <span className="font-mono font-semibold">{svc.host_name}</span>
                    <span className="text-slate-500"> / {svc.description}</span>
                    {svc.bp_rule && (
                      <div className="font-mono text-[11px] text-slate-500">{svc.bp_rule}</div>
                    )}
                  </div>
                  <StateBadge state={serviceStateName(svc.state)} />
                </div>
              ))}
            </div>
          )}
        </QueryStateGuard>
      </div>
    </div>
  );
};
