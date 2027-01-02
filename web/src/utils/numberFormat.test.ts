// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it } from 'vitest';
import { setLocale } from '../i18n/i18n';
import { formatCompact, formatCount, formatHealth, formatMeasure, problemCount } from './numberFormat';

/** Narrow and no-break spaces read as plain ones. */
const plain = (text: string) => text.replace(/\s/g, ' ');

describe('numbers', () => {
  afterEach(() => setLocale('en'));

  it('writes large counts as the language does', async () => {
    expect(formatCount(83_700)).toBe('83,700');
    expect([9_999, 83_700, 250_000].map(formatCompact)).toEqual(['9,999', '83.7K', '250K']);
    await setLocale('fr');
    expect(plain(formatCount(83_700))).toBe('83 700');
    expect(plain(formatCompact(83_700))).toBe('83,7 k');
  });

  it('never rounds a health up to 100 % while something is wrong', () => {
    expect(formatHealth(100)).toBe('100%');
    expect(formatHealth(99.9999)).toBe('99.99%');
    expect(formatHealth(99.34)).toBe('99.3%');
  });

  it('gives a measure the decimals its size deserves', () => {
    expect(formatMeasure(0.01234, 's')).toBe('0.012 s');
    expect(formatMeasure(96.7, '%')).toBe('96.7%');
    expect(formatMeasure(12_345.6, 'B')).toBe('12,346 B');
    expect(formatMeasure(3)).toBe('3');
  });

  it('agrees with the number', () => {
    expect(problemCount(1)).toBe('1 problem');
    expect(problemCount(1234)).toBe('1,234 problems');
  });
});
