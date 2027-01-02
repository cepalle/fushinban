// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { ArrowLeft, CopyPlus, LayoutGrid, Plus, Settings2, Trash2 } from 'lucide-react';
import { Link, useNavigate, useSearchParams } from 'react-router-dom';
import { errorText } from '../api/client';
import { enterpriseApi, type SavedView } from '../api/enterprise';
import { queryKeys } from '../api/queryKeys';
import type { AuthUser } from '../api/types';
import { HelpLink } from '../components/HelpLink';
import { ModalDialog } from '../components/ModalDialog';
import { DashboardForm, type DashboardInput } from '../components/portal/DashboardForm';
import { BUTTON, PRIMARY_BUTTON } from '../components/portal/formStyles';
import { PortalDashboard } from '../components/portal/PortalDashboard';
import { writeLayout } from '../components/portal/portalWidgets';
import { SavedViewCard } from '../components/portal/SavedViewCard';
import { canDeleteView, canEditView, launchPathFor } from '../components/portal/savedViewHelpers';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { ToastBanner, type ToastNotice } from '../components/ToastBanner';
import { type DisplayText, phrase, show, t } from '../i18n/i18n';

/** The value of `view` that shows them all, even when one of them opens first. */
const ALL = 'all';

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
          <SavedViewCard key={view.id} view={view} canDelete={canDeleteView(view, user)} onDelete={onDelete} />
        ))}
      </div>
    </section>
  );

/** The dashboards: one of them on screen, or all those one can open. */
export const PortalsPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const navigate = useNavigate();
  const [searchParams] = useSearchParams();
  const asked = searchParams.get('view') ?? '';
  const [notice, setNotice] = useState<ToastNotice | null>(null);
  const [dialog, setDialog] = useState<Dialog | null>(null);
  /** The dashboard just created, which opens ready to be changed. */
  const [freshId, setFreshId] = useState('');

  const query = useQuery({ queryKey: queryKeys.savedViews, queryFn: () => enterpriseApi.listViews() });
  // The server knows which one comes first for whom: that of a group before that of everyone.
  const first = useQuery({
    queryKey: queryKeys.savedViewsDefault,
    queryFn: () => enterpriseApi.defaultView(),
    enabled: asked === '',
  });

  const views = query.data ?? [];
  const dashboards = views.filter(({ kind }) => kind === 'portal').sort((a, b) => a.name.localeCompare(b.name));
  const openId = asked || (first.data?.view?.kind === 'portal' ? first.data.view.id : '');
  const view = openId === ALL ? undefined : dashboards.find(({ id }) => id === openId);

  const refresh = () => qc.invalidateQueries({ queryKey: queryKeys.savedViews });
  const fail = (fallback: DisplayText) => (err: unknown) => setNotice({ kind: 'error', message: errorText(err, fallback) });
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
    mutationFn: ({ id, input }: { id: string; input: DashboardInput }) => enterpriseApi.updateView(id, { ...input }),
    onSuccess: () => {
      setDialog(null);
      return refresh();
    },
  });
  const layoutMutation = useMutation({
    mutationFn: ({ id, layout }: { id: string; layout: Record<string, unknown> }) => enterpriseApi.updateView(id, { layout }),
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
            {view.description && <p className="text-sm text-slate-600 dark:text-slate-400">{view.description}</p>}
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
                  <option key={id} value={id}>{name}</option>
                ))}
              </select>
            )}
            <button type="button" disabled={copyMutation.isPending} onClick={() => copyMutation.mutate(view)} className={BUTTON}>
              <CopyPlus className="h-3.5 w-3.5" aria-hidden="true" />
              {t('Duplicate')}
            </button>
            {canEditView(view, user) && (
              <button type="button" onClick={() => openDialog({ kind: 'details', view })} className={BUTTON}>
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
          <button type="button" onClick={() => openDialog({ kind: 'create' })} className={PRIMARY_BUTTON}>
            <Plus className="h-3.5 w-3.5" aria-hidden="true" />
            {t('New dashboard')}
          </button>
        </div>
      )}

      <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />

      <QueryStateGuard
        isLoading={query.isLoading || (asked === '' && first.isLoading)}
        isError={query.isError}
        error={query.error}
        hasData={query.data !== undefined && !(asked === '' && first.isLoading)}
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
            saving={layoutMutation.isPending}
            onSaveLayout={async (layout) => {
              await layoutMutation.mutateAsync({ id: view.id, layout: writeLayout(layout) });
            }}
          />
        ) : (
          <div className="space-y-6">
            {asked !== '' && asked !== ALL && (
              <p role="alert" className="rounded-xl border border-amber-500/45 bg-amber-500/10 px-4 py-2.5 text-xs text-amber-800 dark:text-amber-300">
                {t('This dashboard no longer exists, or is not shared with you.')}
              </p>
            )}
            {dashboards.length === 0 && (
              <div className="rounded-2xl border border-dashed border-slate-300 p-10 text-center dark:border-slate-700">
                <p className="text-sm text-slate-600 dark:text-slate-400">
                  {t('No dashboard yet: start from a template, then change whatever you want in it.')}
                </p>
                <button type="button" onClick={() => openDialog({ kind: 'create' })} className={`mt-4 ${PRIMARY_BUTTON}`}>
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
          <DashboardForm user={user} pending={isBusy} onSubmit={(input) => createMutation.mutate(input)} />
        )}
        {dialog?.kind === 'details' && (
          <DashboardForm
            user={user}
            view={dialog.view}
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
              <button type="button" disabled={isBusy} onClick={() => setDialog(null)} className={BUTTON}>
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
