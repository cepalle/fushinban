// SPDX-License-Identifier: AGPL-3.0-or-later

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { api } from '../../api/client';
import type { AuthUser, Downtime } from '../../api/types';
import { DowntimesPage } from '../../pages/DowntimesPage';
import { DowntimeTimelineBar } from './DowntimeTimelineBar';

const admin: AuthUser = { id: 1, username: 'admin', display_name: 'Admin', role: 'admin' };

const NOW_ISO = new Date().toISOString();
const nowMs = Date.parse(NOW_ISO);

function relIso(offsetHours: number): string {
  return new Date(nowMs + offsetHours * 3600 * 1000).toISOString();
}

const sampleDowntimes: Downtime[] = [
  {
    id: 'dt-active',
    object_type: 'host',
    host_name: 'web-01',
    author: 'alice',
    comment: 'Rolling upgrade',
    start_time: relIso(-1),
    end_time: relIso(3),
    active: true,
    cancelled: false,
  },
  {
    id: 'dt-sched',
    object_type: 'service',
    host_name: 'db-01',
    service_desc: 'PostgreSQL',
    author: 'bob',
    comment: 'Schema migration',
    start_time: relIso(5),
    end_time: relIso(8),
    active: false,
    cancelled: false,
  },
  {
    id: 'dt-cancelled',
    object_type: 'host',
    host_name: 'edge-01',
    author: 'carol',
    comment: 'Aborted window',
    start_time: relIso(1),
    end_time: relIso(2),
    active: false,
    cancelled: true,
  },
];

function renderDowntimesPage() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={['/downtimes']}>
        <DowntimesPage user={admin} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => vi.restoreAllMocks());

describe('DowntimeTimelineBar', () => {
  it('renders responsive HTML Gantt bars with Now marker, toggles 24h/7d, preserves readable min-width, shows actual 7d minutes, and shows hover/focus tooltip', () => {
    const onChangeWindow = vi.fn();
    const oddMinuteNow = new Date(2027, 0, 2, 12, 37, 0).getTime();
    const { rerender } = render(
      <DowntimeTimelineBar
        downtimes={sampleDowntimes}
        nowMs={nowMs}
        windowId="24h"
        onChangeWindow={onChangeWindow}
      />,
    );

    const track = screen.getByTestId('downtime-timeline-track');
    expect(track.className).toContain('min-w-[640px]');
    expect(screen.getByTestId('downtime-timeline-scroll').className).toContain('overflow-x-auto');
    expect(screen.getByTestId('timeline-now-marker')).toBeInTheDocument();

    const bar = screen.getByTestId('timeline-bar-dt-active');
    fireEvent.mouseEnter(bar);
    const tooltip = screen.getByTestId('timeline-bar-tooltip');
    expect(tooltip).toHaveTextContent('web-01');
    expect(tooltip).toHaveTextContent('Rolling upgrade');

    fireEvent.mouseLeave(bar);
    expect(screen.queryByTestId('timeline-bar-tooltip')).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: '7d' }));
    expect(onChangeWindow).toHaveBeenCalledWith('7d');

    // L4: 7d ticks show actual :37 minutes instead of hardcoded :00
    rerender(
      <DowntimeTimelineBar
        downtimes={[]}
        nowMs={oddMinuteNow}
        windowId="7d"
        onChangeWindow={onChangeWindow}
      />,
    );
    expect(screen.getByTestId('timeline-tick-0').textContent).toContain(':37');
  });

  it('caps collapsed overlapping lanes to 6 with expandable toggle and max-h-64 scrollable viewport (M13)', () => {
    const manyOverlapping: Downtime[] = Array.from({ length: 60 }, (_, idx) => ({
      id: `dt-ov-${idx}`,
      object_type: 'host',
      host_name: `worker-${String(idx).padStart(2, '0')}`,
      author: 'ops',
      comment: 'Fleet maintenance',
      start_time: relIso(0),
      end_time: relIso(4),
      active: true,
      cancelled: false,
    }));

    render(
      <DowntimeTimelineBar
        downtimes={manyOverlapping}
        nowMs={nowMs}
        windowId="24h"
        onChangeWindow={vi.fn()}
      />,
    );

    expect(screen.getByTestId('downtime-timeline-lanes').className).toContain('max-h-64');
    expect(screen.getByTestId('downtime-timeline-lanes').className).toContain('overflow-y-auto');
    expect(screen.getAllByTestId(/^timeline-bar-dt-ov-/)).toHaveLength(6);

    const toggle = screen.getByTestId('timeline-expand-toggle');
    expect(toggle).toHaveTextContent('Show 54 more overlapping');

    fireEvent.click(toggle);
    expect(screen.getAllByTestId(/^timeline-bar-dt-ov-/)).toHaveLength(60);
    expect(toggle).toHaveTextContent('Show fewer lanes');

    fireEvent.click(toggle);
    expect(screen.getAllByTestId(/^timeline-bar-dt-ov-/)).toHaveLength(6);
  });
});

describe('DowntimesPage Cycle 4 upgrades', () => {
  it('excludes ended downtimes from cancellable selection (M12), confirms bulk actions via ModalDialog (M11), and supports debounced server search beyond 100 hosts (M17)', async () => {
    const endedDowntime: Downtime = {
      id: 'dt-ended',
      object_type: 'host',
      host_name: 'old-host-01',
      author: 'dave',
      comment: 'Completed patch',
      start_time: relIso(-5),
      end_time: relIso(-2),
      active: false,
      cancelled: false,
    };

    vi.spyOn(api, 'listDowntimes').mockResolvedValue([...sampleDowntimes, endedDowntime]);
    vi.spyOn(api, 'listComments').mockResolvedValue([
      {
        id: 'cmt-1',
        object_type: 'host',
        host_name: 'web-01',
        author: 'alice',
        content: 'Investigating spike',
        persistent: false,
        created_at: relIso(-1),
      },
    ]);
    vi.spyOn(api, 'listAcknowledgements').mockResolvedValue([
      {
        id: 'ack-1',
        object_type: 'service',
        host_name: 'web-01',
        service_desc: 'HTTP',
        author: 'alice',
        comment: 'Investigating',
        sticky: true,
        persistent: true,
        notify: false,
        active: true,
        created_at: relIso(-1),
        expires_at: relIso(2),
      },
    ]);

    const makeHost = (name: string) => ({
      name,
      alias: name,
      address: '10.0.0.5',
      realm: 'EU',
      state: 0 as const,
      state_type: 1 as const,
      attempt: 1,
      max_attempts: 3,
      output: 'OK',
      acknowledged: false,
      in_downtime: false,
      flapping: false,
      active_checks_enabled: true,
      passive_checks_enabled: true,
      notifications_enabled: true,
      business_impact: 2,
      effective_business_impact: 2,
      is_problem: false,
      is_impact: false,
      latency_ms: 1,
      execution_time_ms: 2,
      percent_state_change: 0,
      updated_at: NOW_ISO,
    });

    const hostsSpy = vi.spyOn(api, 'hostsPage').mockImplementation((params) => {
      if (params?.q && 'zz-host-149'.includes(params.q)) {
        return Promise.resolve({ items: [makeHost('zz-host-149')], total: 1, limit: 100 });
      }
      return Promise.resolve({
        items: [makeHost('app-01'), makeHost('app-02')],
        total: 150,
        limit: 100,
      });
    });
    const servicesSpy = vi.spyOn(api, 'servicesPage').mockImplementation((params) => {
      if (params?.host === 'zz-host-149' && params.q?.includes('custom-svc')) {
        return Promise.resolve({
          items: [
            {
              host_name: 'zz-host-149',
              description: 'custom-svc-149',
              display_name: 'custom-svc-149',
              realm: 'EU',
              state: 0 as const,
              state_type: 1 as const,
              attempt: 1,
              max_attempts: 3,
              output: 'OK',
              acknowledged: false,
              in_downtime: false,
              flapping: false,
              active_checks_enabled: true,
              passive_checks_enabled: true,
              notifications_enabled: true,
              business_impact: 2,
              effective_business_impact: 2,
              is_problem: false,
              is_impact: false,
              is_bp_rule: false,
              latency_ms: 1,
              execution_time_ms: 2,
              percent_state_change: 0,
              updated_at: NOW_ISO,
            },
          ],
          total: 1,
          limit: 100,
        });
      }
      return Promise.resolve({ items: [], total: 0, limit: 100 });
    });

    const scheduleSpy = vi.spyOn(api, 'scheduleDowntime').mockResolvedValue({ ok: true });
    const cancelSpy = vi.spyOn(api, 'cancelDowntime').mockResolvedValue({ ok: true });
    const deleteCommentSpy = vi.spyOn(api, 'deleteComment').mockResolvedValue({ ok: true });
    const removeAckSpy = vi.spyOn(api, 'removeAck').mockResolvedValue({ ok: true });

    renderDowntimesPage();

    // Summary status count pills + Gantt timeline render
    await screen.findByText('Rolling upgrade');
    expect(screen.getByTestId('downtime-timeline')).toBeInTheDocument();
    const filterGroup = screen.getByRole('group', { name: 'Downtime status filter' });
    expect(within(filterGroup).getByRole('button', { name: /All\s*4/ })).toBeInTheDocument();
    expect(within(filterGroup).getByRole('button', { name: /Active\s*1/ })).toBeInTheDocument();
    expect(within(filterGroup).getByRole('button', { name: /Scheduled\s*1/ })).toBeInTheDocument();
    expect(within(filterGroup).getByRole('button', { name: /Ended\s*1/ })).toBeInTheDocument();
    expect(within(filterGroup).getByRole('button', { name: /Cancelled\s*1/ })).toBeInTheDocument();

    // M12: Ended downtime has no checkbox and no Cancel button, and Select All selects only 2 of 4
    expect(screen.queryByLabelText('Select downtime for old-host-01')).not.toBeInTheDocument();
    const endedRow = screen.getByText('Completed patch').closest('tr');
    expect(endedRow && within(endedRow).queryByRole('button', { name: 'Cancel' })).toBeNull();

    fireEvent.click(screen.getByLabelText('Select all cancellable downtimes'));
    expect(screen.getByText('2 downtime(s) selected')).toBeInTheDocument();

    // M11: Bulk Cancel Downtimes opens confirmation dialog with exact count; Cancel aborts
    fireEvent.click(screen.getByRole('button', { name: 'Bulk Cancel' }));
    const dtConfirm = screen.getByRole('dialog');
    expect(dtConfirm).toHaveTextContent('Confirm Bulk Cancel Downtimes');
    expect(dtConfirm).toHaveTextContent('Cancel 2 selected downtime(s)?');
    fireEvent.click(within(dtConfirm).getByRole('button', { name: 'Cancel' }));
    expect(cancelSpy).not.toHaveBeenCalled();

    // Confirming executes the 2 cancellations
    fireEvent.click(screen.getByRole('button', { name: 'Bulk Cancel' }));
    const dtConfirm2 = screen.getByRole('dialog');
    fireEvent.click(within(dtConfirm2).getByRole('button', { name: 'Cancel 2 downtime(s)' }));
    await waitFor(() => {
      expect(cancelSpy).toHaveBeenCalledTimes(2);
    });

    // M17: Direct + Schedule Downtime modal finds host beyond first 100 via debounced server search
    fireEvent.click(screen.getByRole('button', { name: 'Schedule Downtime' }));
    const dialog = screen.getByRole('dialog');
    const hostCombo = await within(dialog).findByRole('combobox', { name: 'Target host' });
    fireEvent.focus(hostCombo);
    fireEvent.change(hostCombo, { target: { value: 'zz-host-149' } });

    await waitFor(() =>
      expect(hostsSpy).toHaveBeenCalledWith(expect.objectContaining({ q: 'zz-host-149', limit: 100 })),
    );
    const zzOpt = await within(dialog).findByRole('option', { name: 'zz-host-149' });
    fireEvent.click(zzOpt);
    expect(hostCombo).not.toHaveAttribute('aria-invalid', 'true');
    expect(hostCombo).not.toHaveAttribute('title', expect.stringContaining('not in the configuration'));

    // Also test debounced server search for services on zz-host-149
    fireEvent.click(within(dialog).getByRole('button', { name: 'Service' }));
    const svcCombo = within(dialog).getByRole('combobox', { name: 'Target service' });
    fireEvent.focus(svcCombo);
    fireEvent.change(svcCombo, { target: { value: 'custom-svc' } });
    await waitFor(() =>
      expect(servicesSpy).toHaveBeenCalledWith(
        expect.objectContaining({ host: 'zz-host-149', q: 'custom-svc', limit: 100 }),
      ),
    );
    fireEvent.click(await within(dialog).findByRole('option', { name: 'custom-svc-149' }));

    fireEvent.change(within(dialog).getByLabelText('Note'), { target: { value: 'OS patch' } });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Submit' }));
    await waitFor(() =>
      expect(scheduleSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          object_type: 'service',
          host_name: 'zz-host-149',
          service_desc: 'custom-svc-149',
          comment: 'OS patch',
        }),
      ),
    );

    // M11: Comments tab confirmation modal before Bulk Remove
    fireEvent.click(screen.getByRole('tab', { name: 'Comments' }));
    await screen.findByText('Investigating spike');
    fireEvent.click(screen.getByLabelText('Select all visible comments'));
    fireEvent.click(screen.getByRole('button', { name: 'Bulk Remove' }));
    const cmtConfirm = screen.getByRole('dialog');
    expect(cmtConfirm).toHaveTextContent('Confirm Bulk Remove Comments');
    expect(cmtConfirm).toHaveTextContent('Permanently delete 1 selected comment(s)?');
    expect(deleteCommentSpy).not.toHaveBeenCalled();
    fireEvent.click(within(cmtConfirm).getByRole('button', { name: 'Remove 1 comment(s)' }));
    await waitFor(() => expect(deleteCommentSpy).toHaveBeenCalledWith('cmt-1', 'web-01'));

    // M11: Acknowledgements tab confirmation modal + Sticky/Persistent/Expires in pills
    fireEvent.click(screen.getByRole('tab', { name: 'Acknowledgements' }));
    await screen.findByText('Investigating');
    expect(screen.getByText('Sticky')).toBeInTheDocument();
    expect(screen.getByText('Persistent')).toBeInTheDocument();
    expect(screen.getByText(/Expires in/)).toBeInTheDocument();

    fireEvent.click(screen.getByLabelText('Select all visible acknowledgements'));
    fireEvent.click(screen.getByRole('button', { name: 'Bulk Remove' }));
    const ackConfirm = screen.getByRole('dialog');
    expect(ackConfirm).toHaveTextContent('Confirm Bulk Remove Acknowledgements');
    expect(ackConfirm).toHaveTextContent('Remove 1 selected acknowledgement(s)?');
    expect(removeAckSpy).not.toHaveBeenCalled();
    fireEvent.click(within(ackConfirm).getByRole('button', { name: 'Remove 1 acknowledgement(s)' }));
    await waitFor(() =>
      expect(removeAckSpy).toHaveBeenCalledWith('service', 'web-01', 'HTTP'),
    );
  });
});
