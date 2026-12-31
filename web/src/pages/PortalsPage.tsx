// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { ExternalLink, LayoutGrid, Plus, Share2, Trash2 } from 'lucide-react';
import { enterpriseApi, type SavedView, type SavedViewKind } from '../api/enterprise';
import type { AuthUser } from '../api/types';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { ToastBanner, type ToastNotice } from '../components/ToastBanner';

function launchPathFor(view: SavedView): string {
  const f = view.filters;
  const qs = new URLSearchParams();
  for (const [k, v] of Object.entries(f)) {
    if (typeof v === 'string' && v.trim()) qs.set(k, v.trim());
  }
  const suffix = qs.toString() ? `?${qs.toString()}` : '';
  switch (view.kind) {
    case 'weather':
      return `/weather${suffix}`;
    case 'events':
      return `/events${suffix}`;
    case 'list':
      return `/services${suffix}`;
    case 'portal':
      return `/problems${suffix}`;
  }
}

export const PortalsPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const [name, setName] = useState('');
  const [description, setDescription] = useState('');
  const [kind, setKind] = useState<SavedViewKind>('portal');
  const [team, setTeam] = useState('');
  const [realmFilter, setRealmFilter] = useState('');
  const [shared, setShared] = useState(true);
  const [notice, setNotice] = useState<ToastNotice | null>(null);

  const query = useQuery({
    queryKey: ['saved-views'],
    queryFn: () => enterpriseApi.listViews(),
  });

  const createMutation = useMutation({
    mutationFn: () =>
      enterpriseApi.createView({
        name: name.trim(),
        description: description.trim() || undefined,
        kind,
        team: team.trim() || undefined,
        shared,
        filters: realmFilter.trim() ? { realm: realmFilter.trim() } : {},
      }),
    onSuccess: () => {
      setName('');
      setDescription('');
      setTeam('');
      setRealmFilter('');
      setNotice({ kind: 'success', message: 'Portal / view saved.' });
      void qc.invalidateQueries({ queryKey: ['saved-views'] });
    },
    onError: (err) => {
      setNotice({ kind: 'error', message: err instanceof Error ? err.message : 'Save failed' });
    },
  });

  const deleteMutation = useMutation({
    mutationFn: (id: string) => enterpriseApi.deleteView(id),
    onSuccess: () => {
      setNotice({ kind: 'success', message: 'View removed.' });
      void qc.invalidateQueries({ queryKey: ['saved-views'] });
    },
    onError: (err) => {
      setNotice({ kind: 'error', message: err instanceof Error ? err.message : 'Delete failed' });
    },
  });

  const views = query.data ?? [];

  return (
    <div className="space-y-6">
      <div>
        <h1 className="inline-flex items-center gap-2 text-2xl font-bold tracking-tight">
          <LayoutGrid className="h-6 w-6 text-sky-500" aria-hidden="true" />
          Portals &amp; Shared Views
        </h1>
        <p className="text-sm text-slate-500 dark:text-slate-400">
          Organize and share monitoring portals, filtered lists, event trays, and service weather views by team or subject.
        </p>
      </div>

      {notice && <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />}

      <form
        onSubmit={(e) => {
          e.preventDefault();
          if (name.trim()) createMutation.mutate();
        }}
        className="grid gap-3 rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4 md:grid-cols-6"
      >
        <input
          type="text"
          required
          value={name}
          onChange={(e) => setName(e.target.value)}
          placeholder="View name (e.g. Payments Team)"
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5 text-xs md:col-span-2"
        />
        <select
          aria-label="View kind"
          value={kind}
          onChange={(e) => setKind(e.target.value as SavedViewKind)}
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-1.5 text-xs"
        >
          <option value="portal">Portal (Problems)</option>
          <option value="weather">Service Weather</option>
          <option value="events">Event Console</option>
          <option value="list">Service List</option>
        </select>
        <input
          type="text"
          value={team}
          onChange={(e) => setTeam(e.target.value)}
          placeholder="Team / subject"
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5 text-xs"
        />
        <input
          type="text"
          value={realmFilter}
          onChange={(e) => setRealmFilter(e.target.value)}
          placeholder="Realm filter (optional)"
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5 text-xs"
        />
        <button
          type="submit"
          disabled={createMutation.isPending || !name.trim()}
          className="inline-flex items-center justify-center gap-1.5 rounded-lg bg-sky-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-50"
        >
          <Plus className="h-3.5 w-3.5" aria-hidden="true" />
          Save View
        </button>
        <input
          type="text"
          value={description}
          onChange={(e) => setDescription(e.target.value)}
          placeholder="Description (optional)"
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5 text-xs md:col-span-4"
        />
        <label className="inline-flex items-center gap-2 text-xs text-slate-600 dark:text-slate-300 md:col-span-2">
          <input type="checkbox" checked={shared} onChange={(e) => setShared(e.target.checked)} />
          <Share2 className="h-3.5 w-3.5" aria-hidden="true" />
          Share with all teams
        </label>
      </form>

      <QueryStateGuard
        isLoading={query.isLoading}
        isError={query.isError}
        error={query.error}
        hasData={Boolean(query.data)}
        loadingLabel="Loading portals and saved views…"
        title="Unable to load saved views"
        onRetry={() => void query.refetch()}
      >
        {views.length === 0 ? (
          <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-10 text-center text-sm text-slate-500">
            No saved views yet. Create your first team portal above.
          </div>
        ) : (
          <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
            {views.map((v) => {
              const canDelete = v.owner === user.username || user.role === 'admin';
              return (
                <div
                  key={v.id}
                  className="flex flex-col justify-between rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5"
                >
                  <div>
                    <div className="flex items-center justify-between gap-2 text-[11px] font-mono uppercase text-slate-500">
                      <span>{v.kind}</span>
                      <span>{v.shared ? 'Shared' : 'Private'}</span>
                    </div>
                    <h2 className="mt-1 text-base font-semibold">{v.name}</h2>
                    {v.description && (
                      <p className="mt-1 text-xs text-slate-500 dark:text-slate-400">{v.description}</p>
                    )}
                    <div className="mt-2 flex flex-wrap gap-1.5 text-[11px] font-mono text-slate-500">
                      <span>owner: {v.owner}</span>
                      {v.team && <span>· team: {v.team}</span>}
                    </div>
                  </div>
                  <div className="mt-4 flex items-center justify-between gap-2 pt-3 border-t border-slate-100 dark:border-slate-800">
                    <Link
                      to={launchPathFor(v)}
                      className="inline-flex items-center gap-1.5 text-xs font-semibold text-sky-600 dark:text-sky-400 hover:underline"
                    >
                      Open view
                      <ExternalLink className="h-3.5 w-3.5" aria-hidden="true" />
                    </Link>
                    {canDelete && (
                      <button
                        type="button"
                        onClick={() => deleteMutation.mutate(v.id)}
                        aria-label={`Delete ${v.name}`}
                        className="rounded-lg p-1.5 text-slate-400 hover:bg-rose-500/10 hover:text-rose-500"
                      >
                        <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                      </button>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </QueryStateGuard>
    </div>
  );
};
