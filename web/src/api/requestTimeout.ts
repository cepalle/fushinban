// SPDX-License-Identifier: AGPL-3.0-or-later

import { type Phrase, phrase } from '../i18n/i18n';

/** A page that shows states has to know quickly that no answer is coming. */
export const READ_TIMEOUT_MS = 30_000;
/** The Broker gives up on any request after 60 seconds: past that, the answer is lost. */
export const LONG_TIMEOUT_MS = 75_000;

/** What reads the past or a whole configuration: slower the larger the site. */
const LONG_READS: readonly string[] = [
  '/api/v1/reports/',
  '/api/v1/history',
  '/api/v1/events',
  '/api/v1/perfdata',
  '/api/v1/config',
  '/api/v1/admin/',
  '/api/v1/hosts/export.csv',
  '/api/v1/services/export.csv',
];

export interface RequestTimeout {
  readonly ms: number;
  readonly message: Phrase;
}

/**
 * How long to wait for an answer, and what to say when it does not come. A network that drops
 * silently reports no error for minutes: the page would keep spinning, or look up to date.
 */
export function requestTimeout(path: string, method = 'GET'): RequestTimeout {
  if (method.toUpperCase() !== 'GET') {
    return {
      ms: LONG_TIMEOUT_MS,
      message: phrase('The server did not answer within {seconds} s. The action may have been carried out: check before you try again.', { seconds: LONG_TIMEOUT_MS / 1000 }),
    };
  }
  const ms = LONG_READS.some((prefix) => path.startsWith(prefix)) ? LONG_TIMEOUT_MS : READ_TIMEOUT_MS;
  return { ms, message: phrase('The server did not answer within {seconds} s.', { seconds: ms / 1000 }) };
}
