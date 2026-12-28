// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { render, screen } from '@testing-library/react';
import { BusinessImpactBar, ImpactTag, StateBadge, StateTypePill } from '../components/StateBadge';
import { PerfdataChart } from '../components/PerfdataChart';
import { hostStateName, serviceStateName } from '../api/types';

describe('StateBadge & monitoring primitives', () => {
  it('renders state names, soft/hard pills, and root-cause tags', () => {
    render(
      <div>
        <StateBadge state={hostStateName(1)} />
        <StateBadge state={serviceStateName(2)} />
        <StateTypePill stateType={0} />
        <ImpactTag isProblem isBP />
        <BusinessImpactBar value={5} base={3} />
      </div>,
    );
    expect(screen.getByText('DOWN')).toBeInTheDocument();
    expect(screen.getByText('CRITICAL')).toBeInTheDocument();
    expect(screen.getByText('SOFT')).toBeInTheDocument();
    expect(screen.getByText('ROOT CAUSE')).toBeInTheDocument();
    expect(screen.getByText('BP RULE')).toBeInTheDocument();
    expect(screen.getByText('5↑')).toBeInTheDocument();
  });

  it('renders PerfdataChart with live sample metrics', () => {
    render(
      <PerfdataChart
        metric="http_ms"
        points={[
          { time: '2026-12-28T10:00:00Z', host_name: 'web-01', metric: 'http_ms', value: 24.5, uom: 'ms', warn: 100, crit: 200 },
          { time: '2026-12-28T10:01:00Z', host_name: 'web-01', metric: 'http_ms', value: 31.2, uom: 'ms', warn: 100, crit: 200 },
        ]}
      />,
    );
    expect(screen.getByText('http_ms')).toBeInTheDocument();
    expect(screen.getAllByText('31.20ms').length).toBe(2);
    expect(screen.getByText('27.85ms')).toBeInTheDocument();
  });

  it('shows waiting message when perfdata points are empty', () => {
    render(<PerfdataChart metric="load_1m" points={[]} />);
    expect(screen.getByText(/Waiting for perfdata samples/i)).toBeInTheDocument();
  });
});
