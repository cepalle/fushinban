// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { documentTitle, pageName } from './pageTitle';

describe('pageTitle', () => {
  it('names menu pages, hosts, services and unknown addresses', () => {
    expect(pageName('/')).toBe('Overview');
    expect(pageName('/hosts')).toBe('Hosts');
    expect(pageName('/hosts/')).toBe('Hosts');
    expect(pageName('/hosts/web%2001')).toBe('web 01');
    expect(pageName('/services/web-01/HTTP%20Latency')).toBe('web-01 / HTTP Latency');
    expect(pageName('/hosts/%E0%A4%A')).toBe('%E0%A4%A');
    expect(pageName('/nope')).toBe('Page not found');
    expect(pageName('/users/extra')).toBe('Page not found');
  });

  it('puts the unhandled problems first', () => {
    expect(documentTitle('/problems')).toBe('Root Problems · Fushinban');
    expect(documentTitle('/problems', 3)).toBe('(3) Root Problems · Fushinban');
  });
});
