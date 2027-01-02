// SPDX-License-Identifier: AGPL-3.0-or-later

import type {
  GroupDowntimeResponse,
  GroupDowntimeTargetType,
  RecurringDowntime,
  RecurringDowntimePreviewRequest,
  RecurringDowntimeRequest,
  RecurringDowntimeTargetType,
  RecurringScheduleKind,
} from '../api/types';
import type { ToastNotice } from '../components/ToastBanner';
import { type Message, type Phrase, msg, phrase } from '../i18n/i18n';
import { assertNever } from './assertNever';
import type { CommandValidationResult } from './commandBuilder';
import { objectLabel } from './objectLink';

export const MIN_RECURRING_DURATION_MINUTES = 1;
export const MAX_RECURRING_DURATION_MINUTES = 43_200;
export const DEFAULT_PREVIEW_OCCURRENCE_COUNT = 5;

export const COMMON_IANA_TIMEZONES: readonly string[] = [
  'UTC',
  'Europe/Paris',
  'Europe/London',
  'Europe/Berlin',
  'Europe/Zurich',
  'Europe/Madrid',
  'Europe/Rome',
  'Europe/Amsterdam',
  'America/New_York',
  'America/Chicago',
  'America/Denver',
  'America/Los_Angeles',
  'America/Toronto',
  'America/Sao_Paulo',
  'Asia/Tokyo',
  'Asia/Singapore',
  'Asia/Shanghai',
  'Asia/Seoul',
  'Asia/Kolkata',
  'Asia/Dubai',
  'Australia/Sydney',
  'Pacific/Auckland',
];

export interface WeekdaySpec {
  readonly value: number;
  readonly shortLabel: Message;
  readonly fullLabel: Message;
}

/** Go time.Weekday numbering: 0=Sun .. 6=Sat. */
export const WEEKDAY_SPECS: readonly WeekdaySpec[] = [
  { value: 0, shortLabel: msg('Sun'), fullLabel: msg('Sunday') },
  { value: 1, shortLabel: msg('Mon'), fullLabel: msg('Monday') },
  { value: 2, shortLabel: msg('Tue'), fullLabel: msg('Tuesday') },
  { value: 3, shortLabel: msg('Wed'), fullLabel: msg('Wednesday') },
  { value: 4, shortLabel: msg('Thu'), fullLabel: msg('Thursday') },
  { value: 5, shortLabel: msg('Fri'), fullLabel: msg('Friday') },
  { value: 6, shortLabel: msg('Sat'), fullLabel: msg('Saturday') },
];

export type RecurringDurationPreset = '30' | '60' | '120' | '240' | 'custom';

export interface RecurringDurationOption {
  readonly id: RecurringDurationPreset;
  readonly label: string | Phrase;
}

export const RECURRING_DURATION_PRESETS: readonly RecurringDurationOption[] = [
  { id: '30', label: '30m' },
  { id: '60', label: '1h' },
  { id: '120', label: '2h' },
  { id: '240', label: '4h' },
  { id: 'custom', label: phrase('Custom') },
];

export interface RecurringScheduleDraft {
  readonly name: string;
  readonly targetType: RecurringDowntimeTargetType;
  readonly hostName: string;
  readonly serviceDesc: string;
  readonly targetName: string;
  readonly includeServices: boolean;
  readonly scheduleKind: RecurringScheduleKind;
  readonly weekdays: readonly number[];
  readonly dayOfMonth: string;
  readonly startTime: string;
  readonly durationPreset: RecurringDurationPreset;
  readonly customDurationMinutes: string;
  readonly timezone: string;
  readonly fixed: boolean;
  readonly comment: string;
  readonly enabled: boolean;
}

export interface FormattedRecurringTarget {
  readonly targetType: RecurringDowntimeTargetType;
  readonly targetLabel: string;
  readonly includeServices: boolean;
}

export interface NextOccurrenceInfo {
  readonly iso: string;
  readonly timestampMs: number;
  readonly remainingMs: number;
}

export function isGroupDowntimeTargetType(
  targetType: RecurringDowntimeTargetType,
): targetType is GroupDowntimeTargetType {
  return (
    targetType === 'hostgroup' ||
    targetType === 'servicegroup' ||
    targetType === 'realm'
  );
}

/** Whether a target type supports including services of matching hosts. */
export function supportsIncludeServices(targetType: RecurringDowntimeTargetType): boolean {
  return targetType === 'hostgroup' || targetType === 'realm';
}

/** Whether a group downtime target type supports host parent->child propagation. */
export function supportsPropagate(targetType: RecurringDowntimeTargetType): boolean {
  return targetType === 'hostgroup' || targetType === 'realm';
}

/** Detects the browser's portable IANA timezone name, falling back to `'UTC'`. */
export function detectBrowserTimezone(): string {
  try {
    const tz = Intl.DateTimeFormat().resolvedOptions().timeZone.trim();
    if (tz.length > 0 && tz.toLowerCase() !== 'local') {
      return tz;
    }
  } catch {
    // ignore Intl errors in constrained environments
  }
  return 'UTC';
}

/** Builds deduplicated IANA timezone suggestions prioritizing UTC, browser local, and current value. */
export function buildTimezoneOptions(
  browserTimezone?: string,
  currentTimezone?: string,
): readonly string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  const push = (raw?: string) => {
    const tz = raw?.trim() ?? '';
    if (!tz || tz.toLowerCase() === 'local' || seen.has(tz)) return;
    seen.add(tz);
    out.push(tz);
  };
  push('UTC');
  push(browserTimezone);
  push(currentTimezone);
  for (const tz of COMMON_IANA_TIMEZONES) {
    push(tz);
  }
  return out;
}

/** Pads `(hour, minute)` into `HH:MM` wall-clock notation. */
export function formatClockTime(hour: number, minute: number): string {
  const h = Number.isFinite(hour) ? Math.max(0, Math.min(23, Math.trunc(hour))) : 0;
  const m = Number.isFinite(minute) ? Math.max(0, Math.min(59, Math.trunc(minute))) : 0;
  return `${String(h).padStart(2, '0')}:${String(m).padStart(2, '0')}`;
}

/** Strictly parses `HH:MM` wall-clock input into `{ hour, minute }`, or `null` if invalid. */
export function parseClockTime(
  value: string,
): { readonly hour: number; readonly minute: number } | null {
  const trimmed = value.trim();
  const match = /^(\d{1,2}):(\d{2})$/.exec(trimmed);
  if (!match) return null;
  const hour = Number(match[1]);
  const minute = Number(match[2]);
  if (!Number.isInteger(hour) || !Number.isInteger(minute)) return null;
  if (hour < 0 || hour > 23 || minute < 0 || minute > 59) return null;
  return { hour, minute };
}

/** Formats a duration in minutes into a compact human string (`30m`, `1h`, `1h 30m`, `2d 4h`). */
export function formatDurationMinutes(minutes: number): string {
  if (!Number.isFinite(minutes) || minutes <= 0) return '0m';
  const total = Math.round(minutes);
  const days = Math.floor(total / 1440);
  const remAfterDays = total % 1440;
  const hours = Math.floor(remAfterDays / 60);
  const mins = remAfterDays % 60;
  const parts: string[] = [];
  if (days > 0) parts.push(`${days}d`);
  if (hours > 0) parts.push(`${hours}h`);
  if (mins > 0) parts.push(`${mins}m`);
  return parts.join(' ') || '0m';
}

/** Deduplicates and sorts weekday integers within `[0..6]`. */
export function normalizeWeekdays(weekdays: readonly number[] | undefined): number[] {
  if (!weekdays || weekdays.length === 0) return [];
  const seen = new Set<number>();
  for (const wd of weekdays) {
    if (Number.isInteger(wd) && wd >= 0 && wd <= 6) {
      seen.add(wd);
    }
  }
  return Array.from(seen).sort((a, b) => a - b);
}

/** Toggles a weekday `[0..6]` in a sorted, deduplicated weekday list. */
export function toggleWeekday(weekdays: readonly number[], day: number): number[] {
  if (!Number.isInteger(day) || day < 0 || day > 6) {
    return normalizeWeekdays(weekdays);
  }
  const normalized = normalizeWeekdays(weekdays);
  if (normalized.includes(day)) {
    return normalized.filter((d) => d !== day);
  }
  return [...normalized, day].sort((a, b) => a - b);
}

/**
 * Formats a concise human-readable cadence summary phrase, e.g.:
 * - `Daily · 02:00 UTC · 2h`
 * - `Every Tue, Thu · 02:00 UTC · 2h`
 * - `Monthly day 1 · 03:00 Europe/Paris · 1h 30m`
 */
export function formatCadenceSummary(
  schedule: Pick<
    RecurringDowntime,
    | 'schedule_kind'
    | 'weekdays'
    | 'day_of_month'
    | 'start_hour'
    | 'start_minute'
    | 'duration_minutes'
    | 'timezone'
  >,
): Phrase {
  const time = formatClockTime(schedule.start_hour, schedule.start_minute);
  const tz = schedule.timezone.trim() || 'UTC';
  const duration = formatDurationMinutes(schedule.duration_minutes);

  switch (schedule.schedule_kind) {
    case 'daily':
      return phrase('Daily · {time} {tz} · {duration}', { time, tz, duration });
    case 'weekly': {
      const days = normalizeWeekdays(schedule.weekdays).map((wd) => {
        const spec = WEEKDAY_SPECS[wd];
        return phrase(spec ? spec.shortLabel : msg('Sun'));
      });
      if (days.length === 0) {
        return phrase('Weekly · {time} {tz} · {duration}', { time, tz, duration });
      }
      return phrase('Every {days} · {time} {tz} · {duration}', { days, time, tz, duration });
    }
    case 'monthly':
      return phrase('Monthly day {day} · {time} {tz} · {duration}', {
        day: schedule.day_of_month ?? 1,
        time,
        tz,
        duration,
      });
    default:
      return assertNever(schedule.schedule_kind, 'RecurringScheduleKind');
  }
}

/** Extracts display target metadata for a recurring maintenance schedule. */
export function formatRecurringTarget(
  schedule: Pick<
    RecurringDowntime,
    'target_type' | 'host_name' | 'service_desc' | 'target_name' | 'include_services'
  >,
): FormattedRecurringTarget {
  switch (schedule.target_type) {
    case 'host':
      return {
        targetType: 'host',
        targetLabel: schedule.host_name ?? '',
        includeServices: Boolean(schedule.include_services),
      };
    case 'service':
      return {
        targetType: 'service',
        targetLabel: objectLabel(schedule.host_name ?? '', schedule.service_desc),
        includeServices: false,
      };
    case 'hostgroup':
      return {
        targetType: 'hostgroup',
        targetLabel: schedule.target_name ?? '',
        includeServices: Boolean(schedule.include_services),
      };
    case 'servicegroup':
      return {
        targetType: 'servicegroup',
        targetLabel: schedule.target_name ?? '',
        includeServices: false,
      };
    case 'realm':
      return {
        targetType: 'realm',
        targetLabel: schedule.target_name ?? '',
        includeServices: Boolean(schedule.include_services),
      };
    default:
      return assertNever(schedule.target_type, 'RecurringDowntimeTargetType');
  }
}

/** Picks the next upcoming occurrence of an enabled schedule relative to explicit `nowMs`. */
export function getNextOccurrence(
  schedule: Pick<RecurringDowntime, 'enabled' | 'next_occurrences'>,
  nowMs: number,
): NextOccurrenceInfo | null {
  if (!schedule.enabled) return null;
  const occurrences = schedule.next_occurrences;
  if (!occurrences || occurrences.length === 0) return null;

  let firstValid: NextOccurrenceInfo | null = null;
  for (const iso of occurrences) {
    const ts = Date.parse(iso);
    if (!Number.isFinite(ts) || ts <= 0) continue;
    const info: NextOccurrenceInfo = {
      iso,
      timestampMs: ts,
      remainingMs: Math.max(0, ts - nowMs),
    };
    if (firstValid === null) firstValid = info;
    if (ts >= nowMs - 60_000) {
      return info;
    }
  }
  return firstValid;
}

/** Filters and deterministically sorts recurring maintenance schedules for display. */
export function filterRecurringSchedules(
  items: readonly RecurringDowntime[],
  search: string,
  enabledOnly: boolean,
  nowMs: number,
): readonly RecurringDowntime[] {
  const needle = search.trim().toLowerCase();
  const filtered = items.filter((item) => {
    if (enabledOnly && !item.enabled) return false;
    if (needle.length === 0) return true;
    const haystack = [
      item.name,
      item.target_type,
      item.host_name ?? '',
      item.service_desc ?? '',
      item.target_name ?? '',
      item.comment,
      item.author,
      item.timezone,
    ]
      .join(' ')
      .toLowerCase();
    return haystack.includes(needle);
  });

  return [...filtered].sort((a, b) => {
    if (a.enabled !== b.enabled) return a.enabled ? -1 : 1;
    const nextA = getNextOccurrence(a, nowMs)?.timestampMs ?? Number.POSITIVE_INFINITY;
    const nextB = getNextOccurrence(b, nowMs)?.timestampMs ?? Number.POSITIVE_INFINITY;
    if (nextA !== nextB) return nextA - nextB;
    return a.name.localeCompare(b.name) || a.id.localeCompare(b.id);
  });
}

/** Builds the initial form draft for creating or editing a recurring schedule. */
export function createInitialRecurringDraft(
  editing: RecurringDowntime | null,
  defaultTimezone: string,
): RecurringScheduleDraft {
  const safeDefaultTz =
    defaultTimezone.trim() && defaultTimezone.trim().toLowerCase() !== 'local'
      ? defaultTimezone.trim()
      : 'UTC';

  if (editing === null) {
    return {
      name: '',
      targetType: 'hostgroup',
      hostName: '',
      serviceDesc: '',
      targetName: '',
      includeServices: false,
      scheduleKind: 'weekly',
      weekdays: [0],
      dayOfMonth: '1',
      startTime: '02:00',
      durationPreset: '120',
      customDurationMinutes: '120',
      timezone: safeDefaultTz,
      fixed: true,
      comment: '',
      enabled: true,
    };
  }

  const dur = editing.duration_minutes;
  const durationPreset: RecurringDurationPreset =
    dur === 30 || dur === 60 || dur === 120 || dur === 240 ? String(dur) as RecurringDurationPreset : 'custom';

  return {
    name: editing.name,
    targetType: editing.target_type,
    hostName: editing.host_name ?? '',
    serviceDesc: editing.service_desc ?? '',
    targetName: editing.target_name ?? '',
    includeServices: Boolean(editing.include_services),
    scheduleKind: editing.schedule_kind,
    weekdays: editing.schedule_kind === 'weekly' ? normalizeWeekdays(editing.weekdays) : [0],
    dayOfMonth: String(editing.day_of_month && editing.day_of_month > 0 ? editing.day_of_month : 1),
    startTime: formatClockTime(editing.start_hour, editing.start_minute),
    durationPreset,
    customDurationMinutes: String(dur),
    timezone: editing.timezone.trim() || safeDefaultTz,
    fixed: editing.fixed,
    comment: editing.comment,
    enabled: editing.enabled,
  };
}

/** Resolves selected duration preset or custom minutes input into a validated integer in [1..43200]. */
export function resolveDurationMinutes(
  preset: RecurringDurationPreset,
  customDurationMinutes: string,
): number | null {
  switch (preset) {
    case '30':
      return 30;
    case '60':
      return 60;
    case '120':
      return 120;
    case '240':
      return 240;
    case 'custom': {
      const trimmed = customDurationMinutes.trim();
      if (!/^\d+$/.test(trimmed)) return null;
      const mins = Number(trimmed);
      if (
        !Number.isInteger(mins) ||
        mins < MIN_RECURRING_DURATION_MINUTES ||
        mins > MAX_RECURRING_DURATION_MINUTES
      ) {
        return null;
      }
      return mins;
    }
    default:
      return assertNever(preset, 'RecurringDurationPreset');
  }
}

/** Validates timing & recurrence parameters and builds a `/recurring-downtimes/preview` request. */
export function buildPreviewRequest(
  draft: RecurringScheduleDraft,
  count = DEFAULT_PREVIEW_OCCURRENCE_COUNT,
): CommandValidationResult<RecurringDowntimePreviewRequest> {
  const clock = parseClockTime(draft.startTime);
  if (!clock) {
    return { ok: false, error: phrase('Start time must be in HH:MM format (00:00–23:59).') };
  }

  const durationMinutes = resolveDurationMinutes(
    draft.durationPreset,
    draft.customDurationMinutes,
  );
  if (durationMinutes === null) {
    return {
      ok: false,
      error: phrase('Duration must be between {min} and {max} minutes.', {
        min: MIN_RECURRING_DURATION_MINUTES,
        max: MAX_RECURRING_DURATION_MINUTES,
      }),
    };
  }

  const tz = draft.timezone.trim();
  if (!tz || tz.toLowerCase() === 'local') {
    return { ok: false, error: phrase('A valid IANA timezone (e.g. UTC or Europe/Paris) is required.') };
  }

  switch (draft.scheduleKind) {
    case 'daily':
      return {
        ok: true,
        value: {
          schedule_kind: 'daily',
          start_hour: clock.hour,
          start_minute: clock.minute,
          duration_minutes: durationMinutes,
          timezone: tz,
          count,
        },
      };
    case 'weekly': {
      const weekdays = normalizeWeekdays(draft.weekdays);
      if (weekdays.length === 0) {
        return { ok: false, error: phrase('Select at least one weekday.') };
      }
      return {
        ok: true,
        value: {
          schedule_kind: 'weekly',
          weekdays,
          start_hour: clock.hour,
          start_minute: clock.minute,
          duration_minutes: durationMinutes,
          timezone: tz,
          count,
        },
      };
    }
    case 'monthly': {
      const rawDay = draft.dayOfMonth.trim();
      const day = /^\d+$/.test(rawDay) ? Number(rawDay) : NaN;
      if (!Number.isInteger(day) || day < 1 || day > 31) {
        return { ok: false, error: phrase('Day of month must be between 1 and 31.') };
      }
      return {
        ok: true,
        value: {
          schedule_kind: 'monthly',
          day_of_month: day,
          start_hour: clock.hour,
          start_minute: clock.minute,
          duration_minutes: durationMinutes,
          timezone: tz,
          count,
        },
      };
    }
    default:
      return assertNever(draft.scheduleKind, 'RecurringScheduleKind');
  }
}

/** Validates all recurring schedule fields and builds a create/update API request payload. */
export function buildRecurringDowntimeRequest(
  draft: RecurringScheduleDraft,
): CommandValidationResult<RecurringDowntimeRequest> {
  const name = draft.name.trim();
  if (!name) {
    return { ok: false, error: phrase('Schedule name is required.') };
  }
  if (name.length > 200) {
    return { ok: false, error: phrase('Schedule name must not exceed 200 characters.') };
  }

  let hostName: string | undefined;
  let serviceDesc: string | undefined;
  let targetName: string | undefined;
  let includeServices = false;

  switch (draft.targetType) {
    case 'host': {
      const h = draft.hostName.trim();
      if (!h) return { ok: false, error: phrase('Host name is required.') };
      hostName = h;
      includeServices = draft.includeServices;
      break;
    }
    case 'service': {
      const h = draft.hostName.trim();
      const s = draft.serviceDesc.trim();
      if (!h) return { ok: false, error: phrase('Host name is required.') };
      if (!s) return { ok: false, error: phrase('Service description is required.') };
      hostName = h;
      serviceDesc = s;
      break;
    }
    case 'hostgroup': {
      const g = draft.targetName.trim();
      if (!g) return { ok: false, error: phrase('Hostgroup name is required.') };
      targetName = g;
      includeServices = draft.includeServices;
      break;
    }
    case 'servicegroup': {
      const g = draft.targetName.trim();
      if (!g) return { ok: false, error: phrase('Servicegroup name is required.') };
      targetName = g;
      break;
    }
    case 'realm': {
      const r = draft.targetName.trim();
      if (!r) return { ok: false, error: phrase('Realm name is required.') };
      targetName = r;
      includeServices = draft.includeServices;
      break;
    }
    default:
      return assertNever(draft.targetType, 'RecurringDowntimeTargetType');
  }

  const timingRes = buildPreviewRequest(draft);
  if (!timingRes.ok) {
    return timingRes;
  }
  const timing = timingRes.value;

  const payload: RecurringDowntimeRequest = {
    name,
    target_type: draft.targetType,
    ...(hostName !== undefined ? { host_name: hostName } : {}),
    ...(serviceDesc !== undefined ? { service_desc: serviceDesc } : {}),
    ...(targetName !== undefined ? { target_name: targetName } : {}),
    ...(includeServices ? { include_services: true } : {}),
    schedule_kind: timing.schedule_kind,
    ...(timing.weekdays !== undefined ? { weekdays: timing.weekdays } : {}),
    ...(timing.day_of_month !== undefined ? { day_of_month: timing.day_of_month } : {}),
    start_hour: timing.start_hour,
    start_minute: timing.start_minute,
    duration_minutes: timing.duration_minutes,
    timezone: timing.timezone,
    fixed: draft.fixed,
    comment: draft.comment.trim(),
    enabled: draft.enabled,
  };

  return { ok: true, value: payload };
}

/** Builds a complete `PUT /api/v1/recurring-downtimes/{id}` payload toggling only `enabled`. */
export function buildToggleEnabledRequest(
  item: RecurringDowntime,
  nextEnabled: boolean,
): RecurringDowntimeRequest {
  return {
    name: item.name,
    target_type: item.target_type,
    ...(item.host_name ? { host_name: item.host_name } : {}),
    ...(item.service_desc ? { service_desc: item.service_desc } : {}),
    ...(item.target_name ? { target_name: item.target_name } : {}),
    ...(item.include_services ? { include_services: true } : {}),
    schedule_kind: item.schedule_kind,
    ...(item.schedule_kind === 'weekly' && item.weekdays
      ? { weekdays: normalizeWeekdays(item.weekdays) }
      : {}),
    ...(item.schedule_kind === 'monthly' && item.day_of_month
      ? { day_of_month: item.day_of_month }
      : {}),
    start_hour: item.start_hour,
    start_minute: item.start_minute,
    duration_minutes: item.duration_minutes,
    timezone: item.timezone,
    fixed: item.fixed,
    comment: item.comment,
    enabled: nextEnabled,
  };
}

/**
 * Formats the exact group-scoped downtime outcome toast:
 * `"Scheduled {scheduled} downtime(s) for {target}"`, surfacing `denied`/`failed` counts if non-zero.
 */
export function formatGroupDowntimeToast(res: GroupDowntimeResponse): ToastNotice {
  const target = `${res.target_type}:${res.target_name}`;
  const kind: ToastNotice['kind'] =
    res.failed === 0 && res.denied === 0
      ? 'success'
      : res.scheduled > 0
        ? 'warning'
        : 'error';

  if (res.failed > 0 && res.denied > 0) {
    return {
      kind,
      message: phrase(
        'Scheduled {scheduled} downtime(s) for {target} ({failed} failed, {denied} denied).',
        { scheduled: res.scheduled, target, failed: res.failed, denied: res.denied },
      ),
    };
  }
  if (res.failed > 0) {
    return {
      kind,
      message: phrase('Scheduled {scheduled} downtime(s) for {target} ({failed} failed).', {
        scheduled: res.scheduled,
        target,
        failed: res.failed,
      }),
    };
  }
  if (res.denied > 0) {
    return {
      kind,
      message: phrase('Scheduled {scheduled} downtime(s) for {target} ({denied} denied).', {
        scheduled: res.scheduled,
        target,
        denied: res.denied,
      }),
    };
  }
  return {
    kind: 'success',
    message: phrase('Scheduled {scheduled} downtime(s) for {target}.', {
      scheduled: res.scheduled,
      target,
    }),
  };
}
