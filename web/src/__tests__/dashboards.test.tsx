// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { afterEach, beforeEach, describe, expect, it, vi, type MockInstance } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { enterpriseApi, type SavedView } from '../api/enterprise';
import { exploreApi } from '../api/explore';
import type { AuthUser } from '../api/types';
import { AddToDashboard } from '../components/portal/AddToDashboard';
import { PortalsPage } from '../pages/PortalsPage';
import { exploreNode, exploreResponse, problemGroup, problemGroups } from './exploreFixtures';

const alice: AuthUser = { id: 1, username: 'alice', role: 'operator', display_name: 'Alice' };

function dashboard(patch: Partial<SavedView> = {}): SavedView {
  return {
    id: 'd1',
    name: 'Databases',
    kind: 'portal',
    owner: 'alice',
    shared: false,
    share_scope: 'private',
    filters: {},
    layout: {
      version: 2,
      scope: { hostgroup: 'role-db' },
      range: '6h',
      widgets: [
        { id: 'w-1', type: 'status', width: 12, config: { detail: 'number' } },
        { id: 'w-2', type: 'problems', width: 6, config: { group_by: 'symptom' } },
      ],
    },
    created_at: '2027-01-01T00:00:00Z',
    updated_at: '2027-01-01T00:00:00Z',
    ...patch,
  };
}

const Where: React.FC = () => {
  const { pathname, search } = useLocation();
  return <output data-testid="where">{pathname + search}</output>;
};
const where = () => screen.getByTestId('where').textContent;

function renderAt(page: React.ReactNode, path: string) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[path]}>
        <Where />
        {page}
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

/** A server that keeps what it is given. */
function serve(...initial: readonly SavedView[]) {
  let views = [...initial];
  vi.spyOn(enterpriseApi, 'listViews').mockImplementation(() => Promise.resolve(views));
  vi.spyOn(enterpriseApi, 'defaultView').mockResolvedValue({ view: null });
  const create = vi.spyOn(enterpriseApi, 'createView').mockImplementation((input) => {
    const made = dashboard({ id: `d${views.length + 1}`, layout: {}, ...input });
    views = [...views, made];
    return Promise.resolve(made);
  });
  const update = vi.spyOn(enterpriseApi, 'updateView').mockImplementation((id, input) => {
    const made = { ...dashboard(views.find((v) => v.id === id)), ...input, updated_at: new Date().toISOString() };
    views = views.map((v) => (v.id === id ? made : v));
    return Promise.resolve(made);
  });
  return { create, update };
}

let explore: MockInstance<typeof exploreApi.explore>;
beforeEach(() => {
  explore = vi.spyOn(exploreApi, 'explore').mockImplementation(({ groupBy }) =>
    Promise.resolve(exploreResponse(groupBy, [exploreNode('x')], { summary: exploreNode('', { unhandled: 443, hosts_total: 6135 }) })),
  );
  vi.spyOn(exploreApi, 'problemGroups').mockResolvedValue(problemGroups([problemGroup('00ab')]));
});
afterEach(() => vi.restoreAllMocks());

describe('Reading a dashboard', () => {
  it('leads from each figure to what it counts', async () => {
    serve(dashboard());
    renderAt(<PortalsPage user={alice} />, '/portals?view=d1');
    expect(await screen.findByRole('link', { name: /443/ })).toHaveAttribute('href', '/problems?hostgroup=role-db&unhandled=true');
    expect(screen.getByRole('link', { name: 'Open Overview in full' })).toHaveAttribute('href', '/explore?hostgroup=role-db');
    expect(await screen.findByRole('link', { name: /Disk \// })).toHaveAttribute('href', expect.stringContaining('inspect=symptom'));
  });

  it('is narrowed by a reader for themselves: in the address, without changing it for the others', async () => {
    const { update } = serve(dashboard());
    renderAt(<PortalsPage user={alice} />, '/portals?view=d1');
    await screen.findByRole('link', { name: /443/ });
    fireEvent.click(screen.getByRole('button', { name: '24h' }));
    fireEvent.change(screen.getByRole('searchbox', { name: 'Realm' }), { target: { value: 'Paris' } });
    fireEvent.blur(screen.getByRole('searchbox', { name: 'Realm' }));
    await waitFor(() =>
      expect(explore).toHaveBeenLastCalledWith(expect.objectContaining({ selection: { realm: 'Paris', hostgroup: 'role-db' } })),
    );
    expect(where()).toContain('range=24h');
    expect(update).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole('button', { name: 'Back to its own settings' }));
    expect(where()).toBe('/portals?view=d1');
  });

  it('cannot be edited by those it is only shown to', async () => {
    serve(dashboard({ owner: 'carol', share_scope: 'all', share_access: 'view' }));
    renderAt(<PortalsPage user={alice} />, '/portals?view=d1');
    expect(await screen.findByRole('button', { name: 'Duplicate' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Edit' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Name and sharing' })).not.toBeInTheDocument();
  });

  it('says when it is gone', async () => {
    serve();
    renderAt(<PortalsPage user={alice} />, '/portals?view=gone');
    expect(await screen.findByRole('alert')).toHaveTextContent('This dashboard no longer exists');
  });
});

describe('Making a dashboard', () => {
  it('starts from a template and opens ready to be changed', async () => {
    const { create } = serve();
    renderAt(<PortalsPage user={alice} />, '/portals?view=all');
    fireEvent.click(await screen.findByRole('button', { name: 'Create the first one' }));
    const dialog = screen.getByRole('dialog');
    const submit = within(dialog).getByRole('button', { name: 'Create the dashboard' });
    fireEvent.click(within(dialog).getByRole('radio', { name: /One team or one site/ }));
    // About one place: it has to be said which.
    expect(submit).toBeDisabled();
    fireEvent.change(within(dialog).getByRole('searchbox', { name: 'Host group' }), { target: { value: 'role-db' } });
    fireEvent.blur(within(dialog).getByRole('searchbox', { name: 'Host group' }));
    fireEvent.click(submit);
    await waitFor(() =>
      expect(create).toHaveBeenCalledWith(
        expect.objectContaining({
          name: 'role-db',
          share_scope: 'private',
          layout: expect.objectContaining({ version: 2, scope: { hostgroup: 'role-db' } }) as unknown,
        }),
      ),
    );
    expect(await screen.findByRole('button', { name: 'Save' })).toBeInTheDocument();
    expect(where()).toBe('/portals?view=d1');
  });

  it('changes how finely an element is drawn, then saves it', async () => {
    const { update } = serve(dashboard());
    renderAt(<PortalsPage user={alice} />, '/portals?view=d1');
    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }));
    fireEvent.click(screen.getByRole('button', { name: 'Settings of "Overview"' }));
    fireEvent.click(screen.getByRole('button', { name: 'Squares' }));
    fireEvent.change(screen.getByRole('textbox', { name: 'Title' }), { target: { value: 'Every host' } });
    fireEvent.keyDown(screen.getByRole('button', { name: /^Resize Every host/ }), { key: 'ArrowLeft' });
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
    expect(update).toHaveBeenCalledWith('d1', {
      layout: {
        version: 2,
        scope: { hostgroup: 'role-db' },
        range: '6h',
        widgets: [
          { id: 'w-1', type: 'status', title: 'Every host', width: 11, height: 0, config: { detail: 'mosaic' } },
          { id: 'w-2', type: 'problems', title: '', width: 6, height: 0, config: { group_by: 'symptom' } },
        ],
      },
    });
    expect(await screen.findByRole('button', { name: 'Edit' })).toBeInTheDocument();
  });

  it('takes a whole dashboard as text, and says what is wrong in it', async () => {
    serve(dashboard());
    renderAt(<PortalsPage user={alice} />, '/portals?view=d1');
    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }));
    fireEvent.click(screen.getByRole('button', { name: 'As text' }));
    const text = screen.getByRole('textbox', { name: /The dashboard as JSON/ });
    fireEvent.change(text, { target: { value: '{"widgets":[{"type":"pie"}]}' } });
    fireEvent.click(screen.getByRole('button', { name: 'Apply' }));
    expect(screen.getByRole('alert')).toHaveTextContent('Element 1 has no known type.');
    fireEvent.change(text, { target: { value: '{"widgets":[{"type":"markdown_note","title":"Who to call","config":{"text":"1234"}}]}' } });
    fireEvent.click(screen.getByRole('button', { name: 'Apply' }));
    expect(screen.getByRole('region', { name: 'Who to call' })).toBeInTheDocument();
    expect(screen.queryByRole('region', { name: 'Overview' })).not.toBeInTheDocument();
  });

  it('is asked to confirm before it is deleted', async () => {
    serve(dashboard());
    const remove = vi.spyOn(enterpriseApi, 'deleteView').mockResolvedValue(undefined);
    renderAt(<PortalsPage user={alice} />, '/portals?view=d1');
    fireEvent.click(await screen.findByRole('button', { name: 'Delete Databases' }));
    expect(remove).not.toHaveBeenCalled();
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Delete' }));
    await waitFor(() => expect(remove).toHaveBeenCalledWith('d1'));
    await waitFor(() => expect(where()).toBe('/portals?view=all'));
  });
});

describe('Adding what is on screen to a dashboard', () => {
  const widget = { type: 'status', title: '', width: 6, height: 0, scope: { realm: 'Paris' }, config: { detail: 'mosaic' } } as const;

  it('adds it after what the dashboard already holds', async () => {
    const { update } = serve(dashboard(), dashboard({ id: 'd2', name: 'Of Carol', owner: 'carol' }));
    renderAt(<AddToDashboard user={alice} widget={widget} />, '/explore');
    fireEvent.click(screen.getByRole('button', { name: 'Add to a dashboard' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Databases' }));
    expect(screen.queryByRole('button', { name: /Of Carol/ })).not.toBeInTheDocument();
    expect(await screen.findByRole('link', { name: 'Open the dashboard' })).toHaveAttribute('href', '/portals?view=d1');
    const { layout } = update.mock.calls[0]?.[1] ?? {};
    expect(layout).toMatchObject({ scope: { hostgroup: 'role-db' }, widgets: [{ id: 'w-1' }, { id: 'w-2' }, { id: 'w-3', ...widget }] });
  });

  it('makes a new dashboard for it, private and with nothing else', async () => {
    const { create } = serve();
    renderAt(<AddToDashboard user={alice} widget={widget} />, '/explore');
    fireEvent.click(screen.getByRole('button', { name: 'Add to a dashboard' }));
    fireEvent.change(screen.getByRole('textbox', { name: 'Name of a new dashboard' }), { target: { value: ' Mine ' } });
    fireEvent.click(screen.getByRole('button', { name: 'Create' }));
    await screen.findByRole('link', { name: 'Open the dashboard' });
    expect(create).toHaveBeenCalledWith(
      expect.objectContaining({ name: 'Mine', share_scope: 'private', layout: expect.objectContaining({ widgets: [{ id: 'w-1', ...widget }] }) as unknown }),
    );
  });
});
