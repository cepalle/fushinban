// SPDX-License-Identifier: AGPL-3.0-or-later

import {
  Activity,
  AlertTriangle,
  BarChart3,
  Clock,
  Compass,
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
import { type Message, msg } from '../i18n/i18n';

export interface NavItem {
  readonly to: string;
  readonly label: Message;
  readonly icon: LucideIcon;
  readonly adminOnly?: boolean;
}

export interface NavGroup {
  readonly id: string;
  readonly label: Message;
  readonly items: readonly NavItem[];
}

/** The menu, by what one comes to do: what is wrong now first, the settings last. */
export const NAV_GROUPS: readonly NavGroup[] = [
  {
    id: 'monitor',
    label: msg('Monitor'),
    items: [
      { to: '/', label: msg('Overview'), icon: LayoutDashboard },
      { to: '/problems', label: msg('Root Problems'), icon: AlertTriangle },
      { to: '/explore', label: msg('Explorer'), icon: Compass },
      { to: '/events', label: msg('Event Console'), icon: Inbox },
      { to: '/hosts', label: msg('Hosts'), icon: Server },
      { to: '/services', label: msg('Services'), icon: Activity },
      { to: '/downtimes', label: msg('Downtimes & Comments'), icon: Clock },
    ],
  },
  {
    id: 'analyze',
    label: msg('Analyze'),
    items: [
      { to: '/portals', label: msg('Dashboards'), icon: LayoutGrid },
      { to: '/weather', label: msg('Service Weather'), icon: CloudSun },
      { to: '/business-indicators', label: msg('Business Indicators'), icon: Layers },
      { to: '/topology', label: msg('Topology & Graph'), icon: Network },
      { to: '/history', label: msg('History & Audit'), icon: History },
      { to: '/reports', label: msg('Reports & SLA'), icon: BarChart3 },
    ],
  },
  {
    id: 'configure',
    label: msg('Configure'),
    items: [
      { to: '/config', label: msg('Config & Validator'), icon: FileCode2 },
      { to: '/packs', label: msg('Monitoring Packs'), icon: Package },
      { to: '/discovery', label: msg('Discovery'), icon: Radar },
    ],
  },
  {
    id: 'administer',
    label: msg('Administer'),
    items: [
      { to: '/operations', label: msg('Operations'), icon: Wrench },
      { to: '/livestatus', label: msg('Livestatus'), icon: Terminal },
      { to: '/users', label: msg('Users & RBAC'), icon: Users, adminOnly: true },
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

export const SIDEBAR_COLLAPSED_STORAGE_KEY = 'fushinban_sidebar_collapsed';

export function parseSidebarCollapsed(raw: string | null): boolean {
  return raw === '1' || raw === 'true';
}
