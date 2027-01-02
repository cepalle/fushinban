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
import { buildServicesCsv } from '../utils/bulkActions';

const SERVICES: ObjectListDefinition<ServiceStatus> = {
  page: 'services',
  queryKey: queryKeys.services,
  fetchPage: ({ group, bpOnly, ...query }, options) =>
    options?.signal
      ? api.servicesPage({ ...query, servicegroup: group, bp_only: bpOnly }, options)
      : api.servicesPage({ ...query, servicegroup: group, bp_only: bpOnly }),
  filters: objectListFilters('servicegroup'),
  hasBpFilter: true,
  groupNames: (values) => values.serviceGroups,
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
    filterGroup: msg('Filter services by servicegroup'),
    groupPlaceholder: msg('Servicegroup…'),
    bulkActions: msg('Bulk service actions'),
    selectAll: msg('Select all visible services'),
    nameColumn: msg('Host / Service'),
    flagsColumn: msg('Tags'),
  },
  toCsv: buildServicesCsv,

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
