// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { ExploreLevel, ExploreNode } from '../../api/explore';
import type { Selection } from '../../explore/selection';
import { nodeLabel, nodeTarget } from '../../explore/targets';
import { t } from '../../i18n/i18n';
import { hostCount, problemCount, serviceCount, toHandleCount } from '../../utils/numberFormat';
import { InspectLink } from '../inspector/InspectLink';
import { StateBar } from './StateBar';
import { ToneMark } from './ToneMark';
import { TONE_STYLES, nodeTone } from './tone';

/** One element of a level on a line: how it is doing, and what there is to handle in it. */
export const NodeRow: React.FC<{
  node: ExploreNode;
  level: ExploreLevel;
  selection: Selection;
}> = ({ node, level, selection }) => {
  const tone = nodeTone(node);
  const open = node.unhandled + node.handled_problems;
  return (
    <InspectLink
      target={nodeTarget(selection, level, node)}
      className="group flex items-center gap-2.5 rounded-lg px-2 py-1.5 hover:bg-slate-100 aria-[current]:bg-sky-500/10 dark:hover:bg-slate-800/70"
    >
      <ToneMark tone={tone} />
      <span className="min-w-0 flex-1">
        <span className="flex items-baseline justify-between gap-3 text-xs">
          <span className="truncate font-semibold text-sky-700 group-hover:underline dark:text-sky-400">
            {nodeLabel(level, node, selection)}
          </span>
          <span className={`shrink-0 font-semibold tabular-nums ${TONE_STYLES[tone].text}`}>
            {node.unhandled > 0 ? toHandleCount(node.unhandled) : open > 0 ? problemCount(open) : t('All well')}
          </span>
        </span>
        <StateBar node={node} className="mt-1 h-1.5" />
        <span className="mt-0.5 block text-[11px] tabular-nums text-slate-600 dark:text-slate-400">
          {[node.hosts_total > 0 && hostCount(node.hosts_total), node.services_total > 0 && serviceCount(node.services_total)]
            .filter(Boolean)
            .join(' · ')}
        </span>
      </span>
    </InspectLink>
  );
};
