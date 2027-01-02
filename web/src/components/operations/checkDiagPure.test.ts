// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { AuthUser } from '../../api/types';
import { show } from '../../i18n/i18n';
import {
  DEFAULT_CHECK_TEST_TIMEOUT_SEC,
  buildCheckDiagnosticsLink,
  buildCheckInspectPayload,
  buildCheckTestPayload,
  canUseCommandOverride,
  clampCheckTimeoutSec,
  describeMacroSource,
  formatArgvShellPreview,
  formatPerfdataMinMax,
  formatPerfdataValue,
  getCheckExitStateBadge,
  getPerfdataStatusBadge,
  parseCheckDiagnosticsParams,
} from './checkDiagPure';

describe('checkDiagPure', () => {
  it('builds and parses non-colliding deep links (/operations?check_host=...&check_service=...#check-diagnostics)', () => {
    const hostLink = buildCheckDiagnosticsLink('db-primary-01');
    expect(hostLink).toBe('/operations?check_host=db-primary-01#check-diagnostics');
    expect(parseCheckDiagnosticsParams('?check_host=db-primary-01')).toEqual({
      host: 'db-primary-01',
      service: '',
      targetType: 'host',
      hasTarget: true,
    });

    const svcLink = buildCheckDiagnosticsLink('web-01', 'HTTP /healthz');
    expect(svcLink).toBe(
      '/operations?check_host=web-01&check_service=HTTP+%2Fhealthz#check-diagnostics',
    );
    expect(parseCheckDiagnosticsParams('?check_host=web-01&check_service=HTTP+%2Fhealthz')).toEqual({
      host: 'web-01',
      service: 'HTTP /healthz',
      targetType: 'service',
      hasTarget: true,
    });

    expect(buildCheckDiagnosticsLink('   ')).toBe('/operations#check-diagnostics');

    // Must not collide with Notification Simulator's ?host=...&service=... query params.
    expect(parseCheckDiagnosticsParams('?host=web-01&service=HTTP')).toEqual({
      host: '',
      service: '',
      targetType: 'host',
      hasTarget: false,
    });
  });

  it('maps exit codes, host/service states, and perfdata statuses to semantic badge styles', () => {
    expect(getCheckExitStateBadge(0)).toMatchObject({ label: 'OK', tone: 'emerald' });
    expect(getCheckExitStateBadge(0).classes).toContain('emerald');
    expect(getCheckExitStateBadge(1)).toMatchObject({ label: 'WARNING', tone: 'amber' });
    expect(getCheckExitStateBadge(1).classes).toContain('amber');
    expect(getCheckExitStateBadge(2)).toMatchObject({ label: 'CRITICAL', tone: 'rose' });
    expect(getCheckExitStateBadge(2).classes).toContain('rose');
    expect(getCheckExitStateBadge(3)).toMatchObject({ label: 'UNKNOWN', tone: 'purple' });
    expect(getCheckExitStateBadge(3).classes).toContain('purple');
    expect(getCheckExitStateBadge(99)).toMatchObject({ label: 'UNKNOWN', tone: 'purple' });

    // Host state names take precedence over generic service exit code labels.
    expect(getCheckExitStateBadge(0, 'UP')).toMatchObject({ label: 'UP', tone: 'emerald' });
    expect(getCheckExitStateBadge(1, 'DOWN')).toMatchObject({ label: 'DOWN', tone: 'rose' });
    expect(getCheckExitStateBadge(2, 'UNREACHABLE')).toMatchObject({
      label: 'UNREACHABLE',
      tone: 'purple',
    });

    // Netguard policy blocks render amber BLOCKED instead of rose DOWN/CRITICAL.
    expect(getCheckExitStateBadge(2, 'BLOCKED', true)).toMatchObject({
      label: 'BLOCKED',
      tone: 'amber',
    });
    expect(getCheckExitStateBadge(2, 'DOWN', true)).toMatchObject({
      label: 'BLOCKED',
      tone: 'amber',
    });
    expect(getCheckExitStateBadge(2, 'BLOCKED')).toMatchObject({
      label: 'BLOCKED',
      tone: 'amber',
    });

    expect(getPerfdataStatusBadge('ok')).toMatchObject({ label: 'OK', tone: 'emerald' });
    expect(getPerfdataStatusBadge('warning')).toMatchObject({ label: 'WARNING', tone: 'amber' });
    expect(getPerfdataStatusBadge('critical')).toMatchObject({ label: 'CRITICAL', tone: 'rose' });
    expect(getPerfdataStatusBadge('other')).toMatchObject({ label: 'UNKNOWN', tone: 'purple' });
  });

  it('clamps probe timeout values into [1, 15] seconds with safe fallbacks', () => {
    expect(clampCheckTimeoutSec(undefined)).toBe(DEFAULT_CHECK_TEST_TIMEOUT_SEC);
    expect(clampCheckTimeoutSec('')).toBe(DEFAULT_CHECK_TEST_TIMEOUT_SEC);
    expect(clampCheckTimeoutSec('not-a-number')).toBe(DEFAULT_CHECK_TEST_TIMEOUT_SEC);
    expect(clampCheckTimeoutSec(Number.NaN)).toBe(DEFAULT_CHECK_TEST_TIMEOUT_SEC);
    expect(clampCheckTimeoutSec(Number.POSITIVE_INFINITY)).toBe(DEFAULT_CHECK_TEST_TIMEOUT_SEC);
    expect(clampCheckTimeoutSec(0)).toBe(1);
    expect(clampCheckTimeoutSec(-10)).toBe(1);
    expect(clampCheckTimeoutSec('1')).toBe(1);
    expect(clampCheckTimeoutSec(' 7.6 ')).toBe(8);
    expect(clampCheckTimeoutSec(15)).toBe(15);
    expect(clampCheckTimeoutSec(42)).toBe(15);
    expect(clampCheckTimeoutSec('120')).toBe(15);
  });

  it('formats tokenized argv into safe POSIX shell previews', () => {
    expect(formatArgvShellPreview([])).toBe('');
    expect(
      formatArgvShellPreview([
        'builtin://check_http',
        '-H',
        '10.0.1.10',
        '-p',
        '443',
        '-S',
        '-a',
        '[REDACTED]',
      ]),
    ).toBe('builtin://check_http -H 10.0.1.10 -p 443 -S -a [REDACTED]');

    expect(
      formatArgvShellPreview([
        'builtin://check_http',
        '-s',
        'Hello World',
        '-u',
        '/health?mode=deep&ok=1',
        '--note',
        "it's fine",
        '',
      ]),
    ).toBe("builtin://check_http -s 'Hello World' -u '/health?mode=deep&ok=1' --note 'it'\\''s fine' ''");
  });

  it('describes all backend macro provenance sources cleanly', () => {
    const knownSources = [
      'host',
      'service',
      'host_custom_var',
      'service_custom_var',
      'contact_custom_var',
      'macro_modulation',
      'arg',
      'user_macro',
      'global',
      'hostgroup',
      'servicegroup',
      'contact',
      'contactgroup',
      'on_demand',
      'unresolved',
    ];
    for (const src of knownSources) {
      expect(show(describeMacroSource(src)).length).toBeGreaterThan(0);
    }
    expect(show(describeMacroSource('custom_ext'))).toBe('Macro (custom_ext)');
  });

  it('formats perfdata values and min/max bounds cleanly', () => {
    expect(formatPerfdataValue(undefined, 'ms')).toBe('—');
    expect(formatPerfdataValue(42, '%')).toBe('42%');
    expect(formatPerfdataValue(0.125, 's')).toBe('0.125s');
    expect(formatPerfdataMinMax(undefined, undefined, '%')).toBe('—');
    expect(formatPerfdataMinMax(0, 100, '%')).toBe('0% / 100%');
    expect(formatPerfdataMinMax(0, undefined, 's')).toBe('0s / —');
  });

  it('gates command_override permission to admins and delegated config editors', () => {
    const admin: AuthUser = { id: 1, username: 'admin', role: 'admin', display_name: 'Admin' };
    const operator: AuthUser = { id: 2, username: 'op', role: 'operator', display_name: 'Op' };
    const delegated: AuthUser = {
      id: 3,
      username: 'del',
      role: 'operator',
      display_name: 'Delegated',
      can_manage_config: true,
    };
    const viewer: AuthUser = { id: 4, username: 'view', role: 'viewer', display_name: 'Viewer' };

    expect(canUseCommandOverride(admin)).toBe(true);
    expect(canUseCommandOverride(delegated)).toBe(true);
    expect(canUseCommandOverride(operator)).toBe(false);
    expect(canUseCommandOverride(viewer)).toBe(false);
  });

  it('validates and builds check inspect and live test payloads', () => {
    expect(
      buildCheckInspectPayload({
        targetType: 'host',
        hostName: '  ',
        serviceDesc: '',
        commandOverride: '',
        allowOverride: true,
      }).ok,
    ).toBe(false);

    expect(
      buildCheckInspectPayload({
        targetType: 'service',
        hostName: 'web-01',
        serviceDesc: '  ',
        commandOverride: '',
        allowOverride: true,
      }).ok,
    ).toBe(false);

    // Non-editors never include command_override even if text is present.
    expect(
      buildCheckInspectPayload({
        targetType: 'host',
        hostName: ' web-01 ',
        serviceDesc: 'ignored',
        commandOverride: 'check_http!-p 443',
        allowOverride: false,
      }),
    ).toEqual({
      ok: true,
      payload: { host_name: 'web-01' },
    });

    expect(
      buildCheckInspectPayload({
        targetType: 'service',
        hostName: ' web-01 ',
        serviceDesc: ' HTTPS ',
        commandOverride: ' check_http!-p 443 -S ',
        allowOverride: true,
      }),
    ).toEqual({
      ok: true,
      payload: {
        host_name: 'web-01',
        service_desc: 'HTTPS',
        command_override: 'check_http!-p 443 -S',
      },
    });

    expect(
      buildCheckTestPayload({
        targetType: 'host',
        hostName: 'web-01',
        serviceDesc: '',
        commandOverride: '',
        allowOverride: true,
        timeoutSec: 'abc',
      }).ok,
    ).toBe(false);

    expect(
      buildCheckTestPayload({
        targetType: 'host',
        hostName: 'web-01',
        serviceDesc: '',
        commandOverride: '',
        allowOverride: true,
        timeoutSec: '99',
      }),
    ).toEqual({
      ok: true,
      payload: { host_name: 'web-01', timeout_sec: 15 },
    });

    expect(
      buildCheckTestPayload({
        targetType: 'host',
        hostName: 'web-01',
        serviceDesc: '',
        commandOverride: '',
        allowOverride: true,
        timeoutSec: '',
      }),
    ).toEqual({
      ok: true,
      payload: { host_name: 'web-01', timeout_sec: 10 },
    });
  });
});
