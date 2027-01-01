// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { phrase } from '../i18n/i18n';
import {
  buildAcknowledgeExpireCommand,
  buildCustomNotificationCommand,
  buildRawToggleCommand,
  classifyDowntimeStatus,
  resolveDowntimePreset,
  toLocalDateTimeInput,
  validateDowntimeWindow,
  validateFutureTimestamp,
} from './commandBuilder';

const FIXED_NOW_MS = Date.parse('2026-12-30T12:00:00Z');
const FIXED_NOW_UNIX = Math.floor(FIXED_NOW_MS / 1000);

describe('toLocalDateTimeInput', () => {
  it('formats local date/time parts with zero padding and rejects non-finite timestamps', () => {
    const sample = new Date(2026, 0, 5, 7, 9).getTime();
    expect(toLocalDateTimeInput(sample)).toBe('2026-01-05T07:09');
    expect(toLocalDateTimeInput(Number.NaN)).toBe('');
    expect(toLocalDateTimeInput(Number.POSITIVE_INFINITY)).toBe('');
  });
});

describe('validateDowntimeWindow & resolveDowntimePreset', () => {
  it('resolves preset durations relative to explicit nowMs', () => {
    const res = resolveDowntimePreset('2', '', '', FIXED_NOW_MS);
    expect(res.ok).toBe(true);
    if (!res.ok) return;
    expect(res.value.startTime).toBe('2026-12-30T12:00:00.000Z');
    expect(res.value.endTime).toBe('2026-12-30T14:00:00.000Z');
    expect(res.value.endMs - res.value.startMs).toBe(2 * 3600 * 1000);
  });

  it('rejects non-positive or non-numeric preset durations', () => {
    expect(validateDowntimeWindow({ mode: 'preset', durationHours: 0 }, FIXED_NOW_MS)).toEqual({
      ok: false,
      error: phrase('Duration must be a positive number of hours.'),
    });
    expect(resolveDowntimePreset('invalid', '', '', FIXED_NOW_MS)).toEqual({
      ok: false,
      error: phrase('Duration must be a positive number of hours.'),
    });
  });

  it('validates custom start/end windows and rejects reversed, equal, or invalid dates', () => {
    const okRes = resolveDowntimePreset(
      'custom',
      '2026-12-30T14:00:00Z',
      '2026-12-30T16:30:00Z',
      FIXED_NOW_MS,
    );
    expect(okRes.ok).toBe(true);
    if (okRes.ok) {
      expect(okRes.value.startTime).toBe('2026-12-30T14:00:00.000Z');
      expect(okRes.value.endTime).toBe('2026-12-30T16:30:00.000Z');
    }

    expect(
      resolveDowntimePreset('custom', '2026-12-30T16:00:00Z', '2026-12-30T14:00:00Z', FIXED_NOW_MS),
    ).toEqual({ ok: false, error: phrase('End time must be after start time.') });
    expect(
      resolveDowntimePreset('custom', '2026-12-30T14:00:00Z', '2026-12-30T14:00:00Z', FIXED_NOW_MS),
    ).toEqual({ ok: false, error: phrase('End time must be after start time.') });
    expect(resolveDowntimePreset('custom', 'bad', '2026-12-30T16:00:00Z', FIXED_NOW_MS)).toEqual({
      ok: false,
      error: phrase('End time must be after start time.'),
    });
  });
});

describe('validateFutureTimestamp & buildAcknowledgeExpireCommand', () => {
  it('rejects past, equal, or unparseable expiration timestamps', () => {
    expect(validateFutureTimestamp('2026-12-30T11:59:59Z', FIXED_NOW_MS)).toEqual({
      ok: false,
      error: phrase('Expiration time must be in the future.'),
    });
    expect(validateFutureTimestamp('2026-12-30T12:00:00Z', FIXED_NOW_MS)).toEqual({
      ok: false,
      error: phrase('Expiration time must be in the future.'),
    });
    expect(validateFutureTimestamp('invalid', FIXED_NOW_MS)).toEqual({
      ok: false,
      error: phrase('Expiration time must be in the future.'),
    });
  });

  it('builds sanitized ACKNOWLEDGE_SVC_PROBLEM_EXPIRE and ACKNOWLEDGE_HOST_PROBLEM_EXPIRE lines', () => {
    const expireIso = '2026-12-30T14:00:00Z';
    const expUnix = Math.floor(Date.parse(expireIso) / 1000);

    const svcRes = buildAcknowledgeExpireCommand(
      {
        objectType: 'service',
        hostName: 'web-01',
        serviceDesc: 'HTTP',
        sticky: true,
        notify: true,
        persistent: false,
        expireAt: expireIso,
        author: 'alice;evil',
        comment: 'Fix;soon\nnow',
      },
      FIXED_NOW_MS,
    );
    expect(svcRes).toEqual({
      ok: true,
      value: `[${FIXED_NOW_UNIX}] ACKNOWLEDGE_SVC_PROBLEM_EXPIRE;web-01;HTTP;2;1;0;${expUnix};alice evil;Fix soon now`,
    });

    const hostRes = buildAcknowledgeExpireCommand(
      {
        objectType: 'host',
        hostName: 'db-01',
        sticky: false,
        notify: false,
        persistent: true,
        expireAt: expireIso,
        author: '',
        comment: '',
      },
      FIXED_NOW_MS,
    );
    expect(hostRes).toEqual({
      ok: true,
      value: `[${FIXED_NOW_UNIX}] ACKNOWLEDGE_HOST_PROBLEM_EXPIRE;db-01;1;0;1;${expUnix};console;Acknowledged via NOC console`,
    });
  });
});

describe('buildCustomNotificationCommand', () => {
  it('builds host & service custom notifications with option bitmask and sanitizes delimiters', () => {
    const hostRes = buildCustomNotificationCommand(
      {
        objectType: 'host',
        hostName: 'web-01',
        broadcast: true,
        forced: true,
        author: 'ops',
        comment: 'Check;now',
      },
      FIXED_NOW_MS,
    );
    expect(hostRes).toEqual({
      ok: true,
      value: `[${FIXED_NOW_UNIX}] SEND_CUSTOM_HOST_NOTIFICATION;web-01;3;ops;Check now`,
    });

    const svcRes = buildCustomNotificationCommand(
      {
        objectType: 'service',
        hostName: 'web-01',
        serviceDesc: 'HTTP',
        broadcast: false,
        forced: true,
        author: '',
        comment: 'Escalating',
      },
      FIXED_NOW_MS,
    );
    expect(svcRes).toEqual({
      ok: true,
      value: `[${FIXED_NOW_UNIX}] SEND_CUSTOM_SVC_NOTIFICATION;web-01;HTTP;2;console;Escalating`,
    });

    expect(
      buildCustomNotificationCommand(
        {
          objectType: 'host',
          hostName: 'web-01',
          broadcast: false,
          forced: false,
          author: 'ops',
          comment: ' ; \n ',
        },
        FIXED_NOW_MS,
      ),
    ).toEqual({ ok: false, error: phrase('Comment is required for custom notifications.') });
  });
});

describe('classifyDowntimeStatus', () => {
  it('classifies cancelled, active, scheduled, and ended downtimes relative to nowMs', () => {
    expect(
      classifyDowntimeStatus(
        { cancelled: true, active: true, end_time: '2026-12-30T14:00:00Z' },
        FIXED_NOW_MS,
      ),
    ).toBe('CANCELLED');
    expect(
      classifyDowntimeStatus(
        { cancelled: false, active: true, end_time: '2026-12-30T14:00:00Z' },
        FIXED_NOW_MS,
      ),
    ).toBe('ACTIVE');
    expect(
      classifyDowntimeStatus(
        { cancelled: false, active: false, end_time: '2026-12-30T14:00:00Z' },
        FIXED_NOW_MS,
      ),
    ).toBe('SCHEDULED');
    expect(
      classifyDowntimeStatus(
        { cancelled: false, active: false, end_time: '2026-12-30T11:00:00Z' },
        FIXED_NOW_MS,
      ),
    ).toBe('ENDED');
  });
});

describe('buildRawToggleCommand', () => {
  it('builds sanitized host and service toggle commands for passive checks, event handlers, and flap detection', () => {
    expect(
      buildRawToggleCommand(
        {
          feature: 'passive_checks',
          enabled: false,
          objectType: 'service',
          hostName: 'web-01',
          serviceDesc: 'HTTP;API',
        },
        FIXED_NOW_MS,
      ),
    ).toBe(`[${FIXED_NOW_UNIX}] DISABLE_PASSIVE_SVC_CHECKS;web-01;HTTP API`);

    expect(
      buildRawToggleCommand(
        {
          feature: 'passive_checks',
          enabled: true,
          objectType: 'host',
          hostName: 'web-01',
        },
        FIXED_NOW_MS,
      ),
    ).toBe(`[${FIXED_NOW_UNIX}] ENABLE_PASSIVE_HOST_CHECKS;web-01`);

    expect(
      buildRawToggleCommand(
        {
          feature: 'event_handler',
          enabled: true,
          objectType: 'service',
          hostName: 'web-01',
          serviceDesc: 'HTTP',
        },
        FIXED_NOW_MS,
      ),
    ).toBe(`[${FIXED_NOW_UNIX}] ENABLE_SVC_EVENT_HANDLER;web-01;HTTP`);

    expect(
      buildRawToggleCommand(
        {
          feature: 'event_handler',
          enabled: false,
          objectType: 'host',
          hostName: 'db-01',
        },
        FIXED_NOW_MS,
      ),
    ).toBe(`[${FIXED_NOW_UNIX}] DISABLE_HOST_EVENT_HANDLER;db-01`);

    expect(
      buildRawToggleCommand(
        {
          feature: 'flap_detection',
          enabled: false,
          objectType: 'service',
          hostName: 'web-01',
          serviceDesc: 'HTTP',
        },
        FIXED_NOW_MS,
      ),
    ).toBe(`[${FIXED_NOW_UNIX}] DISABLE_SVC_FLAP_DETECTION;web-01;HTTP`);

    expect(
      buildRawToggleCommand(
        {
          feature: 'flap_detection',
          enabled: true,
          objectType: 'host',
          hostName: 'db-01',
        },
        FIXED_NOW_MS,
      ),
    ).toBe(`[${FIXED_NOW_UNIX}] ENABLE_HOST_FLAP_DETECTION;db-01`);
  });
});
