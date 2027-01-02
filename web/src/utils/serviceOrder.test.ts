// SPDX-License-Identifier: AGPL-3.0-or-later

import { expect, it } from 'vitest';
import { worstFirst } from './serviceOrder';

it('puts the services in trouble first, then sorts by name', () => {
  const services = [
    { description: 'b', state: 0 as const },
    { description: 'a', state: 0 as const },
    { description: 'warn', state: 1 as const },
    { description: 'unknown', state: 3 as const },
    { description: 'crit', state: 2 as const },
  ];
  expect(worstFirst(services).map((s) => s.description)).toEqual(['crit', 'unknown', 'warn', 'a', 'b']);
  expect(services[0]?.description).toBe('b');
});
