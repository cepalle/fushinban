// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { ConfigRevision } from '../../api/types';
import { show } from '../../i18n/i18n';
import {
  NEW_FILE_TEMPLATE,
  activeTargetPath,
  createInitialConfigEditorModel,
  hasLoadedSelectedFile,
  isConfigEditorDirty,
  isConflictErrorCode,
  pendingIntentLabel,
  updateConfigEditor,
} from './configEditorMachine';

const sampleRevision: ConfigRevision = {
  id: 42,
  path: 'hosts.cfg',
  content: '# new',
  previous_content: '# old',
  author: 'admin',
  message: 'Update hosts',
  sha256: 'deadbeef1234',
  created_at: '2027-01-01T00:00:00Z',
};

describe('configEditorMachine', () => {
  it('loads a file and ignores stale out-of-order load responses via monotonic epoch', () => {
    const m0 = createInitialConfigEditorModel();
    const m1 = updateConfigEditor(m0, { type: 'select_file', path: 'a.cfg' });
    expect(m1.epoch).toBe(1);
    expect(m1.operation).toEqual({ kind: 'loading', epoch: 1, path: 'a.cfg' });
    expect(hasLoadedSelectedFile(m1)).toBe(false);

    // Switch to b.cfg before a.cfg finishes loading
    const m2 = updateConfigEditor(m1, { type: 'select_file', path: 'b.cfg' });
    expect(m2.epoch).toBe(2);
    expect(m2.operation).toEqual({ kind: 'loading', epoch: 2, path: 'b.cfg' });

    // b.cfg finishes first
    const m3 = updateConfigEditor(m2, {
      type: 'load_succeeded',
      epoch: 2,
      fallbackPath: 'b.cfg',
      entry: {
        path: 'b.cfg',
        content: '# file B',
        sha256: 'sha-b',
        size: 8,
        updated_at: '2027-01-01T00:00:00Z',
      },
    });
    expect(m3.operation).toEqual({ kind: 'idle' });
    expect(m3.editorContent).toBe('# file B');
    expect(hasLoadedSelectedFile(m3)).toBe(true);
    expect(isConfigEditorDirty(m3)).toBe(false);

    // Stale a.cfg response (epoch 1) is completely ignored
    const m4 = updateConfigEditor(m3, {
      type: 'load_succeeded',
      epoch: 1,
      fallbackPath: 'a.cfg',
      entry: {
        path: 'a.cfg',
        content: '# stale A',
        sha256: 'sha-a',
        size: 9,
        updated_at: '2027-01-01T00:00:00Z',
      },
    });
    expect(m4).toBe(m3);
    expect(m4.editorContent).toBe('# file B');
  });

  it('guards dirty edits with declarative pendingIntent for select_file, new_file, and rollback', () => {
    let m = createInitialConfigEditorModel();
    m = updateConfigEditor(m, { type: 'select_file', path: 'hosts.cfg' });
    m = updateConfigEditor(m, {
      type: 'load_succeeded',
      epoch: m.epoch,
      fallbackPath: 'hosts.cfg',
      entry: {
        path: 'hosts.cfg',
        content: '# orig',
        sha256: 'sha-1',
        size: 6,
        updated_at: '2027-01-01T00:00:00Z',
      },
    });
    m = updateConfigEditor(m, { type: 'set_editor_content', content: '# modified' });
    expect(isConfigEditorDirty(m)).toBe(true);

    // Request select_file -> sets pendingIntent instead of discarding
    const pendingSelect = updateConfigEditor(m, { type: 'select_file', path: 'other.cfg' });
    expect(pendingSelect.pendingIntent).toEqual({ kind: 'select_file', path: 'other.cfg' });
    expect(pendingSelect.pendingIntent && show(pendingIntentLabel(pendingSelect.pendingIntent))).toBe(
      'switch to other.cfg',
    );
    expect(pendingSelect.selectedPath).toBe('hosts.cfg');

    // Dismiss keeps edits intact
    const dismissed = updateConfigEditor(pendingSelect, { type: 'dismiss_pending_intent' });
    expect(dismissed.pendingIntent).toBeNull();
    expect(dismissed.editorContent).toBe('# modified');

    // Confirm select_file loads target
    const confirmedSelect = updateConfigEditor(pendingSelect, {
      type: 'confirm_pending_intent',
      isAdmin: true,
    });
    expect(confirmedSelect.pendingIntent).toBeNull();
    expect(confirmedSelect.operation).toEqual({
      kind: 'loading',
      epoch: pendingSelect.epoch + 1,
      path: 'other.cfg',
    });

    // Pending new_file
    const pendingNew = updateConfigEditor(m, { type: 'start_new_file' });
    expect(pendingNew.pendingIntent).toEqual({ kind: 'new_file' });
    expect(pendingNew.pendingIntent && show(pendingIntentLabel(pendingNew.pendingIntent))).toBe(
      'create a new .cfg file',
    );
    const confirmedNew = updateConfigEditor(pendingNew, {
      type: 'confirm_pending_intent',
      isAdmin: true,
    });
    expect(confirmedNew.creatingNew).toBe(true);
    expect(confirmedNew.editorContent).toBe(NEW_FILE_TEMPLATE);
    expect(isConfigEditorDirty(confirmedNew)).toBe(false);

    // Pending rollback
    const pendingRollback = updateConfigEditor(m, {
      type: 'request_rollback',
      revision: sampleRevision,
      isAdmin: true,
    });
    expect(pendingRollback.pendingIntent).toEqual({ kind: 'rollback', revision: sampleRevision });
    expect(pendingRollback.pendingIntent && show(pendingIntentLabel(pendingRollback.pendingIntent))).toBe(
      'roll back to revision #42',
    );
    const confirmedRollback = updateConfigEditor(pendingRollback, {
      type: 'confirm_pending_intent',
      isAdmin: true,
    });
    expect(confirmedRollback.operation).toEqual({
      kind: 'rolling_back',
      epoch: pendingRollback.epoch + 1,
      revisionId: 42,
      path: 'hosts.cfg',
    });
  });

  it('validates save paths, sends expected_sha256, records savedAtIso from Msg, and surfaces 409 conflicts', () => {
    let m = createInitialConfigEditorModel();
    m = updateConfigEditor(m, { type: 'start_new_file' });
    expect(activeTargetPath(m)).toBe('');

    const emptyPathErr = updateConfigEditor(m, { type: 'request_save', canEditConfig: true });
    expect(emptyPathErr.operation).toEqual({ kind: 'idle' });
    expect(show(emptyPathErr.saveError)).toContain('required');

    m = updateConfigEditor(m, { type: 'set_new_file_path', path: 'bad.txt' });
    const badExtErr = updateConfigEditor(m, { type: 'request_save', canEditConfig: true });
    expect(show(badExtErr.saveError)).toContain('.cfg');

    m = updateConfigEditor(m, { type: 'set_new_file_path', path: 'custom.cfg' });
    m = updateConfigEditor(m, { type: 'set_editor_content', content: '# custom' });
    const savingNew = updateConfigEditor(m, { type: 'request_save', canEditConfig: true });
    expect(savingNew.operation).toEqual({
      kind: 'saving',
      epoch: m.epoch + 1,
      request: {
        path: 'custom.cfg',
        content: '# custom',
        message: 'Create custom.cfg',
      },
    });

    const saved = updateConfigEditor(savingNew, {
      type: 'save_succeeded',
      epoch: savingNew.epoch,
      savedAtIso: '2027-02-03T04:05:06.000Z',
      response: {
        ok: true,
        path: 'custom.cfg',
        sha256: 'abcdef1234567890',
        config_hash: 'cfg-99',
        message: 'reloaded',
      },
    });
    expect(saved.operation).toEqual({ kind: 'idle' });
    expect(saved.creatingNew).toBe(false);
    expect(saved.loadedSha).toBe('abcdef1234567890');
    expect(saved.loadedUpdatedAt).toBe('2027-02-03T04:05:06.000Z');
    expect(show(saved.saveSuccess)).toContain('Saved custom.cfg & reloaded Arbiter');
    expect(isConfigEditorDirty(saved)).toBe(false);

    // Updating existing file sends optimistic lock expected_sha256 and handles conflict failure
    const savingUpdate = updateConfigEditor(saved, { type: 'request_save', canEditConfig: true });
    expect(savingUpdate.operation).toEqual({
      kind: 'saving',
      epoch: saved.epoch + 1,
      request: {
        path: 'custom.cfg',
        content: '# custom',
        message: 'Update custom.cfg',
        expected_sha256: 'abcdef1234567890',
      },
    });

    const conflicted = updateConfigEditor(savingUpdate, {
      type: 'save_failed',
      epoch: savingUpdate.epoch,
      message: 'file changed remotely',
      code: 'conflict',
      issues: [{ message: 'sha mismatch' }],
    });
    expect(conflicted.operation).toEqual({ kind: 'idle' });
    expect(isConflictErrorCode(conflicted.saveErrorCode)).toBe(true);
    expect(conflicted.saveIssues).toHaveLength(1);

    const reloading = updateConfigEditor(conflicted, { type: 'reload_selected_file' });
    expect(reloading.operation).toEqual({
      kind: 'loading',
      epoch: conflicted.epoch + 1,
      path: 'custom.cfg',
    });
  });

  it('reloads active file automatically when rollback_succeeded targets the selected path', () => {
    let m = createInitialConfigEditorModel();
    m = updateConfigEditor(m, { type: 'select_file', path: 'hosts.cfg' });
    m = updateConfigEditor(m, {
      type: 'load_succeeded',
      epoch: m.epoch,
      fallbackPath: 'hosts.cfg',
      entry: {
        path: 'hosts.cfg',
        content: '# v2',
        sha256: 'sha-2',
        size: 4,
        updated_at: '2027-01-01T00:00:00Z',
      },
    });

    const rolling = updateConfigEditor(m, {
      type: 'request_rollback',
      revision: sampleRevision,
      isAdmin: true,
    });
    expect(rolling.operation.kind).toBe('rolling_back');

    const afterRollback = updateConfigEditor(rolling, {
      type: 'rollback_succeeded',
      epoch: rolling.epoch,
      response: {
        ok: true,
        path: 'hosts.cfg',
        config_hash: 'cfg-restored',
        message: 'rolled back',
      },
    });
    expect(show(afterRollback.rollbackBanner)).toContain('Rolled back hosts.cfg to revision #42');
    expect(afterRollback.operation).toEqual({
      kind: 'loading',
      epoch: rolling.epoch + 1,
      path: 'hosts.cfg',
    });
  });

  it('deletes the selected file and resets editor state on delete_succeeded', () => {
    let m = createInitialConfigEditorModel();
    m = updateConfigEditor(m, { type: 'select_file', path: 'custom.cfg' });
    m = updateConfigEditor(m, {
      type: 'load_succeeded',
      epoch: m.epoch,
      fallbackPath: 'custom.cfg',
      entry: {
        path: 'custom.cfg',
        content: '# custom',
        sha256: 'sha-del',
        size: 8,
        updated_at: '2027-01-01T00:00:00Z',
      },
    });
    m = updateConfigEditor(m, { type: 'prompt_delete' });
    expect(m.confirmDelete).toBe(true);

    const deleting = updateConfigEditor(m, { type: 'confirm_delete', canEditConfig: true });
    expect(deleting.operation).toEqual({
      kind: 'deleting',
      epoch: m.epoch + 1,
      path: 'custom.cfg',
      expectedSha256: 'sha-del',
    });

    const deleted = updateConfigEditor(deleting, {
      type: 'delete_succeeded',
      epoch: deleting.epoch,
    });
    expect(deleted.operation).toEqual({ kind: 'idle' });
    expect(deleted.selectedPath).toBe('');
    expect(deleted.loadedPath).toBe('');
    expect(deleted.confirmDelete).toBe(false);
    expect(show(deleted.saveSuccess)).toBe('Deleted custom.cfg and reloaded configuration.');
  });

  it('runs dry-run validation with monotonic epoch guarding and clears result on subsequent edits', () => {
    let m = createInitialConfigEditorModel();
    m = updateConfigEditor(m, { type: 'select_file', path: 'hosts.cfg' });
    m = updateConfigEditor(m, {
      type: 'load_succeeded',
      epoch: m.epoch,
      fallbackPath: 'hosts.cfg',
      entry: {
        path: 'hosts.cfg',
        content: 'define host {\n  host_name web-01\n}\n',
        sha256: 'sha-v1',
        size: 34,
        updated_at: '2027-01-01T00:00:00Z',
      },
    });

    const validating = updateConfigEditor(m, { type: 'request_validate' });
    expect(validating.operation).toEqual({
      kind: 'validating',
      epoch: m.epoch + 1,
      filename: 'hosts.cfg',
      content: 'define host {\n  host_name web-01\n}\n',
    });

    // Stale validation response is ignored
    const staleIgnored = updateConfigEditor(validating, {
      type: 'validate_succeeded',
      epoch: validating.epoch - 1,
      result: { valid: false, errors: [{ message: 'stale' }], warnings: [], counts: {} },
    });
    expect(staleIgnored).toBe(validating);

    const validated = updateConfigEditor(validating, {
      type: 'validate_succeeded',
      epoch: validating.epoch,
      result: {
        valid: false,
        errors: [{ file: 'hosts.cfg', line: 2, message: 'missing address' }],
        warnings: [],
        counts: { hosts: 1 },
      },
    });
    expect(validated.operation).toEqual({ kind: 'idle' });
    expect(validated.validationResult?.valid).toBe(false);
    expect(validated.validationResult?.errors).toHaveLength(1);

    // Editing content clears previous dry-run validation result
    const edited = updateConfigEditor(validated, {
      type: 'set_editor_content',
      content: 'define host {\n  host_name web-01\n  address 10.0.0.1\n}\n',
    });
    expect(edited.validationResult).toBeNull();
    expect(edited.validationError).toBe('');
  });
});
