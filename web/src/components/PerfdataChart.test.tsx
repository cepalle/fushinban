// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import type { PerfdataPoint } from '../api/types';
import type { PerfdataTimeWindow } from '../utils/chartGeometry';
import { PerfdataChart } from './PerfdataChart';

const SAMPLE_POINTS: PerfdataPoint[] = [
  { time: '2027-01-01T10:00:00Z', host_name: 'web-01', metric: 'rta', value: 12, warn: 500, crit: 1000, uom: 'ms' },
  { time: '2027-01-01T10:15:00Z', host_name: 'web-01', metric: 'rta', value: 16, warn: 500, crit: 1000, uom: 'ms' },
  { time: '2027-01-01T10:30:00Z', host_name: 'web-01', metric: 'rta', value: 14, warn: 500, crit: 1000, uom: 'ms' },
  { time: '2027-01-01T10:45:00Z', host_name: 'web-01', metric: 'rta', value: 22, warn: 500, crit: 1000, uom: 'ms' },
  { time: '2027-01-01T11:00:00Z', host_name: 'web-01', metric: 'rta', value: 18, warn: 500, crit: 1000, uom: 'ms' },
];

function mockSvgBounds(container: HTMLElement) {
  const svg = container.querySelector('svg');
  if (!svg) throw new Error('expected SVG');
  vi.spyOn(svg, 'getBoundingClientRect').mockReturnValue({
    left: 0,
    top: 0,
    width: 760,
    height: 220,
    right: 760,
    bottom: 220,
    x: 0,
    y: 0,
    toJSON: () => ({}),
  });
  return svg;
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe('PerfdataChart SRE overhaul', () => {
  it('defaults to auto Y-scale with off-scale threshold badges, switches to thresholds mode, and renders min/avg/p95/max/last', () => {
    render(<PerfdataChart metric="rta" points={SAMPLE_POINTS} />);

    // Summary stats: min=12, avg=16.4, p95=21.2, max=22, last=18
    expect(screen.getByText('12.00ms')).toBeInTheDocument();
    expect(screen.getByText('16.40ms')).toBeInTheDocument();
    expect(screen.getByText('21.20ms')).toBeInTheDocument();
    expect(screen.getByText('22.00ms')).toBeInTheDocument();
    expect(screen.getByText('18.00ms')).toBeInTheDocument();

    // Far-away thresholds appear as clickable off-scale badges in default Data mode
    const warnBadge = screen.getByTestId('perfdata-offscale-warn');
    const critBadge = screen.getByTestId('perfdata-offscale-crit');
    expect(warnBadge).toHaveTextContent('WARN 500ms');
    expect(critBadge).toHaveTextContent('CRIT 1000ms');
    expect(screen.queryByTestId('perfdata-warn-label')).not.toBeInTheDocument();

    // Clicking an off-scale badge switches to Thresholds mode and draws shaded bands + right-edge labels
    fireEvent.click(critBadge);
    expect(screen.queryByTestId('perfdata-offscale-crit')).not.toBeInTheDocument();
    expect(screen.getByTestId('perfdata-band-warn')).toBeInTheDocument();
    expect(screen.getByTestId('perfdata-band-crit')).toBeInTheDocument();
    expect(screen.getByTestId('perfdata-warn-label')).toHaveTextContent('WARN 500ms');
    expect(screen.getByTestId('perfdata-crit-label')).toHaveTextContent('CRIT 1000ms');

    // Switching to Zero mode anchors baseline to 0
    fireEvent.click(screen.getByRole('button', { name: 'Zero' }));
    expect(screen.getByRole('button', { name: 'Zero' })).toHaveAttribute('aria-pressed', 'true');
  });

  it('renders 4-6 WCAG AA X-axis ticks and visible point dots for single-point sparse series', () => {
    const { container, rerender } = render(<PerfdataChart metric="rta" points={SAMPLE_POINTS} />);
    const xTicks = screen.getAllByTestId('perfdata-x-tick');
    expect(xTicks.length).toBeGreaterThanOrEqual(4);
    expect(xTicks.length).toBeLessThanOrEqual(6);
    for (const tick of xTicks) {
      expect(tick.getAttribute('class')).toContain('fill-slate-600');
      expect(tick.getAttribute('class')).toContain('dark:fill-slate-400');
    }
    expect(screen.queryAllByTestId('perfdata-sparse-point')).toHaveLength(0);

    // Single-point series renders a crisp visible point circle
    const firstPoint = SAMPLE_POINTS[0];
    if (!firstPoint) throw new Error('expected first sample point');
    rerender(<PerfdataChart metric="rta" points={[firstPoint]} />);
    expect(screen.getAllByTestId('perfdata-sparse-point')).toHaveLength(1);
    expect(container.querySelector('svg[viewBox="0 0 760 220"]')).toBeInTheDocument();
  });

  it('renders cursor-anchored theme-aware floating tooltip that flips left/right at 50% X', () => {
    const { container } = render(<PerfdataChart metric="rta" points={SAMPLE_POINTS} />);
    mockSvgBounds(container);
    const overlay = screen.getByTestId('perfdata-hover-overlay');

    // Left half -> flips right
    fireEvent.mouseMove(overlay, { clientX: 120, clientY: 100 });
    const leftTooltip = screen.getByTestId('perfdata-tooltip');
    expect(leftTooltip).toHaveAttribute('data-flip', 'right');
    expect(leftTooltip.className).toContain('bg-white/95');
    expect(leftTooltip.className).toContain('dark:bg-slate-900/95');

    // Right half -> flips left
    fireEvent.mouseMove(overlay, { clientX: 650, clientY: 100 });
    expect(screen.getByTestId('perfdata-tooltip')).toHaveAttribute('data-flip', 'left');
  });

  it('emits custom RFC3339 {from, to} timestamps on pointer brush drag-to-zoom', () => {
    const onBrushZoom = vi.fn<(range: PerfdataTimeWindow) => void>();
    const { container } = render(
      <PerfdataChart metric="rta" points={SAMPLE_POINTS} onBrushZoom={onBrushZoom} />,
    );
    mockSvgBounds(container);
    const overlay = screen.getByTestId('perfdata-hover-overlay');

    // Use MouseEvent with pointer* types because JSDOM lacks native PointerEvent.clientX
    const dispatchPointer = (type: string, clientX: number) => {
      fireEvent(overlay, new MouseEvent(type, { bubbles: true, cancelable: true, button: 0, clientX }));
    };

    // Tiny click should NOT zoom
    dispatchPointer('pointerdown', 200);
    dispatchPointer('pointerup', 203);
    expect(onBrushZoom).not.toHaveBeenCalled();

    // Meaningful drag across plot emits RFC3339 {from, to}
    dispatchPointer('pointerdown', 200);
    dispatchPointer('pointermove', 520);
    expect(screen.getByTestId('perfdata-brush-selection')).toBeInTheDocument();
    dispatchPointer('pointerup', 520);

    expect(onBrushZoom).toHaveBeenCalledTimes(1);
    const emitted = onBrushZoom.mock.calls[0]?.[0];
    if (!emitted) throw new Error('expected emitted zoom range');
    expect(emitted.from).toMatch(/^2027-01-01T10:\d{2}:\d{2}\.\d{3}Z$/);
    expect(emitted.to).toMatch(/^2027-01-01T10:\d{2}:\d{2}\.\d{3}Z$/);
    expect(Date.parse(emitted.to)).toBeGreaterThan(Date.parse(emitted.from));
  });
});
