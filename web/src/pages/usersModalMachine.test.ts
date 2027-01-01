// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { AuthUser } from '../api/types';
import {
  INITIAL_USERS_MODAL_MODEL,
  isUserRole,
  isUsersModalBusy,
  usersModalReducer,
} from './usersModalMachine';

const sampleUser: AuthUser = {
  id: 7,
  username: 'ops-lead',
  display_name: 'Ops Lead',
  role: 'operator',
  contact_name: 'oncall-sre',
  can_manage_config: true,
};

describe('usersModalMachine', () => {
  it('validates user roles with type guard', () => {
    expect(isUserRole('admin')).toBe(true);
    expect(isUserRole('operator')).toBe(true);
    expect(isUserRole('viewer')).toBe(true);
    expect(isUserRole('superuser')).toBe(false);
    expect(isUserRole('')).toBe(false);
  });

  it('manages create lifecycle and blocks closing/switching while busy', () => {
    let m = usersModalReducer(INITIAL_USERS_MODAL_MODEL, { type: 'open_create' });
    expect(m.tag).toBe('create');

    m = usersModalReducer(m, { type: 'set_username', value: 'jdoe' });
    m = usersModalReducer(m, { type: 'set_display_name', value: 'Jane Doe' });
    m = usersModalReducer(m, { type: 'set_role', value: 'operator' });
    m = usersModalReducer(m, { type: 'set_contact_name', value: 'team-web' });
    m = usersModalReducer(m, { type: 'set_can_manage_config', value: true });
    m = usersModalReducer(m, { type: 'set_password', value: 'secret123' });

    m = usersModalReducer(m, { type: 'submit_start' });
    expect(isUsersModalBusy(m)).toBe(true);

    // Cannot close or open another modal while in flight
    expect(usersModalReducer(m, { type: 'request_close' })).toBe(m);
    expect(usersModalReducer(m, { type: 'open_delete', target: sampleUser })).toBe(m);

    m = usersModalReducer(m, { type: 'submit_failed', error: 'duplicate username' });
    expect(isUsersModalBusy(m)).toBe(false);
    expect(m.tag === 'create' && m.error).toBe('duplicate username');

    m = usersModalReducer(m, { type: 'submit_succeeded' });
    expect(m).toEqual(INITIAL_USERS_MODAL_MODEL);
  });

  it('hydrates edit fields from target user and ignores username mutations in edit mode', () => {
    let m = usersModalReducer(INITIAL_USERS_MODAL_MODEL, {
      type: 'open_edit',
      target: sampleUser,
    });
    expect(m).toEqual({
      tag: 'edit',
      target: sampleUser,
      displayName: 'Ops Lead',
      role: 'operator',
      contactName: 'oncall-sre',
      canManageConfig: true,
      password: '',
      busy: false,
      error: '',
    });

    expect(usersModalReducer(m, { type: 'set_username', value: 'hacked' })).toBe(m);

    m = usersModalReducer(m, { type: 'set_display_name', value: 'Senior Ops Lead' });
    m = usersModalReducer(m, { type: 'set_role', value: 'admin' });
    expect(m.tag === 'edit' && m.displayName).toBe('Senior Ops Lead');
    expect(m.tag === 'edit' && m.role).toBe('admin');

    m = usersModalReducer(m, { type: 'request_close' });
    expect(m).toEqual(INITIAL_USERS_MODAL_MODEL);
  });

  it('supports delete confirmation modal and ignores form field updates while deleting', () => {
    let m = usersModalReducer(INITIAL_USERS_MODAL_MODEL, {
      type: 'open_delete',
      target: sampleUser,
    });
    expect(m.tag).toBe('delete');
    expect(usersModalReducer(m, { type: 'set_password', value: 'noop' })).toBe(m);
    expect(usersModalReducer(m, { type: 'set_role', value: 'viewer' })).toBe(m);

    m = usersModalReducer(m, { type: 'submit_start' });
    m = usersModalReducer(m, { type: 'submit_failed', error: 'forbidden' });
    expect(m.tag === 'delete' && m.error).toBe('forbidden');
    m = usersModalReducer(m, { type: 'request_close' });
    expect(m).toEqual(INITIAL_USERS_MODAL_MODEL);
  });
});
