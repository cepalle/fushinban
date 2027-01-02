// SPDX-License-Identifier: AGPL-3.0-or-later

import { assertNever } from '../../utils/assertNever';

export const DEFAULT_PLAYLIST_SECONDS = 30;
export const MIN_PLAYLIST_SECONDS = 5;
export const MAX_PLAYLIST_SECONDS = 600;

export interface ParsedPlaylistQuery {
  readonly ids: readonly string[];
  readonly intervalSeconds: number;
}

export interface PlaylistModel {
  readonly ids: readonly string[];
  readonly index: number;
  readonly intervalSeconds: number;
  readonly paused: boolean;
  readonly remainingSeconds: number;
  readonly hudVisible: boolean;
}

export type PlaylistMsg =
  | {
      readonly type: 'sync';
      readonly ids: readonly string[];
      readonly intervalSeconds: number;
    }
  | { readonly type: 'tick' }
  | { readonly type: 'next' }
  | { readonly type: 'prev' }
  | { readonly type: 'jump'; readonly index: number }
  | { readonly type: 'toggle_pause' }
  | { readonly type: 'set_hud_visible'; readonly visible: boolean };

export function clampPlaylistSeconds(rawSeconds: number): number {
  if (!Number.isFinite(rawSeconds)) return DEFAULT_PLAYLIST_SECONDS;
  return Math.min(Math.max(Math.round(rawSeconds), MIN_PLAYLIST_SECONDS), MAX_PLAYLIST_SECONDS);
}

/**
 * Parses `?playlist=id1,id2&every=30` (or `?playlist=all`) against the dashboards the caller can
 * see. Unknown or duplicate IDs are dropped while preserving requested order.
 */
export function parsePlaylistQuery(
  rawPlaylist: string | null,
  rawEvery: string | null,
  availableIds: readonly string[],
): ParsedPlaylistQuery {
  const trimmed = (rawPlaylist ?? '').trim();
  const parsedEvery = rawEvery !== null && rawEvery.trim() !== '' ? Number(rawEvery) : Number.NaN;
  const intervalSeconds = clampPlaylistSeconds(parsedEvery);

  if (!trimmed || availableIds.length === 0) {
    return { ids: [], intervalSeconds };
  }

  if (trimmed.toLowerCase() === 'all') {
    return { ids: [...availableIds], intervalSeconds };
  }

  const available = new Set(availableIds);
  const seen = new Set<string>();
  const ids: string[] = [];
  for (const part of trimmed.split(',')) {
    const id = part.trim();
    if (!id || seen.has(id) || !available.has(id)) continue;
    seen.add(id);
    ids.push(id);
  }
  return { ids, intervalSeconds };
}

export function createInitialPlaylistModel(
  ids: readonly string[] = [],
  intervalSeconds = DEFAULT_PLAYLIST_SECONDS,
): PlaylistModel {
  const safeEvery = clampPlaylistSeconds(intervalSeconds);
  return {
    ids,
    index: 0,
    intervalSeconds: safeEvery,
    paused: false,
    remainingSeconds: safeEvery,
    hudVisible: true,
  };
}

export function isPlaylistActive(model: PlaylistModel): boolean {
  return model.ids.length >= 2;
}

export function currentPlaylistViewId(model: PlaylistModel): string | null {
  if (model.ids.length === 0) return null;
  return model.ids[model.index % model.ids.length] ?? null;
}

function sameIds(a: readonly string[], b: readonly string[]): boolean {
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i += 1) {
    if (a[i] !== b[i]) return false;
  }
  return true;
}

export function updatePlaylist(model: PlaylistModel, msg: PlaylistMsg): PlaylistModel {
  switch (msg.type) {
    case 'sync': {
      const nextEvery = clampPlaylistSeconds(msg.intervalSeconds);
      if (sameIds(model.ids, msg.ids) && model.intervalSeconds === nextEvery) {
        return model;
      }
      const currentId = currentPlaylistViewId(model);
      const preservedIdx = currentId !== null ? msg.ids.indexOf(currentId) : -1;
      const nextIndex = preservedIdx >= 0 ? preservedIdx : 0;
      const nextRemaining =
        preservedIdx >= 0 && model.intervalSeconds === nextEvery
          ? Math.min(model.remainingSeconds, nextEvery)
          : nextEvery;
      return {
        ...model,
        ids: msg.ids,
        index: nextIndex,
        intervalSeconds: nextEvery,
        remainingSeconds: nextRemaining,
      };
    }

    case 'tick': {
      if (!isPlaylistActive(model) || model.paused) return model;
      if (model.remainingSeconds > 1) {
        return { ...model, remainingSeconds: model.remainingSeconds - 1 };
      }
      return {
        ...model,
        index: (model.index + 1) % model.ids.length,
        remainingSeconds: model.intervalSeconds,
      };
    }

    case 'next': {
      if (!isPlaylistActive(model)) return model;
      return {
        ...model,
        index: (model.index + 1) % model.ids.length,
        remainingSeconds: model.intervalSeconds,
        hudVisible: true,
      };
    }

    case 'prev': {
      if (!isPlaylistActive(model)) return model;
      return {
        ...model,
        index: (model.index - 1 + model.ids.length) % model.ids.length,
        remainingSeconds: model.intervalSeconds,
        hudVisible: true,
      };
    }

    case 'jump': {
      if (!isPlaylistActive(model)) return model;
      if (msg.index < 0 || msg.index >= model.ids.length) return model;
      return {
        ...model,
        index: msg.index,
        remainingSeconds: model.intervalSeconds,
        hudVisible: true,
      };
    }

    case 'toggle_pause':
      return {
        ...model,
        paused: !model.paused,
        hudVisible: true,
      };

    case 'set_hud_visible':
      if (model.hudVisible === msg.visible) return model;
      return { ...model, hudVisible: msg.visible };

    default:
      return assertNever(msg, 'PlaylistMsg');
  }
}
