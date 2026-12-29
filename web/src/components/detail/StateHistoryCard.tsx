// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { StateHistoryEntry } from '../../api/types';
import { StateBadge, StateTypePill } from '../StateBadge';

interface Props {
  title: string;
  emptyLabel: string;
  history: StateHistoryEntry[];
  maxHeightClass?: string;
}

export const StateHistoryCard: React.FC<Props> = ({
  title,
  emptyLabel,
  history,
  maxHeightClass = 'max-h-64',
}) => (
  <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
    <h2 className="text-base font-semibold">{title}</h2>
    <div className={`space-y-2 ${maxHeightClass} overflow-y-auto`}>
      {history.length === 0 ? (
        <div className="text-xs text-slate-500">{emptyLabel}</div>
      ) : (
        history.map((e) => (
          <div
            key={e.id}
            className="flex items-center justify-between gap-3 rounded-lg bg-slate-100 dark:bg-slate-950/60 px-3 py-2 text-xs"
          >
            <div className="flex items-center gap-2 min-w-0">
              <StateBadge state={e.state} />
              <StateTypePill stateType={e.state_type} />
              <span className="truncate font-mono text-slate-700 dark:text-slate-300">
                {e.output}
              </span>
            </div>
            <span className="font-mono text-[10px] text-slate-500 tabular-nums shrink-0">
              {new Date(e.occurred_at).toLocaleTimeString()}
            </span>
          </div>
        ))
      )}
    </div>
  </div>
);
