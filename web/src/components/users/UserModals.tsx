// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useRef, useState } from 'react';
import { AlertTriangle, Shield, ShieldCheck, Users } from 'lucide-react';
import type { UserRole } from '../../api/types';
import { assertNever } from '../../utils/assertNever';
import { matchFilterValue } from '../../utils/filterValue';
import { describeEffectiveScope } from '../../utils/userScopeSummary';
import {
  isUserRole,
  type UsersModalModel,
  type UsersModalMsg,
} from '../../pages/usersModalMachine';
import { FilterCombobox } from '../FilterCombobox';
import { ModalDialog } from '../ModalDialog';
import { Trans } from '../../i18n/Trans';
import { msg, show, t } from '../../i18n/i18n';

interface UserFormFieldsProps {
  mode: 'create' | 'edit';
  username?: string;
  displayName: string;
  role: UserRole;
  contactName: string;
  contactOptions: readonly string[];
  contactWrapRef: React.RefObject<HTMLDivElement | null>;
  canManageConfig: boolean;
  password: string;
  busy: boolean;
  dispatch: React.Dispatch<UsersModalMsg>;
}

const UserFormFields: React.FC<UserFormFieldsProps> = ({
  mode,
  username,
  displayName,
  role,
  contactName,
  contactOptions,
  contactWrapRef,
  canManageConfig,
  password,
  busy,
  dispatch,
}) => {
  const prefix = mode === 'create' ? 'new' : 'edit';
  const [liveContactDraft, setLiveContactDraft] = useState<string | null>(null);

  useEffect(() => {
    setLiveContactDraft(null);
  }, [contactName, mode]);

  const displayedContact = liveContactDraft !== null ? liveContactDraft : contactName;
  const trimmedContact = displayedContact.trim();
  const unknownContact =
    trimmedContact !== '' &&
    contactOptions.length > 0 &&
    matchFilterValue(trimmedContact, contactOptions) === undefined;

  const scope = describeEffectiveScope(role, trimmedContact, canManageConfig);

  return (
    <>
      {mode === 'create' && (
        <div>
          <label
            htmlFor="new-username"
            className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
          >
            {t('Username')}
          </label>
          <input
            id="new-username"
            value={username ?? ''}
            disabled={busy}
            onChange={(e) => dispatch({ type: 'set_username', value: e.target.value })}
            required
            placeholder="jdoe"
            className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-2 font-mono text-sm focus:border-sky-500 focus:outline-none"
          />
        </div>
      )}

      <div>
        <label
          htmlFor={`${prefix}-display-name`}
          className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
        >
          {t('Display Name')}
        </label>
        <input
          id={`${prefix}-display-name`}
          value={displayName}
          disabled={busy}
          onChange={(e) => dispatch({ type: 'set_display_name', value: e.target.value })}
          required
          placeholder={mode === 'create' ? 'Jane Doe' : undefined}
          className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-2 text-sm focus:border-sky-500 focus:outline-none"
        />
      </div>

      <div>
        <label
          htmlFor={`${prefix}-role`}
          className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
        >
          {t('Role')}
        </label>
        <select
          id={`${prefix}-role`}
          value={role}
          disabled={busy}
          onChange={(e) => {
            if (isUserRole(e.target.value)) {
              dispatch({ type: 'set_role', value: e.target.value });
            }
          }}
          className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-2 text-sm focus:border-sky-500 focus:outline-none"
        >
          <option value="viewer">viewer</option>
          <option value="operator">operator</option>
          <option value="admin">admin</option>
        </select>
      </div>

      <div>
        <span className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
          {t('Contact scope (optional)')}
        </span>
        <fieldset disabled={busy} className="min-w-0">
          <div
            ref={contactWrapRef}
            onInput={(e) => {
              if (e.target instanceof HTMLInputElement) {
                setLiveContactDraft(e.target.value);
              }
            }}
          >
            <FilterCombobox
              label={t('Contact scope (optional)')}
              placeholder={
                mode === 'create' ? 'oncall-sre' : t('oncall-sre (leave blank for unrestricted)')
              }
              value={contactName}
              options={contactOptions}
              onChange={(next) => {
                setLiveContactDraft(null);
                dispatch({ type: 'set_contact_name', value: next });
              }}
              className="w-full py-2"
            />
          </div>
        </fieldset>
        <p className="mt-1 text-[11px] text-slate-600 dark:text-slate-400">
          {t('Restrict visibility to hosts/services assigned to this contact.')}
        </p>
        {unknownContact && (
          <div
            role="note"
            className="mt-1.5 flex items-start gap-1.5 rounded-lg border border-amber-500/40 bg-amber-500/10 px-2.5 py-1.5 text-[11px] text-amber-800 dark:text-amber-300"
          >
            <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden="true" />
            <span>
              {t('Contact "{name}" is not listed in compiled config contacts. Verify spelling before saving.', {
                name: trimmedContact,
              })}
            </span>
          </div>
        )}
      </div>

      <label
        className={`flex items-start gap-2 rounded-lg border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/60 p-3 text-xs ${
          scope.delegationDisabled ? 'opacity-65' : ''
        }`}
      >
        <input
          type="checkbox"
          checked={!scope.delegationDisabled && canManageConfig}
          disabled={busy || scope.delegationDisabled}
          onChange={(e) => dispatch({ type: 'set_can_manage_config', value: e.target.checked })}
          className="mt-0.5"
        />
        <span>
          <span className="font-semibold">{t('Delegated config editing')}</span>
          <span className="block text-[11px] text-slate-600 dark:text-slate-400">
            {scope.delegationReason
              ? show(scope.delegationReason)
              : t('Allows this contact-scoped user to edit host and service .cfg files within their own contact scope.')}
          </span>
        </span>
      </label>

      <div
        data-testid="effective-scope-preview"
        className="rounded-xl border border-sky-500/30 bg-sky-500/5 p-3 text-xs space-y-1"
      >
        <div className="flex items-center gap-1.5 font-semibold text-sky-800 dark:text-sky-300">
          <ShieldCheck className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
          <span>{t('Effective Scope')}</span>
        </div>
        <p className="text-[11px] text-slate-700 dark:text-slate-300">{show(scope.scopeSummary)}</p>
        <p className="text-[11px] text-slate-600 dark:text-slate-400">{show(scope.configSummary)}</p>
      </div>

      <div>
        <label
          htmlFor={`${prefix}-password`}
          className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
        >
          {mode === 'create' ? t('Password') : t('Reset Password (optional)')}
        </label>
        <input
          id={`${prefix}-password`}
          type="password"
          value={password}
          disabled={busy}
          onChange={(e) => dispatch({ type: 'set_password', value: e.target.value })}
          required={mode === 'create'}
          minLength={8}
          maxLength={72}
          placeholder={
            mode === 'create'
              ? t('Minimum 8 characters')
              : t('Leave blank to keep current password (8–72 chars)')
          }
          className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-2 text-sm focus:border-sky-500 focus:outline-none"
        />
      </div>
    </>
  );
};

interface UserModalsProps {
  modal: UsersModalModel;
  contactOptions: readonly string[];
  dispatch: React.Dispatch<UsersModalMsg>;
  onClose: () => void;
  onCreate: (e: React.SubmitEvent<HTMLFormElement>, resolvedContactName?: string) => void;
  onUpdate: (e: React.SubmitEvent<HTMLFormElement>, resolvedContactName?: string) => void;
  onDelete: () => void;
}

export const UserModals: React.FC<UserModalsProps> = ({
  modal,
  contactOptions,
  dispatch,
  onClose,
  onCreate,
  onUpdate,
  onDelete,
}) => {
  const contactWrapRef = useRef<HTMLDivElement | null>(null);

  const readLiveContact = () =>
    contactWrapRef.current?.querySelector('input')?.value;

  switch (modal.tag) {
    case 'closed':
      return null;
    case 'create':
      return (
        <ModalDialog
          open
          busy={modal.busy}
          onClose={onClose}
          title={t('New User')}
          icon={<Users className="h-4 w-4 text-sky-500" aria-hidden="true" />}
        >
          <form
            onSubmit={(e) => onCreate(e, readLiveContact())}
            className="space-y-4"
          >
            <UserFormFields
              mode="create"
              username={modal.username}
              displayName={modal.displayName}
              role={modal.role}
              contactName={modal.contactName}
              contactOptions={contactOptions}
              contactWrapRef={contactWrapRef}
              canManageConfig={modal.canManageConfig}
              password={modal.password}
              busy={modal.busy}
              dispatch={dispatch}
            />

            {modal.error && (
              <div
                role="alert"
                className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-800 dark:text-rose-300"
              >
                {modal.error}
              </div>
            )}

            <div className="flex justify-end gap-2 pt-2">
              <button
                type="button"
                disabled={modal.busy}
                onClick={onClose}
                className="rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
              >
                {t('Cancel')}
              </button>
              <button
                type="submit"
                disabled={modal.busy}
                className="rounded-lg bg-sky-700 px-4 py-1.5 text-xs font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
              >
                {modal.busy ? t('Creating…') : t('Create User')}
              </button>
            </div>
          </form>
        </ModalDialog>
      );
    case 'edit':
      return (
        <ModalDialog
          open
          busy={modal.busy}
          onClose={onClose}
          title={t('Edit User')}
          subtitle={modal.target.username}
          icon={<Shield className="h-4 w-4 text-sky-500" aria-hidden="true" />}
        >
          <form
            onSubmit={(e) => onUpdate(e, readLiveContact())}
            className="space-y-4"
          >
            <UserFormFields
              mode="edit"
              displayName={modal.displayName}
              role={modal.role}
              contactName={modal.contactName}
              contactOptions={contactOptions}
              contactWrapRef={contactWrapRef}
              canManageConfig={modal.canManageConfig}
              password={modal.password}
              busy={modal.busy}
              dispatch={dispatch}
            />

            {modal.error && (
              <div
                role="alert"
                className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-800 dark:text-rose-300"
              >
                {modal.error}
              </div>
            )}

            <div className="flex justify-end gap-2 pt-2">
              <button
                type="button"
                disabled={modal.busy}
                onClick={onClose}
                className="rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
              >
                {t('Cancel')}
              </button>
              <button
                type="submit"
                disabled={modal.busy}
                className="rounded-lg bg-sky-700 px-4 py-1.5 text-xs font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
              >
                {modal.busy ? t('Saving…') : t('Save Changes')}
              </button>
            </div>
          </form>
        </ModalDialog>
      );
    case 'delete':
      return (
        <ModalDialog
          open
          busy={modal.busy}
          onClose={onClose}
          title={t('Delete User')}
          titleClassName="text-rose-800 dark:text-rose-400"
          maxWidthClass="max-w-sm"
          panelClassName="p-5 space-y-4"
        >
          <p className="text-sm text-slate-600 dark:text-slate-300">
            <Trans
              message={msg('Permanently remove user {name}? Their active sessions will no longer be valid.')}
              values={{
                name: <span className="font-mono font-semibold">{modal.target.username}</span>,
              }}
            />
          </p>
          {modal.error && (
            <div
              role="alert"
              className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-800 dark:text-rose-300"
            >
              {modal.error}
            </div>
          )}
          <div className="flex justify-end gap-2">
            <button
              type="button"
              disabled={modal.busy}
              onClick={onClose}
              className="rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
            >
              {t('Cancel')}
            </button>
            <button
              type="button"
              disabled={modal.busy}
              onClick={onDelete}
              className="rounded-lg bg-rose-600 px-4 py-1.5 text-xs font-semibold text-white hover:bg-rose-500 disabled:opacity-50"
            >
              {modal.busy ? t('Deleting…') : t('Confirm Delete')}
            </button>
          </div>
        </ModalDialog>
      );
    default:
      return assertNever(modal, 'UsersModalModel');
  }
};
