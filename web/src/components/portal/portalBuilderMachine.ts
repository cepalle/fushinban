// SPDX-License-Identifier: AGPL-3.0-or-later

import type { PortalWidgetConfig, PortalWidgetType, SavedView } from '../../api/enterprise';
import { assertNever } from '../../utils/assertNever';
import { extractWidgets, getWidgetCatalogEntry } from './portalWidgets';

export interface PortalBuilderModel {
  readonly viewId: string;
  readonly syncedUpdatedAt: string;
  readonly widgets: readonly PortalWidgetConfig[];
  readonly editing: boolean;
  readonly dirty: boolean;
  readonly dragIndex: number | null;
  readonly newWidgetType: PortalWidgetType;
  readonly nextWidgetSeq: number;
  readonly saveError: string | null;
}

export type PortalBuilderMsg =
  | { readonly type: 'sync_from_server'; readonly view: SavedView }
  | { readonly type: 'toggle_editing' }
  | { readonly type: 'set_new_widget_type'; readonly widgetType: PortalWidgetType }
  | { readonly type: 'add_widget' }
  | { readonly type: 'remove_widget'; readonly id: string }
  | { readonly type: 'update_widget_title'; readonly id: string; readonly title: string }
  | { readonly type: 'toggle_widget_span'; readonly id: string }
  | {
      readonly type: 'update_widget_config';
      readonly id: string;
      readonly patch: Readonly<Record<string, unknown>>;
    }
  | { readonly type: 'move_widget'; readonly from: number; readonly to: number }
  | { readonly type: 'drag_start'; readonly index: number }
  | { readonly type: 'drag_end' }
  | { readonly type: 'drop_on'; readonly targetIndex: number }
  | { readonly type: 'save_started' }
  | { readonly type: 'save_succeeded' }
  | { readonly type: 'save_failed'; readonly message: string }
  | { readonly type: 'dismiss_save_error' };

function computeNextWidgetSeq(widgets: readonly PortalWidgetConfig[]): number {
  let seq = widgets.length + 1;
  for (const w of widgets) {
    const match = /^w-(\d+)$/.exec(w.id);
    if (match?.[1]) {
      const n = Number(match[1]);
      if (Number.isSafeInteger(n) && n >= seq) {
        seq = n + 1;
      }
    }
  }
  return seq;
}

export function createInitialPortalBuilderModel(view: SavedView): PortalBuilderModel {
  const widgets = extractWidgets(view);
  return {
    viewId: view.id,
    syncedUpdatedAt: view.updated_at,
    widgets,
    editing: false,
    dirty: false,
    dragIndex: null,
    newWidgetType: 'multi_perfdata',
    nextWidgetSeq: computeNextWidgetSeq(widgets),
    saveError: null,
  };
}

function reorderWidgets(
  widgets: readonly PortalWidgetConfig[],
  from: number,
  to: number,
): readonly PortalWidgetConfig[] | null {
  if (from < 0 || from >= widgets.length || to < 0 || to >= widgets.length || from === to) {
    return null;
  }
  const next = [...widgets];
  const [moved] = next.splice(from, 1);
  if (!moved) return null;
  next.splice(to, 0, moved);
  return next;
}

export function updatePortalBuilder(
  model: PortalBuilderModel,
  msg: PortalBuilderMsg,
): PortalBuilderModel {
  switch (msg.type) {
    case 'sync_from_server': {
      if (msg.view.id !== model.viewId) {
        return createInitialPortalBuilderModel(msg.view);
      }
      if (msg.view.updated_at === model.syncedUpdatedAt) {
        return model;
      }
      if (model.dirty) {
        return model;
      }
      const nextWidgets = extractWidgets(msg.view);
      return {
        ...model,
        syncedUpdatedAt: msg.view.updated_at,
        widgets: nextWidgets,
        nextWidgetSeq: Math.max(model.nextWidgetSeq, computeNextWidgetSeq(nextWidgets)),
        dragIndex: null,
      };
    }

    case 'toggle_editing':
      return {
        ...model,
        editing: !model.editing,
        dragIndex: null,
        saveError: null,
      };

    case 'set_new_widget_type':
      return {
        ...model,
        newWidgetType: msg.widgetType,
      };

    case 'add_widget': {
      const spec = getWidgetCatalogEntry(model.newWidgetType);
      const nextWidget: PortalWidgetConfig = {
        id: `w-${model.nextWidgetSeq}`,
        type: spec.type,
        title: spec.defaultTitle,
        span: spec.defaultSpan,
        config: { ...spec.defaultConfig },
      };
      return {
        ...model,
        widgets: [...model.widgets, nextWidget],
        nextWidgetSeq: model.nextWidgetSeq + 1,
        dirty: true,
      };
    }

    case 'remove_widget': {
      const filtered = model.widgets.filter((w) => w.id !== msg.id);
      if (filtered.length === model.widgets.length) {
        return model;
      }
      return {
        ...model,
        widgets: filtered,
        dirty: true,
        dragIndex: null,
      };
    }

    case 'update_widget_title': {
      if (!model.widgets.some((w) => w.id === msg.id)) return model;
      return {
        ...model,
        widgets: model.widgets.map((w) => (w.id === msg.id ? { ...w, title: msg.title } : w)),
        dirty: true,
      };
    }

    case 'toggle_widget_span': {
      if (!model.widgets.some((w) => w.id === msg.id)) return model;
      return {
        ...model,
        widgets: model.widgets.map((w) => {
          if (w.id !== msg.id) return w;
          const nextSpan: 1 | 2 = w.span === 2 ? 1 : 2;
          return { ...w, span: nextSpan };
        }),
        dirty: true,
      };
    }

    case 'update_widget_config': {
      if (!model.widgets.some((w) => w.id === msg.id)) return model;
      return {
        ...model,
        widgets: model.widgets.map((w) =>
          w.id === msg.id ? { ...w, config: { ...w.config, ...msg.patch } } : w,
        ),
        dirty: true,
      };
    }

    case 'move_widget': {
      const reordered = reorderWidgets(model.widgets, msg.from, msg.to);
      if (reordered === null) return model;
      return {
        ...model,
        widgets: reordered,
        dirty: true,
        dragIndex: null,
      };
    }

    case 'drag_start': {
      if (msg.index < 0 || msg.index >= model.widgets.length) return model;
      return { ...model, dragIndex: msg.index };
    }

    case 'drag_end':
      return model.dragIndex === null ? model : { ...model, dragIndex: null };

    case 'drop_on': {
      if (model.dragIndex === null) return model;
      const reordered = reorderWidgets(model.widgets, model.dragIndex, msg.targetIndex);
      if (reordered === null) {
        return { ...model, dragIndex: null };
      }
      return {
        ...model,
        widgets: reordered,
        dirty: true,
        dragIndex: null,
      };
    }

    case 'save_started':
      return { ...model, saveError: null };

    case 'save_succeeded':
      return {
        ...model,
        editing: false,
        dirty: false,
        dragIndex: null,
        saveError: null,
      };

    case 'save_failed':
      return {
        ...model,
        saveError: msg.message,
      };

    case 'dismiss_save_error':
      return { ...model, saveError: null };

    default:
      return assertNever(msg, 'PortalBuilderMsg');
  }
}
