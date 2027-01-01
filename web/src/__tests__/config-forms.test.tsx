// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { enterpriseApi } from '../api/enterprise';
import { ObjectFormEditor } from '../components/config/ObjectFormEditor';
import { DraftWorkbench } from '../components/config/DraftWorkbench';

function renderWithClient(ui: React.ReactElement) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>{ui}</MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('Lot 4 — Structured Object Forms, Provenance & Draft Workbench', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  it('adds a host with template via form, previews diff, stages draft, and displays inheritance provenance', async () => {
    vi.spyOn(enterpriseApi, 'configObjectSchema').mockResolvedValue({
      schemas: {
        host: [
          { key: 'host_name', label: 'Host Name', kind: 'text', required: true },
          { key: 'address', label: 'Address / FQDN', kind: 'text', required: true },
          { key: 'use', label: 'Templates (use)', kind: 'template' },
        ],
      },
      templates: { host: ['linux-base'], service: [], contact: [] },
      time_periods: ['24x7'],
      contacts: ['web-lead'],
      contact_groups: ['team-web'],
      realms: ['eu-west'],
    });
    const renderSpy = vi.spyOn(enterpriseApi, 'renderConfigBlock').mockResolvedValue({
      path: 'hosts.cfg',
      matched: false,
      previous_content: '',
      content: 'define host {\n    use linux-base\n    host_name app-09\n    address 10.0.0.9\n}\n',
      expected_sha256: 'abc',
      diff: '--- a/hosts.cfg\n+++ b/hosts.cfg\n+define host {\n+    host_name app-09\n+}',
    });
    const draftSpy = vi.spyOn(enterpriseApi, 'createConfigDraft').mockResolvedValue({
      id: 'draft-123',
      title: 'Add host app-09',
      author: 'admin',
      status: 'draft',
      changes: [{ path: 'hosts.cfg', action: 'upsert', content: 'define host {}' }],
      created_at: '2027-01-01T00:00:00Z',
      updated_at: '2027-01-01T00:00:00Z',
    });
    vi.spyOn(enterpriseApi, 'configProvenance').mockResolvedValue({
      type: 'host',
      name: 'app-09',
      file: 'hosts.cfg',
      line: 1,
      templates: ['linux-base'],
      fields: [
        { key: 'check_command', value: 'check_icmp', source_type: 'template', source_name: 'linux-base' },
        { key: 'host_name', value: 'app-09', source_type: 'local', source_name: 'app-09' },
      ],
    });

    const onCreated = vi.fn();
    renderWithClient(<ObjectFormEditor onDraftCreated={onCreated} />);

    await waitFor(() => {
      expect(screen.getByText('+ linux-base')).toBeInTheDocument();
    });

    fireEvent.click(screen.getByText('+ linux-base'));
    fireEvent.change(screen.getByLabelText(/Host Name/), { target: { value: 'app-09' } });
    fireEvent.change(screen.getByLabelText(/Address/), { target: { value: '10.0.0.9' } });

    fireEvent.click(screen.getByRole('button', { name: 'Preview Diff' }));
    await waitFor(() => {
      expect(screen.getByText(/host_name app-09/)).toBeInTheDocument();
    });
    expect(renderSpy).toHaveBeenCalled();

    fireEvent.click(screen.getByRole('button', { name: 'Stage into Draft' }));
    await waitFor(() => {
      expect(draftSpy).toHaveBeenCalled();
      expect(onCreated).toHaveBeenCalledWith('draft-123');
    });

    fireEvent.change(screen.getByPlaceholderText('Host name (e.g. web-01)'), { target: { value: 'app-09' } });
    fireEvent.click(screen.getByRole('button', { name: 'Load' }));
    await waitFor(() => {
      expect(screen.getByText('from linux-base')).toBeInTheDocument();
    });
  });

  it('stages what the form says, not an older preview', async () => {
    vi.spyOn(enterpriseApi, 'configObjectSchema').mockResolvedValue({
      schemas: { host: [{ key: 'host_name', label: 'Host Name', kind: 'text', required: true }] },
      templates: { host: [], service: [], contact: [] },
      time_periods: [],
      contacts: [],
      contact_groups: [],
      realms: [],
    });
    vi.spyOn(enterpriseApi, 'renderConfigBlock').mockImplementation((req) =>
      Promise.resolve({
        path: req.path,
        matched: false,
        previous_content: '',
        content: `host_name ${req.directives?.host_name ?? ''}`,
        expected_sha256: 'abc',
        diff: `+host_name ${req.directives?.host_name ?? ''}`,
      }),
    );
    const draftSpy = vi.spyOn(enterpriseApi, 'createConfigDraft').mockRejectedValue(new Error('stop here'));
    renderWithClient(<ObjectFormEditor />);

    fireEvent.change(await screen.findByLabelText(/Host Name/), { target: { value: 'old' } });
    fireEvent.click(screen.getByRole('button', { name: 'Preview Diff' }));
    expect(await screen.findByText(/host_name old/)).toBeInTheDocument();

    fireEvent.change(screen.getByLabelText(/Host Name/), { target: { value: 'new' } });
    expect(screen.queryByText(/host_name old/)).not.toBeInTheDocument();
    fireEvent.change(screen.getByLabelText('Target config file'), { target: { value: 'other.cfg' } });
    fireEvent.click(screen.getByRole('button', { name: 'Stage into Draft' }));
    await waitFor(() => expect(draftSpy).toHaveBeenCalled());
    expect(draftSpy.mock.calls[0]?.[0].changes[0]).toMatchObject({ path: 'other.cfg', content: 'host_name new' });
  });

  it('validates and applies staged drafts in DraftWorkbench', async () => {
    vi.spyOn(enterpriseApi, 'listConfigDrafts').mockResolvedValue([
      {
        id: 'draft-42',
        title: 'Provision app-09',
        author: 'admin',
        status: 'draft',
        changes: [{ path: 'hosts.cfg', action: 'upsert', summary: 'Add app-09' }],
        created_at: '2027-01-01T00:00:00Z',
        updated_at: '2027-01-01T00:00:00Z',
      },
    ]);
    vi.spyOn(enterpriseApi, 'validateConfigDraft').mockResolvedValue({
      draft_id: 'draft-42',
      valid: true,
      errors: [],
      warnings: [],
      counts: { hosts: 2 },
      diffs: [{ path: 'hosts.cfg', action: 'upsert', diff: '+host_name app-09' }],
    });
    const applySpy = vi.spyOn(enterpriseApi, 'applyConfigDraft').mockResolvedValue({
      ok: true,
      draft: {
        id: 'draft-42',
        title: 'Provision app-09',
        author: 'admin',
        status: 'applied',
        changes: [],
        created_at: '2027-01-01T00:00:00Z',
        updated_at: '2027-01-01T00:00:00Z',
      },
      applied_paths: ['hosts.cfg'],
    });

    renderWithClient(
      <DraftWorkbench user={{ id: 1, username: 'admin', role: 'admin', display_name: 'Admin' }} />,
    );

    await waitFor(() => {
      expect(screen.getByText('Provision app-09')).toBeInTheDocument();
    });

    fireEvent.click(screen.getByRole('button', { name: 'Validate' }));
    await waitFor(() => {
      expect(screen.getByText('Validation passed')).toBeInTheDocument();
    });

    fireEvent.click(screen.getByRole('button', { name: 'Apply & Reload' }));
    await waitFor(() => {
      expect(applySpy).toHaveBeenCalledWith('draft-42');
    });
  });

  it('gates Approve & Apply on pending_review drafts to admin and restricts ObjectFormEditor by role', async () => {
    vi.spyOn(enterpriseApi, 'listConfigDrafts').mockResolvedValue([
      {
        id: 'draft-pending',
        title: 'Delegated change',
        author: 'weblead',
        status: 'pending_review',
        changes: [{ path: 'web.cfg', action: 'upsert', summary: 'Update web-01' }],
        created_at: '2027-01-01T00:00:00Z',
        updated_at: '2027-01-01T00:00:00Z',
      },
    ]);

    const delegatedUser = {
      id: 2,
      username: 'weblead',
      role: 'operator' as const,
      display_name: 'Web Lead',
      can_manage_config: true,
    };
    const { unmount } = renderWithClient(<DraftWorkbench user={delegatedUser} />);
    await waitFor(() => {
      expect(screen.getByText('Delegated change')).toBeInTheDocument();
    });
    expect(screen.getByText('Awaiting admin approval')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /Approve & Apply|Apply & Reload/i })).not.toBeInTheDocument();
    unmount();

    // Viewer without can_manage_config cannot access ObjectFormEditor
    const schemaSpy = vi.spyOn(enterpriseApi, 'configObjectSchema');
    renderWithClient(
      <ObjectFormEditor
        user={{ id: 3, username: 'viewer', role: 'viewer', display_name: 'Viewer' }}
      />,
    );
    expect(
      screen.getByText(/Administrator or delegated config editor access is required/i),
    ).toBeInTheDocument();
    expect(schemaSpy).not.toHaveBeenCalled();
  });
});
