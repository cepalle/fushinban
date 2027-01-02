// SPDX-License-Identifier: AGPL-3.0-or-later

import type { ExploreLevel } from '../../../api/explore';
import { resolveLevel } from '../../../explore/explorerState';
import type { Selection } from '../../../explore/selection';
import { useFilterValues } from '../../../hooks/useFilterValues';
import type { StatusConfig } from '../portalWidgets';

/** The level a status element shows: its own, or the one right under what is looked at. */
export function useStatusLevel(level: StatusConfig['level'], selection: Selection): ExploreLevel {
  const { realms } = useFilterValues();
  return level === 'auto' ? resolveLevel('', selection, realms.length !== 1) : level;
}
