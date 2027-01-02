// SPDX-License-Identifier: AGPL-3.0-or-later

import type { ExploreLevel } from '../../api/explore';
import { combineSelections, explorePath, problemsPath, selectionParams, type Selection } from '../../explore/selection';
import { buildQuery } from '../../api/client';
import { eventsConfig, measuresConfig, statusConfig, type DashboardLayout, type DashboardWidget, type TimeRange } from './portalWidgets';

/** What an element is about: its own scope comes on top of what the dashboard is looked at with. */
export function widgetSelection(widget: DashboardWidget, scope: Selection): Selection {
  return combineSelections(scope, widget.scope ?? {});
}

/** The period of an element: what its reader chose, then its own, then that of the dashboard. */
export function widgetRange(widget: DashboardWidget, layout: DashboardLayout, chosen: TimeRange | undefined): TimeRange {
  if (chosen) return chosen;
  const own = widget.type === 'multi_perfdata' ? measuresConfig(widget.config).from : '';
  return own || layout.range;
}

/** The page that holds all of what an element shows a part of. */
export function widgetPath(widget: DashboardWidget, selection: Selection, level: ExploreLevel): string | undefined {
  switch (widget.type) {
    case 'status': {
      const { detail, show } = statusConfig(widget.config);
      return detail === 'number' || detail === 'bar' ? explorePath(selection) : explorePath(selection, { level, show });
    }
    case 'problems':
      return problemsPath(selection);
    case 'events': {
      const { kind, state, q, unhandled } = eventsConfig(widget.config);
      const query = buildQuery({ ...selectionParams(selection), kind, state, q, unhandled: unhandled || undefined });
      return query ? `/events?${query}` : '/events';
    }
    case 'sla_summary':
      return '/reports';
    case 'multi_perfdata':
    case 'markdown_note':
      return undefined;
  }
}
