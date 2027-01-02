// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { Link, type To } from 'react-router-dom';
import type { ExploreLevel, ExploreNode } from '../../api/explore';
import type { Selection } from '../../explore/selection';
import { nodeLabel, nodeTarget } from '../../explore/targets';
import { t } from '../../i18n/i18n';
import { InspectLink } from '../inspector/InspectLink';
import { CELL_SIZES, cellSizeFor, nodeHeadline, type CellSize } from './nodeText';
import { ToneMark } from './ToneMark';
import { TONES, TONE_STYLES, nodeTone, type Tone } from './tone';

/** The tones of a mosaic, with what each one means. */
export const ToneLegend: React.FC<{ tones: readonly Tone[] }> = ({ tones }) => (
  <ul className="flex flex-wrap gap-x-3 gap-y-1 text-[11px] text-slate-600 dark:text-slate-400">
    {tones.map((tone) => (
      <li key={tone} className="inline-flex items-center gap-1.5">
        <ToneMark tone={tone} className="h-3.5! w-3.5!" />
        {t(TONE_STYLES[tone].label)}
      </li>
    ))}
  </ul>
);

/** Each element of a level as one square, the worst first: hundreds of them at a glance. */
export const NodeMosaic: React.FC<{
  nodes: readonly ExploreNode[];
  level: ExploreLevel;
  selection: Selection;
  size?: CellSize;
  /** Where a click on a group leads; the side panel opens without it. */
  linkFor?: (node: ExploreNode) => To;
}> = ({ nodes, level, selection, size = cellSizeFor(nodes.length), linkFor }) => {
  const [pointed, setPointed] = useState<ExploreNode | null>(null);
  const shown = new Set(nodes.map(nodeTone));
  return (
    <div onMouseLeave={() => setPointed(null)}>
      <ul className="flex flex-wrap gap-0.5">
        {nodes.map((node) => {
          const tone = nodeTone(node);
          const { fill, sign } = TONE_STYLES[tone];
          const props = {
            'aria-label': `${nodeLabel(level, node, selection)}: ${nodeHeadline(node)}`,
            onMouseEnter: () => setPointed(node),
            onFocus: () => setPointed(node),
            className: `flex items-center justify-center rounded-[3px] font-bold leading-none hover:outline-2 hover:outline-offset-1 hover:outline-sky-500 aria-[current]:outline-2 aria-[current]:outline-offset-1 aria-[current]:outline-sky-500 ${CELL_SIZES[size]} ${fill}`,
          };
          return (
            <li key={node.key}>
              {linkFor ? (
                <Link to={linkFor(node)} {...props}>
                  {sign}
                </Link>
              ) : (
                <InspectLink target={nodeTarget(selection, level, node)} {...props}>
                  {sign}
                </InspectLink>
              )}
            </li>
          );
        })}
      </ul>
      <div className="mt-3 flex min-h-8 flex-wrap items-center justify-between gap-x-4 gap-y-1">
        <ToneLegend tones={TONES.filter((tone) => shown.has(tone))} />
        <p aria-hidden="true" className="min-w-0 truncate text-xs">
          {pointed ? (
            <>
              <span className="font-mono font-semibold">{nodeLabel(level, pointed, selection)}</span>{' '}
              <span className={TONE_STYLES[nodeTone(pointed)].text}>{nodeHeadline(pointed)}</span>{' '}
              <span className="font-mono text-[11px] text-slate-600 dark:text-slate-400">{pointed.object?.output}</span>
            </>
          ) : (
            <span className="text-slate-600 dark:text-slate-400">{t('Point at a square to see what it is.')}</span>
          )}
        </p>
      </div>
    </div>
  );
};
