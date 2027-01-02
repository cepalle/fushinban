// SPDX-License-Identifier: AGPL-3.0-or-later

import type { ExploreNode } from '../../api/explore';
import { t } from '../../i18n/i18n';
import { impactCount, problemCount, toHandleCount } from '../../utils/numberFormat';
import { TONE_STYLES, nodeTone } from './tone';

/** What an element of a level has to say in two words: how much there is to do in it. */
export function nodeHeadline(node: ExploreNode): string {
  if (node.unhandled > 0) return toHandleCount(node.unhandled);
  if (node.impacts > 0) return impactCount(node.impacts);
  if (node.handled_problems > 0) return problemCount(node.handled_problems);
  const tone = nodeTone(node);
  return tone === 'ok' ? t('All well') : t(TONE_STYLES[tone].label);
}

/** The sizes of the squares of a mosaic. */
export const CELL_SIZES = {
  small: 'h-4 w-4 text-[9px]',
  medium: 'h-6 w-6 text-xs',
  large: 'h-9 w-9 text-sm',
} as const;
export type CellSize = keyof typeof CELL_SIZES;

/** Squares as large as the room allows: the fewer there are, the easier to click. */
export function cellSizeFor(count: number): CellSize {
  if (count > 250) return 'small';
  return count > 80 ? 'medium' : 'large';
}
