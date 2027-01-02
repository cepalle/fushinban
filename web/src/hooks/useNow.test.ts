// SPDX-License-Identifier: AGPL-3.0-or-later

import { act, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

describe('useNow', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.resetModules();
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it('refreshes a stale module clock immediately when the first subscriber mounts, even under 30s', async () => {
    const t0 = Date.UTC(2027, 0, 1, 12, 0, 0);
    vi.setSystemTime(t0);

    // Import module at T0 so module-level nowMs initializes to T0.
    const { useNow } = await import('./useNow');

    // Advance 15 seconds (< 30s refresh interval) before any component subscribes.
    vi.setSystemTime(t0 + 15_000);

    const first = renderHook(() => useNow());

    // First subscriber transition (0 -> 1) refreshes nowMs immediately to T0 + 15s.
    expect(first.result.current).toBe(t0 + 15_000);

    // Unmount all subscribers (1 -> 0), advance 12 seconds (< 30s), then re-mount.
    first.unmount();
    vi.setSystemTime(t0 + 27_000);

    const second = renderHook(() => useNow());
    expect(second.result.current).toBe(t0 + 27_000);
    second.unmount();
  });

  it('ticks every 30s while subscribed, catches up on visibilitychange, and cleans up on last unmount', async () => {
    const t0 = Date.UTC(2027, 0, 1, 12, 0, 0);
    vi.setSystemTime(t0);

    const { useNow } = await import('./useNow');

    const a = renderHook(() => useNow());
    const b = renderHook(() => useNow());

    expect(a.result.current).toBe(t0);
    expect(b.result.current).toBe(t0);

    // Unmounting one subscriber keeps the shared interval active for the remaining one.
    a.unmount();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
    });
    expect(b.result.current).toBe(t0 + 30_000);

    // Hidden tab wakes up early and catches up immediately on visibilitychange -> visible.
    vi.setSystemTime(t0 + 42_000);
    Object.defineProperty(document, 'visibilityState', {
      value: 'visible',
      configurable: true,
    });
    act(() => {
      document.dispatchEvent(new Event('visibilitychange'));
    });
    expect(b.result.current).toBe(t0 + 42_000);

    // Unmounting the last subscriber clears the interval.
    const clearSpy = vi.spyOn(window, 'clearInterval');
    b.unmount();
    expect(clearSpy).toHaveBeenCalledTimes(1);
  });
});
