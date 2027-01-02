// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Grid3x3, Hash, LayoutGrid, RectangleHorizontal, Rows3, type LucideIcon } from 'lucide-react';
import { EXPLORE_SHOWS, EXPLORE_SORTS, SHOW_LABELS, SORT_LABELS } from '../../explore/explorerState';
import { LEVEL_LABELS, levelsWithin } from '../../explore/selection';
import { type Message, msg, t } from '../../i18n/i18n';
import { assertNever } from '../../utils/assertNever';
import { GROUPING_LABELS, PROBLEM_GROUPINGS } from '../problems/problemFilters';
import { SegmentedControl } from '../SegmentedControl';
import { Field } from './Field';
import { INPUT } from './formStyles';
import { MeasurePicker } from './MeasurePicker';
import type { PortalBuilderMsg } from './portalBuilderMachine';
import {
  DETAIL_LABELS,
  EVENT_KINDS,
  FIGURE_LABELS,
  GRID_COLUMNS,
  MAX_ELEMENTS,
  MAX_HEIGHT,
  MEASURE_DISPLAYS,
  MIN_WIDTH,
  SLA_WINDOWS,
  STATUS_DETAILS,
  STATUS_FIGURES,
  TIME_RANGES,
  eventsConfig,
  measuresConfig,
  problemsConfig,
  slaConfig,
  statusConfig,
  widgetTitle,
  type DashboardWidget,
  type MeasureDisplay,
  type StatusDetail,
} from './portalWidgets';
import { ScopePicker } from './ScopePicker';

const DETAIL_ICONS: Readonly<Record<StatusDetail, LucideIcon>> = {
  number: Hash,
  bar: RectangleHorizontal,
  mosaic: Grid3x3,
  tiles: LayoutGrid,
  table: Rows3,
};

const DETAIL_HINTS: Readonly<Record<StatusDetail, Message>> = {
  number: msg('A few figures, readable from afar.'),
  bar: msg('One bar: which part is well and which is not.'),
  mosaic: msg('One square each: hundreds of them at a glance.'),
  tiles: msg('One card each, with what there is to handle.'),
  table: msg('One line each, with every figure.'),
};

const KIND_LABELS: Readonly<Record<(typeof EVENT_KINDS)[number], Message>> = {
  '': msg('All kinds'),
  problem: msg('Open problems'),
  state_change: msg('State changes'),
  notification: msg('Notifications'),
};
const MEASURE_LABELS: Readonly<Record<MeasureDisplay, Message>> = {
  numbers: msg('Last values'),
  lines: msg('Lines'),
  chart: msg('Curves'),
};

/** A list whose choices are the keys of their labels. */
function Choices<T extends string>({
  label,
  hint,
  value,
  options,
  onChange,
}: {
  readonly label: string;
  readonly hint?: string;
  readonly value: T;
  readonly options: readonly { readonly value: T; readonly label: string }[];
  readonly onChange: (value: T) => void;
}): React.ReactNode {
  return (
    <Field label={label} hint={hint}>
      <select
        value={value}
        onChange={(e) => {
          const next = options.find((option) => option.value === e.target.value);
          if (next) onChange(next.value);
        }}
        className={INPUT}
      >
        {options.map((option) => (
          <option key={option.value} value={option.value}>{option.label}</option>
        ))}
      </select>
    </Field>
  );
}

const Limit: React.FC<{ value: number; onChange: (limit: number) => void }> = ({ value, onChange }) => (
  <Field label={t('How many at most')}>
    <input
      type="number"
      min={1}
      max={MAX_ELEMENTS}
      value={value}
      onChange={(e) => {
        const limit = e.target.valueAsNumber;
        if (Number.isInteger(limit) && limit >= 1 && limit <= MAX_ELEMENTS) onChange(limit);
      }}
      className={INPUT}
    />
  </Field>
);

const Check: React.FC<{ label: string; checked: boolean; disabled?: boolean; onChange: (checked: boolean) => void }> = ({
  label,
  checked,
  disabled,
  onChange,
}) => (
  <label className="flex items-center gap-2 text-xs">
    <input type="checkbox" checked={checked} disabled={disabled} onChange={(e) => onChange(e.target.checked)} />
    {label}
  </label>
);

type Patch = (patch: Readonly<Record<string, unknown>>) => void;

const StatusSettings: React.FC<{ widget: DashboardWidget; patch: Patch }> = ({ widget, patch }) => {
  const config = statusConfig(widget.config);
  const isList = config.detail !== 'number' && config.detail !== 'bar';
  return (
    <>
      <Field label={t('How fine')} hint={t(DETAIL_HINTS[config.detail])} group>
        <SegmentedControl
          label={t('How fine')}
          value={config.detail}
          segments={STATUS_DETAILS.map((value) => ({ value, label: t(DETAIL_LABELS[value]), icon: DETAIL_ICONS[value] }))}
          // What fits one detail is too much or too little for another.
          onChange={(detail) => patch({ detail, limit: undefined })}
        />
      </Field>
      {config.detail === 'number' && (
        <Field label={t('Figures')} group>
          {STATUS_FIGURES.map((figure) => (
            <Check
              key={figure}
              label={t(FIGURE_LABELS[figure])}
              checked={config.figures.includes(figure)}
              disabled={config.figures.length === 1 && config.figures.includes(figure)}
              onChange={(checked) =>
                patch({ figures: STATUS_FIGURES.filter((f) => (f === figure ? checked : config.figures.includes(f))) })
              }
            />
          ))}
        </Field>
      )}
      {isList && (
        <>
          <Choices
            label={t('Level')}
            hint={config.level === 'auto' ? t('What comes right under the scope of the dashboard: narrow it, and this follows.') : undefined}
            value={config.level}
            options={[
              { value: 'auto', label: t('Automatic') },
              ...levelsWithin({}).map((value) => ({ value, label: t(LEVEL_LABELS[value]) })),
            ]}
            onChange={(level) => patch({ level })}
          />
          <Field label={t('What to show')} group>
            <SegmentedControl
              label={t('What to show')}
              value={config.show}
              segments={EXPLORE_SHOWS.map((value) => ({ value, label: t(SHOW_LABELS[value]) }))}
              onChange={(show) => patch({ show })}
            />
          </Field>
          <Choices
            label={t('Order')}
            value={config.sort}
            options={EXPLORE_SORTS.map((value) => ({ value, label: t(SORT_LABELS[value]) }))}
            onChange={(sort) => patch({ sort })}
          />
          <Limit value={config.limit} onChange={(limit) => patch({ limit })} />
        </>
      )}
    </>
  );
};

const ProblemsSettings: React.FC<{ widget: DashboardWidget; patch: Patch }> = ({ widget, patch }) => {
  const config = problemsConfig(widget.config);
  return (
    <>
      <Choices
        label={t('Group by')}
        value={config.group_by}
        options={PROBLEM_GROUPINGS.map((value) => ({
          value,
          label: t(GROUPING_LABELS[value]),
        }))}
        onChange={(group_by) => patch({ group_by })}
      />
      <Check label={t('Only what is left to handle')} checked={config.unhandled} onChange={(unhandled) => patch({ unhandled })} />
      <Limit value={config.limit} onChange={(limit) => patch({ limit })} />
    </>
  );
};

const EventsSettings: React.FC<{ widget: DashboardWidget; patch: Patch }> = ({ widget, patch }) => {
  const config = eventsConfig(widget.config);
  return (
    <>
      <Choices
        label={t('Kind')}
        value={config.kind}
        options={EVENT_KINDS.map((value) => ({ value, label: t(KIND_LABELS[value]) }))}
        onChange={(kind) => patch({ kind })}
      />
      <Choices
        label={t('State')}
        value={config.state}
        options={['', 'CRITICAL', 'WARNING', 'UNKNOWN', 'OK', 'DOWN', 'UNREACHABLE', 'UP'].map((value) => ({
          value,
          label: value || t('All states'),
        }))}
        onChange={(state) => patch({ state })}
      />
      <Field label={t('Containing')}>
        <input
          type="search"
          value={config.q}
          onChange={(e) => patch({ q: e.target.value })}
          placeholder={t('Host, service or message')}
          className={INPUT}
        />
      </Field>
      <Limit value={config.limit} onChange={(limit) => patch({ limit })} />
    </>
  );
};

const MeasuresSettings: React.FC<{ widget: DashboardWidget; patch: Patch }> = ({ widget, patch }) => {
  const config = measuresConfig(widget.config);
  return (
    <>
      <Field label={t('How fine')} group>
        <SegmentedControl
          label={t('How fine')}
          value={config.display}
          segments={MEASURE_DISPLAYS.map((value) => ({ value, label: t(MEASURE_LABELS[value]) }))}
          onChange={(display) => patch({ display })}
        />
      </Field>
      <MeasurePicker targets={config.targets} onChange={(targets) => patch({ targets })} />
      <Choices
        label={t('Period')}
        value={config.from}
        options={[{ value: '' as const, label: t('That of the dashboard') }, ...TIME_RANGES.map((value) => ({ value, label: value }))]}
        onChange={(from) => patch({ from })}
      />
    </>
  );
};

const SlaSettings: React.FC<{ widget: DashboardWidget; patch: Patch }> = ({ widget, patch }) => {
  const config = slaConfig(widget.config);
  return (
    <>
      <Choices
        label={t('Period')}
        value={config.window}
        options={[...new Set([...SLA_WINDOWS, config.window])].map((value) => ({
          value,
          label: value || t('That of each service level'),
        }))}
        onChange={(window) => patch({ window })}
      />
      <Limit value={config.limit} onChange={(limit) => patch({ limit })} />
    </>
  );
};

const NoteSettings: React.FC<{ widget: DashboardWidget; patch: Patch }> = ({ widget, patch }) => (
  <Field label={t('Text')} hint={t('"# " starts a title and "- " an item of a list. Addresses become links.')}>
    <textarea
      rows={8}
      value={typeof widget.config.text === 'string' ? widget.config.text : ''}
      onChange={(e) => patch({ text: e.target.value })}
      className={INPUT}
    />
  </Field>
);

function ownSettings(widget: DashboardWidget, patch: Patch): React.ReactNode {
  switch (widget.type) {
    case 'status':
      return <StatusSettings widget={widget} patch={patch} />;
    case 'problems':
      return <ProblemsSettings widget={widget} patch={patch} />;
    case 'events':
      return <EventsSettings widget={widget} patch={patch} />;
    case 'multi_perfdata':
      return <MeasuresSettings widget={widget} patch={patch} />;
    case 'sla_summary':
      return <SlaSettings widget={widget} patch={patch} />;
    case 'markdown_note':
      return <NoteSettings widget={widget} patch={patch} />;
    default:
      return assertNever(widget.type, 'WidgetSettings');
  }
}

/** Whether the scope means something for an element. */
function hasScope({ type }: DashboardWidget): boolean {
  return type === 'status' || type === 'problems' || type === 'events';
}

/** Everything there is to set on one element, seen at once on the dashboard. */
export const WidgetSettings: React.FC<{
  widget: DashboardWidget;
  dispatch: React.Dispatch<PortalBuilderMsg>;
}> = ({ widget, dispatch }) => {
  const { id } = widget;
  return (
    <div className="space-y-4">
      <Field label={t('Title')}>
        <input
          type="text"
          value={widget.title}
          placeholder={widgetTitle({ ...widget, title: '' })}
          onChange={(e) => dispatch({ type: 'update_widget', id, patch: { title: e.target.value } })}
          className={INPUT}
        />
      </Field>
      {ownSettings(widget, (patch) => dispatch({ type: 'update_widget_config', id, patch }))}
      {hasScope(widget) && (
        <Field label={t('Its own scope')} hint={t('Leave it empty to follow the dashboard.')} group>
          <ScopePicker
            scope={widget.scope ?? {}}
            onChange={(scope) => dispatch({ type: 'update_widget', id, patch: { scope } })}
            className="space-y-2"
            fieldClassName="w-full"
          />
        </Field>
      )}
      <Field label={t('Width: {width} columns of {total}', { width: widget.width, total: GRID_COLUMNS })}>
        <input
          type="range"
          min={MIN_WIDTH}
          max={GRID_COLUMNS}
          value={widget.width}
          onChange={(e) => dispatch({ type: 'update_widget', id, patch: { width: e.target.valueAsNumber } })}
          className="w-full accent-sky-700"
        />
      </Field>
      <Field label={widget.height === 0 ? t('Height: as tall as needed') : t('Height: {height} steps', { height: widget.height })}>
        <input
          type="range"
          min={0}
          max={MAX_HEIGHT}
          value={widget.height}
          onChange={(e) => dispatch({ type: 'update_widget', id, patch: { height: e.target.valueAsNumber } })}
          className="w-full accent-sky-700"
        />
      </Field>
    </div>
  );
};
