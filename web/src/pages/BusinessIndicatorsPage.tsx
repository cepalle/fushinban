// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { Check, Copy, FilePlus2, Layers, Play } from 'lucide-react';
import { api, getErrorMessage } from '../api/client';
import { enterpriseApi, type BPRulePreviewResponse } from '../api/enterprise';
import { queryKeys } from '../api/queryKeys';
import { serviceStateName, type AuthUser } from '../api/types';
import { HelpLink } from '../components/HelpLink';
import { InspectLink } from '../components/inspector/InspectLink';
import { inspectObject } from '../components/inspector/inspectTarget';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { StateBadge } from '../components/StateBadge';
import { useClipboardCopy } from '../hooks/useClipboardCopy';
import { t } from '../i18n/i18n';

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
  const [checkInterval, setCheckInterval] = useState(60);
  const [preview, setPreview] = useState<BPRulePreviewResponse | null>(null);
  const [draftErrorMsg, setDraftErrorMsg] = useState('');
  const [draftMsg, setDraftMsg] = useState('');
  const { copied, copyError, copy, reset: resetCopy } = useClipboardCopy(1500);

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
          bp_rule: preview.normalized,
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
    mutationFn: () =>
      enterpriseApi.previewBPRule({
        host_name: hostName.trim(),
        service_description: serviceDesc.trim(),
        expression: expression.trim(),
        business_impact: impact,
        check_interval: checkInterval,
      }),
    onSuccess: (res) => {
      setDraftErrorMsg('');
      resetCopy();
      setPreview(res);
    },
    onError: () => {
      setPreview(null);
    },
  });

  const insertSnippet = (snippet: string) => {
    setExpression((prev) => (prev.trim() ? `${prev.trim()} ${snippet}` : snippet));
  };

  const bpServices = bpServicesQuery.data?.items ?? [];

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

      <div className="grid grid-cols-1 gap-6 lg:grid-cols-2">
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

          <div className="space-y-1.5">
            <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
              <span className="text-slate-600 dark:text-slate-400">{t('Expression (bp_rule)')}</span>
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
            onClick={() => previewMutation.mutate()}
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
            onRetry={() => {
              if (expression.trim()) previewMutation.mutate();
            }}
          >
            {!preview ? (
              <div className="py-12 text-center text-xs text-slate-600 dark:text-slate-400">
                {t('Click “Evaluate Live Preview” to test your cluster expression against live states.')}
              </div>
            ) : (
              <div className="space-y-3 text-xs">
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
                  <div>
                    <InspectLink
                      target={inspectObject(svc.host_name, svc.description)}
                      className="font-mono text-sky-700 hover:underline dark:text-sky-400"
                    >
                      <span className="font-semibold">{svc.host_name}</span>
                      <span> / {svc.description}</span>
                    </InspectLink>
                    {svc.bp_rule && (
                      <div className="font-mono text-[11px] text-slate-600 dark:text-slate-400">{svc.bp_rule}</div>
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
