// SPDX-License-Identifier: AGPL-3.0-or-later

import type { QueryClient } from '@tanstack/react-query';
import type { ObjectType } from './types';

export const queryKeys = {
  overview: ['overview'] as const,
  hosts: ['hosts'] as const,
  host: (name: string) => ['host', name] as const,
  services: ['services'] as const,
  service: (host: string, service: string) => ['service', host, service] as const,
  problems: ['problems'] as const,
  perfdata: (host: string, service?: string, metric?: string, range?: string) =>
    service !== undefined && metric !== undefined && range !== undefined
      ? (['perfdata', host, service, metric, range] as const)
      : service !== undefined
        ? (['perfdata', host, service] as const)
        : (['perfdata', host] as const),
  topology: ['topology'] as const,
  config: ['config'] as const,
  configFiles: ['config-files'] as const,
  configRevisions: (filterPath?: string) =>
    filterPath !== undefined
      ? (['config-revisions', filterPath] as const)
      : (['config-revisions'] as const),
  packs: ['packs'] as const,
  users: ['users'] as const,
  history: ['history'] as const,
  contactDowntimes: ['contact-downtimes'] as const,
  maintenanceStats: ['maintenance-stats'] as const,
  discoveryRuns: ['discovery-runs'] as const,
};

export function invalidateAfterConfigChange(
  qc: QueryClient,
  opts?: { includePacks?: boolean; includeRevisions?: boolean; includeRuntime?: boolean },
): Promise<unknown[]> {
  const tasks: Promise<void>[] = [
    qc.invalidateQueries({ queryKey: queryKeys.configFiles }),
    qc.invalidateQueries({ queryKey: queryKeys.config }),
    qc.invalidateQueries({ queryKey: queryKeys.topology }),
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
