// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { RecurringDowntime } from '../api/types';
import { show } from '../i18n/i18n';
import {
  buildPreviewRequest,
  buildRecurringDowntimeRequest,
  buildTimezoneOptions,
  buildToggleEnabledRequest,
  createInitialRecurringDraft,
  filterRecurringSchedules,
  formatCadenceSummary,
  formatClockTime,
  formatDurationMinutes,
  formatGroupDowntimeToast,
  formatRecurringTarget,
  getNextOccurrence,
  isGroupDowntimeTargetType,
  normalizeWeekdays,
  parseClockTime,
  resolveDurationMinutes,
  supportsIncludeServices,
  supportsPropagate,
  toggleWeekday,
  type RecurringScheduleDraft,
} from './recurringSchedulePure';

function makeSchedule(overrides: Partial<RecurringDowntime> = {}): RecurringDowntime {
  return {
    id: 'rd-1',
    name: 'Weekly DB Patching',
    target_type: 'hostgroup',
    target_name: 'db-servers',
    include_services: true,
    schedule_kind: 'weekly',
    weekdays: [2, 4],
    start_hour: 2,
    start_minute: 0,
    duration_minutes: 120,
    timezone: 'UTC',
    fixed: true,
    comment: 'Automated patching window',
    author: 'alice',
    enabled: true,
    next_occurrences: ['2027-01-05T02:00:00Z', '2027-01-07T02:00:00Z'],
    created_at: '2027-01-01T00:00:00Z',
    updated_at: '2027-01-01T00:00:00Z',
    ...overrides,
  };
}

function makeDraft(overrides: Partial<RecurringScheduleDraft> = {}): RecurringScheduleDraft {
  return {
    ...createInitialRecurringDraft(null, 'UTC'),
    name: 'Nightly Backup',
    targetType: 'hostgroup',
    targetName: 'db-servers',
    ...overrides,
  };
}

describe('recurringSchedulePure', () => {
  it('classifies group target types and capability flags accurately', () => {
    expect(isGroupDowntimeTargetType('host')).toBe(false);
    expect(isGroupDowntimeTargetType('service')).toBe(false);
    expect(isGroupDowntimeTargetType('hostgroup')).toBe(true);
    expect(isGroupDowntimeTargetType('servicegroup')).toBe(true);
    expect(isGroupDowntimeTargetType('realm')).toBe(true);

    expect(supportsIncludeServices('hostgroup')).toBe(true);
    expect(supportsIncludeServices('realm')).toBe(true);
    expect(supportsIncludeServices('servicegroup')).toBe(false);
    expect(supportsIncludeServices('service')).toBe(false);

    expect(supportsPropagate('hostgroup')).toBe(true);
    expect(supportsPropagate('realm')).toBe(true);
    expect(supportsPropagate('servicegroup')).toBe(false);
    expect(supportsPropagate('host')).toBe(false);
  });

  it('builds deduplicated IANA timezone options while filtering out Local', () => {
    const opts = buildTimezoneOptions('Europe/Paris', 'America/Phoenix');
    expect(opts[0]).toBe('UTC');
    expect(opts[1]).toBe('Europe/Paris');
    expect(opts[2]).toBe('America/Phoenix');
    expect(new Set(opts).size).toBe(opts.length);

    const noLocal = buildTimezoneOptions('Local', 'local');
    expect(noLocal).not.toContain('Local');
    expect(noLocal).not.toContain('local');
    expect(noLocal[0]).toBe('UTC');
  });

  it('formats and parses wall-clock times and durations cleanly', () => {
    expect(formatClockTime(2, 5)).toBe('02:05');
    expect(formatClockTime(23, 59)).toBe('23:59');
    expect(parseClockTime('02:00')).toEqual({ hour: 2, minute: 0 });
    expect(parseClockTime('9:30')).toEqual({ hour: 9, minute: 30 });
    expect(parseClockTime('24:00')).toBeNull();
    expect(parseClockTime('12:60')).toBeNull();
    expect(parseClockTime('invalid')).toBeNull();

    expect(formatDurationMinutes(0)).toBe('0m');
    expect(formatDurationMinutes(30)).toBe('30m');
    expect(formatDurationMinutes(60)).toBe('1h');
    expect(formatDurationMinutes(90)).toBe('1h 30m');
    expect(formatDurationMinutes(120)).toBe('2h');
    expect(formatDurationMinutes(1440)).toBe('1d');
    expect(formatDurationMinutes(1530)).toBe('1d 1h 30m');
  });

  it('normalizes and toggles weekdays deterministically (0=Sun..6=Sat)', () => {
    expect(normalizeWeekdays([4, 2, 4, -1, 7, 0])).toEqual([0, 2, 4]);
    expect(toggleWeekday([2, 4], 0)).toEqual([0, 2, 4]);
    expect(toggleWeekday([0, 2, 4], 2)).toEqual([0, 4]);
    expect(toggleWeekday([2], 99)).toEqual([2]);
  });

  it('formats human-readable cadence summaries for daily, weekly, and monthly schedules', () => {
    expect(
      show(
        formatCadenceSummary(
          makeSchedule({
            schedule_kind: 'weekly',
            weekdays: [4, 2],
            start_hour: 2,
            start_minute: 0,
            duration_minutes: 120,
            timezone: 'UTC',
          }),
        ),
      ),
    ).toBe('Every Tue, Thu · 02:00 UTC · 2h');

    expect(
      show(
        formatCadenceSummary(
          makeSchedule({
            schedule_kind: 'monthly',
            day_of_month: 1,
            start_hour: 3,
            start_minute: 0,
            duration_minutes: 90,
            timezone: 'Europe/Paris',
          }),
        ),
      ),
    ).toBe('Monthly day 1 · 03:00 Europe/Paris · 1h 30m');

    expect(
      show(
        formatCadenceSummary(
          makeSchedule({
            schedule_kind: 'daily',
            start_hour: 4,
            start_minute: 15,
            duration_minutes: 30,
            timezone: 'America/New_York',
          }),
        ),
      ),
    ).toBe('Daily · 04:15 America/New_York · 30m');
  });

  it('formats targets and enforces include_services rules per target type', () => {
    expect(
      formatRecurringTarget(
        makeSchedule({
          target_type: 'hostgroup',
          target_name: 'db-servers',
          include_services: true,
        }),
      ),
    ).toEqual({ targetType: 'hostgroup', targetLabel: 'db-servers', includeServices: true });

    expect(
      formatRecurringTarget(
        makeSchedule({
          target_type: 'service',
          host_name: 'web-01',
          service_desc: 'HTTP',
          include_services: true,
        }),
      ),
    ).toEqual({ targetType: 'service', targetLabel: 'web-01 / HTTP', includeServices: false });

    expect(
      formatRecurringTarget(
        makeSchedule({
          target_type: 'servicegroup',
          target_name: 'checkout-svcs',
          include_services: true,
        }),
      ),
    ).toEqual({ targetType: 'servicegroup', targetLabel: 'checkout-svcs', includeServices: false });
  });

  it('selects next occurrence and filters/sorts schedules deterministically', () => {
    const nowMs = Date.parse('2027-01-04T00:00:00Z');
    const paused = makeSchedule({ id: 'rd-paused', name: 'Alpha Paused', enabled: false });
    const later = makeSchedule({
      id: 'rd-later',
      name: 'Later Window',
      next_occurrences: ['2027-01-08T02:00:00Z'],
    });
    const sooner = makeSchedule({
      id: 'rd-sooner',
      name: 'Sooner Window',
      target_type: 'realm',
      target_name: 'eu-west',
      next_occurrences: ['2027-01-03T01:00:00Z', '2027-01-05T02:00:00Z'],
    });

    expect(getNextOccurrence(paused, nowMs)).toBeNull();
    expect(getNextOccurrence(sooner, nowMs)?.iso).toBe('2027-01-05T02:00:00Z');

    const sortedAll = filterRecurringSchedules([paused, later, sooner], '', false, nowMs);
    expect(sortedAll.map((s) => s.id)).toEqual(['rd-sooner', 'rd-later', 'rd-paused']);

    const enabledOnly = filterRecurringSchedules([paused, later, sooner], '', true, nowMs);
    expect(enabledOnly.map((s) => s.id)).toEqual(['rd-sooner', 'rd-later']);

    const realmMatch = filterRecurringSchedules([paused, later, sooner], 'eu-west', false, nowMs);
    expect(realmMatch.map((s) => s.id)).toEqual(['rd-sooner']);
  });

  it('resolves preset and custom durations and validates preview requests', () => {
    expect(resolveDurationMinutes('30', '')).toBe(30);
    expect(resolveDurationMinutes('60', '')).toBe(60);
    expect(resolveDurationMinutes('120', '')).toBe(120);
    expect(resolveDurationMinutes('240', '')).toBe(240);
    expect(resolveDurationMinutes('custom', '90')).toBe(90);
    expect(resolveDurationMinutes('custom', '0')).toBeNull();
    expect(resolveDurationMinutes('custom', '43201')).toBeNull();
    expect(resolveDurationMinutes('custom', '12.5')).toBeNull();

    const weeklyOk = buildPreviewRequest(
      makeDraft({
        scheduleKind: 'weekly',
        weekdays: [4, 2],
        startTime: '02:30',
        durationPreset: 'custom',
        customDurationMinutes: '90',
        timezone: 'Europe/Paris',
      }),
    );
    expect(weeklyOk).toEqual({
      ok: true,
      value: {
        schedule_kind: 'weekly',
        weekdays: [2, 4],
        start_hour: 2,
        start_minute: 30,
        duration_minutes: 90,
        timezone: 'Europe/Paris',
        count: 5,
      },
    });

    const missingWeekdays = buildPreviewRequest(makeDraft({ scheduleKind: 'weekly', weekdays: [] }));
    expect(missingWeekdays.ok).toBe(false);

    const badMonthlyDay = buildPreviewRequest(makeDraft({ scheduleKind: 'monthly', dayOfMonth: '32' }));
    expect(badMonthlyDay.ok).toBe(false);

    const badTz = buildPreviewRequest(makeDraft({ timezone: 'Local' }));
    expect(badTz.ok).toBe(false);
  });

  it('builds validated create/update payloads and 1-click pause/resume payloads', () => {
    const emptyName = buildRecurringDowntimeRequest(makeDraft({ name: '   ' }));
    expect(emptyName.ok).toBe(false);

    const missingHost = buildRecurringDowntimeRequest(
      makeDraft({ targetType: 'host', hostName: '' }),
    );
    expect(missingHost.ok).toBe(false);

    const missingSvc = buildRecurringDowntimeRequest(
      makeDraft({ targetType: 'service', hostName: 'web-01', serviceDesc: '' }),
    );
    expect(missingSvc.ok).toBe(false);

    const hgPayload = buildRecurringDowntimeRequest(
      makeDraft({
        name: '  Weekly DB Patching  ',
        targetType: 'hostgroup',
        targetName: 'db-servers',
        includeServices: true,
        scheduleKind: 'weekly',
        weekdays: [4, 2],
        startTime: '02:00',
        durationPreset: '120',
        timezone: 'UTC',
        fixed: false,
        comment: '  Kernel updates  ',
        enabled: true,
      }),
    );
    expect(hgPayload).toEqual({
      ok: true,
      value: {
        name: 'Weekly DB Patching',
        target_type: 'hostgroup',
        target_name: 'db-servers',
        include_services: true,
        schedule_kind: 'weekly',
        weekdays: [2, 4],
        start_hour: 2,
        start_minute: 0,
        duration_minutes: 120,
        timezone: 'UTC',
        fixed: false,
        comment: 'Kernel updates',
        enabled: true,
      },
    });

    // Editing a schedule with non-preset duration maps cleanly to custom preset.
    const editDraft = createInitialRecurringDraft(makeSchedule({ duration_minutes: 90 }), 'UTC');
    expect(editDraft.durationPreset).toBe('custom');
    expect(editDraft.customDurationMinutes).toBe('90');

    // Toggle helper preserves all fields while flipping only `enabled`.
    const pausedPayload = buildToggleEnabledRequest(makeSchedule({ enabled: true }), false);
    expect(pausedPayload).toEqual({
      name: 'Weekly DB Patching',
      target_type: 'hostgroup',
      target_name: 'db-servers',
      include_services: true,
      schedule_kind: 'weekly',
      weekdays: [2, 4],
      start_hour: 2,
      start_minute: 0,
      duration_minutes: 120,
      timezone: 'UTC',
      fixed: true,
      comment: 'Automated patching window',
      enabled: false,
    });
  });

  it('formats group downtime outcome toasts with exact scheduled, denied, and failed counts', () => {
    const okToast = formatGroupDowntimeToast({
      target_type: 'hostgroup',
      target_name: 'db-servers',
      scheduled: 5,
      failed: 0,
      denied: 0,
    });
    expect(okToast.kind).toBe('success');
    expect(show(okToast.message)).toBe('Scheduled 5 downtime(s) for hostgroup:db-servers.');

    const deniedToast = formatGroupDowntimeToast({
      target_type: 'realm',
      target_name: 'eu-west',
      scheduled: 3,
      failed: 0,
      denied: 2,
    });
    expect(deniedToast.kind).toBe('warning');
    expect(show(deniedToast.message)).toBe(
      'Scheduled 3 downtime(s) for realm:eu-west (2 denied).',
    );

    const failedToast = formatGroupDowntimeToast({
      target_type: 'servicegroup',
      target_name: 'payments',
      scheduled: 2,
      failed: 1,
      denied: 0,
    });
    expect(failedToast.kind).toBe('warning');
    expect(show(failedToast.message)).toBe(
      'Scheduled 2 downtime(s) for servicegroup:payments (1 failed).',
    );

    const bothToast = formatGroupDowntimeToast({
      target_type: 'hostgroup',
      target_name: 'web',
      scheduled: 0,
      failed: 2,
      denied: 3,
    });
    expect(bothToast.kind).toBe('error');
    expect(show(bothToast.message)).toBe(
      'Scheduled 0 downtime(s) for hostgroup:web (2 failed, 3 denied).',
    );
  });
});
