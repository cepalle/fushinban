// SPDX-License-Identifier: AGPL-3.0-or-later

import { assertNever } from '../utils/assertNever';
import type { AuthUser } from '../api/types';

export const AUTH_RETRY_DELAY_MS = 5000;
export const DEFAULT_API_UNAVAILABLE_ERROR = 'Unable to reach Fushinban API';

export type AuthModel =
  | { readonly tag: 'checking'; readonly nonce: number }
  | { readonly tag: 'authenticated'; readonly user: AuthUser }
  | { readonly tag: 'unauthenticated'; readonly signedOut: boolean }
  | {
      readonly tag: 'api_unavailable';
      readonly error: string;
      readonly retrying: boolean;
      readonly nonce: number;
    };

export type AuthMsg =
  | {
      readonly type: 'session_check_succeeded';
      readonly nonce: number;
      readonly user: AuthUser | null;
    }
  | {
      readonly type: 'session_check_failed';
      readonly nonce: number;
      readonly status?: number;
      readonly message?: string;
    }
  | { readonly type: 'retry_requested' }
  | { readonly type: 'retry_timer_fired' }
  | { readonly type: 'logged_in'; readonly user: AuthUser }
  | { readonly type: 'logged_out' }
  | { readonly type: 'unauthorized_event' };

export type AuthEffect =
  | { readonly type: 'check_session'; readonly nonce: number }
  | { readonly type: 'schedule_retry'; readonly delayMs: number }
  | { readonly type: 'cancel_retry' }
  | { readonly type: 'persist_session'; readonly user: AuthUser }
  | { readonly type: 'clear_session' }
  | { readonly type: 'clear_oidc_return_to' }
  | { readonly type: 'clear_query_cache' };

export interface AuthTransition {
  readonly model: AuthModel;
  readonly effects: readonly AuthEffect[];
}

export function createInitialAuthModel(initialUser: AuthUser | null = null): AuthModel {
  if (initialUser !== null) {
    return { tag: 'authenticated', user: initialUser };
  }
  return { tag: 'checking', nonce: 0 };
}

export function createInitialAuthState(initialUser: AuthUser | null = null): AuthTransition {
  const model = createInitialAuthModel(initialUser);
  if (model.tag === 'checking') {
    return {
      model,
      effects: [{ type: 'check_session', nonce: model.nonce }],
    };
  }
  return { model, effects: [] };
}

function isAwaitingSessionNonce(model: AuthModel, nonce: number): boolean {
  switch (model.tag) {
    case 'checking':
      return model.nonce === nonce;
    case 'api_unavailable':
      return model.retrying && model.nonce === nonce;
    case 'authenticated':
    case 'unauthenticated':
      return false;
    default:
      return assertNever(model, 'isAwaitingSessionNonce');
  }
}

function normalizeErrorMessage(message?: string): string {
  if (message !== undefined && message.trim().length > 0) {
    return message;
  }
  return DEFAULT_API_UNAVAILABLE_ERROR;
}

/**
 * Pure, exhaustive Elm-style state machine for application authentication & session recovery.
 */
export function updateAuthModel(model: AuthModel, msg: AuthMsg): AuthTransition {
  switch (msg.type) {
    case 'session_check_succeeded': {
      if (!isAwaitingSessionNonce(model, msg.nonce)) {
        return { model, effects: [] };
      }
      const effects: AuthEffect[] = [];
      if (model.tag === 'api_unavailable') {
        effects.push({ type: 'cancel_retry' });
      }
      if (msg.user !== null) {
        effects.push({ type: 'persist_session', user: msg.user });
        return {
          model: { tag: 'authenticated', user: msg.user },
          effects,
        };
      }
      effects.push({ type: 'clear_session' });
      return {
        model: { tag: 'unauthenticated', signedOut: false },
        effects,
      };
    }

    case 'session_check_failed': {
      if (!isAwaitingSessionNonce(model, msg.nonce)) {
        return { model, effects: [] };
      }
      const effects: AuthEffect[] = [];
      if (model.tag === 'api_unavailable') {
        effects.push({ type: 'cancel_retry' });
      }
      // Genuine 401 means unauthenticated; transient 5xx/network errors stay in api_unavailable.
      if (msg.status === 401) {
        effects.push({ type: 'clear_session' });
        return {
          model: { tag: 'unauthenticated', signedOut: false },
          effects,
        };
      }
      const error = normalizeErrorMessage(msg.message);
      effects.push({ type: 'schedule_retry', delayMs: AUTH_RETRY_DELAY_MS });
      return {
        model: {
          tag: 'api_unavailable',
          error,
          retrying: false,
          nonce: msg.nonce,
        },
        effects,
      };
    }

    case 'retry_requested': {
      if (model.tag !== 'api_unavailable' || model.retrying) {
        return { model, effects: [] };
      }
      const nextNonce = model.nonce + 1;
      return {
        model: {
          ...model,
          retrying: true,
          nonce: nextNonce,
        },
        effects: [
          { type: 'cancel_retry' },
          { type: 'check_session', nonce: nextNonce },
        ],
      };
    }

    case 'retry_timer_fired': {
      if (model.tag !== 'api_unavailable' || model.retrying) {
        return { model, effects: [] };
      }
      const nextNonce = model.nonce + 1;
      return {
        model: {
          ...model,
          retrying: true,
          nonce: nextNonce,
        },
        effects: [{ type: 'check_session', nonce: nextNonce }],
      };
    }

    case 'logged_in': {
      const effects: AuthEffect[] = [];
      if (model.tag === 'api_unavailable') {
        effects.push({ type: 'cancel_retry' });
      }
      effects.push({ type: 'clear_oidc_return_to' });
      return {
        model: { tag: 'authenticated', user: msg.user },
        effects,
      };
    }

    case 'logged_out': {
      const effects: AuthEffect[] = [];
      if (model.tag === 'api_unavailable') {
        effects.push({ type: 'cancel_retry' });
      }
      effects.push(
        { type: 'clear_session' },
        { type: 'clear_oidc_return_to' },
        { type: 'clear_query_cache' },
      );
      return {
        model: { tag: 'unauthenticated', signedOut: true },
        effects,
      };
    }

    case 'unauthorized_event': {
      const effects: AuthEffect[] = [];
      if (model.tag === 'api_unavailable') {
        effects.push({ type: 'cancel_retry' });
      }
      effects.push(
        { type: 'clear_session' },
        { type: 'clear_oidc_return_to' },
        { type: 'clear_query_cache' },
      );
      const signedOut = model.tag === 'unauthenticated' ? model.signedOut : false;
      return {
        model: { tag: 'unauthenticated', signedOut },
        effects,
      };
    }

    default:
      return assertNever(msg, 'updateAuthModel');
  }
}
