// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api } from '../api/client';
import { exploreApi } from '../api/explore';
import { cancelPendingCommandSettle, queryKeys } from '../api/queryKeys';
import type { AuthUser } from '../api/types';
import { DiagnosisCard } from '../components/diagnosis/DiagnosisCard';
import { InspectorPanel } from '../components/inspector/InspectorPanel';
import {
  diagnosisOf,
  exploreNode,
  exploreObject,
  exploreResponse,
  problem,
  problemGroup,
  problemGroups,
} from './exploreFixtures';

const operator: AuthUser = { id: 1, username: 'alice', role: 'operator', display_name: 'Alice' };
const viewer: AuthUser = { id: 2, username: 'bob', role: 'viewer', display_name: 'Bob' };

const Where: React.FC = () => {
  const { pathname, search } = useLocation();
  return <output data-testid="where">{pathname + decodeURIComponent(search)}</output>;
};

function renderWithInspector(path: string, user = operator, page?: React.ReactNode) {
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

function mockClipboard() {
  const writeText = vi.fn<(text: string) => Promise<void>>().mockResolvedValue(undefined);
  Object.defineProperty(navigator, 'clipboard', {
    configurable: true,
    value: { writeText },
  });
  return writeText;
}

afterEach(() => {
  cancelPendingCommandSettle();
  vi.restoreAllMocks();
});

describe('IncidentBriefMenu across Object, Symptom, Group Inspectors & DiagnosisCard', () => {
  it('supports Copy Markdown, Copy Plain Text, and Download Postmortem (.md) in ObjectInspector', async () => {
    const writeText = mockClipboard();
    const downloadedBlobs: Blob[] = [];
    const downloadedNames: string[] = [];
    const createObjectURL = vi.fn((blob: Blob) => {
      downloadedBlobs.push(blob);
      return 'blob:postmortem-object';
    });
    const revokeObjectURL = vi.fn();
    Object.defineProperty(URL, 'createObjectURL', { configurable: true, value: createObjectURL });
    Object.defineProperty(URL, 'revokeObjectURL', { configurable: true, value: revokeObjectURL });
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (
      this: HTMLAnchorElement,
    ) {
      downloadedNames.push(this.download);
    });

    vi.spyOn(exploreApi, 'diagnosis').mockResolvedValue(
      diagnosisOf('db-01', 'Disk /var', {
        findings: [
          { code: 'caused_by', level: 'cause', state: 'DOWN', object: { host_name: 'san-01' } },
        ],
        chain: [exploreObject('san-01'), exploreObject('db-01', 'Disk /var')],
        impacts: { total: 2, items: [exploreObject('app-01', 'Checkout')] },
        measures: [{ label: 'used', value: 97, unit: '%', warn: 85, crit: 95, level: 'critical' }],
      }),
    );
    vi.spyOn(api, 'perfdata').mockResolvedValue({ metrics: [], points: [] });

    renderWithInspector('/hosts?inspect=object%3Fhost%3Ddb-01%26service%3DDisk%2B%252Fvar');
    const panel = await screen.findByTestId('inspector');

    // Copy Markdown
    fireEvent.click(await within(panel).findByRole('button', { name: 'Export Brief' }));
    fireEvent.click(screen.getByRole('menuitem', { name: /Copy Markdown/i }));
    await waitFor(() => expect(writeText).toHaveBeenCalledTimes(1));
    const mdText = writeText.mock.calls[0]?.[0] ?? '';
    expect(mdText).toContain('# Incident Brief: db-01 / Disk /var');
    expect(mdText).toContain('## Probable Root Cause');
    expect(mdText).toContain('## Dependency Chain');
    expect(mdText).toContain('## Blast Radius');
    expect(mdText).toContain('## Key Metrics');
    expect(await within(panel).findByRole('button', { name: 'Copied!' })).toBeInTheDocument();

    // Copy Plain Text
    fireEvent.click(within(panel).getByRole('button', { name: 'Copied!' }));
    fireEvent.click(screen.getByRole('menuitem', { name: /Copy Plain Text/i }));
    await waitFor(() => expect(writeText).toHaveBeenCalledTimes(2));
    const plainText = writeText.mock.calls[1]?.[0] ?? '';
    expect(plainText).toContain('CRITICAL · db-01 / Disk /var');
    expect(plainText).not.toContain('## ');

    // Download Postmortem (.md)
    fireEvent.click(within(panel).getByRole('button', { name: 'Copied!' }));
    fireEvent.click(screen.getByRole('menuitem', { name: /Download Postmortem \(\.md\)/i }));
    expect(createObjectURL).toHaveBeenCalledTimes(1);
    expect(clickSpy).toHaveBeenCalledTimes(1);
    expect(downloadedNames[0]).toMatch(/^incident-db-01-disk-var-\d{8}-\d{4}z\.md$/);
    expect(downloadedBlobs[0]?.type).toBe('text/markdown;charset=utf-8');
    expect(within(panel).getByRole('button', { name: 'Downloaded!' })).toBeInTheDocument();
  });

  it('exports Symptom Group brief including sample root-cause diagnosis', async () => {
    const writeText = mockClipboard();
    vi.spyOn(exploreApi, 'problemGroups').mockImplementation(({ groupBy }) =>
      Promise.resolve(
        groupBy === 'hostgroup'
          ? problemGroups([problemGroup('role-db', { group_by: 'hostgroup', total: 12, unhandled: 10 })])
          : problemGroups([
              problemGroup('00ab', {
                service_desc: 'Disk /',
                total: 12,
                unhandled: 10,
                acknowledged: 2,
                hosts: 12,
                impacts: 18,
              }),
            ]),
      ),
    );
    vi.spyOn(exploreApi, 'problems').mockResolvedValue({
      items: [problem('db-1', 'Disk /'), problem('db-2', 'Disk /', { acknowledged: true })],
      total: 12,
      limit: 50,
    });
    vi.spyOn(exploreApi, 'diagnosis').mockResolvedValue(
      diagnosisOf('db-1', 'Disk /', {
        findings: [
          { code: 'caused_by', level: 'cause', state: 'DOWN', object: { host_name: 'san-01' } },
        ],
        chain: [exploreObject('san-01'), exploreObject('db-1', 'Disk /')],
      }),
    );

    renderWithInspector('/problems?inspect=symptom%3Fkey%3D00ab%26realm%3DParis');
    const panel = await screen.findByTestId('inspector');

    // Wait for sample diagnosis to load
    await waitFor(() => expect(exploreApi.diagnosis).toHaveBeenCalledWith('db-1', 'Disk /'));

    fireEvent.click(await within(panel).findByRole('button', { name: 'Export Brief' }));
    fireEvent.click(screen.getByRole('menuitem', { name: /Copy Markdown/i }));
    await waitFor(() => expect(writeText).toHaveBeenCalledTimes(1));
    const md = writeText.mock.calls[0]?.[0] ?? '';
    expect(md).toContain('# Symptom Incident Brief: Disk /');
    expect(md).toContain('12 (Unhandled: 10, Handled: 2)');
    expect(md).toContain('## Sample Root-Cause Diagnosis');
    expect(md).toContain('san-01');
  });

  it('exports Scope/Group brief from GroupInspector and DiagnosisCard brief with annotations', async () => {
    const writeText = mockClipboard();
    vi.spyOn(exploreApi, 'explore').mockResolvedValue(
      exploreResponse('host', [exploreNode('db-01', { worst_state: 'DOWN', unhandled: 2, hosts_down: 1 })], {
        summary: exploreNode('role-db', {
          health_pct: 75,
          worst_state: 'CRITICAL',
          hosts_total: 4,
          hosts_down: 1,
          hosts_up: 3,
          services_total: 40,
          services_critical: 4,
          services_warning: 2,
          services_ok: 34,
          unhandled: 5,
          impacts: 9,
        }),
      }),
    );
    vi.spyOn(exploreApi, 'problemGroups').mockResolvedValue(
      problemGroups([problemGroup('00ab', { total: 4, unhandled: 4 })]),
    );

    const groupView = renderWithInspector('/explore?inspect=group%3Frealm%3DParis%26hostgroup%3Drole-db');
    const panel = await screen.findByTestId('inspector');
    fireEvent.click(await within(panel).findByRole('button', { name: 'Export Brief' }));
    fireEvent.click(screen.getByRole('menuitem', { name: /Copy Markdown/i }));
    await waitFor(() => expect(writeText).toHaveBeenCalledTimes(1));
    const groupMd = writeText.mock.calls[0]?.[0] ?? '';
    expect(groupMd).toContain('# Scope Incident Brief: Paris › role-db');
    expect(groupMd).toContain('## Health Breakdown');
    expect(groupMd).toContain('DOWN: 1');
    expect(groupMd).toContain('## Top Problems');
    groupView.unmount();

    // DiagnosisCard picks up cached detail annotations automatically (zero extra fetch)
    vi.spyOn(exploreApi, 'diagnosis').mockResolvedValue(diagnosisOf('web-01', 'HTTP'));
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    qc.setQueryData(queryKeys.service('web-01', 'HTTP'), {
      acknowledgements: [],
      downtimes: [],
      comments: [
        {
          id: 'c-9',
          object_type: 'service',
          host_name: 'web-01',
          service_desc: 'HTTP',
          author: 'alice',
          content: 'Rolling back nginx v2.1',
          persistent: false,
          created_at: '2027-01-01T10:12:00Z',
        },
      ],
    });
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/services/web-01/HTTP']}>
          <DiagnosisCard host="web-01" service="HTTP" />
        </MemoryRouter>
      </QueryClientProvider>,
    );

    fireEvent.click(await screen.findByRole('button', { name: 'Export Brief' }));
    fireEvent.click(screen.getByRole('menuitem', { name: /Copy Markdown/i }));
    await waitFor(() => expect(writeText).toHaveBeenCalledTimes(2));
    expect(writeText.mock.calls[1]?.[0]).toContain('Rolling back nginx v2.1');
  });
});

describe('InspectorPanel Back navigation trail & Copy link', () => {
  it('drills Group -> Symptom -> Host -> Impacted Service with step-by-step Back button and copies deep link', async () => {
    const writeText = mockClipboard();
    vi.spyOn(exploreApi, 'explore').mockImplementation(({ groupBy }) =>
      Promise.resolve(
        groupBy === 'service'
          ? exploreResponse('service', [])
          : exploreResponse(groupBy, [exploreNode('db-01')], {
              summary: exploreNode('Paris', { unhandled: 2, hosts_down: 1 }),
            }),
      ),
    );
    vi.spyOn(exploreApi, 'problemGroups').mockImplementation(({ groupBy }) =>
      Promise.resolve(
        groupBy === 'hostgroup'
          ? problemGroups([])
          : problemGroups([problemGroup('00ab', { service_desc: 'Disk /', total: 2, unhandled: 2 })]),
      ),
    );
    vi.spyOn(exploreApi, 'problems').mockResolvedValue({
      items: [problem('db-01')],
      total: 1,
      limit: 50,
    });
    vi.spyOn(exploreApi, 'diagnosis').mockImplementation((host, service) => {
      if (host === 'db-01' && !service) {
        return Promise.resolve(
          diagnosisOf('db-01', undefined, {
            impacts: { total: 1, items: [exploreObject('app-01', 'Checkout')] },
          }),
        );
      }
      return Promise.resolve(diagnosisOf(host, service));
    });

    renderWithInspector('/explore?inspect=group%3Frealm%3DParis');
    const panel = await screen.findByTestId('inspector');

    // Initial view: no Back button yet
    expect(await within(panel).findByRole('heading', { level: 2, name: 'Paris' })).toBeInTheDocument();
    expect(within(panel).queryByRole('button', { name: /Back/i })).not.toBeInTheDocument();

    // Copy link copies exact deep link URL and shows Copied confirmation
    fireEvent.click(within(panel).getByRole('button', { name: 'Copy link' }));
    await waitFor(() => expect(writeText).toHaveBeenCalledTimes(1));
    expect(writeText.mock.calls[0]?.[0]).toContain('/explore?inspect=group%3Frealm%3DParis');
    expect(await within(panel).findByRole('button', { name: 'Copied' })).toBeInTheDocument();

    // Drill 1: Group -> Symptom
    fireEvent.click(await within(panel).findByRole('link', { name: /Disk \// }));
    expect(await within(panel).findByText('2 problems with the same symptom')).toBeInTheDocument();
    expect(within(panel).getByRole('button', { name: 'Back to Paris' })).toBeInTheDocument();

    // Drill 2: Symptom -> Host
    fireEvent.click(await within(panel).findByRole('link', { name: /db-01/ }));
    expect(await within(panel).findByRole('heading', { level: 2, name: 'db-01' })).toBeInTheDocument();
    expect(within(panel).getByRole('button', { name: 'Back to Same symptom' })).toBeInTheDocument();

    // Drill 3: Host -> Impacted Service
    fireEvent.click(await within(panel).findByRole('link', { name: /app-01 \/ Checkout/ }));
    expect(await within(panel).findByRole('heading', { level: 2, name: 'Checkout' })).toBeInTheDocument();
    expect(within(panel).getByRole('button', { name: 'Back to db-01' })).toBeInTheDocument();

    // Navigate Back: Service -> Host -> Symptom -> Group
    fireEvent.click(within(panel).getByRole('button', { name: 'Back to db-01' }));
    expect(await within(panel).findByRole('heading', { level: 2, name: 'db-01' })).toBeInTheDocument();

    fireEvent.click(within(panel).getByRole('button', { name: 'Back to Same symptom' }));
    expect(await within(panel).findByText('2 problems with the same symptom')).toBeInTheDocument();

    fireEvent.click(within(panel).getByRole('button', { name: 'Back to Paris' }));
    expect(await within(panel).findByRole('heading', { level: 2, name: 'Paris' })).toBeInTheDocument();
    expect(within(panel).queryByRole('button', { name: /Back/i })).not.toBeInTheDocument();
  });
});

describe('ObjectInspector richer actions (Add Comment, Remove Ack, Simulate Alerts) & RBAC', () => {
  it('supports Add Comment, Remove Ack when acknowledged, and Simulate Alerts link for operators', async () => {
    vi.spyOn(exploreApi, 'diagnosis').mockResolvedValue(
      diagnosisOf('db-01', 'Postgres', {
        target: {
          ...diagnosisOf('db-01', 'Postgres').target,
          acknowledged: true,
        },
      }),
    );
    const commentSpy = vi.spyOn(api, 'addComment').mockResolvedValue({ ok: true });
    const removeAckSpy = vi.spyOn(api, 'removeAck').mockResolvedValue({ ok: true });

    renderWithInspector('/hosts?inspect=object%3Fhost%3Ddb-01%26service%3DPostgres', operator);
    const panel = await screen.findByTestId('inspector');

    // Simulate Alerts deep link
    const simLink = await within(panel).findByRole('link', { name: 'Simulate Alerts' });
    expect(simLink).toHaveAttribute('href', '/operations?host=db-01&service=Postgres#notify-diagnostics');

    // Remove Ack
    fireEvent.click(within(panel).getByRole('button', { name: 'Remove Ack' }));
    await waitFor(() => expect(removeAckSpy).toHaveBeenCalledWith('service', 'db-01', 'Postgres'));
    expect(await within(panel).findByRole('status')).toHaveTextContent('Acknowledgement removed.');

    // Add Comment modal
    fireEvent.click(within(panel).getByRole('button', { name: 'Add Comment' }));
    const dialog = screen.getByRole('dialog');
    expect(dialog).toHaveTextContent('Add Operator Comment');
    fireEvent.change(within(dialog).getByLabelText('Comment'), {
      target: { value: 'Failover verified on standby' },
    });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Submit' }));
    await waitFor(() =>
      expect(commentSpy).toHaveBeenCalledWith({
        object_type: 'service',
        host_name: 'db-01',
        service_desc: 'Postgres',
        content: 'Failover verified on standby',
        persistent: false,
      }),
    );
  });

  it('hides Remove Ack when unacknowledged and hides operator actions for viewers', async () => {
    vi.spyOn(exploreApi, 'diagnosis').mockResolvedValue(
      diagnosisOf('db-01', 'Postgres', {
        target: {
          ...diagnosisOf('db-01', 'Postgres').target,
          acknowledged: false,
        },
      }),
    );

    const opView = renderWithInspector('/hosts?inspect=object%3Fhost%3Ddb-01%26service%3DPostgres', operator);
    const opPanel = await screen.findByTestId('inspector');
    expect(await within(opPanel).findByRole('button', { name: 'Add Comment' })).toBeInTheDocument();
    expect(within(opPanel).queryByRole('button', { name: 'Remove Ack' })).not.toBeInTheDocument();
    opView.unmount();

    vi.spyOn(exploreApi, 'diagnosis').mockResolvedValue(
      diagnosisOf('db-01', 'Postgres', {
        target: {
          ...diagnosisOf('db-01', 'Postgres').target,
          acknowledged: true,
        },
      }),
    );
    renderWithInspector('/hosts?inspect=object%3Fhost%3Ddb-01%26service%3DPostgres', viewer);
    const viewerPanel = await screen.findByTestId('inspector');
    expect(await within(viewerPanel).findByRole('link', { name: 'Simulate Alerts' })).toBeInTheDocument();
    expect(within(viewerPanel).getByRole('button', { name: 'Export Brief' })).toBeInTheDocument();
    expect(within(viewerPanel).queryByRole('button', { name: 'Add Comment' })).not.toBeInTheDocument();
    expect(within(viewerPanel).queryByRole('button', { name: 'Remove Ack' })).not.toBeInTheDocument();
  });
});

describe('SymptomInspector Force Recheck All & Quick Snooze All', () => {
  it('dispatches force_check and quick-snooze downtime via exploreApi.command for operators', async () => {
    vi.spyOn(exploreApi, 'problemGroups').mockImplementation(({ groupBy }) =>
      Promise.resolve(
        groupBy === 'hostgroup'
          ? problemGroups([])
          : problemGroups([problemGroup('00ab', { total: 8, unhandled: 8 })]),
      ),
    );
    vi.spyOn(exploreApi, 'problems').mockResolvedValue({
      items: [problem('db-1', 'Disk /')],
      total: 8,
      limit: 50,
    });
    vi.spyOn(exploreApi, 'diagnosis').mockResolvedValue(diagnosisOf('db-1', 'Disk /'));
    const commandSpy = vi
      .spyOn(exploreApi, 'command')
      .mockResolvedValue({ matched: 8, succeeded: 8, failed: 0, skipped: 0, errors: [] });

    renderWithInspector('/problems?inspect=symptom%3Fkey%3D00ab%26realm%3DParis', operator);
    const panel = await screen.findByTestId('inspector');

    // Force Recheck All
    fireEvent.click(await within(panel).findByRole('button', { name: 'Force Recheck All' }));
    await waitFor(() =>
      expect(commandSpy).toHaveBeenCalledWith(
        { selection: { realm: 'Paris' }, symptom: '00ab' },
        { action: 'force_check' },
      ),
    );

    // Quick Snooze All -> 2h calls command with action: 'downtime'
    fireEvent.click(
      within(panel).getByRole('button', { name: 'Quick snooze all problems with this symptom' }),
    );
    fireEvent.click(screen.getByRole('menuitem', { name: /Snooze 2h/i }));
    await waitFor(() => expect(commandSpy).toHaveBeenCalledTimes(2));
    const snoozeCall = commandSpy.mock.calls[1];
    expect(snoozeCall?.[0]).toEqual({ selection: { realm: 'Paris' }, symptom: '00ab' });
    expect(snoozeCall?.[1]).toMatchObject({
      action: 'downtime',
      comment: 'Snoozed for 2h via quick-snooze',
    });
    if (snoozeCall?.[1] && snoozeCall[1].action === 'downtime') {
      const deltaMs = Date.parse(snoozeCall[1].end_time) - Date.parse(snoozeCall[1].start_time);
      expect(deltaMs).toBe(2 * 60 * 60_000);
    }
  });
});

describe('GroupInspector scope-level quick actions & RBAC', () => {
  it('supports Ack Unhandled, Force Recheck, and Downtime Active Problems on compound scopes', async () => {
    vi.spyOn(exploreApi, 'explore').mockResolvedValue(
      exploreResponse('host', [exploreNode('db-01')], {
        summary: exploreNode('role-db', {
          root_problems: 5,
          unhandled: 3,
          handled_problems: 2,
          acknowledged: 2,
        }),
      }),
    );
    vi.spyOn(exploreApi, 'problemGroups').mockResolvedValue(problemGroups([]));
    const commandSpy = vi
      .spyOn(exploreApi, 'command')
      .mockResolvedValue({ matched: 3, succeeded: 3, failed: 0, skipped: 0, errors: [] });

    renderWithInspector('/explore?inspect=group%3Frealm%3DParis%26hostgroup%3Drole-db', operator);
    const panel = await screen.findByTestId('inspector');

    // Force Recheck
    fireEvent.click(await within(panel).findByRole('button', { name: 'Force Recheck' }));
    await waitFor(() =>
      expect(commandSpy).toHaveBeenCalledWith(
        { selection: { realm: 'Paris', hostgroup: 'role-db' } },
        { action: 'force_check' },
      ),
    );

    // Ack Unhandled
    fireEvent.click(within(panel).getByRole('button', { name: 'Ack Unhandled' }));
    const ackDialog = screen.getByRole('dialog');
    fireEvent.change(within(ackDialog).getByRole('textbox'), { target: { value: 'DB maintenance' } });
    fireEvent.click(within(ackDialog).getByRole('button', { name: 'Apply to 3' }));
    await waitFor(() =>
      expect(commandSpy).toHaveBeenCalledWith(
        { selection: { realm: 'Paris', hostgroup: 'role-db' }, unhandled: true },
        expect.objectContaining({ action: 'acknowledge', comment: 'DB maintenance' }),
      ),
    );

    // Compound scope labels downtime action accurately as Downtime Active Problems (5)
    fireEvent.click(within(panel).getByRole('button', { name: 'Downtime Active Problems (5)' }));
    const dtDialog = screen.getByRole('dialog');
    fireEvent.click(within(dtDialog).getByRole('button', { name: 'Apply to 5' }));
    await waitFor(() =>
      expect(commandSpy).toHaveBeenCalledWith(
        { selection: { realm: 'Paris', hostgroup: 'role-db' } },
        expect.objectContaining({ action: 'downtime' }),
      ),
    );
  });

  it('dispatches POST /api/v1/downtimes/group for single hostgroup/servicegroup/realm scopes (even when healthy)', async () => {
    vi.spyOn(exploreApi, 'explore').mockResolvedValue(
      exploreResponse('host', [exploreNode('db-01')], {
        summary: exploreNode('role-db', {
          hosts_total: 4,
          services_total: 12,
          root_problems: 0,
          unhandled: 0,
          handled_problems: 0,
        }),
      }),
    );
    vi.spyOn(exploreApi, 'problemGroups').mockResolvedValue(problemGroups([]));
    const groupDowntimeSpy = vi.spyOn(api, 'scheduleGroupDowntime').mockResolvedValue({
      target_type: 'hostgroup',
      target_name: 'role-db',
      scheduled: 16,
      failed: 0,
      denied: 0,
    });

    const hgView = renderWithInspector('/explore?inspect=group%3Fhostgroup%3Drole-db', operator);
    const panel = await screen.findByTestId('inspector');

    // Enabled even when root_problems === 0 because group downtime covers ALL objects in the hostgroup!
    const dtBtn = await within(panel).findByRole('button', { name: 'Schedule Group Downtime' });
    expect(dtBtn).toBeEnabled();
    fireEvent.click(dtBtn);

    const dialog = screen.getByRole('dialog');
    expect(dialog).toHaveTextContent('16 selected object(s)');
    fireEvent.change(within(dialog).getByRole('textbox'), { target: { value: 'Kernel patching' } });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Apply to 16' }));

    await waitFor(() =>
      expect(groupDowntimeSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          target_type: 'hostgroup',
          target_name: 'role-db',
          include_services: true,
          comment: 'Kernel patching',
        }),
      ),
    );
    expect(await within(panel).findByRole('status')).toHaveTextContent(
      'Scheduled 16 downtime(s) for hostgroup:role-db.',
    );
    hgView.unmount();

    // Servicegroup schedules with include_services: false and counts services_total
    groupDowntimeSpy.mockResolvedValueOnce({
      target_type: 'servicegroup',
      target_name: 'payments',
      scheduled: 12,
      failed: 0,
      denied: 0,
    });
    const sgView = renderWithInspector('/explore?inspect=group%3Fservicegroup%3Dpayments', operator);
    const sgPanel = await screen.findByTestId('inspector');
    fireEvent.click(await within(sgPanel).findByRole('button', { name: 'Schedule Group Downtime' }));
    const sgDialog = screen.getByRole('dialog');
    expect(sgDialog).toHaveTextContent('12 selected service(s)');
    fireEvent.click(within(sgDialog).getByRole('button', { name: 'Apply to 12' }));
    await waitFor(() =>
      expect(groupDowntimeSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          target_type: 'servicegroup',
          target_name: 'payments',
          include_services: false,
        }),
      ),
    );
    sgView.unmount();
  });

  it('hides scope commands on Whole installation and for viewers while keeping Export Brief', async () => {
    vi.spyOn(exploreApi, 'explore').mockResolvedValue(
      exploreResponse('realm', [exploreNode('Paris')], {
        summary: exploreNode('', { root_problems: 4, unhandled: 4 }),
      }),
    );
    vi.spyOn(exploreApi, 'problemGroups').mockResolvedValue(problemGroups([]));

    const wholeView = renderWithInspector('/explore?inspect=group%3F', operator);
    const wholePanel = await screen.findByTestId('inspector');
    expect(await within(wholePanel).findByRole('button', { name: 'Export Brief' })).toBeInTheDocument();
    expect(within(wholePanel).queryByRole('button', { name: 'Ack Unhandled' })).not.toBeInTheDocument();
    wholeView.unmount();

    renderWithInspector('/explore?inspect=group%3Frealm%3DParis', viewer);
    const viewerPanel = await screen.findByTestId('inspector');
    expect(await within(viewerPanel).findByRole('button', { name: 'Export Brief' })).toBeInTheDocument();
    expect(within(viewerPanel).queryByRole('button', { name: 'Ack Unhandled' })).not.toBeInTheDocument();
    expect(within(viewerPanel).queryByRole('button', { name: 'Force Recheck' })).not.toBeInTheDocument();
    expect(
      within(viewerPanel).queryByRole('button', { name: 'Schedule Group Downtime' }),
    ).not.toBeInTheDocument();
  });
});
