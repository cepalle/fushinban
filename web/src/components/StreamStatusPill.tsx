// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useStreamStatus, type StreamStatus } from '../api/sse';
import { type Message, msg, t } from '../i18n/i18n';

const STREAM_STATUS_LABELS: Readonly<Record<StreamStatus, Message>> = {
  connecting: msg('CONNECTING'),
  live: msg('LIVE SSE'),
  reconnecting: msg('RECONNECTING'),
  disconnected: msg('DISCONNECTED'),
  unauthorized: msg('SIGNED OUT'),
};

export const StreamStatusPill: React.FC<{
  readonly override?: StreamStatus;
  readonly testId?: string;
}> = ({ override, testId = 'stream-status-pill' }) => {
  const liveStatus = useStreamStatus();
  const status = override ?? liveStatus;
  const isLive = status === 'live';

  return (
    <span
      data-testid={testId}
      className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-[11px] font-mono font-semibold ${
        isLive
          ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-800 dark:text-emerald-400'
          : 'border-amber-500/30 bg-amber-500/10 text-amber-800 dark:text-amber-400'
      }`}
    >
      <span
        aria-hidden="true"
        className={`h-1.5 w-1.5 rounded-full ${isLive ? 'bg-emerald-500 animate-pulse' : 'bg-amber-400'}`}
      />
      {t(STREAM_STATUS_LABELS[status])}
    </span>
  );
};
