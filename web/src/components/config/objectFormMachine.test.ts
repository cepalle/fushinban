// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { RenderBlockResponse } from '../../api/enterprise';
import { phrase } from '../../i18n/i18n';
import {
  createInitialObjectFormModel,
  getFreshPreview,
  isRenderingPreview,
  isStagingDraft,
  parseBulkTargetNames,
  updateObjectForm,
} from './objectFormMachine';

function makeRenderResponse(overrides: Partial<RenderBlockResponse> = {}): RenderBlockResponse {
  return {
    path: 'hosts.cfg',
    matched: false,
    previous_content: '',
    content: 'define host {\n  host_name web-01\n}\n',
    expected_sha256: 'sha-1',
    diff: '+host_name web-01',
    ...overrides,
  };
}

describe('objectFormMachine', () => {
  it('invalidates stale previews when fields or targetPath change and ignores out-of-date renders', () => {
    let m = createInitialObjectFormModel();
    m = updateObjectForm(m, { type: 'set_field', key: 'host_name', value: 'old' });
    const v1 = m.version;
    expect(v1).toBe(1);

    // Start rendering v1
    m = updateObjectForm(m, { type: 'request_preview' });
    expect(m.preview.tag).toBe('rendering');
    expect(isRenderingPreview(m)).toBe(true);

    // User edits form while v1 render is still in flight
    m = updateObjectForm(m, { type: 'set_field', key: 'host_name', value: 'new' });
    expect(m.version).toBe(2);
    expect(m.preview).toEqual({ tag: 'stale' });
    expect(getFreshPreview(m)).toBeNull();

    // Stale v1 render result is ignored
    const afterStale = updateObjectForm(m, {
      type: 'render_succeeded',
      version: v1,
      data: makeRenderResponse({ content: 'host_name old' }),
    });
    expect(afterStale).toBe(m);
    expect(getFreshPreview(afterStale)).toBeNull();
  });

  it('transitions stale -> rendering -> creating_draft cleanly when Stage into Draft is clicked', () => {
    let m = createInitialObjectFormModel();
    m = updateObjectForm(m, { type: 'set_field', key: 'host_name', value: 'app-09' });
    m = updateObjectForm(m, { type: 'set_target_path', path: 'other.cfg' });

    // Clicking Stage into Draft on a stale preview sets stageWhenReady and enters rendering
    m = updateObjectForm(m, { type: 'request_stage_draft' });
    expect(m.stageWhenReady).toBe(true);
    expect(m.preview.tag).toBe('rendering');
    expect(isStagingDraft(m)).toBe(true);
    if (m.preview.tag === 'rendering') {
      expect(m.preview.request.path).toBe('other.cfg');
      expect(m.preview.request.directives.host_name).toBe('app-09');
    }

    // When render finishes for current version, transitions immediately to creating_draft
    const previewData = makeRenderResponse({ path: 'other.cfg', content: 'host_name app-09' });
    m = updateObjectForm(m, {
      type: 'render_succeeded',
      version: m.version,
      data: previewData,
    });
    expect(m.stageWhenReady).toBe(false);
    expect(m.preview).toEqual({ tag: 'fresh', version: m.version, data: previewData });
    expect(m.staging.tag).toBe('creating_draft');
    if (m.staging.tag === 'creating_draft') {
      expect(m.staging.payload.title).toBe('Add host app-09');
      expect(m.staging.payload.changes[0]).toMatchObject({
        path: 'other.cfg',
        content: 'host_name app-09',
      });
    }

    // Completing draft creation returns staging to idle and sets success notice
    m = updateObjectForm(m, {
      type: 'stage_draft_succeeded',
      version: m.version,
      draftId: 'draft-123',
      title: 'Add host app-09',
    });
    expect(m.staging).toEqual({ tag: 'idle' });
    expect(isStagingDraft(m)).toBe(false);
    expect(m.notice).toEqual({
      kind: 'success',
      message: phrase('Staged draft "{title}" ({id}).', { title: 'Add host app-09', id: 'draft-123' }),
    });
  });

  it('stages immediately without re-rendering when preview is already fresh for the current version', () => {
    let m = createInitialObjectFormModel();
    m = updateObjectForm(m, { type: 'set_field', key: 'host_name', value: 'web-01' });
    m = updateObjectForm(m, { type: 'request_preview' });
    const data = makeRenderResponse({ matched: true });
    m = updateObjectForm(m, { type: 'render_succeeded', version: m.version, data });
    expect(m.staging).toEqual({ tag: 'idle' });

    m = updateObjectForm(m, { type: 'request_stage_draft' });
    expect(m.staging.tag).toBe('creating_draft');
    expect(m.stageWhenReady).toBe(false);
    if (m.staging.tag === 'creating_draft') {
      expect(m.staging.payload.title).toBe('Update host web-01');
    }
  });

  it('attaches stageWhenReady to an in-flight render and aborts cleanly on render_failed', () => {
    let m = createInitialObjectFormModel();
    m = updateObjectForm(m, { type: 'set_field', key: 'host_name', value: 'web-01' });
    m = updateObjectForm(m, { type: 'request_preview' });
    m = updateObjectForm(m, { type: 'request_stage_draft' });
    expect(m.stageWhenReady).toBe(true);
    expect(m.preview.tag).toBe('rendering');

    m = updateObjectForm(m, {
      type: 'render_failed',
      version: m.version,
      message: 'invalid directive',
    });
    expect(m.preview).toEqual({ tag: 'stale' });
    expect(m.stageWhenReady).toBe(false);
    expect(m.staging).toEqual({ tag: 'idle' });
    expect(m.notice).toEqual({ kind: 'error', message: 'invalid directive' });
  });

  it('switches object types with template register=0 default, deduplicates templates, and loads provenance local fields', () => {
    let m = createInitialObjectFormModel();
    m = updateObjectForm(m, { type: 'select_object_type', objectType: 'template' });
    expect(m.targetPath).toBe('templates.cfg');
    expect(m.fields).toEqual({ register: '0' });

    m = updateObjectForm(m, { type: 'append_template', template: 'linux-base' });
    expect(m.fields.use).toBe('linux-base');
    const dup = updateObjectForm(m, { type: 'append_template', template: 'linux-base' });
    expect(dup).toBe(m);

    m = updateObjectForm(m, { type: 'append_template', template: 'http-base' });
    expect(m.fields.use).toBe('linux-base,http-base');

    m = updateObjectForm(m, {
      type: 'provenance_loaded',
      provenance: {
        type: 'host',
        name: 'app-09',
        file: 'custom/app.cfg',
        line: 10,
        templates: ['linux-base'],
        fields: [
          { key: 'check_command', value: 'check_icmp', source_type: 'template', source_name: 'linux-base' },
          { key: 'host_name', value: 'app-09', source_type: 'local', source_name: 'app-09' },
        ],
      },
    });
    expect(m.targetPath).toBe('custom/app.cfg');
    expect(m.fields).toEqual({ host_name: 'app-09' });
    expect(m.preview).toEqual({ tag: 'stale' });
  });

  it('parses bulk target names across newlines and commas', () => {
    expect(parseBulkTargetNames('web-01, web-02\napp-01\r\n  , db-01 ')).toEqual([
      'web-01',
      'web-02',
      'app-01',
      'db-01',
    ]);
  });
});
