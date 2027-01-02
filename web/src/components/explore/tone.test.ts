// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { exploreNode } from '../../__tests__/exploreFixtures';
import { cellSizeFor, nodeHeadline } from './nodeText';
import { barWidths, nodeTone, stateTone, toneCounts } from './tone';

describe('the tone of a group', () => {
  it.each([
    ['ok', {}],
    ['critical', { unhandled: 2, unhandled_critical: 1, unhandled_warning: 1 }],
    ['warning', { unhandled: 1, unhandled_warning: 1, handled_problems: 4 }],
    ['handled', { handled_problems: 1 }],
    ['impacted', { impacts: 12 }],
    ['pending', { weather: 'pending' as const }],
  ])('is %s', (tone, patch) => {
    expect(nodeTone(exploreNode('x', patch))).toBe(tone);
  });

  it('says how much there is to do first', () => {
    expect(nodeHeadline(exploreNode('x', { unhandled: 1, unhandled_critical: 1, impacts: 5 }))).toBe('1 to handle');
    expect(nodeHeadline(exploreNode('x', { impacts: 1200 }))).toBe('1,200 impacts');
    expect(nodeHeadline(exploreNode('x', { handled_problems: 2 }))).toBe('2 problems');
    expect(nodeHeadline(exploreNode('x'))).toBe('All well');
  });
});

describe('the tone of one object', () => {
  it('sets apart what someone looks after', () => {
    expect([stateTone('DOWN'), stateTone('UNREACHABLE'), stateTone('warning'), stateTone('OK', true)]).toEqual([
      'critical',
      'critical',
      'warning',
      'ok',
    ]);
    expect(stateTone('CRITICAL', true)).toBe('handled');
  });
});

describe('the bar of a group', () => {
  it('shows one problem among a hundred thousand services, and fills the bar exactly', () => {
    const parts = toneCounts(exploreNode('x', { services_critical: 1, services_warning: 1, services_ok: 99_998 }));
    expect(parts.map(({ tone }) => tone)).toEqual(['critical', 'warning', 'ok']);
    const widths = barWidths(parts);
    expect(Math.min(...widths)).toBe(2);
    expect(widths.reduce((sum, width) => sum + width, 0)).toBeCloseTo(100);
  });

  it('is empty for an empty group', () => {
    expect(barWidths([])).toEqual([]);
  });

  it('draws larger squares when there are fewer', () => {
    expect([12, 100, 500].map(cellSizeFor)).toEqual(['large', 'medium', 'small']);
  });
});
