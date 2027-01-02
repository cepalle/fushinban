// SPDX-License-Identifier: AGPL-3.0-or-later

import type {
  NotificationSimulateRequest,
  NotificationTestRequest,
  ObjectType,
  SimulatedContactRoute,
} from '../../api/types';
import { type Phrase, phrase } from '../../i18n/i18n';

export const SIM_HOST_STATES = ['DOWN', 'UNREACHABLE', 'UP'] as const;
export const SIM_SERVICE_STATES = ['CRITICAL', 'WARNING', 'UNKNOWN', 'OK'] as const;
export const SIM_NOTIFICATION_TYPES = [
  'PROBLEM',
  'RECOVERY',
  'ACKNOWLEDGEMENT',
  'CUSTOM',
] as const;
export const TEST_NOTIFICATION_CHANNELS = [
  '',
  'notify_log',
  'notify_webhook',
  'notify_smtp',
] as const;

export type SuppressionTone = 'amber' | 'rose' | 'violet' | 'slate';

export interface SuppressionReasonInfo {
  readonly code: string;
  readonly label: Phrase;
  readonly description: Phrase;
  readonly tone: SuppressionTone;
}

export const MAX_SIM_PROBLEM_DURATION_MIN = 30 * 24 * 60; // 30 days (43,200 min)

export interface SimulateFormState {
  readonly targetType: ObjectType;
  readonly hostName: string;
  readonly serviceDesc: string;
  readonly state: string;
  readonly notificationType: string;
  readonly notificationNumber: string;
  readonly problemDurationMin?: string;
  readonly atTime: string;
}

export interface TestAlertFormState {
  readonly contactName: string;
  readonly channel: string;
  readonly commandName?: string;
  readonly hostName?: string;
  readonly serviceDesc?: string;
  readonly message: string;
}

export function statesForTarget(targetType: ObjectType): readonly string[] {
  return targetType === 'service' ? SIM_SERVICE_STATES : SIM_HOST_STATES;
}

export function defaultStateForTarget(targetType: ObjectType, notifType?: string): string {
  if (notifType === 'RECOVERY') {
    return targetType === 'service' ? 'OK' : 'UP';
  }
  return targetType === 'service' ? 'CRITICAL' : 'DOWN';
}

export function coerceStateForTarget(targetType: ObjectType, currentState: string): string {
  const upper = currentState.trim().toUpperCase();
  const valid = statesForTarget(targetType);
  if (valid.includes(upper)) return upper;
  if (targetType === 'service') {
    if (upper === 'UP') return 'OK';
    if (upper === 'UNREACHABLE') return 'UNKNOWN';
    return 'CRITICAL';
  }
  if (upper === 'OK') return 'UP';
  if (upper === 'UNKNOWN') return 'UNREACHABLE';
  return 'DOWN';
}

function humanizeCode(code: string): string {
  return code
    .trim()
    .split(/[_-]+/)
    .filter(Boolean)
    .map((part) => part.charAt(0).toUpperCase() + part.slice(1))
    .join(' ');
}

export function describeObjectSuppressionReason(code: string): SuppressionReasonInfo {
  switch (code) {
    case 'notifications_disabled':
      return {
        code,
        label: phrase('Notifications Disabled'),
        description: phrase('Notifications are disabled globally or on this object.'),
        tone: 'slate',
      };
    case 'in_downtime':
      return {
        code,
        label: phrase('In Downtime'),
        description: phrase('An active downtime or maintenance period covers this object or parent host.'),
        tone: 'amber',
      };
    case 'acknowledged':
      return {
        code,
        label: phrase('Acknowledged'),
        description: phrase('Problem is already acknowledged, suppressing further problem alerts.'),
        tone: 'amber',
      };
    case 'flapping':
      return {
        code,
        label: phrase('Flapping'),
        description: phrase('Object is flapping; problem and recovery alerts are muted until stable.'),
        tone: 'amber',
      };
    case 'is_impact':
      return {
        code,
        label: phrase('Root-Cause Impact'),
        description: phrase('Suppressed because this object is a downstream impact of a root problem.'),
        tone: 'violet',
      };
    case 'host_down':
      return {
        code,
        label: phrase('Parent Host Down'),
        description: phrase('Service alert suppressed because its parent host is currently DOWN or UNREACHABLE.'),
        tone: 'violet',
      };
    case 'dependency_suppressed':
      return {
        code,
        label: phrase('Dependency Suppressed'),
        description: phrase('A configured host or service dependency suppresses notifications for this target.'),
        tone: 'violet',
      };
    case 'outside_notification_period':
      return {
        code,
        label: phrase('Outside Notification Period'),
        description: phrase('The simulated timestamp falls outside the object notification timeperiod.'),
        tone: 'amber',
      };
    case 'first_notification_delay':
      return {
        code,
        label: phrase('First Notification Delay'),
        description: phrase('Problem duration has not yet passed the configured first_notification_delay.'),
        tone: 'amber',
      };
    case 'state_option_not_enabled':
      return {
        code,
        label: phrase('State Option Disabled'),
        description: phrase('The simulated state or notification type is excluded by notification_options.'),
        tone: 'slate',
      };
    case 'problems_held':
      return {
        code,
        label: phrase('Problems Held (Failover)'),
        description: phrase('Scheduler failover hold window is temporarily deferring problem alerts.'),
        tone: 'amber',
      };
    case 'no_eligible_contacts':
      return {
        code,
        label: phrase('No Eligible Contacts'),
        description: phrase('No resolved contact passed all delivery gates for this scenario.'),
        tone: 'rose',
      };
    default:
      return {
        code,
        label: phrase('Suppressed ({reason})', { reason: humanizeCode(code) || code }),
        description: phrase('Alert suppressed by gate "{code}".', { code }),
        tone: 'slate',
      };
  }
}

export function describeContactSuppressionReason(code: string): SuppressionReasonInfo {
  switch (code) {
    case 'contact_downtime':
      return {
        code,
        label: phrase('Contact Downtime'),
        description: phrase('Contact has an active silence window at the simulated timestamp.'),
        tone: 'amber',
      };
    case 'outside_contact_period':
      return {
        code,
        label: phrase('Outside Contact Period'),
        description: phrase('Simulated timestamp is outside the contact or notification way timeperiod.'),
        tone: 'amber',
      };
    case 'min_business_impact':
      return {
        code,
        label: phrase('Below Min Business Impact'),
        description: phrase('Object effective business impact is lower than contact/way min_business_impact.'),
        tone: 'slate',
      };
    case 'option_mismatch':
      return {
        code,
        label: phrase('Option Mismatch'),
        description: phrase('Contact notification options do not match this alert state or type.'),
        tone: 'slate',
      };
    case 'minimum_importance':
      return {
        code,
        label: phrase('Below Minimum Importance'),
        description: phrase('Object importance is below the contact minimum_importance threshold.'),
        tone: 'slate',
      };
    case 'contact_notifications_disabled':
      return {
        code,
        label: phrase('Contact Alerts Disabled'),
        description: phrase('Host or service notifications are disabled on this contact.'),
        tone: 'slate',
      };
    case 'contact_not_found':
      return {
        code,
        label: phrase('Contact Not Found'),
        description: phrase('Referenced contact does not exist in the compiled configuration.'),
        tone: 'rose',
      };
    case 'no_matching_notification_way':
      return {
        code,
        label: phrase('No Matching Way'),
        description: phrase('None of the contact notification ways matched this scenario.'),
        tone: 'slate',
      };
    default:
      return {
        code,
        label: phrase('Blocked ({reason})', { reason: humanizeCode(code) || code }),
        description: phrase('Contact blocked by gate "{code}".', { code }),
        tone: 'slate',
      };
  }
}

export function buildSimulatePayload(
  form: SimulateFormState,
): { ok: true; payload: NotificationSimulateRequest } | { ok: false; error: Phrase } {
  const hostName = form.hostName.trim();
  if (!hostName) {
    return { ok: false, error: phrase('Host name is required.') };
  }

  const serviceDesc = form.targetType === 'service' ? form.serviceDesc.trim() : '';
  if (form.targetType === 'service' && !serviceDesc) {
    return {
      ok: false,
      error: phrase('Service description is required when simulating a service.'),
    };
  }

  const payload: NotificationSimulateRequest = {
    host_name: hostName,
  };
  if (serviceDesc) {
    payload.service_desc = serviceDesc;
  }
  const state = form.state.trim();
  if (state) {
    payload.state = state;
  }
  const notifType = form.notificationType.trim();
  if (notifType) {
    payload.notification_type = notifType;
  }

  const rawNum = form.notificationNumber.trim();
  if (rawNum !== '') {
    if (!/^\d+$/.test(rawNum)) {
      return {
        ok: false,
        error: phrase('Notification number must be a positive whole number.'),
      };
    }
    const parsedNum = Number.parseInt(rawNum, 10);
    if (!Number.isFinite(parsedNum) || parsedNum < 1) {
      return {
        ok: false,
        error: phrase('Notification number must be a positive whole number.'),
      };
    }
    payload.notification_number = parsedNum;
  }

  const rawDurMin = (form.problemDurationMin ?? '').trim();
  if (rawDurMin !== '') {
    if (!/^\d+$/.test(rawDurMin)) {
      return {
        ok: false,
        error: phrase('Problem duration must be a whole number of minutes between 0 and 43,200 (30 days).'),
      };
    }
    const parsedMin = Number.parseInt(rawDurMin, 10);
    if (!Number.isFinite(parsedMin) || parsedMin < 0 || parsedMin > MAX_SIM_PROBLEM_DURATION_MIN) {
      return {
        ok: false,
        error: phrase('Problem duration must be a whole number of minutes between 0 and 43,200 (30 days).'),
      };
    }
    payload.problem_duration_sec = parsedMin * 60;
  }

  const rawAt = form.atTime.trim();
  if (rawAt !== '') {
    const dt = new Date(rawAt);
    if (Number.isNaN(dt.getTime())) {
      return { ok: false, error: phrase('Invalid simulation timestamp.') };
    }
    payload.timestamp = dt.toISOString();
  }

  return { ok: true, payload };
}

export function buildTestNotificationPayload(
  form: TestAlertFormState,
): { ok: true; payload: NotificationTestRequest } | { ok: false; error: Phrase } {
  const contactName = form.contactName.trim();
  if (!contactName) {
    return { ok: false, error: phrase('Target contact is required.') };
  }
  const payload: NotificationTestRequest = {
    contact_name: contactName,
  };
  const channel = form.channel.trim();
  if (channel) payload.channel = channel;
  const cmd = form.commandName?.trim() ?? '';
  if (cmd) payload.command_name = cmd;
  const host = form.hostName?.trim() ?? '';
  if (host) payload.host_name = host;
  const svc = form.serviceDesc?.trim() ?? '';
  if (svc) payload.service_desc = svc;
  const message = form.message.trim();
  if (message) payload.message = message;
  return { ok: true, payload };
}

export function summarizeSimulationContacts(routes: readonly SimulatedContactRoute[]): {
  total: number;
  eligible: number;
  blocked: number;
  fromEscalation: number;
} {
  let eligible = 0;
  let blocked = 0;
  let fromEscalation = 0;
  for (const r of routes) {
    if (r.eligible) eligible += 1;
    else blocked += 1;
    if (r.from_escalation) fromEscalation += 1;
  }
  return {
    total: routes.length,
    eligible,
    blocked,
    fromEscalation,
  };
}

export function buildNotifySimulatorLink(hostName: string, serviceDesc?: string): string {
  const qs = new URLSearchParams();
  const host = hostName.trim();
  if (host) qs.set('host', host);
  const service = serviceDesc?.trim() ?? '';
  if (service) qs.set('service', service);
  const query = qs.toString();
  return `/operations${query ? `?${query}` : ''}#notify-diagnostics`;
}

export function parseNotifySimulatorParams(search: string): {
  host: string;
  service: string;
  targetType: ObjectType;
  hasTarget: boolean;
} {
  const qs = new URLSearchParams(search);
  const host = (qs.get('host') ?? '').trim();
  const service = (qs.get('service') ?? '').trim();
  const targetType: ObjectType = service ? 'service' : 'host';
  return {
    host,
    service,
    targetType,
    hasTarget: host.length > 0,
  };
}
