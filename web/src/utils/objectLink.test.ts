// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { graphNodePath, listLinkState, listReturnPath, objectPath } from './objectLink';

describe('objectLink', () => {
  it('addresses hosts and services', () => {
    expect(objectPath('web 1')).toBe('/hosts/web%201');
    expect(objectPath('web-1', 'HTTP /health')).toBe('/services/web-1/HTTP%20%2Fhealth');
    expect(objectPath('web-1', '')).toBe('/hosts/web-1');
  });

  it('addresses the nodes of the impact graph', () => {
    expect(graphNodePath('web-1')).toBe('/hosts/web-1');
    expect(graphNodePath('web-1/Disk /var')).toBe('/services/web-1/Disk%20%2Fvar');
  });

  it('comes back to the list with its filters', () => {
    expect(listReturnPath('/hosts', listLinkState('?q=web&state=DOWN'))).toBe('/hosts?q=web&state=DOWN');
    expect(listReturnPath('/hosts', listLinkState(''))).toBe('/hosts');
    expect(listReturnPath('/hosts', null)).toBe('/hosts');
    expect(listReturnPath('/hosts', { listSearch: '//evil.example' })).toBe('/hosts');
    expect(listReturnPath('/hosts', { listSearch: 4 })).toBe('/hosts');
  });
});
