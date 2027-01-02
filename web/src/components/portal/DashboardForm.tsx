// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import type { SavedView, ShareAccess, ShareScope } from '../../api/enterprise';
import type { AuthUser } from '../../api/types';
import { isEmptySelection, selectionLabel, type Selection } from '../../explore/selection';
import { type Message, msg, t } from '../../i18n/i18n';
import { DASHBOARD_TEMPLATES } from './dashboardTemplates';
import { Field } from './Field';
import { INPUT, PRIMARY_BUTTON } from './formStyles';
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

/**
 * Names a dashboard and says who sees it. A new one also starts from a template; for an existing
 * one, only its owner and the administrators choose who sees it.
 */
export const DashboardForm: React.FC<{
  user: AuthUser;
  view?: SavedView;
  pending: boolean;
  onSubmit: (input: DashboardInput) => void;
}> = ({ user, view, pending, onSubmit }) => {
  const isNew = view === undefined;
  const isAdmin = user.role === 'admin';
  const canShare = isNew || isAdmin || view.owner === user.username;
  const [name, setName] = useState(view?.name ?? '');
  const [description, setDescription] = useState(view?.description ?? '');
  const [team, setTeam] = useState(view?.team ?? '');
  const [shareScope, setShareScope] = useState<ShareScope>(view ? shareScopeOf(view) : 'private');
  const [groups, setGroups] = useState((view?.share_groups ?? []).join(', '));
  const [access, setAccess] = useState<ShareAccess>(view?.share_access ?? 'view');
  const [isDefault, setIsDefault] = useState(view?.default_for_team ?? false);
  const [templateId, setTemplateId] = useState(DASHBOARD_TEMPLATES[0]?.id);
  const [scope, setScope] = useState<Selection>({});

  const template = DASHBOARD_TEMPLATES.find(({ id }) => id === templateId);
  const shareGroups = groups.split(',').map((group) => group.trim()).filter(Boolean);
  // A dashboard about one place is named after it unless someone says otherwise.
  const suggested = template ? (isEmptySelection(scope) ? t(template.name) : selectionLabel(scope)) : '';
  const finalName = name.trim() || (isNew ? suggested : '');
  const isMissingScope = isNew && template?.needsScope === true && isEmptySelection(scope);
  const isMissingGroup = canShare && shareScope === 'groups' && shareGroups.length === 0;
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
                share_groups: shareScope === 'groups' ? shareGroups : [],
                share_access: access,
                default_for_team: isDefault,
              }
            : {}),
          ...(isNew && template
            ? { layout: writeLayout({ ...readLayout({ layout: {}, filters: {} }), scope, widgets: template.widgets }) }
            : {}),
        });
      }}
    >
      {isNew && (
        <>
          <fieldset>
            <legend className="mb-1.5 text-[11px] font-semibold text-slate-700 dark:text-slate-300">{t('Start from')}</legend>
            <div className="grid gap-2 sm:grid-cols-2">
              {DASHBOARD_TEMPLATES.map(({ id, name: label, description: text }) => (
                <label
                  key={id}
                  className="flex cursor-pointer items-start gap-2.5 rounded-xl border border-slate-200 p-3 hover:bg-slate-50 has-[:checked]:border-sky-500 has-[:checked]:bg-sky-500/10 dark:border-slate-800 dark:hover:bg-slate-800/60"
                >
                  <input type="radio" name="template" checked={id === templateId} onChange={() => setTemplateId(id)} className="mt-0.5" />
                  <span>
                    <span className="block text-xs font-semibold">{t(label)}</span>
                    <span className="block text-[11px] text-slate-600 dark:text-slate-400">{t(text)}</span>
                  </span>
                </label>
              ))}
            </div>
          </fieldset>
          <Field
            label={t('About')}
            hint={template?.needsScope ? t('Choose at least one of them.') : t('Leave it empty for the whole installation.')}
            group
          >
            <ScopePicker scope={scope} onChange={setScope} className="grid gap-2 sm:grid-cols-3" fieldClassName="w-full min-w-0" />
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
          <input type="text" value={description} onChange={(e) => setDescription(e.target.value)} className={INPUT} />
        </Field>
        <Field label={t('Team (optional)')}>
          <input type="text" value={team} onChange={(e) => setTeam(e.target.value)} className={INPUT} />
        </Field>
      </div>
      {canShare && (
        <div className="grid gap-3 sm:grid-cols-2">
          <Field
            label={t('Who sees it')}
            hint={!isAdmin && shareScope !== 'all' ? t('Only an administrator shares with everyone.') : undefined}
          >
            <select
              value={shareScope}
              onChange={(e) => {
                if (isShareScope(e.target.value)) setShareScope(e.target.value);
              }}
              className={INPUT}
            >
              {shareChoices.map((choice) => (
                <option key={choice} value={choice}>{t(SHARE_LABELS[choice])}</option>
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
            <Field label={t('Contact groups, separated by commas')}>
              <input type="text" value={groups} onChange={(e) => setGroups(e.target.value)} className={`${INPUT} font-mono`} />
            </Field>
          )}
          {user.role !== 'viewer' && (
            <label className="flex items-center gap-2 self-end pb-1.5 text-xs">
              <input type="checkbox" checked={isDefault} onChange={(e) => setIsDefault(e.target.checked)} />
              {t('Open this one first')}
            </label>
          )}
        </div>
      )}
      <div className="flex justify-end">
        <button type="submit" disabled={pending || !finalName || isMissingScope || isMissingGroup} className={PRIMARY_BUTTON}>
          {isNew ? t('Create the dashboard') : t('Save')}
        </button>
      </div>
    </form>
  );
};
