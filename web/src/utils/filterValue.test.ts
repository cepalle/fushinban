// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { filterWhenDone, filterWhileTyping, matchFilterValue } from './filterValue';

const known = ['Europe', 'US', 'us'];

describe('filterValue', () => {
  it('prefers the exact name, then ignores the letter case', () => {
    expect(matchFilterValue('us', known)).toBe('us');
    expect(matchFilterValue(' EUROPE ', known)).toBe('Europe');
    expect(matchFilterValue('Eur', known)).toBeUndefined();
  });

  it('waits for a whole name while typing', () => {
    expect(filterWhileTyping('', known)).toBe('');
    expect(filterWhileTyping('Eur', known)).toBeUndefined();
    expect(filterWhileTyping('europe', known)).toBe('Europe');
    expect(filterWhileTyping('Eur', [])).toBe('Eur');
  });

  it('takes an unknown name once the typing is over', () => {
    expect(filterWhenDone(' Mars ', known)).toBe('Mars');
    expect(filterWhenDone('europe', known)).toBe('Europe');
  });
});
