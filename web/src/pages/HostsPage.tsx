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
  fetchPage: ({ group, flag, ...query }) =>
    api.hostsPage({ ...query, hostgroup: group, unhandled: flag }),
  filters: objectListFilters('hostgroup', 'unhandled'),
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
    flag: msg('Unhandled only'),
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
  widths: { name: 'w-[18%]', flags: 'w-[12%]', output: 'w-[22%]' },
};

export const HostsPage: React.FC<{ user?: AuthUser }> = ({ user }) => (
  <ObjectListPage definition={HOSTS} user={user} />
);
