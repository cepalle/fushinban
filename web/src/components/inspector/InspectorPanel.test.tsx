// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { exploreApi } from '../../api/explore';
import type { AuthUser } from '../../api/types';
import { diagnosisOf, exploreResponse, problemGroups } from '../../__tests__/exploreFixtures';
import { InspectorHeader } from './InspectorHeader';
import { InspectorPanel } from './InspectorPanel';
import {
  DEFAULT_INSPECTOR_WIDTH,
  INSPECTOR_KEYBOARD_STEP,
  INSPECTOR_WIDTH_STORAGE_KEY,
  MAX_INSPECTOR_WIDTH,
  MIN_INSPECTOR_WIDTH,
  clampInspectorWidth,
  parseInspectorWidth,
  resizeInspectorWidth,
} from './inspectorWidth';

const operator: AuthUser = { id: 1, username: 'alice', role: 'operator', display_name: 'Alice' };

function mockMatchMedia(matches: boolean): void {
  Object.defineProperty(window, 'matchMedia', {
    configurable: true,
    writable: true,
    value: vi.fn().mockImplementation((query: string) => ({
      matches,
      media: query,
      onchange: null,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      addListener: vi.fn(),
      removeListener: vi.fn(),
      dispatchEvent: vi.fn(),
    })),
  });
}

const Where: React.FC = () => {
  const { pathname, search } = useLocation();
  return <output data-testid="where">{pathname + search}</output>;
};

function renderInspector(path: string) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[path]}>
        <Where />
        <InspectorPanel user={operator} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.restoreAllMocks();
  localStorage.clear();
  Reflect.deleteProperty(window, 'matchMedia');
});

describe('inspectorWidth pure helpers', () => {
  it('clamps, parses, and computes drag deltas within bounds', () => {
    expect(clampInspectorWidth(200)).toBe(MIN_INSPECTOR_WIDTH);
    expect(clampInspectorWidth(900)).toBe(MAX_INSPECTOR_WIDTH);
    expect(clampInspectorWidth(Number.NaN)).toBe(DEFAULT_INSPECTOR_WIDTH);
    expect(parseInspectorWidth(null)).toBe(DEFAULT_INSPECTOR_WIDTH);
    expect(parseInspectorWidth('not-a-number')).toBe(DEFAULT_INSPECTOR_WIDTH);
    expect(parseInspectorWidth('520')).toBe(520);
    // Dragging left (-40px) widens a right-docked panel by 40px.
    expect(resizeInspectorWidth(480, -40)).toBe(520);
    expect(resizeInspectorWidth(480, 40)).toBe(440);
  });
});

describe('InspectorPanel docked vs modal drawer', () => {
  it('docks on >= xl with keyboard/pointer resize persisted in localStorage and no scrim', async () => {
    mockMatchMedia(true);
    vi.spyOn(exploreApi, 'diagnosis').mockResolvedValue(diagnosisOf('web-01'));
    vi.spyOn(exploreApi, 'explore').mockResolvedValue(exploreResponse('service', []));

    renderInspector('/hosts?inspect=object%3Fhost%3Dweb-01');

    const panel = await screen.findByTestId('inspector');
    expect(panel).toHaveAttribute('data-docked', 'true');
    expect(panel).not.toHaveAttribute('aria-modal');
    expect(screen.queryByTestId('inspector-backdrop')).not.toBeInTheDocument();
    expect(panel).toHaveStyle({ width: `${DEFAULT_INSPECTOR_WIDTH}px` });

    const handle = screen.getByTestId('inspector-resize-handle');
    expect(handle).toHaveAttribute('role', 'separator');

    // Keyboard resize widens on ArrowLeft, narrows on ArrowRight, resets on Home
    fireEvent.keyDown(handle, { key: 'ArrowLeft' });
    const widened = DEFAULT_INSPECTOR_WIDTH + INSPECTOR_KEYBOARD_STEP;
    expect(panel).toHaveStyle({ width: `${widened}px` });
    expect(localStorage.getItem(INSPECTOR_WIDTH_STORAGE_KEY)).toBe(String(widened));

    fireEvent.keyDown(handle, { key: 'Home' });
    expect(panel).toHaveStyle({ width: `${DEFAULT_INSPECTOR_WIDTH}px` });

    // Pointer drag widens when dragging left and persists on pointerup
    // (Use MouseEvent with pointer* types because JSDOM lacks native PointerEvent.clientX)
    fireEvent(handle, new MouseEvent('pointerdown', { bubbles: true, cancelable: true, clientX: 800 }));
    fireEvent(window, new MouseEvent('pointermove', { clientX: 740 }));
    fireEvent(window, new MouseEvent('pointerup', { clientX: 740 }));
    expect(panel).toHaveStyle({ width: `${DEFAULT_INSPECTOR_WIDTH + 60}px` });
    expect(localStorage.getItem(INSPECTOR_WIDTH_STORAGE_KEY)).toBe(
      String(DEFAULT_INSPECTOR_WIDTH + 60),
    );

    // Double-click resets width to default
    fireEvent.doubleClick(handle);
    expect(panel).toHaveStyle({ width: `${DEFAULT_INSPECTOR_WIDTH}px` });

    fireEvent.keyDown(window, { key: 'Escape' });
    expect(screen.queryByTestId('inspector')).not.toBeInTheDocument();
  });

  it('opens as an accessible modal drawer with clickable scrim below xl', async () => {
    mockMatchMedia(false);
    vi.spyOn(exploreApi, 'explore').mockResolvedValue(exploreResponse('realm', []));
    vi.spyOn(exploreApi, 'problemGroups').mockResolvedValue(problemGroups([]));

    renderInspector('/explore?inspect=group%3F');

    const panel = await screen.findByTestId('inspector');
    expect(panel).toHaveAttribute('data-docked', 'false');
    expect(panel).toHaveAttribute('role', 'dialog');
    expect(panel).toHaveAttribute('aria-modal', 'true');
    expect(screen.queryByTestId('inspector-resize-handle')).not.toBeInTheDocument();

    const backdrop = screen.getByTestId('inspector-backdrop');
    fireEvent.click(backdrop);
    expect(screen.queryByTestId('inspector')).not.toBeInTheDocument();
    expect(screen.getByTestId('where')).toHaveTextContent('/explore');
  });

  it('renders crumbs with duplicate labels without React key collisions', () => {
    const errorSpy = vi.spyOn(console, 'error').mockImplementation(() => undefined);
    render(
      <MemoryRouter>
        <InspectorHeader
          title="web-01"
          crumbs={[
            { label: 'prod', target: { kind: 'group', selection: { realm: 'prod' } } },
            { label: 'prod', target: { kind: 'group', selection: { realm: 'prod', hostgroup: 'prod' } } },
          ]}
        />
      </MemoryRouter>,
    );
    expect(screen.getAllByRole('link', { name: 'prod' })).toHaveLength(2);
    expect(errorSpy).not.toHaveBeenCalled();
  });
});
