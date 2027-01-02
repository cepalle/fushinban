// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { api } from '../api/client';
import type { AuthUser, RecurringDowntime } from '../api/types';
import { DowntimesPage } from '../pages/DowntimesPage';
import { setDateFormat } from '../utils/dateFormat';

const adminUser: AuthUser = {
  id: 1,
  username: 'admin',
  role: 'admin',
  display_name: 'Administrator',
};

const viewerUser: AuthUser = {
  id: 2,
  username: 'viewer',
  role: 'viewer',
  display_name: 'Read Only Viewer',
};

function renderDowntimesPage(user: AuthUser, initialEntry = '/downtimes') {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[initialEntry]}>
        <DowntimesPage user={user} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

function makeSchedule(overrides: Partial<RecurringDowntime> = {}): RecurringDowntime {
  return {
    id: 'rd-1',
    name: 'Weekly DB Patching',
    target_type: 'hostgroup',
    target_name: 'db-servers',
    include_services: true,
    schedule_kind: 'weekly',
    weekdays: [2, 4],
    start_hour: 2,
    start_minute: 0,
    duration_minutes: 120,
    timezone: 'UTC',
    fixed: true,
    comment: 'Kernel and postgres updates',
    author: 'admin',
    enabled: true,
    next_occurrences: ['2028-01-04T02:00:00Z', '2028-01-06T02:00:00Z'],
    created_at: '2027-01-01T00:00:00Z',
    updated_at: '2027-01-01T00:00:00Z',
    ...overrides,
  };
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(status === 204 ? null : JSON.stringify(body), {
    status,
    headers: status === 204 ? {} : { 'Content-Type': 'application/json' },
  });
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  setDateFormat('iso8601');
});

describe('Cycle 6 Track A — Group Downtimes & First-Class Recurring Maintenance Schedules UI', () => {
  it('validates all 6 new API client endpoints against backend OpenAPI contracts', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch');

    fetchMock.mockResolvedValueOnce(
      jsonResponse({
        target_type: 'hostgroup',
        target_name: 'db-servers',
        scheduled: 4,
        failed: 0,
        denied: 1,
      }),
    );
    const groupRes = await api.scheduleGroupDowntime({
      target_type: 'hostgroup',
      target_name: 'db-servers',
      include_services: true,
      propagate: true,
      comment: 'Patch window',
      start_time: '2027-01-05T02:00:00Z',
      end_time: '2027-01-05T04:00:00Z',
    });
    expect(groupRes.scheduled).toBe(4);
    expect(groupRes.denied).toBe(1);
    expect(fetchMock).toHaveBeenLastCalledWith(
      '/api/v1/downtimes/group',
      expect.objectContaining({ method: 'POST' }),
    );

    const sample = makeSchedule();
    fetchMock.mockResolvedValueOnce(jsonResponse([sample]));
    const listed = await api.listRecurringDowntimes();
    expect(listed).toHaveLength(1);
    expect(listed[0]?.id).toBe('rd-1');

    fetchMock.mockResolvedValueOnce(jsonResponse(sample, 201));
    const created = await api.createRecurringDowntime({
      name: sample.name,
      target_type: 'hostgroup',
      target_name: 'db-servers',
      include_services: true,
      schedule_kind: 'weekly',
      weekdays: [2, 4],
      start_hour: 2,
      start_minute: 0,
      duration_minutes: 120,
      timezone: 'UTC',
      fixed: true,
      comment: sample.comment,
      enabled: true,
    });
    expect(created.name).toBe('Weekly DB Patching');
    expect(fetchMock).toHaveBeenLastCalledWith(
      '/api/v1/recurring-downtimes',
      expect.objectContaining({ method: 'POST' }),
    );

    fetchMock.mockResolvedValueOnce(jsonResponse({ ...sample, enabled: false }));
    const updated = await api.updateRecurringDowntime('rd-1', {
      name: sample.name,
      target_type: 'hostgroup',
      target_name: 'db-servers',
      include_services: true,
      schedule_kind: 'weekly',
      weekdays: [2, 4],
      start_hour: 2,
      start_minute: 0,
      duration_minutes: 120,
      timezone: 'UTC',
      fixed: true,
      comment: sample.comment,
      enabled: false,
    });
    expect(updated.enabled).toBe(false);
    expect(fetchMock).toHaveBeenLastCalledWith(
      '/api/v1/recurring-downtimes/rd-1',
      expect.objectContaining({ method: 'PUT' }),
    );

    fetchMock.mockResolvedValueOnce(jsonResponse(null, 204));
    await api.deleteRecurringDowntime('rd-1');
    expect(fetchMock).toHaveBeenLastCalledWith(
      '/api/v1/recurring-downtimes/rd-1',
      expect.objectContaining({ method: 'DELETE' }),
    );

    fetchMock.mockResolvedValueOnce(
      jsonResponse({
        timezone: 'UTC',
        occurrences: [
          { start_time: '2028-01-04T02:00:00Z', end_time: '2028-01-04T04:00:00Z' },
        ],
      }),
    );
    const preview = await api.previewRecurringDowntime({
      schedule_kind: 'weekly',
      weekdays: [2, 4],
      start_hour: 2,
      start_minute: 0,
      duration_minutes: 120,
      timezone: 'UTC',
      count: 5,
    });
    expect(preview.occurrences).toHaveLength(1);
    expect(fetchMock).toHaveBeenLastCalledWith(
      '/api/v1/recurring-downtimes/preview',
      expect.objectContaining({ method: 'POST' }),
    );
  });

  it('schedules group-scoped downtime with include_services & propagate and keeps comment mode strictly host/service', async () => {
    vi.spyOn(api, 'listDowntimes').mockResolvedValue([]);
    vi.spyOn(api, 'hostsPage').mockResolvedValue({
      items: [],
      total: 0,
      limit: 100,
    });
    vi.spyOn(api, 'getFilterValues').mockResolvedValue({
      host_groups: ['db-servers', 'web-frontend'],
      service_groups: ['checkout-svcs'],
      realms: ['eu-west', 'us-east'],
    });
    const groupSpy = vi.spyOn(api, 'scheduleGroupDowntime').mockResolvedValue({
      target_type: 'hostgroup',
      target_name: 'db-servers',
      scheduled: 6,
      failed: 0,
      denied: 2,
    });

    renderDowntimesPage(adminUser);
    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Schedule Downtime' })).toBeInTheDocument();
    });

    // Open Schedule Downtime modal -> verify all 5 target types exist.
    fireEvent.click(screen.getByRole('button', { name: 'Schedule Downtime' }));
    const dialog = screen.getByRole('dialog');
    expect(within(dialog).getByRole('button', { name: 'Host' })).toBeInTheDocument();
    expect(within(dialog).getByRole('button', { name: 'Service' })).toBeInTheDocument();
    expect(within(dialog).getByRole('button', { name: 'Hostgroup' })).toBeInTheDocument();
    expect(within(dialog).getByRole('button', { name: 'Servicegroup' })).toBeInTheDocument();
    expect(within(dialog).getByRole('button', { name: 'Realm' })).toBeInTheDocument();

    // Switch to Servicegroup -> include_services & propagate checkboxes must NOT appear.
    fireEvent.click(within(dialog).getByRole('button', { name: 'Servicegroup' }));
    expect(
      within(dialog).queryByLabelText('Include services on matching hosts'),
    ).not.toBeInTheDocument();
    expect(within(dialog).queryByLabelText('Propagate to child hosts')).not.toBeInTheDocument();

    // Switch to Hostgroup -> searchable combobox populated + both checkboxes appear.
    fireEvent.click(within(dialog).getByRole('button', { name: 'Hostgroup' }));
    const groupInput = within(dialog).getByLabelText('Hostgroup');
    fireEvent.focus(groupInput);
    await waitFor(() => {
      expect(within(dialog).getByRole('option', { name: 'db-servers' })).toBeInTheDocument();
    });
    fireEvent.click(within(dialog).getByRole('option', { name: 'db-servers' }));

    fireEvent.click(within(dialog).getByLabelText('Include services on matching hosts'));
    fireEvent.click(within(dialog).getByLabelText('Propagate to child hosts'));
    fireEvent.change(within(dialog).getByLabelText('Note'), {
      target: { value: 'DB cluster maintenance' },
    });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Submit' }));

    await waitFor(() => {
      expect(groupSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          target_type: 'hostgroup',
          target_name: 'db-servers',
          include_services: true,
          propagate: true,
          comment: 'DB cluster maintenance',
        }),
      );
    });

    // Exact outcome toast surfaces scheduled + denied counts.
    await waitFor(() => {
      expect(
        screen.getByText('Scheduled 6 downtime(s) for hostgroup:db-servers (2 denied).'),
      ).toBeInTheDocument();
    });

    // Open Add Comment modal -> strictly Host / Service only.
    fireEvent.click(screen.getByRole('button', { name: 'Add Comment' }));
    const commentDialog = screen.getByRole('dialog');
    expect(within(commentDialog).getByRole('button', { name: 'Host' })).toBeInTheDocument();
    expect(within(commentDialog).getByRole('button', { name: 'Service' })).toBeInTheDocument();
    expect(
      within(commentDialog).queryByRole('button', { name: 'Hostgroup' }),
    ).not.toBeInTheDocument();
    expect(
      within(commentDialog).queryByRole('button', { name: 'Servicegroup' }),
    ).not.toBeInTheDocument();
    expect(within(commentDialog).queryByRole('button', { name: 'Realm' })).not.toBeInTheDocument();
  });

  it('lists recurring schedules, filters, toggles pause/resume, edits, and confirms delete on ?tab=recurring', async () => {
    setDateFormat('strict-iso8601');

    const schedule1 = makeSchedule({
      id: 'rd-1',
      name: 'Weekly DB Patching',
      target_type: 'hostgroup',
      target_name: 'db-servers',
      include_services: true,
      schedule_kind: 'weekly',
      weekdays: [2, 4],
      start_hour: 2,
      start_minute: 0,
      duration_minutes: 120,
      timezone: 'UTC',
      enabled: true,
      next_occurrences: ['2028-01-04T02:00:00Z'],
    });
    const schedule2 = makeSchedule({
      id: 'rd-2',
      name: 'Monthly EU Audit',
      target_type: 'realm',
      target_name: 'eu-west',
      include_services: false,
      schedule_kind: 'monthly',
      weekdays: undefined,
      day_of_month: 1,
      start_hour: 3,
      start_minute: 0,
      duration_minutes: 90,
      timezone: 'Europe/Paris',
      fixed: false,
      enabled: false,
      next_occurrences: [],
    });

    vi.spyOn(api, 'listDowntimes').mockResolvedValue([]);
    vi.spyOn(api, 'listRecurringDowntimes').mockResolvedValue([schedule1, schedule2]);
    vi.spyOn(api, 'getFilterValues').mockResolvedValue({
      host_groups: ['db-servers'],
      service_groups: [],
      realms: ['eu-west'],
    });
    vi.spyOn(api, 'previewRecurringDowntime').mockResolvedValue({
      timezone: 'UTC',
      occurrences: [
        { start_time: '2028-01-04T02:00:00Z', end_time: '2028-01-04T04:00:00Z' },
      ],
    });
    const updateSpy = vi
      .spyOn(api, 'updateRecurringDowntime')
      .mockResolvedValue({ ...schedule1, enabled: false });
    const deleteSpy = vi.spyOn(api, 'deleteRecurringDowntime').mockResolvedValue(undefined);

    renderDowntimesPage(adminUser, '/downtimes?tab=recurring');

    await waitFor(() => {
      expect(screen.getByText('Weekly DB Patching')).toBeInTheDocument();
      expect(screen.getByText('Monthly EU Audit')).toBeInTheDocument();
    });

    // Human-readable cadence summaries, target badges +services, next occurrence, and status pills.
    expect(screen.getByText('Every Tue, Thu · 02:00 UTC · 2h')).toBeInTheDocument();
    expect(screen.getByText('Monthly day 1 · 03:00 Europe/Paris · 1h 30m')).toBeInTheDocument();
    expect(screen.getByText('db-servers')).toBeInTheDocument();
    expect(screen.getByText('+services')).toBeInTheDocument();
    expect(screen.getByText('2028-01-04T02:00:00Z')).toBeInTheDocument();
    expect(screen.getByText('Enabled')).toBeInTheDocument();
    expect(screen.getByText('Paused')).toBeInTheDocument();

    // Enabled only filter hides the paused monthly schedule.
    fireEvent.click(screen.getByLabelText('Enabled only'));
    expect(screen.getByText('Weekly DB Patching')).toBeInTheDocument();
    expect(screen.queryByText('Monthly EU Audit')).not.toBeInTheDocument();
    fireEvent.click(screen.getByLabelText('Enabled only'));
    expect(screen.getByText('Monthly EU Audit')).toBeInTheDocument();

    // Search filter narrows by name/target.
    fireEvent.change(screen.getByLabelText('Search recurring schedules'), {
      target: { value: 'eu-west' },
    });
    expect(screen.queryByText('Weekly DB Patching')).not.toBeInTheDocument();
    expect(screen.getByText('Monthly EU Audit')).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText('Search recurring schedules'), {
      target: { value: '' },
    });

    // 1-click Pause toggle calls PUT with enabled: false.
    const dbRow = screen.getByText('Weekly DB Patching').closest('tr');
    if (!dbRow) throw new Error('expected table row for Weekly DB Patching');
    fireEvent.click(within(dbRow).getByRole('button', { name: 'Pause' }));
    await waitFor(() => {
      expect(updateSpy).toHaveBeenCalledWith(
        'rd-1',
        expect.objectContaining({
          name: 'Weekly DB Patching',
          target_type: 'hostgroup',
          target_name: 'db-servers',
          include_services: true,
          enabled: false,
        }),
      );
    });

    // Edit opens modal prefilled and submits PUT.
    updateSpy.mockClear();
    updateSpy.mockResolvedValueOnce({ ...schedule1, name: 'Weekly DB Patching v2' });
    fireEvent.click(within(dbRow).getByRole('button', { name: 'Edit' }));
    const editDialog = screen.getByRole('dialog');
    expect(within(editDialog).getByLabelText('Schedule Name')).toHaveValue('Weekly DB Patching');
    fireEvent.change(within(editDialog).getByLabelText('Schedule Name'), {
      target: { value: 'Weekly DB Patching v2' },
    });
    fireEvent.click(within(editDialog).getByRole('button', { name: 'Save Changes' }));
    await waitFor(() => {
      expect(updateSpy).toHaveBeenCalledWith(
        'rd-1',
        expect.objectContaining({ name: 'Weekly DB Patching v2' }),
      );
    });

    // Confirmed Delete opens dialog explaining future windows are cancelled and calls DELETE on confirmation.
    fireEvent.click(within(dbRow).getByRole('button', { name: 'Delete' }));
    const confirmDialog = screen.getByRole('dialog');
    expect(within(confirmDialog).getByText('Confirm Delete Recurring Schedule')).toBeInTheDocument();
    expect(
      within(confirmDialog).getByText(
        'Delete recurring schedule "Weekly DB Patching"? Scheduled future maintenance windows from this schedule will be cancelled and no new windows will be materialized.',
      ),
    ).toBeInTheDocument();
    fireEvent.click(within(confirmDialog).getByRole('button', { name: 'Delete Schedule' }));
    await waitFor(() => {
      expect(deleteSpy).toHaveBeenCalledWith('rd-1');
    });
  });

  it('enforces strict viewer read-only gating on RecurringSchedulesTab and DowntimesPage', async () => {
    vi.spyOn(api, 'listDowntimes').mockResolvedValue([]);
    vi.spyOn(api, 'listRecurringDowntimes').mockResolvedValue([makeSchedule()]);

    renderDowntimesPage(viewerUser, '/downtimes?tab=recurring');

    await waitFor(() => {
      expect(screen.getByText('Weekly DB Patching')).toBeInTheDocument();
    });

    expect(screen.queryByRole('button', { name: 'Schedule Downtime' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Add Comment' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'New Recurring Schedule' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Pause' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Edit' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Delete' })).not.toBeInTheDocument();
  });

  it('streams debounced Next-5-Occurrences live preview and creates a new recurring schedule', async () => {
    setDateFormat('strict-iso8601');

    vi.spyOn(api, 'listDowntimes').mockResolvedValue([]);
    vi.spyOn(api, 'listRecurringDowntimes').mockResolvedValue([]);
    vi.spyOn(api, 'getFilterValues').mockResolvedValue({
      host_groups: ['db-servers', 'edge-routers'],
      service_groups: ['payments'],
      realms: ['eu-west'],
    });
    const previewSpy = vi.spyOn(api, 'previewRecurringDowntime').mockResolvedValue({
      timezone: 'Europe/Paris',
      occurrences: [
        { start_time: '2028-01-04T02:00:00Z', end_time: '2028-01-04T03:30:00Z' },
        { start_time: '2028-01-06T02:00:00Z', end_time: '2028-01-06T03:30:00Z' },
        { start_time: '2028-01-11T02:00:00Z', end_time: '2028-01-11T03:30:00Z' },
        { start_time: '2028-01-13T02:00:00Z', end_time: '2028-01-13T03:30:00Z' },
        { start_time: '2028-01-18T02:00:00Z', end_time: '2028-01-18T03:30:00Z' },
      ],
    });
    const createSpy = vi.spyOn(api, 'createRecurringDowntime').mockResolvedValue(
      makeSchedule({
        id: 'rd-new',
        name: 'Bi-Weekly DB Maintenance',
        duration_minutes: 90,
        timezone: 'Europe/Paris',
      }),
    );

    renderDowntimesPage(adminUser);

    // Click the 4th tab "Recurring Schedules" on DowntimesPage.
    fireEvent.click(screen.getByRole('tab', { name: 'Recurring Schedules' }));
    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'New Recurring Schedule' })).toBeInTheDocument();
    });

    fireEvent.click(screen.getByRole('button', { name: 'New Recurring Schedule' }));
    const dialog = screen.getByRole('dialog');

    // Fill name, select hostgroup + include_services.
    fireEvent.change(within(dialog).getByLabelText('Schedule Name'), {
      target: { value: 'Bi-Weekly DB Maintenance' },
    });
    const groupInput = within(dialog).getByLabelText('Hostgroup');
    fireEvent.focus(groupInput);
    await waitFor(() => {
      expect(within(dialog).getByRole('option', { name: 'db-servers' })).toBeInTheDocument();
    });
    fireEvent.click(within(dialog).getByRole('option', { name: 'db-servers' }));
    fireEvent.click(within(dialog).getByLabelText('Include services on matching hosts'));

    // Configure Weekly Tue + Thu (deselect default Sun), 03:00, custom 90m, Europe/Paris, Flexible.
    fireEvent.click(within(dialog).getByRole('button', { name: 'Sunday' }));
    fireEvent.click(within(dialog).getByRole('button', { name: 'Tuesday' }));
    fireEvent.click(within(dialog).getByRole('button', { name: 'Thursday' }));
    fireEvent.change(within(dialog).getByLabelText('Start Time (HH:MM)'), {
      target: { value: '03:00' },
    });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Custom' }));
    fireEvent.change(within(dialog).getByLabelText('Custom duration in minutes'), {
      target: { value: '90' },
    });

    const tzInput = within(dialog).getByLabelText('IANA Timezone');
    fireEvent.focus(tzInput);
    fireEvent.click(within(dialog).getByRole('option', { name: 'Europe/Paris' }));

    fireEvent.click(within(dialog).getByRole('button', { name: 'Flexible' }));
    fireEvent.change(within(dialog).getByLabelText('Comment'), {
      target: { value: 'Rolling replica patching' },
    });

    // Live debounced Next-5-Occurrences preview fetches and renders all 5 windows.
    await waitFor(
      () => {
        expect(previewSpy).toHaveBeenCalledWith(
          expect.objectContaining({
            schedule_kind: 'weekly',
            weekdays: [2, 4],
            start_hour: 3,
            start_minute: 0,
            duration_minutes: 90,
            timezone: 'Europe/Paris',
            count: 5,
          }),
          expect.anything(),
        );
      },
      { timeout: 2000 },
    );

    const previewPanel = within(dialog).getByTestId('recurring-preview-panel');
    await waitFor(() => {
      expect(within(previewPanel).getByText('#1')).toBeInTheDocument();
      expect(within(previewPanel).getByText('#5')).toBeInTheDocument();
      expect(previewPanel).toHaveTextContent('2028-01-04T02:00:00Z');
      expect(previewPanel).toHaveTextContent('2028-01-18T03:30:00Z');
    });

    // Submit form -> calls POST /api/v1/recurring-downtimes with exact payload.
    fireEvent.click(within(dialog).getByRole('button', { name: 'Create Schedule' }));
    await waitFor(() => {
      expect(createSpy).toHaveBeenCalledWith({
        name: 'Bi-Weekly DB Maintenance',
        target_type: 'hostgroup',
        target_name: 'db-servers',
        include_services: true,
        schedule_kind: 'weekly',
        weekdays: [2, 4],
        start_hour: 3,
        start_minute: 0,
        duration_minutes: 90,
        timezone: 'Europe/Paris',
        fixed: false,
        comment: 'Rolling replica patching',
        enabled: true,
      });
    });

    await waitFor(() => {
      expect(
        screen.getByText('Created recurring schedule "Bi-Weekly DB Maintenance".'),
      ).toBeInTheDocument();
    });
  });

  it('uses the exact same trimmed typed timezone for both live preview and form submission', async () => {
    vi.spyOn(api, 'listDowntimes').mockResolvedValue([]);
    vi.spyOn(api, 'listRecurringDowntimes').mockResolvedValue([]);
    vi.spyOn(api, 'getFilterValues').mockResolvedValue({
      host_groups: ['db-servers'],
      service_groups: [],
      realms: [],
    });
    const previewSpy = vi.spyOn(api, 'previewRecurringDowntime').mockResolvedValue({
      timezone: 'America/Santiago',
      occurrences: [
        { start_time: '2027-09-05T04:00:00Z', end_time: '2027-09-05T06:00:00Z' },
      ],
    });
    const createSpy = vi.spyOn(api, 'createRecurringDowntime').mockResolvedValue(
      makeSchedule({
        id: 'rd-santiago',
        name: 'Santiago Patch',
        timezone: 'America/Santiago',
      }),
    );

    renderDowntimesPage(adminUser, '/downtimes?tab=recurring');
    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'New Recurring Schedule' })).toBeInTheDocument();
    });

    fireEvent.click(screen.getByRole('button', { name: 'New Recurring Schedule' }));
    const dialog = screen.getByRole('dialog');

    fireEvent.change(within(dialog).getByLabelText('Schedule Name'), {
      target: { value: 'Santiago Patch' },
    });
    fireEvent.change(within(dialog).getByLabelText('Hostgroup'), {
      target: { value: 'db-servers' },
    });

    // Type an unlisted IANA timezone with surrounding whitespace without selecting from dropdown.
    fireEvent.change(within(dialog).getByLabelText('IANA Timezone'), {
      target: { value: '  America/Santiago  ' },
    });

    await waitFor(
      () => {
        expect(previewSpy).toHaveBeenCalledWith(
          expect.objectContaining({ timezone: 'America/Santiago' }),
          expect.anything(),
        );
      },
      { timeout: 2000 },
    );

    fireEvent.click(within(dialog).getByRole('button', { name: 'Create Schedule' }));
    await waitFor(() => {
      expect(createSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          name: 'Santiago Patch',
          timezone: 'America/Santiago',
        }),
      );
    });
  });
});
