// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useCallback, useRef, useState } from 'react';
import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import { useFocusTrap } from '../hooks/useFocusTrap';

const TrapHarness: React.FC<{ onEscape?: () => void }> = ({ onEscape }) => {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement | null>(null);
  const handleEscape = useCallback(() => {
    onEscape?.();
    setOpen(false);
  }, [onEscape]);
  useFocusTrap(ref, open, handleEscape);
  return (
    <div>
      <button type="button" onClick={() => setOpen(true)}>
        Open Dialog
      </button>
      {open && (
        <div ref={ref} role="dialog" aria-modal="true">
          <button type="button">Hidden Offscreen</button>
          <button type="button" aria-hidden="true">
            Aria Hidden
          </button>
          <button type="button">First Visible</button>
          <button type="button">Last Visible</button>
        </div>
      )}
    </div>
  );
};

describe('useFocusTrap', () => {
  it('filters out elements that are hidden or aria-hidden, traps Tab/Shift+Tab, handles Escape, and restores focus', () => {
    const origOffsetParent = Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'offsetParent');
    Object.defineProperty(HTMLElement.prototype, 'offsetParent', {
      configurable: true,
      get(this: HTMLElement) {
        return this.textContent === 'Hidden Offscreen' ? null : document.body;
      },
    });

    try {
      const onEscape = vi.fn();
      render(<TrapHarness onEscape={onEscape} />);

      const trigger = screen.getByRole('button', { name: 'Open Dialog' });
      trigger.focus();
      expect(trigger).toHaveFocus();

      fireEvent.click(trigger);

      const firstVisible = screen.getByRole('button', { name: 'First Visible' });
      const lastVisible = screen.getByRole('button', { name: 'Last Visible' });

      // Must skip both offsetParent===null and aria-hidden="true"
      expect(firstVisible).toHaveFocus();

      // Shift+Tab from first wraps to last
      fireEvent.keyDown(document, { key: 'Tab', shiftKey: true });
      expect(lastVisible).toHaveFocus();

      // Tab from last wraps to first
      fireEvent.keyDown(document, { key: 'Tab' });
      expect(firstVisible).toHaveFocus();

      // Escape triggers onEscape callback and restores focus to trigger
      fireEvent.keyDown(document, { key: 'Escape' });
      expect(onEscape).toHaveBeenCalledTimes(1);
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
      expect(trigger).toHaveFocus();
    } finally {
      if (origOffsetParent) {
        Object.defineProperty(HTMLElement.prototype, 'offsetParent', origOffsetParent);
      } else {
        Reflect.deleteProperty(HTMLElement.prototype, 'offsetParent');
      }
    }
  });

  it('does not reset focus when onEscape callback identity changes while dialog stays open', () => {
    const origOffsetParent = Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'offsetParent');
    Object.defineProperty(HTMLElement.prototype, 'offsetParent', {
      configurable: true,
      get(this: HTMLElement) {
        return this.textContent === 'Hidden Offscreen' ? null : document.body;
      },
    });

    try {
      const firstEscape = vi.fn();
      const secondEscape = vi.fn();
      const { rerender } = render(<TrapHarness onEscape={firstEscape} />);

      fireEvent.click(screen.getByRole('button', { name: 'Open Dialog' }));
      const firstVisible = screen.getByRole('button', { name: 'First Visible' });
      const lastVisible = screen.getByRole('button', { name: 'Last Visible' });
      expect(firstVisible).toHaveFocus();

      // Move focus to the last visible control, then pass a brand-new onEscape function identity.
      lastVisible.focus();
      expect(lastVisible).toHaveFocus();

      rerender(<TrapHarness onEscape={secondEscape} />);
      expect(lastVisible).toHaveFocus();

      // Escape must invoke the latest callback reference.
      fireEvent.keyDown(document, { key: 'Escape' });
      expect(firstEscape).not.toHaveBeenCalled();
      expect(secondEscape).toHaveBeenCalledTimes(1);
    } finally {
      if (origOffsetParent) {
        Object.defineProperty(HTMLElement.prototype, 'offsetParent', origOffsetParent);
      } else {
        Reflect.deleteProperty(HTMLElement.prototype, 'offsetParent');
      }
    }
  });

  it('delegates Escape and Tab only to the topmost active nested trap', () => {
    const outerEscape = vi.fn();
    const innerEscape = vi.fn();
    const NestedHarness: React.FC<{ innerOpen: boolean }> = ({ innerOpen }) => {
      const outerRef = useRef<HTMLDivElement | null>(null);
      const innerRef = useRef<HTMLDivElement | null>(null);
      useFocusTrap(outerRef, true, outerEscape);
      useFocusTrap(innerRef, innerOpen, innerEscape);
      return (
        <div ref={outerRef} role="dialog" aria-modal="true">
          <button type="button">Outer Button</button>
          {innerOpen && (
            <div ref={innerRef} role="dialog" aria-modal="true">
              <button type="button">Inner Button</button>
            </div>
          )}
        </div>
      );
    };

    const { rerender } = render(<NestedHarness innerOpen />);
    fireEvent.keyDown(document, { key: 'Escape' });
    expect(innerEscape).toHaveBeenCalledTimes(1);
    expect(outerEscape).not.toHaveBeenCalled();

    rerender(<NestedHarness innerOpen={false} />);
    fireEvent.keyDown(document, { key: 'Escape' });
    expect(outerEscape).toHaveBeenCalledTimes(1);
  });
});
