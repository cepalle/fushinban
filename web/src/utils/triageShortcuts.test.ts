// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import {
  SNOOZE_PRESETS,
  buildSnoozeAckPayload,
  clampActiveIndex,
  classifyProblemUrgency,
  classifyStateAgeHeat,
  dedupeObjectTargets,
  resolveTriageKey,
  type TriageKeyInput,
} from './triageShortcuts';

function keyInput(overrides: Partial<TriageKeyInput> = {}): TriageKeyInput {
  return {
    key: 'j',
    ctrlKey: false,
    metaKey: false,
    altKey: false,
    shiftKey: false,
    typingTarget: false,
    interactiveTarget: false,
    modalOpen: false,
    itemCount: 4,
    activeIndex: 1,
    canOperate: true,
    ...overrides,
  };
}

describe('resolveTriageKey', () => {
  it('moves active selection down/up with j/k and clamps at bounds', () => {
    expect(resolveTriageKey(keyInput({ key: 'j', activeIndex: -1 }))).toEqual({
      type: 'move',
      nextIndex: 0,
    });
    expect(resolveTriageKey(keyInput({ key: 'j', activeIndex: 1 }))).toEqual({
      type: 'move',
      nextIndex: 2,
    });
    expect(resolveTriageKey(keyInput({ key: 'j', activeIndex: 3 }))).toEqual({
      type: 'move',
      nextIndex: 3,
    });
    expect(resolveTriageKey(keyInput({ key: 'k', activeIndex: -1 }))).toEqual({
      type: 'move',
      nextIndex: 0,
    });
    expect(resolveTriageKey(keyInput({ key: 'k', activeIndex: 2 }))).toEqual({
      type: 'move',
      nextIndex: 1,
    });
    expect(resolveTriageKey(keyInput({ key: 'k', activeIndex: 0 }))).toEqual({
      type: 'move',
      nextIndex: 0,
    });
  });

  it('dispatches Enter/a/d/r when an item is active and ignores when inactive or unauthorized', () => {
    expect(resolveTriageKey(keyInput({ key: 'Enter', activeIndex: 2 }))).toEqual({
      type: 'inspect',
      index: 2,
    });
    expect(resolveTriageKey(keyInput({ key: 'Enter', activeIndex: -1 }))).toBeNull();
    expect(resolveTriageKey(keyInput({ key: 'Enter', interactiveTarget: true }))).toBeNull();

    expect(resolveTriageKey(keyInput({ key: 'a', activeIndex: 1 }))).toEqual({
      type: 'ack',
      index: 1,
    });
    expect(resolveTriageKey(keyInput({ key: 'd', activeIndex: 1 }))).toEqual({
      type: 'downtime',
      index: 1,
    });
    expect(resolveTriageKey(keyInput({ key: 'r', activeIndex: 1 }))).toEqual({
      type: 'recheck',
      index: 1,
    });
    expect(resolveTriageKey(keyInput({ key: ' ', activeIndex: 1 }))).toEqual({
      type: 'toggle_select',
      index: 1,
    });
    expect(resolveTriageKey(keyInput({ key: ' ', activeIndex: 1, interactiveTarget: true }))).toBeNull();

    // Viewers cannot trigger operator actions a/d/r/Space, but can still navigate and inspect.
    expect(resolveTriageKey(keyInput({ key: 'a', canOperate: false }))).toBeNull();
    expect(resolveTriageKey(keyInput({ key: 'd', canOperate: false }))).toBeNull();
    expect(resolveTriageKey(keyInput({ key: 'r', canOperate: false }))).toBeNull();
    expect(resolveTriageKey(keyInput({ key: ' ', canOperate: false }))).toBeNull();
    expect(resolveTriageKey(keyInput({ key: 'Enter', canOperate: false }))).toEqual({
      type: 'inspect',
      index: 1,
    });
  });

  it('ignores shortcuts while typing, when a modal is open, with modifiers, or on empty lists', () => {
    expect(resolveTriageKey(keyInput({ typingTarget: true }))).toBeNull();
    expect(resolveTriageKey(keyInput({ modalOpen: true }))).toBeNull();
    expect(resolveTriageKey(keyInput({ ctrlKey: true }))).toBeNull();
    expect(resolveTriageKey(keyInput({ metaKey: true }))).toBeNull();
    expect(resolveTriageKey(keyInput({ altKey: true }))).toBeNull();
    expect(resolveTriageKey(keyInput({ shiftKey: true }))).toBeNull();
    expect(resolveTriageKey(keyInput({ itemCount: 0 }))).toBeNull();
  });

  it('clamps active index safely', () => {
    expect(clampActiveIndex(-1, 5)).toBe(-1);
    expect(clampActiveIndex(2, 0)).toBe(-1);
    expect(clampActiveIndex(5, 3)).toBe(2);
    expect(clampActiveIndex(1, 3)).toBe(1);
  });
});

describe('classifyStateAgeHeat & classifyProblemUrgency', () => {
  const NOW = Date.parse('2027-01-02T12:00:00Z');

  it('distinguishes fresh (<15m), recent (15m..24h), and chronic (>=24h)', () => {
    expect(classifyStateAgeHeat('2027-01-02T11:55:00Z', NOW)).toBe('fresh');
    expect(classifyStateAgeHeat('2027-01-02T11:45:00Z', NOW)).toBe('recent');
    expect(classifyStateAgeHeat('2027-01-02T06:00:00Z', NOW)).toBe('recent');
    expect(classifyStateAgeHeat('2027-01-01T12:00:00Z', NOW)).toBe('chronic');
    expect(classifyStateAgeHeat('2026-12-20T00:00:00Z', NOW)).toBe('chronic');
    expect(classifyStateAgeHeat(undefined, NOW)).toBeNull();
    expect(classifyStateAgeHeat('0001-01-01T00:00:00Z', NOW)).toBeNull();
  });

  it('classifies problem card urgency with handled taking priority', () => {
    expect(
      classifyProblemUrgency({ state: 'CRITICAL', acknowledged: false, in_downtime: false }),
    ).toBe('critical');
    expect(
      classifyProblemUrgency({ state: 'DOWN', acknowledged: false, in_downtime: false }),
    ).toBe('critical');
    expect(
      classifyProblemUrgency({ state: 'WARNING', acknowledged: false, in_downtime: false }),
    ).toBe('warning');
    expect(
      classifyProblemUrgency({ state: 'UNKNOWN', acknowledged: false, in_downtime: false }),
    ).toBe('unknown');
    expect(
      classifyProblemUrgency({ state: 'CRITICAL', acknowledged: true, in_downtime: false }),
    ).toBe('handled');
    expect(
      classifyProblemUrgency({ state: 'DOWN', acknowledged: false, in_downtime: true }),
    ).toBe('handled');
  });
});

describe('dedupeObjectTargets & buildSnoozeAckPayload', () => {
  it('deduplicates targets preserving first occurrence', () => {
    const res = dedupeObjectTargets([
      { id: '1', object_type: 'host', host_name: 'web-01' },
      { id: '2', object_type: 'host', host_name: 'web-01' },
      { id: '3', object_type: 'service', host_name: 'web-01', service_desc: 'HTTP' },
      { id: '4', object_type: 'service', host_name: 'web-01', service_desc: 'HTTP' },
    ]);
    expect(res.map((item) => item.id)).toEqual(['1', '3']);
  });

  it('builds typed RFC3339 expire_time payloads for 30m / 2h / 8h quick-snooze presets', () => {
    const nowMs = Date.parse('2027-01-02T10:00:00.000Z');
    const [p30m, p2h, p8h] = SNOOZE_PRESETS;
    expect(SNOOZE_PRESETS.map((p) => p.label)).toEqual(['30m', '2h', '8h']);
    if (!p30m || !p2h || !p8h) {
      throw new Error('Expected 30m, 2h, and 8h snooze presets');
    }
    expect(
      buildSnoozeAckPayload(
        { objectType: 'service', hostName: 'web-01', serviceDesc: 'HTTP' },
        p30m,
        nowMs,
      ),
    ).toEqual({
      object_type: 'service',
      host_name: 'web-01',
      service_desc: 'HTTP',
      comment: 'Snoozed for 30m via quick-snooze',
      sticky: true,
      persistent: false,
      notify: false,
      expire_time: '2027-01-02T10:30:00.000Z',
    });
    expect(
      buildSnoozeAckPayload({ objectType: 'host', hostName: 'db-01' }, p2h, nowMs).expire_time,
    ).toBe('2027-01-02T12:00:00.000Z');
    expect(
      buildSnoozeAckPayload({ objectType: 'host', hostName: 'db-01' }, p8h, nowMs).expire_time,
    ).toBe('2027-01-02T18:00:00.000Z');
  });
});
