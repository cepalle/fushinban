// SPDX-License-Identifier: AGPL-3.0-or-later

import type {
  ConfigFileEntry,
  ConfigRevision,
  RollbackRevisionResponse,
  SaveConfigFileRequest,
  SaveConfigFileResponse,
  ValidationIssue,
} from '../../api/types';
import { assertNever } from '../../utils/assertNever';
import { type DisplayText, type Phrase, phrase } from '../../i18n/i18n';

export const NEW_FILE_TEMPLATE = `# Custom configuration
define command {
    command_name check_custom_dummy
    command_line builtin://check_dummy 0 "OK - Custom check"
}
`;

export type ConfigEditorOperation =
  | { readonly kind: 'idle' }
  | { readonly kind: 'loading'; readonly epoch: number; readonly path: string }
  | { readonly kind: 'saving'; readonly epoch: number; readonly request: SaveConfigFileRequest }
  | {
      readonly kind: 'deleting';
      readonly epoch: number;
      readonly path: string;
      readonly expectedSha256?: string;
    }
  | {
      readonly kind: 'rolling_back';
      readonly epoch: number;
      readonly revisionId: number;
      readonly path: string;
    };

export type PendingIntent =
  | { readonly kind: 'select_file'; readonly path: string }
  | { readonly kind: 'new_file' }
  | { readonly kind: 'rollback'; readonly revision: ConfigRevision };

export interface ConfigEditorModel {
  readonly epoch: number;
  readonly operation: ConfigEditorOperation;
  readonly selectedPath: string;
  readonly loadedPath: string;
  readonly creatingNew: boolean;
  readonly newFilePath: string;
  readonly editorContent: string;
  readonly savedContent: string;
  readonly loadedSha: string;
  readonly loadedUpdatedAt: string;
  readonly commitMessage: string;
  readonly confirmDelete: boolean;
  readonly saveSuccess: DisplayText;
  readonly saveError: DisplayText;
  readonly saveErrorCode: string;
  readonly saveIssues: readonly ValidationIssue[];
  readonly filterRevsBySelected: boolean;
  readonly expandedDiffId: number | null;
  readonly rollbackBanner: DisplayText;
  readonly rollbackError: DisplayText;
  readonly pendingIntent: PendingIntent | null;
}

export type ConfigEditorMsg =
  | { readonly type: 'select_file'; readonly path: string }
  | { readonly type: 'reload_selected_file' }
  | {
      readonly type: 'load_succeeded';
      readonly epoch: number;
      readonly entry: ConfigFileEntry;
      readonly fallbackPath: string;
    }
  | {
      readonly type: 'load_failed';
      readonly epoch: number;
      readonly path: string;
      readonly message: DisplayText;
    }
  | { readonly type: 'start_new_file' }
  | { readonly type: 'set_new_file_path'; readonly path: string }
  | { readonly type: 'set_editor_content'; readonly content: string }
  | { readonly type: 'set_commit_message'; readonly message: string }
  | { readonly type: 'request_save'; readonly canEditConfig: boolean }
  | {
      readonly type: 'save_succeeded';
      readonly epoch: number;
      readonly response: SaveConfigFileResponse;
      readonly savedAtIso: string;
    }
  | {
      readonly type: 'save_failed';
      readonly epoch: number;
      readonly message: DisplayText;
      readonly code?: string;
      readonly issues?: readonly ValidationIssue[];
    }
  | { readonly type: 'prompt_delete' }
  | { readonly type: 'cancel_delete' }
  | { readonly type: 'confirm_delete'; readonly canEditConfig: boolean }
  | { readonly type: 'delete_succeeded'; readonly epoch: number }
  | {
      readonly type: 'delete_failed';
      readonly epoch: number;
      readonly message: DisplayText;
      readonly code?: string;
      readonly issues?: readonly ValidationIssue[];
    }
  | { readonly type: 'request_rollback'; readonly revision: ConfigRevision; readonly isAdmin: boolean }
  | {
      readonly type: 'rollback_succeeded';
      readonly epoch: number;
      readonly response: RollbackRevisionResponse;
    }
  | { readonly type: 'rollback_failed'; readonly epoch: number; readonly message: DisplayText }
  | { readonly type: 'confirm_pending_intent'; readonly isAdmin: boolean }
  | { readonly type: 'dismiss_pending_intent' }
  | { readonly type: 'set_filter_revs_by_selected'; readonly value: boolean }
  | { readonly type: 'toggle_diff'; readonly revisionId: number };

export function createInitialConfigEditorModel(): ConfigEditorModel {
  return {
    epoch: 0,
    operation: { kind: 'idle' },
    selectedPath: '',
    loadedPath: '',
    creatingNew: false,
    newFilePath: '',
    editorContent: '',
    savedContent: '',
    loadedSha: '',
    loadedUpdatedAt: '',
    commitMessage: '',
    confirmDelete: false,
    saveSuccess: '',
    saveError: '',
    saveErrorCode: '',
    saveIssues: [],
    filterRevsBySelected: false,
    expandedDiffId: null,
    rollbackBanner: '',
    rollbackError: '',
    pendingIntent: null,
  };
}

export function hasLoadedSelectedFile(model: ConfigEditorModel): boolean {
  return model.creatingNew || (Boolean(model.selectedPath) && model.loadedPath === model.selectedPath);
}

export function isConfigEditorDirty(model: ConfigEditorModel): boolean {
  return model.creatingNew
    ? model.newFilePath.trim() !== '' || model.editorContent !== model.savedContent
    : hasLoadedSelectedFile(model) && model.editorContent !== model.savedContent;
}

/**
 * What to keep of an editor that leaves the screen: null without unsaved edits nor a change under
 * way. The result of that change is still to come; the questions asked on screen are dropped.
 */
export function suspendConfigEditor(model: ConfigEditorModel): ConfigEditorModel | null {
  const mutating = isConfigEditorMutating(model.operation);
  if (!mutating && !isConfigEditorDirty(model)) return null;
  return {
    ...model,
    operation: mutating ? model.operation : { kind: 'idle' },
    pendingIntent: null,
    confirmDelete: false,
  };
}

export function isConflictErrorCode(code: string): boolean {
  return code === 'conflict' || code === 'sha256_mismatch' || code === 'precondition_failed';
}

export function isConfigEditorMutating(operation: ConfigEditorOperation): boolean {
  switch (operation.kind) {
    case 'idle':
    case 'loading':
      return false;
    case 'saving':
    case 'deleting':
    case 'rolling_back':
      return true;
    default:
      return assertNever(operation, 'ConfigEditorOperation');
  }
}

export function pendingIntentLabel(intent: PendingIntent): Phrase {
  switch (intent.kind) {
    case 'select_file':
      return phrase('switch to {path}', { path: intent.path });
    case 'new_file':
      return phrase('create a new .cfg file');
    case 'rollback':
      return phrase('roll back to revision #{id}', { id: intent.revision.id });
    default:
      return assertNever(intent, 'ConfigEditor PendingIntent');
  }
}

export function activeTargetPath(model: ConfigEditorModel): string {
  return model.creatingNew ? model.newFilePath : model.selectedPath;
}

function beginLoadingFile(model: ConfigEditorModel, path: string): ConfigEditorModel {
  const nextEpoch = model.epoch + 1;
  return {
    ...model,
    epoch: nextEpoch,
    operation: { kind: 'loading', epoch: nextEpoch, path },
    selectedPath: path,
    loadedPath: '',
    creatingNew: false,
    confirmDelete: false,
    pendingIntent: null,
    saveError: '',
    saveErrorCode: '',
    saveIssues: [],
  };
}

function enterNewFileMode(model: ConfigEditorModel): ConfigEditorModel {
  return {
    ...model,
    epoch: model.epoch + 1,
    operation: { kind: 'idle' },
    creatingNew: true,
    selectedPath: '',
    loadedPath: '',
    newFilePath: '',
    editorContent: NEW_FILE_TEMPLATE,
    savedContent: NEW_FILE_TEMPLATE,
    loadedSha: '',
    loadedUpdatedAt: '',
    commitMessage: '',
    confirmDelete: false,
    pendingIntent: null,
    saveSuccess: '',
    saveError: '',
    saveErrorCode: '',
    saveIssues: [],
  };
}

function beginRollback(model: ConfigEditorModel, revision: ConfigRevision): ConfigEditorModel {
  const nextEpoch = model.epoch + 1;
  return {
    ...model,
    epoch: nextEpoch,
    operation: {
      kind: 'rolling_back',
      epoch: nextEpoch,
      revisionId: revision.id,
      path: revision.path,
    },
    pendingIntent: null,
    rollbackBanner: '',
    rollbackError: '',
  };
}

export function updateConfigEditor(
  model: ConfigEditorModel,
  msg: ConfigEditorMsg,
): ConfigEditorModel {
  switch (msg.type) {
    case 'select_file': {
      if (isConfigEditorMutating(model.operation)) return model;
      if (!model.creatingNew && msg.path === model.selectedPath) return model;
      if (isConfigEditorDirty(model)) {
        return {
          ...model,
          pendingIntent: { kind: 'select_file', path: msg.path },
        };
      }
      return beginLoadingFile(model, msg.path);
    }

    case 'reload_selected_file': {
      if (isConfigEditorMutating(model.operation) || !model.selectedPath || model.creatingNew) {
        return model;
      }
      return beginLoadingFile(model, model.selectedPath);
    }

    case 'load_succeeded': {
      if (model.operation.kind !== 'loading' || model.operation.epoch !== msg.epoch) {
        return model;
      }
      const content = msg.entry.content ?? '';
      return {
        ...model,
        operation: { kind: 'idle' },
        loadedPath: msg.entry.path || msg.fallbackPath,
        editorContent: content,
        savedContent: content,
        loadedSha: msg.entry.sha256,
        loadedUpdatedAt: msg.entry.updated_at,
      };
    }

    case 'load_failed': {
      if (model.operation.kind !== 'loading' || model.operation.epoch !== msg.epoch) {
        return model;
      }
      return {
        ...model,
        operation: { kind: 'idle' },
        loadedPath: '',
        editorContent: '',
        savedContent: '',
        loadedSha: '',
        loadedUpdatedAt: '',
        saveError: msg.message || phrase('Failed to load {path}', { path: msg.path }),
      };
    }

    case 'start_new_file': {
      if (isConfigEditorMutating(model.operation)) return model;
      if (isConfigEditorDirty(model)) {
        return {
          ...model,
          pendingIntent: { kind: 'new_file' },
        };
      }
      return enterNewFileMode(model);
    }

    case 'set_new_file_path':
      return { ...model, newFilePath: msg.path };

    case 'set_editor_content':
      return { ...model, editorContent: msg.content };

    case 'set_commit_message':
      return { ...model, commitMessage: msg.message };

    case 'request_save': {
      if (!msg.canEditConfig || isConfigEditorMutating(model.operation)) return model;
      const targetPath = (model.creatingNew ? model.newFilePath : model.selectedPath).trim();
      if (!targetPath) {
        return {
          ...model,
          saveError: phrase('File path is required (e.g. custom.cfg).'),
        };
      }
      if (!targetPath.endsWith('.cfg')) {
        return {
          ...model,
          saveError: phrase('Configuration file path must end with .cfg.'),
        };
      }

      const nextEpoch = model.epoch + 1;
      const request: SaveConfigFileRequest = {
        path: targetPath,
        content: model.editorContent,
        message:
          model.commitMessage.trim() ||
          (model.creatingNew ? `Create ${targetPath}` : `Update ${targetPath}`),
        ...(!model.creatingNew && model.loadedSha ? { expected_sha256: model.loadedSha } : {}),
      };

      return {
        ...model,
        epoch: nextEpoch,
        operation: { kind: 'saving', epoch: nextEpoch, request },
        saveSuccess: '',
        saveError: '',
        saveErrorCode: '',
        saveIssues: [],
      };
    }

    case 'save_succeeded': {
      if (model.operation.kind !== 'saving' || model.operation.epoch !== msg.epoch) {
        return model;
      }
      const targetPath = model.operation.request.path;
      const savedPath = msg.response.path || targetPath;
      const details = ` · SHA-256 ${msg.response.sha256.slice(0, 12)}${
        msg.response.config_hash ? ` · config ${msg.response.config_hash}` : ''
      }${msg.response.message ? ` · ${msg.response.message}` : ''}`;

      return {
        ...model,
        operation: { kind: 'idle' },
        creatingNew: false,
        selectedPath: savedPath,
        loadedPath: savedPath,
        savedContent: model.operation.request.content,
        loadedSha: msg.response.sha256,
        loadedUpdatedAt: msg.savedAtIso,
        commitMessage: '',
        saveSuccess: phrase('Saved {path} & reloaded Arbiter{details}', { path: savedPath, details }),
      };
    }

    case 'save_failed': {
      if (model.operation.kind !== 'saving' || model.operation.epoch !== msg.epoch) {
        return model;
      }
      return {
        ...model,
        operation: { kind: 'idle' },
        saveError: msg.message,
        saveErrorCode: msg.code ?? '',
        saveIssues: msg.issues ?? [],
      };
    }

    case 'prompt_delete':
      return { ...model, confirmDelete: true };

    case 'cancel_delete':
      return { ...model, confirmDelete: false };

    case 'confirm_delete': {
      if (
        !msg.canEditConfig ||
        !model.selectedPath ||
        model.creatingNew ||
        isConfigEditorMutating(model.operation)
      ) {
        return model;
      }
      const nextEpoch = model.epoch + 1;
      return {
        ...model,
        epoch: nextEpoch,
        operation: {
          kind: 'deleting',
          epoch: nextEpoch,
          path: model.selectedPath,
          expectedSha256: model.loadedSha || undefined,
        },
        saveError: '',
        saveErrorCode: '',
        saveSuccess: '',
      };
    }

    case 'delete_succeeded': {
      if (model.operation.kind !== 'deleting' || model.operation.epoch !== msg.epoch) {
        return model;
      }
      const targetPath = model.operation.path;
      return {
        ...model,
        operation: { kind: 'idle' },
        confirmDelete: false,
        selectedPath: '',
        loadedPath: '',
        editorContent: '',
        savedContent: '',
        loadedSha: '',
        loadedUpdatedAt: '',
        saveSuccess: phrase('Deleted {path} and reloaded configuration.', { path: targetPath }),
      };
    }

    case 'delete_failed': {
      if (model.operation.kind !== 'deleting' || model.operation.epoch !== msg.epoch) {
        return model;
      }
      return {
        ...model,
        operation: { kind: 'idle' },
        saveError: msg.message,
        saveErrorCode: msg.code ?? '',
        saveIssues: msg.issues ?? [],
      };
    }

    case 'request_rollback': {
      if (!msg.isAdmin || isConfigEditorMutating(model.operation)) return model;
      if (isConfigEditorDirty(model)) {
        return {
          ...model,
          pendingIntent: { kind: 'rollback', revision: msg.revision },
        };
      }
      return beginRollback(model, msg.revision);
    }

    case 'rollback_succeeded': {
      if (model.operation.kind !== 'rolling_back' || model.operation.epoch !== msg.epoch) {
        return model;
      }
      const { revisionId, path: revPath } = model.operation;
      const details = `${
        msg.response.config_hash ? ` · config ${msg.response.config_hash}` : ''
      }${msg.response.message ? ` · ${msg.response.message}` : ''}`;

      const withBanner: ConfigEditorModel = {
        ...model,
        operation: { kind: 'idle' },
        rollbackBanner: phrase('Rolled back {path} to revision #{revision}{details}', {
          path: msg.response.path,
          revision: revisionId,
          details,
        }),
      };
      if (!withBanner.creatingNew && withBanner.selectedPath === revPath) {
        return beginLoadingFile(withBanner, revPath);
      }
      return withBanner;
    }

    case 'rollback_failed': {
      if (model.operation.kind !== 'rolling_back' || model.operation.epoch !== msg.epoch) {
        return model;
      }
      return {
        ...model,
        operation: { kind: 'idle' },
        rollbackError: msg.message,
      };
    }

    case 'confirm_pending_intent': {
      const intent = model.pendingIntent;
      if (intent === null) return model;
      switch (intent.kind) {
        case 'select_file':
          return beginLoadingFile(model, intent.path);
        case 'new_file':
          return enterNewFileMode(model);
        case 'rollback':
          if (!msg.isAdmin) {
            return { ...model, pendingIntent: null };
          }
          return beginRollback(model, intent.revision);
        default:
          return assertNever(intent, 'ConfigEditor confirm_pending_intent');
      }
    }

    case 'dismiss_pending_intent':
      return { ...model, pendingIntent: null };

    case 'set_filter_revs_by_selected':
      return { ...model, filterRevsBySelected: msg.value };

    case 'toggle_diff':
      return {
        ...model,
        expandedDiffId: model.expandedDiffId === msg.revisionId ? null : msg.revisionId,
      };

    default:
      return assertNever(msg, 'ConfigEditorMsg');
  }
}
