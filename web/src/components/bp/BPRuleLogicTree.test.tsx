// SPDX-License-Identifier: AGPL-3.0-or-later

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { api } from '../../api/client';
import { enterpriseApi } from '../../api/enterprise';
import type { AuthUser, ServiceStatus } from '../../api/types';
import { BusinessIndicatorsPage } from '../../pages/BusinessIndicatorsPage';

const admin: AuthUser = { id: 1, username: 'admin', display_name: 'Admin', role: 'admin' };

const bpSvc: ServiceStatus = {
  host_name: 'business-services',
  description: 'Checkout-Cluster',
  display_name: 'Checkout-Cluster',
  realm: 'EU',
  attempt: 1,
  max_attempts: 3,
  active_checks_enabled: true,
  passive_checks_enabled: true,
  notifications_enabled: true,
  latency_ms: 1,
  execution_time_ms: 4,
  percent_state_change: 0,
  updated_at: '2027-01-02T10:00:00Z',
  state: 0,
  state_type: 1,
  output: 'OK - quorum met',
  acknowledged: false,
  in_downtime: false,
  flapping: false,
  is_problem: false,
  is_impact: false,
  business_impact: 5,
  effective_business_impact: 5,
  bp_rule: '(web-01,HTTP | web-02,HTTP) & db-01,PostgreSQL',
};

function renderPage() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={['/business-indicators']}>
        <BusinessIndicatorsPage user={admin} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => vi.restoreAllMocks());

describe('BusinessIndicatorsPage — Visual BP Logic Tree, What-If Simulator, Ref Inserter & Edit/Simulate', () => {
  it('loads an active BP rule via Edit / Simulate, renders Logic Tree with InspectLinks, and simulates What-If outages live', async () => {
    vi.spyOn(api, 'servicesPage').mockResolvedValue({ items: [bpSvc], total: 1, limit: 100 });
    const previewSpy = vi.spyOn(enterpriseApi, 'previewBPRule').mockResolvedValue({
      normalized: '(web-01,HTTP | web-02,HTTP) & db-01,PostgreSQL',
      state: 'OK',
      explanation: 'AND(OR(web-01,HTTP=OK | web-02,HTTP=CRITICAL)=OK & db-01,PostgreSQL=OK)=OK',
      dependencies: [
        { host_name: 'web-01', service_desc: 'HTTP', state: 'OK' },
        { host_name: 'web-02', service_desc: 'HTTP', state: 'CRITICAL' },
        { host_name: 'db-01', service_desc: 'PostgreSQL', state: 'OK' },
      ],
      generated_cfg: 'define service {\n  bp_rule (web-01,HTTP | web-02,HTTP) & db-01,PostgreSQL\n}',
    });

    renderPage();

    // Click Edit / Simulate on active BP row
    fireEvent.click(await screen.findByRole('button', { name: 'Edit / Simulate' }));

    await waitFor(() =>
      expect(previewSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          host_name: 'business-services',
          service_description: 'Checkout-Cluster',
          expression: '(web-01,HTTP | web-02,HTTP) & db-01,PostgreSQL',
        }),
      ),
    );

    // Visual Logic Tree renders with clickable InspectLink leaves and live OK root state
    expect(await screen.findByTestId('bp-rule-logic-tree')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'web-01 / HTTP' })).toHaveAttribute(
      'href',
      expect.stringContaining('inspect=object'),
    );
    expect(screen.getByTestId('bp-tree-root-state')).toHaveTextContent('OK');

    // Click What-If simulation toggle on web-01 / HTTP -> cycles LIVE -> CRITICAL -> breaks OR failover -> root becomes CRITICAL!
    const simToggle = screen.getByRole('button', { name: 'Simulate state for web-01 / HTTP' });
    fireEvent.click(simToggle);

    expect(screen.getByTestId('bp-simulated-badge')).toHaveTextContent('Simulated (1)');
    expect(screen.getByTestId('bp-tree-root-state')).toHaveTextContent('CRITICAL');

    // Click again -> WARNING -> root becomes WARNING
    fireEvent.click(simToggle);
    expect(screen.getByTestId('bp-tree-root-state')).toHaveTextContent('WARNING');

    // Reset simulation restores live OK state
    fireEvent.click(screen.getByRole('button', { name: 'Reset simulation' }));
    expect(screen.queryByTestId('bp-simulated-badge')).not.toBeInTheDocument();
    expect(screen.getByTestId('bp-tree-root-state')).toHaveTextContent('OK');
  });

  it('inserts a host,service reference at cursor via the searchable ref inserter', async () => {
    vi.spyOn(api, 'servicesPage').mockImplementation((params) => {
      if (params?.bp_only) return Promise.resolve({ items: [], total: 0, limit: 100 });
      return Promise.resolve({
        items: [{ ...bpSvc, host_name: 'cache-01', description: 'Redis', bp_rule: undefined }],
        total: 1,
        limit: 20,
      });
    });
    vi.spyOn(api, 'hostsPage').mockResolvedValue({ items: [], total: 0, limit: 10 });

    renderPage();

    const textarea = screen.getByLabelText('Expression (bp_rule)');
    fireEvent.change(textarea, { target: { value: 'web-01,HTTP &' } });

    fireEvent.click(screen.getByRole('button', { name: 'Insert host / service ref' }));
    const refButton = await screen.findByRole('button', { name: /cache-01,Redis/ });
    fireEvent.click(refButton);

    expect(textarea).toHaveValue('web-01,HTTP & cache-01,Redis');
  });

  it('preserves raw previewedExpression for tree + Stage to Draft, binds previewedHost (L5), and uses resolved_refs (H6-ui, H7-ui)', async () => {
    vi.spyOn(api, 'servicesPage').mockResolvedValue({ items: [], total: 0, limit: 100 });
    vi.spyOn(enterpriseApi, 'previewBPRule').mockResolvedValue({
      // Simulate a backend normalized string that dropped parens around nested threshold
      normalized: '50% of: g:web-tier,HTTP & ,SelfCheck',
      state: 'OK',
      explanation: 'OK',
      dependencies: [
        { host_name: 'web-01', service_desc: 'HTTP', state: 'OK' },
        { host_name: 'web-02', service_desc: 'HTTP', state: 'CRITICAL' },
        { host_name: 'app-cluster', service_desc: 'SelfCheck', state: 'OK' },
        { host_name: 'unrelated-host', service_desc: 'HTTP', state: 'CRITICAL' },
      ],
      resolved_refs: {
        'g:web-tier,HTTP': [
          { host_name: 'web-01', service_desc: 'HTTP', state: 'OK' },
          { host_name: 'web-02', service_desc: 'HTTP', state: 'CRITICAL' },
        ],
        ',SelfCheck': [
          { host_name: 'app-cluster', service_desc: 'SelfCheck', state: 'OK' },
        ],
      },
      generated_cfg: 'define service {\n  bp_rule (50% of: g:web-tier,HTTP) & ,SelfCheck\n}',
    });
    const renderSpy = vi.spyOn(enterpriseApi, 'renderConfigBlock').mockResolvedValue({
      path: 'business-indicators.cfg',
      matched: false,
      previous_content: '',
      content: 'define service {}',
      expected_sha256: 'abc',
      diff: '+define service {}',
    });
    vi.spyOn(enterpriseApi, 'createConfigDraft').mockResolvedValue({
      id: 'draft-42',
      title: 'Add Business Indicator',
      author: 'admin',
      status: 'draft',
      changes: [],
      created_at: '2027-01-02T10:00:00Z',
      updated_at: '2027-01-02T10:00:00Z',
    });

    renderPage();

    const hostInput = screen.getByLabelText('Virtual Host');
    const exprInput = screen.getByLabelText('Expression (bp_rule)');
    fireEvent.change(hostInput, { target: { value: 'app-cluster' } });
    fireEvent.change(exprInput, { target: { value: '(50% of: g:web-tier,HTTP) & ,SelfCheck' } });
    fireEvent.click(screen.getByRole('button', { name: 'Evaluate Live Preview' }));

    // Tree renders root AND gate with nested 50% of: threshold (not flattened) and strictly resolved web-01/web-02 (no unrelated-host)
    await screen.findByTestId('bp-rule-logic-tree');
    expect(screen.getByTestId('bp-gate-root')).toHaveAttribute('data-gate-kind', 'and');
    expect(screen.getByText('50% of:')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'web-01 / HTTP' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'web-02 / HTTP' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'unrelated-host / HTTP' })).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'app-cluster / SelfCheck' })).toBeInTheDocument();

    // L5: editing Virtual Host input after preview must NOT rebind the already-previewed tree
    fireEvent.change(hostInput, { target: { value: 'edited-later-host' } });
    expect(screen.getByRole('link', { name: 'app-cluster / SelfCheck' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'edited-later-host / SelfCheck' })).not.toBeInTheDocument();

    // H6-ui: Stage to Draft sends raw previewedExpression rather than corrupted preview.normalized
    fireEvent.click(screen.getByRole('button', { name: 'Stage to Draft' }));
    await waitFor(() => expect(renderSpy).toHaveBeenCalledTimes(1));
    expect(renderSpy.mock.calls[0]?.[0]?.directives?.bp_rule).toBe(
      '(50% of: g:web-tier,HTTP) & ,SelfCheck',
    );
  });
});
