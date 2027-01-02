// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { encodeTarget, parseTarget, sameTarget, searchWithTarget, targetLabel, type InspectTarget } from './inspectTarget';

describe('the address of the details', () => {
  it.each<InspectTarget>([
    { kind: 'group', selection: {} },
    { kind: 'group', selection: { realm: 'Paris', hostgroup: 'a & b' } },
    { kind: 'symptom', symptom: '00ab12' },
    { kind: 'symptom', symptom: '00ab12', selection: { realm: 'Paris' } },
    { kind: 'object', host: 'db-1' },
    { kind: 'object', host: 'db-1', service: 'Disk /var?x=1&y', metric: '/var' },
  ])('reads back %j', (target) => {
    const search = searchWithTarget('?q=web', target);
    const params = new URLSearchParams(search);
    expect(params.get('q')).toBe('web');
    expect(parseTarget(params.get('inspect'))).toEqual(target);
  });

  it('opens nothing for anything else', () => {
    for (const raw of [null, '', 'object', 'object?service=x', 'symptom?key=<script>', 'other?host=x']) {
      expect(parseTarget(raw)).toBeNull();
    }
  });

  it('closes without touching the rest of the address', () => {
    expect(searchWithTarget(searchWithTarget('?q=web', { kind: 'object', host: 'db-1' }), null)).toBe('?q=web');
    expect(searchWithTarget('', null)).toBe('');
  });

  it('tells targets apart and names them', () => {
    expect(sameTarget({ kind: 'object', host: 'a' }, { kind: 'object', host: 'a' })).toBe(true);
    expect(sameTarget({ kind: 'object', host: 'a' }, { kind: 'object', host: 'a', service: 'b' })).toBe(false);
    expect(sameTarget(null, { kind: 'object', host: 'a' })).toBe(false);
    expect(targetLabel({ kind: 'object', host: 'a', service: 'b' })).toBe('a / b');
    expect(encodeTarget({ kind: 'group', selection: {} })).toBe('group?');
  });
});
