// SPDX-License-Identifier: AGPL-3.0-or-later

import type { MigrateConfigRequest, MigrateConfigResponse, MigrationReport } from '../api/types';
import { assertNever } from '../utils/assertNever';
import type { ToastNotice } from './ToastBanner';
import { type DisplayText, phrase } from '../i18n/i18n';

export const MAX_UPLOAD_BYTES = 4 * 1024 * 1024;
export const DEFAULT_LEGACY_TARGET_PATH = 'packs/imported-legacy.cfg';

export const LEGACY_SAMPLE_CFG = `# Legacy Shinken 2.x / Nagios 3.4 Client Configuration Sample
interval_length=60

define module {
    module_name livestatus
    module_type livestatus
    port        50000
}

define command {
    command_name legacy_check_ping
    command_line /usr/lib/nagios/plugins/check_ping -H $HOSTADDRESS$ -w 200,20% -c 500,60% -p 3
}

define command {
    command_name legacy_check_http
    command_line /usr/lib/nagios/plugins/check_http -H $HOSTADDRESS$ -p $ARG1$ -u $ARG2$ -t 10
}

define host {
    name                  legacy-linux-tpl
    check_command         legacy_check_ping
    normal_check_interval 2
    retry_check_interval  1
    max_check_attempts    3
    check_period          24x7
    notification_period   24x7
    process_perf_data     1
    register              0
}

define host {
    use       legacy-linux-tpl
    host_name legacy-app-01
    alias     Migrated Legacy App 01
    address   127.0.0.1
    criticity 4
}

# Attached via host template name (Shinken 2.x Pack idiom)
define service {
    host_name             legacy-linux-tpl
    service_description   Legacy Health API
    check_command         legacy_check_http!8090!/healthz
    normal_check_interval 1
    retry_check_interval  1
    max_check_attempts    3
    check_period          24x7
    notification_period   24x7
}

# Classic Shinken 2.x bp_rule inside check_command
define service {
    host_name           legacy-app-01
    service_description Legacy App SLA
    check_command       bp_rule!legacy-app-01,Legacy Health API
    check_period        24x7
    notification_period 24x7
}`;

export type LegacyImporterOp =
  | { readonly kind: 'idle' }
  | { readonly kind: 'running'; readonly epoch: number; readonly payload: MigrateConfigRequest };

export interface LegacyImporterModel {
  readonly epoch: number;
  readonly content: string;
  readonly uploadedFiles: Readonly<Record<string, string>>;
  readonly convertPlugins: boolean;
  readonly targetPath: string;
  readonly report: MigrationReport | null;
  readonly op: LegacyImporterOp;
  readonly notice: ToastNotice | null;
}

export type LegacyImporterMsg =
  | { readonly type: 'set_content'; readonly value: string }
  | { readonly type: 'set_convert_plugins'; readonly value: boolean }
  | { readonly type: 'set_target_path'; readonly value: string }
  | { readonly type: 'load_sample' }
  | {
      readonly type: 'files_uploaded';
      readonly files: Readonly<Record<string, string>>;
      readonly errorMessage: string;
    }
  | { readonly type: 'remove_uploaded_file'; readonly name: string }
  | { readonly type: 'request_convert'; readonly apply: boolean }
  | {
      readonly type: 'convert_succeeded';
      readonly epoch: number;
      readonly response: MigrateConfigResponse;
    }
  | { readonly type: 'convert_failed'; readonly epoch: number; readonly message: DisplayText }
  | { readonly type: 'dismiss_notice' };

export function createInitialLegacyImporterModel(): LegacyImporterModel {
  return {
    epoch: 0,
    content: LEGACY_SAMPLE_CFG,
    uploadedFiles: {},
    convertPlugins: true,
    targetPath: DEFAULT_LEGACY_TARGET_PATH,
    report: null,
    op: { kind: 'idle' },
    notice: null,
  };
}

export function buildLegacyMigratePayload(
  model: LegacyImporterModel,
  apply: boolean,
): MigrateConfigRequest {
  const uploadedNames = Object.keys(model.uploadedFiles);
  const targetPath = model.targetPath.trim() || DEFAULT_LEGACY_TARGET_PATH;
  if (uploadedNames.length > 0) {
    return {
      files: { ...model.uploadedFiles },
      convert_plugins: model.convertPlugins,
      apply,
      target_path: targetPath,
    };
  }
  return {
    filename: 'legacy.cfg',
    content: model.content,
    convert_plugins: model.convertPlugins,
    apply,
    target_path: targetPath,
  };
}

export function updateLegacyImporter(
  model: LegacyImporterModel,
  msg: LegacyImporterMsg,
): LegacyImporterModel {
  switch (msg.type) {
    case 'set_content':
      return { ...model, content: msg.value };

    case 'set_convert_plugins':
      return { ...model, convertPlugins: msg.value };

    case 'set_target_path':
      return { ...model, targetPath: msg.value };

    case 'load_sample':
      return {
        ...model,
        uploadedFiles: {},
        content: LEGACY_SAMPLE_CFG,
        notice: null,
      };

    case 'files_uploaded':
      return {
        ...model,
        uploadedFiles: msg.files,
        notice: msg.errorMessage ? { kind: 'error', message: msg.errorMessage } : null,
      };

    case 'remove_uploaded_file': {
      const next = Object.fromEntries(
        Object.entries(model.uploadedFiles).filter(([k]) => k !== msg.name),
      );
      return { ...model, uploadedFiles: next };
    }

    case 'request_convert': {
      if (model.op.kind === 'running') return model;
      const hasFiles = Object.keys(model.uploadedFiles).length > 0;
      if (!hasFiles && !model.content.trim()) return model;
      if (msg.apply && !model.report?.validation.valid) return model;
      const nextEpoch = model.epoch + 1;
      return {
        ...model,
        epoch: nextEpoch,
        op: {
          kind: 'running',
          epoch: nextEpoch,
          payload: buildLegacyMigratePayload(model, msg.apply),
        },
        notice: null,
      };
    }

    case 'convert_succeeded': {
      if (model.op.kind !== 'running' || model.op.epoch !== msg.epoch) return model;
      const destPath =
        msg.response.path || model.targetPath.trim() || DEFAULT_LEGACY_TARGET_PATH;
      const notice: ToastNotice | null = msg.response.applied
        ? {
            kind: 'success',
            message: msg.response.config_hash
              ? phrase('Imported converted configuration into {path} & hot-reloaded Arbiter (hash {hash}).', {
                  path: destPath,
                  hash: msg.response.config_hash,
                })
              : phrase('Imported converted configuration into {path} & hot-reloaded Arbiter.', {
                  path: destPath,
                }),
          }
        : null;
      return {
        ...model,
        op: { kind: 'idle' },
        report: msg.response.report,
        notice,
      };
    }

    case 'convert_failed': {
      if (model.op.kind !== 'running' || model.op.epoch !== msg.epoch) return model;
      return {
        ...model,
        op: { kind: 'idle' },
        notice: { kind: 'error', message: msg.message },
      };
    }

    case 'dismiss_notice':
      return { ...model, notice: null };

    default:
      return assertNever(msg, 'LegacyImporterMsg');
  }
}
