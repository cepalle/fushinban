// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Share2, Star, Trash2, Users } from 'lucide-react';
import { Link } from 'react-router-dom';
import type { SavedView } from '../../api/enterprise';
import { isEmptySelection, selectionLabel } from '../../explore/selection';
import { t } from '../../i18n/i18n';
import { ICON_BUTTON } from './formStyles';
import { readLayout } from './portalWidgets';
import { launchPathFor, shareBadgeText, viewKindLabel } from './savedViewHelpers';

/** A dashboard, or the saved filters of a page: the whole card opens it. */
export const SavedViewCard: React.FC<{
  view: SavedView;
  canDelete: boolean;
  onDelete: (view: SavedView) => void;
}> = ({ view, canDelete, onDelete }) => {
  const layout = view.kind === 'portal' ? readLayout(view) : undefined;
  return (
    <div className="relative flex flex-col rounded-2xl border border-slate-200 bg-white p-4 hover:border-sky-500 dark:border-slate-800 dark:bg-slate-900/70">
      <div className="flex items-start gap-2">
        <h3 className="flex min-w-0 flex-1 items-center gap-1.5 text-sm font-semibold">
          <Link to={launchPathFor(view)} className="truncate after:absolute after:inset-0 after:rounded-2xl hover:underline">
            {view.name}
          </Link>
          {view.default_for_team && (
            <Star className="h-3.5 w-3.5 shrink-0 text-amber-500" aria-label={t('Opens first')} />
          )}
        </h3>
        {canDelete && (
          <button
            type="button"
            onClick={() => onDelete(view)}
            aria-label={t('Delete {name}', { name: view.name })}
            title={t('Delete')}
            className={`relative z-10 -m-1 ${ICON_BUTTON}`}
          >
            <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
          </button>
        )}
      </div>
      {view.description && <p className="mt-1 text-xs text-slate-600 dark:text-slate-400">{view.description}</p>}
      <p className="mt-2 text-[11px] text-slate-600 dark:text-slate-400">
        {layout
          ? [
              layout.widgets.length === 1 ? t('1 element') : t('{count} elements', { count: layout.widgets.length }),
              !isEmptySelection(layout.scope) && selectionLabel(layout.scope),
            ]
              .filter(Boolean)
              .join(' · ')
          : viewKindLabel(view)}
      </p>
      <p className="mt-auto flex flex-wrap items-center gap-x-2 pt-2 text-[11px] text-slate-600 dark:text-slate-400">
        <span>{t('owner: {owner}', { owner: view.owner })}</span>
        {view.team && <span>{t('· team: {team}', { team: view.team })}</span>}
        <span className="inline-flex items-center gap-1">
          {view.share_scope === 'groups' ? (
            <Users className="h-3 w-3" aria-hidden="true" />
          ) : (
            <Share2 className="h-3 w-3" aria-hidden="true" />
          )}
          {shareBadgeText(view)}
        </span>
      </p>
    </div>
  );
};
