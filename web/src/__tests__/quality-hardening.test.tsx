// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api } from '../api/client';
import type { AuthUser } from '../api/types';
import { ConfigFileEditor } from '../components/ConfigFileEditor';
import { Layout } from '../components/Layout';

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
