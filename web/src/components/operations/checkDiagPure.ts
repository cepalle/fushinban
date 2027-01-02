// SPDX-License-Identifier: AGPL-3.0-or-later

import type {
  AuthUser,
  CheckInspectRequest,
  CheckTestRequest,
  ObjectType,
} from '../../api/types';
import { type Phrase, phrase } from '../../i18n/i18n';

export const DEFAULT_CHECK_TEST_TIMEOUT_SEC = 10;
export const MIN_CHECK_TEST_TIMEOUT_SEC = 1;
export const MAX_CHECK_TEST_TIMEOUT_SEC = 15;

export type CheckBadgeTone = 'emerald' | 'amber' | 'rose' | 'purple' | 'slate';

export interface CheckStateBadge {
  readonly label: string;
  readonly tone: CheckBadgeTone;
  readonly classes: string;
}

export interface CheckInspectFormState {
  readonly targetType: ObjectType;
  readonly hostName: string;
  readonly serviceDesc: string;
  readonly commandOverride: string;
  readonly allowOverride: boolean;
}

export interface CheckTestFormState extends CheckInspectFormState {
  readonly timeoutSec: string;
}

export function canUseCommandOverride(user: AuthUser): boolean {
  return user.role === 'admin' || user.can_manage_config === true;
}

/**
 * Generates a deep-link URL to the Live Check & Plugin Diagnostics Workbench on OperationsPage.
 * Uses `check_host` / `check_service` query params so it never collides with Notification Simulator's `?host=`.
 */
export function buildCheckDiagnosticsLink(hostName: string, serviceDesc?: string): string {
  const qs = new URLSearchParams();
  const host = hostName.trim();
  if (host) qs.set('check_host', host);
  const service = serviceDesc?.trim() ?? '';
  if (service) qs.set('check_service', service);
  const query = qs.toString();
  return `/operations${query ? `?${query}` : ''}#check-diagnostics`;
}

export function parseCheckDiagnosticsParams(search: string): {
  host: string;
  service: string;
  targetType: ObjectType;
  hasTarget: boolean;
} {
  const qs = new URLSearchParams(search);
  const host = (qs.get('check_host') ?? '').trim();
  const service = (qs.get('check_service') ?? '').trim();
  const targetType: ObjectType = service ? 'service' : 'host';
  return {
    host,
    service,
    targetType,
    hasTarget: host.length > 0,
  };
}

/** Clamps a probe timeout value into the backend-enforced [1, 15] second range. */
export function clampCheckTimeoutSec(
  raw: string | number | undefined,
  fallback = DEFAULT_CHECK_TEST_TIMEOUT_SEC,
): number {
  const clampedFallback = Math.min(
    MAX_CHECK_TEST_TIMEOUT_SEC,
    Math.max(MIN_CHECK_TEST_TIMEOUT_SEC, Math.round(fallback)),
  );
  if (raw === undefined) return clampedFallback;
  const parsed =
    typeof raw === 'number'
      ? raw
      : raw.trim() === ''
        ? Number.NaN
        : Number(raw.trim());
  if (!Number.isFinite(parsed)) return clampedFallback;
  const rounded = Math.round(parsed);
  return Math.min(MAX_CHECK_TEST_TIMEOUT_SEC, Math.max(MIN_CHECK_TEST_TIMEOUT_SEC, rounded));
}

export function checkBadgeClasses(tone: CheckBadgeTone): string {
  switch (tone) {
    case 'emerald':
      return 'border-emerald-500/40 bg-emerald-500/15 text-emerald-800 dark:text-emerald-300';
    case 'amber':
      return 'border-amber-500/45 bg-amber-500/15 text-amber-900 dark:text-amber-300';
    case 'rose':
      return 'border-rose-500/45 bg-rose-500/15 text-rose-800 dark:text-rose-300';
    case 'purple':
      return 'border-purple-500/45 bg-purple-500/15 text-purple-800 dark:text-purple-300';
    case 'slate':
      return 'border-slate-300 dark:border-slate-700 bg-slate-100 dark:bg-slate-800 text-slate-700 dark:text-slate-300';
  }
}

/**
 * Returns state badge styling (`OK` emerald, `WARNING`/`BLOCKED` amber, `CRITICAL` rose,
 * `UNKNOWN` purple) for Nagios/Shinken check exit codes, host/service state names, and
 * netguard policy blocks.
 */
export function getCheckExitStateBadge(
  exitCode: number,
  state?: string,
  blockedByPolicy?: boolean,
): CheckStateBadge {
  const normalized = (state ?? '').trim().toUpperCase();
  if (blockedByPolicy || normalized === 'BLOCKED') {
    return { label: 'BLOCKED', tone: 'amber', classes: checkBadgeClasses('amber') };
  }
  if (normalized === 'OK' || normalized === 'UP') {
    return { label: normalized, tone: 'emerald', classes: checkBadgeClasses('emerald') };
  }
  if (normalized === 'WARNING') {
    return { label: 'WARNING', tone: 'amber', classes: checkBadgeClasses('amber') };
  }
  if (normalized === 'CRITICAL' || normalized === 'DOWN') {
    return { label: normalized, tone: 'rose', classes: checkBadgeClasses('rose') };
  }
  if (normalized === 'UNKNOWN' || normalized === 'UNREACHABLE') {
    return { label: normalized, tone: 'purple', classes: checkBadgeClasses('purple') };
  }

  switch (exitCode) {
    case 0:
      return { label: 'OK', tone: 'emerald', classes: checkBadgeClasses('emerald') };
    case 1:
      return { label: 'WARNING', tone: 'amber', classes: checkBadgeClasses('amber') };
    case 2:
      return { label: 'CRITICAL', tone: 'rose', classes: checkBadgeClasses('rose') };
    default:
      return {
        label: normalized || 'UNKNOWN',
        tone: 'purple',
        classes: checkBadgeClasses('purple'),
      };
  }
}

/**
 * Returns threshold evaluation badge styling (`OK` emerald, `WARNING` amber, `CRITICAL` rose,
 * fallback `UNKNOWN` purple) for parsed Nagios perfdata metrics.
 */
export function getPerfdataStatusBadge(status: string): CheckStateBadge {
  switch (status.trim().toLowerCase()) {
    case 'ok':
      return { label: 'OK', tone: 'emerald', classes: checkBadgeClasses('emerald') };
    case 'warning':
      return { label: 'WARNING', tone: 'amber', classes: checkBadgeClasses('amber') };
    case 'critical':
      return { label: 'CRITICAL', tone: 'rose', classes: checkBadgeClasses('rose') };
    default:
      return { label: 'UNKNOWN', tone: 'purple', classes: checkBadgeClasses('purple') };
  }
}

const SAFE_SHELL_TOKEN_RE = /^[A-Za-z0-9_./:@%+=,-]+$/;

/**
 * Formats a tokenized argv array into a safe, copyable POSIX shell preview string.
 */
export function formatArgvShellPreview(argv: readonly string[]): string {
  if (argv.length === 0) return '';
  return argv
    .map((token) => {
      if (token === '') return "''";
      if (token === '[REDACTED]' || SAFE_SHELL_TOKEN_RE.test(token)) {
        return token;
      }
      return `'${token.replace(/'/g, "'\\''")}'`;
    })
    .join(' ');
}

export function describeMacroSource(source: string): Phrase {
  switch (source) {
    case 'host':
      return phrase('Host');
    case 'service':
      return phrase('Service');
    case 'host_custom_var':
      return phrase('Host Custom Var');
    case 'service_custom_var':
      return phrase('Service Custom Var');
    case 'contact_custom_var':
      return phrase('Contact Custom Var');
    case 'macro_modulation':
      return phrase('Macro Modulation');
    case 'arg':
      return phrase('Command Arg');
    case 'user_macro':
      return phrase('User Macro');
    case 'global':
      return phrase('Global');
    case 'hostgroup':
      return phrase('Host Group');
    case 'servicegroup':
      return phrase('Service Group');
    case 'contact':
      return phrase('Contact');
    case 'contactgroup':
      return phrase('Contact Group');
    case 'on_demand':
      return phrase('On-Demand');
    case 'unresolved':
      return phrase('Unresolved');
    default:
      return phrase('Macro ({source})', { source });
  }
}

export function formatPerfdataValue(value: number | undefined, uom?: string): string {
  if (value === undefined || !Number.isFinite(value)) return '—';
  const numStr = Number.isInteger(value) ? String(value) : String(Number(value.toFixed(4)));
  const unit = (uom ?? '').trim();
  return unit ? `${numStr}${unit}` : numStr;
}

export function formatPerfdataMinMax(min?: number, max?: number, uom?: string): string {
  const hasMin = min !== undefined && Number.isFinite(min);
  const hasMax = max !== undefined && Number.isFinite(max);
  if (!hasMin && !hasMax) return '—';
  return `${hasMin ? formatPerfdataValue(min, uom) : '—'} / ${hasMax ? formatPerfdataValue(max, uom) : '—'}`;
}

export function buildCheckInspectPayload(
  form: CheckInspectFormState,
): { ok: true; payload: CheckInspectRequest } | { ok: false; error: Phrase } {
  const hostName = form.hostName.trim();
  if (!hostName) {
    return { ok: false, error: phrase('Host name is required.') };
  }

  const serviceDesc = form.targetType === 'service' ? form.serviceDesc.trim() : '';
  if (form.targetType === 'service' && !serviceDesc) {
    return { ok: false, error: phrase('Service description is required.') };
  }

  const payload: CheckInspectRequest = { host_name: hostName };
  if (serviceDesc) {
    payload.service_desc = serviceDesc;
  }
  const override = form.allowOverride ? form.commandOverride.trim() : '';
  if (override) {
    payload.command_override = override;
  }
  return { ok: true, payload };
}

export function buildCheckTestPayload(
  form: CheckTestFormState,
): { ok: true; payload: CheckTestRequest } | { ok: false; error: Phrase } {
  const base = buildCheckInspectPayload(form);
  if (!base.ok) return base;

  const rawTimeout = form.timeoutSec.trim();
  if (rawTimeout !== '') {
    const parsed = Number(rawTimeout);
    if (!Number.isFinite(parsed)) {
      return {
        ok: false,
        error: phrase('Timeout must be a number between 1 and 15 seconds.'),
      };
    }
    return {
      ok: true,
      payload: {
        ...base.payload,
        timeout_sec: clampCheckTimeoutSec(parsed),
      },
    };
  }

  return {
    ok: true,
    payload: {
      ...base.payload,
      timeout_sec: DEFAULT_CHECK_TEST_TIMEOUT_SEC,
    },
  };
}
