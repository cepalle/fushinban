// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import type { PerfdataBatchSeries } from '../../../api/enterprise';
import { readSeries } from '../measureSeries';
import { SeriesChart } from './SeriesChart';

function makeBatchSeries(
  host: string,
  metric: string,
  values: readonly (readonly [minute: number, value: number])[],
  opts?: { uom?: string; warn?: number; crit?: number },
): PerfdataBatchSeries {
  return {
    host,
    service: 'HTTP',
    metric,
    label: `${host} / ${metric}`,
    points: values.map(([minute, value]) => ({
      time: new Date(Date.UTC(2027, 0, 1, 10, minute)).toISOString(),
      host_name: host,
      service_desc: 'HTTP',
      metric,
      value,
      uom: opts?.uom ?? 'ms',
      ...(opts?.warn !== undefined ? { warn: opts.warn } : {}),
      ...(opts?.crit !== undefined ? { crit: opts.crit } : {}),
    })),
  };
}

function renderInRouter(ui: React.ReactElement) {
  return render(<MemoryRouter>{ui}</MemoryRouter>);
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe('SeriesChart enhancements', () => {
  it('renders single-series warn/crit thresholds, off-scale toggle, stats, and theme-aware floating tooltip', () => {
    const series = readSeries([
      makeBatchSeries(
        'web-01',
        'rta',
        [
          [0, 10],
          [15, 20],
          [30, 30],
          [45, 40],
          [60, 50],
        ],
        { uom: 'ms', warn: 80, crit: 120 },
      ),
    ]);

    renderInRouter(<SeriesChart series={series} />);

    // Stats displayed in legend: min 10, avg 30, p95 48, max 50, last 50
    expect(screen.getByText(/min:\s*10 ms/)).toBeInTheDocument();
    expect(screen.getByText(/avg:\s*30 ms/)).toBeInTheDocument();
    expect(screen.getByText(/p95:\s*48 ms/)).toBeInTheDocument();
    expect(screen.getByText(/max:\s*50 ms/)).toBeInTheDocument();

    // Off-scale thresholds appear as clickable badges and expand into dashed lines + right-edge labels
    const warnBadge = screen.getByTestId('series-offscale-warn');
    expect(warnBadge).toHaveTextContent('WARN 80 ms');
    fireEvent.click(warnBadge);
    expect(screen.getByTestId('series-warn-label')).toHaveTextContent('WARN 80 ms');
    expect(screen.getByTestId('series-crit-label')).toHaveTextContent('CRIT 120 ms');

    // Hovering SVG shows theme-aware floating cursor tooltip
    const svg = screen.getByTestId('series-chart');
    vi.spyOn(svg, 'getBoundingClientRect').mockReturnValue({
      left: 0,
      top: 0,
      width: 560,
      height: 190,
      right: 560,
      bottom: 190,
      x: 0,
      y: 0,
      toJSON: () => ({}),
    });
    fireEvent.mouseMove(svg, { clientX: 120 });
    const tooltip = screen.getByTestId('series-tooltip');
    expect(tooltip).toHaveAttribute('data-flip', 'right');
    expect(tooltip.className).toContain('bg-white/95');
    expect(tooltip.className).toContain('dark:bg-slate-900/95');

    // Right side flips tooltip left
    fireEvent.mouseMove(svg, { clientX: 480 });
    expect(screen.getByTestId('series-tooltip')).toHaveAttribute('data-flip', 'left');

    // Keyboard focus also activates floating tooltip
    fireEvent.mouseLeave(svg);
    expect(screen.queryByTestId('series-tooltip')).not.toBeInTheDocument();
    fireEvent.focus(svg);
    expect(screen.getByTestId('series-tooltip')).toBeInTheDocument();
  });

  it('toggles individual series visibility from clickable legend items and recovers via Show all', () => {
    const series = readSeries([
      makeBatchSeries('web-01', 'rta', [[0, 10], [60, 20]]),
      makeBatchSeries('web-02', 'rta', [[0, 30], [60, 40]]),
    ]);

    renderInRouter(<SeriesChart series={series} />);

    const btn1 = screen.getByRole('button', { name: 'web-01 / rta' });
    const btn2 = screen.getByRole('button', { name: 'web-02 / rta' });
    expect(btn1).toHaveAttribute('aria-pressed', 'true');
    expect(btn2).toHaveAttribute('aria-pressed', 'true');

    fireEvent.click(btn1);
    expect(btn1).toHaveAttribute('aria-pressed', 'false');
    expect(screen.getByTestId('series-chart')).toHaveAttribute('aria-label', 'Curves of 1 measures');

    fireEvent.click(btn2);
    expect(screen.getByText('All series hidden')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: 'Show all' }));
    expect(screen.getByTestId('series-chart')).toHaveAttribute('aria-label', 'Curves of 2 measures');
  });

  it('never drops the end timestamp on narrow (<= 380px) containers', () => {
    const origRO = globalThis.ResizeObserver;
    class NarrowResizeObserver {
      private readonly cb: ResizeObserverCallback;
      constructor(cb: ResizeObserverCallback) {
        this.cb = cb;
      }
      observe(target: Element) {
        this.cb(
          [
            {
              target,
              contentRect: {
                width: 320,
                height: 190,
                top: 0,
                left: 0,
                right: 320,
                bottom: 190,
                x: 0,
                y: 0,
                toJSON: () => ({}),
              },
              borderBoxSize: [],
              contentBoxSize: [],
              devicePixelContentBoxSize: [],
            },
          ],
          this,
        );
      }
      unobserve() {}
      disconnect() {}
    }
    globalThis.ResizeObserver = NarrowResizeObserver;

    try {
      const series = readSeries([makeBatchSeries('web-01', 'rta', [[0, 10], [60, 20]])]);
      renderInRouter(<SeriesChart series={series} />);
      const ticks = screen.getAllByTestId('series-x-tick');
      expect(ticks).toHaveLength(2);
      expect(ticks[0]?.textContent.trim()).not.toBe('');
      expect(ticks[1]?.textContent.trim()).not.toBe('');
      expect(ticks[1]?.getAttribute('text-anchor')).toBe('end');
    } finally {
      globalThis.ResizeObserver = origRO;
    }
  });
});
