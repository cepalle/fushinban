// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Activity, Braces, LayoutGrid, ListTree, NotebookPen, Plus, ScrollText, Target, type LucideIcon } from 'lucide-react';
import { t } from '../../i18n/i18n';
import { LayoutText } from './LayoutText';
import type { PortalBuilderModel, PortalBuilderMsg } from './portalBuilderMachine';
import { WIDGET_CATALOG, WIDGET_TYPES, widgetTitle, type WidgetType } from './portalWidgets';
import { WidgetSettings } from './WidgetSettings';

const ICONS: Readonly<Record<WidgetType, LucideIcon>> = {
  status: LayoutGrid,
  problems: ListTree,
  multi_perfdata: Activity,
  events: ScrollText,
  sla_summary: Target,
  markdown_note: NotebookPen,
};

const Gallery: React.FC<{ dispatch: React.Dispatch<PortalBuilderMsg> }> = ({ dispatch }) => (
  <ul className="space-y-2">
    {WIDGET_TYPES.map((type) => {
      const { label, description } = WIDGET_CATALOG[type];
      const Icon = ICONS[type];
      return (
        <li key={type}>
          <button
            type="button"
            onClick={() => dispatch({ type: 'add_widget', widgetType: type })}
            className="flex w-full items-start gap-3 rounded-xl border border-slate-200 p-3 text-left hover:border-sky-500 hover:bg-sky-500/5 dark:border-slate-800"
          >
            <Icon className="mt-0.5 h-5 w-5 shrink-0 text-sky-700 dark:text-sky-400" aria-hidden="true" />
            <span>
              <span className="block text-xs font-semibold">{t(label)}</span>
              <span className="block text-[11px] text-slate-600 dark:text-slate-400">{t(description)}</span>
            </span>
          </button>
        </li>
      );
    })}
  </ul>
);

/** Beside the dashboard while it is edited: what can be added, or the settings of an element. */
export const EditorSide: React.FC<{
  model: PortalBuilderModel;
  dispatch: React.Dispatch<PortalBuilderMsg>;
}> = ({ model, dispatch }) => {
  const { panel, draft } = model;
  const widget = panel.kind === 'widget' ? draft.widgets.find(({ id }) => id === panel.id) : undefined;
  const title = widget
    ? t('Settings of "{title}"', { title: widgetTitle(widget) })
    : panel.kind === 'text'
      ? t('As text')
      : t('Add an element');
  const tab = (isCurrent: boolean) =>
    `inline-flex items-center gap-1.5 rounded-lg px-2.5 py-1.5 text-xs font-medium ${
      isCurrent ? 'bg-sky-500/15 text-sky-800 dark:text-sky-300' : 'text-slate-700 hover:bg-slate-100 dark:text-slate-300 dark:hover:bg-slate-800'
    }`;
  return (
    <aside
      aria-label={title}
      className="fixed inset-x-0 bottom-0 z-20 max-h-[45vh] overflow-y-auto overscroll-contain border-t border-slate-200 bg-white p-4 shadow-2xl dark:border-slate-800 dark:bg-slate-900 xl:sticky xl:inset-x-auto xl:top-20 xl:max-h-[calc(100vh-6.5rem)] xl:w-88 xl:shrink-0 xl:rounded-2xl xl:border xl:shadow-none"
    >
      <div className="mb-3 flex gap-1 border-b border-slate-200 pb-3 dark:border-slate-800">
        <button
          type="button"
          aria-pressed={!widget && panel.kind !== 'text'}
          onClick={() => dispatch({ type: 'open_panel', panel: { kind: 'gallery' } })}
          className={tab(!widget && panel.kind !== 'text')}
        >
          <Plus className="h-3.5 w-3.5" aria-hidden="true" />
          {t('Add an element')}
        </button>
        <button
          type="button"
          aria-pressed={panel.kind === 'text'}
          onClick={() => dispatch({ type: 'open_panel', panel: { kind: 'text' } })}
          className={tab(panel.kind === 'text')}
        >
          <Braces className="h-3.5 w-3.5" aria-hidden="true" />
          {t('As text')}
        </button>
      </div>
      {widget ? (
        <>
          <h2 className="mb-3 truncate text-sm font-semibold">{title}</h2>
          <WidgetSettings key={widget.id} widget={widget} dispatch={dispatch} />
        </>
      ) : panel.kind === 'text' ? (
        <LayoutText layout={draft} onApply={(layout) => dispatch({ type: 'replace_layout', layout })} />
      ) : (
        <Gallery dispatch={dispatch} />
      )}
    </aside>
  );
};
