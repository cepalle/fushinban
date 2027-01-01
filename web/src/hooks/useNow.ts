// SPDX-License-Identifier: AGPL-3.0-or-later

import { useSyncExternalStore } from 'react';

const REFRESH_MS = 30_000;

let nowMs = Date.now();
let timer: number | undefined;
const listeners = new Set<() => void>();

function tick(): void {
  nowMs = Date.now();
  for (const listener of listeners) listener();
}

/** Browsers slow the timers of a hidden tab down: catch up as soon as it is shown again. */
function onVisibilityChange(): void {
  if (document.visibilityState === 'visible') tick();
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  if (listeners.size === 1) {
    timer = window.setInterval(tick, REFRESH_MS);
    document.addEventListener('visibilitychange', onVisibilityChange);
  }
  return () => {
    listeners.delete(listener);
    if (listeners.size === 0) {
      window.clearInterval(timer);
      document.removeEventListener('visibilitychange', onVisibilityChange);
    }
  };
}

function getSnapshot(): number {
  // Nobody kept the clock running: it may have stopped long ago.
  if (listeners.size === 0 && Math.abs(Date.now() - nowMs) >= REFRESH_MS) nowMs = Date.now();
  return nowMs;
}

/** Current time, refreshed every 30 s by one timer shared by every component on the page. */
export function useNow(): number {
  return useSyncExternalStore(subscribe, getSnapshot);
}
