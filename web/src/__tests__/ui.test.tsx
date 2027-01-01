// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { BusinessImpactBar, ImpactTag, StateBadge, StateTypePill } from '../components/StateBadge';
import { PerfdataChart } from '../components/PerfdataChart';
import { LivestatusPage } from '../pages/LivestatusPage';
import {
  ApiError,
  api,
  apiRequest,
  clearSession,
  getBearerToken,
  getSessionUser,
  setBearerToken,
  setSession,
} from '../api/client';
import { formatGoDuration, hostStateName, serviceStateName } from '../api/types';

afterEach(() => {
  vi.restoreAllMocks();
  clearSession();
});

describe('StateBadge & monitoring primitives', () => {
  it('renders state names, soft/hard pills, and root-cause tags', () => {
    render(
      <div>
        <StateBadge state={hostStateName(0)} />
        <StateBadge state={hostStateName(1)} />
        <StateBadge state={hostStateName(2)} />
        <StateBadge state={hostStateName(3)} />
        <StateBadge state={serviceStateName(0)} />
        <StateBadge state={serviceStateName(1)} />
        <StateBadge state={serviceStateName(2)} />
        <StateBadge state={serviceStateName(3)} />
        <StateTypePill stateType={0} />
        <StateTypePill stateType={1} />
        <ImpactTag isProblem isBP />
        <ImpactTag isImpact />
        <BusinessImpactBar value={5} base={3} />
      </div>,
    );
    expect(screen.getByText('UP')).toBeInTheDocument();
    expect(screen.getByText('DOWN')).toBeInTheDocument();
    expect(screen.getByText('UNREACHABLE')).toBeInTheDocument();
    expect(screen.getByText('PENDING')).toBeInTheDocument();
    expect(screen.getByText('OK')).toBeInTheDocument();
    expect(screen.getByText('WARNING')).toBeInTheDocument();
    expect(screen.getByText('CRITICAL')).toBeInTheDocument();
    expect(screen.getByText('UNKNOWN')).toBeInTheDocument();
    expect(screen.getByText('SOFT')).toBeInTheDocument();
    expect(screen.getByText('HARD')).toBeInTheDocument();
    expect(screen.getByText('ROOT CAUSE')).toBeInTheDocument();
    expect(screen.getByText('IMPACT')).toBeInTheDocument();
    expect(screen.getByText('BP RULE')).toBeInTheDocument();
    expect(screen.getByText('5↑')).toBeInTheDocument();
  });

  it('renders PerfdataChart with live sample metrics', () => {
    render(
      <PerfdataChart
        metric="http_ms"
        points={[
          { time: '2026-12-28T10:00:00Z', host_name: 'web-01', metric: 'http_ms', value: 24.5, uom: 'ms', warn: 100, crit: 200 },
          { time: '2026-12-28T10:01:00Z', host_name: 'web-01', metric: 'http_ms', value: 31.2, uom: 'ms', warn: 100, crit: 200 },
        ]}
      />,
    );
    expect(screen.getByText('http_ms')).toBeInTheDocument();
    expect(screen.getAllByText('31.20ms').length).toBe(2);
    expect(screen.getByText('27.85ms')).toBeInTheDocument();
  });

  it('shows waiting message when perfdata points are empty', () => {
    render(<PerfdataChart metric="load_1m" points={[]} />);
    expect(screen.getByText(/Waiting for perfdata samples/i)).toBeInTheDocument();
  });
});

describe('LivestatusPage', () => {
  it('executes preset queries, renders table & JSON views, and surfaces errors', async () => {
    const spy = vi.spyOn(api, 'livestatus').mockResolvedValueOnce({
      columns: ['name', 'state_name', 'output'],
      rows: [['core-router-01', 'DOWN', 'PING CRITICAL']],
      count: 1,
      duration_ms: 1.42,
    });

    render(<LivestatusPage />);
    fireEvent.click(screen.getByRole('button', { name: 'Execute Query' }));

    await waitFor(() => {
      expect(screen.getByText('core-router-01')).toBeInTheDocument();
    });
    expect(spy).toHaveBeenCalledTimes(1);
    expect(screen.getByText(/1 row\(s\) in 1\.42ms/)).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: 'JSON view' }));
    expect(screen.getByText(/"core-router-01"/)).toBeInTheDocument();

    spy.mockRejectedValueOnce(new ApiError(400, 'invalid livestatus syntax'));
    fireEvent.click(screen.getByRole('button', { name: 'Cluster Status' }));
    await waitFor(() => {
      expect(screen.getByText('invalid livestatus syntax')).toBeInTheDocument();
    });
  });
});

describe('api client & error handling', () => {
  it('sends credentials: include, supports in-memory bearer fallback without localStorage, parses RFC 7807 errors, and clears session on 401', async () => {
    setSession({ id: 1, username: 'admin', role: 'admin', display_name: 'Admin' }, '2026-12-29T00:00:00Z');
    setBearerToken('tok-123');
    expect(getBearerToken()).toBe('tok-123');
    expect(getSessionUser()?.username).toBe('admin');
    expect(localStorage.getItem('shinken_token')).toBeNull();
    expect(localStorage.getItem('shinken_user')).toBeNull();

    const unauthEvents: Event[] = [];
    const listener = (e: Event) => unauthEvents.push(e);
    window.addEventListener('fushinban:unauthorized', listener);

    const fetchMock = vi.spyOn(globalThis, 'fetch');
    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          type: 'https://cepalle.github.io/fushinban/problems/token_expired',
          title: 'Unauthorized',
          status: 401,
          detail: 'token expired',
          code: 'token_expired',
          request_id: 'req-401',
        }),
        {
          status: 401,
          statusText: 'Unauthorized',
          headers: { 'Content-Type': 'application/problem+json' },
        },
      ),
    );

    await expect(apiRequest('/api/v1/hosts')).rejects.toMatchObject({
      status: 401,
      message: 'token expired',
      code: 'token_expired',
      requestId: 'req-401',
    });

    const firstCall = fetchMock.mock.calls[0];
    expect(firstCall?.[0]).toBe('/api/v1/hosts');
    expect(firstCall?.[1]?.credentials).toBe('include');
    expect(new Headers(firstCall?.[1]?.headers).get('Authorization')).toBe('Bearer tok-123');
    expect(getBearerToken()).toBeNull();
    expect(getSessionUser()).toBeNull();
    expect(unauthEvents).toHaveLength(1);

    window.removeEventListener('fushinban:unauthorized', listener);
  });

  it('falls back to statusText when error body is non-JSON and supports v2 endpoints', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch');
    fetchMock.mockResolvedValueOnce(new Response('gateway error', { status: 502, statusText: 'Bad Gateway' }));

    await expect(api.listUsers()).rejects.toThrowError(ApiError);
    fetchMock.mockResolvedValueOnce(new Response('gateway error', { status: 502, statusText: 'Bad Gateway' }));
    await expect(api.listUsers()).rejects.toMatchObject({ status: 502, message: 'Bad Gateway' });

    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ id: 2, username: 'ops', role: 'operator', display_name: 'Ops' }), { status: 201 }),
    );
    const created = await api.createUser({ username: 'ops', password: 'secret', role: 'operator', display_name: 'Ops' });
    expect(created.username).toBe('ops');
    expect(fetchMock.mock.calls[2]?.[0]).toBe('/api/v1/users');
    expect(fetchMock.mock.calls[2]?.[1]?.method).toBe('POST');

    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ id: 2, username: 'ops', role: 'admin', display_name: 'Ops Admin' }), { status: 200 }),
    );
    await api.updateUser(2, { role: 'admin', display_name: 'Ops Admin' });
    expect(fetchMock.mock.calls[3]?.[0]).toBe('/api/v1/users/2');
    expect(fetchMock.mock.calls[3]?.[1]?.method).toBe('PUT');

    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify({ ok: true }), { status: 200 }));
    await api.deleteUser(2);
    expect(fetchMock.mock.calls[4]?.[0]).toBe('/api/v1/users/2');
    expect(fetchMock.mock.calls[4]?.[1]?.method).toBe('DELETE');

    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          id: 'run-1',
          targets: '127.0.0.1',
          ports: [80, 8090],
          triggered_by: 'admin',
          started_at: '2026-12-28T10:00:00Z',
          completed_at: '2026-12-28T10:00:01Z',
          hosts_found: 1,
          results: [],
          generated_cfg: '',
        }),
        { status: 200 },
      ),
    );
    const run = await api.runDiscovery({ targets: '127.0.0.1', ports: [80, 8090], timeout_ms: 1500 });
    expect(run.id).toBe('run-1');
    expect(fetchMock.mock.calls[5]?.[0]).toBe('/api/v1/discovery/scan');
    expect(fetchMock.mock.calls[5]?.[1]?.method).toBe('POST');

    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify([run]), { status: 200 }));
    const runs = await api.listDiscoveryRuns();
    expect(runs).toHaveLength(1);
    expect(fetchMock.mock.calls[6]?.[0]).toBe('/api/v1/discovery/runs');

    // Login 401 should surface error without dispatching global unauthorized event
    setSession({ id: 1, username: 'admin', role: 'admin', display_name: 'Admin' });
    const unauthEvents: Event[] = [];
    const listener = (e: Event) => unauthEvents.push(e);
    window.addEventListener('fushinban:unauthorized', listener);
    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ error: 'invalid credentials' }), { status: 401, statusText: 'Unauthorized' }),
    );
    await expect(api.login('admin', 'wrong')).rejects.toMatchObject({ status: 401, message: 'invalid credentials' });
    expect(getSessionUser()?.username).toBe('admin');
    expect(unauthEvents).toHaveLength(0);
    window.removeEventListener('fushinban:unauthorized', listener);

    expect(formatGoDuration(60_000_000_000)).toBe('1m');
    expect(formatGoDuration(30_000_000_000)).toBe('30s');
    expect(formatGoDuration(500_000_000)).toBe('500ms');
    expect(formatGoDuration(undefined)).toBe('—');
  });

  it('supports v3 OIDC, contact downtimes, raw command, config editor/revisions, packs, and maintenance endpoints', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch');

    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ enabled: true, provider_name: 'Keycloak', login_url: '/api/v1/auth/oidc/login' }), {
        status: 200,
      }),
    );
    const oidc = await api.oidcConfig();
    expect(oidc.enabled).toBe(true);
    expect(fetchMock.mock.calls[0]?.[0]).toBe('/api/v1/auth/oidc/config');

    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify([]), { status: 200 }));
    expect(await api.listContactDowntimes()).toEqual([]);
    expect(fetchMock.mock.calls[1]?.[0]).toBe('/api/v1/contact-downtimes');

    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify({ ok: true }), { status: 200 }));
    await api.scheduleContactDowntime({
      contact_name: 'oncall-sre',
      comment: 'PTO',
      start_time: '2026-12-28T10:00:00Z',
      end_time: '2026-12-28T12:00:00Z',
    });
    expect(fetchMock.mock.calls[2]?.[0]).toBe('/api/v1/commands/contact-downtime');

    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify({ ok: true }), { status: 200 }));
    await api.cancelContactDowntime('cdt-9');
    expect(fetchMock.mock.calls[3]?.[0]).toBe('/api/v1/commands/contact-downtime/cdt-9');
    expect(fetchMock.mock.calls[3]?.[1]?.method).toBe('DELETE');

    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ ok: true, parsed_kind: 'ADD_COMMENT' }), { status: 200 }),
    );
    const rawRes = await api.sendRawCommand('[1700000000] ADD_HOST_COMMENT;web-01;1;admin;Note');
    expect(rawRes.parsed_kind).toBe('ADD_COMMENT');
    expect(fetchMock.mock.calls[4]?.[0]).toBe('/api/v1/commands/raw');

    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify({ files: [] }), { status: 200 }));
    await api.listConfigFiles();
    expect(fetchMock.mock.calls[5]?.[0]).toBe('/api/v1/config/files');

    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ path: 'hosts.cfg', content: '', sha256: 'abc', size: 0, updated_at: '' }), {
        status: 200,
      }),
    );
    await api.getConfigFile('hosts.cfg');
    expect(fetchMock.mock.calls[6]?.[0]).toBe('/api/v1/config/file?path=hosts.cfg');

    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ ok: true, path: 'hosts.cfg', sha256: 'def' }), { status: 200 }),
    );
    await api.saveConfigFile({ path: 'hosts.cfg', content: '# ok', message: 'update', expected_sha256: 'abc' });
    expect(fetchMock.mock.calls[7]?.[0]).toBe('/api/v1/config/file');
    expect(fetchMock.mock.calls[7]?.[1]?.method).toBe('PUT');

    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify({ ok: true }), { status: 200 }));
    await api.deleteConfigFile('custom.cfg');
    expect(fetchMock.mock.calls[8]?.[0]).toBe('/api/v1/config/file?path=custom.cfg');
    expect(fetchMock.mock.calls[8]?.[1]?.method).toBe('DELETE');

    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify([]), { status: 200 }));
    await api.listConfigRevisions('hosts.cfg');
    expect(fetchMock.mock.calls[9]?.[0]).toBe('/api/v1/config/revisions?path=hosts.cfg');

    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify({ ok: true, path: 'hosts.cfg' }), { status: 200 }));
    await api.rollbackConfigRevision(7);
    expect(fetchMock.mock.calls[10]?.[0]).toBe('/api/v1/config/revisions/7/rollback');
    expect(fetchMock.mock.calls[10]?.[1]?.method).toBe('POST');

    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify([]), { status: 200 }));
    await api.listPacks();
    expect(fetchMock.mock.calls[11]?.[0]).toBe('/api/v1/packs');

    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ ok: true, pack: 'http', path: 'packs/pack-http.cfg' }), { status: 200 }),
    );
    await api.installPack('http');
    expect(fetchMock.mock.calls[12]?.[0]).toBe('/api/v1/packs/http/install');

    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          perfdata_rows: 10,
          hourly_rollup_rows: 2,
          history_rows: 5,
          notification_rows: 1,
          audit_rows: 3,
          pruned_last_run: 0,
          rolled_up_last_run: 0,
        }),
        { status: 200 },
      ),
    );
    const stats = await api.maintenanceStats();
    expect(stats.perfdata_rows).toBe(10);
    expect(fetchMock.mock.calls[13]?.[0]).toBe('/api/v1/admin/maintenance/stats');

    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          perfdata_rows: 8,
          hourly_rollup_rows: 3,
          history_rows: 5,
          notification_rows: 1,
          audit_rows: 4,
          pruned_last_run: 2,
          rolled_up_last_run: 1,
        }),
        { status: 200 },
      ),
    );
    const pruned = await api.runMaintenancePrune({ perfdata_days: 7 });
    expect(pruned.pruned_last_run).toBe(2);
    expect(fetchMock.mock.calls[14]?.[0]).toBe('/api/v1/admin/maintenance/prune');

    // 204 No Content resolves to undefined without calling resp.json()
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }));
    await expect(apiRequest<undefined>('/api/v1/commands/acknowledge', { method: 'DELETE' })).resolves.toBeUndefined();
  });
});
