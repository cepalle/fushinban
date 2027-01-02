// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Link, useLocation, type Location } from 'react-router-dom';
import { INSPECT_PARAM, parseTarget, sameTarget, searchWithTarget, type InspectTarget } from './inspectTarget';

interface Props extends Omit<React.ComponentPropsWithoutRef<typeof Link>, 'to' | 'state' | 'target'> {
  readonly target: InspectTarget;
}

/**
 * A link that opens the side panel. It is a plain link: it opens in another tab, and can be
 * copied. The one the panel shows is marked as the current one.
 */
export const InspectLink: React.FC<Props> = ({ target, ...rest }) => {
  const location: Location<unknown> = useLocation();
  const { search, state } = location;
  const current = parseTarget(new URLSearchParams(search).get(INSPECT_PARAM));
  return (
    <Link
      {...rest}
      to={{ search: searchWithTarget(search, target) }}
      state={state}
      preventScrollReset
      aria-current={sameTarget(current, target) ? 'true' : undefined}
    />
  );
};
