// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { DiscoveryRun } from '../api/types';
import { phrase, show } from '../i18n/i18n';
import {
  createInitialDiscoveryModel,
  isApplyingConfig,
  selectActiveRun,
  selectAllRuns,
  updateDiscoveryModel,
} from './discoveryMachine';

const sampleRun: DiscoveryRun = {
  id: 'run-42',
  targets: '10.0.0.10',
  ports: [80, 443],
  triggered_by: 'admin',
  started_at: '2027-01-01T00:00:00Z',
  completed_at: '2027-01-01T00:00:01Z',
  hosts_found: 1,
  results: [
    { address: '10.0.0.10', hostname: 'app-10', open_ports: [80], host_template: 'generic-host' },
  ],
  generated_cfg: 'define host { host_name app-10 }',
};

describe('discoveryMachine', () => {
  it('validates targets & ports on submit_scan and ignores stale scan responses via scanEpoch', () => {
    let m = createInitialDiscoveryModel();
    m = updateDiscoveryModel(m, { type: 'set_targets', value: '   ' });
    m = updateDiscoveryModel(m, { type: 'submit_scan', isAdmin: true });
    expect(m.runOp).toEqual({
      kind: 'idle',
      error: phrase('Enter at least one target IP, hostname, or CIDR block.'),
    });

    m = updateDiscoveryModel(m, { type: 'set_targets', value: '10.0.0.0/24' });
    m = updateDiscoveryModel(m, { type: 'set_ports_input', value: '80,bad' });
    m = updateDiscoveryModel(m, { type: 'submit_scan', isAdmin: true });
    expect(m.runOp).toEqual({ kind: 'idle', error: phrase('Invalid port value: "{port}"', { port: 'bad' }) });

    m = updateDiscoveryModel(m, { type: 'set_ports_input', value: '80, 443' });
    const scan1 = updateDiscoveryModel(m, { type: 'submit_scan', isAdmin: true });
    expect(scan1.runOp).toEqual({
      kind: 'scanning',
      epoch: 1,
      targets: '10.0.0.0/24',
      ports: [80, 443],
    });

    // Launch a second scan before first finishes
    const scan2 = updateDiscoveryModel(scan1, { type: 'submit_scan', isAdmin: true });
    expect(scan2.scanEpoch).toBe(2);

    // Stale epoch 1 result is ignored
    expect(updateDiscoveryModel(scan2, { type: 'scan_succeeded', epoch: 1, run: sampleRun })).toBe(
      scan2,
    );

    // Current epoch 2 succeeds
    const done = updateDiscoveryModel(scan2, { type: 'scan_succeeded', epoch: 2, run: sampleRun });
    expect(done.runOp).toEqual({ kind: 'idle', error: '' });
    expect(done.latestRun).toBe(sampleRun);
    expect(done.selectedRunId).toBe('run-42');
    expect(selectActiveRun(selectAllRuns(done.latestRun, []), done.selectedRunId)).toBe(sampleRun);
  });

  it('validates inventory JSON with Zod on submit_analyze and transitions cleanly', () => {
    let m = createInitialDiscoveryModel();
    m = updateDiscoveryModel(m, { type: 'set_inventory_json', value: '[]' });
    m = updateDiscoveryModel(m, { type: 'submit_analyze', isAdmin: true });
    expect(m.runOp).toEqual({
      kind: 'idle',
      error: phrase('Provide a non-empty JSON array of assets.'),
    });

    m = updateDiscoveryModel(m, {
      type: 'set_inventory_json',
      value: JSON.stringify([{ host_name: 'web-01', address: '10.0.0.5', open_ports: [80] }]),
    });
    m = updateDiscoveryModel(m, { type: 'submit_analyze', isAdmin: true });
    expect(m.runOp.kind).toBe('analyzing');
    if (m.runOp.kind === 'analyzing') {
      expect(m.runOp.assets).toEqual([{ host_name: 'web-01', address: '10.0.0.5', open_ports: [80] }]);
    }

    m = updateDiscoveryModel(m, {
      type: 'analyze_succeeded',
      epoch: m.scanEpoch,
      run: sampleRun,
    });
    expect(m.runOp).toEqual({ kind: 'idle', error: '' });
    expect(m.selectedRunId).toBe('run-42');
  });

  it('cancels stale validation when switching runs via validateEpoch', () => {
    let m = createInitialDiscoveryModel();
    m = updateDiscoveryModel(m, { type: 'request_validate', run: sampleRun });
    expect(m.validation.kind).toBe('validating');
    const valEpoch = m.validateEpoch;

    // Switching run bumps validateEpoch and resets validation/copy/apply
    m = updateDiscoveryModel(m, { type: 'select_run', runId: 'run-other' });
    expect(m.validation).toEqual({ kind: 'idle' });
    expect(m.validateEpoch).toBe(valEpoch + 1);

    // Stale validation response is ignored
    expect(
      updateDiscoveryModel(m, {
        type: 'validate_succeeded',
        epoch: valEpoch,
        result: { valid: true, hash: 'old' },
      }),
    ).toBe(m);
  });

  it('clears completed and in-flight sandbox validation via clear_validation when host selection changes', () => {
    let m = createInitialDiscoveryModel();
    m = updateDiscoveryModel(m, { type: 'request_validate', run: sampleRun });
    const firstEpoch = m.validateEpoch;
    m = updateDiscoveryModel(m, {
      type: 'validate_succeeded',
      epoch: firstEpoch,
      result: { valid: true, hash: 'h-valid' },
    });
    expect(m.validation).toEqual({ kind: 'done', result: { valid: true, hash: 'h-valid' } });

    m = updateDiscoveryModel(m, { type: 'clear_validation' });
    expect(m.validation).toEqual({ kind: 'idle' });
    expect(m.validateEpoch).toBe(firstEpoch + 1);

    // Also invalidates an in-flight validation request
    m = updateDiscoveryModel(m, { type: 'request_validate', run: sampleRun });
    const inFlightEpoch = m.validateEpoch;
    m = updateDiscoveryModel(m, { type: 'clear_validation' });
    expect(
      updateDiscoveryModel(m, {
        type: 'validate_succeeded',
        epoch: inFlightEpoch,
        result: { valid: true, hash: 'stale' },
      }),
    ).toBe(m);
  });

  it('steps through 3-step apply (validating -> checking_existing -> saving) and handles failures', () => {
    let m = createInitialDiscoveryModel();
    m = updateDiscoveryModel(m, { type: 'toggle_apply_form', run: sampleRun });
    expect(m.apply.open).toBe(true);
    expect(m.apply.path).toBe('discovery-run-42.cfg');

    // Invalid extension rejected
    m = updateDiscoveryModel(m, { type: 'set_apply_path', path: 'bad.txt' });
    m = updateDiscoveryModel(m, { type: 'submit_apply', isAdmin: true, run: sampleRun });
    expect(isApplyingConfig(m.apply.op)).toBe(false);
    expect(show(m.apply.error)).toContain('.cfg');

    // Valid path starts Step 1: validating
    m = updateDiscoveryModel(m, { type: 'set_apply_path', path: 'discovery-run-42.cfg' });
    m = updateDiscoveryModel(m, { type: 'submit_apply', isAdmin: true, run: sampleRun });
    expect(m.apply.op.step).toBe('validating');
    expect(isApplyingConfig(m.apply.op)).toBe(true);
    const epoch = m.applyEpoch;

    // Step 1 succeeds -> Step 2: checking_existing
    m = updateDiscoveryModel(m, {
      type: 'apply_validated',
      epoch,
      result: { valid: true, hash: 'h1' },
    });
    expect(m.apply.op.step).toBe('checking_existing');
    expect(m.validation).toEqual({ kind: 'done', result: { valid: true, hash: 'h1' } });

    // Step 2 succeeds with SHA -> Step 3: saving with expectedSha256
    m = updateDiscoveryModel(m, {
      type: 'apply_existing_checked',
      epoch,
      expectedSha256: 'deadbeef1234',
    });
    expect(m.apply.op).toEqual({
      step: 'saving',
      epoch,
      path: 'discovery-run-42.cfg',
      content: sampleRun.generated_cfg,
      message: 'Apply discovery scan run-42 (10.0.0.10)',
      expectedSha256: 'deadbeef1234',
    });

    // Step 3 succeeds -> closes form and displays success banner
    m = updateDiscoveryModel(m, {
      type: 'apply_saved',
      epoch,
      response: {
        ok: true,
        path: 'discovery-run-42.cfg',
        sha256: 'newsha567890abcd',
        config_hash: 'cfg-2',
      },
    });
    expect(m.apply.open).toBe(false);
    expect(m.apply.op).toEqual({ step: 'idle' });
    expect(show(m.apply.success)).toBe('Applied discovery-run-42.cfg · SHA-256 newsha567890 · config cfg-2');

    // Failed validation aborts before Step 2
    m = updateDiscoveryModel(m, { type: 'toggle_apply_form', run: sampleRun });
    m = updateDiscoveryModel(m, { type: 'submit_apply', isAdmin: true, run: sampleRun });
    m = updateDiscoveryModel(m, {
      type: 'apply_validated',
      epoch: m.applyEpoch,
      result: { valid: false, errors: [{ message: 'bad syntax' }] },
    });
    expect(m.apply.op).toEqual({ step: 'idle' });
    expect(show(m.apply.error)).toBe('Validation failed; generated configuration was not applied.');
  });

  it('tracks copy banner transitions cleanly', () => {
    let m = createInitialDiscoveryModel();
    m = updateDiscoveryModel(m, { type: 'copy_succeeded' });
    expect(m.copy).toEqual({ kind: 'copied' });
    m = updateDiscoveryModel(m, { type: 'copy_reset' });
    expect(m.copy).toEqual({ kind: 'idle' });
    m = updateDiscoveryModel(m, { type: 'copy_failed', message: 'denied' });
    expect(m.copy).toEqual({ kind: 'error', message: 'denied' });
  });
});
