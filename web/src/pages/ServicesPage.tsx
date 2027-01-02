// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { api } from '../api/client';
import { queryKeys } from '../api/queryKeys';
import {
  serviceHasProblem,
  serviceStateName,
  type AuthUser,
  type ServiceStatus,
} from '../api/types';
import { type ObjectListDefinition, objectListFilters } from '../components/objects/objectList';
import { ObjectListPage } from '../components/objects/ObjectListPage';
import { msg, t } from '../i18n/i18n';

const SERVICES: ObjectListDefinition<ServiceStatus> = {
  page: 'services',
  queryKey: queryKeys.services,
  fetchPage: ({ bpOnly, ...query }, options) =>
    options?.signal
      ? api.servicesPage({ ...query, bp_only: bpOnly }, options)
      : api.servicesPage({ ...query, bp_only: bpOnly }),
  exportCsv: ({ bpOnly, ...query }, signal) =>
    api.exportServicesCSV({ ...query, bp_only: bpOnly }, signal),
  filters: objectListFilters(),
  hasBpFilter: true,
  hasServiceGroupFilter: true,
  states: ['OK', 'WARNING', 'CRITICAL', 'UNKNOWN'],
  text: {
    title: msg('Services'),
    subtitle: msg('Active checks, passive checks, and composite Business Process rules.'),
    loading: msg('Loading services…'),
    loadFailed: msg('Unable to load services inventory'),
    loadMoreFailed: msg('Failed to load more services'),
    empty: msg('No services match current filters.'),
    plural: msg('services'),
    counted: msg('service(s)'),
    search: msg('Filter services'),
    searchPlaceholder: msg('Filter by host, service, output…'),
    filterState: msg('Filter services by state'),
    filterRealm: msg('Filter services by realm'),
    filterHostGroup: msg('Filter services by hostgroup'),
    filterServiceGroup: msg('Filter services by servicegroup'),
    bulkActions: msg('Bulk service actions'),
    selectAll: msg('Select all visible services'),
    nameColumn: msg('Host / Service'),
    flagsColumn: msg('Tags'),
  },

  getKey: (s) => `${s.host_name}/${s.description}`,
  target: (s) => ({
    object_type: 'service',
    host_name: s.host_name,
    service_desc: s.description,
  }),
  stateName: (s) => serviceStateName(s.state),
  isProblem: (s) => serviceHasProblem(s.state),
  isBusinessRule: (s) => Boolean(s.bp_rule),
  name: (s) => s.description,
  detail: (s) => s.host_name,
  selectLabel: (s) =>
    t('Select service {host} / {service}', { host: s.host_name, service: s.description }),

  widths: { name: 'w-[26%] min-w-[240px]', flags: 'w-[11%]', output: 'w-[24%]' },
};

export const ServicesPage: React.FC<{ user?: AuthUser }> = ({ user }) => (
  <ObjectListPage definition={SERVICES} user={user} />
);
