// SPDX-License-Identifier: AGPL-3.0-or-later

import { ApiError } from './client';

/**
 * Whether a failed read is worth a second try at once: not when the server refused it, nor when it
 * left it unanswered, which would double the wait and add to its load.
 */
export function shouldRetryRead(failureCount: number, err: unknown): boolean {
  if (failureCount >= 1) return false;
  if (!(err instanceof ApiError)) return true;
  return err.code !== 'request_timeout' && !(err.status >= 400 && err.status < 500);
}
