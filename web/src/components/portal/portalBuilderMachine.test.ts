// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { SavedView } from '../../api/enterprise';
import {
  createInitialPortalBuilderModel,
  isDirty,
  updatePortalBuilder,
  type PortalBuilderModel,
  type PortalBuilderMsg,
} from './portalBuilderMachine';

function view(overrides: Partial<SavedView> = {}): SavedView {
  return {
    id: 'portal-1',
    name: 'Payments Wall',
    kind: 'portal',
    owner: 'alice',
    shared: true,
    filters: {},
    layout: {
      version: 2,
      widgets: [
        { id: 'w-1', type: 'status', width: 12, config: { detail: 'number' } },
        { id: 'w-5', type: 'problems', width: 6, config: {} },
        { id: 'w-2', type: 'events', width: 6, config: {} },
      ],
    },
    created_at: '2027-01-01T00:00:00Z',
    updated_at: '2027-01-01T00:00:00Z',
    ...overrides,
  };
}

const play = (model: PortalBuilderModel, ...msgs: readonly PortalBuilderMsg[]) => msgs.reduce(updatePortalBuilder, model);
const idsOf = (model: PortalBuilderModel) => model.draft.widgets.map(({ id }) => id);
const editing = () => play(createInitialPortalBuilderModel(view()), { type: 'start_editing' });

describe('editing a dashboard', () => {
  it('adds an element, which opens its settings', () => {
    const model = play(editing(), { type: 'add_widget', widgetType: 'markdown_note' });
    expect(idsOf(model)).toEqual(['w-1', 'w-5', 'w-2', 'w-6']);
    expect(model.panel).toEqual({ kind: 'widget', id: 'w-6' });
    expect(isDirty(model)).toBe(true);
  });

  it('puts a copy right after the original', () => {
    const model = play(editing(), { type: 'duplicate_widget', id: 'w-5' });
    expect(idsOf(model)).toEqual(['w-1', 'w-5', 'w-6', 'w-2']);
    expect(model.draft.widgets[2]?.type).toBe('problems');
  });

  it('removes an element and closes its settings', () => {
    const model = play(
      editing(),
      { type: 'open_panel', panel: { kind: 'widget', id: 'w-5' } },
      { type: 'remove_widget', id: 'w-5' },
    );
    expect(idsOf(model)).toEqual(['w-1', 'w-2']);
    expect(model.panel).toEqual({ kind: 'gallery' });
  });

  it('moves with the buttons and by dragging, never past the ends', () => {
    const model = editing();
    expect(play(model, { type: 'move_widget', id: 'w-1', by: -1 })).toBe(model);
    expect(idsOf(play(model, { type: 'move_widget', id: 'w-1', by: 1 }))).toEqual(['w-5', 'w-1', 'w-2']);
    const dropped = play(
      model,
      { type: 'drag_start', id: 'w-2' },
      { type: 'drag_over', id: 'w-5' },
      { type: 'drag_over', id: 'w-1' },
      { type: 'drop' },
    );
    expect(idsOf(dropped)).toEqual(['w-2', 'w-1', 'w-5']);
    expect([dropped.dragId, dropped.dropId]).toEqual([null, null]);
    expect(isDirty(play(model, { type: 'drag_start', id: 'w-2' }, { type: 'drag_end' }))).toBe(false);
  });

  it('changes the title, the size, the place and the settings of one element', () => {
    const model = play(
      editing(),
      { type: 'update_widget', id: 'w-5', patch: { title: 'Now', width: 40, height: 3, scope: { realm: 'Paris' } } },
      { type: 'update_widget_config', id: 'w-5', patch: { limit: 3 } },
      { type: 'update_widget', id: 'gone', patch: { title: 'x' } },
    );
    expect(model.draft.widgets[1]).toEqual({
      id: 'w-5',
      type: 'problems',
      title: 'Now',
      width: 12,
      height: 3,
      scope: { realm: 'Paris' },
      config: { limit: 3 },
    });
    const everywhere = play(model, { type: 'update_widget', id: 'w-5', patch: { scope: {} } });
    expect(everywhere.draft.widgets[1]).not.toHaveProperty('scope');
  });

  it('has nothing to save once a change is undone by hand', () => {
    const wider = play(editing(), { type: 'update_widget', id: 'w-5', patch: { width: 8 } });
    expect(isDirty(wider)).toBe(true);
    expect(isDirty(play(wider, { type: 'update_widget', id: 'w-5', patch: { width: 6 } }))).toBe(false);
  });

  it('goes back to what is saved on Cancel', () => {
    const model = play(
      editing(),
      { type: 'set_range', range: '7d' },
      { type: 'set_scope', scope: { realm: 'Paris' } },
      { type: 'remove_widget', id: 'w-1' },
      { type: 'cancel_editing' },
    );
    expect(model.editing).toBe(false);
    expect(isDirty(model)).toBe(false);
    expect(idsOf(model)).toEqual(['w-1', 'w-5', 'w-2']);
    expect(model.draft.range).toBe('6h');
  });
});

describe('what the server holds', () => {
  const newer = view({
    updated_at: '2027-01-01T00:05:00Z',
    layout: { version: 2, widgets: [{ id: 'w-9', type: 'sla_summary', width: 6 }] },
  });

  it('comes on screen, except over what is being changed', () => {
    expect(idsOf(play(createInitialPortalBuilderModel(view()), { type: 'sync_from_server', view: newer }))).toEqual(['w-9']);
    const changed = play(editing(), { type: 'add_widget', widgetType: 'events' });
    expect(play(changed, { type: 'sync_from_server', view: newer })).toBe(changed);
  });

  it('replaces everything when it is another dashboard', () => {
    const changed = play(editing(), { type: 'add_widget', widgetType: 'events' });
    const other = play(changed, { type: 'sync_from_server', view: view({ id: 'portal-2' }) });
    expect(other).toMatchObject({ viewId: 'portal-2', editing: false });
    expect(isDirty(other)).toBe(false);
  });

  it('keeps the changes when saving fails, and ends the edition when it works', () => {
    const failed = play(
      editing(),
      { type: 'add_widget', widgetType: 'events' },
      { type: 'save_started' },
      { type: 'save_failed', message: 'permission denied' },
    );
    expect(failed).toMatchObject({ editing: true, saveError: 'permission denied' });
    expect(isDirty(failed)).toBe(true);
    const saved = play(failed, { type: 'save_started' }, { type: 'save_succeeded' });
    expect(saved).toMatchObject({ editing: false, saveError: null });
    expect(isDirty(saved)).toBe(false);
    expect(saved.draft.widgets).toHaveLength(4);
  });
});
