// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { diagnosisOf } from '../../__tests__/exploreFixtures';
import type { DiagnosisFinding } from '../../api/explore';
import { t } from '../../i18n/i18n';
import { diagnosisReport, findingText } from './findingText';

const NOW = Date.parse('2027-01-01T11:00:00Z');
const { target } = diagnosisOf('db-1', 'Disk /');

function words(finding: Partial<DiagnosisFinding> & { code: string }): string | null {
  const text = findingText({ level: 'clue', ...finding }, target, NOW);
  return text && t(text.message, { object: 'sw-1', ...text.vars });
}

describe('findings in words', () => {
  it('says what to repair, and where to look', () => {
    expect(words({ code: 'caused_by', state: 'DOWN', object: { host_name: 'sw-1' } })).toBe(
      'sw-1 is DOWN, and brings this one down: repair it first.',
    );
    expect(words({ code: 'threshold', name: 'used', value: 96.7, limit: 95, unit: '%' })).toBe(
      'used is at 96.7%, beyond its threshold of 95%.',
    );
    expect(words({ code: 'same_host', count: 1 })).toBe('sw-1 failed at the same time on this host.');
    expect(words({ code: 'same_host', count: 1200 })).toContain('1,200 other checks');
    expect(words({ code: 'check_failed', name: 'timeout' })).toContain('ran out of time');
    expect(words({ code: 'check_failed', name: 'something new' })).toContain('could not tell the state');
    expect(words({ code: 'downtime_ended', name: 'kernel patch', at: '2027-01-01T10:55:00Z' })).toBe(
      'A maintenance window (kernel patch) ended shortly before, 5m ago.',
    );
    expect(words({ code: 'downtime_ended', at: '2027-01-01T10:55:00Z' })).toBe(
      'A maintenance window ended shortly before, 5m ago.',
    );
    expect(words({ code: 'not_confirmed' })).toBe('Not confirmed yet: attempt 3 of 3.');
  });

  it('leaves out what a newer server found and this console has no words for', () => {
    expect(words({ code: 'moon_phase' })).toBeNull();
  });
});

describe('the summary to paste in a ticket', () => {
  it('holds the state, the findings that have words, what suffers and the address', () => {
    const report = diagnosisReport(
      diagnosisOf('db-1', 'Disk /', {
        findings: [
          { code: 'host_down', level: 'cause', state: 'DOWN', object: { host_name: 'db-1' } },
          { code: 'moon_phase', level: 'fact' },
        ],
        impacts: { total: 1200, items: [] },
      }),
      'https://noc.example/services/db-1/Disk',
      NOW,
    );
    expect(report.split('\n')).toEqual([
      'CRITICAL · db-1 / Disk /',
      'it broke',
      'Since 2027-01-01T10:00:00Z',
      '- Its host db-1 is DOWN.',
      '- 1,200 objects suffer from it',
      'https://noc.example/services/db-1/Disk',
    ]);
  });
});
