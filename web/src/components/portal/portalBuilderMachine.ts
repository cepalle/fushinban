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

export const HISTORY_LIMIT = 30;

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
  /** Bounded immutable undo/redo layout stacks (capped at `HISTORY_LIMIT`). */
  readonly past: readonly DashboardLayout[];
  readonly future: readonly DashboardLayout[];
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
  | {
      readonly type: 'update_widget';
      readonly id: string;
      readonly patch: WidgetPatch;
      readonly coalesce?: boolean;
    }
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
  | { readonly type: 'undo' }
  | { readonly type: 'redo' }
  | { readonly type: 'save_started' }
  | { readonly type: 'save_succeeded' }
  | { readonly type: 'save_failed'; readonly message: string }
  | { readonly type: 'dismiss_save_error' };

const AT_REST = { dragId: null, dropId: null } as const;
const EMPTY_HISTORY = { past: [] as readonly DashboardLayout[], future: [] as readonly DashboardLayout[] } as const;

/** Whether there is something to save: a change that was undone by hand is none. */
export function isDirty({ draft, saved }: PortalBuilderModel): boolean {
  return draft !== saved && JSON.stringify(draft) !== JSON.stringify(saved);
}

export function canUndo(model: PortalBuilderModel): boolean {
  return model.editing && model.past.length > 0;
}

export function canRedo(model: PortalBuilderModel): boolean {
  return model.editing && model.future.length > 0;
}

export function createInitialPortalBuilderModel(view: SavedView): PortalBuilderModel {
  const layout = readLayout(view);
  return {
    viewId: view.id,
    syncedUpdatedAt: view.updated_at,
    saved: layout,
    draft: layout,
    ...EMPTY_HISTORY,
    editing: false,
    panel: { kind: 'gallery' },
    ...AT_REST,
    saveError: null,
  };
}

function appendCapped(
  stack: readonly DashboardLayout[],
  entry: DashboardLayout,
): readonly DashboardLayout[] {
  const next = [...stack, entry];
  return next.length > HISTORY_LIMIT ? next.slice(next.length - HISTORY_LIMIT) : next;
}

function commitDraft(
  model: PortalBuilderModel,
  nextDraft: DashboardLayout,
  coalesce = false,
): PortalBuilderModel {
  if (nextDraft === model.draft) return model;
  if (coalesce && model.past.length > 0) {
    return { ...model, draft: nextDraft, future: [] };
  }
  return {
    ...model,
    draft: nextDraft,
    past: appendCapped(model.past, model.draft),
    future: [],
  };
}

function panelForLayout(panel: EditorPanel, layout: DashboardLayout): EditorPanel {
  if (panel.kind === 'widget' && !layout.widgets.some((w) => w.id === panel.id)) {
    return { kind: 'gallery' };
  }
  return panel;
}

function withWidgets(
  model: PortalBuilderModel,
  widgets: readonly DashboardWidget[],
  coalesce = false,
): PortalBuilderModel {
  return commitDraft(model, { ...model.draft, widgets }, coalesce);
}

function changeWidget(
  model: PortalBuilderModel,
  id: string,
  change: (widget: DashboardWidget) => DashboardWidget,
  coalesce = false,
): PortalBuilderModel {
  const { widgets } = model.draft;
  if (!widgets.some((w) => w.id === id)) return model;
  return withWidgets(model, widgets.map((w) => (w.id === id ? change(w) : w)), coalesce);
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
      return {
        ...model,
        syncedUpdatedAt: msg.view.updated_at,
        saved: layout,
        draft: layout,
        ...EMPTY_HISTORY,
        ...AT_REST,
      };
    }

    case 'start_editing':
      return { ...model, editing: true, panel: { kind: 'gallery' }, ...EMPTY_HISTORY, saveError: null };

    case 'cancel_editing':
      return {
        ...model,
        draft: model.saved,
        editing: false,
        ...EMPTY_HISTORY,
        ...AT_REST,
        saveError: null,
      };

    case 'open_panel':
      return { ...model, panel: msg.panel };

    case 'set_scope':
      return commitDraft(model, { ...model.draft, scope: msg.scope });

    case 'set_range':
      return commitDraft(model, { ...model.draft, range: msg.range });

    case 'replace_layout': {
      const next = commitDraft(model, msg.layout);
      return { ...next, panel: panelForLayout(next.panel, next.draft), ...AT_REST };
    }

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
      return changeWidget(model, msg.id, (w) => patchWidget(w, msg.patch), msg.coalesce === true);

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

    case 'undo': {
      if (!canUndo(model)) return model;
      const previous = model.past[model.past.length - 1];
      if (!previous) return model;
      const nextPast = model.past.slice(0, -1);
      const nextFuture = [model.draft, ...model.future].slice(0, HISTORY_LIMIT);
      return {
        ...model,
        draft: previous,
        past: nextPast,
        future: nextFuture,
        panel: panelForLayout(model.panel, previous),
        ...AT_REST,
      };
    }

    case 'redo': {
      if (!canRedo(model)) return model;
      const nextDraft = model.future[0];
      if (!nextDraft) return model;
      const nextFuture = model.future.slice(1);
      return {
        ...model,
        draft: nextDraft,
        past: appendCapped(model.past, model.draft),
        future: nextFuture,
        panel: panelForLayout(model.panel, nextDraft),
        ...AT_REST,
      };
    }

    case 'save_started':
      return { ...model, saveError: null };

    case 'save_succeeded':
      return {
        ...model,
        saved: model.draft,
        editing: false,
        ...EMPTY_HISTORY,
        ...AT_REST,
        saveError: null,
      };

    case 'save_failed':
      return { ...model, saveError: msg.message };

    case 'dismiss_save_error':
      return { ...model, saveError: null };

    default:
      return assertNever(msg, 'PortalBuilderMsg');
  }
}
