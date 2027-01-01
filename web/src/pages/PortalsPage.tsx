// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useSearchParams } from 'react-router-dom';
import { LayoutGrid } from 'lucide-react';
import { errorText } from '../api/client';
import {
  enterpriseApi,
  type PortalWidgetConfig,
  type SavedView,
} from '../api/enterprise';
import { queryKeys } from '../api/queryKeys';
import type { AuthUser } from '../api/types';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { ToastBanner, type ToastNotice } from '../components/ToastBanner';
import {
  CreateSavedViewForm,
  type CreateSavedViewInput,
} from '../components/portal/CreateSavedViewForm';
import { PortalDashboard } from '../components/portal/PortalDashboard';
import { SavedViewCard } from '../components/portal/SavedViewCard';
import { shareBadgeText } from '../components/portal/savedViewHelpers';
import { phrase, t } from '../i18n/i18n';

export const PortalsPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const [searchParams, setSearchParams] = useSearchParams();
  const activeViewId = searchParams.get('view') ?? '';
  const [notice, setNotice] = useState<ToastNotice | null>(null);

  const query = useQuery({
    queryKey: queryKeys.savedViews,
    queryFn: () => enterpriseApi.listViews(),
  });

  const createMutation = useMutation({
    mutationFn: (vars: { payload: CreateSavedViewInput; resetForm: () => void }) =>
      enterpriseApi.createView(vars.payload),
    onSuccess: (created, { resetForm }) => {
      resetForm();
      setNotice({ kind: 'success', message: phrase('Portal / view saved.') });
      void qc.invalidateQueries({ queryKey: queryKeys.savedViews });
      if (created.kind === 'portal') {
        setSearchParams({ view: created.id }, { replace: true });
      }
    },
    onError: (err) => {
      setNotice({ kind: 'error', message: errorText(err, phrase('Save failed')) });
    },
  });

  const saveLayoutMutation = useMutation({
    mutationFn: ({ id, widgets }: { id: string; widgets: PortalWidgetConfig[] }) =>
      enterpriseApi.updateView(id, { layout: { widgets } }),
    onSuccess: () => {
      setNotice({ kind: 'success', message: phrase('Portal widget layout saved.') });
      void qc.invalidateQueries({ queryKey: queryKeys.savedViews });
    },
    onError: (err) => {
      setNotice({ kind: 'error', message: errorText(err, phrase('Failed to save layout')) });
    },
  });

  const deleteMutation = useMutation({
    mutationFn: (id: string) => enterpriseApi.deleteView(id),
    onSuccess: (_res, id) => {
      if (activeViewId === id) setSearchParams({}, { replace: true });
      setNotice({ kind: 'success', message: phrase('View removed.') });
      void qc.invalidateQueries({ queryKey: queryKeys.savedViews });
    },
    onError: (err) => {
      setNotice({ kind: 'error', message: errorText(err, phrase('Delete failed')) });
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
          {t('Portals & Shared Views')}
        </h1>
        <p className="text-sm text-slate-600 dark:text-slate-400">
          {t('Build live multi-widget monitoring portals, compare metrics across objects, and share by contact group with view or edit rights.')}
        </p>
      </div>

      <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />

      {activePortal && (
        <div className="space-y-2">
          <div className="flex items-center justify-between text-xs">
            <span className="font-mono uppercase tracking-wider text-slate-600 dark:text-slate-400">
              {t('Active Live Portal · {access}', { access: shareBadgeText(activePortal) })}
            </span>
            {activeViewId && (
              <button
                type="button"
                onClick={() => setSearchParams({}, { replace: true })}
                className="text-sky-700 dark:text-sky-400 hover:underline"
              >
                {t('Close canvas')}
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

      <CreateSavedViewForm
        isPending={createMutation.isPending}
        onCreate={(payload, resetForm) => createMutation.mutate({ payload, resetForm })}
      />

      <QueryStateGuard
        isLoading={query.isLoading}
        isError={query.isError}
        error={query.error}
        hasData={Boolean(query.data)}
        loadingLabel={t('Loading portals and saved views…')}
        title={t('Unable to load saved views')}
        onRetry={() => void query.refetch()}
      >
        {views.length === 0 ? (
          <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-10 text-center text-sm text-slate-600 dark:text-slate-400">
            {t('No saved views yet. Create your first team portal above.')}
          </div>
        ) : (
          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3">
            {views.map((v) => (
              <SavedViewCard
                key={v.id}
                view={v}
                isSelected={activePortal?.id === v.id}
                canDelete={v.owner === user.username || user.role === 'admin'}
                onOpenPortal={(id) => setSearchParams({ view: id }, { replace: true })}
                onDelete={(id) => deleteMutation.mutate(id)}
              />
            ))}
          </div>
        )}
      </QueryStateGuard>
    </div>
  );
};
