// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { enterpriseApi } from '../api/enterprise';
import { SourcesAndAnalyzerPanel } from '../components/discovery/SourcesAndAnalyzerPanel';

function renderWithClient(ui: React.ReactElement) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>{ui}</MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('Lot 5 — Scheduled Collector Sources & Host Analyzer', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  it('runs a scheduled VMware source, reports missing hosts safely, and analyzes a Windows host', async () => {
    vi.spyOn(enterpriseApi, 'listSources').mockResolvedValue([
      {
        source: {
          name: 'vcenter-prod',
          source_type: 'vmware',
          address: 'https://vcenter.internal',
          interval: 900_000_000_000,
          output_file: 'sources/vcenter-prod.cfg',
          enabled: true,
        },
      },
    ]);
    vi.spyOn(enterpriseApi, 'runSource').mockResolvedValue({
      run: {
        id: 'crun-1',
        source_name: 'vcenter-prod',
        source_type: 'vmware',
        status: 'ok',
        assets_seen: 2,
        added_count: 1,
        changed_count: 0,
        missing_count: 1,
        draft_id: 'draft-vm-1',
        started_at: '2027-01-01T00:00:00Z',
        completed_at: '2027-01-01T00:00:02Z',
      },
      added_assets: ['pay-03'],
      changed_assets: [],
      missing_assets: ['legacy-01'],
      draft: {
        id: 'draft-vm-1',
        title: 'Sync vcenter-prod',
        author: 'admin',
        status: 'draft',
        changes: [],
        created_at: '2027-01-01T00:00:02Z',
        updated_at: '2027-01-01T00:00:02Z',
      },
    });
    vi.spyOn(enterpriseApi, 'analyzeSingleHost').mockResolvedValue({
      host_name: 'win-dc-01',
      address: '10.0.1.50',
      protocol: 'winrm',
      detected_os: 'Windows Server 2022',
      discovered_disks: ['C:', 'D:'],
      discovered_services: ['W3SVC'],
      interfaces: [],
      suggested_templates: ['pack-windows-host'],
      suggested_packs: ['windows', 'http'],
      generated_cfg: 'define host {\n    use pack-windows-host\n    host_name win-dc-01\n}\n',
    });

    renderWithClient(<SourcesAndAnalyzerPanel />);

    await waitFor(() => {
      expect(screen.getByText('vcenter-prod')).toBeInTheDocument();
    });

    fireEvent.click(screen.getByRole('button', { name: 'Run Now' }));
    await waitFor(() => {
      expect(screen.getByText(/legacy-01/)).toBeInTheDocument();
      expect(screen.getByText('draft-vm-1')).toBeInTheDocument();
    });

    fireEvent.change(screen.getByLabelText('Analyzer address'), { target: { value: '10.0.1.50' } });
    fireEvent.change(screen.getByLabelText('Analyzer protocol'), { target: { value: 'winrm' } });
    fireEvent.click(screen.getByRole('button', { name: 'Analyze Host' }));
    await waitFor(() => {
      expect(screen.getByText('Windows Server 2022', { exact: false })).toBeInTheDocument();
      expect(screen.getByText('C:, D:')).toBeInTheDocument();
      expect(screen.getByText('W3SVC')).toBeInTheDocument();
    });
  });
});
