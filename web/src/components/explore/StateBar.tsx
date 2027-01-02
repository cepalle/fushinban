// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { ExploreNode } from '../../api/explore';
import { formatCount } from '../../utils/numberFormat';
import { t } from '../../i18n/i18n';
import { TONE_STYLES, barWidths, toneCounts } from './tone';

/** How the objects of a group are doing, as one bar: the worst on the left. */
export const StateBar: React.FC<{ node: ExploreNode; className?: string }> = ({ node, className = 'h-2' }) => {
  const parts = toneCounts(node);
  const widths = barWidths(parts);
  const text = parts.map(({ tone, count }) => `${t(TONE_STYLES[tone].label)}: ${formatCount(count)}`).join(' · ');
  return (
    <div role="img" aria-label={text} title={text} className={`flex w-full gap-0.5 overflow-hidden rounded ${className}`}>
      {parts.map(({ tone }, i) => (
        <span key={tone} className={`h-full rounded-[2px] ${TONE_STYLES[tone].fill}`} style={{ width: `${widths[i] ?? 0}%` }} />
      ))}
    </div>
  );
};
