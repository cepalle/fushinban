// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { Plus, Star } from 'lucide-react';
import type { SavedViewKind, ShareAccess, ShareScope } from '../../api/enterprise';
import { useFilterValues } from '../../hooks/useFilterValues';
import { FilterCombobox } from '../FilterCombobox';
import { isSavedViewKind, isShareAccess, isShareScope } from './savedViewHelpers';
import { t } from '../../i18n/i18n';

export interface CreateSavedViewInput {
  readonly name: string;
  readonly description?: string;
  readonly kind: SavedViewKind;
  readonly team?: string;
  readonly shared: boolean;
  readonly share_scope: ShareScope;
  readonly share_groups: string[];
  readonly share_access: ShareAccess;
  readonly default_for_team: boolean;
  readonly filters: Record<string, string>;
}

interface Props {
  isPending: boolean;
  onCreate: (payload: CreateSavedViewInput, resetForm: () => void) => void;
}

export const CreateSavedViewForm: React.FC<Props> = ({ isPending, onCreate }) => {
  const [name, setName] = useState('');
  const [description, setDescription] = useState('');
  const [kind, setKind] = useState<SavedViewKind>('portal');
  const [team, setTeam] = useState('');
  const [realmFilter, setRealmFilter] = useState('');
  const filterValues = useFilterValues();
  const [shareScope, setShareScope] = useState<ShareScope>('all');
  const [shareGroupsInput, setShareGroupsInput] = useState('');
  const [shareAccess, setShareAccess] = useState<ShareAccess>('view');
  const [defaultForTeam, setDefaultForTeam] = useState(false);

  const resetForm = () => {
    setName('');
    setDescription('');
    setTeam('');
    setRealmFilter('');
    setShareGroupsInput('');
    setDefaultForTeam(false);
  };

  const handleSubmit = (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    if (!name.trim()) return;
    const shareGroups =
      shareScope === 'groups'
        ? shareGroupsInput
            .split(',')
            .map((s) => s.trim())
            .filter(Boolean)
        : [];
    onCreate(
      {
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
      },
      resetForm,
    );
  };

  return (
    <form
      onSubmit={handleSubmit}
      className="grid grid-cols-1 gap-3 rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4 md:grid-cols-6"
    >
      <input
        type="text"
        required
        value={name}
        onChange={(e) => setName(e.target.value)}
        placeholder={t('View name (e.g. Payments Team Wall)')}
        className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5 text-xs md:col-span-2"
      />
      <select
        aria-label={t('View kind')}
        value={kind}
        onChange={(e) => {
          if (isSavedViewKind(e.target.value)) setKind(e.target.value);
        }}
        className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-1.5 text-xs"
      >
        <option value="portal">{t('Multi-Widget Portal')}</option>
        <option value="weather">{t('Service Weather')}</option>
        <option value="events">{t('Event Console')}</option>
        <option value="list">{t('Service List')}</option>
      </select>
      <input
        type="text"
        value={team}
        onChange={(e) => setTeam(e.target.value)}
        placeholder={t('Team / subject')}
        className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5 text-xs"
      />
      <FilterCombobox
        label={t('Realm filter (optional)')}
        placeholder={t('Realm filter (optional)')}
        value={realmFilter}
        options={filterValues.realms}
        onChange={setRealmFilter}
        className="w-full"
      />
      <button
        type="submit"
        disabled={
          isPending || !name.trim() || (shareScope === 'groups' && !shareGroupsInput.trim())
        }
        className="inline-flex items-center justify-center gap-1.5 rounded-lg bg-sky-700 px-3 py-1.5 text-xs font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
      >
        <Plus className="h-3.5 w-3.5" aria-hidden="true" />
        {t('Save View')}
      </button>

      <input
        type="text"
        value={description}
        onChange={(e) => setDescription(e.target.value)}
        placeholder={t('Description (optional)')}
        className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5 text-xs md:col-span-2"
      />
      <select
        aria-label={t('Share scope')}
        value={shareScope}
        onChange={(e) => {
          if (isShareScope(e.target.value)) setShareScope(e.target.value);
        }}
        className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-1.5 text-xs"
      >
        <option value="private">{t('Private (only me)')}</option>
        <option value="groups">{t('Specific Contact Groups')}</option>
        <option value="all">{t('All Teams')}</option>
      </select>
      {shareScope === 'groups' ? (
        <input
          type="text"
          required
          value={shareGroupsInput}
          onChange={(e) => setShareGroupsInput(e.target.value)}
          placeholder={t('Contact groups (csv, e.g. team-web,sre)')}
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5 text-xs"
        />
      ) : (
        <div className="hidden md:block" />
      )}
      <select
        aria-label={t('Share access')}
        value={shareAccess}
        onChange={(e) => {
          if (isShareAccess(e.target.value)) setShareAccess(e.target.value);
        }}
        disabled={shareScope === 'private'}
        className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-1.5 text-xs disabled:opacity-50"
      >
        <option value="view">{t('Read-only (view)')}</option>
        <option value="edit">{t('Collaborative (edit)')}</option>
      </select>
      <label className="inline-flex items-center gap-2 text-xs text-slate-600 dark:text-slate-300">
        <input
          type="checkbox"
          checked={defaultForTeam}
          onChange={(e) => setDefaultForTeam(e.target.checked)}
        />
        <Star className="h-3.5 w-3.5 text-amber-500" aria-hidden="true" />
        {t('Default for team')}
      </label>
    </form>
  );
};
