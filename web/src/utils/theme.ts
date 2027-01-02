// SPDX-License-Identifier: AGPL-3.0-or-later

import { useCallback, useSyncExternalStore } from 'react';

export const THEME_STORAGE_KEY = 'fushinban_theme';

const listeners = new Set<() => void>();

export function resolveInitialDarkTheme(): boolean {
  try {
    const saved = localStorage.getItem(THEME_STORAGE_KEY);
    if (saved === 'dark') return true;
    if (saved === 'light') return false;
  } catch {
    // ignore storage failures
  }
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    return window.matchMedia('(prefers-color-scheme: dark)').matches;
  }
  return true;
}

let darkTheme = resolveInitialDarkTheme();

function applyDarkClass(dark: boolean): void {
  if (typeof document !== 'undefined') {
    document.documentElement.classList.toggle('dark', dark);
  }
}

export function initTheme(): void {
  darkTheme = resolveInitialDarkTheme();
  applyDarkClass(darkTheme);
}

export function getDarkTheme(): boolean {
  return darkTheme;
}

export function setDarkTheme(dark: boolean): void {
  darkTheme = dark;
  applyDarkClass(dark);
  try {
    localStorage.setItem(THEME_STORAGE_KEY, dark ? 'dark' : 'light');
  } catch {
    // ignore storage failures
  }
  for (const listener of listeners) listener();
}

export function toggleDarkTheme(): void {
  setDarkTheme(!darkTheme);
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** Shared Light / Dark theme preference synced to `html.dark` and `localStorage`. */
export function useDarkTheme(): readonly [boolean, (dark: boolean) => void, () => void] {
  const dark = useSyncExternalStore(subscribe, getDarkTheme);
  const toggle = useCallback(() => toggleDarkTheme(), []);
  return [dark, setDarkTheme, toggle] as const;
}
