// SPDX-License-Identifier: AGPL-3.0-or-later

import type { Selection } from '../../../explore/selection';
import { assertNever } from '../../../utils/assertNever';
import type { DashboardWidget, TimeRange } from '../portalWidgets';

export const REFRESH_CADENCES = ['live', '15s', '30s', '60s', 'paused'] as const;
export type RefreshCadence = (typeof REFRESH_CADENCES)[number];

export function isRefreshCadence(value: string): value is RefreshCadence {
  return (REFRESH_CADENCES as readonly string[]).includes(value);
}

/** Converts a dashboard refresh cadence into a React Query refetchInterval override. */
export function cadenceToRefetchInterval(cadence: RefreshCadence): number | false | undefined {
  switch (cadence) {
    case 'live':
      return undefined;
    case '15s':
      return 15_000;
    case '30s':
      return 30_000;
    case '60s':
      return 60_000;
    case 'paused':
      return false;
    default:
      return assertNever(cadence, 'RefreshCadence');
  }
}

export function resolveWidgetRefetch(
  override: number | false | undefined,
  fallback: number | false,
): number | false {
  return override !== undefined ? override : fallback;
}

/** What every element of a dashboard is given to draw itself. */
export interface WidgetProps {
  readonly config: DashboardWidget['config'];
  /** The part of the installation it is about, the dashboard and its reader included. */
  readonly selection: Selection;
  /** The period the dashboard is looked at. */
  readonly range: TimeRange;
  /** Optional dashboard-level refresh cadence override (`false` when paused, ms number when fixed). */
  readonly refetchInterval?: number | false;
  /** When true, freezes the widget on its current snapshot instead of refetching on SSE invalidations. */
  readonly paused?: boolean;
}
