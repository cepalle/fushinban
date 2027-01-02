// SPDX-License-Identifier: AGPL-3.0-or-later

import type { Selection } from '../../../explore/selection';
import type { DashboardWidget, TimeRange } from '../portalWidgets';

/** What every element of a dashboard is given to draw itself. */
export interface WidgetProps {
  readonly config: DashboardWidget['config'];
  /** The part of the installation it is about, the dashboard and its reader included. */
  readonly selection: Selection;
  /** The period the dashboard is looked at. */
  readonly range: TimeRange;
}
