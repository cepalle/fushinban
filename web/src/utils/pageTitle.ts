// SPDX-License-Identifier: AGPL-3.0-or-later

import { type Message, msg, t } from '../i18n/i18n';

const APP_NAME = 'Fushinban';

const PAGE_TITLES: Readonly<Record<string, Message>> = {
  '': msg('Overview'),
  login: msg('Sign in'),
  portals: msg('Portals & Views'),
  explore: msg('Explorer'),
  weather: msg('Service Weather'),
  events: msg('Event Console'),
  problems: msg('Root Problems'),
  'business-indicators': msg('Business Indicators'),
  hosts: msg('Hosts'),
  services: msg('Services'),
  topology: msg('Topology & Graph'),
  discovery: msg('Discovery'),
  history: msg('History & Audit'),
  reports: msg('Reports & SLA'),
  downtimes: msg('Downtimes & Comments'),
  config: msg('Config & Validator'),
  packs: msg('Monitoring Packs'),
  operations: msg('Operations'),
  livestatus: msg('Livestatus'),
  users: msg('Users & RBAC'),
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
  return t((rest.length === 0 ? PAGE_TITLES[section] : undefined) ?? msg('Page not found'));
}

/**
 * Title of the browser tab. The unhandled problems come first: they stay readable in a narrow tab.
 */
export function documentTitle(pathname: string, unhandledProblems = 0): string {
  const count = unhandledProblems > 0 ? `(${unhandledProblems}) ` : '';
  return `${count}${pageName(pathname)} · ${APP_NAME}`;
}
