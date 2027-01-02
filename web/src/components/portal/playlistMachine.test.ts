// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import {
  DEFAULT_PLAYLIST_SECONDS,
  MAX_PLAYLIST_SECONDS,
  MIN_PLAYLIST_SECONDS,
  createInitialPlaylistModel,
  currentPlaylistViewId,
  isPlaylistActive,
  parsePlaylistQuery,
  updatePlaylist,
  type PlaylistModel,
  type PlaylistMsg,
} from './playlistMachine';

const play = (model: PlaylistModel, ...msgs: readonly PlaylistMsg[]) =>
  msgs.reduce(updatePlaylist, model);

describe('parsePlaylistQuery', () => {
  const available = ['d-1', 'd-2', 'd-3'];

  it('parses ordered unique IDs, supports "all", and clamps interval seconds', () => {
    expect(parsePlaylistQuery('d-3, d-1, d-3, missing', '45', available)).toEqual({
      ids: ['d-3', 'd-1'],
      intervalSeconds: 45,
    });
    expect(parsePlaylistQuery('all', null, available)).toEqual({
      ids: ['d-1', 'd-2', 'd-3'],
      intervalSeconds: DEFAULT_PLAYLIST_SECONDS,
    });
    expect(parsePlaylistQuery('d-1,d-2', '1', available).intervalSeconds).toBe(MIN_PLAYLIST_SECONDS);
    expect(parsePlaylistQuery('d-1,d-2', '9999', available).intervalSeconds).toBe(MAX_PLAYLIST_SECONDS);
    expect(parsePlaylistQuery('d-1,d-2', 'invalid', available).intervalSeconds).toBe(
      DEFAULT_PLAYLIST_SECONDS,
    );
    expect(parsePlaylistQuery(null, '20', available)).toEqual({ ids: [], intervalSeconds: 20 });
  });
});

describe('playlistMachine', () => {
  it('counts down ticks, wraps around slides, and resets timer on next/prev/jump', () => {
    let m = createInitialPlaylistModel(['a', 'b', 'c'], 5);
    expect(isPlaylistActive(m)).toBe(true);
    expect(currentPlaylistViewId(m)).toBe('a');

    // 4 ticks leave remainingSeconds = 1 on slide 0
    m = play(m, { type: 'tick' }, { type: 'tick' }, { type: 'tick' }, { type: 'tick' });
    expect(m.index).toBe(0);
    expect(m.remainingSeconds).toBe(1);

    // 5th tick advances to slide 1 and resets remainingSeconds
    m = updatePlaylist(m, { type: 'tick' });
    expect(m.index).toBe(1);
    expect(currentPlaylistViewId(m)).toBe('b');
    expect(m.remainingSeconds).toBe(5);

    // Prev wraps backwards from 0 -> 2
    const wrappedBack = play(m, { type: 'prev' }, { type: 'prev' });
    expect(wrappedBack.index).toBe(2);
    expect(currentPlaylistViewId(wrappedBack)).toBe('c');

    // Next wraps forward from 2 -> 0
    const wrappedFwd = updatePlaylist(wrappedBack, { type: 'next' });
    expect(wrappedFwd.index).toBe(0);

    // Jump to valid index updates slide and ignores out-of-range
    const jumped = updatePlaylist(wrappedFwd, { type: 'jump', index: 2 });
    expect(jumped.index).toBe(2);
    expect(updatePlaylist(jumped, { type: 'jump', index: 99 })).toBe(jumped);
  });

  it('freezes countdown while paused and preserves active dashboard on sync', () => {
    let m = createInitialPlaylistModel(['a', 'b'], 10);
    m = play(m, { type: 'next' }, { type: 'tick' }, { type: 'toggle_pause' });
    expect(m.paused).toBe(true);
    expect(m.index).toBe(1);
    expect(m.remainingSeconds).toBe(9);

    // Tick does nothing while paused
    expect(updatePlaylist(m, { type: 'tick' })).toBe(m);

    // Sync that still contains 'b' keeps 'b' active at its new index
    const synced = updatePlaylist(m, {
      type: 'sync',
      ids: ['x', 'y', 'b'],
      intervalSeconds: 10,
    });
    expect(synced.index).toBe(2);
    expect(currentPlaylistViewId(synced)).toBe('b');

    // Sync dropping 'b' resets cleanly to index 0
    const reset = updatePlaylist(synced, {
      type: 'sync',
      ids: ['x', 'y'],
      intervalSeconds: 20,
    });
    expect(reset.index).toBe(0);
    expect(reset.remainingSeconds).toBe(20);
  });

  it('is inactive with fewer than 2 dashboards and toggles HUD visibility cleanly', () => {
    const single = createInitialPlaylistModel(['only'], 10);
    expect(isPlaylistActive(single)).toBe(false);
    expect(updatePlaylist(single, { type: 'tick' })).toBe(single);
    expect(updatePlaylist(single, { type: 'next' })).toBe(single);

    const hidden = updatePlaylist(single, { type: 'set_hud_visible', visible: false });
    expect(hidden.hudVisible).toBe(false);
    expect(updatePlaylist(hidden, { type: 'set_hud_visible', visible: false })).toBe(hidden);
  });
});
