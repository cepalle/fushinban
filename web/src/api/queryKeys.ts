// SPDX-License-Identifier: AGPL-3.0-or-later

import type { QueryClient } from '@tanstack/react-query';
import type { ObjectType } from './types';

export const queryKeys = {
  overview: ['overview'] as const,
  hosts: ['hosts'] as const,
  host: (name?: string) => (name !== undefined ? (['host', name] as const) : (['host'] as const)),
  services: ['services'] as const,
  service: (host?: string, service?: string) =>
    host !== undefined && service !== undefined
      ? (['service', host, service] as const)
      : host !== undefined
        ? (['service', host] as const)
        : (['service'] as const),
  problems: ['problems'] as const,
  perfdata: (host?: string, service?: string, metric?: string, range?: string) =>
    host === undefined
      ? (['perfdata'] as const)
      : service !== undefined && metric !== undefined && range !== undefined
        ? (['perfdata', host, service, metric, range] as const)
        : service !== undefined
          ? (['perfdata', host, service] as const)
          : (['perfdata', host] as const),
  topology: ['topology'] as const,
  impactGraph: ['impact-graph'] as const,
  downtimes: ['downtimes'] as const,
  comments: ['comments'] as const,
  acknowledgements: ['acknowledgements'] as const,
  config: ['config'] as const,
  configContacts: ['config-contacts'] as const,
  filterValues: ['filter-values'] as const,
  configFiles: ['config-files'] as const,
  configRevisions: (filterPath?: string) =>
    filterPath !== undefined
      ? (['config-revisions', filterPath] as const)
      : (['config-revisions'] as const),
  configDrafts: ['config-drafts'] as const,
  configObjectSchema: ['config-object-schema'] as const,
  configProvenance: ['config-provenance'] as const,
  packs: ['packs'] as const,
  users: ['users'] as const,
  history: ['history'] as const,
  contactDowntimes: ['contact-downtimes'] as const,
  maintenanceStats: ['maintenance-stats'] as const,
  discoveryRuns: ['discovery-runs'] as const,
  discoveryRules: ['discovery-rules'] as const,
  collectorSources: ['collector-sources'] as const,
  collectorRuns: ['collector-runs'] as const,
  savedViews: ['saved-views'] as const,
  savedViewsDefault: ['saved-views', 'default'] as const,
  weather: ['weather'] as const,
  eventConsole: ['event-console'] as const,
  portalWeather: ['portal-weather'] as const,
  portalProblems: ['portal-problems'] as const,
  portalEvents: ['portal-events'] as const,
  portalPerfdataBatch: ['portal-perfdata-batch'] as const,
  portalSla: ['portal-sla'] as const,
  slaCompliance: ['reports', 'sla-compliance'] as const,
  slaTrend: ['reports', 'sla-trend'] as const,
  reportAvailability: ['reports', 'availability'] as const,
  reportSummary: ['reports', 'summary'] as const,
  reportHistogram: ['reports', 'histogram'] as const,
  globalSearchHosts: ['global-search-hosts'] as const,
  globalSearchServices: ['global-search-services'] as const,
};

export function invalidateAfterConfigChange(
  qc: QueryClient,
  opts?: { includePacks?: boolean; includeRevisions?: boolean; includeRuntime?: boolean },
): Promise<unknown[]> {
  const tasks: Promise<void>[] = [
    qc.invalidateQueries({ queryKey: queryKeys.configFiles }),
    qc.invalidateQueries({ queryKey: queryKeys.config }),
    qc.invalidateQueries({ queryKey: queryKeys.filterValues }),
    qc.invalidateQueries({ queryKey: queryKeys.topology }),
    qc.invalidateQueries({ queryKey: queryKeys.configDrafts }),
    qc.invalidateQueries({ queryKey: queryKeys.configObjectSchema }),
    qc.invalidateQueries({ queryKey: queryKeys.discoveryRules }),
    qc.invalidateQueries({ queryKey: queryKeys.collectorSources }),
    qc.invalidateQueries({ queryKey: queryKeys.weather }),
    qc.invalidateQueries({ queryKey: queryKeys.portalWeather }),
  ];
  if (opts?.includeRevisions !== false) {
    tasks.push(qc.invalidateQueries({ queryKey: queryKeys.configRevisions() }));
  }
  if (opts?.includePacks) {
    tasks.push(qc.invalidateQueries({ queryKey: queryKeys.packs }));
  }
  if (opts?.includeRuntime) {
    tasks.push(
      qc.invalidateQueries({ queryKey: queryKeys.overview }),
      qc.invalidateQueries({ queryKey: queryKeys.hosts }),
      qc.invalidateQueries({ queryKey: queryKeys.services }),
    );
  }
  return Promise.all(tasks);
}

export function invalidateAfterCommand(qc: QueryClient): Promise<unknown[]> {
  return Promise.all([
    qc.invalidateQueries({ queryKey: queryKeys.overview }),
    qc.invalidateQueries({ queryKey: queryKeys.hosts }),
    qc.invalidateQueries({ queryKey: queryKeys.services }),
    qc.invalidateQueries({ queryKey: queryKeys.problems }),
    qc.invalidateQueries({ queryKey: queryKeys.history }),
    qc.invalidateQueries({ queryKey: queryKeys.contactDowntimes }),
    qc.invalidateQueries({ queryKey: queryKeys.eventConsole }),
    qc.invalidateQueries({ queryKey: queryKeys.weather }),
    qc.invalidateQueries({ queryKey: queryKeys.portalWeather }),
    qc.invalidateQueries({ queryKey: queryKeys.portalProblems }),
    qc.invalidateQueries({ queryKey: queryKeys.portalEvents }),
    qc.invalidateQueries({ queryKey: queryKeys.portalSla }),
  ]);
}

export function invalidateObject(
  qc: QueryClient,
  objectType: ObjectType,
  hostName: string,
  serviceDesc?: string,
): Promise<unknown[]> {
  if (objectType === 'service' && serviceDesc) {
    return Promise.all([
      qc.invalidateQueries({ queryKey: queryKeys.service(hostName, serviceDesc) }),
      qc.invalidateQueries({ queryKey: queryKeys.perfdata(hostName, serviceDesc) }),
    ]);
  }
  return Promise.all([
    qc.invalidateQueries({ queryKey: queryKeys.host(hostName) }),
    qc.invalidateQueries({ queryKey: queryKeys.perfdata(hostName) }),
  ]);
}
