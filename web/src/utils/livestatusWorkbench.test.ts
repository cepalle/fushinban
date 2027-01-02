// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import {
  MAX_LQL_HISTORY,
  buildLivestatusCsv,
  buildLivestatusJson,
  detectLqlTable,
  detectRowInspectTarget,
  filterAndSortLivestatusRows,
  insertLqlSnippet,
  parseLqlHistoryJson,
  pushLqlHistory,
  toggleLivestatusSort,
} from './livestatusWorkbench';

describe('livestatusWorkbench', () => {
  it('inserts table GET, appends unique columns, and appends Filter/Stats lines cleanly', () => {
    const base = 'GET hosts\nColumns: name state_name\nFilter: is_problem = 1';
    expect(detectLqlTable(base)).toBe('hosts');

    const switched = insertLqlSnippet(base, 'services', 'replace_get');
    expect(switched).toBe('GET services\nColumns: name state_name\nFilter: is_problem = 1');
    expect(detectLqlTable(switched)).toBe('services');

    const withCol = insertLqlSnippet(base, 'realm', 'append_column');
    expect(withCol).toBe('GET hosts\nColumns: name state_name realm\nFilter: is_problem = 1');
    // Duplicate column is ignored
    expect(insertLqlSnippet(withCol, 'realm', 'append_column')).toBe(withCol);

    // Appends Columns line when absent
    expect(insertLqlSnippet('GET status', 'program_version', 'append_column')).toBe(
      'GET status\nColumns: program_version',
    );

    expect(insertLqlSnippet('GET hosts', 'Limit: 50', 'append_line')).toBe('GET hosts\nLimit: 50');
  });

  it('persists bounded deduplicated LQL history with Zod safety', () => {
    expect(parseLqlHistoryJson(null)).toEqual([]);
    expect(parseLqlHistoryJson('not json')).toEqual([]);
    expect(parseLqlHistoryJson(JSON.stringify([{ bad: true }]))).toEqual([]);

    let history = pushLqlHistory([], {
      id: '1',
      query: 'GET hosts',
      ranAt: '2027-01-01T00:00:00Z',
      count: 5,
      durationMs: 1.2,
    });
    for (let i = 0; i < 20; i += 1) {
      history = pushLqlHistory(history, {
        id: `run-${i}`,
        query: `GET hosts\nLimit: ${i}`,
        ranAt: '2027-01-01T00:00:00Z',
        count: i,
        durationMs: 0.5,
      });
    }
    expect(history).toHaveLength(MAX_LQL_HISTORY);

    // Re-running an identical query deduplicates it to the top
    const deduped = pushLqlHistory(history, {
      id: 'repeat',
      query: '  GET hosts\nLimit: 10  ',
      ranAt: '2027-01-02T00:00:00Z',
      count: 10,
      durationMs: 0.8,
    });
    expect(deduped).toHaveLength(MAX_LQL_HISTORY);
    expect(deduped[0]?.id).toBe('repeat');

    const roundTripped = parseLqlHistoryJson(JSON.stringify(deduped));
    expect(roundTripped).toEqual(deduped);
  });

  it('filters and sorts rows numerically and alphabetically', () => {
    const rows = [
      ['web-10', 2, 'CRITICAL'],
      ['web-2', 1, 'WARNING'],
      ['db-1', 0, 'OK'],
    ];

    expect(filterAndSortLivestatusRows(rows, 'web', null)).toEqual([rows[0], rows[1]]);

    const ascSort = toggleLivestatusSort(null, 1);
    expect(ascSort).toEqual({ columnIndex: 1, direction: 'asc' });
    expect(filterAndSortLivestatusRows(rows, '', ascSort).map((r) => r[0])).toEqual([
      'db-1',
      'web-2',
      'web-10',
    ]);

    const descSort = toggleLivestatusSort(ascSort, 1);
    expect(descSort).toEqual({ columnIndex: 1, direction: 'desc' });
    expect(filterAndSortLivestatusRows(rows, '', descSort).map((r) => r[0])).toEqual([
      'web-10',
      'web-2',
      'db-1',
    ]);
    expect(toggleLivestatusSort(descSort, 1)).toBeNull();
  });

  it('builds formula-safe RFC-4180 CSV and keyed JSON exports', () => {
    const cols = ['name', 'output', 'tags'];
    const rows = [['web-01', '=CMD|calc', ['edge', 'prod']]];

    const csv = buildLivestatusCsv(cols, rows);
    expect(csv).toBe('name,output,tags\r\nweb-01,\'=CMD|calc,"edge, prod"');

    const json = JSON.parse(buildLivestatusJson(cols, rows)) as unknown;
    expect(json).toEqual([{ name: 'web-01', output: '=CMD|calc', tags: ['edge', 'prod'] }]);
  });

  it('auto-detects host and service inspect targets without false positives on non-host tables', () => {
    expect(
      detectRowInspectTarget(['name', 'state_name'], ['web-01', 'UP'], 0, 'GET hosts'),
    ).toEqual({ kind: 'object', host: 'web-01' });

    expect(
      detectRowInspectTarget(['name', 'members'], ['web-tier', ['web-01']], 0, 'GET hostgroups'),
    ).toBeNull();

    expect(
      detectRowInspectTarget(
        ['host_name', 'description', 'state_name'],
        ['web-01', 'HTTP', 'CRITICAL'],
        0,
        'GET services',
      ),
    ).toEqual({ kind: 'object', host: 'web-01' });

    expect(
      detectRowInspectTarget(
        ['host_name', 'description', 'state_name'],
        ['web-01', 'HTTP', 'CRITICAL'],
        1,
        'GET services',
      ),
    ).toEqual({ kind: 'object', host: 'web-01', service: 'HTTP' });
  });
});
