// SPDX-License-Identifier: AGPL-3.0-or-later

import { useSyncExternalStore } from 'react';
import type { fr } from './fr';

/**
 * Translation of the console. A message is its own English text: `t('Showing {count} hosts',
 * { count })`. The French catalog lists them all: a message it lacks does not compile.
 *
 * What the monitoring core says is data, not interface, and is never translated: states (DOWN,
 * CRITICAL), plugin output, object names, errors of the API.
 *
 * Call `t` while rendering or in a handler, never while a module loads: the language may not be
 * known yet and may change. A constant holds `msg('…')`, and `t(constant)` translates it at use.
 * Pure code whose result is kept (state machines, validators, layouts) knows no language: it gives
 * a `phrase('…')`, which `show` translates where it is displayed.
 * App subscribes to the language with `useLocale`, and renders everything again when it changes.
 */
export const LOCALES = [
  { value: 'en', label: 'English' },
  { value: 'fr', label: 'Français' },
] as const;

export type Locale = (typeof LOCALES)[number]['value'];
export type Catalog = Readonly<Record<string, string>>;
/** The messages of the console, which are the keys of every catalog. */
export type Message = keyof typeof fr;
export type MessageVars = Readonly<
  Record<string, string | number | boolean | Phrase | readonly Phrase[] | null | undefined>
>;

/** A message and its values, not translated yet. */
export interface Phrase {
  readonly message: Message;
  readonly vars?: MessageVars;
}

/** What `show` displays: a phrase of the console, or text from elsewhere, which stays as it is. */
export type DisplayText = string | Phrase;

export const LOCALE_STORAGE_KEY = 'fushinban_locale';

const CATALOG_LOADERS: Readonly<Record<Locale, () => Promise<Catalog>>> = {
  en: () => Promise.resolve({}),
  // A separate file, which a console in English never downloads.
  fr: () => import('./fr').then((m) => m.fr),
};

let currentLocale: Locale = 'en';
let currentCatalog: Catalog = {};
let currentTranslate: typeof t = (message, vars) => formatMessage(message, vars);
/** Last language asked for, so that a slow catalog never replaces a later choice. */
let requestedLocale: Locale = 'en';
const listeners = new Set<() => void>();

function isLocale(value: unknown): value is Locale {
  return LOCALES.some((l) => l.value === value);
}

/** The stored choice, or else the first language of the browser the console speaks. */
export function pickLocale(stored: string | null, browserLanguages: readonly string[]): Locale {
  if (isLocale(stored)) return stored;
  for (const language of browserLanguages) {
    const base = language.toLowerCase().split('-')[0];
    if (isLocale(base)) return base;
  }
  return 'en';
}

function isPhraseList(value: unknown): value is readonly Phrase[] {
  return Array.isArray(value);
}

/** Replaces each `{name}` by its value: nothing for a value that is absent or a boolean. */
export function formatMessage(message: string, vars?: MessageVars): string {
  if (!vars) return message;
  return message.replace(/\{(\w+)\}/g, (placeholder, name: string) => {
    if (!Object.hasOwn(vars, name)) return placeholder;
    const value = vars[name];
    if (value === null || value === undefined || typeof value === 'boolean') return '';
    if (isPhraseList(value)) return value.map(show).join(', ');
    return typeof value === 'object' ? show(value) : String(value);
  });
}

export function t(message: Message, vars?: MessageVars): string {
  return formatMessage(currentCatalog[message] ?? message, vars);
}

/** A message held by a constant, which `t` translates at use. */
export function msg<T extends Message>(message: T): T {
  return message;
}

/** A message from pure code, which `show` translates where it is displayed. */
export function phrase(message: Message, vars?: MessageVars): Phrase {
  return { message, vars };
}

export function show(text: DisplayText): string {
  return typeof text === 'string' ? text : t(text.message, text.vars);
}

export function getLocale(): Locale {
  return currentLocale;
}

async function activate(locale: Locale): Promise<void> {
  requestedLocale = locale;
  const catalog = await CATALOG_LOADERS[locale]();
  if (requestedLocale !== locale) return;
  currentLocale = locale;
  currentCatalog = catalog;
  currentTranslate = (message, vars) => formatMessage(catalog[message] ?? message, vars);
  document.documentElement.lang = locale;
  for (const listener of listeners) listener();
}

/** Loads the language of the user, before the first render. Falls back to English. */
export async function initLocale(): Promise<void> {
  let stored: string | null = null;
  try {
    stored = localStorage.getItem(LOCALE_STORAGE_KEY);
  } catch {
    // ignore storage errors
  }
  try {
    await activate(pickLocale(stored, navigator.languages));
  } catch {
    await activate('en');
  }
}

/** Changes the language and remembers it. Rejects when its catalog cannot be loaded. */
export async function setLocale(locale: Locale): Promise<void> {
  await activate(locale);
  // Another language was chosen while this one was loading.
  if (currentLocale !== locale) return;
  try {
    localStorage.setItem(LOCALE_STORAGE_KEY, locale);
  } catch {
    // ignore storage errors
  }
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function useLocale(): Locale {
  return useSyncExternalStore(subscribe, getLocale);
}

function getTranslate(): typeof t {
  return currentTranslate;
}

/** Subscribes to the active language and returns a translator whose identity changes with it. */
export function useTranslate(): typeof t {
  return useSyncExternalStore(subscribe, getTranslate);
}
