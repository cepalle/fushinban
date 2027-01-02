// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api } from '../api/client';
import { enterpriseApi, type ConsoleEvent, type SavedView } from '../api/enterprise';
import { exploreApi } from '../api/explore';
import * as sse from '../api/sse';
import type {
  AuthUser,
  BulkCommandRequest,
  BulkCommandResponse,
  OverviewStats,
  StreamEvent,
  TopologySnapshot,
} from '../api/types';
import { GlobalSearchModal } from '../components/GlobalSearchModal';
import { parsePaletteQuery } from '../components/commandPalette';
import { NodeMosaic } from '../components/explore/NodeMosaic';
import { InspectorPanel } from '../components/inspector/InspectorPanel';
import { explorerKpiLinks, resolveExplorerKey } from '../explore/explorerTriage';
import { msg } from '../i18n/i18n';
import { EventConsolePage } from '../pages/EventConsolePage';
import { ExplorerPage } from '../pages/ExplorerPage';
import { ProblemsPage } from '../pages/ProblemsPage';
import { TacticalOverviewPage } from '../pages/TacticalOverviewPage';
import { classifyBrokEvent, matchesBrokStreamFilter } from '../pages/tacticalOverview';
import * as bulkActions from '../utils/bulkActions';
import {
  buildEventsCsv,
  executeBulkCommand,
  formatBulkCommandChunkFailureNotice,
} from '../utils/bulkActions';
import { show } from '../i18n/i18n';
import { filterEventsByTimeRange, isActionableEvent } from '../utils/eventConsole';
import { diagnosisOf, exploreNode, exploreObject, exploreResponse, problemGroups } from './exploreFixtures';

const operatorUser: AuthUser = {
  id: 1,
  username: 'alice',
  role: 'operator',
  display_name: 'Alice',
};

const Where: React.FC = () => {
  const { pathname, search } = useLocation();
  return <output data-testid="where">{pathname + decodeURIComponent(search)}</output>;
};

const where = () => screen.getByTestId('where').textContent;

function renderAt(ui: React.ReactElement, initialPath = '/', withInspector = true) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[initialPath]}>
        <Where />
        {ui}
        {withInspector && <InspectorPanel user={operatorUser} />}
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.restoreAllMocks();
  localStorage.clear();
  document.documentElement.classList.remove('fushinban-wall-mode');
});

describe('Cycle 6B Pure Modules: Explorer Triage, Event Console Filters & Brok Badges', () => {
  it('resolves Explorer keyboard commands and guards editable/modal/interactive targets', () => {
    expect(
      resolveExplorerKey({
        key: 'j',
        ctrlKey: false,
        metaKey: false,
        altKey: false,
        shiftKey: false,
        editableTarget: false,
        interactiveTarget: false,
        modalOpen: false,
        itemCount: 3,
        activeIndex: -1,
      }),
    ).toEqual({ type: 'move', nextIndex: 0 });

    expect(
      resolveExplorerKey({
        key: 'i',
        ctrlKey: false,
        metaKey: false,
        altKey: false,
        shiftKey: false,
        editableTarget: true,
        interactiveTarget: false,
        modalOpen: false,
        itemCount: 3,
        activeIndex: 0,
      }),
    ).toBeNull();

    expect(
      resolveExplorerKey({
        key: 'Enter',
        ctrlKey: false,
        metaKey: false,
        altKey: false,
        shiftKey: false,
        editableTarget: false,
        interactiveTarget: false,
        modalOpen: false,
        itemCount: 3,
        activeIndex: 1,
      }),
    ).toEqual({ type: 'open', index: 1 });

    expect(
      resolveExplorerKey({
        key: 'i',
        ctrlKey: false,
        metaKey: false,
        altKey: false,
        shiftKey: false,
        editableTarget: false,
        interactiveTarget: false,
        modalOpen: false,
        itemCount: 3,
        activeIndex: 1,
      }),
    ).toEqual({ type: 'inspect', index: 1 });

    const links = explorerKpiLinks({ realm: 'Paris' }, 'hostgroup');
    expect(links.toHandle).toBe('/explore?by=hostgroup&realm=Paris&show=unhandled');
    expect(links.handled).toBe('/problems?realm=Paris&handled=true');
    expect(links.impacts).toBe('/explore?by=host&realm=Paris&show=problems');
    expect(links.hostsDown).toBe('/explore?by=host&realm=Paris&state=DOWN');
    expect(links.servicesInTrouble).toBe('/explore?by=service&realm=Paris&show=problems');
  });

  it('filters Event Console rows by time window while ALWAYS preserving open problems, and neutralizes formulas in CSV export', () => {
    const now = Date.parse('2027-01-02T12:00:00Z');
    const recent: ConsoleEvent = {
      id: 'e-recent',
      kind: 'problem',
      object_type: 'service',
      host_name: 'db-01',
      service_desc: 'PG',
      state: 'CRITICAL',
      message: '=CMD("evil")',
      occurred_at: '2027-01-02T11:30:00Z',
    };
    const longRunningProblem: ConsoleEvent = {
      id: 'e-old-problem',
      kind: 'problem',
      object_type: 'service',
      host_name: 'db-02',
      service_desc: 'Replication',
      state: 'CRITICAL',
      message: 'CRITICAL - 48h lag',
      occurred_at: '2026-12-31T12:00:00Z',
    };
    const old: ConsoleEvent = {
      id: 'e-old',
      kind: 'state_change',
      object_type: 'host',
      host_name: 'web-01',
      state: 'OK',
      message: '+1 recovered',
      occurred_at: '2027-01-01T00:00:00Z',
    };

    expect(isActionableEvent(recent)).toBe(true);
    expect(isActionableEvent(longRunningProblem)).toBe(true);
    expect(isActionableEvent(old)).toBe(false);
    // Open problems older than 1h MUST remain visible; only historical rows are filtered by time range.
    expect(
      filterEventsByTimeRange([recent, longRunningProblem, old], '1h', now).map((e) => e.id),
    ).toEqual(['e-recent', 'e-old-problem']);
    expect(
      filterEventsByTimeRange([recent, longRunningProblem, old], '7d', now).map((e) => e.id),
    ).toEqual(['e-recent', 'e-old-problem', 'e-old']);
    expect(filterEventsByTimeRange([recent, longRunningProblem, old], '', now)).toHaveLength(3);

    const csv = buildEventsCsv([recent, old]);
    expect(csv).toContain(`"'=CMD(""evil"")"`);
    expect(csv).toContain(`'+1 recovered`);
  });

  it('preserves completed chunk counts when a 1,200-target bulk command fails on chunk 3', async () => {
    const targets = Array.from({ length: 1200 }, (_, i) => ({
      host_name: `host-${i + 1}`,
      service_desc: 'HTTP',
    }));
    const send = vi
      .fn<(req: BulkCommandRequest) => Promise<BulkCommandResponse>>()
      .mockResolvedValueOnce({
        action: 'acknowledge',
        requested: 500,
        succeeded: 495,
        failed: 0,
        denied: 5,
        results: [{ host_name: 'host-1', service_desc: 'HTTP', status: 'ok' }],
      })
      .mockResolvedValueOnce({
        action: 'acknowledge',
        requested: 500,
        succeeded: 498,
        failed: 2,
        denied: 0,
        results: [{ host_name: 'host-501', service_desc: 'HTTP', status: 'ok' }],
      })
      .mockRejectedValueOnce(new Error('gateway timeout'));

    const outcome = await executeBulkCommand({ action: 'acknowledge', targets }, send);
    expect(send).toHaveBeenCalledTimes(3);
    expect(send.mock.calls[0]?.[0]?.targets).toHaveLength(500);
    expect(send.mock.calls[1]?.[0]?.targets).toHaveLength(500);
    expect(send.mock.calls[2]?.[0]?.targets).toHaveLength(200);
    expect(outcome.completedChunks).toBe(2);
    expect(outcome.abortedTargets).toBe(200);
    expect(outcome.chunkError).toBeInstanceOf(Error);
    expect(outcome.response.requested).toBe(1000);
    expect(outcome.response.succeeded).toBe(993);
    expect(outcome.response.failed).toBe(2);
    expect(outcome.response.denied).toBe(5);
    expect(outcome.response.results).toHaveLength(2);

    const notice = formatBulkCommandChunkFailureNotice(
      'Bulk acknowledge',
      outcome.response,
      outcome.abortedTargets,
      outcome.chunkError,
    );
    expect(notice.kind).toBe('error');
    expect(show(notice.message)).toBe(
      'Bulk acknowledge: 993 succeeded, 202 failed, 5 denied (gateway timeout)',
    );
  });

  it('maps internal brok types to human-readable categories and supports v: palette prefix', () => {
    expect(classifyBrokEvent('update_service_status').category).toBe('check');
    expect(classifyBrokEvent('update_host_status').category).toBe('check');
    expect(classifyBrokEvent('notification').category).toBe('alert');
    expect(classifyBrokEvent('state_change').category).toBe('state_change');
    expect(matchesBrokStreamFilter({ type: 'update_service_status' }, 'checks')).toBe(true);
    expect(matchesBrokStreamFilter({ type: 'notification' }, 'alerts')).toBe(true);
    expect(matchesBrokStreamFilter({ type: 'state_change' }, 'state_changes')).toBe(true);
    expect(matchesBrokStreamFilter({ type: 'notification' }, 'checks')).toBe(false);

    expect(parsePaletteQuery('v:NOC')).toEqual({ mode: 'dashboards', term: 'NOC', raw: 'v:NOC' });
    expect(parsePaletteQuery('V: exec')).toEqual({
      mode: 'dashboards',
      term: 'exec',
      raw: 'V: exec',
    });
  });
});

describe('Cycle 6B Track 3 — NodeMosaic Touch Preview & Interactive ToneLegend', () => {
  const sampleNodes = [
    exploreNode('Paris', { unhandled: 2, unhandled_critical: 2 }),
    exploreNode('Lyon', { unhandled: 1, unhandled_warning: 1 }),
    exploreNode('Nice', { handled_problems: 3 }),
    exploreNode('Bordeaux'),
  ];

  it('previews on 1st touch tap with Open/Inspect CTAs, navigates on 2nd touch tap, and drills in immediately on desktop click', () => {
    renderAt(
      <NodeMosaic
        nodes={sampleNodes}
        level="realm"
        selection={{}}
        linkFor={(node) => `/explore?realm=${node.key}`}
      />,
      '/explore?by=realm&view=mosaic',
      false,
    );

    const parisSquare = screen.getByRole('link', { name: 'Paris: 2 to handle' });
    const lyonSquare = screen.getByRole('link', { name: 'Lyon: 1 to handle' });

    // 1st touch tap (via pointerType === 'touch'): previews Paris in anchored preview bar without navigating
    fireEvent(
      parisSquare,
      Object.assign(new Event('pointerdown', { bubbles: true }), { pointerType: 'touch' }),
    );
    fireEvent.click(parisSquare);
    expect(where()).toBe('/explore?by=realm&view=mosaic');
    expect(parisSquare).toHaveAttribute('data-mosaic-selected', 'true');

    const previewBar = screen.getByTestId('mosaic-preview-bar');
    expect(within(previewBar).getByText('Paris')).toBeInTheDocument();
    expect(within(previewBar).getByRole('link', { name: 'Open' })).toHaveAttribute(
      'href',
      '/explore?realm=Paris',
    );
    expect(within(previewBar).getByRole('link', { name: 'Inspect' })).toHaveAttribute(
      'href',
      expect.stringContaining('inspect=group'),
    );

    // 2nd touch tap on the same square navigates in
    fireEvent(
      parisSquare,
      Object.assign(new Event('pointerdown', { bubbles: true }), { pointerType: 'touch' }),
    );
    fireEvent.click(parisSquare);
    expect(where()).toBe('/explore?realm=Paris');

    // Desktop click on another square navigates immediately on 1st click
    fireEvent.click(lyonSquare);
    expect(where()).toBe('/explore?realm=Lyon');
  });

  it('filters visible squares when clicking ToneLegend pills and clears on second click', () => {
    renderAt(
      <NodeMosaic
        nodes={sampleNodes}
        level="realm"
        selection={{}}
        linkFor={(node) => `/explore?realm=${node.key}`}
      />,
      '/explore?by=realm&view=mosaic',
      false,
    );

    const legend = screen.getByRole('group', { name: 'Filter by state tone' });
    const criticalPill = within(legend).getByRole('button', { name: /Critical/i });
    const handledPill = within(legend).getByRole('button', { name: /Handled/i });

    expect(screen.getByRole('link', { name: 'Paris: 2 to handle' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Bordeaux: All well' })).toBeInTheDocument();

    // Filter to Critical
    fireEvent.click(criticalPill);
    expect(criticalPill).toHaveAttribute('aria-pressed', 'true');
    expect(screen.getByRole('link', { name: 'Paris: 2 to handle' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Bordeaux: All well' })).not.toBeInTheDocument();

    // Switch to Handled
    fireEvent.click(handledPill);
    expect(handledPill).toHaveAttribute('aria-pressed', 'true');
    expect(criticalPill).toHaveAttribute('aria-pressed', 'false');
    expect(screen.getByRole('link', { name: 'Nice: 3 problems' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Paris: 2 to handle' })).not.toBeInTheDocument();

    // Click active pill again to clear filter
    fireEvent.click(handledPill);
    expect(handledPill).toHaveAttribute('aria-pressed', 'false');
    expect(screen.getByRole('link', { name: 'Paris: 2 to handle' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Bordeaux: All well' })).toBeInTheDocument();
  });
});

describe('Cycle 6B Track 3 — ExplorerPage KPI Drill-Down, j/k/Enter/i Keyboard Nav & Pause Toggle', () => {
  it('supports clickable summary KPIs, j/k/Enter/i navigation (ignoring inputs), and Pause/Resume auto-refresh', async () => {
    const exploreSpy = vi.spyOn(exploreApi, 'explore').mockImplementation(({ groupBy }) =>
      Promise.resolve(
        groupBy === 'realm'
          ? exploreResponse(
              'realm',
              [
                exploreNode('Paris', { unhandled: 2, unhandled_critical: 2 }),
                exploreNode('Lyon', { unhandled: 0, handled_problems: 1 }),
              ],
              {
                summary: exploreNode('all', {
                  unhandled: 2,
                  handled_problems: 1,
                  impacts: 4,
                  hosts_down: 1,
                  hosts_total: 10,
                  services_critical: 2,
                  services_warning: 1,
                  services_total: 50,
                }),
              },
            )
          : exploreResponse(groupBy, [exploreNode('db-1', { object: exploreObject('db-1') })]),
      ),
    );
    vi.spyOn(exploreApi, 'diagnosis').mockResolvedValue(diagnosisOf('db-1'));

    renderAt(<ExplorerPage user={operatorUser} />, '/explore?by=realm');
    expect(await screen.findByRole('link', { name: 'Paris' })).toBeInTheDocument();

    // Pause / Resume auto-refresh toggle
    const pauseBtn = screen.getByRole('button', { name: 'Pause auto-refresh' });
    expect(pauseBtn).toHaveAttribute('aria-pressed', 'false');
    fireEvent.click(pauseBtn);
    expect(screen.getByText('Paused')).toBeInTheDocument();
    const resumeBtn = screen.getByRole('button', { name: 'Resume auto-refresh' });
    expect(resumeBtn).toHaveAttribute('aria-pressed', 'true');
    const callsBeforeResume = exploreSpy.mock.calls.length;
    fireEvent.click(resumeBtn);
    await waitFor(() => expect(exploreSpy.mock.calls.length).toBeGreaterThan(callsBeforeResume));
    expect(screen.queryByText('Paused')).not.toBeInTheDocument();

    // Typing j/i inside search input must NOT trigger keyboard navigation
    const searchInput = screen.getByPlaceholderText('Find by name…');
    fireEvent.keyDown(searchInput, { key: 'j' });
    expect(document.querySelector('[data-explorer-active="true"]')).toBeNull();

    // j highlights Paris, j moves to Lyon, k moves back to Paris
    fireEvent.keyDown(window, { key: 'j' });
    expect(document.querySelector('[data-explorer-active="true"]')).toHaveTextContent('Paris');
    fireEvent.keyDown(window, { key: 'j' });
    expect(document.querySelector('[data-explorer-active="true"]')).toHaveTextContent('Lyon');
    fireEvent.keyDown(window, { key: 'k' });
    expect(document.querySelector('[data-explorer-active="true"]')).toHaveTextContent('Paris');

    // i inspects Paris in InspectorPanel without leaving /explore
    fireEvent.keyDown(window, { key: 'i' });
    expect(where()).toContain('inspect=group?realm=Paris');
    fireEvent.keyDown(window, { key: 'Escape' });

    // Enter drills into Paris
    fireEvent.keyDown(window, { key: 'Enter' });
    expect(where()).toBe('/explore?realm=Paris');

    // Summary KPI figures are clickable links with exact drill-down destinations
    const summarySection = screen.getByRole('region', { name: 'Summary' });
    expect(within(summarySection).getByRole('link', { name: /to handle/i })).toHaveAttribute(
      'href',
      expect.stringContaining('show=unhandled'),
    );
    expect(within(summarySection).getByRole('link', { name: /Handled/i })).toHaveAttribute(
      'href',
      expect.stringContaining('/problems?realm=Paris&handled=true'),
    );
    expect(within(summarySection).getByRole('link', { name: /Hosts down/i })).toHaveAttribute(
      'href',
      expect.stringContaining('state=DOWN'),
    );
    expect(
      within(summarySection).getByRole('link', { name: /Services in trouble/i }),
    ).toHaveAttribute('href', expect.stringContaining('by=service'));
  });
  it('honors /problems?handled=true filter from Explorer Handled KPI and keeps handled/unhandled mutually exclusive', async () => {
    const groupsSpy = vi
      .spyOn(exploreApi, 'problemGroups')
      .mockResolvedValue(problemGroups([]));
    vi.spyOn(api, 'getFilterValues').mockResolvedValue({
      realms: ['Paris'],
      host_groups: [],
      service_groups: [],
    });

    renderAt(<ProblemsPage user={operatorUser} />, '/problems?realm=Paris&handled=true', false);

    const handledBox = await screen.findByRole('checkbox', { name: 'Handled only' });
    const unhandledBox = screen.getByRole('checkbox', { name: 'Only what nobody handles' });
    expect(handledBox).toBeChecked();
    expect(unhandledBox).not.toBeChecked();

    await waitFor(() =>
      expect(groupsSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          selection: { realm: 'Paris' },
          handled: true,
          unhandled: false,
        }),
      ),
    );

    // Toggling unhandled clears handled automatically
    fireEvent.click(unhandledBox);
    expect(unhandledBox).toBeChecked();
    expect(handledBox).not.toBeChecked();
    expect(where()).toContain('unhandled=true');
    expect(where()).not.toMatch(/[?&]handled=/);
  });
});

describe('Cycle 6B Track 3 — EventConsolePage High-Speed NOC Triage', () => {
  it('supports Pause/Resume, server+client time-range filter keeping open problems, active chips + Clear all, expandable messages, Quick Snooze (s), CSV export, disabled historical checkboxes & api.bulkCommand', async () => {
    const now = Date.now();
    const longMsg = `${'CRITICAL - upstream gateway timeout on shard '.repeat(3)}\nstack trace line 2`;
    const eventsFixture: ConsoleEvent[] = [
      {
        id: 'ev-prob-recent',
        kind: 'problem',
        object_type: 'service',
        host_name: 'pay-01',
        service_desc: 'Checkout',
        state: 'CRITICAL',
        message: longMsg,
        occurred_at: new Date(now - 20 * 60_000).toISOString(),
        acknowledged: false,
        in_downtime: false,
      },
      {
        id: 'ev-prob-chronic',
        kind: 'problem',
        object_type: 'service',
        host_name: 'db-chronic',
        service_desc: 'Lag',
        state: 'CRITICAL',
        message: 'CRITICAL - open for 48h',
        occurred_at: new Date(now - 48 * 60 * 60_000).toISOString(),
        acknowledged: false,
        in_downtime: false,
      },
      {
        id: 'ev-hist-old',
        kind: 'state_change',
        object_type: 'host',
        host_name: 'legacy-01',
        state: 'OK',
        message: '=SUM(A1:A2) recovered',
        occurred_at: new Date(now - 10 * 60 * 60_000).toISOString(),
        acknowledged: false,
        in_downtime: false,
      },
    ];

    const eventsSpy = vi.spyOn(enterpriseApi, 'events').mockResolvedValue({
      total: 3,
      open_problems_count: 2,
      events: eventsFixture,
    });
    const ackSpy = vi.spyOn(api, 'acknowledge').mockResolvedValue({ ok: true });
    const bulkSpy = vi.spyOn(api, 'bulkCommand').mockResolvedValue({
      action: 'acknowledge',
      requested: 2,
      succeeded: 1,
      failed: 0,
      denied: 1,
      results: [
        { host_name: 'db-chronic', service_desc: 'Lag', status: 'ok' },
        {
          host_name: 'pay-01',
          service_desc: 'Checkout',
          status: 'denied',
          error: 'outside contact scope',
        },
      ],
    });

    const downloadCsvSpy = vi
      .spyOn(bulkActions, 'downloadCsvFile')
      .mockImplementation(() => undefined);

    renderAt(<EventConsolePage user={operatorUser} />, '/events');
    await screen.findByText('pay-01');
    expect(screen.getByText('db-chronic')).toBeInTheDocument();
    expect(screen.getByText('legacy-01')).toBeInTheDocument();

    // Pause / Resume + manual Refresh still works while paused
    fireEvent.click(screen.getByRole('button', { name: 'Pause auto-refresh' }));
    expect(screen.getByText('Paused')).toBeInTheDocument();
    const callsWhilePaused = eventsSpy.mock.calls.length;
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }));
    await waitFor(() => expect(eventsSpy.mock.calls.length).toBeGreaterThan(callsWhilePaused));
    fireEvent.click(screen.getByRole('button', { name: 'Resume auto-refresh' }));
    expect(screen.queryByText('Paused')).not.toBeInTheDocument();

    // Expandable multi-line message with full title tooltip
    const msgBtn = screen.getByRole('button', { name: /CRITICAL - upstream gateway/i });
    expect(msgBtn).toHaveAttribute('title', longMsg);
    expect(msgBtn).toHaveAttribute('aria-expanded', 'false');
    fireEvent.click(msgBtn);
    expect(msgBtn).toHaveAttribute('aria-expanded', 'true');
    expect(msgBtn.querySelector('.whitespace-pre-wrap')).not.toBeNull();

    // Historical row checkbox is disabled with explicit tooltip
    const histCheckbox = screen.getByLabelText('Select legacy-01');
    expect(histCheckbox).toBeDisabled();
    expect(histCheckbox).toHaveAttribute('title', 'Historical event — not an active problem');

    // URL-synced time range (1h) sends from='1h' to server, filters out 10h-old history,
    // and ALWAYS keeps the 48h-old open problem visible!
    const timeGroup = screen.getByRole('group', { name: 'Time range' });
    fireEvent.click(within(timeGroup).getByRole('button', { name: '1h' }));
    expect(where()).toContain('range=1h');
    await waitFor(() =>
      expect(eventsSpy).toHaveBeenCalledWith(expect.objectContaining({ from: '1h' })),
    );
    expect(await screen.findByText('pay-01')).toBeInTheDocument();
    expect(screen.getByText('db-chronic')).toBeInTheDocument();
    expect(screen.queryByText('legacy-01')).not.toBeInTheDocument();

    const chips = screen.getByTestId('event-console-active-chips');
    expect(within(chips).getByText('Time range: 1h')).toBeInTheDocument();

    // Formula-safe CSV export exports currently visible events (including chronic open problem, excluding old history)
    fireEvent.click(screen.getByRole('button', { name: 'Export CSV' }));
    expect(downloadCsvSpy).toHaveBeenCalledTimes(1);
    const [filename, csvText] = downloadCsvSpy.mock.calls[0] ?? ['', ''];
    expect(filename).toBe('fushinban-events.csv');
    expect(csvText).toContain('pay-01');
    expect(csvText).toContain('db-chronic');
    expect(csvText).not.toContain('legacy-01');

    // Quick Snooze via `s` keyboard shortcut on highlighted row
    fireEvent.keyDown(window, { key: 'j' });
    fireEvent.keyDown(window, { key: 's' });
    fireEvent.click(await screen.findByRole('menuitem', { name: /Snooze 2h/i }));
    await waitFor(() => expect(ackSpy).toHaveBeenCalledTimes(1));
    expect(ackSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        object_type: 'service',
        host_name: 'pay-01',
        service_desc: 'Checkout',
        notify: false,
      }),
    );

    // Single-call api.bulkCommand with denied reporting
    fireEvent.click(screen.getByLabelText('Select all visible events'));
    fireEvent.click(screen.getByRole('button', { name: /Bulk Ack/i }));
    const ackDialog = screen.getByRole('dialog');
    fireEvent.click(within(ackDialog).getByRole('button', { name: 'Apply to 2' }));
    await waitFor(() => expect(bulkSpy).toHaveBeenCalledTimes(1));
    expect(bulkSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        action: 'acknowledge',
        targets: [
          { host_name: 'pay-01', service_desc: 'Checkout' },
          { host_name: 'db-chronic', service_desc: 'Lag' },
        ],
      }),
    );
    expect(screen.getByRole('alert')).toHaveTextContent(
      'Bulk acknowledge: 1 succeeded, 1 denied (pay-01/Checkout: outside contact scope)',
    );

    // Clear all resets active filter chips & restores older events
    fireEvent.click(within(chips).getByRole('button', { name: 'Clear all' }));
    expect(where()).toBe('/events');
    await waitFor(() => expect(screen.getByText('legacy-01')).toBeInTheDocument());
  });

  it('reports partial chunk failures via formatBulkCommandChunkFailureNotice and still refreshes when earlier chunks succeeded', async () => {
    const eventsSpy = vi.spyOn(enterpriseApi, 'events').mockResolvedValue({
      total: 1,
      open_problems_count: 1,
      events: [
        {
          id: 'ev-prob-1',
          kind: 'problem',
          object_type: 'service',
          host_name: 'pay-01',
          service_desc: 'Checkout',
          state: 'CRITICAL',
          message: 'CRITICAL',
          occurred_at: '2027-01-02T11:30:00Z',
          acknowledged: false,
          in_downtime: false,
        },
      ],
    });
    vi.spyOn(bulkActions, 'executeBulkCommand').mockResolvedValue({
      response: {
        action: 'force_check',
        requested: 1000,
        succeeded: 998,
        failed: 2,
        denied: 0,
        results: [],
      },
      completedChunks: 2,
      abortedTargets: 200,
      chunkError: new Error('chunk 3 failed'),
    });

    renderAt(<EventConsolePage user={operatorUser} />, '/events');
    await screen.findByText('pay-01');
    const callsBeforeBulk = eventsSpy.mock.calls.length;

    fireEvent.click(screen.getByLabelText('Select all visible events'));
    fireEvent.click(screen.getByRole('button', { name: /Bulk Recheck/i }));

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Bulk recheck: 998 succeeded, 202 failed (chunk 3 failed)',
    );
    await waitFor(() => expect(eventsSpy.mock.calls.length).toBeGreaterThan(callsBeforeBulk));
  });
});

describe('Cycle 6B Track 3 — TacticalOverviewPage Brok Badges/Filter Chips & Output Tooltip', () => {
  const overviewFixture: OverviewStats = {
    total_hosts: 5,
    total_services: 12,
    hosts_by_state: { UP: 4, DOWN: 1 },
    services_by_state: { OK: 11, CRITICAL: 1 },
    root_problems: 1,
    impacted_nodes: 2,
    unhandled_problems: 1,
    bp_rule_services: 1,
    daemons_healthy: 6,
    daemons_total: 6,
    top_impacts: [
      {
        object_type: 'service',
        host_name: 'edge-gw-01',
        service_desc: 'HTTPS',
        realm: 'EU',
        state: 'CRITICAL',
        state_type: 1,
        business_impact: 5,
        effective_business_impact: 5,
        impacts: ['web-01'],
        acknowledged: false,
        in_downtime: false,
        flapping: false,
        output: 'CRITICAL - TLS handshake timeout after 10s on upstream edge proxy pool',
      },
    ],
  };

  const topoFixture: TopologySnapshot = {
    config_hash: 'abc12345',
    source: 'demo',
    realms: [{ name: 'EU', default: true }],
    daemons: [],
  };

  it('renders human-readable brok badges, filters via Checks/State Changes/Alerts chips, and sets title tooltip on BI output', async () => {
    vi.spyOn(api, 'overview').mockResolvedValue(overviewFixture);
    vi.spyOn(api, 'topology').mockResolvedValue(topoFixture);
    vi.spyOn(exploreApi, 'problemGroups').mockResolvedValue(problemGroups([]));
    vi.spyOn(exploreApi, 'explore').mockImplementation(({ groupBy }) =>
      Promise.resolve(exploreResponse(groupBy, [])),
    );

    const streamEvents: StreamEvent[] = [
      {
        type: 'update_service_status',
        timestamp: '2027-01-02T10:00:00Z',
        source: 'sched-1',
        data: { host_name: 'web-01', description: 'HTTP' },
      },
      {
        type: 'update_host_status',
        timestamp: '2027-01-02T10:00:01Z',
        source: 'sched-1',
        data: { name: 'core-01' },
      },
      {
        type: 'state_change',
        timestamp: '2027-01-02T10:00:02Z',
        source: 'sched-1',
        data: { host_name: 'db-01', description: 'PG' },
      },
      {
        type: 'notification',
        timestamp: '2027-01-02T10:00:03Z',
        source: 'react-1',
        data: { host_name: 'pay-01', description: 'TLS' },
      },
    ];
    vi.spyOn(sse, 'useStreamEvents').mockReturnValue(streamEvents);

    renderAt(<TacticalOverviewPage />, '/', false);
    await screen.findByRole('heading', { name: 'Live Brok Stream' });

    // Human-readable badges with raw brok type preserved in title tooltip
    expect(screen.getByText('Service Check')).toHaveAttribute('title', 'update_service_status');
    expect(screen.getByText('Host Check')).toHaveAttribute('title', 'update_host_status');
    expect(screen.getByText('State Change')).toHaveAttribute('title', 'state_change');
    expect(screen.getByText('Alert')).toHaveAttribute('title', 'notification');

    // Filter chips: Alerts -> only notification visible
    const filterGroup = screen.getByRole('group', { name: 'Filter stream events' });
    fireEvent.click(within(filterGroup).getByRole('button', { name: 'Alerts' }));
    expect(screen.getByText('pay-01 / TLS')).toBeInTheDocument();
    expect(screen.queryByText('web-01 / HTTP')).not.toBeInTheDocument();

    // Filter chips: Checks -> Service Check + Host Check visible
    fireEvent.click(within(filterGroup).getByRole('button', { name: 'Checks' }));
    expect(screen.getByText('web-01 / HTTP')).toBeInTheDocument();
    expect(screen.getByText('core-01')).toBeInTheDocument();
    expect(screen.queryByText('pay-01 / TLS')).not.toBeInTheDocument();

    // Filter chips: State Changes -> State Change visible
    fireEvent.click(within(filterGroup).getByRole('button', { name: 'State Changes' }));
    expect(screen.getByText('db-01 / PG')).toBeInTheDocument();
    expect(screen.queryByText('core-01')).not.toBeInTheDocument();

    // Top Root Problems by BI shows full title tooltip on truncated output
    fireEvent.click(screen.getByRole('button', { name: 'By BI' }));
    const outputCell = screen.getByTitle(
      'CRITICAL - TLS handshake timeout after 10s on upstream edge proxy pool',
    );
    expect(outputCell).toBeInTheDocument();
  });
});

describe('Cycle 6B Track 3 — GlobalSearchModal Lazy Dashboard Indexing & v: Prefix', () => {
  const savedDashboards: SavedView[] = [
    {
      id: 'dash-payments',
      name: 'Payments NOC Wall',
      kind: 'portal',
      owner: 'alice',
      shared: true,
      filters: {},
      layout: {},
      created_at: '2027-01-01T00:00:00Z',
      updated_at: '2027-01-01T00:00:00Z',
    },
    {
      id: 'dash-edge',
      name: 'Edge Routing Overview',
      kind: 'portal',
      owner: 'bob',
      shared: true,
      filters: {},
      layout: {},
      created_at: '2027-01-01T00:00:00Z',
      updated_at: '2027-01-01T00:00:00Z',
    },
  ];

  const navItems = [
    { to: '/', label: msg('Overview') },
    { to: '/explore', label: msg('Explorer') },
  ];

  it('lazily loads and caches Saved Dashboards when modal opens and supports v: and plain-text jump', async () => {
    const listViewsSpy = vi
      .spyOn(enterpriseApi, 'listViews')
      .mockResolvedValue(savedDashboards);
    vi.spyOn(api, 'hostsPage').mockResolvedValue({ items: [], total: 0, limit: 8 });
    vi.spyOn(api, 'servicesPage').mockResolvedValue({ items: [], total: 0, limit: 8 });
    vi.spyOn(api, 'getFilterValues').mockResolvedValue({
      realms: [],
      host_groups: [],
      service_groups: [],
    });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const onClose = vi.fn();
    const { rerender } = render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/']}>
          <Where />
          <GlobalSearchModal open={false} onClose={onClose} navItems={navItems} />
        </MemoryRouter>
      </QueryClientProvider>,
    );

    // Never fetches while modal is closed
    expect(listViewsSpy).not.toHaveBeenCalled();

    // Opening modal lazily fetches & displays Dashboards section immediately
    rerender(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/']}>
          <Where />
          <GlobalSearchModal open onClose={onClose} navItems={navItems} />
        </MemoryRouter>
      </QueryClientProvider>,
    );

    const listbox = screen.getByRole('listbox', { name: 'Quick search results' });
    expect(await within(listbox).findByText('Payments NOC Wall')).toBeInTheDocument();
    expect(within(listbox).getByText('Dashboards')).toBeInTheDocument();
    expect(listViewsSpy).toHaveBeenCalledTimes(1);

    // Filter with v: prefix and jump via Enter
    const input = screen.getByLabelText('Search pages, hosts, and services');
    fireEvent.change(input, { target: { value: 'v:Edge' } });
    expect(within(listbox).getByText('Edge Routing Overview')).toBeInTheDocument();
    expect(within(listbox).queryByText('Payments NOC Wall')).not.toBeInTheDocument();

    fireEvent.keyDown(input, { key: 'Enter' });
    expect(where()).toBe('/portals?view=dash-edge');
    expect(onClose).toHaveBeenCalledTimes(1);

    // Plain-text search also surfaces matching Dashboards without re-fetching (cached!)
    fireEvent.change(input, { target: { value: 'Payments' } });
    expect(within(listbox).getByText('Payments NOC Wall')).toBeInTheDocument();
    expect(listViewsSpy).toHaveBeenCalledTimes(1);
  });
});
