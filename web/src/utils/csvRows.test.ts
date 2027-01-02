// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { countCsvDataRows } from './csvRows';

describe('countCsvDataRows', () => {
  it('returns 0 for empty or header-only CSV (with or without BOM / trailing newline)', () => {
    expect(countCsvDataRows('')).toBe(0);
    expect(countCsvDataRows('\uFEFF')).toBe(0);
    expect(countCsvDataRows('name,state\r\n')).toBe(0);
    expect(countCsvDataRows('\uFEFFname,state\r\n')).toBe(0);
    expect(countCsvDataRows('name,state')).toBe(0);
  });

  it('counts CRLF, LF, and non-trailing-newline data rows excluding header', () => {
    expect(countCsvDataRows('\uFEFFname,state\r\nh1,UP\r\nh2,DOWN\r\n')).toBe(2);
    expect(countCsvDataRows('name,state\nh1,UP\nh2,DOWN\nh3,UP')).toBe(3);
  });

  it('does not overcount embedded newlines or escaped quotes inside quoted RFC 4180 cells', () => {
    const csv = [
      '\uFEFFname,output',
      'h1,"line 1\r\nline 2\n""quoted"" line 3"',
      'h2,"OK - single line"',
      'h3,"multi\nline\r\noutput"',
      '',
    ].join('\r\n');
    expect(countCsvDataRows(csv)).toBe(3);
  });
});
