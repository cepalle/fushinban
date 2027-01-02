// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Braces, ChevronDown, ChevronUp, Plus } from 'lucide-react';
import { t } from '../../i18n/i18n';
import { LayoutText } from './LayoutText';
import type { PortalBuilderModel, PortalBuilderMsg } from './portalBuilderMachine';
import { WidgetThumbnail } from './PortalThumbnails';
import { WIDGET_CATALOG, WIDGET_TYPES, widgetTitle } from './portalWidgets';
import { WidgetSettings } from './WidgetSettings';

const Gallery: React.FC<{ dispatch: React.Dispatch<PortalBuilderMsg> }> = ({ dispatch }) => (
  <ul className="space-y-2">
    {WIDGET_TYPES.map((type) => {
      const { label, description } = WIDGET_CATALOG[type];
      return (
        <li key={type}>
          <button
            type="button"
            onClick={() => dispatch({ type: 'add_widget', widgetType: type })}
            className="flex w-full items-start gap-3 rounded-xl border border-slate-200 p-2.5 text-left hover:border-sky-500 hover:bg-sky-500/5 dark:border-slate-800"
          >
            <WidgetThumbnail type={type} />
            <span className="min-w-0 flex-1">
              <span className="block text-xs font-semibold">{t(label)}</span>
              <span className="block text-[11px] text-slate-600 dark:text-slate-400">
                {t(description)}
              </span>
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
  collapsed?: boolean;
  onToggleCollapsed?: () => void;
  stickyTopPx?: number;
}> = ({ model, dispatch, collapsed = false, onToggleCollapsed, stickyTopPx = 128 }) => {
  const { panel, draft } = model;
  const widget =
    panel.kind === 'widget' ? draft.widgets.find(({ id }) => id === panel.id) : undefined;
  const title = widget
    ? t('Settings of "{title}"', { title: widgetTitle(widget) })
    : panel.kind === 'text'
      ? t('As text')
      : t('Add an element');
  const tab = (isCurrent: boolean) =>
    `inline-flex items-center gap-1.5 rounded-lg px-2.5 py-1.5 text-xs font-medium ${
      isCurrent
        ? 'bg-sky-500/15 text-sky-800 dark:text-sky-300'
        : 'text-slate-700 hover:bg-slate-100 dark:text-slate-300 dark:hover:bg-slate-800'
    }`;

  return (
    <aside
      aria-label={title}
      data-testid="portal-editor-side"
      style={{ '--editor-sticky-top': `${stickyTopPx}px` } as React.CSSProperties}
      className={`fixed inset-x-0 bottom-0 z-20 border-t border-slate-200 bg-white shadow-2xl dark:border-slate-800 dark:bg-slate-900 xl:sticky xl:inset-x-auto xl:top-[var(--editor-sticky-top)] xl:max-h-[calc(100vh-var(--editor-sticky-top)-1rem)] xl:w-88 xl:shrink-0 xl:overflow-y-auto xl:rounded-2xl xl:border xl:p-4 xl:shadow-none ${
        collapsed
          ? 'px-4 py-2'
          : 'max-h-[45vh] overflow-y-auto overscroll-contain p-4'
      }`}
    >
      <div
        className={`flex items-center gap-1 ${
          collapsed ? 'xl:mb-3 xl:border-b xl:border-slate-200 xl:pb-3 xl:dark:border-slate-800' : 'mb-3 border-b border-slate-200 pb-3 dark:border-slate-800'
        }`}
      >
        <button
          type="button"
          aria-pressed={!widget && panel.kind !== 'text'}
          onClick={() => {
            dispatch({ type: 'open_panel', panel: { kind: 'gallery' } });
            if (collapsed && onToggleCollapsed) onToggleCollapsed();
          }}
          className={tab(!widget && panel.kind !== 'text')}
        >
          <Plus className="h-3.5 w-3.5" aria-hidden="true" />
          {t('Add an element')}
        </button>
        <button
          type="button"
          aria-pressed={panel.kind === 'text'}
          onClick={() => {
            dispatch({ type: 'open_panel', panel: { kind: 'text' } });
            if (collapsed && onToggleCollapsed) onToggleCollapsed();
          }}
          className={tab(panel.kind === 'text')}
        >
          <Braces className="h-3.5 w-3.5" aria-hidden="true" />
          {t('As text')}
        </button>
        {onToggleCollapsed && (
          <button
            type="button"
            aria-expanded={!collapsed}
            aria-label={collapsed ? t('Expand editor panel') : t('Collapse editor panel')}
            onClick={onToggleCollapsed}
            className="ml-auto inline-flex items-center gap-1 rounded-lg border border-slate-300 px-2 py-1 text-[11px] font-medium text-slate-700 hover:bg-slate-100 dark:border-slate-700 dark:text-slate-300 dark:hover:bg-slate-800 xl:hidden"
          >
            {collapsed ? (
              <>
                <ChevronUp className="h-3.5 w-3.5" aria-hidden="true" />
                <span>{t('Expand')}</span>
              </>
            ) : (
              <>
                <ChevronDown className="h-3.5 w-3.5" aria-hidden="true" />
                <span>{t('Collapse')}</span>
              </>
            )}
          </button>
        )}
      </div>
      <div className={collapsed ? 'hidden xl:block' : ''}>
        {widget ? (
          <>
            <h2 className="mb-3 truncate text-sm font-semibold">{title}</h2>
            <WidgetSettings key={widget.id} widget={widget} dispatch={dispatch} />
          </>
        ) : panel.kind === 'text' ? (
          <LayoutText
            layout={draft}
            onApply={(layout) => dispatch({ type: 'replace_layout', layout })}
          />
        ) : (
          <Gallery dispatch={dispatch} />
        )}
      </div>
    </aside>
  );
};
