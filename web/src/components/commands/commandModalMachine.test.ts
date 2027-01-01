// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { phrase } from '../../i18n/i18n';
import {
  createCommandModalModel,
  updateCommandModal,
  validateCommandModalSubmission,
} from './commandModalMachine';

const NOW_1 = Date.parse('2026-12-30T10:00:00Z');
const NOW_2 = Date.parse('2026-12-30T15:00:00Z');

describe('commandModalMachine', () => {
  it('resets cleanly with fresh timestamps whenever reopened (prevents stale BulkActionModal state)', () => {
    let m = createCommandModalModel('downtime', NOW_1);
    expect(m.tag).toBe('downtime');
    m = updateCommandModal(m, { type: 'set_comment', value: 'Old ticket' });
    m = updateCommandModal(m, { type: 'set_duration_preset', value: 'custom' });
    m = updateCommandModal(m, { type: 'set_validation_error', error: 'Old error' });
    m = updateCommandModal(m, { type: 'close' });
    expect(m).toEqual({ tag: 'closed' });

    const reopened = updateCommandModal(m, { type: 'open', kind: 'downtime', nowMs: NOW_2 });
    expect(reopened.tag).toBe('downtime');
    if (reopened.tag === 'downtime') {
      expect(reopened.comment).toBe('');
      expect(reopened.durationPreset).toBe('2');
      expect(reopened.validationError).toBe('');
      expect(reopened.customStart).not.toBe('');
      expect(reopened.customEnd).not.toBe(reopened.customStart);
    }
  });

  it('validates ack defaults and expiring timestamps deterministically', () => {
    let m = createCommandModalModel('ack', NOW_1);
    const defaultSub = validateCommandModalSubmission(m, NOW_1, {
      ackComment: 'Bulk acknowledged via NOC console',
    });
    expect(defaultSub).toEqual({
      ok: true,
      value: {
        kind: 'ack',
        comment: 'Bulk acknowledged via NOC console',
        sticky: true,
        persistent: false,
        notify: true,
        includeAcknowledged: false,
      },
    });

    m = updateCommandModal(m, { type: 'set_ack_expire', value: '2026-12-30T09:00:00Z' });
    expect(validateCommandModalSubmission(m, NOW_1)).toEqual({
      ok: false,
      error: phrase('Expiration time must be in the future.'),
    });

    m = updateCommandModal(m, { type: 'set_ack_expire', value: '2026-12-30T12:00:00Z' });
    m = updateCommandModal(m, { type: 'set_comment', value: 'INC-99' });
    m = updateCommandModal(m, { type: 'set_sticky', value: false });
    m = updateCommandModal(m, { type: 'set_persistent', value: true });
    m = updateCommandModal(m, { type: 'set_notify', value: false });
    expect(validateCommandModalSubmission(m, NOW_1)).toEqual({
      ok: true,
      value: {
        kind: 'ack',
        comment: 'INC-99',
        sticky: false,
        persistent: true,
        notify: false,
        includeAcknowledged: false,
        expireAt: '2026-12-30T12:00:00Z',
      },
    });
  });

  it('does not notify the contacts of a second acknowledgement unless asked', () => {
    let m = updateCommandModal(createCommandModalModel(null, NOW_1), {
      type: 'open',
      kind: 'ack',
      nowMs: NOW_1,
      alreadyAcknowledged: true,
    });
    expect(m).toMatchObject({ tag: 'ack', notify: false, includeAcknowledged: false });
    m = updateCommandModal(m, { type: 'set_notify', value: true });
    m = updateCommandModal(m, { type: 'set_include_acknowledged', value: true });
    expect(validateCommandModalSubmission(m, NOW_1)).toMatchObject({
      ok: true,
      value: { notify: true, includeAcknowledged: true },
    });
  });

  it('validates downtime preset and custom ranges', () => {
    let m = createCommandModalModel('downtime', NOW_1);
    const presetRes = validateCommandModalSubmission(m, NOW_1);
    expect(presetRes.ok).toBe(true);
    if (presetRes.ok && presetRes.value.kind === 'downtime') {
      expect(presetRes.value.window.endMs - presetRes.value.window.startMs).toBe(2 * 3600 * 1000);
    }

    m = updateCommandModal(m, { type: 'set_duration_preset', value: 'custom' });
    m = updateCommandModal(m, { type: 'set_custom_start', value: '2026-12-30T18:00:00Z' });
    m = updateCommandModal(m, { type: 'set_custom_end', value: '2026-12-30T16:00:00Z' });
    expect(validateCommandModalSubmission(m, NOW_1)).toEqual({
      ok: false,
      error: phrase('End time must be after start time.'),
    });

    m = updateCommandModal(m, { type: 'set_custom_end', value: '2026-12-30T20:00:00Z' });
    expect(validateCommandModalSubmission(m, NOW_1).ok).toBe(true);
  });

  it('handles comment, custom_notification, and passive modes with validation', () => {
    let commentModel = createCommandModalModel('comment', NOW_1);
    expect(validateCommandModalSubmission(commentModel, NOW_1).ok).toBe(false);
    commentModel = updateCommandModal(commentModel, { type: 'set_comment', value: 'Patching' });
    commentModel = updateCommandModal(commentModel, { type: 'set_persistent', value: true });
    expect(validateCommandModalSubmission(commentModel, NOW_1)).toEqual({
      ok: true,
      value: { kind: 'comment', content: 'Patching', persistent: true },
    });

    let notifModel = createCommandModalModel('custom_notification', NOW_1);
    expect(validateCommandModalSubmission(notifModel, NOW_1).ok).toBe(false);
    notifModel = updateCommandModal(notifModel, { type: 'set_comment', value: 'Wake oncall' });
    notifModel = updateCommandModal(notifModel, { type: 'set_broadcast', value: true });
    notifModel = updateCommandModal(notifModel, { type: 'set_forced', value: true });
    expect(validateCommandModalSubmission(notifModel, NOW_1)).toEqual({
      ok: true,
      value: {
        kind: 'custom_notification',
        comment: 'Wake oncall',
        broadcast: true,
        forced: true,
      },
    });

    let passiveModel = createCommandModalModel('passive', NOW_1);
    passiveModel = updateCommandModal(passiveModel, { type: 'set_exit_code', value: 2 });
    passiveModel = updateCommandModal(passiveModel, { type: 'set_output', value: 'CRIT - failed' });
    passiveModel = updateCommandModal(passiveModel, { type: 'set_perf_raw', value: 'ms=42' });
    expect(validateCommandModalSubmission(passiveModel, NOW_1)).toEqual({
      ok: true,
      value: {
        kind: 'passive',
        exitCode: 2,
        output: 'CRIT - failed',
        perfRaw: 'ms=42',
      },
    });
  });

  it('ignores out-of-mode field messages safely', () => {
    const closed = createCommandModalModel(null, NOW_1);
    expect(updateCommandModal(closed, { type: 'set_comment', value: 'ignored' })).toBe(closed);
    expect(validateCommandModalSubmission(closed, NOW_1).ok).toBe(false);

    const passive = createCommandModalModel('passive', NOW_1);
    expect(updateCommandModal(passive, { type: 'set_sticky', value: false })).toBe(passive);
  });
});
