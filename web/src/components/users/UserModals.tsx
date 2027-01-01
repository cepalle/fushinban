// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Shield, Users } from 'lucide-react';
import type { UserRole } from '../../api/types';
import { assertNever } from '../../utils/assertNever';
import {
  isUserRole,
  type UsersModalModel,
  type UsersModalMsg,
} from '../../pages/usersModalMachine';
import { ModalDialog } from '../ModalDialog';
import { Trans } from '../../i18n/Trans';
import { msg, t } from '../../i18n/i18n';

interface UserFormFieldsProps {
  mode: 'create' | 'edit';
  username?: string;
  displayName: string;
  role: UserRole;
  contactName: string;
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
  canManageConfig,
  password,
  busy,
  dispatch,
}) => {
  const prefix = mode === 'create' ? 'new' : 'edit';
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
        <label
          htmlFor={`${prefix}-contact-name`}
          className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
        >
          {t('Contact scope (optional)')}
        </label>
        <input
          id={`${prefix}-contact-name`}
          value={contactName}
          disabled={busy}
          onChange={(e) => dispatch({ type: 'set_contact_name', value: e.target.value })}
          maxLength={128}
          placeholder={
            mode === 'create' ? 'oncall-sre' : t('oncall-sre (leave blank for unrestricted)')
          }
          className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-2 font-mono text-sm focus:border-sky-500 focus:outline-none"
        />
        <p className="mt-1 text-[11px] text-slate-600 dark:text-slate-400">
          {t('Restrict visibility to hosts/services assigned to this contact.')}
        </p>
      </div>

      <label className="flex items-start gap-2 rounded-lg border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/60 p-3 text-xs">
        <input
          type="checkbox"
          checked={canManageConfig}
          disabled={busy}
          onChange={(e) => dispatch({ type: 'set_can_manage_config', value: e.target.checked })}
          className="mt-0.5"
        />
        <span>
          <span className="font-semibold">{t('Delegated config editing')}</span>
          <span className="block text-[11px] text-slate-600 dark:text-slate-400">
            {t('Allows this contact-scoped user to edit host and service .cfg files within their own contact scope.')}
          </span>
        </span>
      </label>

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
  dispatch: React.Dispatch<UsersModalMsg>;
  onClose: () => void;
  onCreate: (e: React.SubmitEvent<HTMLFormElement>) => void;
  onUpdate: (e: React.SubmitEvent<HTMLFormElement>) => void;
  onDelete: () => void;
}

export const UserModals: React.FC<UserModalsProps> = ({
  modal,
  dispatch,
  onClose,
  onCreate,
  onUpdate,
  onDelete,
}) => {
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
          <form onSubmit={onCreate} className="space-y-4">
            <UserFormFields
              mode="create"
              username={modal.username}
              displayName={modal.displayName}
              role={modal.role}
              contactName={modal.contactName}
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
          <form onSubmit={onUpdate} className="space-y-4">
            <UserFormFields
              mode="edit"
              displayName={modal.displayName}
              role={modal.role}
              contactName={modal.contactName}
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
