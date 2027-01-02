// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter, Route, Routes, useLocation, useNavigate } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ApiError, api } from '../api/client';
import { exploreApi } from '../api/explore';
import type { AuthUser, HostStatus, OverviewStats, SaveConfigFileResponse } from '../api/types';
import { enterpriseApi, type SavedView } from '../api/enterprise';
import { CommandModal } from '../components/CommandModals';
import { ConfigFileEditor } from '../components/ConfigFileEditor';
import { keepConfigDraft } from '../components/config/configDraftMemory';
import { createInitialConfigEditorModel } from '../components/config/configEditorMachine';
import { FilterCombobox } from '../components/FilterCombobox';
import { Layout } from '../components/Layout';
import { ModalDialog } from '../components/ModalDialog';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { SavedFiltersMenu } from '../components/SavedFiltersMenu';
import { WallModeButton } from '../components/WallModeButton';
import { HistoryPage } from '../pages/HistoryPage';
import { HostDetailPage } from '../pages/HostDetailPage';
import { HostsPage } from '../pages/HostsPage';
import { NotFoundPage } from '../pages/NotFoundPage';
import { ProblemsPage } from '../pages/ProblemsPage';
import { TacticalOverviewPage } from '../pages/TacticalOverviewPage';
import { problemGroups } from './exploreFixtures';

const admin: AuthUser = { id: 1, username: 'admin', role: 'admin', display_name: 'Admin' };

const overview: OverviewStats = {
  total_hosts: 11,
  total_services: 3,
  hosts_by_state: { UP: 8, DOWN: 1, UNREACHABLE: 1, PENDING: 1 },
  services_by_state: { OK: 2, UNKNOWN: 1 },
  root_problems: 2,
  impacted_nodes: 1,
  unhandled_problems: 2,
  bp_rule_services: 0,
  daemons_healthy: 6,
  daemons_total: 6,
  top_impacts: [],
};

function host(name: string, state: HostStatus['state']): HostStatus {
  return {
    name,
    alias: name,
    address: '10.0.0.1',
    realm: 'All',
    state,
    state_type: 1,
    attempt: 1,
    max_attempts: 3,
    output: 'output',
    acknowledged: false,
    in_downtime: false,
    flapping: false,
    active_checks_enabled: true,
    passive_checks_enabled: true,
    notifications_enabled: true,
    business_impact: 3,
    effective_business_impact: 3,
    is_problem: state === 1,
    is_impact: false,
    latency_ms: 1,
    execution_time_ms: 5,
    percent_state_change: 0,
    updated_at: '2026-12-30T10:00:00Z',
  };
}

function renderAt(ui: React.ReactElement, path = '/') {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[path]}>{ui}</MemoryRouter>
    </QueryClientProvider>,
  );
}

const Where: React.FC = () => {
  const { pathname, search } = useLocation();
  return <div data-testid="where">{pathname + search}</div>;
};

afterEach(() => {
  vi.restoreAllMocks();
  document.documentElement.classList.remove('fushinban-wall-mode');
});

describe('ModalDialog', () => {
  it('stays open when a text selection ends on the backdrop, and closes on a real click there', () => {
    const onClose = vi.fn();
    render(
      <ModalDialog open onClose={onClose} title="Downtime">
        <input aria-label="Note" />
      </ModalDialog>,
    );
    const backdrop = screen.getByRole('dialog');
    fireEvent.mouseDown(screen.getByLabelText('Note'));
    fireEvent.mouseUp(backdrop);
    fireEvent.click(backdrop);
    expect(onClose).not.toHaveBeenCalled();

    fireEvent.mouseDown(backdrop);
    fireEvent.click(backdrop);
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('stays open on a backdrop click while busy', () => {
    const onClose = vi.fn();
    render(
      <ModalDialog open busy onClose={onClose} title="Downtime">
        <p>…</p>
      </ModalDialog>,
    );
    fireEvent.mouseDown(screen.getByRole('dialog'));
    fireEvent.click(screen.getByRole('dialog'));
    expect(onClose).not.toHaveBeenCalled();
  });

  it('focuses the first field rather than the close button', () => {
    // JSDOM has no layout: every element would look hidden.
    vi.spyOn(HTMLElement.prototype, 'offsetParent', 'get').mockReturnValue(document.body);
    render(
      <ModalDialog open onClose={vi.fn()} title="Downtime">
        <button type="button">2h</button>
        <textarea aria-label="Note" />
      </ModalDialog>,
    );
    expect(screen.getByLabelText('Note')).toHaveFocus();
  });
});

describe('Shell', () => {
  it('opens no search over another dialog', () => {
    vi.spyOn(api, 'overview').mockResolvedValue(overview);
    renderAt(
      <Routes>
        <Route element={<Layout user={admin} onLogout={vi.fn()} streamStatus="live" />}>
          <Route index element={<div>Home</div>} />
        </Route>
      </Routes>,
    );
    fireEvent.click(screen.getByRole('button', { name: 'About Fushinban' }));
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true });
    fireEvent.keyDown(window, { key: '/' });
    expect(screen.getAllByRole('dialog')).toHaveLength(1);
    expect(screen.queryByLabelText('Search pages, hosts, and services')).not.toBeInTheDocument();

    fireEvent.keyDown(document, { key: 'Escape' });
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true });
    expect(screen.getByLabelText('Search pages, hosts, and services')).toBeInTheDocument();
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true });
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  it('titles the tab after the page with the unhandled problems first', async () => {
    vi.spyOn(api, 'overview').mockResolvedValue(overview);
    renderAt(
      <Routes>
        <Route element={<Layout user={admin} onLogout={vi.fn()} streamStatus="live" />}>
          <Route path="hosts/:name" element={<div>Host</div>} />
        </Route>
      </Routes>,
      '/hosts/web-01',
    );
    await waitFor(() => expect(document.title).toBe('(2) web-01 · Fushinban'));
    expect(screen.getByTestId('unhandled-problems-badge')).toHaveTextContent('2');
  });

  it('leaves wall mode on Escape', () => {
    render(<WallModeButton />);
    fireEvent.click(screen.getByRole('button', { name: 'Wall Mode' }));
    expect(document.documentElement).toHaveClass('fushinban-wall-mode');
    fireEvent.keyDown(document, { key: 'Escape' });
    expect(document.documentElement).not.toHaveClass('fushinban-wall-mode');
  });

  it('keeps wall mode when Escape leaves a field or closes a menu', () => {
    render(
      <>
        <WallModeButton />
        <input aria-label="Filter" />
        <button type="button" onKeyDown={(e) => e.preventDefault()}>
          Menu
        </button>
      </>,
    );
    fireEvent.click(screen.getByRole('button', { name: /wall/i }));
    fireEvent.keyDown(screen.getByLabelText('Filter'), { key: 'Escape' });
    fireEvent.keyDown(screen.getByRole('button', { name: 'Menu' }), { key: 'Escape' });
    expect(document.documentElement).toHaveClass('fushinban-wall-mode');
  });

  it('says that an address leads nowhere', () => {
    renderAt(<NotFoundPage />, '/hots');
    expect(screen.getByRole('heading', { name: 'Page not found' })).toBeInTheDocument();
    expect(screen.getByText('/hots')).toBeInTheDocument();
  });
});

describe('QueryStateGuard', () => {
  it.each([
    [404, /renamed or removed/],
    [400, /refused this request/],
    [429, /until the Broker API recovers/],
    [503, /until the Broker API recovers/],
  ])('explains HTTP %i', (status, advice) => {
    render(
      <QueryStateGuard isLoading={false} isError error={new ApiError(status, 'message')}>
        <div />
      </QueryStateGuard>,
    );
    expect(screen.getByRole('alert')).toHaveTextContent(advice);
  });
});

describe('Overview', () => {
  it('accounts for every host and leads to each state', async () => {
    vi.spyOn(api, 'overview').mockResolvedValue(overview);
    renderAt(<TacticalOverviewPage />);
    expect(await screen.findByRole('link', { name: '1 PENDING' })).toHaveAttribute(
      'href',
      '/hosts?state=PENDING',
    );
    expect(screen.getByRole('link', { name: '1 DOWN' })).toHaveAttribute('href', '/hosts?state=DOWN');
    expect(screen.getByRole('link', { name: '1 UNKNOWN' })).toHaveAttribute(
      'href',
      '/services?state=UNKNOWN',
    );
  });
});

describe('ProblemsPage', () => {
  it('asks the server to filter and never announces zero problems for an empty search', async () => {
    const page = vi.spyOn(exploreApi, 'problemGroups').mockResolvedValue(problemGroups([]));
    renderAt(<ProblemsPage user={admin} />, '/problems?q=nothing&realm=US');
    expect(await screen.findByText(/No root problem matches these filters/)).toBeInTheDocument();
    expect(screen.queryByText(/Zero root problems/)).not.toBeInTheDocument();
    expect(page).toHaveBeenCalledWith(expect.objectContaining({ q: 'nothing', selection: { realm: 'US' } }));

    fireEvent.click(screen.getByRole('button', { name: 'Clear filters' }));
    expect(await screen.findByText(/Zero root problems/)).toBeInTheDocument();
  });
});

describe('Lost API', () => {
  it('says that the problems on screen are no longer up to date', async () => {
    vi.spyOn(exploreApi, 'problemGroups')
      .mockResolvedValueOnce(problemGroups([]))
      .mockRejectedValue(new TypeError('Failed to fetch'));
    renderAt(<ProblemsPage user={admin} />, '/problems');
    await screen.findByText(/Zero root problems/);
    expect(screen.queryByTestId('query-degraded-banner')).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }));
    expect(await screen.findByTestId('query-degraded-banner')).toHaveTextContent(
      'showing last known snapshot',
    );
  });
});

describe('Hosts', () => {
  it('comes back to the filtered list from a host', async () => {
    vi.spyOn(api, 'hostsPage').mockResolvedValue({ items: [host('web-01', 0)], total: 1, limit: 100 });
    vi.spyOn(api, 'hostDetail').mockRejectedValue(new ApiError(404, 'host not found'));
    renderAt(
      <>
        <Where />
        <Routes>
          <Route path="hosts" element={<HostsPage user={admin} />} />
          <Route path="hosts/:name" element={<HostDetailPage user={admin} />} />
        </Routes>
      </>,
      '/hosts?q=web&state=UP',
    );
    fireEvent.click(await screen.findByRole('link', { name: 'web-01' }));
    expect(screen.getByTestId('where')).toHaveTextContent('/hosts/web-01');
    fireEvent.click(screen.getByRole('link', { name: 'Back to Hosts' }));
    expect(screen.getByTestId('where')).toHaveTextContent('/hosts?q=web&state=UP');
  });

  it('acknowledges only the selected hosts that have a problem', async () => {
    vi.spyOn(api, 'hostsPage').mockResolvedValue({
      items: [host('healthy', 0), host('broken', 1), host('pending', 3)],
      total: 3,
      limit: 100,
    });
    const bulk = vi.spyOn(api, 'bulkCommand').mockResolvedValue({
      action: 'acknowledge',
      requested: 1,
      succeeded: 1,
      failed: 0,
      denied: 0,
      results: [{ host_name: 'broken', status: 'ok' }],
    });
    renderAt(<HostsPage user={admin} />, '/hosts');

    fireEvent.click(await screen.findByLabelText('Select host healthy'));
    expect(screen.getByRole('button', { name: 'Bulk Ack' })).toBeDisabled();

    fireEvent.click(screen.getByLabelText('Select host broken'));
    fireEvent.click(screen.getByLabelText('Select host pending'));
    fireEvent.click(screen.getByRole('button', { name: 'Bulk Ack' }));
    const dialog = screen.getByRole('dialog');
    expect(dialog).toHaveTextContent('2 selected host(s) without any problem will be skipped.');
    await act(async () => {
      fireEvent.click(within(dialog).getByRole('button', { name: 'Apply to 1' }));
      await Promise.resolve();
    });
    await waitFor(() => expect(bulk).toHaveBeenCalledTimes(1));
    expect(bulk).toHaveBeenCalledWith(
      expect.objectContaining({
        action: 'acknowledge',
        targets: [{ host_name: 'broken' }],
      }),
    );
  });

  it('leaves the hosts already acknowledged alone unless told otherwise', async () => {
    vi.spyOn(api, 'hostsPage').mockResolvedValue({
      items: [host('new', 1), { ...host('known', 1), acknowledged: true }],
      total: 2,
      limit: 100,
    });
    const bulk = vi.spyOn(api, 'bulkCommand').mockResolvedValue({
      action: 'acknowledge',
      requested: 1,
      succeeded: 1,
      failed: 0,
      denied: 0,
      results: [{ host_name: 'new', status: 'ok' }],
    });
    renderAt(<HostsPage user={admin} />, '/hosts');

    fireEvent.click(await screen.findByLabelText('Select host known'));
    fireEvent.click(screen.getByRole('button', { name: 'Bulk Ack' }));
    expect(screen.getByRole('button', { name: 'Apply to 0' })).toBeDisabled();
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));

    fireEvent.click(screen.getByLabelText('Select host new'));
    fireEvent.click(screen.getByRole('button', { name: 'Bulk Ack' }));
    const again = screen.getByLabelText(/Acknowledge them again/);
    fireEvent.click(again);
    expect(screen.getByRole('button', { name: 'Apply to 2' })).toBeEnabled();
    fireEvent.click(again);
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Apply to 1' }));
      await Promise.resolve();
    });
    await waitFor(() => expect(bulk).toHaveBeenCalledTimes(1));
    expect(bulk).toHaveBeenCalledWith(
      expect.objectContaining({
        action: 'acknowledge',
        targets: [{ host_name: 'new' }],
      }),
    );
  });
});

describe('Sorting and ages of a list', () => {
  it('sorts on the server by the chosen column and keeps the order in the address', async () => {
    const list = vi
      .spyOn(api, 'hostsPage')
      .mockResolvedValue({ items: [host('alpha', 1)], total: 1, limit: 100 });
    renderAt(
      <>
        <HostsPage user={admin} />
        <Where />
      </>,
      '/hosts',
    );

    const impact = await screen.findByRole('columnheader', { name: 'BI' });
    expect(impact).toHaveAttribute('aria-sort', 'descending');
    const name = screen.getByRole('columnheader', { name: 'Host' });
    expect(name).not.toHaveAttribute('aria-sort');

    fireEvent.click(within(name).getByRole('button'));
    await waitFor(() => expect(list).toHaveBeenLastCalledWith(expect.objectContaining({ sort: 'name' })));
    expect(await screen.findByRole('columnheader', { name: 'Host' })).toHaveAttribute(
      'aria-sort',
      'ascending',
    );
    expect(screen.getByTestId('where')).toHaveTextContent('/hosts?sort=name');
  });

  it('tells how long a host has been in its state and when it was last checked', async () => {
    const minutesAgo = (n: number) => new Date(Date.now() - n * 60_000 - 5_000).toISOString();
    vi.spyOn(api, 'hostsPage').mockResolvedValue({
      items: [{ ...host('alpha', 1), last_state_change: minutesAgo(135), last_check: minutesAgo(3) }],
      total: 1,
      limit: 100,
    });
    renderAt(<HostsPage user={admin} />, '/hosts');
    expect(await screen.findByText('for 2h 15m')).toBeInTheDocument();
    expect(screen.getByText('3m ago')).toBeInTheDocument();
  });
});

describe('Lists as cards', () => {
  it('labels every cell with its column and offers sorting and selection without a header row', async () => {
    const list = vi
      .spyOn(api, 'hostsPage')
      .mockResolvedValue({ items: [host('alpha', 1)], total: 1, limit: 100 });
    renderAt(<HostsPage user={admin} />, '/hosts');

    const row = (await screen.findByRole('link', { name: 'alpha' })).closest('tr');
    const cells = [...(row?.cells ?? [])];
    const headers = screen.getAllByRole('columnheader').map((th) => th.textContent);
    expect(cells.map((td) => td.dataset.label ?? td.dataset.card)).toEqual([
      'select',
      'title',
      ...headers.slice(2),
    ]);

    fireEvent.click(screen.getByLabelText('Select all'));
    expect(screen.getByLabelText('Select host alpha')).toBeChecked();
    fireEvent.change(screen.getByLabelText('Sort by'), { target: { value: 'state' } });
    await waitFor(() => expect(list).toHaveBeenLastCalledWith(expect.objectContaining({ sort: 'state' })));
  });
});

describe('SavedFiltersMenu', () => {
  const saved: SavedView = {
    id: 'v1',
    name: 'Down in Europe',
    kind: 'list',
    owner: 'admin',
    shared: false,
    filters: { list: 'hosts', state: 'DOWN', realm: 'Europe' },
    layout: {},
    created_at: '2027-01-01T00:00:00Z',
    updated_at: '2027-01-01T00:00:00Z',
  };

  function renderMenu(path: string, user: AuthUser = admin) {
    renderAt(
      <>
        <SavedFiltersMenu page="hosts" user={user} />
        <Where />
      </>,
      path,
    );
    fireEvent.click(screen.getByRole('button', { name: 'Saved filters' }));
  }

  it('saves the filters of the address, private unless shared', async () => {
    vi.spyOn(enterpriseApi, 'listViews').mockResolvedValue([]);
    const create = vi.spyOn(enterpriseApi, 'createView').mockResolvedValue(saved);
    renderMenu('/hosts?state=DOWN&sort=name');
    fireEvent.change(await screen.findByLabelText('Name for the current filters'), {
      target: { value: ' Night shift ' },
    });
    await waitFor(() => expect(screen.getByRole('button', { name: 'Save' })).toBeEnabled());
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() =>
      expect(create).toHaveBeenCalledWith({
        name: 'Night shift',
        kind: 'list',
        filters: { list: 'hosts', state: 'DOWN', sort: 'name' },
        share_scope: 'private',
      }),
    );
  });

  it('neither claims an empty list nor saves when the list cannot be read', async () => {
    vi.spyOn(enterpriseApi, 'listViews').mockRejectedValue(new ApiError(500, 'database is down'));
    const create = vi.spyOn(enterpriseApi, 'createView').mockResolvedValue(saved);
    renderMenu('/hosts?state=UP');
    expect(await screen.findByRole('alert')).toHaveTextContent('database is down');
    expect(screen.queryByText(/No saved filters/)).not.toBeInTheDocument();
    const field = screen.getByLabelText('Name for the current filters');
    fireEvent.change(field, { target: { value: 'Down in Europe' } });
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled();
    fireEvent.submit(field);
    expect(create).not.toHaveBeenCalled();
  });

  it('applies a view, closes, and replaces a view of the same name', async () => {
    vi.spyOn(enterpriseApi, 'listViews').mockResolvedValue([saved]);
    const update = vi.spyOn(enterpriseApi, 'updateView').mockResolvedValue(saved);
    renderMenu('/hosts?state=UP');
    fireEvent.change(await screen.findByLabelText('Name for the current filters'), {
      target: { value: 'Down in Europe' },
    });
    fireEvent.click(await screen.findByRole('button', { name: 'Replace' }));
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith('v1', { filters: { list: 'hosts', state: 'UP' } }),
    );

    fireEvent.click(screen.getByRole('link', { name: 'Down in Europe' }));
    expect(screen.getByTestId('where')).toHaveTextContent('/hosts?state=DOWN&realm=Europe');
    expect(screen.queryByRole('link', { name: 'Down in Europe' })).not.toBeInTheDocument();
  });

  it('closes on Escape and gives the focus back, and offers nothing a viewer may not do', async () => {
    vi.spyOn(enterpriseApi, 'listViews').mockResolvedValue([saved]);
    renderMenu('/hosts?state=UP', { ...admin, username: 'vera', role: 'viewer' });
    const link = await screen.findByRole('link', { name: /Down in Europe/ });
    expect(screen.queryByRole('button', { name: /Delete/ })).not.toBeInTheDocument();
    expect(screen.queryByLabelText('Share with everyone')).not.toBeInTheDocument();
    fireEvent.keyDown(link, { key: 'Escape' });
    expect(link).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Saved filters' })).toHaveFocus();
  });
});

describe('CommandModal', () => {
  it('tells who already acknowledged the problem, and stays silent by default', () => {
    renderAt(
      <CommandModal
        kind="ack"
        objectType="host"
        hostName="web-01"
        currentAck={{ author: 'alice', comment: 'INC-7' }}
        onClose={vi.fn()}
        onSuccess={vi.fn()}
      />,
    );
    expect(screen.getByRole('note')).toHaveTextContent('Already acknowledged by alice.');
    expect(screen.getByRole('note')).toHaveTextContent('INC-7');
    expect(screen.getByRole('note')).toHaveTextContent('will not be notified again');
    const notify = screen.getByLabelText('Notify contacts');
    expect(notify).not.toBeChecked();
    fireEvent.click(notify);
    expect(screen.getByRole('note')).toHaveTextContent('will be notified again');
  });
});

describe('HistoryPage', () => {
  it('starts a log at its first page when the Back button brings it back', async () => {
    const page = vi.spyOn(api, 'historyPage').mockImplementation((tab, _q, limit, position) =>
      Promise.resolve({ items: [], limit, next_cursor: `${tab}-after-${position?.cursor ?? 'start'}` }),
    );
    const Back: React.FC = () => {
      const navigate = useNavigate();
      return (
        <button type="button" onClick={() => void navigate(-1)}>
          Back
        </button>
      );
    };
    renderAt(
      <>
        <Back />
        <HistoryPage user={admin} />
      </>,
      '/history',
    );
    const next = () => screen.getByRole('button', { name: 'Next history page' });
    await waitFor(() => expect(next()).toBeEnabled());
    fireEvent.click(screen.getByRole('tab', { name: 'Notifications' }));
    await waitFor(() => expect(next()).toBeEnabled());
    fireEvent.click(next());
    await screen.findByText(/^Page 2/);
    fireEvent.click(screen.getByRole('button', { name: 'Back' }));

    expect(await screen.findByText(/^Page 1/)).toBeInTheDocument();
    for (const [tab, , , position] of page.mock.calls) {
      if (tab === 'state') expect(position?.cursor).toBeUndefined();
    }
  });
});

describe('ConfigFileEditor', () => {
  it('keeps unsaved edits while the editor is off screen, for the same user only', async () => {
    vi.spyOn(api, 'listConfigFiles').mockResolvedValue({
      files: [{ path: 'hosts.cfg', sha256: 'abc', size: 4, updated_at: '2026-01-01T00:00:00Z' }],
    });
    vi.spyOn(api, 'getConfigFile').mockResolvedValue({
      path: 'hosts.cfg',
      sha256: 'abc',
      size: 4,
      updated_at: '2026-01-01T00:00:00Z',
      content: 'old',
    });
    vi.spyOn(api, 'listConfigRevisions').mockResolvedValue([]);

    const first = renderAt(<ConfigFileEditor user={admin} />);
    fireEvent.change(await screen.findByDisplayValue('old'), { target: { value: 'edited' } });
    expect(screen.getByText('Unsaved changes')).toBeInTheDocument();
    first.unmount();

    const second = renderAt(<ConfigFileEditor user={admin} />);
    expect(screen.getByDisplayValue('edited')).toBeInTheDocument();
    second.unmount();

    const other = renderAt(<ConfigFileEditor user={{ ...admin, id: 2, username: 'bob' }} />);
    expect(await screen.findByDisplayValue('old')).toBeInTheDocument();
    expect(screen.queryByText('Unsaved changes')).not.toBeInTheDocument();
    other.unmount();
  });

  const entry = { path: 'hosts.cfg', sha256: 'abc', size: 4, updated_at: '2026-01-01T00:00:00Z' };

  it('gets the result of a save that ended while the editor was off screen', async () => {
    vi.spyOn(api, 'listConfigFiles').mockResolvedValue({ files: [entry] });
    vi.spyOn(api, 'getConfigFile').mockResolvedValue({ ...entry, content: 'old' });
    vi.spyOn(api, 'listConfigRevisions').mockResolvedValue([]);
    let finish: (response: SaveConfigFileResponse) => void = () => undefined;
    const save = vi
      .spyOn(api, 'saveConfigFile')
      .mockReturnValue(new Promise((resolve) => (finish = resolve)));

    const first = renderAt(<ConfigFileEditor user={admin} />);
    const field = await screen.findByDisplayValue('old');
    fireEvent.change(field, { target: { value: 'edited' } });
    fireEvent.submit(field);
    await waitFor(() => expect(save).toHaveBeenCalledTimes(1));
    first.unmount();
    await act(async () => {
      finish({ path: 'hosts.cfg', sha256: 'def', ok: true });
      await Promise.resolve();
    });

    const second = renderAt(<ConfigFileEditor user={admin} />);
    expect(await screen.findByText(/^Saved hosts\.cfg/)).toBeInTheDocument();
    expect(screen.queryByText('Unsaved changes')).not.toBeInTheDocument();
    fireEvent.change(screen.getByDisplayValue('edited'), { target: { value: 'again' } });
    fireEvent.submit(screen.getByDisplayValue('again'));
    await waitFor(() => expect(save).toHaveBeenCalledTimes(2));
    expect(save.mock.calls[1]?.[0]).toMatchObject({ content: 'again', expected_sha256: 'def' });
    second.unmount();
    keepConfigDraft(admin.username, createInitialConfigEditorModel());
  });

  it('tells that a deletion failed while the editor was off screen', async () => {
    vi.spyOn(api, 'listConfigFiles').mockResolvedValue({ files: [entry] });
    vi.spyOn(api, 'getConfigFile').mockResolvedValue({ ...entry, content: 'old' });
    vi.spyOn(api, 'listConfigRevisions').mockResolvedValue([]);
    let fail: (reason: Error) => void = () => undefined;
    const remove = vi
      .spyOn(api, 'deleteConfigFile')
      .mockReturnValue(new Promise((_resolve, reject) => (fail = reject)));

    const first = renderAt(<ConfigFileEditor user={admin} />);
    await screen.findByDisplayValue('old');
    fireEvent.click(screen.getByRole('button', { name: /^Delete/ }));
    fireEvent.click(screen.getByRole('button', { name: /Confirm/ }));
    await waitFor(() => expect(remove).toHaveBeenCalledTimes(1));
    first.unmount();

    const second = renderAt(<ConfigFileEditor user={admin} />);
    await act(async () => {
      fail(new Error('still used by web-01'));
      await Promise.resolve();
    });
    expect(await screen.findByText(/still used by web-01/)).toBeInTheDocument();
    expect(remove).toHaveBeenCalledTimes(1);
    second.unmount();
    keepConfigDraft(admin.username, createInitialConfigEditorModel());
  });
});

describe('Sidebar', () => {
  it('closes a group but keeps the page being read and the count of problems in sight', async () => {
    localStorage.clear();
    vi.spyOn(api, 'overview').mockResolvedValue(overview);
    renderAt(
      <Routes>
        <Route element={<Layout user={admin} onLogout={vi.fn()} />}>
          <Route path="*" element={<div />} />
        </Route>
      </Routes>,
      '/hosts/web-01',
    );
    const nav = screen.getByRole('navigation', { name: 'Primary navigation' });
    await within(nav).findByTestId('unhandled-problems-badge');
    const monitor = within(nav).getByRole('button', { name: /Monitor/ });
    expect(monitor).toHaveAttribute('aria-expanded', 'true');

    fireEvent.click(monitor);
    expect(monitor).toHaveAttribute('aria-expanded', 'false');
    expect(within(nav).getByRole('link', { name: 'Hosts' })).toBeInTheDocument();
    expect(within(nav).queryByRole('link', { name: 'Services' })).toBeNull();
    expect(within(monitor).getByTestId('unhandled-problems-badge')).toHaveTextContent('2');
    expect(localStorage.getItem('fushinban_closed_nav_groups')).toBe('monitor');
    localStorage.clear();
  });
});

describe('FilterCombobox', () => {
  const setup = (options: readonly string[], initial = '') => {
    const onChange = vi.fn();
    const Host: React.FC = () => {
      const [value, setValue] = useState(initial);
      return (
        <FilterCombobox
          label="Realm"
          placeholder="Realm…"
          value={value}
          options={options}
          onChange={(next) => {
            onChange(next);
            setValue(next);
          }}
        />
      );
    };
    render(<Host />);
    return { input: screen.getByLabelText('Realm'), onChange };
  };

  it('applies a whole name only, in the case of the configuration', () => {
    const { input, onChange } = setup(['Europe', 'US']);
    fireEvent.change(input, { target: { value: 'eur' } });
    expect(input).toHaveValue('eur');
    expect(onChange).not.toHaveBeenCalled();
    fireEvent.change(input, { target: { value: 'europe' } });
    expect(onChange).toHaveBeenLastCalledWith('Europe');
    expect(input).toHaveValue('Europe');
    fireEvent.change(input, { target: { value: '' } });
    expect(onChange).toHaveBeenLastCalledWith('');
  });

  it('takes an unknown name on Enter and says so', () => {
    const { input, onChange } = setup(['Europe']);
    fireEvent.change(input, { target: { value: 'Mars' } });
    fireEvent.keyDown(input, { key: 'Enter' });
    expect(onChange).toHaveBeenLastCalledWith('Mars');
    expect(input).toBeInvalid();
  });

  it('filters as one types when the names are not available', () => {
    const { input, onChange } = setup([]);
    fireEvent.change(input, { target: { value: 'Eur' } });
    expect(onChange).toHaveBeenLastCalledWith('Eur');
  });
});
