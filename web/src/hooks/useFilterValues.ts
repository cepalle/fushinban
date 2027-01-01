// SPDX-License-Identifier: AGPL-3.0-or-later

import { useQuery } from '@tanstack/react-query';
import { api } from '../api/client';
import { queryKeys } from '../api/queryKeys';

export interface FilterValues {
  readonly realms: readonly string[];
  readonly hostGroups: readonly string[];
  readonly serviceGroups: readonly string[];
}

const NONE: readonly string[] = [];

/** The names lists can be filtered by. They only help typing: without them, filters still work. */
export function useFilterValues(): FilterValues {
  const { data } = useQuery({
    queryKey: queryKeys.filterValues,
    queryFn: api.getFilterValues,
    staleTime: 5 * 60_000,
  });
  return {
    realms: data?.realms ?? NONE,
    hostGroups: data?.host_groups ?? NONE,
    serviceGroups: data?.service_groups ?? NONE,
  };
}
