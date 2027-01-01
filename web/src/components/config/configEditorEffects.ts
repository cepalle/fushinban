// SPDX-License-Identifier: AGPL-3.0-or-later

import type { QueryClient } from '@tanstack/react-query';
import { ApiError, api, getErrorMessage } from '../../api/client';
import { invalidateAfterConfigChange } from '../../api/queryKeys';
import type { ValidationIssue } from '../../api/types';
import { assertNever } from '../../utils/assertNever';
import type { ConfigEditorMsg, ConfigEditorOperation } from './configEditorMachine';

type RunningOperation = Exclude<ConfigEditorOperation, { kind: 'idle' }>;

interface ChangeFailure {
  readonly message: string;
  readonly code?: string;
  readonly issues?: readonly ValidationIssue[];
}

function changeFailure(err: unknown, fallback: string): ChangeFailure {
  return err instanceof ApiError
    ? { message: err.message, code: err.code, issues: err.errors }
    : { message: getErrorMessage(err, fallback) };
}

async function run(op: RunningOperation, qc: QueryClient): Promise<ConfigEditorMsg> {
  const { epoch } = op;
  switch (op.kind) {
    case 'loading':
      try {
        const entry = await api.getConfigFile(op.path);
        return { type: 'load_succeeded', epoch, entry, fallbackPath: op.path };
      } catch (err) {
        const message = getErrorMessage(err, `Failed to load ${op.path}`);
        return { type: 'load_failed', epoch, path: op.path, message };
      }
    case 'saving':
      try {
        const response = await api.saveConfigFile(op.request);
        void invalidateAfterConfigChange(qc);
        return { type: 'save_succeeded', epoch, response, savedAtIso: new Date().toISOString() };
      } catch (err) {
        return { type: 'save_failed', epoch, ...changeFailure(err, 'Failed to save configuration file') };
      }
    case 'deleting':
      try {
        await api.deleteConfigFile(op.path, op.expectedSha256);
        void invalidateAfterConfigChange(qc);
        return { type: 'delete_succeeded', epoch };
      } catch (err) {
        return { type: 'delete_failed', epoch, ...changeFailure(err, 'Failed to delete file') };
      }
    case 'rolling_back':
      try {
        const response = await api.rollbackConfigRevision(op.revisionId);
        void invalidateAfterConfigChange(qc);
        return { type: 'rollback_succeeded', epoch, response };
      } catch (err) {
        const message = getErrorMessage(err, `Rollback failed for revision #${op.revisionId}`);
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
