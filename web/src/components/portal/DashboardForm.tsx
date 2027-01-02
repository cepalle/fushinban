// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useId, useMemo, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { X } from 'lucide-react';
import { enterpriseApi, type SavedView, type ShareAccess, type ShareScope } from '../../api/enterprise';
import { queryKeys } from '../../api/queryKeys';
import type { AuthUser } from '../../api/types';
import { isEmptySelection, selectionLabel, type Selection } from '../../explore/selection';
import { type Message, msg, t } from '../../i18n/i18n';
import { DASHBOARD_TEMPLATES } from './dashboardTemplates';
import { Field } from './Field';
import { INPUT, PRIMARY_BUTTON } from './formStyles';
import { TemplateThumbnail } from './PortalThumbnails';
import { readLayout, writeLayout } from './portalWidgets';
import { isShareAccess, isShareScope, shareScopeOf } from './savedViewHelpers';
import { ScopePicker } from './ScopePicker';

export interface DashboardInput {
  readonly name: string;
  readonly description: string;
  readonly team: string;
  readonly share_scope?: ShareScope;
  readonly share_groups?: string[];
  readonly share_access?: ShareAccess;
  readonly default_for_team?: boolean;
  readonly layout?: Record<string, unknown>;
}

const SHARE_LABELS: Readonly<Record<ShareScope, Message>> = {
  private: msg('Only me'),
  groups: msg('Some contact groups'),
  all: msg('Everyone'),
};

const ContactGroupChipCombobox: React.FC<{
  selected: readonly string[];
  suggestions: readonly string[];
  query: string;
  onQueryChange: (value: string) => void;
  onChange: (next: readonly string[]) => void;
}> = ({ selected, suggestions, query, onQueryChange, onChange }) => {
  const listboxId = useId();
  const [open, setOpen] = useState(false);
  const [activeIndex, setActiveIndex] = useState(-1);

  const selectedSet = useMemo(() => new Set(selected), [selected]);
  const filteredSuggestions = useMemo(() => {
    const q = query.trim().toLowerCase();
    return suggestions.filter(
      (group) => !selectedSet.has(group) && (!q || group.toLowerCase().includes(q)),
    );
  }, [suggestions, selectedSet, query]);

  const safeActiveIdx =
    activeIndex >= 0 && activeIndex < filteredSuggestions.length ? activeIndex : -1;

  const addGroup = (raw: string) => {
    const cleaned = raw.trim();
    if (!cleaned || selectedSet.has(cleaned)) {
      onQueryChange('');
      setActiveIndex(-1);
      return;
    }
    onChange([...selected, cleaned]);
    onQueryChange('');
    setActiveIndex(-1);
  };

  const removeGroup = (group: string) => {
    onChange(selected.filter((g) => g !== group));
  };

  return (
    <div className="relative">
      <div
        className="flex min-h-9 flex-wrap items-center gap-1.5 rounded-lg border border-slate-300 bg-slate-50 px-2 py-1.5 focus-within:border-sky-500 dark:border-slate-700 dark:bg-slate-950"
      >
        {selected.map((group) => (
          <span
            key={group}
            className="inline-flex items-center gap-1 rounded-md bg-sky-500/15 px-2 py-0.5 font-mono text-[11px] font-medium text-sky-800 dark:text-sky-300"
          >
            <span>{group}</span>
            <button
              type="button"
              aria-label={t('Remove group {group}', { group })}
              onClick={() => removeGroup(group)}
              className="rounded p-0.5 hover:bg-sky-500/20"
            >
              <X className="h-3 w-3" aria-hidden="true" />
            </button>
          </span>
        ))}
        <input
          type="text"
          role="combobox"
          aria-label={t('Contact groups')}
          aria-expanded={open && filteredSuggestions.length > 0}
          aria-controls={listboxId}
          aria-autocomplete="list"
          value={query}
          onFocus={() => setOpen(true)}
          onBlur={() => {
            if (query.trim() !== '') {
              addGroup(query);
            }
            setOpen(false);
            setActiveIndex(-1);
          }}
          onChange={(e) => {
            const val = e.target.value;
            if (val.includes(',')) {
              const parts = val.split(',');
              const tail = parts.pop() ?? '';
              const next = [...selected];
              for (const part of parts) {
                const trimmed = part.trim();
                if (trimmed && !next.includes(trimmed)) next.push(trimmed);
              }
              onChange(next);
              onQueryChange(tail);
            } else {
              onQueryChange(val);
            }
            setOpen(true);
            setActiveIndex(-1);
          }}
          onKeyDown={(e) => {
            if (e.key === 'ArrowDown' && filteredSuggestions.length > 0) {
              e.preventDefault();
              setOpen(true);
              setActiveIndex((prev) =>
                prev < 0 ? 0 : (prev + 1) % filteredSuggestions.length,
              );
            } else if (e.key === 'ArrowUp' && filteredSuggestions.length > 0) {
              e.preventDefault();
              setOpen(true);
              setActiveIndex((prev) =>
                prev < 0
                  ? filteredSuggestions.length - 1
                  : (prev - 1 + filteredSuggestions.length) % filteredSuggestions.length,
              );
            } else if (e.key === 'Enter') {
              if (open && safeActiveIdx >= 0 && filteredSuggestions[safeActiveIdx]) {
                e.preventDefault();
                addGroup(filteredSuggestions[safeActiveIdx]);
              } else if (query.trim() !== '') {
                e.preventDefault();
                const exact = filteredSuggestions.find(
                  (s) => s.toLowerCase() === query.trim().toLowerCase(),
                );
                addGroup(exact ?? query);
              }
            } else if (e.key === 'Backspace' && query === '' && selected.length > 0) {
              const last = selected[selected.length - 1];
              if (last) removeGroup(last);
            } else if (e.key === 'Escape' && open) {
              e.preventDefault();
              e.stopPropagation();
              setOpen(false);
              setActiveIndex(-1);
            }
          }}
          placeholder={selected.length === 0 ? t('Type or pick contact groups…') : t('Add group…')}
          className="min-w-28 flex-1 bg-transparent font-mono text-xs focus:outline-none"
        />
      </div>

      {open && filteredSuggestions.length > 0 && (
        <ul
          id={listboxId}
          role="listbox"
          aria-label={t('Contact group suggestions')}
          className="absolute left-0 right-0 top-full z-30 mt-1 max-h-44 overflow-y-auto rounded-lg border border-slate-200 bg-white py-1 shadow-lg dark:border-slate-700 dark:bg-slate-900"
        >
          {filteredSuggestions.map((group, idx) => (
            <li key={group} role="option" aria-selected={idx === safeActiveIdx}>
              <button
                type="button"
                onMouseDown={(e) => e.preventDefault()}
                onClick={() => addGroup(group)}
                className={`block w-full px-3 py-1.5 text-left font-mono text-xs ${
                  idx === safeActiveIdx
                    ? 'bg-sky-500/15 text-sky-800 dark:text-sky-300'
                    : 'text-slate-700 hover:bg-slate-100 dark:text-slate-200 dark:hover:bg-slate-800'
                }`}
              >
                {group}
              </button>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
};

/**
 * Names a dashboard and says who sees it. A new one also starts from a template; for an existing
 * one, only its owner and the administrators choose who sees it.
 */
export const DashboardForm: React.FC<{
  user: AuthUser;
  view?: SavedView;
  suggestedGroups?: readonly string[];
  pending: boolean;
  onSubmit: (input: DashboardInput) => void;
}> = ({ user, view, suggestedGroups = [], pending, onSubmit }) => {
  const isNew = view === undefined;
  const isAdmin = user.role === 'admin';
  const canEditConfig = isAdmin || user.can_manage_config === true;
  const canShare = isNew || isAdmin || view.owner === user.username;
  const [name, setName] = useState(view?.name ?? '');
  const [description, setDescription] = useState(view?.description ?? '');
  const [team, setTeam] = useState(view?.team ?? '');
  const [shareScope, setShareScope] = useState<ShareScope>(view ? shareScopeOf(view) : 'private');
  const [shareGroups, setShareGroups] = useState<readonly string[]>(view?.share_groups ?? []);
  const [groupDraft, setGroupDraft] = useState('');
  const [access, setAccess] = useState<ShareAccess>(view?.share_access ?? 'view');
  const [isDefault, setIsDefault] = useState(view?.default_for_team ?? false);
  const [templateId, setTemplateId] = useState(DASHBOARD_TEMPLATES[0]?.id);
  const [scope, setScope] = useState<Selection>({});

  const schemaQuery = useQuery({
    queryKey: queryKeys.configObjectSchema,
    queryFn: () => enterpriseApi.configObjectSchema(),
    enabled: canShare && shareScope === 'groups' && canEditConfig,
    staleTime: 5 * 60_000,
    retry: false,
  });

  const groupSuggestions = useMemo(() => {
    const set = new Set<string>(suggestedGroups);
    for (const g of schemaQuery.data?.contact_groups ?? []) {
      if (g) set.add(g);
    }
    return Array.from(set).sort((a, b) => a.localeCompare(b));
  }, [suggestedGroups, schemaQuery.data?.contact_groups]);

  const template = DASHBOARD_TEMPLATES.find(({ id }) => id === templateId);
  // A dashboard about one place is named after it unless someone says otherwise.
  const suggested = template
    ? isEmptySelection(scope)
      ? t(template.name)
      : selectionLabel(scope)
    : '';
  const finalName = name.trim() || (isNew ? suggested : '');
  const isMissingScope = isNew && template?.needsScope === true && isEmptySelection(scope);
  const effectiveShareGroups = useMemo(() => {
    const trimmed = groupDraft.trim();
    if (!trimmed || shareGroups.includes(trimmed)) return shareGroups;
    return [...shareGroups, trimmed];
  }, [shareGroups, groupDraft]);
  const isMissingGroup = canShare && shareScope === 'groups' && effectiveShareGroups.length === 0;
  // What someone else chose before is kept as it is, even when it could not be chosen now.
  const shareChoices = (['private', 'groups', 'all'] as const).filter(
    (choice) => choice !== 'all' || isAdmin || shareScope === 'all',
  );

  return (
    <form
      className="space-y-4"
      onSubmit={(e) => {
        e.preventDefault();
        if (!finalName || isMissingScope || isMissingGroup) return;
        onSubmit({
          name: finalName,
          description: description.trim(),
          team: team.trim(),
          ...(canShare
            ? {
                share_scope: shareScope,
                share_groups: shareScope === 'groups' ? [...effectiveShareGroups] : [],
                share_access: access,
                default_for_team: isDefault,
              }
            : {}),
          ...(isNew && template
            ? {
                layout: writeLayout({
                  ...readLayout({ layout: {}, filters: {} }),
                  scope,
                  widgets: template.widgets,
                }),
              }
            : {}),
        });
      }}
    >
      {isNew && (
        <>
          <fieldset>
            <legend className="mb-1.5 text-[11px] font-semibold text-slate-700 dark:text-slate-300">
              {t('Start from')}
            </legend>
            <div className="grid gap-2 sm:grid-cols-2">
              {DASHBOARD_TEMPLATES.map(({ id, name: label, description: text, widgets }) => (
                <label
                  key={id}
                  className="flex cursor-pointer items-start gap-2.5 rounded-xl border border-slate-200 p-2.5 hover:bg-slate-50 has-[:checked]:border-sky-500 has-[:checked]:bg-sky-500/10 dark:border-slate-800 dark:hover:bg-slate-800/60"
                >
                  <input
                    type="radio"
                    name="template"
                    checked={id === templateId}
                    onChange={() => setTemplateId(id)}
                    className="mt-1 shrink-0"
                  />
                  <TemplateThumbnail widgets={widgets} />
                  <span className="min-w-0 flex-1">
                    <span className="block text-xs font-semibold">{t(label)}</span>
                    <span className="block text-[11px] text-slate-600 dark:text-slate-400">
                      {t(text)}
                    </span>
                  </span>
                </label>
              ))}
            </div>
          </fieldset>
          <Field
            label={t('About')}
            hint={
              template?.needsScope
                ? t('Choose at least one of them.')
                : t('Leave it empty for the whole installation.')
            }
            group
          >
            <ScopePicker
              scope={scope}
              onChange={setScope}
              className="grid gap-2 sm:grid-cols-3"
              fieldClassName="w-full min-w-0"
            />
          </Field>
        </>
      )}
      <Field label={t('Name')}>
        <input
          type="text"
          maxLength={120}
          required={!isNew}
          value={name}
          placeholder={suggested}
          onChange={(e) => setName(e.target.value)}
          className={INPUT}
        />
      </Field>
      <div className="grid gap-3 sm:grid-cols-[2fr_1fr]">
        <Field label={t('Description (optional)')}>
          <input
            type="text"
            value={description}
            onChange={(e) => setDescription(e.target.value)}
            className={INPUT}
          />
        </Field>
        <Field label={t('Team (optional)')}>
          <input
            type="text"
            value={team}
            onChange={(e) => setTeam(e.target.value)}
            className={INPUT}
          />
        </Field>
      </div>
      {canShare && (
        <div className="grid gap-3 sm:grid-cols-2">
          <Field
            label={t('Who sees it')}
            hint={
              !isAdmin && shareScope !== 'all'
                ? t('Only an administrator shares with everyone.')
                : undefined
            }
          >
            <select
              value={shareScope}
              onChange={(e) => {
                if (isShareScope(e.target.value)) setShareScope(e.target.value);
              }}
              className={INPUT}
            >
              {shareChoices.map((choice) => (
                <option key={choice} value={choice}>
                  {t(SHARE_LABELS[choice])}
                </option>
              ))}
            </select>
          </Field>
          {shareScope !== 'private' && (
            <Field label={t('What they can do')}>
              <select
                value={access}
                onChange={(e) => {
                  if (isShareAccess(e.target.value)) setAccess(e.target.value);
                }}
                className={INPUT}
              >
                <option value="view">{t('Look at it')}</option>
                <option value="edit">{t('Look at it and edit it')}</option>
              </select>
            </Field>
          )}
          {shareScope === 'groups' && (
            <div className="sm:col-span-2">
              <Field
                label={t('Contact groups')}
                hint={t('Pick from configured groups or press Enter to add a group.')}
                group
              >
                <ContactGroupChipCombobox
                  selected={shareGroups}
                  suggestions={groupSuggestions}
                  query={groupDraft}
                  onQueryChange={setGroupDraft}
                  onChange={setShareGroups}
                />
              </Field>
            </div>
          )}
          {user.role !== 'viewer' && (
            <label className="flex items-center gap-2 self-end pb-1.5 text-xs">
              <input
                type="checkbox"
                checked={isDefault}
                onChange={(e) => setIsDefault(e.target.checked)}
              />
              {t('Open this one first')}
            </label>
          )}
        </div>
      )}
      <div className="flex justify-end">
        <button
          type="submit"
          disabled={pending || !finalName || isMissingScope || isMissingGroup}
          className={PRIMARY_BUTTON}
        >
          {isNew ? t('Create the dashboard') : t('Save')}
        </button>
      </div>
    </form>
  );
};
