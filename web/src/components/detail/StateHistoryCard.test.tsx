// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import type { StateHistoryEntry } from '../../api/types';
import { setDateFormat } from '../../utils/dateFormat';
import { StateHistoryCard } from './StateHistoryCard';

function makeHistory(count: number): StateHistoryEntry[] {
  return Array.from({ length: count }, (_, idx) => {
    const id = count - idx;
    return {
      id,
      object_type: 'service' as const,
      host_name: 'web-01',
      service_desc: 'HTTP',
      state: id % 2 === 0 ? 'OK' : 'CRITICAL',
      state_type: 1,
      attempt: 1,
      output: `Transition #${id}`,
      occurred_at: new Date(Date.UTC(2027, 0, 1, 10, id * 5)).toISOString(),
    };
  });
}

describe('StateHistoryCard roving keyboard timeline', () => {
  it('uses a single keyboard-roving tab stop instead of per-rect tab stops and shows interactive popover', () => {
    setDateFormat('strict-iso8601');
    const history = makeHistory(12);
    render(
      <StateHistoryCard
        title="State Transitions"
        emptyLabel="None"
        history={history}
      />,
    );

    const timeline = screen.getByTestId('state-history-timeline');
    const svg = timeline.querySelector('svg');
    expect(svg).toHaveAttribute('tabindex', '0');
    expect(svg).toHaveAttribute('role', 'listbox');

    const rects = timeline.querySelectorAll('rect');
    expect(rects).toHaveLength(12);
    for (const rect of rects) {
      expect(rect.hasAttribute('tabindex')).toBe(false);
    }

    // Focusing timeline activates first segment and renders theme-aware floating popover
    if (!svg) throw new Error('expected timeline svg');
    fireEvent.focus(svg);
    const popover = screen.getByTestId('state-history-popover');
    expect(popover).toHaveTextContent('Transition #1');

    // ArrowRight moves forward, End jumps to last, Home jumps to first
    fireEvent.keyDown(svg, { key: 'ArrowRight' });
    expect(screen.getByTestId('state-history-popover')).toHaveTextContent('Transition #2');

    fireEvent.keyDown(svg, { key: 'End' });
    expect(screen.getByTestId('state-history-popover')).toHaveTextContent('Transition #12');

    fireEvent.keyDown(svg, { key: 'ArrowLeft' });
    expect(screen.getByTestId('state-history-popover')).toHaveTextContent('Transition #11');

    fireEvent.keyDown(svg, { key: 'Home' });
    expect(screen.getByTestId('state-history-popover')).toHaveTextContent('Transition #1');
  });

  it('highlights and scrolls to the matching transition row on click or Enter', () => {
    const history = makeHistory(4);
    const scrollSpy = vi.fn();
    Element.prototype.scrollIntoView = scrollSpy;

    const { container } = render(
      <StateHistoryCard
        title="State Transitions"
        emptyLabel="None"
        history={history}
      />,
    );

    const timeline = screen.getByTestId('state-history-timeline');
    const rects = timeline.querySelectorAll('rect');
    // Chronological rects: index 0 is id=1, index 2 is id=3
    const thirdRect = rects[2];
    if (!thirdRect) throw new Error('expected 3rd segment');

    fireEvent.click(thirdRect);
    const selectedRow = container.querySelector('[data-selected="true"]');
    expect(selectedRow).not.toBeNull();
    expect(selectedRow).toHaveTextContent('Transition #3');
    expect(scrollSpy).toHaveBeenCalledTimes(1);

    // Pressing ArrowRight then Enter selects Transition #4
    const svg = timeline.querySelector('svg');
    if (!svg) throw new Error('expected svg');
    fireEvent.keyDown(svg, { key: 'ArrowRight' });
    fireEvent.keyDown(svg, { key: 'Enter' });
    expect(container.querySelector('[data-selected="true"]')).toHaveTextContent('Transition #4');
    expect(scrollSpy).toHaveBeenCalledTimes(2);
  });
});
