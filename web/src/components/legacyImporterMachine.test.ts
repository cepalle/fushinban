// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { MigrateConfigResponse, MigrationReport } from '../api/types';
import { phrase } from '../i18n/i18n';
import {
  DEFAULT_LEGACY_TARGET_PATH,
  LEGACY_SAMPLE_CFG,
  createInitialLegacyImporterModel,
  updateLegacyImporter,
} from './legacyImporterMachine';

const validReport: MigrationReport = {
  source_format: 'shinken-2.x',
  interval_length: 60,
  files_read: 1,
  blocks_read: 3,
  conversions: [],
  warnings: [],
  files: [],
  combined_cfg: 'define host { host_name web-01 }',
  validation: { valid: true, hash: 'deadbeef' },
  object_counts: { hosts: 1 },
};

describe('legacyImporterMachine', () => {
  it('analyzes inline text, ignores stale epochs, and imports into live Arbiter', () => {
    let m = createInitialLegacyImporterModel();
    expect(m.content).toBe(LEGACY_SAMPLE_CFG);
    expect(m.targetPath).toBe(DEFAULT_LEGACY_TARGET_PATH);

    // Cannot apply before a valid report exists
    expect(updateLegacyImporter(m, { type: 'request_convert', apply: true })).toBe(m);

    m = updateLegacyImporter(m, { type: 'request_convert', apply: false });
    expect(m.op.kind).toBe('running');
    if (m.op.kind === 'running') {
      expect(m.op.payload).toMatchObject({
        filename: 'legacy.cfg',
        convert_plugins: true,
        apply: false,
      });
    }

    // Stale response ignored
    const resp: MigrateConfigResponse = { ok: true, applied: false, report: validReport };
    expect(updateLegacyImporter(m, { type: 'convert_succeeded', epoch: 999, response: resp })).toBe(
      m,
    );

    m = updateLegacyImporter(m, { type: 'convert_succeeded', epoch: m.epoch, response: resp });
    expect(m.op.kind).toBe('idle');
    expect(m.report).toBe(validReport);
    expect(m.notice).toBeNull();

    // Now apply succeeds and sets toast notice
    m = updateLegacyImporter(m, { type: 'set_target_path', value: 'packs/custom.cfg' });
    m = updateLegacyImporter(m, { type: 'request_convert', apply: true });
    expect(m.op.kind).toBe('running');

    const applyResp: MigrateConfigResponse = {
      ok: true,
      applied: true,
      path: 'packs/custom.cfg',
      config_hash: 'cafebabe',
      report: validReport,
    };
    m = updateLegacyImporter(m, {
      type: 'convert_succeeded',
      epoch: m.epoch,
      response: applyResp,
    });
    expect(m.notice).toEqual({
      kind: 'success',
      message: phrase(
        'Imported converted configuration into {path} & hot-reloaded Arbiter (hash {hash}).',
        { path: 'packs/custom.cfg', hash: 'cafebabe' },
      ),
    });
  });

  it('tracks uploaded .cfg bundles, removes individual files, and resets on load_sample', () => {
    let m = createInitialLegacyImporterModel();
    m = updateLegacyImporter(m, {
      type: 'files_uploaded',
      files: { 'a.cfg': '# a', 'b.cfg': '# b' },
      errorMessage: 'bad.txt: only .cfg files are supported',
    });
    expect(Object.keys(m.uploadedFiles)).toEqual(['a.cfg', 'b.cfg']);
    expect(m.notice?.kind).toBe('error');

    m = updateLegacyImporter(m, { type: 'remove_uploaded_file', name: 'a.cfg' });
    expect(Object.keys(m.uploadedFiles)).toEqual(['b.cfg']);

    m = updateLegacyImporter(m, { type: 'request_convert', apply: false });
    expect(m.op.kind === 'running' && m.op.payload.files).toEqual({ 'b.cfg': '# b' });

    m = updateLegacyImporter(m, {
      type: 'convert_failed',
      epoch: m.epoch,
      message: 'server error',
    });
    expect(m.op.kind).toBe('idle');
    expect(m.notice).toEqual({ kind: 'error', message: 'server error' });

    m = updateLegacyImporter(m, { type: 'load_sample' });
    expect(m.uploadedFiles).toEqual({});
    expect(m.content).toBe(LEGACY_SAMPLE_CFG);
    expect(m.notice).toBeNull();
  });
});
