// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api } from '../api/client';
import { enterpriseApi } from '../api/enterprise';
import { exploreApi } from '../api/explore';
import type { AuthUser, ProblemSummary } from '../api/types';
import { ProblemGroupList } from './problems/ProblemGroupList';
import { ProblemList } from './problems/ProblemList';
import { ObjectInspector } from './inspector/ObjectInspector';
import { ShortcutsModal } from './ShortcutsModal';
import { StateAge } from './Timestamp';
import { EventConsolePage } from '../pages/EventConsolePage';
import { problemGroups } from '../__tests__/exploreFixtures';

const operatorUser: AuthUser = {
  id: 1,
  username: 'ops',
  role: 'operator',
  display_name: 'Operator',
};

const viewerUser: AuthUser = {
  id: 2,
  username: 'viewer',
  role: 'viewer',
  display_name: 'Viewer',
};

const Where: React.FC = () => {
  const { pathname, search } = useLocation();
  return <div data-testid="where">{pathname + decodeURIComponent(search)}</div>;
};

function renderAt(ui: React.ReactElement, path = '/problems?group=none') {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[path]}>
        <Where />
        {ui}
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

function makeProblem(overrides: Partial<ProblemSummary> = {}): ProblemSummary {
  return {
    object_type: 'service',
    host_name: 'web-01',
    service_desc: 'HTTP',
    realm: 'EU-West',
    state: 'CRITICAL',
    state_type: 1,
    output: 'HTTP 503 Service Unavailable',
    acknowledged: false,
    in_downtime: false,
    flapping: false,
    business_impact: 4,
    effective_business_impact: 5,
    impacts: [],
    problem_started_at: new Date(Date.now() - 5 * 60_000).toISOString(),
    ...overrides,
  };
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe('ProblemList bulk actions, Quick-Snooze, urgency hierarchy & keyboard triage', () => {
  it('supports bulk selection, 1-click Quick-Snooze, urgency borders, expandable output, and j/k/Enter/a/d/r triage', async () => {
    const longOutput = `${'CRITICAL - upstream gateway timeout on shard '.repeat(4)}detail-end`;
    const p1 = makeProblem({
      host_name: 'payment-gw-01',
      service_desc: 'Checkout',
      state: 'CRITICAL',
      output: longOutput,
      problem_started_at: new Date(Date.now() - 4 * 60_000).toISOString(),
    });
    const p2 = makeProblem({
      host_name: 'cache-01',
      service_desc: 'Redis',
      state: 'WARNING',
      acknowledged: true,
      output: 'Memory 85%',
      problem_started_at: new Date(Date.now() - 36 * 60 * 60_000).toISOString(),
    });

    vi.spyOn(exploreApi, 'problems').mockResolvedValue({
      items: [p1, p2],
      total: 2,
      limit: 100,
    });
    const ackSpy = vi.spyOn(api, 'acknowledge').mockResolvedValue({ ok: true });
    const dtSpy = vi.spyOn(api, 'scheduleDowntime').mockResolvedValue({ ok: true });
    const recheckSpy = vi.spyOn(api, 'forceCheck').mockResolvedValue({ ok: true });

    renderAt(<ProblemList search={{}} user={operatorUser} onClear={vi.fn()} />);

    // Urgency visual hierarchy + age heat cues
    const card1 = (await screen.findByText('payment-gw-01 / Checkout')).closest('[data-urgency]');
    const card2 = screen.getByText('cache-01 / Redis').closest('[data-urgency]');
    expect(card1).toHaveAttribute('data-urgency', 'critical');
    expect(card1?.className).toContain('border-l-[3px]');
    expect(card2).toHaveAttribute('data-urgency', 'handled');
    expect(card1?.querySelector('time[data-age-heat="fresh"]')).not.toBeNull();
    expect(card2?.querySelector('time[data-age-heat="chronic"]')).not.toBeNull();

    // Expandable long output with full title tooltip
    const outputEl = screen.getByTitle(longOutput);
    expect(outputEl).toHaveClass('truncate');
    fireEvent.click(screen.getByRole('button', { name: 'More' }));
    expect(outputEl).toHaveClass('whitespace-pre-wrap');
    fireEvent.click(screen.getByRole('button', { name: 'Less' }));
    expect(outputEl).toHaveClass('truncate');

    // 1-click Quick-Snooze (2h) calls typed api.acknowledge with expire_time
    fireEvent.click(screen.getByRole('button', { name: 'Quick snooze payment-gw-01 / Checkout' }));
    fireEvent.click(screen.getByRole('menuitem', { name: /Snooze 2h/i }));
    await waitFor(() => {
      expect(ackSpy).toHaveBeenCalledTimes(1);
    });
    const snoozePayload = ackSpy.mock.calls[0]?.[0];
    expect(snoozePayload).toMatchObject({
      object_type: 'service',
      host_name: 'payment-gw-01',
      service_desc: 'Checkout',
      notify: false,
    });
    expect(snoozePayload?.expire_time).toMatch(/^\d{4}-\d{2}-\d{2}T.*Z$/);
    expect(screen.getByRole('status')).toHaveTextContent(
      'Snoozed payment-gw-01 / Checkout for 2h.',
    );

    // Select-All + Bulk Downtime via BulkActionBar & BulkActionModal
    fireEvent.click(screen.getByLabelText('Select all visible problems'));
    expect(screen.getByText('2 problem(s) selected')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /Bulk Downtime/i }));
    const bulkDialog = screen.getByRole('dialog');
    fireEvent.click(within(bulkDialog).getByRole('button', { name: 'Apply to 2' }));
    await waitFor(() => {
      expect(dtSpy).toHaveBeenCalledTimes(2);
    });

    // Keyboard triage: j moves active card to 0, j to 1, k back to 0
    fireEvent.keyDown(window, { key: 'j' });
    expect(card1).toHaveAttribute('data-triage-active', 'true');
    fireEvent.keyDown(window, { key: 'j' });
    expect(card2).toHaveAttribute('data-triage-active', 'true');
    fireEvent.keyDown(window, { key: 'k' });
    expect(card1).toHaveAttribute('data-triage-active', 'true');

    // Enter inspects active problem
    fireEvent.keyDown(window, { key: 'Enter' });
    expect(screen.getByTestId('where')).toHaveTextContent(
      '/problems?group=none&inspect=object?host=payment-gw-01&service=Checkout',
    );

    // r triggers forceCheck on active problem
    fireEvent.keyDown(window, { key: 'r' });
    await waitFor(() => {
      expect(recheckSpy).toHaveBeenCalledWith('service', 'payment-gw-01', 'Checkout');
    });

    // a opens Ack modal for active problem
    fireEvent.keyDown(window, { key: 'a' });
    expect(screen.getByRole('dialog')).toHaveTextContent('Acknowledge Problem');
    fireEvent.keyDown(document, { key: 'Escape' });

    // d opens Downtime modal for active problem
    fireEvent.keyDown(window, { key: 'd' });
    expect(screen.getByRole('dialog')).toHaveTextContent('Schedule Downtime');
  });

  it('hides bulk controls, Quick-Snooze, and operator shortcuts for viewers', async () => {
    vi.spyOn(exploreApi, 'problems').mockResolvedValue({
      items: [makeProblem()],
      total: 1,
      limit: 100,
    });
    const recheckSpy = vi.spyOn(api, 'forceCheck').mockResolvedValue({ ok: true });

    renderAt(<ProblemList search={{}} user={viewerUser} onClear={vi.fn()} />);
    await screen.findByText('web-01 / HTTP');

    expect(screen.queryByLabelText('Select all visible problems')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /Quick snooze/i })).not.toBeInTheDocument();

    fireEvent.keyDown(window, { key: 'j' });
    fireEvent.keyDown(window, { key: 'r' });
    fireEvent.keyDown(window, { key: 'a' });
    expect(recheckSpy).not.toHaveBeenCalled();
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });
});

describe('ProblemGroupList keyboard triage', () => {
  it('supports j/k highlight, Enter inspect, a bulk ack, and r server-side group recheck', async () => {
    vi.spyOn(exploreApi, 'problemGroups').mockResolvedValue(
      problemGroups([
        {
          key: 'sym-1',
          group_by: 'symptom',
          service_desc: 'HTTP',
          state: 'CRITICAL',
          output: '502 Bad Gateway',
          total: 2,
          unhandled: 2,
          acknowledged: 0,
          in_downtime: 0,
          hosts: 2,
          impacts: 4,
          max_business_impact: 5,
          common: { realms: ['EU'], host_groups: ['web'], service_groups: [] },
          samples: [{ host_name: 'web-01', service_desc: 'HTTP' }],
        },
      ]),
    );
    const cmdSpy = vi.spyOn(exploreApi, 'command').mockResolvedValue({
      matched: 2,
      succeeded: 2,
      failed: 0,
      skipped: 0,
      errors: [],
    });

    renderAt(
      <ProblemGroupList by="symptom" search={{}} user={operatorUser} onClear={vi.fn()} />,
      '/problems',
    );
    await screen.findByText('502 Bad Gateway');

    fireEvent.keyDown(window, { key: 'j' });
    fireEvent.keyDown(window, { key: 'Enter' });
    expect(screen.getByTestId('where')).toHaveTextContent('/problems?inspect=symptom?key=sym-1');

    fireEvent.keyDown(window, { key: 'r' });
    await waitFor(() => {
      expect(cmdSpy).toHaveBeenCalledWith(
        expect.objectContaining({ symptom: 'sym-1' }),
        { action: 'force_check' },
      );
    });

    fireEvent.keyDown(window, { key: 'a' });
    const dialog = screen.getByRole('dialog');
    fireEvent.click(within(dialog).getByRole('button', { name: 'Apply to 2' }));
    await waitFor(() => {
      expect(cmdSpy).toHaveBeenCalledWith(
        expect.objectContaining({ symptom: 'sym-1' }),
        expect.objectContaining({ action: 'acknowledge' }),
      );
    });
  });
});

describe('ObjectInspector Quick-Snooze & RBAC', () => {
  const unhealthyDiagnosis = {
    target: {
      host_name: 'db-01',
      service_desc: 'Postgres',
      object_type: 'service' as const,
      state: 'CRITICAL',
      state_type: 1 as const,
      attempt: 3,
      max_attempts: 3,
      output: 'Connection refused',
      acknowledged: false,
      in_downtime: false,
      flapping: false,
      is_problem: true,
      is_impact: false,
      business_impact: 5,
      effective_business_impact: 5,
      realm: 'Core',
      host_groups: ['db'],
      service_groups: [],
    },
    healthy: false,
    since: new Date(Date.now() - 3 * 60_000).toISOString(),
    findings: [],
    chain: [],
    measures: [],
    impacts: { total: 0, items: [] },
    similar: { total: 0, items: [], common: { realms: [], host_groups: [], service_groups: [] } },
    same_time: { total: 0, items: [] },
    events: [],
    generated_at: '2027-01-02T07:00:00Z',
  };

  it('shows Quick-Snooze for operators on unhealthy objects and hides it for viewers', async () => {
    vi.spyOn(exploreApi, 'diagnosis').mockResolvedValue(unhealthyDiagnosis);
    const ackSpy = vi.spyOn(api, 'acknowledge').mockResolvedValue({ ok: true });

    const opView = renderAt(<ObjectInspector host="db-01" service="Postgres" user={operatorUser} />);
    const snoozeTrigger = await screen.findByRole('button', {
      name: 'Quick snooze db-01 / Postgres',
    });
    fireEvent.click(snoozeTrigger);
    fireEvent.click(screen.getByRole('menuitem', { name: /Snooze 30m/i }));
    await waitFor(() => {
      expect(ackSpy).toHaveBeenCalledTimes(1);
    });
    const inspectorSnooze = ackSpy.mock.calls[0]?.[0];
    expect(inspectorSnooze).toMatchObject({
      object_type: 'service',
      host_name: 'db-01',
      service_desc: 'Postgres',
    });
    expect(inspectorSnooze?.expire_time).toMatch(/^\d{4}-\d{2}-\d{2}T.*Z$/);
    opView.unmount();

    renderAt(<ObjectInspector host="db-01" service="Postgres" user={viewerUser} />);
    await screen.findByText('Connection refused');
    expect(screen.queryByRole('button', { name: /Quick snooze/i })).not.toBeInTheDocument();
  });
});

describe('EventConsolePage unified bulk actions & keyboard triage', () => {
  it('supports Select-All on active problems, single-call BulkActionBar + BulkActionModal (Ack/Downtime/Recheck), and j/k/Enter/a/s/d/r', async () => {
    vi.spyOn(enterpriseApi, 'events').mockResolvedValue({
      total: 2,
      open_problems_count: 1,
      events: [
        {
          id: 'ev-prob-1',
          kind: 'problem',
          object_type: 'host',
          host_name: 'core-01',
          state: 'DOWN',
          message: 'Host unreachable',
          occurred_at: '2027-01-02T07:00:00Z',
          acknowledged: false,
          in_downtime: false,
        },
        {
          id: 'ev-state-2',
          kind: 'state_change',
          object_type: 'service',
          host_name: 'web-01',
          service_desc: 'HTTP',
          state: 'OK',
          message: 'Recovered',
          occurred_at: '2027-01-02T06:58:00Z',
          acknowledged: false,
          in_downtime: false,
        },
      ],
    });
    const bulkSpy = vi
      .spyOn(api, 'bulkCommand')
      .mockResolvedValueOnce({
        action: 'acknowledge',
        requested: 1,
        succeeded: 1,
        failed: 0,
        denied: 0,
        results: [{ host_name: 'core-01', status: 'ok' }],
      })
      .mockResolvedValueOnce({
        action: 'force_check',
        requested: 1,
        succeeded: 1,
        failed: 0,
        denied: 0,
        results: [{ host_name: 'core-01', status: 'ok' }],
      })
      .mockResolvedValueOnce({
        action: 'downtime',
        requested: 1,
        succeeded: 1,
        failed: 0,
        denied: 0,
        results: [{ host_name: 'core-01', status: 'ok' }],
      });
    const recheckSpy = vi.spyOn(api, 'forceCheck').mockResolvedValue({ ok: true });

    renderAt(<EventConsolePage user={operatorUser} />, '/events');
    await screen.findByText('core-01');

    // Historical row checkbox is disabled with clear tooltip; Select-All selects only active problems.
    const historicalCheckbox = screen.getByLabelText('Select web-01 / HTTP');
    expect(historicalCheckbox).toBeDisabled();
    expect(historicalCheckbox).toHaveAttribute('title', 'Historical event — not an active problem');

    fireEvent.click(screen.getByLabelText('Select all visible events'));
    expect(screen.getByText('1 event(s) selected')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /Bulk Ack/i }));
    const ackDialog = screen.getByRole('dialog');
    fireEvent.click(within(ackDialog).getByRole('button', { name: 'Apply to 1' }));
    await waitFor(() => {
      expect(bulkSpy).toHaveBeenCalledTimes(1);
    });
    expect(bulkSpy).toHaveBeenNthCalledWith(
      1,
      expect.objectContaining({
        action: 'acknowledge',
        targets: [{ host_name: 'core-01' }],
      }),
    );

    // Bulk Recheck via Select-All -> single api.bulkCommand call
    fireEvent.click(screen.getByLabelText('Select all visible events'));
    fireEvent.click(screen.getByRole('button', { name: /Bulk Recheck/i }));
    await waitFor(() => {
      expect(bulkSpy).toHaveBeenCalledTimes(2);
    });
    expect(bulkSpy).toHaveBeenNthCalledWith(2, {
      action: 'force_check',
      targets: [{ host_name: 'core-01' }],
    });

    // Bulk Downtime via Select-All -> single api.bulkCommand call
    fireEvent.click(screen.getByLabelText('Select all visible events'));
    fireEvent.click(screen.getByRole('button', { name: /Bulk Downtime/i }));
    const dtDialog = screen.getByRole('dialog');
    fireEvent.click(within(dtDialog).getByRole('button', { name: 'Apply to 1' }));
    await waitFor(() => {
      expect(bulkSpy).toHaveBeenCalledTimes(3);
    });
    expect(bulkSpy).toHaveBeenNthCalledWith(
      3,
      expect.objectContaining({
        action: 'downtime',
        targets: [{ host_name: 'core-01' }],
      }),
    );

    // Keyboard triage on EventConsolePage: j -> Enter inspects core-01, r rechecks core-01
    fireEvent.keyDown(window, { key: 'j' });
    fireEvent.keyDown(window, { key: 'Enter' });
    expect(screen.getByTestId('where')).toHaveTextContent('/events?inspect=object?host=core-01');

    const prevRecheckCount = recheckSpy.mock.calls.length;
    fireEvent.keyDown(window, { key: 'r' });
    await waitFor(() => {
      expect(recheckSpy.mock.calls.length).toBe(prevRecheckCount + 1);
    });
  });
});

describe('StateAge heat cue & ShortcutsModal triage docs', () => {
  it('preserves exact text on StateAge while exposing freshness age-heat cues', () => {
    const fresh = new Date(Date.now() - 4 * 60_000 - 5_000).toISOString();
    const recent = new Date(Date.now() - 135 * 60_000 - 5_000).toISOString();
    const chronic = new Date(Date.now() - 48 * 60 * 60_000 - 5_000).toISOString();

    render(
      <div>
        <StateAge since={fresh} problem />
        <StateAge since={recent} />
        <StateAge since={chronic} problem />
      </div>,
    );

    expect(screen.getByText('for 4m')).toHaveAttribute('data-age-heat', 'fresh');
    expect(screen.getByText('for 2h 15m')).toHaveAttribute('data-age-heat', 'recent');
    expect(screen.getByText('for 2d 0h')).toHaveAttribute('data-age-heat', 'chronic');
  });

  it('documents Command Palette prefixes and Incident Triage shortcuts in ShortcutsModal', () => {
    render(<ShortcutsModal open onClose={vi.fn()} />);
    const dialog = screen.getByRole('dialog');
    expect(within(dialog).getByText('Command Palette')).toBeInTheDocument();
    expect(within(dialog).getByText('Incident Triage')).toBeInTheDocument();
    expect(within(dialog).getByText('Acknowledge active item')).toBeInTheDocument();
  });
});
