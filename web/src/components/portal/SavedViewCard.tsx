// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Link } from 'react-router-dom';
import { ExternalLink, Share2, Star, Trash2, Users } from 'lucide-react';
import type { SavedView } from '../../api/enterprise';
import { launchPathFor, shareBadgeText, viewKindLabel } from './savedViewHelpers';
import { t } from '../../i18n/i18n';

interface Props {
  view: SavedView;
  isSelected: boolean;
  canDelete: boolean;
  onOpenPortal: (id: string) => void;
  onDelete: (id: string) => void;
}

export const SavedViewCard: React.FC<Props> = ({
  view,
  isSelected,
  canDelete,
  onOpenPortal,
  onDelete,
}) => (
  <div
    className={`flex flex-col justify-between rounded-2xl border bg-white dark:bg-slate-900/70 p-5 ${
      isSelected
        ? 'border-sky-500 ring-1 ring-sky-500/30'
        : 'border-slate-200 dark:border-slate-800'
    }`}
  >
    <div>
      <div className="flex items-center justify-between gap-2 text-[11px] font-mono uppercase text-slate-600 dark:text-slate-400">
        <span className="inline-flex items-center gap-1">
          {viewKindLabel(view)}
          {view.default_for_team && (
            <Star className="h-3 w-3 text-amber-500" aria-label={t('Default team portal')} />
          )}
        </span>
        <span className="inline-flex items-center gap-1 truncate">
          {view.share_scope === 'groups' ? (
            <Users className="h-3 w-3" aria-hidden="true" />
          ) : (
            <Share2 className="h-3 w-3" aria-hidden="true" />
          )}
          {shareBadgeText(view)}
        </span>
      </div>
      <h2 className="mt-1 text-base font-semibold">{view.name}</h2>
      {view.description && (
        <p className="mt-1 text-xs text-slate-600 dark:text-slate-400">{view.description}</p>
      )}
      <div className="mt-2 flex flex-wrap gap-1.5 text-[11px] font-mono text-slate-600 dark:text-slate-400">
        <span>{t('owner: {owner}', { owner: view.owner })}</span>
        {view.team && <span>{t('· team: {team}', { team: view.team })}</span>}
      </div>
    </div>
    <div className="mt-4 flex items-center justify-between gap-2 pt-3 border-t border-slate-100 dark:border-slate-800">
      {view.kind === 'portal' ? (
        <button
          type="button"
          onClick={() => onOpenPortal(view.id)}
          className="inline-flex items-center gap-1.5 text-xs font-semibold text-sky-700 dark:text-sky-400 hover:underline"
        >
          {t('Open live portal')}
          <ExternalLink className="h-3.5 w-3.5" aria-hidden="true" />
        </button>
      ) : (
        <Link
          to={launchPathFor(view)}
          className="inline-flex items-center gap-1.5 text-xs font-semibold text-sky-700 dark:text-sky-400 hover:underline"
        >
          {t('Open view')}
          <ExternalLink className="h-3.5 w-3.5" aria-hidden="true" />
        </Link>
      )}
      {canDelete && (
        <button
          type="button"
          onClick={() => onDelete(view.id)}
          aria-label={t('Delete {name}', { name: view.name })}
          className="rounded-lg p-1.5 text-slate-600 dark:text-slate-400 hover:bg-rose-500/10 hover:text-rose-500"
        >
          <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
        </button>
      )}
    </div>
  </div>
);
