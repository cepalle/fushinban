// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { show } from '../i18n/i18n';
import { ApiError, api } from './client';
import { LONG_TIMEOUT_MS, READ_TIMEOUT_MS, requestTimeout } from './requestTimeout';
import { shouldRetryRead } from './retryPolicy';

describe('requestTimeout', () => {
  it('waits longer for reports, the configuration and actions', () => {
    expect(requestTimeout('/api/v1/hosts?limit=100').ms).toBe(READ_TIMEOUT_MS);
    expect(requestTimeout('/api/v1/reports/availability?period=month').ms).toBe(LONG_TIMEOUT_MS);
    expect(requestTimeout('/api/v1/history?type=state').ms).toBe(LONG_TIMEOUT_MS);
    expect(requestTimeout('/api/v1/config').ms).toBe(LONG_TIMEOUT_MS);
    expect(requestTimeout('/api/v1/commands/acknowledge', 'post').ms).toBe(LONG_TIMEOUT_MS);
  });

  it('says that an action may have been carried out', () => {
    expect(show(requestTimeout('/api/v1/hosts').message)).not.toContain('carried out');
    expect(show(requestTimeout('/api/v1/hosts', 'POST').message)).toContain('may have been carried out');
  });
});

describe('shouldRetryRead', () => {
  it('tries once more after a failure of the network or of the server only', () => {
    expect(shouldRetryRead(0, new TypeError('Failed to fetch'))).toBe(true);
    expect(shouldRetryRead(0, new ApiError(500, 'internal'))).toBe(true);
    expect(shouldRetryRead(1, new ApiError(500, 'internal'))).toBe(false);
    expect(shouldRetryRead(0, new ApiError(403, 'forbidden'))).toBe(false);
    const timeout = { status: 0, detail: 'no answer', code: 'request_timeout' };
    expect(shouldRetryRead(0, new ApiError(0, 'no answer', undefined, timeout))).toBe(false);
  });
});

describe('a server that never answers', () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  const hang = (init?: RequestInit) =>
    new Promise<never>((_resolve, reject) => {
      init?.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')));
    });

  const outcome = async (ms: number): Promise<unknown> => {
    const settled = api.topology().catch((err: unknown) => err);
    await vi.advanceTimersByTimeAsync(ms);
    return settled;
  };

  it('fails the request instead of waiting forever', async () => {
    vi.stubGlobal('fetch', vi.fn((_path: string, init?: RequestInit) => hang(init)));
    const err = await outcome(READ_TIMEOUT_MS);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 0, code: 'request_timeout' });
  });

  it('also covers an answer cut in the middle of its body', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn((_path: string, init?: RequestInit) => {
        const resp = new Response('{}', { status: 200 });
        vi.spyOn(resp, 'json').mockImplementation(() => hang(init));
        return Promise.resolve(resp);
      }),
    );
    expect(await outcome(READ_TIMEOUT_MS)).toMatchObject({ code: 'request_timeout' });
  });

  it('keeps the error of the network', async () => {
    vi.stubGlobal('fetch', vi.fn(() => Promise.reject(new TypeError('Failed to fetch'))));
    expect(await outcome(0)).toBeInstanceOf(TypeError);
    expect(vi.getTimerCount()).toBe(0);
  });
});
