// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useSearchParams } from 'react-router-dom';
import { ExternalLink, LayoutGrid, Plus, Share2, Star, Trash2, Users } from 'lucide-react';
import {
  enterpriseApi,
  type PortalWidgetConfig,
  type SavedView,
  type SavedViewKind,
  type ShareAccess,
  type ShareScope,
} from '../api/enterprise';
import { queryKeys } from '../api/queryKeys';
import type { AuthUser } from '../api/types';
import { PortalDashboard } from '../components/portal/PortalDashboard';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { ToastBanner, type ToastNotice } from '../components/ToastBanner';
import { assertNever } from '../utils/assertNever';

function isSavedViewKind(value: string): value is SavedViewKind {
  return value === 'portal' || value === 'weather' || value === 'events' || value === 'list';
}

function isShareScope(value: string): value is ShareScope {
  return value === 'private' || value === 'groups' || value === 'all';
}

function isShareAccess(value: string): value is ShareAccess {
  return value === 'view' || value === 'edit';
}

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
      return `/portals?view=${encodeURIComponent(view.id)}`;
    default:
      return assertNever(view.kind, 'PortalsPage SavedViewKind');
  }
}

function shareAccessLabel(access: ShareAccess): string {
  switch (access) {
    case 'view':
      return 'view';
    case 'edit':
      return 'edit';
    default:
      return assertNever(access, 'PortalsPage ShareAccess');
  }
}

function shareBadgeText(view: SavedView): string {
  const scope: ShareScope = view.share_scope ?? (view.shared ? 'all' : 'private');
  const access: ShareAccess = view.share_access ?? 'view';
  const accessText = shareAccessLabel(access);
  switch (scope) {
    case 'private':
      return 'Private';
    case 'groups': {
      const groups = (view.share_groups ?? []).join(', ');
      return `Groups: ${groups || 'team'} (${accessText})`;
    }
    case 'all':
      return `All teams (${accessText})`;
    default:
      return assertNever(scope, 'PortalsPage ShareScope');
  }
}

export const PortalsPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const [searchParams, setSearchParams] = useSearchParams();
  const activeViewId = searchParams.get('view') ?? '';

  const [name, setName] = useState('');
  const [description, setDescription] = useState('');
  const [kind, setKind] = useState<SavedViewKind>('portal');
  const [team, setTeam] = useState('');
  const [realmFilter, setRealmFilter] = useState('');
  const [shareScope, setShareScope] = useState<ShareScope>('all');
  const [shareGroupsInput, setShareGroupsInput] = useState('');
  const [shareAccess, setShareAccess] = useState<ShareAccess>('view');
  const [defaultForTeam, setDefaultForTeam] = useState(false);
  const [notice, setNotice] = useState<ToastNotice | null>(null);

  const query = useQuery({
    queryKey: queryKeys.savedViews,
    queryFn: () => enterpriseApi.listViews(),
  });

  const createMutation = useMutation({
    mutationFn: () => {
      const shareGroups =
        shareScope === 'groups'
          ? shareGroupsInput
              .split(',')
              .map((s) => s.trim())
              .filter(Boolean)
          : [];
      return enterpriseApi.createView({
        name: name.trim(),
        description: description.trim() || undefined,
        kind,
        team: team.trim() || undefined,
        shared: shareScope !== 'private',
        share_scope: shareScope,
        share_groups: shareGroups,
        share_access: shareAccess,
        default_for_team: defaultForTeam,
        filters: realmFilter.trim() ? { realm: realmFilter.trim() } : {},
      });
    },
    onSuccess: (created) => {
      setName('');
      setDescription('');
      setTeam('');
      setRealmFilter('');
      setShareGroupsInput('');
      setDefaultForTeam(false);
      setNotice({ kind: 'success', message: 'Portal / view saved.' });
      void qc.invalidateQueries({ queryKey: queryKeys.savedViews });
      if (created.kind === 'portal') {
        setSearchParams({ view: created.id }, { replace: true });
      }
    },
    onError: (err) => {
      setNotice({ kind: 'error', message: err instanceof Error ? err.message : 'Save failed' });
    },
  });

  const saveLayoutMutation = useMutation({
    mutationFn: ({ id, widgets }: { id: string; widgets: PortalWidgetConfig[] }) =>
      enterpriseApi.updateView(id, { layout: { widgets } }),
    onSuccess: () => {
      setNotice({ kind: 'success', message: 'Portal widget layout saved.' });
      void qc.invalidateQueries({ queryKey: queryKeys.savedViews });
    },
    onError: (err) => {
      setNotice({ kind: 'error', message: err instanceof Error ? err.message : 'Failed to save layout' });
    },
  });

  const deleteMutation = useMutation({
    mutationFn: (id: string) => enterpriseApi.deleteView(id),
    onSuccess: (_res, id) => {
      if (activeViewId === id) setSearchParams({}, { replace: true });
      setNotice({ kind: 'success', message: 'View removed.' });
      void qc.invalidateQueries({ queryKey: queryKeys.savedViews });
    },
    onError: (err) => {
      setNotice({ kind: 'error', message: err instanceof Error ? err.message : 'Delete failed' });
    },
  });

  const views = query.data ?? [];
  const activePortal =
    views.find((v) => v.id === activeViewId && v.kind === 'portal') ??
    views.find((v) => v.default_for_team && v.kind === 'portal') ??
    null;

  const canEditView = (v: SavedView) =>
    v.owner === user.username ||
    user.role === 'admin' ||
    ((v.share_scope ?? (v.shared ? 'all' : 'private')) !== 'private' && v.share_access === 'edit');

  return (
    <div className="space-y-6">
      <div>
        <h1 className="inline-flex items-center gap-2 text-2xl font-bold tracking-tight">
          <LayoutGrid className="h-6 w-6 text-sky-500" aria-hidden="true" />
          Portals &amp; Shared Views
        </h1>
        <p className="text-sm text-slate-500 dark:text-slate-400">
          Build live multi-widget monitoring portals, compare metrics across objects, and share by contact group with view or edit rights.
        </p>
      </div>

      {notice && <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />}

      {activePortal && (
        <div className="space-y-2">
          <div className="flex items-center justify-between text-xs">
            <span className="font-mono uppercase tracking-wider text-slate-500">
              Active Live Portal · {shareBadgeText(activePortal)}
            </span>
            {activeViewId && (
              <button
                type="button"
                onClick={() => setSearchParams({}, { replace: true })}
                className="text-sky-600 dark:text-sky-400 hover:underline"
              >
                Close canvas
              </button>
            )}
          </div>
          <PortalDashboard
            key={activePortal.id}
            view={activePortal}
            canEdit={canEditView(activePortal)}
            saving={saveLayoutMutation.isPending}
            onSaveLayout={async (widgets) => {
              await saveLayoutMutation.mutateAsync({ id: activePortal.id, widgets });
            }}
          />
        </div>
      )}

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
          placeholder="View name (e.g. Payments Team Wall)"
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5 text-xs md:col-span-2"
        />
        <select
          aria-label="View kind"
          value={kind}
          onChange={(e) => {
            if (isSavedViewKind(e.target.value)) setKind(e.target.value);
          }}
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-1.5 text-xs"
        >
          <option value="portal">Multi-Widget Portal</option>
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
          disabled={createMutation.isPending || !name.trim() || (shareScope === 'groups' && !shareGroupsInput.trim())}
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
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5 text-xs md:col-span-2"
        />
        <select
          aria-label="Share scope"
          value={shareScope}
          onChange={(e) => {
            if (isShareScope(e.target.value)) setShareScope(e.target.value);
          }}
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-1.5 text-xs"
        >
          <option value="private">Private (only me)</option>
          <option value="groups">Specific Contact Groups</option>
          <option value="all">All Teams</option>
        </select>
        {shareScope === 'groups' ? (
          <input
            type="text"
            required
            value={shareGroupsInput}
            onChange={(e) => setShareGroupsInput(e.target.value)}
            placeholder="Contact groups (csv, e.g. team-web,sre)"
            className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5 text-xs"
          />
        ) : (
          <div className="hidden md:block" />
        )}
        <select
          aria-label="Share access"
          value={shareAccess}
          onChange={(e) => {
            if (isShareAccess(e.target.value)) setShareAccess(e.target.value);
          }}
          disabled={shareScope === 'private'}
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-1.5 text-xs disabled:opacity-50"
        >
          <option value="view">Read-only (view)</option>
          <option value="edit">Collaborative (edit)</option>
        </select>
        <label className="inline-flex items-center gap-2 text-xs text-slate-600 dark:text-slate-300">
          <input
            type="checkbox"
            checked={defaultForTeam}
            onChange={(e) => setDefaultForTeam(e.target.checked)}
          />
          <Star className="h-3.5 w-3.5 text-amber-500" aria-hidden="true" />
          Default for team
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
              const isSelected = activePortal?.id === v.id;
              return (
                <div
                  key={v.id}
                  className={`flex flex-col justify-between rounded-2xl border bg-white dark:bg-slate-900/70 p-5 ${
                    isSelected
                      ? 'border-sky-500 ring-1 ring-sky-500/30'
                      : 'border-slate-200 dark:border-slate-800'
                  }`}
                >
                  <div>
                    <div className="flex items-center justify-between gap-2 text-[11px] font-mono uppercase text-slate-500">
                      <span className="inline-flex items-center gap-1">
                        {v.kind}
                        {v.default_for_team && <Star className="h-3 w-3 text-amber-500" aria-label="Default team portal" />}
                      </span>
                      <span className="inline-flex items-center gap-1 truncate">
                        {v.share_scope === 'groups' ? (
                          <Users className="h-3 w-3" aria-hidden="true" />
                        ) : (
                          <Share2 className="h-3 w-3" aria-hidden="true" />
                        )}
                        {shareBadgeText(v)}
                      </span>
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
                    {v.kind === 'portal' ? (
                      <button
                        type="button"
                        onClick={() => setSearchParams({ view: v.id }, { replace: true })}
                        className="inline-flex items-center gap-1.5 text-xs font-semibold text-sky-600 dark:text-sky-400 hover:underline"
                      >
                        Open live portal
                        <ExternalLink className="h-3.5 w-3.5" aria-hidden="true" />
                      </button>
                    ) : (
                      <Link
                        to={launchPathFor(v)}
                        className="inline-flex items-center gap-1.5 text-xs font-semibold text-sky-600 dark:text-sky-400 hover:underline"
                      >
                        Open view
                        <ExternalLink className="h-3.5 w-3.5" aria-hidden="true" />
                      </Link>
                    )}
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
