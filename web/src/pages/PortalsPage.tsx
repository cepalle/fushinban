// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useReducer, useRef, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  ArrowLeft,
  ChevronLeft,
  ChevronRight,
  CopyPlus,
  LayoutGrid,
  Pause,
  Play,
  Plus,
  Settings2,
  Trash2,
  Tv,
  X,
} from 'lucide-react';
import { Link, useNavigate, useSearchParams } from 'react-router-dom';
import { errorText } from '../api/client';
import { enterpriseApi, type SavedView } from '../api/enterprise';
import { queryKeys } from '../api/queryKeys';
import type { AuthUser } from '../api/types';
import { HelpLink } from '../components/HelpLink';
import { ModalDialog } from '../components/ModalDialog';
import { DashboardForm, type DashboardInput } from '../components/portal/DashboardForm';
import { BUTTON, PRIMARY_BUTTON } from '../components/portal/formStyles';
import {
  createInitialPlaylistModel,
  currentPlaylistViewId,
  isPlaylistActive,
  parsePlaylistQuery,
  updatePlaylist,
} from '../components/portal/playlistMachine';
import { PortalDashboard } from '../components/portal/PortalDashboard';
import { writeLayout } from '../components/portal/portalWidgets';
import { SavedViewCard } from '../components/portal/SavedViewCard';
import { canDeleteView, canEditView, launchPathFor } from '../components/portal/savedViewHelpers';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { ToastBanner, type ToastNotice } from '../components/ToastBanner';
import { isModalOpen } from '../hooks/useFocusTrap';
import { useWallMode } from '../hooks/useWallMode';
import { type DisplayText, phrase, show, t } from '../i18n/i18n';

/** The value of `view` that shows them all, even when one of them opens first. */
const ALL = 'all';
const HUD_HIDE_DELAY_MS = 4_000;

type Dialog =
  | { readonly kind: 'create' }
  | { readonly kind: 'details'; readonly view: SavedView }
  | { readonly kind: 'delete'; readonly view: SavedView };

const Section: React.FC<{
  title: string;
  views: readonly SavedView[];
  user: AuthUser;
  onDelete: (view: SavedView) => void;
}> = ({ title, views, user, onDelete }) =>
  views.length > 0 && (
    <section className="space-y-2.5">
      <h2 className="text-sm font-semibold">{title}</h2>
      <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4">
        {views.map((view) => (
          <SavedViewCard
            key={view.id}
            view={view}
            canDelete={canDeleteView(view, user)}
            onDelete={onDelete}
          />
        ))}
      </div>
    </section>
  );

/** The dashboards: one of them on screen, a rotating TV playlist, or all those one can open. */
export const PortalsPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const navigate = useNavigate();
  const [searchParams, setSearchParams] = useSearchParams();
  const { wallMode, toggleWallMode } = useWallMode();
  const asked = searchParams.get('view') ?? '';
  const rawPlaylist = searchParams.get('playlist');
  const rawEvery = searchParams.get('every');
  const [notice, setNotice] = useState<ToastNotice | null>(null);
  const [dialog, setDialog] = useState<Dialog | null>(null);
  /** The dashboard just created, which opens ready to be changed. */
  const [freshId, setFreshId] = useState('');

  const query = useQuery({
    queryKey: queryKeys.savedViews,
    queryFn: () => enterpriseApi.listViews(),
  });
  // The server knows which one comes first for whom: that of a group before that of everyone.
  const first = useQuery({
    queryKey: queryKeys.savedViewsDefault,
    queryFn: () => enterpriseApi.defaultView(),
    enabled: asked === '' && !rawPlaylist,
  });

  const views = useMemo(() => query.data ?? [], [query.data]);
  const dashboards = useMemo(
    () =>
      views
        .filter(({ kind }) => kind === 'portal')
        .sort((a, b) => a.name.localeCompare(b.name)),
    [views],
  );
  const dashboardIds = useMemo(() => dashboards.map((d) => d.id), [dashboards]);

  const parsedPlaylist = useMemo(
    () => parsePlaylistQuery(rawPlaylist, rawEvery, dashboardIds),
    [rawPlaylist, rawEvery, dashboardIds],
  );
  const [playlist, dispatchPlaylist] = useReducer(
    updatePlaylist,
    undefined,
    () => createInitialPlaylistModel(),
  );

  useEffect(() => {
    dispatchPlaylist({
      type: 'sync',
      ids: parsedPlaylist.ids,
      intervalSeconds: parsedPlaylist.intervalSeconds,
    });
  }, [parsedPlaylist.ids, parsedPlaylist.intervalSeconds]);

  const playlistActive = isPlaylistActive(playlist);

  const [editingDashboard, setEditingDashboard] = useState(false);

  // 1-second rotation ticker while playlist is active, unpaused, and not editing or in a dialog.
  useEffect(() => {
    if (!playlistActive || playlist.paused || editingDashboard || dialog !== null) return;
    const timer = window.setInterval(() => {
      if (isModalOpen()) return;
      dispatchPlaylist({ type: 'tick' });
    }, 1000);
    return () => window.clearInterval(timer);
  }, [playlistActive, playlist.paused, editingDashboard, dialog]);

  // Auto-hide playlist HUD after pointer inactivity (stays visible when paused).
  const hideTimerRef = useRef<number | null>(null);
  useEffect(() => {
    if (!playlistActive) return;
    const clearHideTimer = () => {
      if (hideTimerRef.current !== null) {
        window.clearTimeout(hideTimerRef.current);
        hideTimerRef.current = null;
      }
    };
    const scheduleHide = () => {
      clearHideTimer();
      if (playlist.paused) return;
      hideTimerRef.current = window.setTimeout(() => {
        dispatchPlaylist({ type: 'set_hud_visible', visible: false });
      }, HUD_HIDE_DELAY_MS);
    };
    const reveal = () => {
      dispatchPlaylist({ type: 'set_hud_visible', visible: true });
      scheduleHide();
    };
    scheduleHide();
    window.addEventListener('pointermove', reveal, { passive: true });
    return () => {
      clearHideTimer();
      window.removeEventListener('pointermove', reveal);
    };
  }, [playlistActive, playlist.paused]);

  const stopPlaylist = () => {
    const activeId = currentPlaylistViewId(playlist);
    setSearchParams(
      (previous) => {
        const next = new URLSearchParams(previous);
        next.delete('playlist');
        next.delete('every');
        if (activeId) next.set('view', activeId);
        return next;
      },
      { replace: true },
    );
  };

  const startPlaylist = () => {
    if (dashboards.length < 2) return;
    if (!wallMode) toggleWallMode();
    void navigate(`/portals?playlist=all&every=30`);
  };

  const playlistViewId = playlistActive ? currentPlaylistViewId(playlist) : null;
  const openId =
    playlistViewId ??
    (asked || (first.data?.view?.kind === 'portal' ? first.data.view.id : ''));
  const view = openId === ALL ? undefined : dashboards.find(({ id }) => id === openId);

  const suggestedGroups = useMemo(() => {
    const set = new Set<string>();
    for (const item of views) {
      for (const g of item.share_groups ?? []) {
        if (g.trim()) set.add(g.trim());
      }
      if (item.team?.trim()) set.add(item.team.trim());
    }
    return Array.from(set).sort((a, b) => a.localeCompare(b));
  }, [views]);

  const refresh = () => qc.invalidateQueries({ queryKey: queryKeys.savedViews });
  const fail = (fallback: DisplayText) => (err: unknown) =>
    setNotice({ kind: 'error', message: errorText(err, fallback) });
  const openNew = async (created: SavedView, edit: boolean) => {
    setDialog(null);
    await refresh();
    if (edit) setFreshId(created.id);
    void navigate(launchPathFor(created));
  };

  const createMutation = useMutation({
    mutationFn: (input: DashboardInput) => enterpriseApi.createView({ ...input, kind: 'portal' }),
    onSuccess: (created) => openNew(created, true),
  });
  const copyMutation = useMutation({
    mutationFn: ({ name, description, layout, filters }: SavedView) =>
      enterpriseApi.createView({
        name: t('{name} (copy)', { name }).slice(0, 120),
        description,
        kind: 'portal',
        share_scope: 'private',
        layout,
        filters,
      }),
    onSuccess: (created) => openNew(created, true),
    onError: fail(phrase('Save failed')),
  });
  const detailsMutation = useMutation({
    mutationFn: ({ id, input }: { id: string; input: DashboardInput }) =>
      enterpriseApi.updateView(id, { ...input }),
    onSuccess: () => {
      setDialog(null);
      return refresh();
    },
  });
  const layoutMutation = useMutation({
    mutationFn: ({ id, layout }: { id: string; layout: Record<string, unknown> }) =>
      enterpriseApi.updateView(id, { layout }),
    onSuccess: refresh,
  });
  const deleteMutation = useMutation({
    mutationFn: ({ id }: SavedView) => enterpriseApi.deleteView(id),
    onSuccess: async (_, deleted) => {
      setDialog(null);
      setNotice({ kind: 'success', message: phrase('"{name}" is deleted.', { name: deleted.name }) });
      if (deleted.id === openId) void navigate(`/portals?view=${ALL}`, { replace: true });
      await refresh();
    },
  });

  const openDialog = (next: Dialog) => {
    createMutation.reset();
    detailsMutation.reset();
    deleteMutation.reset();
    setDialog(next);
  };
  const dialogError = createMutation.error ?? detailsMutation.error ?? deleteMutation.error;
  const isBusy = createMutation.isPending || detailsMutation.isPending || deleteMutation.isPending;
  const mine = (v: SavedView) => v.owner === user.username;

  return (
    <div className="space-y-5">
      {view ? (
        <div className="flex flex-wrap items-end justify-between gap-3">
          <div className="min-w-0">
            <Link
              to={`/portals?view=${ALL}`}
              className="inline-flex items-center gap-1 text-xs font-semibold text-sky-700 hover:underline dark:text-sky-400"
            >
              <ArrowLeft className="h-3.5 w-3.5" aria-hidden="true" />
              {t('All dashboards')}
            </Link>
            <div className="flex items-center gap-2">
              <h1 className="break-words text-2xl font-bold tracking-tight">{view.name}</h1>
              <HelpLink
                page="console"
                anchor={{ en: 'dashboards', fr: 'tableaux-de-bord' }}
                topic={t('Dashboards')}
              />
            </div>
            {view.description && (
              <p className="text-sm text-slate-600 dark:text-slate-400">{view.description}</p>
            )}
          </div>
          <div className="flex flex-wrap items-center gap-2">
            {dashboards.length > 1 && (
              <select
                aria-label={t('Go to another dashboard')}
                value={view.id}
                onChange={(e) => {
                  const next = dashboards.find(({ id }) => id === e.target.value);
                  if (next) void navigate(launchPathFor(next));
                }}
                className="max-w-64 rounded-lg border border-slate-300 bg-white px-2.5 py-1.5 text-xs dark:border-slate-700 dark:bg-slate-900"
              >
                {dashboards.map(({ id, name }) => (
                  <option key={id} value={id}>
                    {name}
                  </option>
                ))}
              </select>
            )}
            <button
              type="button"
              disabled={copyMutation.isPending}
              onClick={() => copyMutation.mutate(view)}
              className={BUTTON}
            >
              <CopyPlus className="h-3.5 w-3.5" aria-hidden="true" />
              {t('Duplicate')}
            </button>
            {canEditView(view, user) && (
              <button
                type="button"
                onClick={() => openDialog({ kind: 'details', view })}
                className={BUTTON}
              >
                <Settings2 className="h-3.5 w-3.5" aria-hidden="true" />
                {t('Name and sharing')}
              </button>
            )}
            {canDeleteView(view, user) && (
              <button
                type="button"
                onClick={() => openDialog({ kind: 'delete', view })}
                aria-label={t('Delete {name}', { name: view.name })}
                title={t('Delete')}
                className={BUTTON}
              >
                <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
              </button>
            )}
          </div>
        </div>
      ) : (
        <div className="flex flex-wrap items-end justify-between gap-3">
          <div>
            <div className="flex items-center gap-2">
              <h1 className="inline-flex items-center gap-2 text-2xl font-bold tracking-tight">
                <LayoutGrid className="h-6 w-6 text-sky-500" aria-hidden="true" />
                {t('Dashboards')}
              </h1>
              <HelpLink
                page="console"
                anchor={{ en: 'dashboards', fr: 'tableaux-de-bord' }}
                topic={t('Dashboards')}
              />
            </div>
            <p className="text-sm text-slate-600 dark:text-slate-400">
              {t('What you want to keep in sight, from one figure to every detail, for you or for your team.')}
            </p>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            {dashboards.length >= 2 && (
              <button type="button" onClick={startPlaylist} className={BUTTON}>
                <Tv className="h-3.5 w-3.5" aria-hidden="true" />
                {t('TV Playlist')}
              </button>
            )}
            <button
              type="button"
              onClick={() => openDialog({ kind: 'create' })}
              className={PRIMARY_BUTTON}
            >
              <Plus className="h-3.5 w-3.5" aria-hidden="true" />
              {t('New dashboard')}
            </button>
          </div>
        </div>
      )}

      <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />

      <QueryStateGuard
        isLoading={query.isLoading || (asked === '' && !rawPlaylist && first.isLoading)}
        isError={query.isError}
        error={query.error}
        hasData={query.data !== undefined && !(asked === '' && !rawPlaylist && first.isLoading)}
        loadingLabel={t('Loading the dashboards…')}
        title={t('Unable to load the dashboards')}
        onRetry={() => void query.refetch()}
      >
        {view ? (
          <PortalDashboard
            key={view.id}
            view={view}
            canEdit={canEditView(view, user)}
            startEditing={freshId === view.id}
            onEditingChange={setEditingDashboard}
            saving={layoutMutation.isPending}
            onSaveLayout={async (layout) => {
              await layoutMutation.mutateAsync({ id: view.id, layout: writeLayout(layout) });
            }}
          />
        ) : (
          <div className="space-y-6">
            {rawPlaylist && !playlistActive && (
              <p
                role="alert"
                className="rounded-xl border border-amber-500/45 bg-amber-500/10 px-4 py-2.5 text-xs text-amber-800 dark:text-amber-300"
              >
                {t('TV Playlist requires at least two accessible dashboards matching the playlist parameter.')}
              </p>
            )}
            {asked !== '' && asked !== ALL && (
              <p
                role="alert"
                className="rounded-xl border border-amber-500/45 bg-amber-500/10 px-4 py-2.5 text-xs text-amber-800 dark:text-amber-300"
              >
                {t('This dashboard no longer exists, or is not shared with you.')}
              </p>
            )}
            {dashboards.length === 0 && (
              <div className="rounded-2xl border border-dashed border-slate-300 p-10 text-center dark:border-slate-700">
                <p className="text-sm text-slate-600 dark:text-slate-400">
                  {t('No dashboard yet: start from a template, then change whatever you want in it.')}
                </p>
                <button
                  type="button"
                  onClick={() => openDialog({ kind: 'create' })}
                  className={`mt-4 ${PRIMARY_BUTTON}`}
                >
                  <Plus className="h-3.5 w-3.5" aria-hidden="true" />
                  {t('Create the first one')}
                </button>
              </div>
            )}
            <Section
              title={t('My dashboards')}
              views={dashboards.filter(mine)}
              user={user}
              onDelete={(v) => openDialog({ kind: 'delete', view: v })}
            />
            <Section
              title={t('Shared with me')}
              views={dashboards.filter((v) => !mine(v))}
              user={user}
              onDelete={(v) => openDialog({ kind: 'delete', view: v })}
            />
            <Section
              title={t('Saved filters')}
              views={views.filter(({ kind }) => kind !== 'portal')}
              user={user}
              onDelete={(v) => openDialog({ kind: 'delete', view: v })}
            />
          </div>
        )}
      </QueryStateGuard>

      {playlistActive && view && (
        <div
          role="region"
          aria-label={t('TV Playlist controls')}
          data-testid="playlist-hud"
          onFocus={() => dispatchPlaylist({ type: 'set_hud_visible', visible: true })}
          onMouseEnter={() => dispatchPlaylist({ type: 'set_hud_visible', visible: true })}
          className={`fixed bottom-4 left-4 z-40 flex items-center gap-2 rounded-full border border-slate-300 bg-white/95 px-3 py-1.5 text-xs text-slate-900 shadow-lg backdrop-blur-xs transition-opacity duration-300 dark:border-slate-700 dark:bg-slate-900/95 dark:text-slate-100 ${
            playlist.hudVisible || playlist.paused
              ? 'opacity-100'
              : 'opacity-0 focus-within:opacity-100 hover:opacity-100'
          }`}
        >
          <Tv className="h-3.5 w-3.5 shrink-0 text-sky-600 dark:text-sky-400" aria-hidden="true" />
          <span className="max-w-40 truncate font-semibold">{view.name}</span>
          <span className="font-mono text-[11px] tabular-nums text-slate-600 dark:text-slate-400">
            {playlist.index + 1}/{playlist.ids.length}
          </span>
          <span className="rounded bg-slate-100 px-1.5 py-0.5 font-mono text-[11px] tabular-nums text-slate-700 dark:bg-slate-800 dark:text-slate-300">
            {playlist.paused ? t('Paused') : `${playlist.remainingSeconds}s`}
          </span>
          <div className="flex items-center gap-0.5">
            <button
              type="button"
              aria-label={t('Previous dashboard')}
              onClick={() => dispatchPlaylist({ type: 'prev' })}
              className="rounded-full p-1 hover:bg-slate-200 dark:hover:bg-slate-800"
            >
              <ChevronLeft className="h-3.5 w-3.5" aria-hidden="true" />
            </button>
            <button
              type="button"
              aria-label={playlist.paused ? t('Resume playlist') : t('Pause playlist')}
              aria-pressed={playlist.paused}
              onClick={() => dispatchPlaylist({ type: 'toggle_pause' })}
              className="rounded-full p-1 hover:bg-slate-200 dark:hover:bg-slate-800"
            >
              {playlist.paused ? (
                <Play className="h-3.5 w-3.5 text-sky-600 dark:text-sky-400" aria-hidden="true" />
              ) : (
                <Pause className="h-3.5 w-3.5" aria-hidden="true" />
              )}
            </button>
            <button
              type="button"
              aria-label={t('Next dashboard')}
              onClick={() => dispatchPlaylist({ type: 'next' })}
              className="rounded-full p-1 hover:bg-slate-200 dark:hover:bg-slate-800"
            >
              <ChevronRight className="h-3.5 w-3.5" aria-hidden="true" />
            </button>
            <button
              type="button"
              aria-label={t('Stop playlist')}
              title={t('Stop playlist')}
              onClick={stopPlaylist}
              className="ml-0.5 rounded-full p-1 text-slate-500 hover:bg-rose-500/15 hover:text-rose-600 dark:hover:text-rose-400"
            >
              <X className="h-3.5 w-3.5" aria-hidden="true" />
            </button>
          </div>
        </div>
      )}

      <ModalDialog
        open={dialog !== null}
        onClose={() => setDialog(null)}
        busy={isBusy}
        maxWidthClass={dialog?.kind === 'delete' ? 'max-w-md' : 'max-w-2xl'}
        title={
          dialog?.kind === 'create'
            ? t('New dashboard')
            : dialog?.kind === 'details'
              ? t('Name and sharing')
              : t('Delete "{name}"?', { name: dialog?.view.name ?? '' })
        }
      >
        {dialog?.kind === 'create' && (
          <DashboardForm
            user={user}
            suggestedGroups={suggestedGroups}
            pending={isBusy}
            onSubmit={(input) => createMutation.mutate(input)}
          />
        )}
        {dialog?.kind === 'details' && (
          <DashboardForm
            user={user}
            view={dialog.view}
            suggestedGroups={suggestedGroups}
            pending={isBusy}
            onSubmit={(input) => detailsMutation.mutate({ id: dialog.view.id, input })}
          />
        )}
        {dialog?.kind === 'delete' && (
          <div className="space-y-4 text-sm">
            <p>
              {dialog.view.share_scope === 'private'
                ? t('It cannot be brought back.')
                : t('It cannot be brought back, and disappears for everyone it is shared with.')}
            </p>
            <div className="flex justify-end gap-2">
              <button
                type="button"
                disabled={isBusy}
                onClick={() => setDialog(null)}
                className={BUTTON}
              >
                {t('Cancel')}
              </button>
              <button
                type="button"
                disabled={isBusy}
                onClick={() => deleteMutation.mutate(dialog.view)}
                className="inline-flex items-center gap-1.5 rounded-lg bg-rose-700 px-3 py-1.5 text-xs font-semibold text-white hover:bg-rose-800 disabled:opacity-50"
              >
                <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                {t('Delete')}
              </button>
            </div>
          </div>
        )}
        {dialogError && (
          <p role="alert" className="mt-3 text-xs text-rose-800 dark:text-rose-300">
            {show(errorText(dialogError, phrase('Save failed')))}
          </p>
        )}
      </ModalDialog>
    </div>
  );
};
