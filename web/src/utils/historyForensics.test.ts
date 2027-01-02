// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { AuditEntry } from '../api/types';
import {
  collectAuditFacets,
  extractAuditDetailFields,
  filterAuditEntries,
  formatAuditDetailsPretty,
  formatAuditDetailsSummary,
  isHistoryRangePreset,
  isHistoryStateFilter,
  isHistoryStateTypeFilter,
  resolveActiveRangePreset,
} from './historyForensics';

describe('historyForensics', () => {
  it('validates range presets, state filters, and state type filters with type guards', () => {
    expect(isHistoryRangePreset('1h')).toBe(true);
    expect(isHistoryRangePreset('30d')).toBe(true);
    expect(isHistoryRangePreset('')).toBe(true);
    expect(isHistoryRangePreset('99d')).toBe(false);

    expect(isHistoryStateFilter('CRITICAL')).toBe(true);
    expect(isHistoryStateFilter('BOGUS')).toBe(false);

    expect(isHistoryStateTypeFilter('HARD')).toBe(true);
    expect(isHistoryStateTypeFilter('SOFT')).toBe(true);
    expect(isHistoryStateTypeFilter('OTHER')).toBe(false);
  });

  it('resolves active preset from URL from/to params and detects custom ranges', () => {
    expect(resolveActiveRangePreset('', '')).toBe('');
    expect(resolveActiveRangePreset('6h', '')).toBe('6h');
    expect(resolveActiveRangePreset('7d', '')).toBe('7d');
    expect(resolveActiveRangePreset('2027-01-01T00:00:00Z', '')).toBeNull();
    expect(resolveActiveRangePreset('24h', '2027-01-02T00:00:00Z')).toBeNull();
  });

  it('extracts structured key/value audit detail fields from objects, arrays, and JSON strings', () => {
    expect(extractAuditDetailFields(undefined)).toEqual([]);
    expect(extractAuditDetailFields(null)).toEqual([]);
    expect(extractAuditDetailFields({ pack: 'http', count: 3, nested: { ok: true } })).toEqual([
      { key: 'pack', value: 'http' },
      { key: 'count', value: '3' },
      { key: 'nested', value: '{"ok":true}' },
    ]);
    expect(extractAuditDetailFields(['a', 2])).toEqual([
      { key: '[0]', value: 'a' },
      { key: '[1]', value: '2' },
    ]);
    expect(extractAuditDetailFields('{"sha":"abc123"}')).toEqual([
      { key: 'sha', value: 'abc123' },
    ]);
    expect(extractAuditDetailFields('plain note')).toEqual([{ key: 'value', value: 'plain note' }]);
  });

  it('formats compact summary and pretty JSON audit details', () => {
    expect(formatAuditDetailsSummary({})).toBe('—');
    expect(formatAuditDetailsSummary({ a: 1 })).toBe('{"a":1}');
    expect(formatAuditDetailsPretty({ a: 1 })).toBe('{\n  "a": 1\n}');
    expect(formatAuditDetailsPretty('{"k":"v"}')).toBe('{\n  "k": "v"\n}');
    expect(formatAuditDetailsPretty(null)).toBe('');
  });

  it('filters audit entries by actor/action and collects sorted facets', () => {
    const entries: AuditEntry[] = [
      { id: 1, actor: 'bob', action: 'INSTALL_PACK', target: 'http', occurred_at: '2027-01-01T00:00:00Z' },
      { id: 2, actor: 'alice', action: 'RELOAD_CONFIG', target: 'arbiter', occurred_at: '2027-01-01T00:01:00Z' },
      { id: 3, actor: 'alice', action: 'INSTALL_PACK', target: 'postgres', occurred_at: '2027-01-01T00:02:00Z' },
    ];

    expect(collectAuditFacets(entries)).toEqual({
      actors: ['alice', 'bob'],
      actions: ['INSTALL_PACK', 'RELOAD_CONFIG'],
    });
    expect(filterAuditEntries(entries, 'alice', '')).toHaveLength(2);
    expect(filterAuditEntries(entries, 'alice', 'RELOAD')).toEqual([entries[1]]);
    expect(filterAuditEntries(entries, '', '')).toEqual(entries);
  });
});
