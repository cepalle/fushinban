// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { phrase } from '../i18n/i18n';
import { parseActionLinks } from './actionLinks';

describe('parseActionLinks', () => {
  it('keeps a single URL whole, commas included', () => {
    expect(parseActionLinks(' https://graphs.example/a,b ')).toEqual([
      { url: 'https://graphs.example/a,b', label: phrase('Action URL') },
    ]);
  });

  it('reads the several links of Shinken', () => {
    expect(parseActionLinks('https://a.example/x,icon.png,Graphs|https://b.example/y,icon.png,')).toEqual([
      { url: 'https://a.example/x', label: 'Graphs' },
      { url: 'https://b.example/y', label: phrase('Action URL') },
    ]);
  });

  it('drops what is not a web address', () => {
    expect(parseActionLinks(undefined)).toEqual([]);
    expect(parseActionLinks('javascript:alert(1)')).toEqual([]);
    expect(parseActionLinks('javascript:alert(1),i,Bad|https://a.example,i,Good')).toEqual([
      { url: 'https://a.example', label: 'Good' },
    ]);
  });
});
