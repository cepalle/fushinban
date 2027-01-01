// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { AuthUser } from '../api/types';
import {
  AUTH_RETRY_DELAY_MS,
  DEFAULT_API_UNAVAILABLE_ERROR,
  createInitialAuthModel,
  createInitialAuthState,
  updateAuthModel,
  type AuthModel,
} from './authMachine';

const adminUser: AuthUser = {
  id: 1,
  username: 'admin',
  role: 'admin',
  display_name: 'Administrator',
};

const operatorUser: AuthUser = {
  id: 2,
  username: 'ops',
  role: 'operator',
  display_name: 'Operator',
};

describe('authMachine initialization', () => {
  it('starts in checking state with an initial check_session effect when no user is cached', () => {
    expect(createInitialAuthModel(null)).toEqual({ tag: 'checking', nonce: 0 });
    expect(createInitialAuthState(null)).toEqual({
      model: { tag: 'checking', nonce: 0 },
      effects: [{ type: 'check_session', nonce: 0 }],
    });
  });

  it('starts authenticated with no side effects when a cached user exists', () => {
    expect(createInitialAuthModel(adminUser)).toEqual({ tag: 'authenticated', user: adminUser });
    expect(createInitialAuthState(adminUser)).toEqual({
      model: { tag: 'authenticated', user: adminUser },
      effects: [],
    });
  });
});

describe('authMachine session check transitions', () => {
  it('transitions checking -> authenticated and persists session when check returns a user', () => {
    const initial = createInitialAuthModel(null);
    const next = updateAuthModel(initial, {
      type: 'session_check_succeeded',
      nonce: 0,
      user: adminUser,
    });
    expect(next.model).toEqual({ tag: 'authenticated', user: adminUser });
    expect(next.effects).toEqual([{ type: 'persist_session', user: adminUser }]);
  });

  it('transitions checking -> unauthenticated (signedOut: false) on null user or HTTP 401', () => {
    const initial = createInitialAuthModel(null);

    const nullRes = updateAuthModel(initial, {
      type: 'session_check_succeeded',
      nonce: 0,
      user: null,
    });
    expect(nullRes.model).toEqual({ tag: 'unauthenticated', signedOut: false });
    expect(nullRes.effects).toEqual([{ type: 'clear_session' }]);

    const err401 = updateAuthModel(initial, {
      type: 'session_check_failed',
      nonce: 0,
      status: 401,
      message: 'Unauthorized',
    });
    expect(err401.model).toEqual({ tag: 'unauthenticated', signedOut: false });
    expect(err401.effects).toEqual([{ type: 'clear_session' }]);
  });

  it('transitions checking -> api_unavailable on 5xx/network failure and schedules auto-retry', () => {
    const initial = createInitialAuthModel(null);

    const err503 = updateAuthModel(initial, {
      type: 'session_check_failed',
      nonce: 0,
      status: 503,
      message: 'Service Unavailable',
    });
    expect(err503.model).toEqual({
      tag: 'api_unavailable',
      error: 'Service Unavailable',
      retrying: false,
      nonce: 0,
    });
    expect(err503.effects).toEqual([{ type: 'schedule_retry', delayMs: AUTH_RETRY_DELAY_MS }]);

    // Blank/missing error message falls back to default copy
    const errBlank = updateAuthModel(initial, {
      type: 'session_check_failed',
      nonce: 0,
      message: '   ',
    });
    expect(errBlank.model).toEqual({
      tag: 'api_unavailable',
      error: DEFAULT_API_UNAVAILABLE_ERROR,
      retrying: false,
      nonce: 0,
    });
  });

  it('ignores stale session check responses with mismatched nonces or terminal states', () => {
    const checking: AuthModel = { tag: 'checking', nonce: 2 };
    expect(
      updateAuthModel(checking, { type: 'session_check_succeeded', nonce: 1, user: adminUser }),
    ).toEqual({ model: checking, effects: [] });
    expect(
      updateAuthModel(checking, { type: 'session_check_failed', nonce: 1, status: 503 }),
    ).toEqual({ model: checking, effects: [] });

    const authed: AuthModel = { tag: 'authenticated', user: adminUser };
    expect(
      updateAuthModel(authed, { type: 'session_check_succeeded', nonce: 0, user: null }),
    ).toEqual({ model: authed, effects: [] });

    const unauthed: AuthModel = { tag: 'unauthenticated', signedOut: true };
    expect(
      updateAuthModel(unauthed, { type: 'session_check_succeeded', nonce: 0, user: adminUser }),
    ).toEqual({ model: unauthed, effects: [] });

    const idleUnavailable: AuthModel = {
      tag: 'api_unavailable',
      error: 'down',
      retrying: false,
      nonce: 1,
    };
    expect(
      updateAuthModel(idleUnavailable, {
        type: 'session_check_succeeded',
        nonce: 1,
        user: adminUser,
      }),
    ).toEqual({ model: idleUnavailable, effects: [] });
  });
});

describe('authMachine retry & recovery transitions', () => {
  it('handles manual retry_requested, prevents duplicate retries, and recovers to authenticated or unauthenticated', () => {
    const unavailable: AuthModel = {
      tag: 'api_unavailable',
      error: '503 Service Unavailable',
      retrying: false,
      nonce: 0,
    };

    const retrying = updateAuthModel(unavailable, { type: 'retry_requested' });
    expect(retrying.model).toEqual({
      tag: 'api_unavailable',
      error: '503 Service Unavailable',
      retrying: true,
      nonce: 1,
    });
    expect(retrying.effects).toEqual([
      { type: 'cancel_retry' },
      { type: 'check_session', nonce: 1 },
    ]);

    // Duplicate manual retry or timer firing while already retrying is a no-op
    expect(updateAuthModel(retrying.model, { type: 'retry_requested' })).toEqual({
      model: retrying.model,
      effects: [],
    });
    expect(updateAuthModel(retrying.model, { type: 'retry_timer_fired' })).toEqual({
      model: retrying.model,
      effects: [],
    });

    // Recovery -> authenticated
    const recovered = updateAuthModel(retrying.model, {
      type: 'session_check_succeeded',
      nonce: 1,
      user: operatorUser,
    });
    expect(recovered.model).toEqual({ tag: 'authenticated', user: operatorUser });
    expect(recovered.effects).toEqual([
      { type: 'cancel_retry' },
      { type: 'persist_session', user: operatorUser },
    ]);

    // Recovery -> 401 unauthenticated
    const unauth = updateAuthModel(retrying.model, {
      type: 'session_check_failed',
      nonce: 1,
      status: 401,
      message: 'Unauthorized',
    });
    expect(unauth.model).toEqual({ tag: 'unauthenticated', signedOut: false });
    expect(unauth.effects).toEqual([{ type: 'cancel_retry' }, { type: 'clear_session' }]);

    // Continued outage updates error and reschedules timer
    const stillDown = updateAuthModel(retrying.model, {
      type: 'session_check_failed',
      nonce: 1,
      status: 502,
      message: 'Bad Gateway',
    });
    expect(stillDown.model).toEqual({
      tag: 'api_unavailable',
      error: 'Bad Gateway',
      retrying: false,
      nonce: 1,
    });
    expect(stillDown.effects).toEqual([
      { type: 'cancel_retry' },
      { type: 'schedule_retry', delayMs: AUTH_RETRY_DELAY_MS },
    ]);
  });

  it('handles automatic retry_timer_fired only in non-retrying api_unavailable state', () => {
    const unavailable: AuthModel = {
      tag: 'api_unavailable',
      error: 'offline',
      retrying: false,
      nonce: 2,
    };
    const next = updateAuthModel(unavailable, { type: 'retry_timer_fired' });
    expect(next.model).toEqual({
      tag: 'api_unavailable',
      error: 'offline',
      retrying: true,
      nonce: 3,
    });
    expect(next.effects).toEqual([{ type: 'check_session', nonce: 3 }]);

    const checking: AuthModel = { tag: 'checking', nonce: 0 };
    expect(updateAuthModel(checking, { type: 'retry_timer_fired' })).toEqual({
      model: checking,
      effects: [],
    });
    expect(updateAuthModel(checking, { type: 'retry_requested' })).toEqual({
      model: checking,
      effects: [],
    });
  });
});

describe('authMachine login, logout, and unauthorized events', () => {
  it('handles logged_in cleanly from unauthenticated or api_unavailable', () => {
    const fromUnauth = updateAuthModel(
      { tag: 'unauthenticated', signedOut: true },
      { type: 'logged_in', user: adminUser },
    );
    expect(fromUnauth.model).toEqual({ tag: 'authenticated', user: adminUser });
    expect(fromUnauth.effects).toEqual([{ type: 'clear_oidc_return_to' }]);

    const fromUnavailable = updateAuthModel(
      { tag: 'api_unavailable', error: 'down', retrying: false, nonce: 1 },
      { type: 'logged_in', user: adminUser },
    );
    expect(fromUnavailable.model).toEqual({ tag: 'authenticated', user: adminUser });
    expect(fromUnavailable.effects).toEqual([
      { type: 'cancel_retry' },
      { type: 'clear_oidc_return_to' },
    ]);
  });

  it('handles logged_out by marking signedOut: true and clearing session, OIDC returnTo, and query cache', () => {
    const authed: AuthModel = { tag: 'authenticated', user: adminUser };
    const out = updateAuthModel(authed, { type: 'logged_out' });
    expect(out.model).toEqual({ tag: 'unauthenticated', signedOut: true });
    expect(out.effects).toEqual([
      { type: 'clear_session' },
      { type: 'clear_oidc_return_to' },
      { type: 'clear_query_cache' },
    ]);

    const fromUnavailable = updateAuthModel(
      { tag: 'api_unavailable', error: 'down', retrying: false, nonce: 0 },
      { type: 'logged_out' },
    );
    expect(fromUnavailable.effects).toEqual([
      { type: 'cancel_retry' },
      { type: 'clear_session' },
      { type: 'clear_oidc_return_to' },
      { type: 'clear_query_cache' },
    ]);
  });

  it('handles unauthorized_event by setting signedOut: false (preserving signedOut if already signed out)', () => {
    const authed: AuthModel = { tag: 'authenticated', user: adminUser };
    const expired = updateAuthModel(authed, { type: 'unauthorized_event' });
    expect(expired.model).toEqual({ tag: 'unauthenticated', signedOut: false });
    expect(expired.effects).toEqual([
      { type: 'clear_session' },
      { type: 'clear_oidc_return_to' },
      { type: 'clear_query_cache' },
    ]);

    const alreadySignedOut: AuthModel = { tag: 'unauthenticated', signedOut: true };
    const stray = updateAuthModel(alreadySignedOut, { type: 'unauthorized_event' });
    expect(stray.model).toEqual({ tag: 'unauthenticated', signedOut: true });

    const fromUnavailable = updateAuthModel(
      { tag: 'api_unavailable', error: '503', retrying: false, nonce: 0 },
      { type: 'unauthorized_event' },
    );
    expect(fromUnavailable.model).toEqual({ tag: 'unauthenticated', signedOut: false });
    expect(fromUnavailable.effects).toEqual([
      { type: 'cancel_retry' },
      { type: 'clear_session' },
      { type: 'clear_oidc_return_to' },
      { type: 'clear_query_cache' },
    ]);
  });
});
