// SPDX-License-Identifier: AGPL-3.0-or-later

import type { ObjectType } from '../api/types';
import { assertNever } from './assertNever';
import { sanitizeCommandField } from './bulkActions';
import { type Phrase, phrase } from '../i18n/i18n';

export type CommandValidationResult<T> =
  | { readonly ok: true; readonly value: T }
  | { readonly ok: false; readonly error: Phrase };

export interface DowntimeWindow {
  readonly startTime: string;
  readonly endTime: string;
  readonly startMs: number;
  readonly endMs: number;
}

export type DowntimeWindowInput =
  | {
      readonly mode: 'custom';
      readonly customStart: string;
      readonly customEnd: string;
    }
  | {
      readonly mode: 'preset';
      readonly durationHours: number;
    };

export interface AckExpireCommandParams {
  readonly objectType: ObjectType;
  readonly hostName: string;
  readonly serviceDesc?: string;
  readonly sticky: boolean;
  readonly notify: boolean;
  readonly persistent: boolean;
  readonly expireAt: string;
  readonly author: string;
  readonly comment: string;
}

export interface CustomNotificationCommandParams {
  readonly objectType: ObjectType;
  readonly hostName: string;
  readonly serviceDesc?: string;
  readonly broadcast: boolean;
  readonly forced: boolean;
  readonly author: string;
  readonly comment: string;
}

export type RawToggleFeature = 'passive_checks' | 'event_handler' | 'flap_detection';

export interface RawToggleCommandParams {
  readonly feature: RawToggleFeature;
  readonly enabled: boolean;
  readonly objectType: ObjectType;
  readonly hostName: string;
  readonly serviceDesc?: string;
}

export type DowntimeDisplayStatus = 'CANCELLED' | 'ACTIVE' | 'SCHEDULED' | 'ENDED';

/**
 * Formats an epoch millisecond timestamp as a `datetime-local` input string (`YYYY-MM-DDTHH:mm`)
 * in the local timezone. Pure: requires an explicit timestamp (no ambient `Date.now()`).
 */
export function toLocalDateTimeInput(ms: number): string {
  if (!Number.isFinite(ms)) return '';
  const date = new Date(ms);
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(
    date.getHours(),
  )}:${pad(date.getMinutes())}`;
}

/**
 * Validates and resolves either a custom start/end datetime pair or a relative preset duration
 * (in hours) anchored at an explicit `nowMs` epoch millisecond timestamp.
 */
export function validateDowntimeWindow(
  input: DowntimeWindowInput,
  nowMs: number,
): CommandValidationResult<DowntimeWindow> {
  if (input.mode === 'custom') {
    const startMs = Date.parse(input.customStart);
    const endMs = Date.parse(input.customEnd);
    if (!Number.isFinite(startMs) || !Number.isFinite(endMs) || endMs <= startMs) {
      return { ok: false, error: phrase('End time must be after start time.') };
    }
    return {
      ok: true,
      value: {
        startTime: new Date(startMs).toISOString(),
        endTime: new Date(endMs).toISOString(),
        startMs,
        endMs,
      },
    };
  }

  if (
    !Number.isFinite(nowMs) ||
    !Number.isFinite(input.durationHours) ||
    input.durationHours <= 0
  ) {
    return { ok: false, error: phrase('Duration must be a positive number of hours.') };
  }
  const startMs = nowMs;
  const endMs = nowMs + input.durationHours * 3600 * 1000;
  return {
    ok: true,
    value: {
      startTime: new Date(startMs).toISOString(),
      endTime: new Date(endMs).toISOString(),
      startMs,
      endMs,
    },
  };
}

/**
 * Resolves a preset string (`'0.5'`, `'2'`, `'6'`, `'8'`, `'24'`, or `'custom'`) into a validated
 * ISO-8601 downtime window anchored at `nowMs`.
 */
export function resolveDowntimePreset(
  preset: string,
  customStart: string,
  customEnd: string,
  nowMs: number,
): CommandValidationResult<DowntimeWindow> {
  if (preset === 'custom') {
    return validateDowntimeWindow({ mode: 'custom', customStart, customEnd }, nowMs);
  }
  return validateDowntimeWindow({ mode: 'preset', durationHours: Number(preset) }, nowMs);
}

/**
 * Validates that a datetime string parses cleanly and lies strictly after `nowMs`.
 */
export function validateFutureTimestamp(
  rawDateTime: string,
  nowMs: number,
): CommandValidationResult<number> {
  const expireMs = Date.parse(rawDateTime);
  if (!Number.isFinite(expireMs) || !Number.isFinite(nowMs) || expireMs <= nowMs) {
    return { ok: false, error: phrase('Expiration time must be in the future.') };
  }
  return { ok: true, value: expireMs };
}

/**
 * Builds a sanitized Nagios/Shinken `ACKNOWLEDGE_HOST_PROBLEM_EXPIRE` or
 * `ACKNOWLEDGE_SVC_PROBLEM_EXPIRE` external command line.
 */
export function buildAcknowledgeExpireCommand(
  params: AckExpireCommandParams,
  nowMs: number,
): CommandValidationResult<string> {
  const expireRes = validateFutureTimestamp(params.expireAt, nowMs);
  if (!expireRes.ok) return expireRes;

  const safeHost = sanitizeCommandField(params.hostName);
  if (!safeHost) {
    return { ok: false, error: phrase('Host name is required.') };
  }
  const safeSvc = sanitizeCommandField(params.serviceDesc ?? '');
  const safeAuthor = sanitizeCommandField(params.author) || 'console';
  const safeComment = sanitizeCommandField(params.comment) || 'Acknowledged via NOC console';
  const nowUnix = Math.floor(nowMs / 1000);
  const expUnix = Math.floor(expireRes.value / 1000);
  const stickyCode = params.sticky ? 2 : 1;
  const notifyCode = params.notify ? 1 : 0;
  const persistCode = params.persistent ? 1 : 0;

  const line =
    params.objectType === 'service' && safeSvc
      ? `[${nowUnix}] ACKNOWLEDGE_SVC_PROBLEM_EXPIRE;${safeHost};${safeSvc};${stickyCode};${notifyCode};${persistCode};${expUnix};${safeAuthor};${safeComment}`
      : `[${nowUnix}] ACKNOWLEDGE_HOST_PROBLEM_EXPIRE;${safeHost};${stickyCode};${notifyCode};${persistCode};${expUnix};${safeAuthor};${safeComment}`;
  return { ok: true, value: line };
}

/**
 * Builds a sanitized Nagios/Shinken `SEND_CUSTOM_HOST_NOTIFICATION` or
 * `SEND_CUSTOM_SVC_NOTIFICATION` external command line.
 */
export function buildCustomNotificationCommand(
  params: CustomNotificationCommandParams,
  nowMs: number,
): CommandValidationResult<string> {
  if (!Number.isFinite(nowMs)) {
    return { ok: false, error: phrase('Invalid command timestamp.') };
  }
  const safeComment = sanitizeCommandField(params.comment);
  if (!safeComment) {
    return { ok: false, error: phrase('Comment is required for custom notifications.') };
  }
  const safeHost = sanitizeCommandField(params.hostName);
  if (!safeHost) {
    return { ok: false, error: phrase('Host name is required.') };
  }
  const safeSvc = sanitizeCommandField(params.serviceDesc ?? '');
  const safeAuthor = sanitizeCommandField(params.author) || 'console';
  const opts = (params.broadcast ? 1 : 0) | (params.forced ? 2 : 0);
  const nowUnix = Math.floor(nowMs / 1000);

  const line =
    params.objectType === 'service' && safeSvc
      ? `[${nowUnix}] SEND_CUSTOM_SVC_NOTIFICATION;${safeHost};${safeSvc};${opts};${safeAuthor};${safeComment}`
      : `[${nowUnix}] SEND_CUSTOM_HOST_NOTIFICATION;${safeHost};${opts};${safeAuthor};${safeComment}`;
  return { ok: true, value: line };
}

/**
 * Builds a sanitized Nagios/Shinken external command line to enable or disable
 * passive checks, event handlers, or flap detection on a host or service.
 */
export function buildRawToggleCommand(
  params: RawToggleCommandParams,
  nowMs: number,
): string {
  const ts = Number.isFinite(nowMs) ? Math.floor(nowMs / 1000) : 0;
  const host = sanitizeCommandField(params.hostName);
  const svc = sanitizeCommandField(params.serviceDesc ?? '');
  const verb = params.enabled ? 'ENABLE' : 'DISABLE';
  const isSvc = params.objectType === 'service' && svc.length > 0;
  switch (params.feature) {
    case 'passive_checks':
      return isSvc
        ? `[${ts}] ${verb}_PASSIVE_SVC_CHECKS;${host};${svc}`
        : `[${ts}] ${verb}_PASSIVE_HOST_CHECKS;${host}`;
    case 'event_handler':
      return isSvc
        ? `[${ts}] ${verb}_SVC_EVENT_HANDLER;${host};${svc}`
        : `[${ts}] ${verb}_HOST_EVENT_HANDLER;${host}`;
    case 'flap_detection':
      return isSvc
        ? `[${ts}] ${verb}_SVC_FLAP_DETECTION;${host};${svc}`
        : `[${ts}] ${verb}_HOST_FLAP_DETECTION;${host}`;
    default:
      return assertNever(params.feature, 'RawToggleFeature');
  }
}

/**
 * Classifies a downtime entry's lifecycle status relative to `nowMs`.
 */
export function classifyDowntimeStatus(
  dt: { readonly cancelled: boolean; readonly active: boolean; readonly end_time: string },
  nowMs: number,
): DowntimeDisplayStatus {
  if (dt.cancelled) return 'CANCELLED';
  if (dt.active) return 'ACTIVE';
  const endMs = Date.parse(dt.end_time);
  return Number.isFinite(endMs) && endMs > nowMs ? 'SCHEDULED' : 'ENDED';
}
