// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { LayoutGrid, Plus } from 'lucide-react';
import { Link } from 'react-router-dom';
import { errorText } from '../../api/client';
import { enterpriseApi, type SavedView } from '../../api/enterprise';
import { queryKeys } from '../../api/queryKeys';
import type { AuthUser } from '../../api/types';
import { phrase, show, t } from '../../i18n/i18n';
import { ModalDialog } from '../ModalDialog';
import { QueryStateGuard } from '../QueryStateGuard';
import { BUTTON, INPUT, PRIMARY_BUTTON } from './formStyles';
import { nextWidgetId, readLayout, writeLayout, type DashboardWidget } from './portalWidgets';
import { canEditView, launchPathFor } from './savedViewHelpers';

export type NewWidget = Omit<DashboardWidget, 'id'>;

function withWidget(view: Pick<SavedView, 'layout' | 'filters'>, widget: NewWidget): Record<string, unknown> {
  const layout = readLayout(view);
  return writeLayout({ ...layout, widgets: [...layout.widgets, { ...widget, id: nextWidgetId(layout.widgets) }] });
}

/** Keeps what is on screen as an element of a dashboard, an existing one or a new one. */
export const AddToDashboard: React.FC<{
  widget: NewWidget;
  user: AuthUser;
  className?: string;
}> = ({ widget, user, className = BUTTON }) => {
  const qc = useQueryClient();
  const [open, setOpen] = useState(false);
  const [name, setName] = useState('');
  // Read again each time: adding to an old copy would undo what others changed since.
  const query = useQuery({
    queryKey: queryKeys.savedViews,
    queryFn: () => enterpriseApi.listViews(),
    enabled: open,
    staleTime: 0,
  });
  const dashboards = (query.data ?? []).filter((view) => view.kind === 'portal' && canEditView(view, user));
  const mutation = useMutation({
    mutationFn: (to: SavedView | string) =>
      typeof to === 'string'
        ? enterpriseApi.createView({
            name: to,
            kind: 'portal',
            share_scope: 'private',
            layout: withWidget({ layout: { version: 2, widgets: [] }, filters: {} }, widget),
          })
        : enterpriseApi.updateView(to.id, { layout: withWidget(to, widget) }),
    onSuccess: () => qc.invalidateQueries({ queryKey: queryKeys.savedViews }),
  });
  const close = () => {
    setOpen(false);
    setName('');
    mutation.reset();
  };
  const done = mutation.data;

  return (
    <>
      <button type="button" onClick={() => setOpen(true)} className={className}>
        <LayoutGrid className="h-3.5 w-3.5" aria-hidden="true" />
        {t('Add to a dashboard')}
      </button>
      <ModalDialog open={open} onClose={close} busy={mutation.isPending} title={t('Add to a dashboard')}>
        {done ? (
          <div className="space-y-4 text-sm">
            <p role="status">{t('Added to "{name}".', { name: done.name })}</p>
            <div className="flex justify-end gap-2">
              <button type="button" onClick={close} className={BUTTON}>{t('Stay here')}</button>
              <Link to={launchPathFor(done)} onClick={close} className={PRIMARY_BUTTON}>{t('Open the dashboard')}</Link>
            </div>
          </div>
        ) : (
          <div className="space-y-4">
            <QueryStateGuard
              compact
              isLoading={query.isFetching}
              isError={query.isError}
              error={query.error}
              hasData={query.data !== undefined && !query.isFetching}
              loadingLabel={t('Loading…')}
              onRetry={() => void query.refetch()}
            >
              {dashboards.length > 0 && (
                <ul className="max-h-64 space-y-1 overflow-y-auto">
                  {dashboards.map((view) => (
                    <li key={view.id}>
                      <button
                        type="button"
                        disabled={mutation.isPending}
                        onClick={() => mutation.mutate(view)}
                        className="w-full truncate rounded-lg border border-slate-200 px-3 py-2 text-left text-xs font-medium hover:border-sky-500 hover:bg-sky-500/5 disabled:opacity-50 dark:border-slate-800"
                      >
                        {view.name}
                        {view.owner !== user.username && (
                          <span className="text-slate-600 dark:text-slate-400"> · {view.owner}</span>
                        )}
                      </button>
                    </li>
                  ))}
                </ul>
              )}
            </QueryStateGuard>
            <form
              className="flex gap-2"
              onSubmit={(e) => {
                e.preventDefault();
                if (name.trim()) mutation.mutate(name.trim());
              }}
            >
              <input
                type="text"
                maxLength={120}
                value={name}
                onChange={(e) => setName(e.target.value)}
                aria-label={t('Name of a new dashboard')}
                placeholder={t('Name of a new dashboard')}
                className={INPUT}
              />
              <button type="submit" disabled={!name.trim() || mutation.isPending} className={PRIMARY_BUTTON}>
                <Plus className="h-3.5 w-3.5" aria-hidden="true" />
                {t('Create')}
              </button>
            </form>
            {mutation.isError && (
              <p role="alert" className="text-xs text-rose-800 dark:text-rose-300">
                {show(errorText(mutation.error, phrase('Save failed')))}
              </p>
            )}
          </div>
        )}
      </ModalDialog>
    </>
  );
};
