// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { exploreNode, exploreObject, problemGroup } from '../__tests__/exploreFixtures';
import { resolveLevel, resolveView } from './explorerState';
import {
  cleanSelection,
  combineSelections,
  deepestField,
  elementLabel,
  explorePath,
  levelBelow,
  levelsWithin,
  narrowSelection,
  problemsPath,
  selectionLabel,
} from './selection';
import { nodeLabel, nodeTarget, problemGroupLabel, problemGroupTarget } from './targets';

describe('selection', () => {
  it('keeps only known fields that hold something', () => {
    expect(cleanSelection({ realm: ' Paris ', hostgroup: '', host: 3, other: 'x' })).toEqual({ realm: 'Paris' });
  });

  it('gives the more precise of two selections the last word', () => {
    expect(combineSelections({ realm: 'Paris', check: 'CPU' }, { realm: 'Lyon', hostgroup: 'db' })).toEqual({
      realm: 'Lyon',
      check: 'CPU',
      hostgroup: 'db',
    });
  });

  it('goes down one level at a time, from realms to services', () => {
    let selection = {};
    const path: string[] = [];
    let level = levelsWithin(selection)[0] ?? 'service';
    for (let i = 0; i < 10 && level !== 'service'; i += 1) {
      path.push(level);
      selection = narrowSelection(selection, level, 'x');
      level = levelBelow(level, selection);
    }
    expect([...path, level]).toEqual(['realm', 'hostgroup', 'host', 'service']);
  });

  it('leaves out the levels a selection settles', () => {
    expect(levelsWithin({ realm: 'Paris', check: 'CPU' })).toEqual(['hostgroup', 'servicegroup', 'business_impact', 'host', 'service']);
    expect(levelsWithin({ host: 'db-1' })).not.toContain('realm');
  });

  it('names a selection and its elements', () => {
    expect(selectionLabel({})).toBe('Whole installation');
    expect(selectionLabel({ host: 'db-1', realm: 'Paris' })).toBe('Paris › db-1');
    expect(elementLabel('hostgroup', 'ungrouped')).toBe('No group');
    expect(elementLabel('check', 'ungrouped')).toBe('ungrouped');
    expect(deepestField({ realm: 'Paris', check: 'CPU' })).toBe('check');
  });

  it('writes addresses that hold the whole selection', () => {
    expect(explorePath({})).toBe('/explore');
    expect(explorePath({ hostgroup: 'a&b' }, { level: 'host', show: 'problems', state: 'DOWN' })).toBe(
      '/explore?by=host&hostgroup=a%26b&show=problems&state=DOWN',
    );
    expect(problemsPath({ realm: 'Paris' }, 'abc')).toBe('/problems?realm=Paris&symptom=abc');
  });
});

describe('what the explorer shows', () => {
  it('follows the address, or picks what is worth a look', () => {
    expect(resolveLevel('host', {}, true)).toBe('host');
    expect(resolveLevel('nonsense', {}, true)).toBe('realm');
    expect(resolveLevel('', {}, false)).toBe('hostgroup');
    expect(resolveLevel('', { hostgroup: 'db' }, true)).toBe('host');
    expect(resolveView('', 'host')).toBe('mosaic');
    expect(resolveView('', 'service')).toBe('table');
    expect(resolveView('table', 'realm')).toBe('table');
  });
});

describe('what an element opens', () => {
  it('opens an object, or a smaller part of the installation', () => {
    const service = exploreNode('db-1/CPU', { object: exploreObject('db-1', 'CPU') });
    expect(nodeTarget({ realm: 'Paris' }, 'service', service)).toEqual({ kind: 'object', host: 'db-1', service: 'CPU' });
    expect(nodeTarget({ realm: 'Paris' }, 'hostgroup', exploreNode('db'))).toEqual({
      kind: 'group',
      selection: { realm: 'Paris', hostgroup: 'db' },
    });
    expect(nodeLabel('service', service)).toBe('db-1 / CPU');
    expect(nodeLabel('service', service, { host: 'db-1' })).toBe('CPU');
  });

  it('opens the symptom, the host or the place that problems share', () => {
    const group = problemGroup('00ab');
    expect(problemGroupTarget({ realm: 'Paris' }, 'symptom', group)).toEqual({
      kind: 'symptom',
      symptom: '00ab',
      selection: { realm: 'Paris' },
    });
    expect(problemGroupTarget({}, 'host', problemGroup('db-1'))).toEqual({ kind: 'object', host: 'db-1' });
    expect(problemGroupTarget({}, 'realm', problemGroup('Paris'))).toEqual({ kind: 'group', selection: { realm: 'Paris' } });
    expect(problemGroupLabel('symptom', group)).toBe('Disk /');
    expect(problemGroupLabel('symptom', problemGroup('00ab', { service_desc: undefined }))).toBe('Host check');
  });
});
