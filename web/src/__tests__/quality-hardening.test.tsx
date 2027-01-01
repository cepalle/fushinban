// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ApiError, api, clearSession } from '../api/client';
import type { AuthUser } from '../api/types';
import { AppRoutes } from '../App';
import { ConfigFileEditor } from '../components/ConfigFileEditor';
import { Layout } from '../components/Layout';
import { clearOidcReturnTo, saveOidcReturnTo } from '../utils/safeRedirect';

const adminUser: AuthUser = {
  id: 1,
  username: 'admin',
  role: 'admin',
  display_name: 'Cluster Admin',
};

function renderWithProviders(ui: React.ReactElement) {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
    },
  });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>{ui}</MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.restoreAllMocks();
  clearSession();
  clearOidcReturnTo();
});

describe('ConfigFileEditor hardening', () => {
  it('disables editor, Save, and Delete when file load fails and shows alert', async () => {
    vi.spyOn(api, 'listConfigFiles').mockResolvedValue({
      files: [{ path: 'hosts.cfg', sha256: 'abc12345', size: 42, updated_at: '2026-01-01T00:00:00Z' }],
    });
    vi.spyOn(api, 'getConfigFile').mockRejectedValue(new Error('disk read error'));
    vi.spyOn(api, 'listConfigRevisions').mockRejectedValue(new Error('revisions unavailable'));

    renderWithProviders(<ConfigFileEditor user={adminUser} />);

    await waitFor(() => {
      expect(screen.getByText(/disk read error/i)).toBeInTheDocument();
    });
    expect(screen.getByLabelText('Config file content')).toBeDisabled();
    expect(screen.getByRole('button', { name: /Save & Hot Reload/i })).toBeDisabled();
    expect(screen.getByRole('button', { name: /Delete File/i })).toBeDisabled();
    expect(screen.getByTestId('revisions-error-banner')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Retry' })).toBeInTheDocument();
  });

  it('uses an in-page discard confirmation banner instead of window.confirm', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm');
    vi.spyOn(api, 'listConfigFiles').mockResolvedValue({
      files: [
        { path: 'a.cfg', sha256: '11111111', size: 10, updated_at: '2026-01-01T00:00:00Z' },
        { path: 'b.cfg', sha256: '22222222', size: 10, updated_at: '2026-01-01T00:00:00Z' },
      ],
    });
    vi.spyOn(api, 'getConfigFile').mockImplementation((path: string) =>
      Promise.resolve({
        path,
        content: `# ${path}`,
        sha256: path === 'a.cfg' ? '11111111' : '22222222',
        size: 10,
        updated_at: '2026-01-01T00:00:00Z',
      }),
    );
    vi.spyOn(api, 'listConfigRevisions').mockResolvedValue([]);

    renderWithProviders(<ConfigFileEditor user={adminUser} />);

    const editor = await screen.findByLabelText('Config file content');
    await waitFor(() => expect(editor).toHaveValue('# a.cfg'));

    fireEvent.change(editor, { target: { value: '# a.cfg modified' } });
    fireEvent.click(screen.getByRole('button', { name: /b\.cfg/i }));

    expect(confirmSpy).not.toHaveBeenCalled();
    expect(screen.getByTestId('discard-confirm-banner')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: /Keep Editing/i }));
    expect(screen.queryByTestId('discard-confirm-banner')).not.toBeInTheDocument();
    expect(editor).toHaveValue('# a.cfg modified');

    fireEvent.click(screen.getByRole('button', { name: /b\.cfg/i }));
    fireEvent.click(screen.getByRole('button', { name: /Discard & Continue/i }));
    await waitFor(() => expect(editor).toHaveValue('# b.cfg'));
    expect(confirmSpy).not.toHaveBeenCalled();
  });

  it('renders line numbers in a single lightweight <pre> gutter and syncs height via ResizeObserver', async () => {
    const callbacks: ResizeObserverCallback[] = [];
    const origRO = globalThis.ResizeObserver;
    class MockResizeObserver {
      cb: ResizeObserverCallback;
      constructor(cb: ResizeObserverCallback) {
        this.cb = cb;
        callbacks.push(cb);
      }
      observe(): void {
        // registered
      }
      unobserve(): void {
        // noop
      }
      disconnect(): void {
        // noop
      }
    }
    Object.defineProperty(globalThis, 'ResizeObserver', {
      value: MockResizeObserver,
      configurable: true,
      writable: true,
    });

    try {
      const multiline = Array.from({ length: 200 }, (_, i) => `# line ${i + 1}`).join('\n');
      vi.spyOn(api, 'listConfigFiles').mockResolvedValue({
        files: [{ path: 'big.cfg', sha256: 'aaaa1111', size: multiline.length, updated_at: '2026-01-01T00:00:00Z' }],
      });
      vi.spyOn(api, 'getConfigFile').mockResolvedValue({
        path: 'big.cfg',
        content: multiline,
        sha256: 'aaaa1111',
        size: multiline.length,
        updated_at: '2026-01-01T00:00:00Z',
      });
      vi.spyOn(api, 'listConfigRevisions').mockResolvedValue([]);

      renderWithProviders(<ConfigFileEditor user={adminUser} />);
      const editor = await screen.findByLabelText('Config file content');
      await waitFor(() => expect(editor).toHaveValue(multiline));

      const gutter = screen.getByTestId('cfg-editor-gutter');
      // Uses a single <pre> node instead of 200 <div> elements
      expect(gutter.querySelectorAll('div')).toHaveLength(0);
      const pre = gutter.querySelector('pre');
      if (!pre) throw new Error('Expected gutter <pre> element');
      expect(pre.textContent.split('\n')).toHaveLength(200);

      // Syncs gutter height when textarea is resized
      vi.spyOn(editor, 'getBoundingClientRect').mockReturnValue({
        width: 600,
        height: 480,
        top: 0,
        left: 0,
        right: 600,
        bottom: 480,
        x: 0,
        y: 0,
        toJSON: () => ({}),
      });
      callbacks.forEach((cb) => cb([], {} as ResizeObserver));
      expect(gutter.style.height).toBe('480px');
    } finally {
      Object.defineProperty(globalThis, 'ResizeObserver', {
        value: origRO,
        configurable: true,
        writable: true,
      });
    }
  });

  it('allows delegated config editors (can_manage_config) to list, view, and edit files while virtualizing large diffs', async () => {
    const delegatedUser: AuthUser = {
      id: 2,
      username: 'weblead',
      role: 'operator',
      display_name: 'Web Lead',
      can_manage_config: true,
    };
    const revSpy = vi.spyOn(api, 'listConfigRevisions').mockResolvedValue([]);
    vi.spyOn(api, 'listConfigFiles').mockResolvedValue({
      files: [{ path: 'web.cfg', sha256: '12345678', size: 20, updated_at: '2026-01-01T00:00:00Z' }],
    });
    vi.spyOn(api, 'getConfigFile').mockResolvedValue({
      path: 'web.cfg',
      content: 'define host {\n  host_name web-01\n}',
      sha256: '12345678',
      size: 35,
      updated_at: '2026-01-01T00:00:00Z',
    });

    const { unmount } = renderWithProviders(<ConfigFileEditor user={delegatedUser} />);
    const editor = await screen.findByLabelText('Config file content');
    await waitFor(() => expect(editor).toHaveValue('define host {\n  host_name web-01\n}'));
    expect(editor).not.toHaveAttribute('readonly');
    expect(screen.getByRole('button', { name: /Save & Hot Reload/i })).toBeEnabled();
    expect(revSpy).not.toHaveBeenCalled();
    unmount();

    // Large diff virtualization for admin
    const beforeLines = Array.from({ length: 400 }, (_, i) => `line-old-${i}`).join('\n');
    const afterLines = Array.from({ length: 400 }, (_, i) => `line-new-${i}`).join('\n');
    vi.spyOn(api, 'listConfigRevisions').mockResolvedValue([
      {
        id: 99,
        path: 'big.cfg',
        previous_content: beforeLines,
        content: afterLines,
        author: 'admin',
        message: 'Big rewrite',
        sha256: 'abcdef123456',
        created_at: '2026-01-01T00:00:00Z',
      },
    ]);
    renderWithProviders(<ConfigFileEditor user={adminUser} />);
    const diffBtn = await screen.findByRole('button', { name: 'Diff' });
    fireEvent.click(diffBtn);
    const virtualDiff = screen.getByTestId('config-diff-virtual-scroll');
    const renderedDiffLines = virtualDiff.querySelectorAll('[data-diff-index]');
    expect(renderedDiffLines.length).toBeGreaterThan(10);
    expect(renderedDiffLines.length).toBeLessThan(120);
  });
});

describe('Layout API unreachable indicator', () => {
  it('shows "API unreachable" when overview query fails', async () => {
    vi.spyOn(api, 'overview').mockRejectedValue(new Error('network down'));

    renderWithProviders(<Layout user={adminUser} onLogout={vi.fn()} />);

    await waitFor(() => {
      expect(screen.getByTestId('storage-backend-label')).toHaveTextContent('API unreachable');
    });
  });
});

describe('AppRoutes session error resilience & OIDC returnTo restoration', () => {
  it('shows API temporarily unavailable banner with retry on 503 instead of redirecting to /login, then recovers', async () => {
    const sessionSpy = vi
      .spyOn(api, 'session')
      .mockRejectedValueOnce(new ApiError(503, 'Service Unavailable'))
      .mockResolvedValueOnce({ authenticated: true, user: adminUser });
    vi.spyOn(api, 'overview').mockResolvedValue({
      hosts_by_state: {},
      services_by_state: {},
      total_hosts: 0,
      total_services: 0,
      unhandled_problems: 0,
      root_problems: 0,
      impacted_nodes: 0,
      bp_rule_services: 0,
      daemons_total: 6,
      daemons_healthy: 6,
      storage_backend: 'PostgreSQL 16',
      top_impacts: [],
    });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/hosts']}>
          <AppRoutes />
        </MemoryRouter>
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId('api-unavailable-banner')).toBeInTheDocument();
    });
    expect(screen.getByText('API temporarily unavailable')).toBeInTheDocument();
    expect(screen.getByText('Service Unavailable')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Sign in' })).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: /Retry now/i }));
    await waitFor(() => {
      expect(sessionSpy).toHaveBeenCalledTimes(2);
      expect(screen.queryByTestId('api-unavailable-banner')).not.toBeInTheDocument();
    });
  });

  it('redirects to /login on genuine 401 session response and restores saved OIDC returnTo after login', async () => {
    vi.spyOn(api, 'session').mockRejectedValueOnce(new ApiError(401, 'Unauthorized'));
    vi.spyOn(api, 'oidcConfig').mockResolvedValue({
      enabled: false,
      provider_name: 'SSO',
      login_url: '',
    });

    const qc1 = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const unauthView = render(
      <QueryClientProvider client={qc1}>
        <MemoryRouter initialEntries={['/hosts']}>
          <AppRoutes />
        </MemoryRouter>
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Sign in' })).toBeInTheDocument();
    });
    unauthView.unmount();

    // Simulate post-OIDC callback landing on `/` with saved returnTo
    saveOidcReturnTo('/livestatus');
    vi.spyOn(api, 'session').mockResolvedValueOnce({ authenticated: true, user: adminUser });
    vi.spyOn(api, 'overview').mockResolvedValue({
      hosts_by_state: {},
      services_by_state: {},
      total_hosts: 0,
      total_services: 0,
      unhandled_problems: 0,
      root_problems: 0,
      impacted_nodes: 0,
      bp_rule_services: 0,
      daemons_total: 6,
      daemons_healthy: 6,
      storage_backend: 'PostgreSQL 16',
      top_impacts: [],
    });

    const qc2 = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc2}>
        <MemoryRouter initialEntries={['/']}>
          <AppRoutes />
        </MemoryRouter>
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getByRole('heading', { name: /Livestatus/i })).toBeInTheDocument();
      expect(window.sessionStorage.getItem('fushinban_oidc_return_to')).toBeNull();
    });
  });

  it('clears saved OIDC returnTo when server-side callback redirects straight to the deep link', async () => {
    saveOidcReturnTo('/livestatus');
    vi.spyOn(api, 'session').mockResolvedValueOnce({ authenticated: true, user: adminUser });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/livestatus']}>
          <AppRoutes />
        </MemoryRouter>
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getByRole('heading', { name: /Livestatus/i })).toBeInTheDocument();
      expect(window.sessionStorage.getItem('fushinban_oidc_return_to')).toBeNull();
    });
  });
});
