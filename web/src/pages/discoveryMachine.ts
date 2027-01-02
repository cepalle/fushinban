// SPDX-License-Identifier: AGPL-3.0-or-later

import type { InventoryAsset } from '../api/enterprise';
import type { DiscoveryRun, SaveConfigFileResponse, ValidationResult } from '../api/types';
import { assertNever } from '../utils/assertNever';
import {
  DEFAULT_INVENTORY_JSON,
  DEFAULT_PORTS,
  parseInventoryAssetsJson,
  parsePorts,
} from '../utils/discoveryParsers';
import { type DisplayText, phrase } from '../i18n/i18n';

export type DiscoveryRunOp =
  | { readonly kind: 'idle'; readonly error: DisplayText }
  | {
      readonly kind: 'scanning';
      readonly epoch: number;
      readonly targets: string;
      readonly ports?: readonly number[];
    }
  | {
      readonly kind: 'analyzing';
      readonly epoch: number;
      readonly assets: readonly InventoryAsset[];
    };

export type CopyBannerState =
  | { readonly kind: 'idle' }
  | { readonly kind: 'copied' }
  | { readonly kind: 'error'; readonly message: DisplayText };

export type ValidationState =
  | { readonly kind: 'idle' }
  | {
      readonly kind: 'validating';
      readonly epoch: number;
      readonly content: string;
      readonly filename: string;
    }
  | { readonly kind: 'done'; readonly result: ValidationResult }
  | { readonly kind: 'error'; readonly message: DisplayText };

export type ApplyStep =
  | { readonly step: 'idle' }
  | {
      readonly step: 'validating';
      readonly epoch: number;
      readonly path: string;
      readonly content: string;
      readonly runId: string;
      readonly runTargets: string;
    }
  | {
      readonly step: 'checking_existing';
      readonly epoch: number;
      readonly path: string;
      readonly content: string;
      readonly runId: string;
      readonly runTargets: string;
    }
  | {
      readonly step: 'saving';
      readonly epoch: number;
      readonly path: string;
      readonly content: string;
      readonly message: string;
      readonly expectedSha256?: string;
    };

export interface ApplyState {
  readonly open: boolean;
  readonly path: string;
  readonly op: ApplyStep;
  readonly success: DisplayText;
  readonly error: DisplayText;
}

export interface DiscoveryModel {
  readonly targets: string;
  readonly portsInput: string;
  readonly inventoryJson: string;
  readonly scanEpoch: number;
  readonly validateEpoch: number;
  readonly applyEpoch: number;
  readonly runOp: DiscoveryRunOp;
  readonly latestRun: DiscoveryRun | null;
  readonly selectedRunId: string | null;
  readonly copy: CopyBannerState;
  readonly validation: ValidationState;
  readonly apply: ApplyState;
}

export type DiscoveryMsg =
  | { readonly type: 'set_targets'; readonly value: string }
  | { readonly type: 'set_ports_input'; readonly value: string }
  | { readonly type: 'set_inventory_json'; readonly value: string }
  | { readonly type: 'submit_scan'; readonly isAdmin: boolean }
  | { readonly type: 'scan_succeeded'; readonly epoch: number; readonly run: DiscoveryRun }
  | { readonly type: 'scan_failed'; readonly epoch: number; readonly message: string }
  | { readonly type: 'submit_analyze'; readonly isAdmin: boolean }
  | { readonly type: 'analyze_succeeded'; readonly epoch: number; readonly run: DiscoveryRun }
  | { readonly type: 'analyze_failed'; readonly epoch: number; readonly message: string }
  | { readonly type: 'select_run'; readonly runId: string }
  | { readonly type: 'copy_succeeded' }
  | { readonly type: 'copy_failed'; readonly message: string }
  | { readonly type: 'copy_reset' }
  | { readonly type: 'request_validate'; readonly run: DiscoveryRun | null; readonly contentOverride?: string }
  | { readonly type: 'clear_validation' }
  | { readonly type: 'validate_succeeded'; readonly epoch: number; readonly result: ValidationResult }
  | { readonly type: 'validate_failed'; readonly epoch: number; readonly message: string }
  | { readonly type: 'toggle_apply_form'; readonly run: DiscoveryRun | null }
  | { readonly type: 'close_apply_form' }
  | { readonly type: 'set_apply_path'; readonly path: string }
  | { readonly type: 'submit_apply'; readonly isAdmin: boolean; readonly run: DiscoveryRun | null; readonly contentOverride?: string }
  | { readonly type: 'apply_validated'; readonly epoch: number; readonly result: ValidationResult }
  | {
      readonly type: 'apply_existing_checked';
      readonly epoch: number;
      readonly expectedSha256?: string;
    }
  | { readonly type: 'apply_saved'; readonly epoch: number; readonly response: SaveConfigFileResponse }
  | { readonly type: 'apply_failed'; readonly epoch: number; readonly message: string };

const INITIAL_APPLY_STATE: ApplyState = {
  open: false,
  path: '',
  op: { step: 'idle' },
  success: '',
  error: '',
};

export function createInitialDiscoveryModel(): DiscoveryModel {
  return {
    targets: '127.0.0.1',
    portsInput: DEFAULT_PORTS,
    inventoryJson: DEFAULT_INVENTORY_JSON,
    scanEpoch: 0,
    validateEpoch: 0,
    applyEpoch: 0,
    runOp: { kind: 'idle', error: '' },
    latestRun: null,
    selectedRunId: null,
    copy: { kind: 'idle' },
    validation: { kind: 'idle' },
    apply: INITIAL_APPLY_STATE,
  };
}

export function isApplyingConfig(op: ApplyStep): boolean {
  switch (op.step) {
    case 'idle':
      return false;
    case 'validating':
    case 'checking_existing':
    case 'saving':
      return true;
    default:
      return assertNever(op, 'DiscoveryModel ApplyStep');
  }
}

export function selectAllRuns(
  latestRun: DiscoveryRun | null,
  persistedRuns: readonly DiscoveryRun[] | undefined,
): readonly DiscoveryRun[] {
  const base = persistedRuns ?? [];
  if (!latestRun) return base;
  if (base.some((r) => r.id === latestRun.id)) return base;
  return [latestRun, ...base];
}

export function selectActiveRun(
  allRuns: readonly DiscoveryRun[],
  selectedRunId: string | null,
): DiscoveryRun | null {
  if (selectedRunId) {
    const found = allRuns.find((r) => r.id === selectedRunId);
    if (found) return found;
  }
  return allRuns[0] ?? null;
}

export function updateDiscoveryModel(
  model: DiscoveryModel,
  msg: DiscoveryMsg,
): DiscoveryModel {
  switch (msg.type) {
    case 'set_targets':
      return { ...model, targets: msg.value };

    case 'set_ports_input':
      return { ...model, portsInput: msg.value };

    case 'set_inventory_json':
      return { ...model, inventoryJson: msg.value };

    case 'submit_scan': {
      if (!msg.isAdmin) return model;
      const cleanTargets = model.targets.trim();
      if (!cleanTargets) {
        return {
          ...model,
          runOp: {
            kind: 'idle',
            error: phrase('Enter at least one target IP, hostname, or CIDR block.'),
          },
        };
      }
      const { ports, error } = parsePorts(model.portsInput);
      if (error) {
        return {
          ...model,
          runOp: { kind: 'idle', error },
        };
      }
      const nextScanEpoch = model.scanEpoch + 1;
      return {
        ...model,
        scanEpoch: nextScanEpoch,
        validateEpoch: model.validateEpoch + 1,
        applyEpoch: model.applyEpoch + 1,
        runOp: {
          kind: 'scanning',
          epoch: nextScanEpoch,
          targets: cleanTargets,
          ...(ports ? { ports } : {}),
        },
        validation: { kind: 'idle' },
        copy: { kind: 'idle' },
        apply: INITIAL_APPLY_STATE,
      };
    }

    case 'scan_succeeded': {
      if (model.runOp.kind !== 'scanning' || model.runOp.epoch !== msg.epoch) {
        return model;
      }
      return {
        ...model,
        runOp: { kind: 'idle', error: '' },
        latestRun: msg.run,
        selectedRunId: msg.run.id,
      };
    }

    case 'scan_failed': {
      if (model.runOp.kind !== 'scanning' || model.runOp.epoch !== msg.epoch) {
        return model;
      }
      return {
        ...model,
        runOp: { kind: 'idle', error: msg.message },
      };
    }

    case 'submit_analyze': {
      if (!msg.isAdmin) return model;
      const parsed = parseInventoryAssetsJson(model.inventoryJson);
      if (!parsed.ok) {
        return {
          ...model,
          runOp: { kind: 'idle', error: parsed.error },
        };
      }
      const nextScanEpoch = model.scanEpoch + 1;
      return {
        ...model,
        scanEpoch: nextScanEpoch,
        validateEpoch: model.validateEpoch + 1,
        applyEpoch: model.applyEpoch + 1,
        runOp: {
          kind: 'analyzing',
          epoch: nextScanEpoch,
          assets: parsed.assets,
        },
        validation: { kind: 'idle' },
        copy: { kind: 'idle' },
        apply: INITIAL_APPLY_STATE,
      };
    }

    case 'analyze_succeeded': {
      if (model.runOp.kind !== 'analyzing' || model.runOp.epoch !== msg.epoch) {
        return model;
      }
      return {
        ...model,
        runOp: { kind: 'idle', error: '' },
        latestRun: msg.run,
        selectedRunId: msg.run.id,
      };
    }

    case 'analyze_failed': {
      if (model.runOp.kind !== 'analyzing' || model.runOp.epoch !== msg.epoch) {
        return model;
      }
      return {
        ...model,
        runOp: { kind: 'idle', error: msg.message },
      };
    }

    case 'select_run':
      return {
        ...model,
        validateEpoch: model.validateEpoch + 1,
        applyEpoch: model.applyEpoch + 1,
        selectedRunId: msg.runId,
        validation: { kind: 'idle' },
        copy: { kind: 'idle' },
        apply: INITIAL_APPLY_STATE,
      };

    case 'copy_succeeded':
      return { ...model, copy: { kind: 'copied' } };

    case 'copy_failed':
      return { ...model, copy: { kind: 'error', message: msg.message } };

    case 'copy_reset':
      return model.copy.kind === 'copied' ? { ...model, copy: { kind: 'idle' } } : model;

    case 'request_validate': {
      const cfg = msg.contentOverride !== undefined ? msg.contentOverride : msg.run?.generated_cfg;
      if (!msg.run || !cfg) return model;
      const nextValidateEpoch = model.validateEpoch + 1;
      return {
        ...model,
        validateEpoch: nextValidateEpoch,
        validation: {
          kind: 'validating',
          epoch: nextValidateEpoch,
          content: cfg,
          filename: `discovery-${msg.run.id}.cfg`,
        },
      };
    }

    case 'clear_validation':
      return {
        ...model,
        validateEpoch: model.validateEpoch + 1,
        validation: { kind: 'idle' },
      };

    case 'validate_succeeded': {
      if (model.validation.kind !== 'validating' || model.validation.epoch !== msg.epoch) {
        return model;
      }
      return {
        ...model,
        validation: { kind: 'done', result: msg.result },
      };
    }

    case 'validate_failed': {
      if (model.validation.kind !== 'validating' || model.validation.epoch !== msg.epoch) {
        return model;
      }
      return {
        ...model,
        validation: { kind: 'error', message: msg.message },
      };
    }

    case 'toggle_apply_form': {
      if (!msg.run) return model;
      const safeId = msg.run.id.replace(/[^a-zA-Z0-9._-]+/g, '-');
      return {
        ...model,
        apply: {
          ...model.apply,
          open: !model.apply.open,
          path: `discovery-${safeId}.cfg`,
          success: '',
          error: '',
        },
      };
    }

    case 'close_apply_form':
      return {
        ...model,
        apply: {
          ...model.apply,
          open: false,
        },
      };

    case 'set_apply_path':
      return {
        ...model,
        apply: {
          ...model.apply,
          path: msg.path,
        },
      };

    case 'submit_apply': {
      const cfg = msg.contentOverride !== undefined ? msg.contentOverride : msg.run?.generated_cfg;
      if (!msg.isAdmin || !msg.run || !cfg || isApplyingConfig(model.apply.op)) {
        return model;
      }
      const targetPath = model.apply.path.trim();
      if (!targetPath || !targetPath.endsWith('.cfg')) {
        return {
          ...model,
          apply: {
            ...model.apply,
            error: phrase('Target path must end with .cfg (e.g. discovery-scan.cfg).'),
          },
        };
      }
      const nextApplyEpoch = model.applyEpoch + 1;
      return {
        ...model,
        applyEpoch: nextApplyEpoch,
        apply: {
          ...model.apply,
          success: '',
          error: '',
          op: {
            step: 'validating',
            epoch: nextApplyEpoch,
            path: targetPath,
            content: cfg,
            runId: msg.run.id,
            runTargets: msg.run.targets,
          },
        },
      };
    }

    case 'apply_validated': {
      if (model.apply.op.step !== 'validating' || model.apply.op.epoch !== msg.epoch) {
        return model;
      }
      if (!msg.result.valid) {
        return {
          ...model,
          validation: { kind: 'done', result: msg.result },
          apply: {
            ...model.apply,
            op: { step: 'idle' },
            error: phrase('Validation failed; generated configuration was not applied.'),
          },
        };
      }
      return {
        ...model,
        validation: { kind: 'done', result: msg.result },
        apply: {
          ...model.apply,
          op: {
            step: 'checking_existing',
            epoch: model.apply.op.epoch,
            path: model.apply.op.path,
            content: model.apply.op.content,
            runId: model.apply.op.runId,
            runTargets: model.apply.op.runTargets,
          },
        },
      };
    }

    case 'apply_existing_checked': {
      if (model.apply.op.step !== 'checking_existing' || model.apply.op.epoch !== msg.epoch) {
        return model;
      }
      return {
        ...model,
        apply: {
          ...model.apply,
          op: {
            step: 'saving',
            epoch: model.apply.op.epoch,
            path: model.apply.op.path,
            content: model.apply.op.content,
            message: `Apply discovery scan ${model.apply.op.runId} (${model.apply.op.runTargets})`,
            ...(msg.expectedSha256 ? { expectedSha256: msg.expectedSha256 } : {}),
          },
        },
      };
    }

    case 'apply_saved': {
      if (model.apply.op.step !== 'saving' || model.apply.op.epoch !== msg.epoch) {
        return model;
      }
      const targetPath = model.apply.op.path;
      const savedPath = msg.response.path || targetPath;
      const details = `${
        msg.response.sha256 ? ` · SHA-256 ${msg.response.sha256.slice(0, 12)}` : ''
      }${msg.response.config_hash ? ` · config ${msg.response.config_hash}` : ''}`;

      return {
        ...model,
        apply: {
          ...model.apply,
          open: false,
          op: { step: 'idle' },
          success: phrase('Applied {path}{details}', { path: savedPath, details }),
          error: '',
        },
      };
    }

    case 'apply_failed': {
      if (model.apply.op.step === 'idle' || model.apply.op.epoch !== msg.epoch) {
        return model;
      }
      return {
        ...model,
        apply: {
          ...model.apply,
          op: { step: 'idle' },
          error: msg.message,
        },
      };
    }

    default:
      return assertNever(msg, 'DiscoveryMsg');
  }
}
