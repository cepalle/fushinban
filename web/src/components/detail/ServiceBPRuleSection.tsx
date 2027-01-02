// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { ExternalLink } from 'lucide-react';
import { getErrorMessage } from '../../api/client';
import { enterpriseApi } from '../../api/enterprise';
import { queryKeys } from '../../api/queryKeys';
import { nextWhatIfOverride, type BPOverrideState } from '../../utils/bpRuleTree';
import { BPRuleLogicTree } from '../bp/BPRuleLogicTree';
import { buildBPSimulatorPath } from './detailWorkbenchPure';
import { t } from '../../i18n/i18n';

interface ServiceBPRuleSectionProps {
  readonly hostName: string;
  readonly serviceDesc: string;
  readonly bpRule: string;
  readonly bpExplanation?: string;
  readonly businessImpact: number;
}

export const ServiceBPRuleSection: React.FC<ServiceBPRuleSectionProps> = ({
  hostName,
  serviceDesc,
  bpRule,
  bpExplanation,
  businessImpact,
}) => {
  const [overrides, setOverrides] = useState<Record<string, BPOverrideState>>({});

  useEffect(() => {
    setOverrides({});
  }, [hostName, serviceDesc, bpRule]);

  const previewQuery = useQuery({
    queryKey: queryKeys.bpRulePreview(hostName, serviceDesc, bpRule),
    queryFn: () =>
      enterpriseApi.previewBPRule({
        host_name: hostName,
        service_description: serviceDesc,
        expression: bpRule,
        business_impact: businessImpact,
      }),
    enabled: bpRule.trim().length > 0,
    staleTime: 15_000,
    retry: false,
  });

  const toggleLeafOverride = (leafKey: string) => {
    setOverrides((prev) => {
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

  const preview = previewQuery.data;

  return (
    <div
      data-testid="service-bp-rule-section"
      className="rounded-xl border border-sky-500/30 bg-sky-500/10 p-3.5 text-xs space-y-3"
    >
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="space-y-1 min-w-0">
          <div className="font-semibold uppercase tracking-wider text-sky-700 dark:text-sky-300 text-[10px]">
            {t('Business Process Rule')}
          </div>
          <div className="font-mono text-sky-900 dark:text-sky-100 break-words">{bpRule}</div>
          {bpExplanation && (
            <div className="font-mono text-[11px] text-slate-600 dark:text-slate-300">
              {bpExplanation}
            </div>
          )}
        </div>

        <Link
          to={buildBPSimulatorPath(hostName, serviceDesc)}
          className="inline-flex shrink-0 items-center gap-1.5 rounded-lg border border-sky-500/40 bg-white/80 dark:bg-slate-900/80 px-2.5 py-1 text-[11px] font-medium text-sky-700 dark:text-sky-300 transition-colors hover:bg-sky-500/20"
        >
          <ExternalLink className="h-3 w-3" aria-hidden="true" />
          {t('Open in BP Simulator')}
        </Link>
      </div>

      {previewQuery.isLoading && !preview && (
        <div className="text-[11px] text-slate-600 dark:text-slate-400">
          {t('Evaluating live logic tree…')}
        </div>
      )}

      {previewQuery.isError && (
        <div
          role="alert"
          className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-[11px] text-rose-800 dark:text-rose-300"
        >
          <span>
            {t('Unable to load live BP dependencies: {error}', {
              error: getErrorMessage(previewQuery.error, t('request error')),
            })}
          </span>
          <button
            type="button"
            onClick={() => void previewQuery.refetch()}
            className="rounded border border-rose-500/40 bg-rose-500/15 px-2 py-0.5 font-semibold hover:bg-rose-500/25"
          >
            {t('Retry')}
          </button>
        </div>
      )}

      {preview && !previewQuery.isError && (
        <BPRuleLogicTree
          expression={preview.normalized || bpRule}
          dependencies={preview.dependencies}
          resolvedRefs={preview.resolved_refs}
          boundHost={hostName}
          overrides={overrides}
          onToggleOverride={toggleLeafOverride}
          onResetOverrides={() => setOverrides({})}
        />
      )}
    </div>
  );
};
