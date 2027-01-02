// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { enterpriseApi } from '../api/enterprise';
import { ApiError, api } from '../api/client';
import { exploreApi } from '../api/explore';
import type { AuthUser } from '../api/types';
import { DiagnosisCard } from '../components/diagnosis/DiagnosisCard';
import { InspectorPanel } from '../components/inspector/InspectorPanel';
import { EventConsolePage } from '../pages/EventConsolePage';
import { ExplorerPage } from '../pages/ExplorerPage';
import { ProblemsPage } from '../pages/ProblemsPage';
import {
  diagnosisOf,
  exploreNode,
  exploreObject,
  exploreResponse,
  problem,
  problemGroup,
  problemGroups,
} from './exploreFixtures';

const operator: AuthUser = { id: 1, username: 'bob', role: 'operator', display_name: 'Bob' };
const viewer: AuthUser = { ...operator, role: 'viewer' };

const Where: React.FC = () => {
  const { pathname, search } = useLocation();
  return <output data-testid="where">{pathname + decodeURIComponent(search)}</output>;
};
const where = () => screen.getByTestId('where').textContent;

function renderAt(page: React.ReactNode, path: string, user = operator) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[path]}>
        <Where />
        {page}
        <InspectorPanel user={user} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => vi.restoreAllMocks());

describe('Explorer', () => {
  it('goes from realms to groups with a click, keeping the way back in the address', async () => {
    const explore = vi.spyOn(exploreApi, 'explore').mockImplementation(({ groupBy }) =>
      Promise.resolve(
        groupBy === 'realm'
          ? exploreResponse('realm', [exploreNode('Paris', { unhandled: 1, unhandled_critical: 1 }), exploreNode('Lyon')])
          : exploreResponse(groupBy, [exploreNode('role-db')]),
      ),
    );
    renderAt(<ExplorerPage user={operator} />, '/explore?by=realm');
    expect(await screen.findByText('1 to handle')).toBeInTheDocument();
    expect(screen.getByText('0 / 83,700')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('link', { name: 'Paris' }));
    expect(where()).toBe('/explore?realm=Paris');
    expect(await screen.findByRole('link', { name: 'role-db' })).toBeInTheDocument();
    expect(explore).toHaveBeenLastCalledWith(expect.objectContaining({ groupBy: 'hostgroup', selection: { realm: 'Paris' } }));

    fireEvent.click(within(screen.getByRole('navigation', { name: 'Where you are' })).getByRole('link', { name: 'Whole installation' }));
    expect(where()).toBe('/explore');
  });

  it('asks the server for one page at a time, whatever the number of hosts', async () => {
    const explore = vi.spyOn(exploreApi, 'explore').mockResolvedValue(
      exploreResponse('host', [exploreNode('db-1', { object: exploreObject('db-1') })], { total: 6135, limit: 500 }),
    );
    renderAt(<ExplorerPage user={operator} />, '/explore?by=host');
    fireEvent.click(await screen.findByRole('button', { name: 'Next page' }));
    await waitFor(() => expect(explore).toHaveBeenLastCalledWith(expect.objectContaining({ limit: 500, offset: 500 })));
  });

  it('never shows an installation it could not read as one that is well', async () => {
    vi.spyOn(exploreApi, 'explore').mockRejectedValue(new ApiError(503, 'Broker unavailable'));
    renderAt(<ExplorerPage user={operator} />, '/explore');
    expect(await screen.findByRole('alert')).toHaveTextContent('Broker unavailable');
    expect(screen.queryByText('All well')).not.toBeInTheDocument();
  });
});

describe('Root problems', () => {
  it('puts thousands of problems in a few lines, and answers all of one with one command', async () => {
    vi.spyOn(exploreApi, 'problemGroups').mockImplementation(({ groupBy, symptom }) =>
      Promise.resolve(
        groupBy === 'hostgroup'
          ? problemGroups([])
          : problemGroups(
              symptom
                ? [problemGroup('00ab', { total: 1200, unhandled: 1200 })]
                : [problemGroup('00ab', { total: 1200, unhandled: 1200 }), problemGroup('00cd', { service_desc: 'CPU', total: 1, unhandled: 1, hosts: 1 })],
            ),
      ),
    );
    vi.spyOn(exploreApi, 'problems').mockResolvedValue({ items: [problem('db-1', 'Disk /')], total: 1200, limit: 50 });
    const command = vi
      .spyOn(exploreApi, 'command')
      .mockResolvedValue({ matched: 1200, succeeded: 1200, failed: 0, skipped: 0, errors: [] });

    renderAt(<ProblemsPage user={operator} />, '/problems?realm=Paris');
    expect(await screen.findByTestId('problem-groups-summary')).toHaveTextContent('1,201 problems in 2 groups, 1,201 to handle');

    fireEvent.click(screen.getByRole('link', { name: /Disk \// }));
    const panel = await screen.findByTestId('inspector');
    expect(where()).toContain('inspect=symptom?key=00ab&realm=Paris');
    expect(await within(panel).findByText('1,200 problems with the same symptom')).toBeInTheDocument();

    fireEvent.click(within(panel).getByRole('button', { name: 'Acknowledge them all' }));
    const dialog = screen.getByRole('dialog');
    fireEvent.change(within(dialog).getByRole('textbox'), { target: { value: 'disks ordered' } });
    fireEvent.click(within(dialog).getByRole('button', { name: /^Apply to/ }));
    await waitFor(() =>
      expect(command).toHaveBeenCalledWith(
        { selection: { realm: 'Paris' }, symptom: '00ab' },
        expect.objectContaining({ action: 'acknowledge', comment: 'disks ordered' }),
      ),
    );
    expect(command).toHaveBeenCalledTimes(1);
  });

  it('opens the object itself when nothing else has its symptom', async () => {
    vi.spyOn(exploreApi, 'problemGroups').mockResolvedValue(
      problemGroups([problemGroup('00cd', { service_desc: 'CPU', total: 1, unhandled: 1, hosts: 1, samples: [{ host_name: 'db-9', service_desc: 'CPU' }] })]),
    );
    renderAt(<ProblemsPage user={operator} />, '/problems');
    expect(await screen.findByRole('link', { name: /db-9/ })).toHaveAttribute('href', expect.stringContaining('object'));
  });
});

describe('The details of an object', () => {
  const broken = diagnosisOf('db-1', 'Disk /', {
    findings: [{ code: 'caused_by', level: 'cause', state: 'DOWN', object: { host_name: 'sw-1' } }],
    chain: [exploreObject('sw-1'), exploreObject('db-1', 'Disk /')],
    similar: {
      total: 1200,
      items: [exploreObject('db-2', 'Disk /')],
      symptom: '00ab',
      common: { realms: [], host_groups: [], service_groups: [] },
    },
  });

  it('go from a symptom to its cause without leaving the page', async () => {
    const diagnosis = vi
      .spyOn(exploreApi, 'diagnosis')
      .mockImplementation((host) => Promise.resolve(host === 'db-1' ? broken : diagnosisOf(host)));
    vi.spyOn(exploreApi, 'explore').mockResolvedValue(exploreResponse('service', []));
    renderAt(<p>the page</p>, '/hosts?q=db&inspect=object%3Fhost%3Ddb-1%26service%3DDisk%2B%252F');
    const panel = screen.getByTestId('inspector');
    const findings = await within(panel).findByTestId('diagnosis-findings');
    expect(findings).toHaveTextContent('sw-1 is DOWN, and brings this one down: repair it first.');
    expect(diagnosis).toHaveBeenCalledWith('db-1', 'Disk /');

    fireEvent.click(within(findings).getByRole('link', { name: 'sw-1' }));
    expect(await within(panel).findByRole('heading', { level: 2, name: 'sw-1' })).toBeInTheDocument();
    expect(where()).toContain('/hosts?q=db&inspect=object?host=sw-1');
    expect(screen.getByText('the page')).toBeInTheDocument();

    fireEvent.click(within(panel).getByRole('button', { name: 'Close the details' }));
    expect(where()).toBe('/hosts?q=db');
    expect(screen.queryByTestId('inspector')).not.toBeInTheDocument();
  });

  it('close with Escape, and offer no command to those who only look', async () => {
    vi.spyOn(exploreApi, 'diagnosis').mockResolvedValue(broken);
    renderAt(null, '/hosts?inspect=object%3Fhost%3Ddb-1%26service%3DDisk%2B%252F', viewer);
    expect(await screen.findByRole('link', { name: 'Full page' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Acknowledge' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Check now' })).not.toBeInTheDocument();
    fireEvent.keyDown(window, { key: 'Escape' });
    expect(screen.queryByTestId('inspector')).not.toBeInTheDocument();
  });

  it('say so when the cause could not be looked for', async () => {
    vi.spyOn(exploreApi, 'diagnosis').mockRejectedValue(new ApiError(500, 'store down'));
    renderAt(<DiagnosisCard host="db-1" />, '/hosts/db-1');
    expect(await screen.findByRole('alert')).toHaveTextContent('store down');
  });

  it('take no room on the page of an object that is well', async () => {
    const diagnosis = vi.spyOn(exploreApi, 'diagnosis').mockResolvedValue(diagnosisOf('db-1', undefined, { healthy: true }));
    renderAt(<DiagnosisCard host="db-1" />, '/hosts/db-1');
    await waitFor(() => expect(screen.queryByRole('region', { name: 'Diagnosis' })).not.toBeInTheDocument());
    expect(diagnosis).toHaveBeenCalledTimes(1);
  });
});

describe('Event console', () => {
  it('keeps to the place a dashboard sends it, and opens the details of an event', async () => {
    const events = vi.spyOn(enterpriseApi, 'events').mockResolvedValue({
      total: 1,
      open_problems_count: 0,
      events: [
        {
          id: 'e1',
          kind: 'state_change',
          object_type: 'service',
          host_name: 'db-1',
          service_desc: 'CPU',
          state: 'CRITICAL',
          message: 'load 40',
          occurred_at: '2027-01-01T10:00:00Z',
        },
      ],
    });
    vi.spyOn(exploreApi, 'diagnosis').mockResolvedValue(diagnosisOf('db-1', 'CPU'));
    vi.spyOn(api, 'perfdata').mockResolvedValue({ metrics: [], points: [] });
    renderAt(<EventConsolePage user={operator} />, '/events?realm=Paris&hostgroup=role-db&kind=state_change');
    fireEvent.click(await screen.findByRole('link', { name: 'db-1 / CPU' }));
    expect(events).toHaveBeenCalledWith(
      expect.objectContaining({ kind: 'state_change', q: undefined, selection: { realm: 'Paris', hostgroup: 'role-db' } }),
    );
    expect(await screen.findByTestId('inspector')).toBeInTheDocument();
    expect(where()).toContain('realm=Paris');
  });
});
