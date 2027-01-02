// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { act, fireEvent, render, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import { FilterCombobox } from './FilterCombobox';
import { ListCardControls } from './ListCardControls';
import { ModalDialog } from './ModalDialog';

function renderControlled(
  options: readonly string[],
  initial = '',
  extraProps: Partial<React.ComponentProps<typeof FilterCombobox>> = {},
) {
  const onChange = vi.fn();
  const Harness: React.FC = () => {
    const [value, setValue] = useState(initial);
    return (
      <div>
        <FilterCombobox
          label="Realm"
          placeholder="Realm…"
          value={value}
          options={options}
          onChange={(next) => {
            onChange(next);
            setValue(next);
          }}
          {...extraProps}
        />
        <button type="button">Outside</button>
      </div>
    );
  };
  render(<Harness />);
  return {
    input: screen.getByRole('combobox', { name: extraProps.ariaLabel ?? 'Realm' }),
    onChange,
  };
}

describe('FilterCombobox (WAI-ARIA theme-aware combobox)', () => {
  it('opens listbox popover on focus, filters options, highlights matches with <mark>, and picks via Arrow+Enter', () => {
    const { input, onChange } = renderControlled(['EU-West', 'US-East', 'AP-South', 'West-Core']);
    expect(input).toHaveAttribute('aria-expanded', 'false');

    fireEvent.focus(input);
    expect(input).toHaveAttribute('aria-expanded', 'true');
    const listbox = screen.getByRole('listbox', { name: 'Realm' });
    expect(within(listbox).getAllByRole('option')).toHaveLength(4);

    // Prefix match ("West-Core") appears before inner match ("EU-West")
    fireEvent.change(input, { target: { value: 'west' } });
    const opts = within(listbox).getAllByRole('option');
    expect(opts.map((o) => o.textContent)).toEqual(['West-Core', 'EU-West']);
    expect(opts[0]?.querySelector('mark')?.textContent).toBe('West');
    expect(opts[1]?.querySelector('mark')?.textContent).toBe('West');

    // Keyboard navigation: ArrowDown -> 0, ArrowDown -> 1, ArrowUp -> 0, Enter -> commits
    fireEvent.keyDown(input, { key: 'ArrowDown' });
    expect(input).toHaveAttribute('aria-activedescendant', opts[0]?.id);
    fireEvent.keyDown(input, { key: 'ArrowDown' });
    expect(input).toHaveAttribute('aria-activedescendant', opts[1]?.id);
    fireEvent.keyDown(input, { key: 'ArrowUp' });
    expect(input).toHaveAttribute('aria-activedescendant', opts[0]?.id);
    fireEvent.keyDown(input, { key: 'Enter' });

    expect(onChange).toHaveBeenLastCalledWith('West-Core');
    expect(input).toHaveValue('West-Core');
    expect(input).toHaveAttribute('aria-expanded', 'false');
  });

  it('shows "No matches" empty state, closes on Escape and outside pointerdown, and supports clear button', () => {
    const { input, onChange } = renderControlled(['Europe', 'US'], 'Europe', {
      id: 'realm-combo',
      ariaLabel: 'Filter realm',
    });
    expect(input).toHaveAttribute('id', 'realm-combo');

    // Clear button clears the value immediately
    fireEvent.click(screen.getByRole('button', { name: 'Clear Filter realm' }));
    expect(onChange).toHaveBeenLastCalledWith('');
    expect(input).toHaveValue('');

    // Type non-matching query -> "No matches"
    fireEvent.focus(input);
    fireEvent.change(input, { target: { value: 'Antarctica' } });
    expect(screen.getByText('No matches')).toBeInTheDocument();

    // Escape closes the popover
    fireEvent.keyDown(input, { key: 'Escape' });
    expect(screen.queryByRole('listbox')).not.toBeInTheDocument();

    // Open again, then outside pointerdown closes it
    fireEvent.click(input);
    expect(screen.getByRole('listbox')).toBeInTheDocument();
    fireEvent.pointerDown(screen.getByRole('button', { name: 'Outside' }));
    expect(screen.queryByRole('listbox')).not.toBeInTheDocument();
  });

  it('safely renders HTML-like characters as text without injecting elements', () => {
    const { input } = renderControlled(['<img src=x onerror=alert(1)>']);
    fireEvent.focus(input);
    fireEvent.change(input, { target: { value: '<img' } });
    const listbox = screen.getByRole('listbox');
    expect(listbox.querySelector('img')).toBeNull();
    expect(listbox.querySelector('mark')?.textContent).toBe('<img');
  });

  it('shows ALL options on focus before typing even when a value is already selected (L2)', () => {
    const { input } = renderControlled(['EU-West', 'US-East', 'AP-South', 'West-Core'], 'EU-West');
    fireEvent.focus(input);
    const listbox = screen.getByRole('listbox');
    expect(within(listbox).getAllByRole('option').map((o) => o.textContent)).toEqual([
      'EU-West',
      'US-East',
      'AP-South',
      'West-Core',
    ]);

    // Typing then filters the options
    fireEvent.change(input, { target: { value: 'US' } });
    expect(within(listbox).getAllByRole('option').map((o) => o.textContent)).toEqual(['US-East']);
  });

  it('scrolls the active option into view on ArrowDown/ArrowUp (M15) and prevents blur on listbox container mousedown (M16)', () => {
    const { input } = renderControlled(['Alpha', 'Beta', 'Gamma']);
    fireEvent.focus(input);
    const listbox = screen.getByRole('listbox');
    const options = within(listbox).getAllByRole('option');
    const scrollSpies = options.map((opt) => {
      const spy = vi.fn();
      opt.scrollIntoView = spy;
      return spy;
    });

    fireEvent.keyDown(input, { key: 'ArrowDown' });
    expect(scrollSpies[0]).toHaveBeenCalledWith({ block: 'nearest' });
    fireEvent.keyDown(input, { key: 'ArrowDown' });
    expect(scrollSpies[1]).toHaveBeenCalledWith({ block: 'nearest' });
    fireEvent.keyDown(input, { key: 'ArrowUp' });
    expect(scrollSpies[0]).toHaveBeenCalledTimes(2);

    // M16: mousedown directly on the <ul> scrollbar area calls preventDefault()
    const mouseDownEvent = new MouseEvent('mousedown', { bubbles: true, cancelable: true });
    listbox.dispatchEvent(mouseDownEvent);
    expect(mouseDownEvent.defaultPrevented).toBe(true);
  });

  it('handles Escape cleanly inside ModalDialog: 1st closes listbox, 2nd blurs without losing form data, 3rd closes modal (L1)', () => {
    const onClose = vi.fn();
    const ModalHarness: React.FC = () => {
      const [open, setOpen] = useState(true);
      const [val, setVal] = useState('EU-West');
      return (
        <ModalDialog
          open={open}
          onClose={() => {
            onClose();
            setOpen(false);
          }}
          title="Test Modal"
        >
          <FilterCombobox
            label="Realm"
            placeholder="Realm…"
            value={val}
            options={['EU-West', 'US-East']}
            onChange={setVal}
          />
        </ModalDialog>
      );
    };

    render(<ModalHarness />);
    const input = screen.getByRole('combobox', { name: 'Realm' });
    act(() => {
      input.focus();
    });
    expect(screen.getByRole('listbox')).toBeInTheDocument();

    // 1st Escape: closes listbox, modal stays open, input keeps focus & value
    fireEvent.keyDown(input, { key: 'Escape' });
    expect(screen.queryByRole('listbox')).not.toBeInTheDocument();
    expect(screen.getByRole('dialog')).toBeInTheDocument();
    expect(onClose).not.toHaveBeenCalled();
    expect(input).toHaveFocus();
    expect(input).toHaveValue('EU-West');

    // 2nd Escape while focused in input: blurs input cleanly, modal stays open & value intact
    fireEvent.keyDown(input, { key: 'Escape' });
    expect(input).not.toHaveFocus();
    expect(screen.getByRole('dialog')).toBeInTheDocument();
    expect(onClose).not.toHaveBeenCalled();
    expect(input).toHaveValue('EU-West');

    // 3rd Escape outside input: dismisses the modal
    fireEvent.keyDown(document, { key: 'Escape' });
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });
});

describe('ListCardControls tablet breakpoint parity', () => {
  it('uses lg:hidden (not md:hidden) to match index.css @media (width < 64rem)', () => {
    const { container } = render(
      <ListCardControls
        current="impact"
        onSort={vi.fn()}
        allSelected={false}
        onToggleAll={vi.fn()}
      />,
    );
    const root = container.firstElementChild;
    expect(root?.className).toContain('lg:hidden');
    expect(root?.className).not.toContain('md:hidden');
  });
});
