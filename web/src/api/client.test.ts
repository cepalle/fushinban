// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  ApiError,
  ResponseValidationError,
  api,
  apiRequest,
  clearSession,
  getBearerToken,
  getSessionUser,
  setBearerToken,
  setSession,
} from './client';
import {
  PaginatedResponseSchema,
  ProblemDetailsSchema,
  StreamEventSchema,
  parseProblemDetails,
} from './schemas';
import type { AuthUser } from './types';

function jsonResponse(body: unknown, status = 200, headers: Record<string, string> = {}): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json', ...headers },
  });
}

const sampleAdmin: AuthUser = {
  id: 1,
  username: 'admin',
  role: 'admin',
  display_name: 'Administrator',
};

const sampleHost = {
  name: 'web-01',
  alias: 'Web 01',
  address: '10.0.0.10',
  realm: 'EU',
  state: 0,
  state_type: 1,
  attempt: 1,
  max_attempts: 3,
  output: 'PING OK',
  latency_ms: 0.4,
  execution_time_ms: 2.1,
  flapping: false,
  percent_state_change: 0,
  acknowledged: false,
  in_downtime: false,
  active_checks_enabled: true,
  passive_checks_enabled: true,
  notifications_enabled: true,
  business_impact: 3,
  effective_business_impact: 3,
  is_problem: false,
  is_impact: false,
  updated_at: '2026-12-30T08:00:00Z',
};

afterEach(() => {
  vi.restoreAllMocks();
  clearSession();
});

describe('API runtime validation: valid payloads & forward-compatible extra fields', () => {
  it('validates auth, session, OIDC, stream ticket, and command responses while preserving additive backend fields', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch');

    fetchMock.mockResolvedValueOnce(
      jsonResponse({
        token: 'jwt-123',
        expires_at: '2026-12-31T08:00:00Z',
        user: { ...sampleAdmin, future_claim: 'vnext' },
        future_session_flag: true,
      }),
    );
    const loginRes = await api.login('admin', 'password123');
    expect(loginRes.user.username).toBe('admin');
    expect(loginRes.token).toBe('jwt-123');
    expect(loginRes).toHaveProperty('future_session_flag', true);

    fetchMock.mockResolvedValueOnce(
      jsonResponse({ authenticated: true, user: sampleAdmin, tenant: 'eu-west' }),
    );
    const sessionAuthed = await api.session();
    expect(sessionAuthed.authenticated).toBe(true);
    expect(sessionAuthed.user?.role).toBe('admin');

    fetchMock.mockResolvedValueOnce(jsonResponse({ authenticated: false }));
    const sessionAnon = await api.session();
    expect(sessionAnon.authenticated).toBe(false);
    expect(sessionAnon.user).toBeNull();

    fetchMock.mockResolvedValueOnce(jsonResponse(sampleAdmin));
    const me = await api.me();
    expect(me.id).toBe(1);

    fetchMock.mockResolvedValueOnce(
      jsonResponse({
        enabled: true,
        provider_name: 'Keycloak',
        login_url: '/api/v1/auth/oidc/login',
        pkce_method: 'S256',
      }),
    );
    const oidc = await api.oidcConfig();
    expect(oidc.enabled).toBe(true);
    expect(oidc.provider_name).toBe('Keycloak');

    fetchMock.mockResolvedValueOnce(
      jsonResponse({ ticket: 'tkt-abc', expires_at: '2026-12-30T08:00:30Z' }),
    );
    const ticket = await api.createStreamTicket();
    expect(ticket.ticket).toBe('tkt-abc');

    fetchMock.mockResolvedValueOnce(jsonResponse({ ok: true }));
    expect(await api.logout()).toMatchObject({ ok: true });

    fetchMock.mockResolvedValueOnce(
      jsonResponse({ ok: true, parsed_kind: 'FORCE_CHECK', queued_at: '2026-12-30T08:00:00Z' }),
    );
    const rawCmd = await api.sendRawCommand('[1700000000] SCHEDULE_FORCED_HOST_CHECK;web-01;1700000000');
    expect(rawCmd.parsed_kind).toBe('FORCE_CHECK');
  });

  it('validates overview, paginated envelopes, perfdata (including omitted metric), and keyset historyPage', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch');

    fetchMock.mockResolvedValueOnce(
      jsonResponse({
        hosts_by_state: { UP: 10, DOWN: 1 },
        services_by_state: { OK: 20, CRITICAL: 1 },
        total_hosts: 11,
        total_services: 21,
        unhandled_problems: 1,
        root_problems: 1,
        impacted_nodes: 3,
        bp_rule_services: 2,
        daemons_total: 6,
        daemons_healthy: 6,
        storage_backend: 'PostgreSQL 16',
        top_impacts: [],
        extra_metric: 42,
      }),
    );
    const overview = await api.overview();
    expect(overview.total_hosts).toBe(11);
    expect(overview.storage_backend).toBe('PostgreSQL 16');

    fetchMock.mockResolvedValueOnce(
      jsonResponse({
        items: [{ ...sampleHost, extra_host_field: 'additive' }],
        total: 1,
        limit: 50,
        next_cursor: 'cur-2',
        extra_envelope_meta: 'ok',
      }),
    );
    const hostsPage = await api.hostsPage({ limit: 50 });
    expect(hostsPage.items).toHaveLength(1);
    expect(hostsPage.next_cursor).toBe('cur-2');
    expect(hostsPage.items[0]).toHaveProperty('extra_host_field', 'additive');

    // Empty perfdata omits `metric` per Go handlePerfdata & OpenAPI PerfdataResponse
    fetchMock.mockResolvedValueOnce(jsonResponse({ metrics: [], points: [] }));
    const emptyPerf = await api.perfdata('web-01', '', '', '1h');
    expect(emptyPerf.metric).toBeUndefined();
    expect(emptyPerf.metrics).toEqual([]);
    expect(emptyPerf.points).toEqual([]);

    // Keyset history envelope intentionally omits `total` and may return cursor in X-Next-Cursor header
    fetchMock.mockResolvedValueOnce(
      jsonResponse(
        {
          items: [
            {
              id: 42,
              object_type: 'host',
              host_name: 'web-01',
              state: 'DOWN',
              state_type: 1,
              attempt: 3,
              output: 'PING CRITICAL',
              occurred_at: '2026-12-30T08:00:00Z',
            },
          ],
          limit: 100,
        },
        200,
        { 'X-Next-Cursor': 'hdr-cursor-1' },
      ),
    );
    const histEnvelope = await api.historyPage('state', '', 100);
    expect(histEnvelope.items).toHaveLength(1);
    expect(histEnvelope.total).toBeUndefined();
    expect(histEnvelope.next_cursor).toBe('hdr-cursor-1');

    // Legacy bare-array fallback for historyPage
    fetchMock.mockResolvedValueOnce(
      jsonResponse(
        [
          {
            id: 99,
            actor: 'admin',
            action: 'RELOAD_CONFIG',
            target: 'arbiter',
            details: { config_hash: 'abc' },
            occurred_at: '2026-12-30T08:05:00Z',
          },
        ],
        200,
        { 'X-Next-Cursor': 'audit-next' },
      ),
    );
    const histArray = await api.historyPage('audit', '', 50);
    expect(histArray.items).toHaveLength(1);
    expect(histArray.next_cursor).toBe('audit-next');
  });

  it('validates config, rollback, pack install, and maintenance responses (including nullish normalization and defaults)', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch');

    // ValidationResult tolerates null warnings/counts (e.g. migration parse error branch)
    fetchMock.mockResolvedValueOnce(
      jsonResponse({
        valid: false,
        errors: [{ severity: 'error', object: 'parser', message: 'unexpected EOF' }],
        warnings: null,
        counts: null,
      }),
    );
    const val = await api.validateConfig('define host {');
    expect(val.valid).toBe(false);
    expect(val.errors).toHaveLength(1);
    expect(val.warnings).toBeUndefined();
    expect(val.counts).toBeUndefined();

    fetchMock.mockResolvedValueOnce(
      jsonResponse({
        files: [
          {
            path: 'hosts.cfg',
            sha256: 'aabbcc',
            size: 128,
            updated_at: '2026-12-30T08:00:00Z',
          },
        ],
      }),
    );
    const files = await api.listConfigFiles();
    expect(files.files).toHaveLength(1);

    fetchMock.mockResolvedValueOnce(
      jsonResponse({ ok: true, path: 'hosts.cfg', sha256: 'ddeeff', config_hash: 'cfg-1' }),
    );
    const saved = await api.saveConfigFile({ path: 'hosts.cfg', content: '# ok', message: 'save' });
    expect(saved.sha256).toBe('ddeeff');

    fetchMock.mockResolvedValueOnce(
      jsonResponse({ ok: true, path: 'hosts.cfg', config_hash: 'cfg-0', message: 'rolled back' }),
    );
    const rolled = await api.rollbackConfigRevision(7);
    expect(rolled.ok).toBe(true);

    fetchMock.mockResolvedValueOnce(
      jsonResponse({
        ok: true,
        pack: 'http',
        path: 'packs/pack-http.cfg',
        sha256: 'packsha-123',
        config_hash: 'cfg-2',
      }),
    );
    const installed = await api.installPack(
      'http',
      { expected_sha256: 'prev-sha' },
      { ifMatch: '"prev-sha"' },
    );
    expect(installed.pack).toBe('http');
    expect(installed.sha256).toBe('packsha-123');
    const installInit = fetchMock.mock.calls.at(-1)?.[1];
    expect(installInit?.body).toBe(JSON.stringify({ expected_sha256: 'prev-sha' }));
    expect(new Headers(installInit?.headers).get('If-Match')).toBe('"prev-sha"');

    // Migrate config supports expected_sha256, If-Match, and optional sha256 response field
    fetchMock.mockResolvedValueOnce(
      jsonResponse({
        ok: true,
        applied: true,
        path: 'packs/imported-legacy.cfg',
        sha256: 'migsha-456',
        config_hash: 'cfg-3',
        report: {
          source_format: 'shinken-2.x',
          interval_length: 60,
          files_read: 1,
          blocks_read: 1,
          conversions: [],
          warnings: [],
          files: [],
          combined_cfg: '',
          validation: { valid: true },
          object_counts: {},
        },
      }),
    );
    const migrated = await api.migrateConfig(
      { filename: 'legacy.cfg', content: '# ok', apply: true, expected_sha256: 'old-mig' },
      { ifMatch: '"old-mig"' },
    );
    expect(migrated.sha256).toBe('migsha-456');
    const migrateInit = fetchMock.mock.calls.at(-1)?.[1];
    expect(migrateInit?.body).toContain('"expected_sha256":"old-mig"');
    expect(new Headers(migrateInit?.headers).get('If-Match')).toBe('"old-mig"');

    // Passive check supports long_output
    fetchMock.mockResolvedValueOnce(jsonResponse({ ok: true }));
    const passive = await api.submitPassive({
      host_name: 'web-01',
      service_desc: 'HTTP',
      exit_code: 0,
      output: 'HTTP OK',
      long_output: 'Details line 1\nDetails line 2',
    });
    expect(passive.ok).toBe(true);
    expect(fetchMock.mock.calls.at(-1)?.[1]?.body).toContain(
      '"long_output":"Details line 1\\nDetails line 2"',
    );

    // Maintenance prune supports comments_days
    fetchMock.mockResolvedValueOnce(
      jsonResponse({
        perfdata_rows: 100,
        hourly_rollup_rows: 24,
        history_rows: 15,
        notification_rows: 4,
        audit_rows: 9,
        output_dictionary_rows: 2,
        pruned_last_run: 5,
        rolled_up_last_run: 6,
      }),
    );
    const pruned = await api.runMaintenancePrune({ perfdata_days: 7, comments_days: 30 });
    expect(pruned.pruned_last_run).toBe(5);
    expect(fetchMock.mock.calls.at(-1)?.[1]?.body).toBe(
      JSON.stringify({ perfdata_days: 7, comments_days: 30 }),
    );

    // Maintenance stats defaults output_dictionary_rows to 0 when omitted by older fixtures/servers
    fetchMock.mockResolvedValueOnce(
      jsonResponse({
        perfdata_rows: 100,
        hourly_rollup_rows: 24,
        history_rows: 15,
        notification_rows: 4,
        audit_rows: 9,
        pruned_last_run: 2,
        rolled_up_last_run: 6,
      }),
    );
    const stats = await api.maintenanceStats();
    expect(stats.output_dictionary_rows).toBe(0);
    expect(stats.perfdata_rows).toBe(100);
  });

  it('validates StreamEventSchema and PaginatedResponseSchema directly', () => {
    const validEvent = StreamEventSchema.safeParse({
      type: 'host_status',
      source: 'sched-1',
      timestamp: '2026-12-30T08:00:00Z',
      data: { name: 'web-01', state: 1, transitioned: true },
      long_output_sha256: 'deadbeef',
      long_output_changed: true,
      future_meta: 'preserved',
    });
    expect(validEvent.success).toBe(true);
    if (validEvent.success) {
      expect(validEvent.data.type).toBe('host_status');
      expect(validEvent.data).toHaveProperty('future_meta', 'preserved');
    }

    const badEvent = StreamEventSchema.safeParse({
      type: 'host_status',
      source: 'sched-1',
      timestamp: '2026-12-30T08:00:00Z',
      data: 'not-an-object',
    });
    expect(badEvent.success).toBe(false);

    const validEnvelope = PaginatedResponseSchema.safeParse({
      items: [{ id: 1 }],
      total: 1,
      limit: 50,
    });
    expect(validEnvelope.success).toBe(true);

    const badEnvelope = PaginatedResponseSchema.safeParse({
      items: 'not-an-array',
      total: 1,
      limit: 50,
    });
    expect(badEnvelope.success).toBe(false);
  });
});

describe('API runtime validation: malformed 2xx payloads rejected cleanly', () => {
  it('throws ResponseValidationError (subclass of ApiError) on schema mismatches', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch');

    // Invalid enum value in nested AuthUser
    fetchMock.mockResolvedValueOnce(
      jsonResponse({
        token: 'tok',
        user: { id: 1, username: 'admin', role: 'superadmin', display_name: 'Bad Role' },
      }),
    );
    await expect(api.login('admin', 'secret')).rejects.toSatisfy((err: unknown) => {
      return (
        err instanceof ApiError &&
        err instanceof ResponseValidationError &&
        err.status === 200 &&
        err.code === 'invalid_response_payload' &&
        err.message.includes('/api/v1/auth/login') &&
        err.message.includes('user.role') &&
        err.issues.length > 0
      );
    });

    // Empty stream ticket rejected
    fetchMock.mockResolvedValueOnce(jsonResponse({ ticket: '' }));
    await expect(api.createStreamTicket()).rejects.toBeInstanceOf(ResponseValidationError);

    // Malformed paginated envelope rejected
    fetchMock.mockResolvedValueOnce(jsonResponse({ items: 'bad', total: 1, limit: 50 }));
    await expect(api.hostsPage()).rejects.toBeInstanceOf(ResponseValidationError);

    // Wrong item shape for audit history rejected
    fetchMock.mockResolvedValueOnce(
      jsonResponse({
        items: [{ id: 1, object_type: 'host', host_name: 'web-01' }],
        limit: 10,
      }),
    );
    await expect(api.historyPage('audit')).rejects.toBeInstanceOf(ResponseValidationError);

    // Malformed OverviewStats (missing required counts) rejected
    fetchMock.mockResolvedValueOnce(jsonResponse({ total_hosts: 'eleven' }));
    await expect(api.overview()).rejects.toBeInstanceOf(ResponseValidationError);

    // Malformed SaveConfigFileResponse (missing sha256) rejected
    fetchMock.mockResolvedValueOnce(jsonResponse({ ok: true, path: 'hosts.cfg' }));
    await expect(
      api.saveConfigFile({ path: 'hosts.cfg', content: '# x', message: 'm' }),
    ).rejects.toBeInstanceOf(ResponseValidationError);

    // Malformed InstallPackResponse (non-string sha256) rejected
    fetchMock.mockResolvedValueOnce(
      jsonResponse({ ok: true, pack: 'http', path: 'packs/pack-http.cfg', sha256: 12345 }),
    );
    await expect(api.installPack('http')).rejects.toBeInstanceOf(ResponseValidationError);
  });

  it('rejects non-JSON 200 responses with a structured ApiError', async () => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response('<html>not json</html>', {
        status: 200,
        headers: { 'Content-Type': 'text/html' },
      }),
    );

    await expect(api.oidcConfig()).rejects.toMatchObject({
      name: 'ApiError',
      status: 200,
      code: 'invalid_json_response',
    });
  });
});

describe('RFC 7807 ProblemDetails parsing & error resilience', () => {
  it('parses full RFC 7807 ProblemDetails with validation issues and extra fields', async () => {
    const rawProblem = {
      type: 'https://cepalle.github.io/fushinban/problems/validation_failed',
      title: 'Unprocessable Entity',
      status: 422,
      detail: 'invalid host configuration',
      code: 'validation_failed',
      request_id: 'req-422-xyz',
      errors: [
        {
          severity: 'error',
          object: 'host:web-01',
          file: 'hosts.cfg',
          line: 12,
          message: 'missing address',
        },
      ],
      instance: '/api/v1/config/file',
    };
    expect(ProblemDetailsSchema.safeParse(rawProblem).success).toBe(true);

    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify(rawProblem), {
        status: 422,
        statusText: 'Unprocessable Entity',
        headers: { 'Content-Type': 'application/problem+json' },
      }),
    );

    await expect(
      api.saveConfigFile({ path: 'hosts.cfg', content: 'bad', message: 'test' }),
    ).rejects.toMatchObject({
      name: 'ApiError',
      status: 422,
      message: 'invalid host configuration',
      code: 'validation_failed',
      requestId: 'req-422-xyz',
      errors: [
        {
          severity: 'error',
          object: 'host:web-01',
          file: 'hosts.cfg',
          line: 12,
          message: 'missing address',
        },
      ],
    });
  });

  it('gracefully degrades on legacy error keys, malformed optional fields, non-object JSON, and plain text', async () => {
    // Legacy { error } shape
    const legacy = parseProblemDetails({ error: 'bad input' }, 400, 'Bad Request');
    expect(legacy.detail).toBe('bad input');
    expect(legacy.problem?.status).toBe(400);

    // Corrupted `errors` field does not wipe out detail/code/request_id
    const partial = parseProblemDetails(
      {
        status: 409,
        detail: 'concurrent edit detected',
        code: 'sha256_mismatch',
        request_id: 'req-409',
        errors: 'not-an-array',
      },
      409,
      'Conflict',
    );
    expect(partial.detail).toBe('concurrent edit detected');
    expect(partial.errors).toBeUndefined();
    expect(partial.problem?.code).toBe('sha256_mismatch');
    expect(partial.problem?.request_id).toBe('req-409');

    // Non-object JSON body falls back cleanly without creating problem
    const primitive = parseProblemDetails(['unexpected'], 500, 'Internal Server Error');
    expect(primitive.detail).toBe('Internal Server Error');
    expect(primitive.problem).toBeUndefined();

    // Plain-text 503 response falls back to statusText
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response('upstream down', { status: 503, statusText: 'Service Unavailable' }),
    );
    await expect(api.overview()).rejects.toMatchObject({
      name: 'ApiError',
      status: 503,
      message: 'Service Unavailable',
      problem: undefined,
    });
  });
});

describe('204 No Content & 401 unauthorized event dispatch', () => {
  it('returns undefined on 204 for unvalidated apiRequest and rejects unexpected 204 on validated endpoints', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch');

    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }));
    await expect(
      apiRequest<undefined>('/api/v1/commands/acknowledge', { method: 'DELETE' }),
    ).resolves.toBeUndefined();

    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }));
    await expect(api.me()).rejects.toBeInstanceOf(ResponseValidationError);
  });

  it('clears session and dispatches fushinban:unauthorized on protected 401s, but not on auth endpoints', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch');
    const unauthEvents: Event[] = [];
    const listener = (ev: Event) => {
      unauthEvents.push(ev);
    };
    window.addEventListener('fushinban:unauthorized', listener);

    try {
      // Auth endpoints must NOT clear session or dispatch fushinban:unauthorized
      setSession(sampleAdmin, '2026-12-31T00:00:00Z');
      setBearerToken('tok-keep');

      for (const call of [
        () => api.login('admin', 'wrong'),
        () => api.logout(),
        () => api.oidcConfig(),
        () => api.session(),
        () => api.me(),
      ]) {
        fetchMock.mockResolvedValueOnce(
          jsonResponse({ detail: 'unauthorized' }, 401),
        );
        await expect(call()).rejects.toMatchObject({ status: 401 });
      }
      expect(getSessionUser()?.username).toBe('admin');
      expect(getBearerToken()).toBe('tok-keep');
      expect(unauthEvents).toHaveLength(0);

      // Protected endpoint 401 clears session and dispatches fushinban:unauthorized
      fetchMock.mockResolvedValueOnce(
        jsonResponse({ detail: 'token revoked', code: 'token_revoked' }, 401),
      );
      await expect(api.overview()).rejects.toMatchObject({
        status: 401,
        code: 'token_revoked',
      });
      expect(getSessionUser()).toBeNull();
      expect(getBearerToken()).toBeNull();
      expect(unauthEvents).toHaveLength(1);
    } finally {
      window.removeEventListener('fushinban:unauthorized', listener);
    }
  });
});
