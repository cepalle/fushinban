// SPDX-License-Identifier: AGPL-3.0-or-later

import { serviceStateName, type ServiceStatus } from '../api/types';

/** How much each state asks for attention, the most pressing first. */
const PRESSING = ['CRITICAL', 'UNKNOWN', 'WARNING', 'PENDING', 'OK'];

function rank(service: Pick<ServiceStatus, 'state'>): number {
  const found = PRESSING.indexOf(serviceStateName(service.state));
  return found < 0 ? PRESSING.length : found;
}

/** The services of a host, those in trouble first, then by name. */
export function worstFirst<T extends Pick<ServiceStatus, 'state' | 'description'>>(services: readonly T[]): readonly T[] {
  return [...services].sort((a, b) => rank(a) - rank(b) || a.description.localeCompare(b.description));
}
