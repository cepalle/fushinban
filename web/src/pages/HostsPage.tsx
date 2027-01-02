// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { api } from '../api/client';
import { queryKeys } from '../api/queryKeys';
import { hostHasProblem, hostStateName, type AuthUser, type HostStatus } from '../api/types';
import { type ObjectListDefinition, objectListFilters } from '../components/objects/objectList';
import { ObjectListPage } from '../components/objects/ObjectListPage';
import { msg, t } from '../i18n/i18n';
import { buildHostsCsv } from '../utils/bulkActions';

const HOSTS: ObjectListDefinition<HostStatus> = {
  page: 'hosts',
  queryKey: queryKeys.hosts,
  fetchPage: ({ group, bpOnly: _bpOnly, ...query }, options) =>
    options?.signal
      ? api.hostsPage({ ...query, hostgroup: group }, options)
      : api.hostsPage({ ...query, hostgroup: group }),
  filters: objectListFilters('hostgroup'),
  hasBpFilter: false,
  groupNames: (values) => values.hostGroups,
  states: ['UP', 'DOWN', 'UNREACHABLE'],
  text: {
    title: msg('Hosts'),
    subtitle: msg('Live inventory with parent reachability, realms, and business impact.'),
    loading: msg('Loading hosts…'),
    loadFailed: msg('Unable to load hosts inventory'),
    loadMoreFailed: msg('Failed to load more hosts'),
    empty: msg('No hosts match current filters.'),
    plural: msg('hosts'),
    counted: msg('host(s)'),
    search: msg('Filter hosts'),
    searchPlaceholder: msg('Filter by host, alias, IP, output…'),
    filterState: msg('Filter hosts by state'),
    filterRealm: msg('Filter hosts by realm'),
    filterGroup: msg('Filter hosts by hostgroup'),
    groupPlaceholder: msg('Hostgroup…'),
    bulkActions: msg('Bulk host actions'),
    selectAll: msg('Select all visible hosts'),
    nameColumn: msg('Host'),
    flagsColumn: msg('Flags'),
  },
  toCsv: buildHostsCsv,

  getKey: (h) => h.name,
  target: (h) => ({ object_type: 'host', host_name: h.name }),
  stateName: (h) => hostStateName(h.state),
  isProblem: (h) => hostHasProblem(h.state),
  name: (h) => h.name,
  detail: (h) => h.address,
  selectLabel: (h) => t('Select host {name}', { name: h.name }),

  columns: () => [
    {
      label: t('Realm'),
      width: 'w-[9%]',
      className: 'font-mono text-xs text-slate-600 dark:text-slate-400',
      cell: (h) => h.realm,
    },
  ],
  widths: { name: 'w-[24%] min-w-[220px]', flags: 'w-[11%]', output: 'w-[18%]' },
};

export const HostsPage: React.FC<{ user?: AuthUser }> = ({ user }) => (
  <ObjectListPage definition={HOSTS} user={user} />
);
