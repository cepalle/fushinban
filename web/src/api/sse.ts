// SPDX-License-Identifier: AGPL-3.0-or-later

import { useEffect, useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { getStoredToken } from './client';
import type { StreamEvent } from './types';

export type StreamStatus = 'connecting' | 'live' | 'reconnecting';

export function useLiveStream(enabled: boolean) {
  const queryClient = useQueryClient();
  const [status, setStatus] = useState<StreamStatus>('connecting');
  const [events, setEvents] = useState<StreamEvent[]>([]);

  useEffect(() => {
    if (!enabled) return;
    const token = getStoredToken();
    if (!token) return;

    let closed = false;
    let source: EventSource | null = null;
    let timer: number | undefined;
    let lastInvalidate = 0;

    const scheduleInvalidate = () => {
      const now = Date.now();
      if (now - lastInvalidate < 800) return;
      lastInvalidate = now;
      void queryClient.invalidateQueries({ queryKey: ['overview'] });
      void queryClient.invalidateQueries({ queryKey: ['problems'] });
      void queryClient.invalidateQueries({ queryKey: ['hosts'] });
      void queryClient.invalidateQueries({ queryKey: ['services'] });
      void queryClient.invalidateQueries({ queryKey: ['impact-graph'] });
    };

    const connect = () => {
      if (closed) return;
      source = new EventSource(`/api/v1/stream?token=${encodeURIComponent(token)}`);
      source.addEventListener('connected', () => {
        setStatus('live');
      });
      source.addEventListener('update', (ev) => {
        setStatus('live');
        try {
          const parsed = JSON.parse((ev as MessageEvent<string>).data) as StreamEvent;
          if (parsed.type !== 'perfdata') {
            setEvents((prev) => [parsed, ...prev].slice(0, 40));
          }
          scheduleInvalidate();
        } catch {
          // ignore malformed event frame
        }
      });
      source.onerror = () => {
        setStatus('reconnecting');
        source?.close();
        timer = window.setTimeout(connect, 2500);
      };
    };

    connect();
    return () => {
      closed = true;
      if (timer) window.clearTimeout(timer);
      source?.close();
    };
  }, [enabled, queryClient]);

  return { status, events };
}
