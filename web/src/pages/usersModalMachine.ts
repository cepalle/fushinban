// SPDX-License-Identifier: AGPL-3.0-or-later

import type { AuthUser, UserRole } from '../api/types';
import { assertNever } from '../utils/assertNever';

export function isUserRole(value: string): value is UserRole {
  return value === 'admin' || value === 'operator' || value === 'viewer';
}

export type UsersModalModel =
  | { readonly tag: 'closed' }
  | {
      readonly tag: 'create';
      readonly username: string;
      readonly displayName: string;
      readonly role: UserRole;
      readonly contactName: string;
      readonly canManageConfig: boolean;
      readonly password: string;
      readonly busy: boolean;
      readonly error: string;
    }
  | {
      readonly tag: 'edit';
      readonly target: AuthUser;
      readonly displayName: string;
      readonly role: UserRole;
      readonly contactName: string;
      readonly canManageConfig: boolean;
      readonly password: string;
      readonly busy: boolean;
      readonly error: string;
    }
  | {
      readonly tag: 'delete';
      readonly target: AuthUser;
      readonly busy: boolean;
      readonly error: string;
    };

export type UsersModalMsg =
  | { readonly type: 'open_create' }
  | { readonly type: 'open_edit'; readonly target: AuthUser }
  | { readonly type: 'open_delete'; readonly target: AuthUser }
  | { readonly type: 'request_close' }
  | { readonly type: 'submit_start' }
  | { readonly type: 'submit_succeeded' }
  | { readonly type: 'submit_failed'; readonly error: string }
  | { readonly type: 'set_username'; readonly value: string }
  | { readonly type: 'set_display_name'; readonly value: string }
  | { readonly type: 'set_role'; readonly value: UserRole }
  | { readonly type: 'set_contact_name'; readonly value: string }
  | { readonly type: 'set_can_manage_config'; readonly value: boolean }
  | { readonly type: 'set_password'; readonly value: string };

export const INITIAL_USERS_MODAL_MODEL: UsersModalModel = { tag: 'closed' };

export function isUsersModalBusy(model: UsersModalModel): boolean {
  return model.tag !== 'closed' && model.busy;
}

export function usersModalReducer(
  model: UsersModalModel,
  msg: UsersModalMsg,
): UsersModalModel {
  switch (msg.type) {
    case 'open_create':
      if (isUsersModalBusy(model)) return model;
      return {
        tag: 'create',
        username: '',
        displayName: '',
        role: 'viewer',
        contactName: '',
        canManageConfig: false,
        password: '',
        busy: false,
        error: '',
      };
    case 'open_edit':
      if (isUsersModalBusy(model)) return model;
      return {
        tag: 'edit',
        target: msg.target,
        displayName: msg.target.display_name,
        role: msg.target.role,
        contactName: msg.target.contact_name ?? '',
        canManageConfig: Boolean(msg.target.can_manage_config),
        password: '',
        busy: false,
        error: '',
      };
    case 'open_delete':
      if (isUsersModalBusy(model)) return model;
      return {
        tag: 'delete',
        target: msg.target,
        busy: false,
        error: '',
      };
    case 'request_close':
      if (model.tag === 'closed' || model.busy) return model;
      return INITIAL_USERS_MODAL_MODEL;
    case 'submit_start':
      if (model.tag === 'closed') return model;
      return { ...model, busy: true, error: '' };
    case 'submit_succeeded':
      return INITIAL_USERS_MODAL_MODEL;
    case 'submit_failed':
      if (model.tag === 'closed') return model;
      return { ...model, busy: false, error: msg.error };
    case 'set_username':
      return model.tag === 'create' ? { ...model, username: msg.value } : model;
    case 'set_display_name':
      return model.tag === 'create' || model.tag === 'edit'
        ? { ...model, displayName: msg.value }
        : model;
    case 'set_role':
      return model.tag === 'create' || model.tag === 'edit'
        ? { ...model, role: msg.value }
        : model;
    case 'set_contact_name':
      return model.tag === 'create' || model.tag === 'edit'
        ? { ...model, contactName: msg.value }
        : model;
    case 'set_can_manage_config':
      return model.tag === 'create' || model.tag === 'edit'
        ? { ...model, canManageConfig: msg.value }
        : model;
    case 'set_password':
      return model.tag === 'create' || model.tag === 'edit'
        ? { ...model, password: msg.value }
        : model;
    default:
      return assertNever(msg, 'UsersModalMsg');
  }
}
