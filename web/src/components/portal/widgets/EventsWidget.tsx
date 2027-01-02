// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo } from 'react';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { enterpriseApi } from '../../../api/enterprise';
import { queryKeys } from '../../../api/queryKeys';
import { useFallbackRefetchInterval } from '../../../api/sse';
import { useNow } from '../../../hooks/useNow';
import { t } from '../../../i18n/i18n';
import { formatNagiosDate, useDateFormat } from '../../../utils/dateFormat';
import { objectLabel } from '../../../utils/objectLink';
import { relativeTimeLabel } from '../../../utils/relativeTime';
import { InspectLink } from '../../inspector/InspectLink';
import { inspectObject } from '../../inspector/inspectTarget';
import { QueryStateGuard } from '../../QueryStateGuard';
import { StateBadge } from '../../StateBadge';
import { eventsConfig } from '../portalWidgets';
import { resolveWidgetRefetch, type WidgetProps } from './widgetProps';

const EventTime: React.FC<{ readonly value: string }> = ({ value }) => {
  const now = useNow();
  const [dateFormat] = useDateFormat();
  return (
    <time
      dateTime={value}
      title={formatNagiosDate(value, dateFormat)}
      className="shrink-0 whitespace-nowrap font-mono text-[11px] tabular-nums text-slate-600 dark:text-slate-400"
    >
      {relativeTimeLabel(value, now)}
    </time>
  );
};

/** What happened lately, each line opening the object it is about. */
export const EventsWidget: React.FC<WidgetProps> = ({
  config,
  selection,
  refetchInterval: refreshOverride,
  paused = false,
}) => {
  const { kind, state, q, unhandled, limit } = eventsConfig(config);
  const fallbackInterval = useFallbackRefetchInterval(15_000);
  const params = {
    limit,
    selection,
    unhandled: unhandled || undefined,
    kind: kind || undefined,
    state: state || undefined,
    q: q || undefined,
  };
  const query = useQuery({
    queryKey: [...queryKeys.portalEvents, params],
    queryFn: () => enterpriseApi.events(params),
    placeholderData: keepPreviousData,
    refetchInterval: resolveWidgetRefetch(refreshOverride, fallbackInterval),
    refetchOnWindowFocus: !paused,
    refetchOnReconnect: !paused,
  });
  // The console puts every open problem first, however old: here, only time counts.
  const rawEvents = query.data?.events;
  const events = useMemo(() => {
    if (!rawEvents || rawEvents.length === 0) return [];
    return [...rawEvents]
      .sort((a, b) => Date.parse(b.occurred_at) - Date.parse(a.occurred_at))
      .slice(0, limit);
  }, [rawEvents, limit]);

  return (
    <QueryStateGuard
      compact
      isLoading={query.isLoading}
      isError={query.isError}
      error={query.error}
      hasData={query.data !== undefined}
      loadingLabel={t('Loading events…')}
      title={t('Unable to load recent events')}
      onRetry={() => void query.refetch()}
    >
      {events.length === 0 ? (
        <p className="text-xs text-slate-600 dark:text-slate-400">{t('No recent events.')}</p>
      ) : (
        <ul className="-mx-2">
          {events.map((event) => (
            <li key={event.id}>
              <InspectLink
                target={inspectObject(event.host_name, event.service_desc)}
                className="group flex items-center gap-2.5 rounded-lg px-2 py-1.5 hover:bg-slate-100 aria-[current]:bg-sky-500/10 dark:hover:bg-slate-800/70"
              >
                <StateBadge state={event.state} className="w-[5.75rem] shrink-0 justify-center" />
                <span className="min-w-0 flex-1">
                  <span className="block truncate font-mono text-xs font-semibold text-sky-700 group-hover:underline dark:text-sky-400">
                    {objectLabel(event.host_name, event.service_desc)}
                  </span>
                  <span className="block truncate text-[11px] text-slate-600 dark:text-slate-400" title={event.message}>
                    {event.message}
                  </span>
                </span>
                <EventTime value={event.occurred_at} />
              </InspectLink>
            </li>
          ))}
        </ul>
      )}
    </QueryStateGuard>
  );
};
