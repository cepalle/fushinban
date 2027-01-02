// SPDX-License-Identifier: AGPL-3.0-or-later

import { useState } from 'react';
import { describe, expect, it } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import { TabBar } from './TabBar';
import { nextTabIndex, tabPanelProps } from './tabBarLogic';

describe('nextTabIndex pure logic', () => {
  it('wraps ArrowLeft/ArrowRight and jumps on Home/End', () => {
    expect(nextTabIndex(0, 3, 'ArrowRight')).toBe(1);
    expect(nextTabIndex(2, 3, 'ArrowRight')).toBe(0);
    expect(nextTabIndex(0, 3, 'ArrowLeft')).toBe(2);
    expect(nextTabIndex(1, 3, 'Home')).toBe(0);
    expect(nextTabIndex(0, 3, 'End')).toBe(2);
    expect(nextTabIndex(0, 3, 'Enter')).toBeNull();
    expect(nextTabIndex(0, 0, 'ArrowRight')).toBeNull();
  });
});

describe('TabBar WAI-ARIA roving focus', () => {
  type TabId = 'one' | 'two' | 'three';

  function Harness() {
    const [active, setActive] = useState<TabId>('one');
    return (
      <div>
        <TabBar
          label="Demo sections"
          idPrefix="demo"
          activeId={active}
          onChange={setActive}
          tabs={[
            { id: 'one', label: 'First' },
            { id: 'two', label: 'Second' },
            { id: 'three', label: 'Third' },
          ]}
        />
        <div {...tabPanelProps('demo', active)}>Panel for {active}</div>
      </div>
    );
  }

  it('supports ArrowRight, ArrowLeft, Home, and End with roving focus and linked tabpanel', () => {
    render(<Harness />);
    const first = screen.getByRole('tab', { name: 'First' });
    const second = screen.getByRole('tab', { name: 'Second' });
    const third = screen.getByRole('tab', { name: 'Third' });

    expect(first).toHaveAttribute('aria-selected', 'true');
    expect(first).toHaveAttribute('tabindex', '0');
    expect(second).toHaveAttribute('tabindex', '-1');
    expect(screen.getByRole('tabpanel')).toHaveAttribute('aria-labelledby', 'demo-tab-one');
    expect(screen.getByRole('tabpanel')).toHaveTextContent('Panel for one');

    first.focus();
    fireEvent.keyDown(first, { key: 'ArrowRight' });
    expect(second).toHaveFocus();
    expect(second).toHaveAttribute('aria-selected', 'true');
    expect(second).toHaveAttribute('tabindex', '0');
    expect(first).toHaveAttribute('tabindex', '-1');
    expect(screen.getByRole('tabpanel')).toHaveAttribute('aria-labelledby', 'demo-tab-two');

    fireEvent.keyDown(second, { key: 'End' });
    expect(third).toHaveFocus();
    expect(third).toHaveAttribute('aria-selected', 'true');

    fireEvent.keyDown(third, { key: 'ArrowRight' });
    expect(first).toHaveFocus();
    expect(first).toHaveAttribute('aria-selected', 'true');

    fireEvent.keyDown(first, { key: 'ArrowLeft' });
    expect(third).toHaveFocus();

    fireEvent.keyDown(third, { key: 'Home' });
    expect(first).toHaveFocus();
  });
});
