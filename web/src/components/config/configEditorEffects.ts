// SPDX-License-Identifier: AGPL-3.0-or-later

import type { QueryClient } from '@tanstack/react-query';
import { ApiError, api, errorText } from '../../api/client';
import { invalidateAfterConfigChange } from '../../api/queryKeys';
import type { ValidationIssue } from '../../api/types';
import { phrase, type DisplayText } from '../../i18n/i18n';
import { assertNever } from '../../utils/assertNever';
import type { ConfigEditorMsg, ConfigEditorOperation } from './configEditorMachine';

type RunningOperation = Exclude<ConfigEditorOperation, { kind: 'idle' }>;

interface ChangeFailure {
  readonly message: DisplayText;
  readonly code?: string;
  readonly issues?: readonly ValidationIssue[];
}

function changeFailure(err: unknown, fallback: DisplayText): ChangeFailure {
  const message = errorText(err, fallback);
  return err instanceof ApiError ? { message, code: err.code, issues: err.errors } : { message };
}

async function run(op: RunningOperation, qc: QueryClient): Promise<ConfigEditorMsg> {
  const { epoch } = op;
  switch (op.kind) {
    case 'loading':
      try {
        const entry = await api.getConfigFile(op.path);
        return { type: 'load_succeeded', epoch, entry, fallbackPath: op.path };
      } catch (err) {
        const message = errorText(err, phrase('Failed to load {path}', { path: op.path }));
        return { type: 'load_failed', epoch, path: op.path, message };
      }
    case 'validating':
      try {
        const result = await api.validateConfig(op.content, op.filename, true);
        return { type: 'validate_succeeded', epoch, result };
      } catch (err) {
        const message = errorText(err, phrase('Validation request failed'));
        return { type: 'validate_failed', epoch, message };
      }
    case 'saving':
      try {
        const response = await api.saveConfigFile(op.request);
        void invalidateAfterConfigChange(qc);
        return { type: 'save_succeeded', epoch, response, savedAtIso: new Date().toISOString() };
      } catch (err) {
        return { type: 'save_failed', epoch, ...changeFailure(err, phrase('Failed to save configuration file')) };
      }
    case 'deleting':
      try {
        await api.deleteConfigFile(op.path, op.expectedSha256);
        void invalidateAfterConfigChange(qc);
        return { type: 'delete_succeeded', epoch };
      } catch (err) {
        return { type: 'delete_failed', epoch, ...changeFailure(err, phrase('Failed to delete file')) };
      }
    case 'rolling_back':
      try {
        const response = await api.rollbackConfigRevision(op.revisionId);
        void invalidateAfterConfigChange(qc);
        return { type: 'rollback_succeeded', epoch, response };
      } catch (err) {
        const fallback = phrase('Rollback failed for revision #{id}', { id: op.revisionId });
        const message = errorText(err, fallback);
        return { type: 'rollback_failed', epoch, message };
      }
    default:
      return assertNever(op, 'ConfigEditor operation');
  }
}

const started = new WeakMap<RunningOperation, Promise<ConfigEditorMsg>>();

/**
 * What an operation of the editor ends with. It is sent once: an editor that left the screen during
 * a save, and comes back with the same operation, gets the result of that save.
 */
export function configOperationResult(
  op: RunningOperation,
  qc: QueryClient,
): Promise<ConfigEditorMsg> {
  const known = started.get(op);
  if (known !== undefined) return known;
  const result = run(op, qc);
  started.set(op, result);
  return result;
}
