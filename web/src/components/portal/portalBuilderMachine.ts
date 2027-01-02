// SPDX-License-Identifier: AGPL-3.0-or-later

import type { SavedView } from '../../api/enterprise';
import type { Selection } from '../../explore/selection';
import { isEmptySelection } from '../../explore/selection';
import { assertNever } from '../../utils/assertNever';
import {
  WIDGET_CATALOG,
  clampHeight,
  clampWidth,
  nextWidgetId,
  readLayout,
  type DashboardLayout,
  type DashboardWidget,
  type TimeRange,
  type WidgetType,
} from './portalWidgets';

/** What the side of the editor shows. */
export type EditorPanel =
  | { readonly kind: 'gallery' }
  | { readonly kind: 'widget'; readonly id: string }
  | { readonly kind: 'text' };

export interface PortalBuilderModel {
  readonly viewId: string;
  readonly syncedUpdatedAt: string;
  /** What the server holds, which Cancel goes back to. */
  readonly saved: DashboardLayout;
  /** What is on screen: the same object as `saved` until something changes. */
  readonly draft: DashboardLayout;
  readonly editing: boolean;
  readonly panel: EditorPanel;
  /** The element being dragged, and the one whose place it would take. */
  readonly dragId: string | null;
  readonly dropId: string | null;
  readonly saveError: string | null;
}

export interface WidgetPatch {
  readonly title?: string;
  readonly width?: number;
  readonly height?: number;
  readonly scope?: Selection;
}

export type PortalBuilderMsg =
  | { readonly type: 'sync_from_server'; readonly view: SavedView }
  | { readonly type: 'start_editing' }
  | { readonly type: 'cancel_editing' }
  | { readonly type: 'open_panel'; readonly panel: EditorPanel }
  | { readonly type: 'set_scope'; readonly scope: Selection }
  | { readonly type: 'set_range'; readonly range: TimeRange }
  | { readonly type: 'replace_layout'; readonly layout: DashboardLayout }
  | { readonly type: 'add_widget'; readonly widgetType: WidgetType }
  | { readonly type: 'duplicate_widget'; readonly id: string }
  | { readonly type: 'remove_widget'; readonly id: string }
  | { readonly type: 'update_widget'; readonly id: string; readonly patch: WidgetPatch }
  | {
      readonly type: 'update_widget_config';
      readonly id: string;
      readonly patch: Readonly<Record<string, unknown>>;
    }
  | { readonly type: 'move_widget'; readonly id: string; readonly by: -1 | 1 }
  | { readonly type: 'drag_start'; readonly id: string }
  | { readonly type: 'drag_over'; readonly id: string }
  | { readonly type: 'drop' }
  | { readonly type: 'drag_end' }
  | { readonly type: 'save_started' }
  | { readonly type: 'save_succeeded' }
  | { readonly type: 'save_failed'; readonly message: string }
  | { readonly type: 'dismiss_save_error' };

const AT_REST = { dragId: null, dropId: null } as const;

/** Whether there is something to save: a change that was undone by hand is none. */
export function isDirty({ draft, saved }: PortalBuilderModel): boolean {
  return draft !== saved && JSON.stringify(draft) !== JSON.stringify(saved);
}

export function createInitialPortalBuilderModel(view: SavedView): PortalBuilderModel {
  const layout = readLayout(view);
  return {
    viewId: view.id,
    syncedUpdatedAt: view.updated_at,
    saved: layout,
    draft: layout,
    editing: false,
    panel: { kind: 'gallery' },
    ...AT_REST,
    saveError: null,
  };
}

function withWidgets(model: PortalBuilderModel, widgets: readonly DashboardWidget[]): PortalBuilderModel {
  return { ...model, draft: { ...model.draft, widgets } };
}

function changeWidget(
  model: PortalBuilderModel,
  id: string,
  change: (widget: DashboardWidget) => DashboardWidget,
): PortalBuilderModel {
  const { widgets } = model.draft;
  if (!widgets.some((w) => w.id === id)) return model;
  return withWidgets(model, widgets.map((w) => (w.id === id ? change(w) : w)));
}

function moveTo(model: PortalBuilderModel, id: string, to: number): PortalBuilderModel {
  const { widgets } = model.draft;
  const from = widgets.findIndex((w) => w.id === id);
  const moved = widgets[from];
  if (!moved || to === from || to < 0 || to >= widgets.length) return model;
  const others = widgets.filter((w) => w.id !== id);
  return withWidgets(model, [...others.slice(0, to), moved, ...others.slice(to)]);
}

function patchWidget(widget: DashboardWidget, patch: WidgetPatch): DashboardWidget {
  const { scope, ...rest } = widget;
  const nextScope = patch.scope ?? scope;
  return {
    ...rest,
    title: patch.title ?? widget.title,
    width: clampWidth(patch.width ?? widget.width),
    height: clampHeight(patch.height ?? widget.height),
    ...(nextScope && !isEmptySelection(nextScope) ? { scope: nextScope } : {}),
  };
}

export function updatePortalBuilder(model: PortalBuilderModel, msg: PortalBuilderMsg): PortalBuilderModel {
  switch (msg.type) {
    case 'sync_from_server': {
      if (msg.view.id !== model.viewId) return createInitialPortalBuilderModel(msg.view);
      // What is being changed is never replaced under the hands of its author.
      if (msg.view.updated_at === model.syncedUpdatedAt || isDirty(model)) return model;
      const layout = readLayout(msg.view);
      return { ...model, syncedUpdatedAt: msg.view.updated_at, saved: layout, draft: layout, ...AT_REST };
    }

    case 'start_editing':
      return { ...model, editing: true, panel: { kind: 'gallery' }, saveError: null };

    case 'cancel_editing':
      return { ...model, draft: model.saved, editing: false, ...AT_REST, saveError: null };

    case 'open_panel':
      return { ...model, panel: msg.panel };

    case 'set_scope':
      return { ...model, draft: { ...model.draft, scope: msg.scope } };

    case 'set_range':
      return { ...model, draft: { ...model.draft, range: msg.range } };

    case 'replace_layout':
      return { ...model, draft: msg.layout, ...AT_REST };

    case 'add_widget': {
      const { width, config } = WIDGET_CATALOG[msg.widgetType];
      const id = nextWidgetId(model.draft.widgets);
      const widget: DashboardWidget = { id, type: msg.widgetType, title: '', width, height: 0, config };
      return {
        ...withWidgets(model, [...model.draft.widgets, widget]),
        panel: { kind: 'widget', id },
      };
    }

    case 'duplicate_widget': {
      const { widgets } = model.draft;
      const at = widgets.findIndex((w) => w.id === msg.id);
      const original = widgets[at];
      if (!original) return model;
      const id = nextWidgetId(widgets);
      return {
        ...withWidgets(model, [...widgets.slice(0, at + 1), { ...original, id }, ...widgets.slice(at + 1)]),
        panel: { kind: 'widget', id },
      };
    }

    case 'remove_widget': {
      const widgets = model.draft.widgets.filter((w) => w.id !== msg.id);
      if (widgets.length === model.draft.widgets.length) return model;
      const isShown = model.panel.kind === 'widget' && model.panel.id === msg.id;
      return {
        ...withWidgets(model, widgets),
        panel: isShown ? { kind: 'gallery' } : model.panel,
        ...AT_REST,
      };
    }

    case 'update_widget':
      return changeWidget(model, msg.id, (w) => patchWidget(w, msg.patch));

    case 'update_widget_config':
      return changeWidget(model, msg.id, (w) => ({ ...w, config: { ...w.config, ...msg.patch } }));

    case 'move_widget':
      return moveTo(model, msg.id, model.draft.widgets.findIndex((w) => w.id === msg.id) + msg.by);

    case 'drag_start':
      return { ...model, dragId: msg.id };

    case 'drag_over':
      return model.dragId === null || model.dropId === msg.id ? model : { ...model, dropId: msg.id };

    case 'drop': {
      if (model.dragId === null || model.dropId === null) return { ...model, ...AT_REST };
      const to = model.draft.widgets.findIndex((w) => w.id === model.dropId);
      return { ...moveTo(model, model.dragId, to), ...AT_REST };
    }

    case 'drag_end':
      return model.dragId === null ? model : { ...model, ...AT_REST };

    case 'save_started':
      return { ...model, saveError: null };

    case 'save_succeeded':
      return { ...model, saved: model.draft, editing: false, ...AT_REST, saveError: null };

    case 'save_failed':
      return { ...model, saveError: msg.message };

    case 'dismiss_save_error':
      return { ...model, saveError: null };

    default:
      return assertNever(msg, 'PortalBuilderMsg');
  }
}
