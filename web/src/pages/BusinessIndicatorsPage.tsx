// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useRef, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useSearchParams } from 'react-router-dom';
import {
  Check,
  Copy,
  FilePlus2,
  GitBranch,
  Layers,
  Play,
  Plus,
  Search,
} from 'lucide-react';
import { api, getErrorMessage } from '../api/client';
import { enterpriseApi, type BPRulePreviewResponse } from '../api/enterprise';
import { queryKeys } from '../api/queryKeys';
import { serviceStateName, type AuthUser, type ServiceStatus } from '../api/types';
import { BPRuleLogicTree } from '../components/bp/BPRuleLogicTree';
import { HelpLink } from '../components/HelpLink';
import { InspectLink } from '../components/inspector/InspectLink';
import { inspectObject } from '../components/inspector/inspectTarget';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { StateBadge } from '../components/StateBadge';
import { useClipboardCopy } from '../hooks/useClipboardCopy';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import {
  insertAtCursor,
  nextWhatIfOverride,
  type BPOverrideState,
} from '../utils/bpRuleTree';
import { t } from '../i18n/i18n';

interface PreviewRequest {
  readonly host_name: string;
  readonly service_description: string;
  readonly expression: string;
  readonly business_impact: number;
  readonly check_interval: number;
}

export const BusinessIndicatorsPage: React.FC<{ user?: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const [searchParams] = useSearchParams();
  const paramHost = searchParams.get('host')?.trim() ?? '';
  const paramService = searchParams.get('service')?.trim() ?? '';
  const loadedParamKeyRef = useRef('');
  const canEditConfig =
    user === undefined ? true : user.role === 'admin' || user.can_manage_config === true;

  const builderRef = useRef<HTMLDivElement>(null);
  const exprRef = useRef<HTMLTextAreaElement>(null);

  const [hostName, setHostName] = useState('business-services');
  const [serviceDesc, setServiceDesc] = useState('E-Commerce-Platform');
  const [expression, setExpression] = useState(
    '(web-01,HTTP Latency | web-02,HTTP Latency) & db-primary,PostgreSQL Connections',
  );
  const [impact, setImpact] = useState(5);
  const [checkInterval, setCheckInterval] = useState(60);
  const [preview, setPreview] = useState<BPRulePreviewResponse | null>(null);
  const [previewedExpression, setPreviewedExpression] = useState('');
  const [previewedHost, setPreviewedHost] = useState('');
  const [whatIfOverrides, setWhatIfOverrides] = useState<Record<string, BPOverrideState>>({});
  const [draftErrorMsg, setDraftErrorMsg] = useState('');
  const [draftMsg, setDraftMsg] = useState('');
  const [refPickerOpen, setRefPickerOpen] = useState(false);
  const [refSearch, setRefSearch] = useState('');
  const debouncedRefSearch = useDebouncedValue(refSearch.trim(), 200);
  const { copied, copyError, copy, reset: resetCopy } = useClipboardCopy(1500);

  const refServicesQuery = useQuery({
    queryKey: [...queryKeys.services, 'bp-ref-picker', debouncedRefSearch],
    queryFn: () => api.servicesPage({ q: debouncedRefSearch || undefined, limit: 20 }),
    enabled: refPickerOpen,
  });

  const refHostsQuery = useQuery({
    queryKey: [...queryKeys.hosts, 'bp-ref-picker', debouncedRefSearch],
    queryFn: () => api.hostsPage({ q: debouncedRefSearch || undefined, limit: 10 }),
    enabled: refPickerOpen,
  });

  const stageDraftMutation = useMutation({
    mutationFn: async () => {
      if (!canEditConfig) {
        throw new Error(t('Administrator or delegated config editor access is required to stage drafts.'));
      }
      if (!preview) throw new Error(t('Run preview first'));
      const rendered = await enterpriseApi.renderConfigBlock({
        path: 'business-indicators.cfg',
        action: 'upsert',
        object_type: 'service',
        host_name: hostName.trim(),
        service_description: serviceDesc.trim(),
        directives: {
          host_name: hostName.trim(),
          service_description: serviceDesc.trim(),
          bp_rule: previewedExpression || expression.trim() || preview.normalized,
          business_impact: String(impact),
          check_interval: `${checkInterval}s`,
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
      setDraftErrorMsg('');
      setDraftMsg(t('Staged into draft {id}.', { id: d.id }));
      void qc.invalidateQueries({ queryKey: queryKeys.configDrafts });
    },
    onError: (err) => {
      setDraftMsg('');
      setDraftErrorMsg(getErrorMessage(err, t('Staging draft failed')));
    },
  });

  const bpServicesQuery = useQuery({
    queryKey: [...queryKeys.services, { bp_only: true }],
    queryFn: () => api.servicesPage({ bp_only: true, limit: 100 }),
  });

  const previewMutation = useMutation({
    mutationFn: (req: PreviewRequest) => enterpriseApi.previewBPRule(req),
    onSuccess: (res, req) => {
      setDraftErrorMsg('');
      setWhatIfOverrides({});
      resetCopy();
      setPreview(res);
      setPreviewedExpression(req.expression);
      setPreviewedHost(req.host_name || 'business-services');
    },
    onError: () => {
      setPreview(null);
      setPreviewedExpression('');
      setPreviewedHost('');
      setWhatIfOverrides({});
    },
  });

  const triggerPreview = (override?: Partial<PreviewRequest>) => {
    const req: PreviewRequest = {
      host_name: (override?.host_name ?? hostName).trim(),
      service_description: (override?.service_description ?? serviceDesc).trim(),
      expression: (override?.expression ?? expression).trim(),
      business_impact: override?.business_impact ?? impact,
      check_interval: override?.check_interval ?? checkInterval,
    };
    if (!req.expression) return;
    previewMutation.mutate(req);
  };

  const insertIntoExpression = (snippet: string) => {
    const el = exprRef.current;
    const start = el ? el.selectionStart : expression.length;
    const end = el ? el.selectionEnd : expression.length;
    const { next, cursor } = insertAtCursor(expression, snippet, start, end);
    setExpression(next);
    if (el) {
      el.focus();
      requestAnimationFrame(() => {
        el.setSelectionRange(cursor, cursor);
      });
    }
  };

  const loadIntoBuilder = (svc: ServiceStatus) => {
    const rule = svc.bp_rule ?? '';
    setHostName(svc.host_name);
    setServiceDesc(svc.description);
    setExpression(rule);
    setImpact(svc.business_impact);
    setWhatIfOverrides({});
    setDraftMsg('');
    setDraftErrorMsg('');
    if (rule.trim()) {
      triggerPreview({
        host_name: svc.host_name,
        service_description: svc.description,
        expression: rule,
        business_impact: svc.business_impact,
      });
    }
    if (builderRef.current && typeof builderRef.current.scrollIntoView === 'function') {
      builderRef.current.scrollIntoView({ behavior: 'smooth', block: 'start' });
    }
  };

  const toggleLeafOverride = (leafKey: string) => {
    setWhatIfOverrides((prev) => {
      const next = nextWhatIfOverride(prev[leafKey]);
      if (next === undefined) {
        const copyMap: Record<string, BPOverrideState> = {};
        for (const [k, v] of Object.entries(prev)) {
          if (k !== leafKey) copyMap[k] = v;
        }
        return copyMap;
      }
      return { ...prev, [leafKey]: next };
    });
  };

  const bpServices = bpServicesQuery.data?.items ?? [];
  const refServices = refServicesQuery.data?.items ?? [];
  const refHosts = refHostsQuery.data?.items ?? [];

  // Pre-load a BP service into the simulator when opened via `/business-indicators?host=...&service=...`.
  useEffect(() => {
    if (!paramHost || !paramService) return;
    if (!bpServicesQuery.data) return;
    const targetKey = `${paramHost}\0${paramService}`;
    if (loadedParamKeyRef.current === targetKey) return;
    loadedParamKeyRef.current = targetKey;

    const match = bpServicesQuery.data.items.find(
      (svc) => svc.host_name === paramHost && svc.description === paramService,
    );
    if (match) {
      const rule = match.bp_rule ?? '';
      setHostName(match.host_name);
      setServiceDesc(match.description);
      setExpression(rule);
      setImpact(match.business_impact);
      setWhatIfOverrides({});
      setDraftMsg('');
      setDraftErrorMsg('');
      if (rule.trim()) {
        previewMutation.mutate({
          host_name: match.host_name,
          service_description: match.description,
          expression: rule,
          business_impact: match.business_impact,
          check_interval: checkInterval,
        });
      }
      return;
    }
    setHostName(paramHost);
    setServiceDesc(paramService);
  }, [paramHost, paramService, bpServicesQuery.data, checkInterval, previewMutation]);

  return (
    <div className="space-y-6">
      <div>
        <div className="flex items-center gap-2">
          <h1 className="inline-flex items-center gap-2 text-2xl font-bold tracking-tight">
            <Layers className="h-6 w-6 text-sky-500" aria-hidden="true" />
            {t('Business Indicators & Clusters')}
          </h1>
          <HelpLink
            page="configuration"
            anchor={{ en: 'business-services', fr: 'services-métier' }}
            topic={t('Business Indicators & Clusters')}
          />
        </div>
        <p className="text-sm text-slate-600 dark:text-slate-400">
          {t('Combine host and service checks into high-level business indicators using Shinken bp_rule expressions, with live evaluation.')}
        </p>
      </div>

      <div ref={builderRef} className="grid grid-cols-1 gap-6 lg:grid-cols-2">
        <div className="space-y-4 rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5">
          <h2 className="text-base font-semibold">{t('Cluster Rule Builder')}</h2>
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <label className="space-y-1 text-xs">
              <span className="text-slate-600 dark:text-slate-400">{t('Virtual Host')}</span>
              <input
                type="text"
                value={hostName}
                onChange={(e) => setHostName(e.target.value)}
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5"
              />
            </label>
            <label className="space-y-1 text-xs">
              <span className="text-slate-600 dark:text-slate-400">{t('Indicator Name')}</span>
              <input
                type="text"
                value={serviceDesc}
                onChange={(e) => setServiceDesc(e.target.value)}
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5"
              />
            </label>
            <label className="space-y-1 text-xs">
              <span className="text-slate-600 dark:text-slate-400">{t('Business Impact (0–5)')}</span>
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
              <span className="text-slate-600 dark:text-slate-400">{t('Check Interval (s)')}</span>
              <input
                type="number"
                min={10}
                value={checkInterval}
                onChange={(e) => setCheckInterval(Number(e.target.value))}
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5"
              />
            </label>
          </div>

          <div className="space-y-2">
            <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
              <span className="text-slate-600 dark:text-slate-400">{t('Expression (bp_rule)')}</span>
              <div className="flex flex-wrap items-center gap-1">
                {(['&', '|', '!', '2 of: h1,s1, h2,s2, h3,s3', 'h:web,HTTP'] as const).map((op) => (
                  <button
                    key={op}
                    type="button"
                    onClick={() => insertIntoExpression(op)}
                    className="rounded border border-slate-300 dark:border-slate-700 px-2 py-0.5 font-mono text-[10px] hover:bg-slate-100 dark:hover:bg-slate-800"
                  >
                    + {op}
                  </button>
                ))}
                <button
                  type="button"
                  aria-expanded={refPickerOpen}
                  onClick={() => setRefPickerOpen((prev) => !prev)}
                  className={`inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[10px] font-medium transition-colors ${
                    refPickerOpen
                      ? 'border-sky-500/60 bg-sky-500/15 text-sky-800 dark:text-sky-200'
                      : 'border-sky-500/40 bg-sky-500/10 text-sky-700 hover:bg-sky-500/20 dark:text-sky-300'
                  }`}
                >
                  <Plus className="h-3 w-3" aria-hidden="true" />
                  {t('Insert host / service ref')}
                </button>
              </div>
            </div>

            {refPickerOpen && (
              <div className="space-y-2 rounded-xl border border-slate-200 bg-slate-50/80 p-2.5 text-xs dark:border-slate-700 dark:bg-slate-950/70">
                <div className="relative">
                  <Search
                    className="pointer-events-none absolute left-2.5 top-2 h-3.5 w-3.5 text-slate-400"
                    aria-hidden="true"
                  />
                  <input
                    type="text"
                    aria-label={t('Search host or service to insert')}
                    placeholder={t('Search host or service to insert…')}
                    value={refSearch}
                    onChange={(e) => setRefSearch(e.target.value)}
                    className="h-8 w-full rounded-lg border border-slate-300 bg-white pl-8 pr-3 font-mono text-xs placeholder:font-sans focus:border-sky-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900"
                  />
                </div>
                <div className="max-h-40 space-y-1 overflow-y-auto">
                  {refServicesQuery.isLoading || refHostsQuery.isLoading ? (
                    <p className="px-2 py-1 text-slate-500 dark:text-slate-400">{t('Loading…')}</p>
                  ) : refServices.length === 0 && refHosts.length === 0 ? (
                    <p className="px-2 py-1 text-slate-500 dark:text-slate-400">{t('No matches')}</p>
                  ) : (
                    <>
                      {refServices.map((svc) => {
                        const refToken = `${svc.host_name},${svc.description}`;
                        return (
                          <button
                            key={`svc:${refToken}`}
                            type="button"
                            onClick={() => insertIntoExpression(refToken)}
                            className="flex w-full items-center justify-between gap-2 rounded-lg px-2 py-1 text-left font-mono text-[11px] hover:bg-sky-500/10"
                          >
                            <span className="truncate">{refToken}</span>
                            <StateBadge state={serviceStateName(svc.state)} />
                          </button>
                        );
                      })}
                      {refHosts.map((host) => (
                        <button
                          key={`host:${host.name}`}
                          type="button"
                          onClick={() => insertIntoExpression(host.name)}
                          className="flex w-full items-center justify-between gap-2 rounded-lg px-2 py-1 text-left font-mono text-[11px] hover:bg-sky-500/10"
                        >
                          <span className="truncate">{host.name}</span>
                          <span className="rounded bg-slate-200 px-1.5 py-0.5 font-sans text-[10px] text-slate-600 dark:bg-slate-800 dark:text-slate-400">
                            {t('Host')}
                          </span>
                        </button>
                      ))}
                    </>
                  )}
                </div>
              </div>
            )}

            <textarea
              ref={exprRef}
              aria-label={t('Expression (bp_rule)')}
              rows={4}
              value={expression}
              onChange={(e) => setExpression(e.target.value)}
              className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950/60 p-3 font-mono text-xs"
            />
          </div>

          {draftErrorMsg && (
            <div
              role="alert"
              className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-800 dark:text-rose-400"
            >
              {draftErrorMsg}
            </div>
          )}

          <button
            type="button"
            disabled={previewMutation.isPending || !expression.trim()}
            onClick={() => triggerPreview()}
            className="inline-flex items-center gap-1.5 rounded-lg bg-sky-700 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
          >
            <Play className="h-3.5 w-3.5" aria-hidden="true" />
            {t('Evaluate Live Preview')}
          </button>
        </div>

        <div className="space-y-4 rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5">
          <div className="flex items-center justify-between gap-2">
            <h2 className="text-base font-semibold">{t('Live Result & Generated Config')}</h2>
            {preview && <StateBadge state={preview.state} />}
          </div>
          <QueryStateGuard
            isLoading={previewMutation.isPending}
            isError={previewMutation.isError}
            error={previewMutation.error}
            hasData={preview !== null}
            loadingLabel={t('Evaluating cluster expression…')}
            title={t('Unable to evaluate cluster expression')}
            onRetry={() => triggerPreview()}
          >
            {!preview ? (
              <div className="py-12 text-center text-xs text-slate-600 dark:text-slate-400">
                {t('Click “Evaluate Live Preview” to test your cluster expression against live states.')}
              </div>
            ) : (
              <div className="space-y-3 text-xs">
                <BPRuleLogicTree
                  expression={previewedExpression || preview.normalized || expression}
                  dependencies={preview.dependencies}
                  resolvedRefs={preview.resolved_refs}
                  boundHost={previewedHost}
                  overrides={whatIfOverrides}
                  onToggleOverride={toggleLeafOverride}
                  onResetOverrides={() => setWhatIfOverrides({})}
                />

                <div className="rounded-lg bg-slate-50 dark:bg-slate-950/60 p-3 font-mono">
                  <div className="text-[10px] uppercase text-slate-600 dark:text-slate-400">{t('Normalized Expression')}</div>
                  <div className="mt-0.5">{preview.normalized}</div>
                </div>
                <div className="rounded-lg bg-slate-50 dark:bg-slate-950/60 p-3">
                  <div className="text-[10px] uppercase text-slate-600 dark:text-slate-400">{t('Explanation')}</div>
                  <div className="mt-0.5 font-mono">{preview.explanation || '—'}</div>
                </div>
                <div>
                  <div className="mb-1.5 flex items-center justify-between">
                    <span className="text-[10px] uppercase text-slate-600 dark:text-slate-400">{t('Generated .cfg block')}</span>
                    <div className="flex items-center gap-1.5">
                      {canEditConfig && (
                        <button
                          type="button"
                          disabled={stageDraftMutation.isPending}
                          onClick={() => stageDraftMutation.mutate()}
                          className="inline-flex items-center gap-1 rounded border border-sky-500/40 bg-sky-500/10 px-2 py-0.5 text-[11px] font-medium text-sky-700 dark:text-sky-300 disabled:opacity-50"
                        >
                          <FilePlus2 className="h-3 w-3" aria-hidden="true" />
                          {t('Stage to Draft')}
                        </button>
                      )}
                      <button
                        type="button"
                        onClick={() => void copy(preview.generated_cfg)}
                        className="inline-flex items-center gap-1 rounded border border-slate-300 dark:border-slate-700 px-2 py-0.5 text-[11px]"
                      >
                        {copied ? <Check className="h-3 w-3 text-emerald-500" /> : <Copy className="h-3 w-3" />}
                        {copied ? t('Copied') : t('Copy')}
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
                      className="mb-2 rounded border border-emerald-500/30 bg-emerald-500/10 px-2.5 py-1 text-[11px] text-emerald-800 dark:text-emerald-300"
                    >
                      {draftMsg}{' '}
                      <Link to="/config?section=drafts" className="underline font-semibold">
                        {t('Open Change Drafts')}
                      </Link>
                    </div>
                  )}
                  <pre tabIndex={0} className="overflow-x-auto rounded-lg bg-slate-950 p-3 font-mono text-[11px] text-slate-200">
                    {preview.generated_cfg}
                  </pre>
                </div>
              </div>
            )}
          </QueryStateGuard>
        </div>
      </div>

      <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5">
        <h2 className="mb-3 text-base font-semibold">{t('Active Business Indicators ({count})', { count: bpServices.length })}</h2>
        <QueryStateGuard
          isLoading={bpServicesQuery.isLoading}
          isError={bpServicesQuery.isError}
          error={bpServicesQuery.error}
          hasData={bpServicesQuery.data !== undefined}
          loadingLabel={t('Loading active business indicators…')}
          title={t('Unable to load active business indicators')}
          onRetry={() => void bpServicesQuery.refetch()}
        >
          {bpServices.length === 0 ? (
            <p className="text-xs text-slate-600 dark:text-slate-400">{t('No bp_rule services configured yet.')}</p>
          ) : (
            <div className="divide-y divide-slate-100 dark:divide-slate-800/70 text-xs">
              {bpServices.map((svc) => (
                <div key={`${svc.host_name}/${svc.description}`} className="flex flex-wrap items-center justify-between gap-2 py-2.5">
                  <div className="min-w-0 flex-1">
                    <InspectLink
                      target={inspectObject(svc.host_name, svc.description)}
                      className="font-mono text-sky-700 hover:underline dark:text-sky-400"
                    >
                      <span className="font-semibold">{svc.host_name}</span>
                      <span> / {svc.description}</span>
                    </InspectLink>
                    {svc.bp_rule && (
                      <div className="truncate font-mono text-[11px] text-slate-600 dark:text-slate-400" title={svc.bp_rule}>
                        {svc.bp_rule}
                      </div>
                    )}
                  </div>
                  <div className="flex shrink-0 items-center gap-2">
                    <StateBadge state={serviceStateName(svc.state)} />
                    {svc.bp_rule && (
                      <button
                        type="button"
                        onClick={() => loadIntoBuilder(svc)}
                        className="inline-flex items-center gap-1 rounded-lg border border-sky-500/40 bg-sky-500/10 px-2.5 py-1 text-[11px] font-medium text-sky-700 hover:bg-sky-500/20 dark:text-sky-300"
                      >
                        <GitBranch className="h-3 w-3" aria-hidden="true" />
                        {t('Edit / Simulate')}
                      </button>
                    )}
                  </div>
                </div>
              ))}
            </div>
          )}
        </QueryStateGuard>
      </div>
    </div>
  );
};
