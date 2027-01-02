// SPDX-License-Identifier: AGPL-3.0-or-later

import { useCallback } from 'react';
import { useLocation, useNavigate, type Location } from 'react-router-dom';
import { INSPECT_PARAM, parseTarget, searchWithTarget, type InspectTarget } from './inspectTarget';

/** Opens the side panel on something, and closes it. The page underneath stays where it is. */
export function useInspector(): {
  readonly target: InspectTarget | null;
  readonly inspect: (target: InspectTarget) => void;
  readonly close: () => void;
} {
  const location: Location<unknown> = useLocation();
  const { search, pathname, state } = location;
  const navigate = useNavigate();
  const inspect = useCallback(
    (target: InspectTarget) => {
      void navigate({ pathname, search: searchWithTarget(search, target) }, { state });
    },
    [navigate, pathname, search, state],
  );
  const close = useCallback(() => {
    void navigate({ pathname, search: searchWithTarget(search, null) }, { state });
  }, [navigate, pathname, search, state]);
  return { target: parseTarget(new URLSearchParams(search).get(INSPECT_PARAM)), inspect, close };
}
