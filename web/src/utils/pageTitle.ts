// SPDX-License-Identifier: AGPL-3.0-or-later

const APP_NAME = 'Fushinban';

const PAGE_TITLES: Readonly<Record<string, string>> = {
  '': 'Overview',
  login: 'Sign in',
  portals: 'Portals & Views',
  weather: 'Service Weather',
  events: 'Event Console',
  problems: 'Root Problems',
  'business-indicators': 'Business Indicators',
  hosts: 'Hosts',
  services: 'Services',
  topology: 'Topology & Graph',
  discovery: 'Discovery',
  history: 'History & Audit',
  reports: 'Reports & SLA',
  downtimes: 'Downtimes & Comments',
  config: 'Config & Validator',
  packs: 'Monitoring Packs',
  operations: 'Operations',
  livestatus: 'Livestatus',
  users: 'Users & RBAC',
};

function decodeSegment(segment: string): string {
  try {
    return decodeURIComponent(segment);
  } catch {
    return segment;
  }
}

/** Names the page at `pathname`: a host or a service by its own name, the others by their menu entry. */
export function pageName(pathname: string): string {
  const [section = '', ...rest] = pathname.split('/').filter((s) => s !== '').map(decodeSegment);
  if (section === 'hosts' && rest.length === 1) return rest.join('');
  if (section === 'services' && rest.length === 2) return rest.join(' / ');
  return (rest.length === 0 ? PAGE_TITLES[section] : undefined) ?? 'Page not found';
}

/**
 * Title of the browser tab. The unhandled problems come first: they stay readable in a narrow tab.
 */
export function documentTitle(pathname: string, unhandledProblems = 0): string {
  const count = unhandledProblems > 0 ? `(${unhandledProblems}) ` : '';
  return `${count}${pageName(pathname)} · ${APP_NAME}`;
}
