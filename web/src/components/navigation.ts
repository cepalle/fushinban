// SPDX-License-Identifier: AGPL-3.0-or-later

import {
  Activity,
  AlertTriangle,
  BarChart3,
  Clock,
  CloudSun,
  FileCode2,
  History,
  Inbox,
  Layers,
  LayoutDashboard,
  LayoutGrid,
  Network,
  Package,
  Radar,
  Server,
  Terminal,
  Users,
  Wrench,
  type LucideIcon,
} from 'lucide-react';

export interface NavItem {
  readonly to: string;
  readonly label: string;
  readonly icon: LucideIcon;
  readonly adminOnly?: boolean;
}

export interface NavGroup {
  readonly id: string;
  readonly label: string;
  readonly items: readonly NavItem[];
}

/** The menu, by what one comes to do: what is wrong now first, the settings last. */
export const NAV_GROUPS: readonly NavGroup[] = [
  {
    id: 'monitor',
    label: 'Monitor',
    items: [
      { to: '/', label: 'Overview', icon: LayoutDashboard },
      { to: '/problems', label: 'Root Problems', icon: AlertTriangle },
      { to: '/events', label: 'Event Console', icon: Inbox },
      { to: '/hosts', label: 'Hosts', icon: Server },
      { to: '/services', label: 'Services', icon: Activity },
      { to: '/downtimes', label: 'Downtimes & Comments', icon: Clock },
    ],
  },
  {
    id: 'analyze',
    label: 'Analyze',
    items: [
      { to: '/portals', label: 'Portals & Views', icon: LayoutGrid },
      { to: '/weather', label: 'Service Weather', icon: CloudSun },
      { to: '/business-indicators', label: 'Business Indicators', icon: Layers },
      { to: '/topology', label: 'Topology & Graph', icon: Network },
      { to: '/history', label: 'History & Audit', icon: History },
      { to: '/reports', label: 'Reports & SLA', icon: BarChart3 },
    ],
  },
  {
    id: 'configure',
    label: 'Configure',
    items: [
      { to: '/config', label: 'Config & Validator', icon: FileCode2 },
      { to: '/packs', label: 'Monitoring Packs', icon: Package },
      { to: '/discovery', label: 'Discovery', icon: Radar },
    ],
  },
  {
    id: 'administer',
    label: 'Administer',
    items: [
      { to: '/operations', label: 'Operations', icon: Wrench },
      { to: '/livestatus', label: 'Livestatus', icon: Terminal },
      { to: '/users', label: 'Users & RBAC', icon: Users, adminOnly: true },
    ],
  },
];

/** The groups a role can use, without the ones it would see empty. */
export function navGroupsFor(isAdmin: boolean): readonly NavGroup[] {
  return NAV_GROUPS.map((group) => ({
    ...group,
    items: group.items.filter((item) => isAdmin || item.adminOnly !== true),
  })).filter((group) => group.items.length > 0);
}

/** Whether `pathname` is the page of a menu entry, or a page below it. */
export function isNavItemActive(to: string, pathname: string): boolean {
  return to === '/' ? pathname === '/' : pathname === to || pathname.startsWith(`${to}/`);
}

/** Reads the closed groups back from storage: unknown names and broken content are ignored. */
export function parseClosedGroups(raw: string | null): readonly string[] {
  if (raw === null) return [];
  const names = raw.split(',');
  return NAV_GROUPS.map((group) => group.id).filter((id) => names.includes(id));
}

export function toggleClosedGroup(closed: readonly string[], id: string): readonly string[] {
  return closed.includes(id) ? closed.filter((other) => other !== id) : [...closed, id];
}
