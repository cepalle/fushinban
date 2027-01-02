// SPDX-License-Identifier: AGPL-3.0-or-later

import { useQuery } from '@tanstack/react-query';
import { exploreApi } from '../../api/explore';
import { AGGREGATE_REFRESH_MS, queryKeys } from '../../api/queryKeys';

/** Where the problem of an object comes from, kept up to date. */
export function useDiagnosis(host: string, service: string | undefined, enabled = true) {
  return useQuery({
    queryKey: [...queryKeys.diagnosis, host, service ?? ''],
    queryFn: () => exploreApi.diagnosis(host, service),
    enabled: enabled && host !== '',
    refetchInterval: AGGREGATE_REFRESH_MS,
  });
}
