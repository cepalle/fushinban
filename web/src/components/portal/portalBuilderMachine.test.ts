// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { SavedView } from '../../api/enterprise';
import {
  createInitialPortalBuilderModel,
  updatePortalBuilder,
} from './portalBuilderMachine';

function makePortalView(overrides: Partial<SavedView> = {}): SavedView {
  return {
    id: 'portal-1',
    name: 'Payments Wall',
    kind: 'portal',
    owner: 'alice',
    shared: true,
    filters: {},
    layout: {
      widgets: [
        { id: 'w-1', type: 'counters', title: 'KPIs', span: 2, config: {} },
        { id: 'w-5', type: 'weather', title: 'Weather', span: 1, config: { group_by: 'realm' } },
      ],
    },
    created_at: '2027-01-01T00:00:00Z',
    updated_at: '2027-01-01T00:00:00Z',
    ...overrides,
  };
}

describe('portalBuilderMachine', () => {
  it('generates deterministic monotonic widget IDs without Date.now() collisions', () => {
    let m = createInitialPortalBuilderModel(makePortalView());
    // Existing highest numeric ID is w-5 -> nextWidgetSeq starts at 6
    expect(m.nextWidgetSeq).toBe(6);
    expect(m.dirty).toBe(false);

    m = updatePortalBuilder(m, { type: 'set_new_widget_type', widgetType: 'markdown_note' });
    m = updatePortalBuilder(m, { type: 'add_widget' });
    expect(m.widgets[2]?.id).toBe('w-6');
    expect(m.widgets[2]?.type).toBe('markdown_note');
    expect(m.nextWidgetSeq).toBe(7);
    expect(m.dirty).toBe(true);

    m = updatePortalBuilder(m, { type: 'add_widget' });
    expect(m.widgets[3]?.id).toBe('w-7');
    expect(m.nextWidgetSeq).toBe(8);
  });

  it('reorders widgets via move_widget and drag-and-drop and updates title/span/config/remove', () => {
    let m = createInitialPortalBuilderModel(makePortalView());
    m = updatePortalBuilder(m, { type: 'toggle_editing' });
    expect(m.editing).toBe(true);

    m = updatePortalBuilder(m, { type: 'move_widget', from: 0, to: 1 });
    expect(m.widgets.map((w) => w.id)).toEqual(['w-5', 'w-1']);
    expect(m.dirty).toBe(true);

    // Drag & drop back
    m = updatePortalBuilder(m, { type: 'drag_start', index: 1 });
    expect(m.dragIndex).toBe(1);
    m = updatePortalBuilder(m, { type: 'drop_on', targetIndex: 0 });
    expect(m.dragIndex).toBeNull();
    expect(m.widgets.map((w) => w.id)).toEqual(['w-1', 'w-5']);

    // Update title, span, config, remove
    m = updatePortalBuilder(m, { type: 'update_widget_title', id: 'w-5', title: 'EU Weather' });
    m = updatePortalBuilder(m, { type: 'toggle_widget_span', id: 'w-5' });
    m = updatePortalBuilder(m, {
      type: 'update_widget_config',
      id: 'w-5',
      patch: { group_by: 'hostgroup' },
    });
    expect(m.widgets[1]).toEqual({
      id: 'w-5',
      type: 'weather',
      title: 'EU Weather',
      span: 2,
      config: { group_by: 'hostgroup' },
    });

    m = updatePortalBuilder(m, { type: 'remove_widget', id: 'w-1' });
    expect(m.widgets.map((w) => w.id)).toEqual(['w-5']);
  });

  it('reconciles server updates only when clean, preserving unsaved edits across background refetches', () => {
    const v1 = makePortalView({ updated_at: '2027-01-01T00:00:00Z' });
    const v2 = makePortalView({
      updated_at: '2027-01-01T00:05:00Z',
      layout: {
        widgets: [{ id: 'w-9', type: 'sla_summary', title: 'Server SLA', span: 1, config: {} }],
      },
    });

    // Clean model accepts server updates
    const clean0 = createInitialPortalBuilderModel(v1);
    const cleanSynced = updatePortalBuilder(clean0, { type: 'sync_from_server', view: v2 });
    expect(cleanSynced.widgets.map((w) => w.id)).toEqual(['w-9']);
    expect(cleanSynced.syncedUpdatedAt).toBe('2027-01-01T00:05:00Z');
    expect(cleanSynced.nextWidgetSeq).toBe(10);

    // Dirty model ignores background refetch so unsaved edits are never clobbered
    let dirty = updatePortalBuilder(clean0, { type: 'toggle_editing' });
    dirty = updatePortalBuilder(dirty, { type: 'add_widget' });
    expect(dirty.dirty).toBe(true);
    const afterBgRefetch = updatePortalBuilder(dirty, { type: 'sync_from_server', view: v2 });
    expect(afterBgRefetch).toBe(dirty);
    expect(afterBgRefetch.editing).toBe(true);
    expect(afterBgRefetch.widgets).toHaveLength(3);

    // Switching to a completely different view ID resets cleanly even if dirty
    const otherPortal = makePortalView({ id: 'portal-2', updated_at: '2027-01-01T00:00:00Z' });
    const switched = updatePortalBuilder(dirty, { type: 'sync_from_server', view: otherPortal });
    expect(switched.viewId).toBe('portal-2');
    expect(switched.dirty).toBe(false);
    expect(switched.editing).toBe(false);
  });

  it('keeps edit mode and dirty flag on save_failed and exits cleanly on save_succeeded', () => {
    let m = createInitialPortalBuilderModel(makePortalView());
    m = updatePortalBuilder(m, { type: 'toggle_editing' });
    m = updatePortalBuilder(m, { type: 'add_widget' });

    m = updatePortalBuilder(m, { type: 'save_started' });
    m = updatePortalBuilder(m, { type: 'save_failed', message: 'permission denied' });
    expect(m.editing).toBe(true);
    expect(m.dirty).toBe(true);
    expect(m.saveError).toBe('permission denied');

    m = updatePortalBuilder(m, { type: 'dismiss_save_error' });
    expect(m.saveError).toBeNull();

    m = updatePortalBuilder(m, { type: 'save_succeeded' });
    expect(m.editing).toBe(false);
    expect(m.dirty).toBe(false);
    expect(m.saveError).toBeNull();
  });
});
