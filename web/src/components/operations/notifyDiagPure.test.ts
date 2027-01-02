// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { show } from '../../i18n/i18n';
import {
  buildNotifySimulatorLink,
  buildSimulatePayload,
  buildTestNotificationPayload,
  coerceStateForTarget,
  defaultStateForTarget,
  describeContactSuppressionReason,
  describeObjectSuppressionReason,
  parseNotifySimulatorParams,
  statesForTarget,
  summarizeSimulationContacts,
} from './notifyDiagPure';

describe('notifyDiagPure', () => {
  it('provides target-specific states and coerces smoothly between host and service', () => {
    expect(statesForTarget('host')).toEqual(['DOWN', 'UNREACHABLE', 'UP']);
    expect(statesForTarget('service')).toEqual(['CRITICAL', 'WARNING', 'UNKNOWN', 'OK']);

    expect(defaultStateForTarget('host')).toBe('DOWN');
    expect(defaultStateForTarget('host', 'RECOVERY')).toBe('UP');
    expect(defaultStateForTarget('service')).toBe('CRITICAL');
    expect(defaultStateForTarget('service', 'RECOVERY')).toBe('OK');

    expect(coerceStateForTarget('service', 'DOWN')).toBe('CRITICAL');
    expect(coerceStateForTarget('service', 'UNREACHABLE')).toBe('UNKNOWN');
    expect(coerceStateForTarget('service', 'UP')).toBe('OK');
    expect(coerceStateForTarget('host', 'CRITICAL')).toBe('DOWN');
    expect(coerceStateForTarget('host', 'UNKNOWN')).toBe('UNREACHABLE');
    expect(coerceStateForTarget('host', 'OK')).toBe('UP');
    expect(coerceStateForTarget('service', 'WARNING')).toBe('WARNING');
  });

  it('describes all object-level suppression gates and unknown codes cleanly', () => {
    const knownObjectCodes = [
      'notifications_disabled',
      'in_downtime',
      'acknowledged',
      'flapping',
      'is_impact',
      'host_down',
      'dependency_suppressed',
      'outside_notification_period',
      'first_notification_delay',
      'state_option_not_enabled',
      'problems_held',
      'no_eligible_contacts',
    ];
    for (const code of knownObjectCodes) {
      const info = describeObjectSuppressionReason(code);
      expect(info.code).toBe(code);
      expect(show(info.label).length).toBeGreaterThan(0);
      expect(show(info.description).length).toBeGreaterThan(0);
    }

    const fallback = describeObjectSuppressionReason('custom_gate_rule');
    expect(show(fallback.label)).toBe('Suppressed (Custom Gate Rule)');
    expect(show(fallback.description)).toContain('custom_gate_rule');
  });

  it('describes all contact-level suppression gates and unknown codes cleanly', () => {
    const knownContactCodes = [
      'contact_downtime',
      'outside_contact_period',
      'min_business_impact',
      'option_mismatch',
      'minimum_importance',
      'contact_notifications_disabled',
      'contact_not_found',
      'no_matching_notification_way',
    ];
    for (const code of knownContactCodes) {
      const info = describeContactSuppressionReason(code);
      expect(info.code).toBe(code);
      expect(show(info.label).length).toBeGreaterThan(0);
      expect(show(info.description).length).toBeGreaterThan(0);
    }

    const fallback = describeContactSuppressionReason('rate_limited');
    expect(show(fallback.label)).toBe('Blocked (Rate Limited)');
  });

  it('validates and builds notification simulation payloads', () => {
    const missingHost = buildSimulatePayload({
      targetType: 'host',
      hostName: '   ',
      serviceDesc: '',
      state: 'DOWN',
      notificationType: 'PROBLEM',
      notificationNumber: '1',
      atTime: '',
    });
    expect(missingHost.ok).toBe(false);

    const missingService = buildSimulatePayload({
      targetType: 'service',
      hostName: 'web-01',
      serviceDesc: '  ',
      state: 'CRITICAL',
      notificationType: 'PROBLEM',
      notificationNumber: '1',
      atTime: '',
    });
    expect(missingService.ok).toBe(false);

    const invalidNum = buildSimulatePayload({
      targetType: 'host',
      hostName: 'web-01',
      serviceDesc: '',
      state: 'DOWN',
      notificationType: 'PROBLEM',
      notificationNumber: '0',
      atTime: '',
    });
    expect(invalidNum.ok).toBe(false);

    const invalidTime = buildSimulatePayload({
      targetType: 'host',
      hostName: 'web-01',
      serviceDesc: '',
      state: 'DOWN',
      notificationType: 'PROBLEM',
      notificationNumber: '3',
      atTime: 'not-a-timestamp',
    });
    expect(invalidTime.ok).toBe(false);

    const validSvc = buildSimulatePayload({
      targetType: 'service',
      hostName: ' web-01 ',
      serviceDesc: ' HTTP Latency ',
      state: 'CRITICAL',
      notificationType: 'PROBLEM',
      notificationNumber: '3',
      problemDurationMin: '15',
      atTime: '2027-01-02T03:30:00Z',
    });
    expect(validSvc).toEqual({
      ok: true,
      payload: {
        host_name: 'web-01',
        service_desc: 'HTTP Latency',
        state: 'CRITICAL',
        notification_type: 'PROBLEM',
        notification_number: 3,
        problem_duration_sec: 900,
        timestamp: '2027-01-02T03:30:00.000Z',
      },
    });

    const zeroDur = buildSimulatePayload({
      targetType: 'host',
      hostName: 'web-01',
      serviceDesc: '',
      state: 'DOWN',
      notificationType: 'PROBLEM',
      notificationNumber: '1',
      problemDurationMin: '0',
      atTime: '',
    });
    expect(zeroDur).toEqual({
      ok: true,
      payload: {
        host_name: 'web-01',
        state: 'DOWN',
        notification_type: 'PROBLEM',
        notification_number: 1,
        problem_duration_sec: 0,
      },
    });

    expect(
      buildSimulatePayload({
        targetType: 'host',
        hostName: 'web-01',
        serviceDesc: '',
        state: 'DOWN',
        notificationType: 'PROBLEM',
        notificationNumber: '1',
        problemDurationMin: '43201',
        atTime: '',
      }).ok,
    ).toBe(false);

    expect(
      buildSimulatePayload({
        targetType: 'host',
        hostName: 'web-01',
        serviceDesc: '',
        state: 'DOWN',
        notificationType: 'PROBLEM',
        notificationNumber: '1',
        problemDurationMin: '-5',
        atTime: '',
      }).ok,
    ).toBe(false);
  });

  it('validates and builds live test-alert payloads', () => {
    expect(
      buildTestNotificationPayload({
        contactName: ' ',
        channel: '',
        message: '',
      }).ok,
    ).toBe(false);

    expect(
      buildTestNotificationPayload({
        contactName: ' oncall-sre ',
        channel: 'notify_webhook',
        commandName: 'notify-slack',
        hostName: 'web-01',
        serviceDesc: 'HTTP',
        message: ' [FUSHINBAN TEST] check ',
      }),
    ).toEqual({
      ok: true,
      payload: {
        contact_name: 'oncall-sre',
        channel: 'notify_webhook',
        command_name: 'notify-slack',
        host_name: 'web-01',
        service_desc: 'HTTP',
        message: '[FUSHINBAN TEST] check',
      },
    });
  });

  it('summarizes contact eligibility counts and builds/parses deep links', () => {
    expect(
      summarizeSimulationContacts([
        {
          contact_name: 'alice',
          eligible: true,
          commands: ['notify-pager'],
          notification_ways: ['24x7-crit'],
          from_escalation: true,
        },
        {
          contact_name: 'bob',
          eligible: false,
          commands: [],
          notification_ways: [],
          suppressed_reason: 'contact_downtime',
        },
      ]),
    ).toEqual({
      total: 2,
      eligible: 1,
      blocked: 1,
      fromEscalation: 1,
    });

    const hostLink = buildNotifySimulatorLink('db-primary-01');
    expect(hostLink).toBe('/operations?host=db-primary-01#notify-diagnostics');
    expect(parseNotifySimulatorParams('?host=db-primary-01')).toEqual({
      host: 'db-primary-01',
      service: '',
      targetType: 'host',
      hasTarget: true,
    });

    const svcLink = buildNotifySimulatorLink('web-01', 'HTTP /healthz');
    expect(svcLink).toBe('/operations?host=web-01&service=HTTP+%2Fhealthz#notify-diagnostics');
    expect(parseNotifySimulatorParams('?host=web-01&service=HTTP+%2Fhealthz')).toEqual({
      host: 'web-01',
      service: 'HTTP /healthz',
      targetType: 'service',
      hasTarget: true,
    });
  });
});
