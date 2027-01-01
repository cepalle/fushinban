// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { relativeTimeLabel, stateAgeLabel } from './relativeTime';

const NOW = Date.parse('2027-01-01T12:00:00Z');

describe('relativeTimeLabel', () => {
  it('says how long ago, or in how long', () => {
    expect(relativeTimeLabel('2027-01-01T11:48:00Z', NOW)).toBe('12m ago');
    expect(relativeTimeLabel('2026-12-29T08:00:00Z', NOW)).toBe('3d 4h ago');
    expect(relativeTimeLabel('2027-01-01T14:15:00Z', NOW)).toBe('in 2h 15m');
  });

  it('accepts a small clock difference in both directions', () => {
    expect(relativeTimeLabel('2027-01-01T11:59:10Z', NOW)).toBe('just now');
    expect(relativeTimeLabel('2027-01-01T12:00:40Z', NOW)).toBe('just now');
  });

  it('has nothing to say without an instant', () => {
    for (const value of [undefined, null, '', 'nonsense', '0001-01-01T00:00:00Z']) {
      expect(relativeTimeLabel(value, NOW)).toBeNull();
      expect(stateAgeLabel(value, NOW)).toBeNull();
    }
  });
});

describe('stateAgeLabel', () => {
  it('gives the age of a state, never a negative one', () => {
    expect(stateAgeLabel('2027-01-01T09:45:00Z', NOW)).toBe('for 2h 15m');
    expect(stateAgeLabel('2027-01-01T11:59:30Z', NOW)).toBe('for <1m');
    expect(stateAgeLabel('2027-01-01T12:05:00Z', NOW)).toBe('for <1m');
  });
});
