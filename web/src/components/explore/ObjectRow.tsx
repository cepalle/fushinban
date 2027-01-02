// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { ExploreObject } from '../../api/explore';
import { objectLabel } from '../../utils/objectLink';
import { InspectLink } from '../inspector/InspectLink';
import { inspectObject } from '../inspector/inspectTarget';
import { ObjectFlagPills, StateBadge } from '../StateBadge';
import { StateAge } from '../Timestamp';

export type RowObject = Pick<
  ExploreObject,
  'host_name' | 'service_desc' | 'state' | 'output' | 'acknowledged' | 'in_downtime' | 'flapping'
> & { readonly since?: string | null };

/** One host or service on a line, which opens its details in the side panel. */
export const ObjectRow: React.FC<{
  object: RowObject;
  /** Leaves the name of the host out, when everything around is about it. */
  withinHost?: boolean;
  showOutput?: boolean;
}> = ({ object, withinHost = false, showOutput = true }) => {
  const label =
    withinHost && object.service_desc ? object.service_desc : objectLabel(object.host_name, object.service_desc);
  return (
    <InspectLink
      target={inspectObject(object.host_name, object.service_desc)}
      className="group flex items-center gap-2.5 rounded-lg px-2 py-1.5 hover:bg-slate-100 aria-[current]:bg-sky-500/10 dark:hover:bg-slate-800/70"
    >
      <StateBadge state={object.state} className="w-[5.75rem] shrink-0 justify-center" />
      <span className="min-w-0 flex-1">
        <span className="flex items-center gap-1.5">
          <span className="truncate font-mono text-xs font-semibold text-sky-700 group-hover:underline dark:text-sky-400">
            {label}
          </span>
          <ObjectFlagPills
            acknowledged={object.acknowledged}
            inDowntime={object.in_downtime}
            flapping={object.flapping}
          />
        </span>
        {showOutput && object.output && (
          <span className="block truncate font-mono text-[11px] text-slate-600 dark:text-slate-400" title={object.output}>
            {object.output}
          </span>
        )}
      </span>
      <StateAge since={object.since} className="shrink-0" />
    </InspectLink>
  );
};
