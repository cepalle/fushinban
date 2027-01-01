// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it, beforeEach, vi } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import {
  buildHistoryCsv,
  buildHostsCsv,
  buildProblemsCsv,
  buildServicesCsv,
  downloadCsvFile,
} from '../utils/bulkActions';
import {
  DATE_FORMAT_STORAGE_KEY,
  formatNagiosDate,
  setDateFormat,
  useDateFormat,
} from '../utils/dateFormat';
import { ObjectBrowser } from '../components/config/ObjectBrowser';
import { StateHistoryCard } from '../components/detail/StateHistoryCard';
import type {
  ConfigObjectsResponse,
  HostStatus,
  ProblemSummary,
  ServiceStatus,
  StateHistoryEntry,
} from '../api/types';

function DateFormatProbe({ ts }: { ts: string }) {
  const [fmt, setFmt] = useDateFormat();
  return (
    <div>
      <span data-testid="probe-fmt">{fmt}</span>
      <span data-testid="probe-val">{formatNagiosDate(ts, fmt)}</span>
      <button type="button" onClick={() => setFmt('strict-iso8601')}>
        Set strict
      </button>
    </div>
  );
}

describe('Dates, groups, and CSV exports', () => {
  beforeEach(() => {
    localStorage.clear();
    setDateFormat('iso8601');
  });

  it('formats timestamps in all four Nagios 4 date_format styles', () => {
    const sample = new Date('2026-04-09T14:05:07Z');
    const pad = (n: number) => String(n).padStart(2, '0');
    const yyyy = sample.getFullYear();
    const mm = pad(sample.getMonth() + 1);
    const dd = pad(sample.getDate());
    const hh = pad(sample.getHours());
    const min = pad(sample.getMinutes());
    const ss = pad(sample.getSeconds());

    expect(formatNagiosDate(sample, 'strict-iso8601')).toBe('2026-04-09T14:05:07Z');
    expect(formatNagiosDate(sample, 'iso8601')).toBe(`${yyyy}-${mm}-${dd} ${hh}:${min}:${ss}`);
    expect(formatNagiosDate(sample, 'us')).toBe(`${mm}-${dd}-${yyyy} ${hh}:${min}:${ss}`);
    expect(formatNagiosDate(sample, 'euro')).toBe(`${dd}-${mm}-${yyyy} ${hh}:${min}:${ss}`);
    expect(formatNagiosDate('', 'iso8601')).toBe('—');
    expect(formatNagiosDate('not-a-date', 'us')).toBe('—');
  });

  it('persists date_format in localStorage and reacts immediately via useDateFormat', () => {
    render(<DateFormatProbe ts="2026-04-09T14:05:07Z" />);
    expect(screen.getByTestId('probe-fmt')).toHaveTextContent('iso8601');

    fireEvent.click(screen.getByRole('button', { name: 'Set strict' }));
    expect(localStorage.getItem(DATE_FORMAT_STORAGE_KEY)).toBe('strict-iso8601');
    expect(screen.getByTestId('probe-fmt')).toHaveTextContent('strict-iso8601');
    expect(screen.getByTestId('probe-val')).toHaveTextContent('2026-04-09T14:05:07Z');
  });

  it('builds formula-safe RFC 4180 CSV exports for hosts, services, problems, and history', () => {
    const hosts: HostStatus[] = [
      {
        name: 'web-01',
        display_name: 'Web 01',
        alias: '=HYPERLINK("http://evil")',
        address: '10.0.0.1',
        realm: 'All',
        state: 0,
        state_type: 1,
        attempt: 1,
        max_attempts: 3,
        is_problem: false,
        is_impact: false,
        business_impact: 3,
        effective_business_impact: 3,
        acknowledged: false,
        in_downtime: false,
        flapping: false,
        percent_state_change: 0,
        active_checks_enabled: true,
        passive_checks_enabled: true,
        notifications_enabled: true,
        output: 'OK - ping, ok',
        latency_ms: 1,
        execution_time_ms: 2,
        updated_at: '2026-04-09T14:00:00Z',
        last_check: '2026-04-09T14:00:00Z',
      },
    ];
    const hostsCsv = buildHostsCsv(hosts);
    expect(hostsCsv).toContain('"\'=HYPERLINK(""http://evil"")"');
    expect(hostsCsv).toContain('"OK - ping, ok"');
    expect(hostsCsv).toContain(',UP,HARD,');

    const services: ServiceStatus[] = [
      {
        host_name: 'web-01',
        description: 'HTTP',
        display_name: 'HTTP',
        realm: 'All',
        state: 2,
        state_type: 1,
        attempt: 3,
        max_attempts: 3,
        is_problem: true,
        is_impact: false,
        bp_rule: '',
        business_impact: 4,
        effective_business_impact: 4,
        acknowledged: false,
        in_downtime: false,
        flapping: false,
        percent_state_change: 0,
        active_checks_enabled: true,
        passive_checks_enabled: true,
        notifications_enabled: true,
        output: '+CRITICAL',
        latency_ms: 1,
        execution_time_ms: 2,
        updated_at: '2026-04-09T14:00:00Z',
        last_check: '2026-04-09T14:00:00Z',
      },
    ];
    const servicesCsv = buildServicesCsv(services);
    expect(servicesCsv).toContain(',CRITICAL,HARD,');
    expect(servicesCsv).toContain("'+CRITICAL");

    const problems: ProblemSummary[] = [
      {
        object_type: 'service',
        host_name: 'web-01',
        service_desc: 'HTTP',
        realm: 'All',
        state: 'CRITICAL',
        state_type: 1,
        business_impact: 4,
        effective_business_impact: 4,
        impacts: ['app-1', 'app-2'],
        acknowledged: false,
        in_downtime: false,
        flapping: false,
        output: '@alert',
      },
    ];
    expect(buildProblemsCsv(problems)).toContain("'@alert");

    expect(
      buildHistoryCsv('state', [
        {
          id: 1,
          object_type: 'service',
          host_name: 'web-01',
          service_desc: 'HTTP',
          state: 'WARNING',
          state_type: 0,
          attempt: 1,
          output: 'WARN - slow',
          occurred_at: '2026-04-09T14:00:00Z',
        },
      ]),
    ).toContain(',WARNING,SOFT,1,WARN - slow');

    expect(
      buildHistoryCsv('notification', [
        {
          id: 2,
          object_type: 'host',
          host_name: 'web-01',
          notification_type: 'PROBLEM',
          state: 'DOWN',
          contact_name: 'alice',
          command_name: 'notify-email',
          output: 'sent',
          success: true,
          occurred_at: '2026-04-09T14:01:00Z',
        },
      ]),
    ).toContain('PROBLEM,host,web-01,,alice,notify-email,sent');

    expect(
      buildHistoryCsv('audit', [
        {
          id: 3,
          actor: 'admin',
          action: 'ACK',
          target: 'web-01',
          details: { note: '=1+1' },
          occurred_at: '2026-04-09T14:02:00Z',
        },
      ]),
    ).toContain('admin,ACK,web-01,"{""note"":""=1+1""}"');
  });

  it('renders Hostgroups and Servicegroups tabs with deep links in ObjectBrowser', async () => {
    const cfg: ConfigObjectsResponse = {
      hash: 'abc',
      source: 'test',
      loaded_at: '2026-04-09T14:00:00Z',
      host_groups: [
        { name: 'web-servers', alias: 'Web Tier', members: ['web-01'], hostgroup_members: ['edge'] },
      ],
      service_groups: [
        {
          name: 'http-checks',
          alias: 'HTTP Services',
          members: [{ host_name: 'web-01', description: 'HTTP' }],
        },
      ],
    };

    render(
      <MemoryRouter>
        <ObjectBrowser cfg={cfg} />
      </MemoryRouter>,
    );

    fireEvent.click(screen.getByRole('tab', { name: /Hostgroups/i }));
    await waitFor(() => {
      expect(screen.getByRole('link', { name: 'web-servers' })).toHaveAttribute(
        'href',
        '/hosts?hostgroup=web-servers',
      );
      expect(screen.getByRole('link', { name: 'web-01' })).toHaveAttribute('href', '/hosts/web-01');
    });

    fireEvent.click(screen.getByRole('tab', { name: /Servicegroups/i }));
    await waitFor(() => {
      expect(screen.getByRole('link', { name: 'http-checks' })).toHaveAttribute(
        'href',
        '/services?servicegroup=http-checks',
      );
      expect(screen.getByRole('link', { name: 'web-01 / HTTP' })).toHaveAttribute(
        'href',
        '/services/web-01/HTTP',
      );
    });

    // Filtering should hide non-matching groups.
    fireEvent.change(screen.getByLabelText('Filter compiled objects'), {
      target: { value: 'does-not-exist' },
    });
    await waitFor(() => {
      expect(screen.getByText('No servicegroups match the current filter.')).toBeInTheDocument();
    });
  });

  it('renders horizontal SVG timeline with hover readout and formatted timestamps in StateHistoryCard', () => {
    setDateFormat('strict-iso8601');
    const history: StateHistoryEntry[] = [
      {
        id: 2,
        object_type: 'service',
        host_name: 'web-01',
        service_desc: 'HTTP',
        state: 'OK',
        state_type: 1,
        attempt: 1,
        output: 'OK - recovered',
        occurred_at: '2026-04-09T14:10:00Z',
      },
      {
        id: 1,
        object_type: 'service',
        host_name: 'web-01',
        service_desc: 'HTTP',
        state: 'CRITICAL',
        state_type: 1,
        attempt: 3,
        output: 'CRITICAL - timeout',
        occurred_at: '2026-04-09T14:00:00Z',
      },
    ];

    render(
      <StateHistoryCard
        title="State History"
        emptyLabel="No transitions."
        history={history}
        objectType="service"
      />,
    );

    const timeline = screen.getByTestId('state-history-timeline');
    const rects = timeline.querySelectorAll('rect');
    expect(rects).toHaveLength(2);
    expect(rects[0]?.getAttribute('fill')).toBe('#f43f5e'); // CRITICAL
    expect(rects[1]?.getAttribute('fill')).toBe('#10b981'); // OK

    // Hovering first segment displays its state label, duration, and formatted timestamp.
    if (!rects[0]) throw new Error('expected first timeline rect');
    fireEvent.mouseEnter(rects[0]);
    expect(timeline.textContent).toContain('CRITICAL (HARD) · 10m · 2026-04-09T14:00:00Z');

    // List rows also respect strict-iso8601 date_format.
    expect(screen.getByText('2026-04-09T14:10:00Z')).toBeInTheDocument();
  });

  it('triggers downloadCsvFile safely and restores URL helpers', () => {
    const createSpy = vi.fn(() => 'blob:mock');
    const revokeSpy = vi.fn();
    Object.defineProperty(URL, 'createObjectURL', { value: createSpy, configurable: true });
    Object.defineProperty(URL, 'revokeObjectURL', { value: revokeSpy, configurable: true });
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
    try {
      downloadCsvFile('fushinban-test.csv', buildHostsCsv([]));
      expect(createSpy).toHaveBeenCalledTimes(1);
      expect(clickSpy).toHaveBeenCalledTimes(1);
    } finally {
      clickSpy.mockRestore();
      vi.restoreAllMocks();
    }
  });
});
