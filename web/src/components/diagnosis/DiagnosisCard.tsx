// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { Stethoscope } from 'lucide-react';
import { Link, useLocation } from 'react-router-dom';
import { queryKeys } from '../../api/queryKeys';
import type { HostDetailResponse, ServiceDetailResponse } from '../../api/types';
import { explorePath } from '../../explore/selection';
import { t } from '../../i18n/i18n';
import { objectPath } from '../../utils/objectLink';
import { SymptomLink } from '../inspector/SymptomLink';
import { QueryStateGuard } from '../QueryStateGuard';
import { CauseChain, DiagnosisSection, EventTimeline, Findings, RelatedObjects } from './DiagnosisPanel';
import { buildDeepLinkUrl, type ObjectBriefAnnotations } from './incidentBrief';
import { IncidentBriefMenu } from './IncidentBriefMenu';
import { useDiagnosis } from './useDiagnosis';

/** Why an object is in trouble, on its own page. An object that is well takes no room for it. */
export const DiagnosisCard: React.FC<{
  host: string;
  service?: string;
  annotations?: ObjectBriefAnnotations;
}> = ({ host, service, annotations }) => {
  const qc = useQueryClient();
  const location = useLocation();
  const { data, isLoading, isError, error, refetch } = useDiagnosis(host, service);
  if (data?.healthy && data.findings.length === 0) return null;
  const cachedDetail = annotations
    ? undefined
    : service
      ? qc.getQueryData<ServiceDetailResponse>(queryKeys.service(host, service))
      : qc.getQueryData<HostDetailResponse>(queryKeys.host(host));
  const resolvedAnnotations: ObjectBriefAnnotations | undefined =
    annotations ??
    (cachedDetail
      ? {
          acknowledgements: cachedDetail.acknowledgements,
          downtimes: cachedDetail.downtimes,
          comments: cachedDetail.comments,
        }
      : undefined);
  const fallbackUrl = `${window.location.origin}${objectPath(host, service)}`;
  const deepLinkUrl = buildDeepLinkUrl(window.location.origin, location, fallbackUrl);
  return (
    <section
      aria-label={t('Diagnosis')}
      className="space-y-4 rounded-2xl border border-slate-200 bg-white p-5 dark:border-slate-800 dark:bg-slate-900/70"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h2 className="inline-flex items-center gap-2 text-base font-semibold">
          <Stethoscope className="h-4 w-4 text-sky-600 dark:text-sky-400" aria-hidden="true" />
          {data?.healthy ? t('Good to know') : t('Where it comes from')}
        </h2>
        {data && (
          <IncidentBriefMenu
            input={{
              kind: 'object',
              diagnosis: data,
              url: deepLinkUrl,
              annotations: resolvedAnnotations,
            }}
          />
        )}
      </div>
      <QueryStateGuard
        compact
        isLoading={isLoading}
        isError={isError}
        error={error}
        hasData={data !== undefined}
        loadingLabel={t('Looking for the cause…')}
        title={t('Unable to look for the cause')}
        onRetry={() => void refetch()}
      >
        {data && (
          <div className="grid gap-x-8 gap-y-5 lg:grid-cols-2">
            <div className="min-w-0 space-y-5">
              <Findings diagnosis={data} />
              {data.chain.length > 1 && (
                <DiagnosisSection title={t('From the cause to here')}>
                  <CauseChain chain={data.chain} />
                </DiagnosisSection>
              )}
              {data.events.length > 0 && (
                <DiagnosisSection title={t('Around the start')}>
                  <EventTimeline events={data.events} />
                </DiagnosisSection>
              )}
            </div>
            <div className="min-w-0 space-y-5">
              <RelatedObjects title={t('What suffers from it')} total={data.impacts.total} items={data.impacts.items} />
              <RelatedObjects
                title={t('Same symptom elsewhere')}
                total={data.similar.total}
                items={data.similar.items}
                action={data.similar.symptom && <SymptomLink symptom={data.similar.symptom} />}
              />
              <RelatedObjects title={t('Began at the same time')} total={data.same_time.total} items={data.same_time.items} />
            </div>
          </div>
        )}
      </QueryStateGuard>
    </section>
  );
};

/** The wider views an object belongs to. */
export const PlaceLinks: React.FC<{ host: string; service?: string }> = ({ host, service }) => {
  const target = useDiagnosis(host, service).data?.target;
  if (!target) return null;
  const places = [
    ...(target.realm ? [{ label: target.realm, to: explorePath({ realm: target.realm }) }] : []),
    ...target.host_groups.map((hostgroup) => ({ label: hostgroup, to: explorePath({ hostgroup }) })),
  ];
  if (places.length === 0) return null;
  return (
    <nav aria-label={t('Wider views')} className="flex flex-wrap items-center gap-1.5 text-[11px]">
      {places.map(({ label, to }) => (
        <Link
          key={to}
          to={to}
          className="rounded-md border border-slate-300 px-1.5 py-0.5 font-mono text-sky-700 hover:bg-slate-100 dark:border-slate-700 dark:text-sky-400 dark:hover:bg-slate-800"
        >
          {label}
        </Link>
      ))}
    </nav>
  );
};
