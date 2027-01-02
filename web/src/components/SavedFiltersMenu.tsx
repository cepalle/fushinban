// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useId, useRef, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Bookmark, ChevronDown, Trash2 } from 'lucide-react';
import { Link, useLocation } from 'react-router-dom';
import { getErrorMessage } from '../api/client';
import { enterpriseApi } from '../api/enterprise';
import { queryKeys } from '../api/queryKeys';
import type { AuthUser } from '../api/types';
import {
  hasFilters,
  isViewApplied,
  launchPathFor,
  savedFiltersFor,
  savedViewsOf,
  type FilteredPage,
} from './portal/savedViewHelpers';
import { t } from '../i18n/i18n';

/**
 * Names the filters and the order of a list, to find them back in one click. They are ordinary
 * saved views, so they also show with the dashboards.
 */
export const SavedFiltersMenu: React.FC<{ page: FilteredPage; user: AuthUser }> = ({
  page,
  user,
}) => {
  const qc = useQueryClient();
  const { search } = useLocation();
  const [open, setOpen] = useState(false);
  const [name, setName] = useState('');
  const [shareWithAll, setShareWithAll] = useState(false);
  const rootRef = useRef<HTMLDivElement>(null);
  const buttonRef = useRef<HTMLButtonElement>(null);
  const panelId = useId();

  const filtersActive = hasFilters(search);
  const query = useQuery({
    queryKey: queryKeys.savedViews,
    queryFn: () => enterpriseApi.listViews(),
    enabled: open || filtersActive,
  });
  const views = savedViewsOf(query.data ?? [], page, user.username);
  const activeView = filtersActive ? views.find((v) => isViewApplied(v, search)) : undefined;
  const trimmedName = name.trim();
  const sameName = views.find((v) => v.owner === user.username && v.name === trimmedName);

  const refresh = () => qc.invalidateQueries({ queryKey: queryKeys.savedViews });
  const saveMutation = useMutation({
    mutationFn: () => {
      const { kind, filters } = savedFiltersFor(page, search);
      if (sameName) return enterpriseApi.updateView(sameName.id, { filters });
      return enterpriseApi.createView({
        name: trimmedName,
        kind,
        filters,
        share_scope: shareWithAll ? 'all' : 'private',
      });
    },
    onSuccess: () => {
      setName('');
      setShareWithAll(false);
      return refresh();
    },
  });
  // Without the list, nobody knows whether the name is taken: saving would make a second one.
  const canSave = query.data !== undefined && trimmedName !== '' && !saveMutation.isPending;
  const deleteMutation = useMutation({
    mutationFn: (id: string) => enterpriseApi.deleteView(id),
    onSuccess: refresh,
  });
  const error = query.error ?? saveMutation.error ?? deleteMutation.error;

  useEffect(() => {
    if (!open) return;
    const onPointerDown = (e: PointerEvent) => {
      if (e.target instanceof Node && !rootRef.current?.contains(e.target)) setOpen(false);
    };
    document.addEventListener('pointerdown', onPointerDown);
    return () => document.removeEventListener('pointerdown', onPointerDown);
  }, [open]);

  return (
    <div
      ref={rootRef}
      className="relative"
      onKeyDown={(e) => {
        if (e.key !== 'Escape' || !open) return;
        e.stopPropagation();
        setOpen(false);
        buttonRef.current?.focus();
      }}
    >
      <button
        ref={buttonRef}
        type="button"
        aria-expanded={open}
        aria-controls={open ? panelId : undefined}
        onClick={() => setOpen((prev) => !prev)}
        className={`inline-flex h-8 items-center gap-1.5 rounded-lg border px-3 text-xs font-medium transition-colors ${
          activeView
            ? 'border-sky-500/50 bg-sky-500/10 text-sky-800 hover:bg-sky-500/15 dark:text-sky-200 dark:hover:bg-sky-500/20'
            : 'border-slate-300 hover:bg-slate-100 dark:border-slate-700 dark:hover:bg-slate-800'
        }`}
      >
        <Bookmark className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />{' '}{t('Saved filters')}
        {activeView && (
          <span
            data-testid="active-saved-filter"
            title={activeView.name}
            className="max-w-[140px] truncate rounded-full bg-sky-600/15 px-1.5 py-0.5 text-[11px] font-semibold text-sky-800 dark:bg-sky-400/20 dark:text-sky-200"
          >
            {activeView.name}
          </span>
        )}
        <ChevronDown className="h-3 w-3 shrink-0" aria-hidden="true" />
      </button>

      {open && (
        <div
          id={panelId}
          className="absolute left-0 z-30 mt-1 w-72 max-w-[calc(100vw-2rem)] space-y-3 rounded-xl border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 p-3 text-xs shadow-xl sm:left-auto sm:right-0"
        >
          {query.data === undefined ? (
            query.isLoading && <p className="text-slate-600 dark:text-slate-400">{t('Loading…')}</p>
          ) : views.length === 0 ? (
            <p className="text-slate-600 dark:text-slate-400">{t('No saved filters for this list yet.')}</p>
          ) : (
            <ul className="max-h-64 space-y-0.5 overflow-y-auto">
              {views.map((view) => {
                const mine = view.owner === user.username;
                const applied = isViewApplied(view, search);
                return (
                  <li key={view.id} className="flex items-center gap-1">
                    <Link
                      to={launchPathFor(view)}
                      aria-current={applied || undefined}
                      onClick={() => setOpen(false)}
                      className={`min-w-0 flex-1 truncate rounded-lg px-2 py-1.5 hover:bg-slate-100 dark:hover:bg-slate-800 ${
                        applied ? 'font-semibold text-sky-700 dark:text-sky-300' : ''
                      }`}
                    >
                      {view.name}
                      {!mine && (
                        <span className="text-slate-600 dark:text-slate-400"> · {view.owner}</span>
                      )}
                    </Link>
                    {(mine || user.role === 'admin') && (
                      <button
                        type="button"
                        aria-label={t('Delete {name}', { name: view.name })}
                        disabled={deleteMutation.isPending}
                        onClick={() => deleteMutation.mutate(view.id)}
                        className="rounded-lg p-1.5 text-slate-600 dark:text-slate-400 hover:bg-rose-500/10 hover:text-rose-700 dark:hover:text-rose-300 disabled:opacity-50"
                      >
                        <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                      </button>
                    )}
                  </li>
                );
              })}
            </ul>
          )}

          <form
            className="space-y-2 border-t border-slate-200 dark:border-slate-800 pt-3"
            onSubmit={(e) => {
              e.preventDefault();
              if (canSave && hasFilters(search)) saveMutation.mutate();
            }}
          >
            {hasFilters(search) ? (
              <>
                <div className="flex gap-2">
                  <input
                    type="text"
                    maxLength={120}
                    value={name}
                    onChange={(e) => setName(e.target.value)}
                    aria-label={t('Name for the current filters')}
                    placeholder={t('Name for the current filters')}
                    className="min-w-0 flex-1 rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-2.5 py-1.5"
                  />
                  <button
                    type="submit"
                    disabled={!canSave}
                    className="rounded-lg bg-sky-700 px-3 py-1.5 font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
                  >
                    {sameName ? t('Replace') : t('Save')}
                  </button>
                </div>
                {user.role === 'admin' && !sameName && (
                  <label className="inline-flex items-center gap-2 text-slate-600 dark:text-slate-300">
                    <input
                      type="checkbox"
                      checked={shareWithAll}
                      onChange={(e) => setShareWithAll(e.target.checked)}
                    />
                    {t('Share with everyone')}
                  </label>
                )}
              </>
            ) : (
              <p className="text-slate-600 dark:text-slate-400">
                {t('Filter or sort the list, then come back here to save it.')}
              </p>
            )}
          </form>

          {error && (
            <p role="alert" className="text-rose-800 dark:text-rose-300">
              {getErrorMessage(error, t('Saved filters are not available'))}
            </p>
          )}
        </div>
      )}
    </div>
  );
};
