// SPDX-License-Identifier: AGPL-3.0-or-later

import { z } from 'zod';
import type {
  PerfdataBatchSeries,
  PerfdataBatchTarget,
  PortalWidgetConfig,
  PortalWidgetType,
  SavedView,
  WeatherGroupBy,
} from '../../api/enterprise';
import { WeatherGroupBySchema } from '../../api/schemas';
import { assertNever } from '../../utils/assertNever';
import { finiteMinMax } from '../../utils/chartGeometry';

export const SERIES_COLORS: readonly string[] = [
  '#0ea5e9',
  '#10b981',
  '#f59e0b',
  '#f43f5e',
  '#8b5cf6',
  '#14b8a6',
];

export const PortalWidgetTypeSchema = z.enum([
  'counters',
  'weather',
  'problems',
  'events',
  'multi_perfdata',
  'sla_summary',
  'markdown_note',
]);

// Compile-time guard keeping Zod enum strictly aligned with PortalWidgetType.
type _AssertWidgetTypeExact =
  z.output<typeof PortalWidgetTypeSchema> extends PortalWidgetType
    ? PortalWidgetType extends z.output<typeof PortalWidgetTypeSchema>
      ? true
      : never
    : never;
export type PortalWidgetTypeSchemaVerified = _AssertWidgetTypeExact;

export interface WidgetCatalogEntry {
  readonly type: PortalWidgetType;
  readonly label: string;
  readonly defaultTitle: string;
  readonly defaultSpan: 1 | 2;
  readonly defaultConfig: Readonly<Record<string, unknown>>;
}

export const WIDGET_CATALOG: readonly WidgetCatalogEntry[] = [
  {
    type: 'counters',
    label: 'Overview KPIs',
    defaultTitle: 'Infrastructure Overview',
    defaultSpan: 2,
    defaultConfig: {},
  },
  {
    type: 'weather',
    label: 'Service Weather',
    defaultTitle: 'Service Weather',
    defaultSpan: 1,
    defaultConfig: { group_by: 'realm' },
  },
  {
    type: 'problems',
    label: 'Root Problems',
    defaultTitle: 'Active Root Problems',
    defaultSpan: 1,
    defaultConfig: { limit: 8 },
  },
  {
    type: 'events',
    label: 'Event Console',
    defaultTitle: 'Event Stream',
    defaultSpan: 1,
    defaultConfig: { limit: 10, unhandled: false },
  },
  {
    type: 'multi_perfdata',
    label: 'Multi-Object Chart',
    defaultTitle: 'Comparative Performance',
    defaultSpan: 2,
    defaultConfig: { from: '1h', targets: '' },
  },
  {
    type: 'sla_summary',
    label: 'SLA Compliance',
    defaultTitle: 'SLA Compliance',
    defaultSpan: 1,
    defaultConfig: { window: '' },
  },
  {
    type: 'markdown_note',
    label: 'Team Runbook / Note',
    defaultTitle: 'Shift Handoff & Runbook',
    defaultSpan: 1,
    defaultConfig: {
      text: '- On-call escalation: check Root Problems first.\n- Review SLA error budget weekly.',
    },
  },
];

export function getWidgetCatalogEntry(type: PortalWidgetType): WidgetCatalogEntry {
  switch (type) {
    case 'counters':
      return {
        type: 'counters',
        label: 'Overview KPIs',
        defaultTitle: 'Infrastructure Overview',
        defaultSpan: 2,
        defaultConfig: {},
      };
    case 'weather':
      return {
        type: 'weather',
        label: 'Service Weather',
        defaultTitle: 'Service Weather',
        defaultSpan: 1,
        defaultConfig: { group_by: 'realm' },
      };
    case 'problems':
      return {
        type: 'problems',
        label: 'Root Problems',
        defaultTitle: 'Active Root Problems',
        defaultSpan: 1,
        defaultConfig: { limit: 8 },
      };
    case 'events':
      return {
        type: 'events',
        label: 'Event Console',
        defaultTitle: 'Event Stream',
        defaultSpan: 1,
        defaultConfig: { limit: 10, unhandled: false },
      };
    case 'multi_perfdata':
      return {
        type: 'multi_perfdata',
        label: 'Multi-Object Chart',
        defaultTitle: 'Comparative Performance',
        defaultSpan: 2,
        defaultConfig: { from: '1h', targets: '' },
      };
    case 'sla_summary':
      return {
        type: 'sla_summary',
        label: 'SLA Compliance',
        defaultTitle: 'SLA Compliance',
        defaultSpan: 1,
        defaultConfig: { window: '' },
      };
    case 'markdown_note':
      return {
        type: 'markdown_note',
        label: 'Team Runbook / Note',
        defaultTitle: 'Shift Handoff & Runbook',
        defaultSpan: 1,
        defaultConfig: {
          text: '- On-call escalation: check Root Problems first.\n- Review SLA error budget weekly.',
        },
      };
    default:
      return assertNever(type, 'portalWidgets getWidgetCatalogEntry');
  }
}

export function isPortalWidgetType(raw: unknown): raw is PortalWidgetType {
  return PortalWidgetTypeSchema.safeParse(raw).success;
}

export function parsePortalWidgetType(
  raw: unknown,
  fallback: PortalWidgetType = 'counters',
): PortalWidgetType {
  const parsed = PortalWidgetTypeSchema.safeParse(raw);
  return parsed.success ? parsed.data : fallback;
}

export function parseWeatherGroupBy(raw: unknown): WeatherGroupBy {
  const parsed = WeatherGroupBySchema.safeParse(raw);
  return parsed.success ? parsed.data : 'realm';
}

const RawPortalWidgetSchema = z.looseObject({
  id: z.string().optional().catch(undefined),
  type: PortalWidgetTypeSchema,
  title: z.string().optional().catch(undefined),
  span: z.union([z.literal(1), z.literal(2)]).optional().catch(undefined),
  config: z.record(z.string(), z.unknown()).optional().catch(undefined),
});

function defaultPortalWidgets(): PortalWidgetConfig[] {
  return [
    { id: 'w-counters', type: 'counters', title: 'Infrastructure Overview', span: 2, config: {} },
    { id: 'w-weather', type: 'weather', title: 'Service Weather', span: 1, config: { group_by: 'realm' } },
    { id: 'w-problems', type: 'problems', title: 'Active Root Problems', span: 1, config: { limit: 8 } },
  ];
}

export function extractWidgets(view: SavedView): PortalWidgetConfig[] {
  const raw = view.layout.widgets;
  if (!Array.isArray(raw) || raw.length === 0) {
    return defaultPortalWidgets();
  }

  const widgets: PortalWidgetConfig[] = [];
  for (let i = 0; i < raw.length; i += 1) {
    const parsed = RawPortalWidgetSchema.safeParse(raw[i]);
    if (!parsed.success) continue;
    const item = parsed.data;
    widgets.push({
      id: item.id && item.id.length > 0 ? item.id : `w-${i + 1}`,
      type: item.type,
      title: item.title && item.title.length > 0 ? item.title : 'Widget',
      span: item.span === 2 ? 2 : 1,
      config: item.config ? { ...item.config } : {},
    });
  }

  return widgets.length > 0 ? widgets : defaultPortalWidgets();
}

const BatchTargetObjectSchema = z.looseObject({
  host: z.string(),
  service: z.string().optional().catch(undefined),
  metric: z.string().optional().catch(undefined),
  label: z.string().optional().catch(undefined),
});

export function formatBatchTargetsInput(raw: unknown): string {
  if (typeof raw === 'string') return raw;
  if (!Array.isArray(raw)) return '';

  const lines: string[] = [];
  for (const item of raw) {
    if (typeof item === 'string') {
      const trimmed = item.trim();
      if (trimmed) lines.push(trimmed);
      continue;
    }
    const parsed = BatchTargetObjectSchema.safeParse(item);
    if (!parsed.success) continue;
    const host = parsed.data.host.trim();
    if (!host) continue;
    const service = parsed.data.service?.trim() ?? '';
    const metric = parsed.data.metric?.trim() ?? '';
    if (metric) {
      lines.push(`${host}/${service}/${metric}`);
    } else if (service) {
      lines.push(`${host}/${service}`);
    } else {
      lines.push(host);
    }
  }
  return lines.join('\n');
}

export function parseBatchTargets(raw: unknown): PerfdataBatchTarget[] {
  if (Array.isArray(raw)) {
    const out: PerfdataBatchTarget[] = [];
    for (const item of raw) {
      if (typeof item === 'string') {
        out.push(...parseBatchTargets(item));
        continue;
      }
      const parsed = BatchTargetObjectSchema.safeParse(item);
      if (!parsed.success) continue;
      const host = parsed.data.host.trim();
      if (!host) continue;
      const service = parsed.data.service?.trim();
      const metric = parsed.data.metric?.trim();
      const label = parsed.data.label?.trim();
      out.push({
        host,
        service: service || undefined,
        metric: metric || undefined,
        label: label || undefined,
      });
    }
    return out;
  }

  if (typeof raw === 'string') {
    return raw
      .split(/\r?\n|,/)
      .map((line) => line.trim())
      .filter(Boolean)
      .map((line) => {
        const [host = '', service = '', metric = ''] = line.split('/').map((s) => s.trim());
        return { host, service: service || undefined, metric: metric || undefined };
      })
      .filter((t) => t.host.length > 0);
  }

  return [];
}

export interface MultiSeriesPolyline {
  readonly key: string;
  readonly label: string;
  readonly color: string;
  readonly points: string;
}

export interface MultiSeriesGeometry {
  readonly minTime: number;
  readonly maxTime: number;
  readonly minValue: number;
  readonly maxValue: number;
  readonly polylines: readonly MultiSeriesPolyline[];
}

export function computeMultiSeriesGeometry(
  series: readonly PerfdataBatchSeries[],
): MultiSeriesGeometry | null {
  const parsedSeries: Array<{
    readonly series: PerfdataBatchSeries;
    readonly color: string;
    readonly times: number[];
    readonly values: number[];
  }> = [];
  const allTimes: number[] = [];
  const allValues: number[] = [];

  for (let idx = 0; idx < series.length; idx += 1) {
    const s = series[idx];
    if (!s) continue;
    const times: number[] = [];
    const values: number[] = [];
    for (const p of s.points) {
      const t = Date.parse(p.time);
      const v = p.value;
      if (!Number.isFinite(t) || !Number.isFinite(v)) continue;
      times.push(t);
      values.push(v);
      allTimes.push(t);
      allValues.push(v);
    }
    if (times.length === 0) continue;
    parsedSeries.push({
      series: s,
      color: SERIES_COLORS[idx % SERIES_COLORS.length] ?? '#0ea5e9',
      times,
      values,
    });
  }

  const timeBounds = finiteMinMax(allTimes);
  const valueBounds = finiteMinMax(allValues);
  if (timeBounds === null || valueBounds === null) {
    return null;
  }

  const { min: minTime, max: maxTime } = timeBounds;
  const { min: minValue, max: maxValue } = valueBounds;
  const spanTime = Math.max(1, maxTime - minTime);
  const spanValue = Math.max(1e-6, maxValue - minValue);

  const polylines: MultiSeriesPolyline[] = parsedSeries.map(({ series: s, color, times, values }) => {
    const coords = new Array<string>(times.length);
    for (let i = 0; i < times.length; i += 1) {
      const t = times[i] ?? minTime;
      const v = values[i] ?? minValue;
      const x = 10 + ((t - minTime) / spanTime) * 400;
      const y = 118 - ((v - minValue) / spanValue) * 104;
      coords[i] = `${x.toFixed(1)},${y.toFixed(1)}`;
    }
    return {
      key: `${s.host}/${s.service ?? ''}/${s.metric}`,
      label: s.label,
      color,
      points: coords.join(' '),
    };
  });

  return {
    minTime,
    maxTime,
    minValue,
    maxValue,
    polylines,
  };
}
