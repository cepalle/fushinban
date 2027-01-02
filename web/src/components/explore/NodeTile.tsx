// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { PanelRightOpen } from 'lucide-react';
import { Link, type To } from 'react-router-dom';
import type { ExploreLevel, ExploreNode } from '../../api/explore';
import type { Selection } from '../../explore/selection';
import { nodeLabel, nodeTarget } from '../../explore/targets';
import { t } from '../../i18n/i18n';
import {
  formatHealth,
  hostCount,
  impactCount,
  serviceCount,
} from '../../utils/numberFormat';
import { InspectLink } from '../inspector/InspectLink';
import { nodeHeadline } from './nodeText';
import { StateBar } from './StateBar';
import { ToneMark } from './ToneMark';
import { TONE_STYLES, nodeTone } from './tone';

/**
 * One element of a level as a card. A group is entered by clicking it; its button opens the side
 * panel instead. A host or a service has nothing to enter: the whole card opens the panel.
 */
export const NodeTile: React.FC<{
  node: ExploreNode;
  level: ExploreLevel;
  selection: Selection;
  /** Where a click on a group leads. */
  to?: To;
  /** Highlighted by Explorer j/k keyboard navigation. */
  active?: boolean;
}> = ({ node, level, selection, to, active = false }) => {
  const tone = nodeTone(node);
  const label = nodeLabel(level, node, selection);
  const target = nodeTarget(selection, level, node);
  const cover = 'truncate after:absolute after:inset-0 after:rounded-xl hover:underline';
  return (
    <div
      data-explorer-active={active ? 'true' : undefined}
      className={`relative rounded-xl border bg-white p-3.5 transition-colors hover:bg-slate-50 has-[[aria-current]]:ring-2 has-[[aria-current]]:ring-sky-500 dark:bg-slate-900/70 dark:hover:bg-slate-900 ${
        active ? 'ring-2 ring-sky-500 ring-offset-1 dark:ring-offset-slate-950' : ''
      } ${TONE_STYLES[tone].border}`}
    >
      <div className="flex items-center gap-2">
        <ToneMark tone={tone} />
        <h3 className="flex min-w-0 flex-1 text-sm font-semibold">
          {to ? (
            <Link to={to} className={cover}>
              {label}
            </Link>
          ) : (
            <InspectLink target={target} className={cover}>
              {label}
            </InspectLink>
          )}
        </h3>
        {to && (
          <InspectLink
            target={target}
            aria-label={t('Details of {name}', { name: label })}
            title={t('Details')}
            className="relative z-10 -m-1 rounded p-1 text-slate-600 hover:bg-slate-200 dark:text-slate-400 dark:hover:bg-slate-800"
          >
            <PanelRightOpen className="h-4 w-4" aria-hidden="true" />
          </InspectLink>
        )}
      </div>
      <p className={`mt-2 text-base font-bold tabular-nums ${TONE_STYLES[tone].text}`}>{nodeHeadline(node)}</p>
      {node.object?.output && level !== 'check' ? (
        <p className="truncate font-mono text-[11px] text-slate-600 dark:text-slate-400" title={node.object.output}>
          {node.object.output}
        </p>
      ) : (
        <p className="truncate text-[11px] tabular-nums text-slate-600 dark:text-slate-400">
          {[
            t('{percent} healthy', { percent: formatHealth(node.health_pct) }),
            node.unhandled > 0 && node.impacts > 0 && impactCount(node.impacts),
          ]
            .filter(Boolean)
            .join(' · ')}
        </p>
      )}
      {level !== 'service' && (
        <>
          <StateBar node={node} className="mt-2.5 h-2" />
          <p className="mt-1.5 truncate text-[11px] tabular-nums text-slate-600 dark:text-slate-400">
            {[
              level !== 'host' && node.hosts_total > 0 && hostCount(node.hosts_total),
              node.services_total > 0 && serviceCount(node.services_total),
            ]
              .filter(Boolean)
              .join(' · ')}
          </p>
        </>
      )}
    </div>
  );
};
