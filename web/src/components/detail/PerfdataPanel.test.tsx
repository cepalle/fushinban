// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { api } from '../../api/client';
import { enterpriseApi } from '../../api/enterprise';
import type { AuthUser, PerfdataPoint } from '../../api/types';
import { MetricSection } from '../inspector/MetricSection';
import { PerfdataPanel } from './PerfdataPanel';

const admin: AuthUser = { id: 1, username: 'admin', role: 'admin', display_name: 'Admin' };

const POINTS: PerfdataPoint[] = [
  { time: '2027-01-01T10:00:00Z', host_name: 'web-01', service_desc: 'HTTP', metric: 'rta', value: 10, uom: 'ms' },
  { time: '2027-01-01T10:30:00Z', host_name: 'web-01', service_desc: 'HTTP', metric: 'rta', value: 15, uom: 'ms' },
  { time: '2027-01-01T11:00:00Z', host_name: 'web-01', service_desc: 'HTTP', metric: 'rta', value: 12, uom: 'ms' },
];

function renderWithClient(ui: React.ReactElement) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>{ui}</MemoryRouter>
    </QueryClientProvider>,
  );
}

function mockSvgBounds(overlay: Element) {
  const svg = overlay instanceof SVGElement ? overlay.ownerSVGElement : null;
  if (!svg) throw new Error('expected chart SVG');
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

describe('PerfdataPanel brush zoom and multi-metric overlay', () => {
  it('supports pointer brush drag-to-zoom with custom {from, to} fetch and Reset zoom chip', async () => {
    const perfSpy = vi.spyOn(api, 'perfdata').mockResolvedValue({
      metric: 'rta',
      metrics: ['rta', 'pl'],
      points: [
        { time: '2027-01-01T10:15:00Z', host_name: 'web-01', service_desc: 'HTTP', metric: 'rta', value: 14, uom: 'ms' },
        { time: '2027-01-01T10:45:00Z', host_name: 'web-01', service_desc: 'HTTP', metric: 'rta', value: 16, uom: 'ms' },
      ],
    });

    renderWithClient(
      <PerfdataPanel
        host="web-01"
        service="HTTP"
        metrics={['rta', 'pl']}
        selectedMetric="rta"
        onSelectMetric={vi.fn()}
        range="1h"
        onSelectRange={vi.fn()}
        points={POINTS}
        isError={false}
        error={null}
        onRetry={vi.fn()}
      />,
    );

    const overlay = screen.getByTestId('perfdata-hover-overlay');
    mockSvgBounds(overlay);
    // Use MouseEvent with pointer* types because JSDOM lacks native PointerEvent.clientX
    fireEvent(overlay, new MouseEvent('pointerdown', { bubbles: true, cancelable: true, button: 0, clientX: 200 }));
    fireEvent(overlay, new MouseEvent('pointermove', { bubbles: true, cancelable: true, button: 0, clientX: 540 }));
    fireEvent(overlay, new MouseEvent('pointerup', { bubbles: true, cancelable: true, button: 0, clientX: 540 }));

    const resetBtn = await screen.findByTestId('perfdata-reset-zoom');
    expect(resetBtn).toHaveTextContent('Reset zoom');
    await waitFor(() => {
      expect(perfSpy).toHaveBeenCalledWith(
        'web-01',
        'HTTP',
        'rta',
        expect.stringMatching(/^2027-01-01T10:/),
        expect.stringMatching(/^2027-01-01T10:/),
      );
    });

    fireEvent.click(resetBtn);
    expect(screen.queryByTestId('perfdata-reset-zoom')).not.toBeInTheDocument();
  });

  it('toggles multi-metric overlay via enterpriseApi.perfdataBatch and renders SeriesChart', async () => {
    const batchSpy = vi.spyOn(enterpriseApi, 'perfdataBatch').mockResolvedValue({
      from: '2027-01-01T10:00:00Z',
      to: '2027-01-01T11:00:00Z',
      series: [
        { host: 'web-01', service: 'HTTP', metric: 'rta', label: 'rta', points: POINTS },
        {
          host: 'web-01',
          service: 'HTTP',
          metric: 'ttfb',
          label: 'ttfb',
          points: [
            { time: '2027-01-01T10:00:00Z', host_name: 'web-01', service_desc: 'HTTP', metric: 'ttfb', value: 4, uom: 'ms' },
            { time: '2027-01-01T11:00:00Z', host_name: 'web-01', service_desc: 'HTTP', metric: 'ttfb', value: 6, uom: 'ms' },
          ],
        },
      ],
    });

    renderWithClient(
      <PerfdataPanel
        host="web-01"
        service="HTTP"
        metrics={['rta', 'ttfb']}
        selectedMetric="rta"
        onSelectMetric={vi.fn()}
        range="1h"
        onSelectRange={vi.fn()}
        points={POINTS}
        isError={false}
        error={null}
        onRetry={vi.fn()}
      />,
    );

    const overlayCheckbox = screen.getByLabelText('Overlay ttfb');
    fireEvent.click(overlayCheckbox);

    await waitFor(() => {
      expect(batchSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          from: '1h',
          targets: [
            { host: 'web-01', service: 'HTTP', metric: 'rta', label: 'rta' },
            { host: 'web-01', service: 'HTTP', metric: 'ttfb', label: 'ttfb' },
          ],
        }),
      );
      expect(screen.getByTestId('perfdata-multi-overlay')).toBeInTheDocument();
      expect(screen.getByTestId('series-chart')).toBeInTheDocument();
    });

    // Clicking Single metric exits overlay mode cleanly
    fireEvent.click(screen.getByRole('button', { name: 'Single metric' }));
    expect(screen.queryByTestId('perfdata-multi-overlay')).not.toBeInTheDocument();
  });
});

describe('MetricSection brush zoom', () => {
  it('supports pointer brush drag-to-zoom and Reset zoom chip inside the Inspector', async () => {
    const perfSpy = vi.spyOn(api, 'perfdata').mockResolvedValue({
      metric: 'rta',
      metrics: ['rta'],
      points: POINTS,
    });

    renderWithClient(
      <MetricSection
        host="web-01"
        service="HTTP"
        metric="rta"
        measures={[{ label: 'rta', value: 12, unit: 'ms', level: 'ok' }]}
        user={admin}
      />,
    );

    const overlay = await screen.findByTestId('perfdata-hover-overlay');
    mockSvgBounds(overlay);

    fireEvent(overlay, new MouseEvent('pointerdown', { bubbles: true, cancelable: true, button: 0, clientX: 180 }));
    fireEvent(overlay, new MouseEvent('pointermove', { bubbles: true, cancelable: true, button: 0, clientX: 500 }));
    fireEvent(overlay, new MouseEvent('pointerup', { bubbles: true, cancelable: true, button: 0, clientX: 500 }));

    const resetBtn = await screen.findByTestId('metric-reset-zoom');
    await waitFor(() => {
      expect(perfSpy).toHaveBeenCalledWith(
        'web-01',
        'HTTP',
        'rta',
        expect.stringMatching(/^2027-01-01T10:/),
        expect.stringMatching(/^2027-01-01T10:/),
      );
    });

    fireEvent.click(resetBtn);
    expect(screen.queryByTestId('metric-reset-zoom')).not.toBeInTheDocument();
  });
});
