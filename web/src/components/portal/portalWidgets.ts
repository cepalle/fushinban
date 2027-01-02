// SPDX-License-Identifier: AGPL-3.0-or-later

import { z } from 'zod';
import type { ExploreLevel } from '../../api/explore';
import type { SavedView } from '../../api/enterprise';
import { ExploreLevelSchema, ProblemGroupBySchema } from '../../api/schemas';
import { LEVEL_LABELS, cleanSelection, isEmptySelection, type Selection } from '../../explore/selection';
import { type Message, msg, t } from '../../i18n/i18n';
import { finiteMinMax } from '../../utils/chartGeometry';
import { objectLabel } from '../../utils/objectLink';
import { parseBatchTargets } from './measureSeries';

/** A dashboard is laid out on columns: an element takes as many as its author wants. */
export const GRID_COLUMNS = 12;
export const MIN_WIDTH = 2;
/** Heights are counted in steps of this many pixels; 0 is as tall as what is in it. */
export const HEIGHT_STEP = 80;
export const MAX_HEIGHT = 12;

export const TIME_RANGES = ['1h', '6h', '24h', '7d', '30d'] as const;
export type TimeRange = (typeof TIME_RANGES)[number];
const DEFAULT_RANGE: TimeRange = '6h';

export const WIDGET_TYPES = [
  'status',
  'problems',
  'multi_perfdata',
  'events',
  'sla_summary',
  'markdown_note',
] as const;
export type WidgetType = (typeof WIDGET_TYPES)[number];

/** One element of a dashboard. */
export interface DashboardWidget {
  readonly id: string;
  readonly type: WidgetType;
  /** What its author named it, or nothing: it is then named after what it shows. */
  readonly title: string;
  readonly width: number;
  readonly height: number;
  /** The part of the installation it keeps to, whatever the dashboard is about. */
  readonly scope?: Selection;
  readonly config: Readonly<Record<string, unknown>>;
}

export interface DashboardLayout {
  readonly scope: Selection;
  readonly range: TimeRange;
  readonly widgets: readonly DashboardWidget[];
}

/** How finely a status is drawn, from one look to every figure. */
export const STATUS_DETAILS = ['number', 'bar', 'mosaic', 'tiles', 'table'] as const;
export type StatusDetail = (typeof STATUS_DETAILS)[number];

export const DETAIL_LABELS: Readonly<Record<StatusDetail, Message>> = {
  number: msg('Figures'),
  bar: msg('Bar'),
  mosaic: msg('Squares'),
  tiles: msg('Cards'),
  table: msg('Lines'),
};

export const STATUS_FIGURES = [
  'unhandled',
  'handled',
  'impacts',
  'hosts_down',
  'services_trouble',
  'health',
] as const;
export type StatusFigure = (typeof STATUS_FIGURES)[number];

export const FIGURE_LABELS: Readonly<Record<StatusFigure, Message>> = {
  unhandled: msg('To handle'),
  handled: msg('Handled'),
  impacts: msg('Impacts'),
  hosts_down: msg('Hosts down'),
  services_trouble: msg('Services in trouble'),
  health: msg('Health'),
};

/** How many elements each detail shows when its author does not say. */
const STATUS_LIMITS: Readonly<Record<StatusDetail, number>> = {
  number: 1,
  bar: 1,
  mosaic: 500,
  tiles: 12,
  table: 10,
};
export const MAX_ELEMENTS = 500;

const limitField = z.number().int().min(1).max(MAX_ELEMENTS).optional().catch(undefined);

const StatusConfigSchema = z.object({
  detail: z.enum(STATUS_DETAILS).catch('tiles'),
  /** `auto` shows what comes right under the scope: it follows whoever narrows the dashboard. */
  level: z.union([z.literal('auto'), ExploreLevelSchema]).catch('auto'),
  show: z.enum(['all', 'problems', 'unhandled']).catch('all'),
  sort: z.enum(['severity', 'problems', 'size', 'name']).catch('severity'),
  limit: limitField,
  figures: z.array(z.enum(STATUS_FIGURES)).min(1).catch([...STATUS_FIGURES]),
});
export type StatusConfig = z.output<typeof StatusConfigSchema>;

export function statusConfig(raw: DashboardWidget['config']): StatusConfig & { readonly limit: number } {
  const config = StatusConfigSchema.parse(raw);
  return { ...config, limit: config.limit ?? STATUS_LIMITS[config.detail] };
}

const ProblemsConfigSchema = z.object({
  // One by one is what this element showed before problems could be grouped.
  group_by: z.union([z.literal('none'), ProblemGroupBySchema]).catch('none'),
  unhandled: z.boolean().catch(false),
  limit: limitField,
});
export type ProblemsConfig = z.output<typeof ProblemsConfigSchema>;

export function problemsConfig(raw: DashboardWidget['config']): ProblemsConfig & { readonly limit: number } {
  const config = ProblemsConfigSchema.parse(raw);
  return { ...config, limit: config.limit ?? 8 };
}

export const EVENT_KINDS = ['', 'problem', 'state_change', 'notification'] as const;

const EventsConfigSchema = z.object({
  kind: z.enum(EVENT_KINDS).catch(''),
  state: z.string().catch(''),
  q: z.string().catch(''),
  unhandled: z.boolean().catch(false),
  limit: limitField,
});
export type EventsConfig = z.output<typeof EventsConfigSchema>;

export function eventsConfig(raw: DashboardWidget['config']): EventsConfig & { readonly limit: number } {
  const config = EventsConfigSchema.parse(raw);
  return { ...config, limit: config.limit ?? 10 };
}

/** How finely measures are drawn: the last value, its recent past beside it, or the full curve. */
export const MEASURE_DISPLAYS = ['numbers', 'lines', 'chart'] as const;
export type MeasureDisplay = (typeof MEASURE_DISPLAYS)[number];

const MeasuresConfigSchema = z.object({
  display: z.enum(MEASURE_DISPLAYS).catch('chart'),
  /** Its own period; without one, that of the dashboard. */
  from: z.union([z.literal(''), z.enum(TIME_RANGES)]).catch(''),
  targets: z.unknown().optional(),
});
export type MeasuresConfig = z.output<typeof MeasuresConfigSchema>;

export function measuresConfig(raw: DashboardWidget['config']): MeasuresConfig {
  return MeasuresConfigSchema.parse(raw);
}

export const SLA_WINDOWS = ['', '24h', '7d', '30d', '90d'] as const;

const SlaConfigSchema = z.object({ window: z.string().catch(''), limit: limitField });

export function slaConfig(raw: DashboardWidget['config']): { readonly window: string; readonly limit: number } {
  const config = SlaConfigSchema.parse(raw);
  return { window: config.window, limit: config.limit ?? 4 };
}

interface CatalogEntry {
  readonly label: Message;
  readonly description: Message;
  readonly width: number;
  readonly config: Readonly<Record<string, unknown>>;
}

export const WIDGET_CATALOG: Readonly<Record<WidgetType, CatalogEntry>> = {
  status: {
    label: msg('Status'),
    description: msg('How a part of the installation is doing: one figure, a bar, squares, cards or lines.'),
    width: 6,
    config: { detail: 'tiles', level: 'auto' },
  },
  problems: {
    label: msg('Problems'),
    description: msg('What is wrong, grouped by symptom or one by one.'),
    width: 6,
    config: { group_by: 'symptom', limit: 8 },
  },
  multi_perfdata: {
    label: msg('Measures'),
    description: msg('Measures of any host or service: the last value, or its past as a curve.'),
    width: 6,
    config: { display: 'chart', targets: '' },
  },
  events: {
    label: msg('Events'),
    description: msg('The latest problems, state changes and notifications.'),
    width: 6,
    config: { kind: 'state_change', limit: 10 },
  },
  sla_summary: {
    label: msg('SLA Compliance'),
    description: msg('Which service levels are met, at risk or breached.'),
    width: 6,
    config: { limit: 4 },
  },
  markdown_note: {
    label: msg('Note'),
    description: msg('Instructions, contacts, links: whatever helps those who read the dashboard.'),
    width: 4,
    config: { text: '' },
  },
};

/** Titles given by earlier versions: nobody chose them, so that they are left to the element. */
const FORMER_TITLES = new Set([
  'Infrastructure Overview',
  'Service Weather',
  'Active Root Problems',
  'Event Stream',
  'Comparative Performance',
  'SLA Compliance',
  'Shift Handoff & Runbook',
]);

/** The name of an element: what its author wrote, or what it shows. */
export function widgetTitle(widget: Pick<DashboardWidget, 'type' | 'title' | 'config'>, level?: ExploreLevel): string {
  if (widget.title) return widget.title;
  if (widget.type === 'status') {
    const config = statusConfig(widget.config);
    if (config.detail === 'number' || config.detail === 'bar') return t('Overview');
    const shown = config.level === 'auto' ? level : config.level;
    return t(shown ? LEVEL_LABELS[shown] : WIDGET_CATALOG.status.label);
  }
  if (widget.type === 'multi_perfdata') {
    const [only, ...others] = parseBatchTargets(widget.config.targets);
    if (only && others.length === 0) {
      return [only.metric, objectLabel(only.host, only.service)].filter(Boolean).join(' · ');
    }
  }
  return t(WIDGET_CATALOG[widget.type].label);
}

function clamp(value: number, min: number, max: number): number {
  return Math.min(Math.max(Math.round(value), min), max);
}

export function clampWidth(width: number): number {
  return clamp(width, MIN_WIDTH, GRID_COLUMNS);
}

export function clampHeight(height: number): number {
  return clamp(height, 0, MAX_HEIGHT);
}

const RawWidgetSchema = z.looseObject({
  id: z.string().optional().catch(undefined),
  // `counters` and `weather` are the names of two former elements, now details of the status.
  type: z.enum([...WIDGET_TYPES, 'counters', 'weather']),
  title: z.string().optional().catch(undefined),
  /** One or two halves of the page, before there were columns. */
  span: z.number().optional().catch(undefined),
  width: z.number().optional().catch(undefined),
  height: z.number().optional().catch(undefined),
  scope: z.record(z.string(), z.unknown()).optional().catch(undefined),
  config: z.record(z.string(), z.unknown()).optional().catch(undefined),
});

/** Reads one element as it was saved by this version or an earlier one, or nothing. */
function readWidget(raw: unknown, index: number): DashboardWidget | null {
  const parsed = RawWidgetSchema.safeParse(raw);
  if (!parsed.success) return null;
  const { id, type, title = '', span, width, height, scope, config = {} } = parsed.data;
  const base = {
    id: id || `w-${index + 1}`,
    title: FORMER_TITLES.has(title) ? '' : title,
    width: clampWidth(width ?? (span === 2 ? GRID_COLUMNS : GRID_COLUMNS / 2)),
    height: clampHeight(height ?? 0),
    ...(scope && !isEmptySelection(cleanSelection(scope)) ? { scope: cleanSelection(scope) } : {}),
  };
  switch (type) {
    case 'counters':
      return { ...base, type: 'status', config: { ...config, detail: 'number' } };
    case 'weather': {
      const { group_by: level = 'realm', ...rest } = config;
      return { ...base, type: 'status', config: { ...rest, detail: 'tiles', level } };
    }
    case 'status':
    case 'problems':
    case 'events':
    case 'multi_perfdata':
    case 'sla_summary':
    case 'markdown_note':
      return { ...base, type, config };
  }
}

/** What a dashboard without any layout shows. */
const DEFAULT_WIDGETS: readonly DashboardWidget[] = [
  { id: 'w-1', type: 'status', title: '', width: 12, height: 0, config: { detail: 'number' } },
  { id: 'w-2', type: 'problems', title: '', width: 6, height: 0, config: { group_by: 'symptom', limit: 8 } },
  { id: 'w-3', type: 'status', title: '', width: 6, height: 0, config: { detail: 'tiles', level: 'auto' } },
];

function uniqueIds(widgets: readonly DashboardWidget[]): readonly DashboardWidget[] {
  const seen = new Set<string>();
  return widgets.map((widget) => {
    let { id } = widget;
    for (let n = 2; seen.has(id); n += 1) id = `${widget.id}-${n}`;
    seen.add(id);
    return id === widget.id ? widget : { ...widget, id };
  });
}

function readRange(raw: unknown): TimeRange {
  return TIME_RANGES.find((range) => range === raw) ?? DEFAULT_RANGE;
}

function asRecord(raw: unknown): Readonly<Record<string, unknown>> {
  const parsed = z.record(z.string(), z.unknown()).safeParse(raw);
  return parsed.success ? parsed.data : {};
}

/** The layout of a saved dashboard. What cannot be read in it is left out. */
export function readLayout(view: Pick<SavedView, 'layout' | 'filters'>): DashboardLayout {
  const { layout, filters } = view;
  const raw = Array.isArray(layout.widgets) ? layout.widgets : [];
  const widgets = raw.flatMap((item, i) => readWidget(item, i) ?? []);
  // A dashboard emptied on purpose stays empty; one that holds nothing readable does not.
  const isEmptied = layout.version === 2 && raw.length === 0;
  return {
    scope: cleanSelection(asRecord(layout.scope ?? filters)),
    range: readRange(layout.range),
    widgets: widgets.length > 0 || isEmptied ? uniqueIds(widgets) : DEFAULT_WIDGETS,
  };
}

/** The layout as it is saved. */
export function writeLayout({ scope, range, widgets }: DashboardLayout): Record<string, unknown> {
  return { version: 2, scope, range, widgets };
}

export type LayoutText =
  | { readonly ok: true; readonly layout: DashboardLayout }
  | { readonly ok: false; readonly reason: 'not_json' }
  | { readonly ok: false; readonly reason: 'no_widgets' }
  | { readonly ok: false; readonly reason: 'bad_widget'; readonly position: number };

/** Reads a layout someone wrote or pasted. Unlike a saved one, it says what is wrong in it. */
export function parseLayoutText(text: string): LayoutText {
  let raw: unknown;
  try {
    raw = JSON.parse(text);
  } catch {
    return { ok: false, reason: 'not_json' };
  }
  const { widgets, scope, range } = asRecord(raw);
  if (!Array.isArray(widgets)) return { ok: false, reason: 'no_widgets' };
  const read: DashboardWidget[] = [];
  for (const [i, item] of widgets.entries()) {
    const widget = readWidget(item, i);
    if (!widget) return { ok: false, reason: 'bad_widget', position: i + 1 };
    read.push(widget);
  }
  return {
    ok: true,
    layout: { scope: cleanSelection(asRecord(scope)), range: readRange(range), widgets: uniqueIds(read) },
  };
}

/** An identifier no element of the dashboard has. */
export function nextWidgetId(widgets: readonly DashboardWidget[]): string {
  const range = finiteMinMax(
    widgets.map(({ id }) => Number(/^w-(\d{1,9})/.exec(id)?.[1] ?? 0)),
  );
  return `w-${Math.max(0, range?.max ?? 0) + 1}`;
}

/** The scope someone looks at a dashboard with, as one value of the address. */
export function encodeScope(scope: Selection): string {
  return new URLSearchParams(Object.entries(cleanSelection({ ...scope }))).toString();
}

export function decodeScope(raw: string): Selection {
  return cleanSelection(Object.fromEntries(new URLSearchParams(raw)));
}
