// SPDX-License-Identifier: AGPL-3.0-or-later

import { useCallback, useSyncExternalStore } from 'react';
import { assertNever } from './assertNever';
import { type DisplayText, phrase } from '../i18n/i18n';

export type NagiosDateFormat = 'us' | 'euro' | 'iso8601' | 'strict-iso8601';

export const DATE_FORMAT_STORAGE_KEY = 'fushinban_date_format';

export const NAGIOS_DATE_FORMATS: ReadonlyArray<{
  value: NagiosDateFormat;
  /** A standard or a region, written the same everywhere, or a message. */
  label: DisplayText;
  example: string;
}> = [
  { value: 'iso8601', label: 'ISO-8601', example: 'YYYY-MM-DD HH:mm:ss' },
  { value: 'strict-iso8601', label: phrase('Strict ISO (UTC)'), example: 'YYYY-MM-DDTHH:mm:ssZ' },
  { value: 'us', label: 'US', example: 'MM-DD-YYYY HH:mm:ss' },
  { value: 'euro', label: 'Euro', example: 'DD-MM-YYYY HH:mm:ss' },
];

const DEFAULT_DATE_FORMAT: NagiosDateFormat = 'iso8601';

export function isValidDateFormat(value: unknown): value is NagiosDateFormat {
  return value === 'us' || value === 'euro' || value === 'iso8601' || value === 'strict-iso8601';
}

function readStoredDateFormat(): NagiosDateFormat {
  try {
    const raw = localStorage.getItem(DATE_FORMAT_STORAGE_KEY);
    if (isValidDateFormat(raw)) return raw;
  } catch {
    // ignore storage errors
  }
  return DEFAULT_DATE_FORMAT;
}

let currentFormat = readStoredDateFormat();
const listeners = new Set<() => void>();
let storageListenerAttached = false;

function notifyListeners(): void {
  for (const listener of listeners) {
    listener();
  }
}

function ensureStorageListener(): void {
  if (storageListenerAttached || typeof window === 'undefined') return;
  storageListenerAttached = true;
  window.addEventListener('storage', (e) => {
    if (e.key === DATE_FORMAT_STORAGE_KEY) {
      const next = isValidDateFormat(e.newValue) ? e.newValue : DEFAULT_DATE_FORMAT;
      if (next !== currentFormat) {
        currentFormat = next;
        notifyListeners();
      }
    }
  });
}

function subscribe(listener: () => void): () => void {
  ensureStorageListener();
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function getDateFormat(): NagiosDateFormat {
  return currentFormat;
}

export function setDateFormat(next: NagiosDateFormat): void {
  const normalized = isValidDateFormat(next) ? next : DEFAULT_DATE_FORMAT;
  currentFormat = normalized;
  try {
    localStorage.setItem(DATE_FORMAT_STORAGE_KEY, normalized);
  } catch {
    // ignore storage errors
  }
  notifyListeners();
}

/**
 * Reactive hook backed by localStorage returning the active Nagios 4 `date_format`
 * and a setter that updates all subscribed components immediately.
 */
export function useDateFormat(): [NagiosDateFormat, (next: NagiosDateFormat) => void] {
  const format = useSyncExternalStore(subscribe, getDateFormat, () => DEFAULT_DATE_FORMAT);
  const update = useCallback((next: NagiosDateFormat) => {
    setDateFormat(next);
  }, []);
  return [format, update];
}

function pad2(n: number): string {
  return String(n).padStart(2, '0');
}

/**
 * Formats a timestamp according to Nagios Core 4 `date_format`:
 * - `us`:             `MM-DD-YYYY HH:mm:ss` (local time)
 * - `euro`:           `DD-MM-YYYY HH:mm:ss` (local time)
 * - `iso8601`:        `YYYY-MM-DD HH:mm:ss` (local time)
 * - `strict-iso8601`: `YYYY-MM-DDTHH:mm:ssZ` (UTC)
 */
export function formatNagiosDate(
  input: string | number | Date | null | undefined,
  format: NagiosDateFormat = currentFormat,
): string {
  if (input === null || input === undefined || input === '') return '—';
  const d = input instanceof Date ? input : new Date(input);
  if (Number.isNaN(d.getTime())) return '—';

  if (format === 'strict-iso8601') {
    return `${d.getUTCFullYear()}-${pad2(d.getUTCMonth() + 1)}-${pad2(d.getUTCDate())}T${pad2(d.getUTCHours())}:${pad2(d.getUTCMinutes())}:${pad2(d.getUTCSeconds())}Z`;
  }

  const yyyy = d.getFullYear();
  const mm = pad2(d.getMonth() + 1);
  const dd = pad2(d.getDate());
  const hh = pad2(d.getHours());
  const min = pad2(d.getMinutes());
  const ss = pad2(d.getSeconds());

  switch (format) {
    case 'us':
      return `${mm}-${dd}-${yyyy} ${hh}:${min}:${ss}`;
    case 'euro':
      return `${dd}-${mm}-${yyyy} ${hh}:${min}:${ss}`;
    case 'iso8601':
      return `${yyyy}-${mm}-${dd} ${hh}:${min}:${ss}`;
    default:
      return assertNever(format, 'NagiosDateFormat');
  }
}
