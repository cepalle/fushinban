// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useReducer, useRef } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { FileCode2, FilePlus2, RefreshCw } from 'lucide-react';
import { ApiError, api, getErrorMessage } from '../api/client';
import { invalidateAfterConfigChange, queryKeys } from '../api/queryKeys';
import type { AuthUser } from '../api/types';
import { assertNever } from '../utils/assertNever';
import { ConfigCodeEditor } from './config/ConfigCodeEditor';
import { ConfigFileListSidebar } from './config/ConfigFileListSidebar';
import { ConfigRevisionHistory } from './config/ConfigRevisionHistory';
import { keepConfigDraft, recallConfigDraft } from './config/configDraftMemory';
import {
  createInitialConfigEditorModel,
  isConfigEditorDirty,
  updateConfigEditor,
} from './config/configEditorMachine';

export const ConfigFileEditor: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const isAdmin = user.role === 'admin';
  const canEditConfig = isAdmin || user.can_manage_config === true;

  const [model, dispatch] = useReducer(
    updateConfigEditor,
    user.username,
    (username) => recallConfigDraft(username) ?? createInitialConfigEditorModel(),
  );

  const latestModelRef = useRef(model);
  useEffect(() => {
    latestModelRef.current = model;
  }, [model]);
  useEffect(
    () => () => {
      keepConfigDraft(user.username, latestModelRef.current);
    },
    [user.username],
  );

  const {
    data: filesResp,
    isLoading: loadingFiles,
    isError: filesIsError,
    error: filesError,
    refetch: refetchFiles,
  } = useQuery({
    queryKey: queryKeys.configFiles,
    queryFn: api.listConfigFiles,
    enabled: canEditConfig,
    retry: false,
  });

  const files = useMemo(() => filesResp?.files ?? [], [filesResp]);
  const saving = model.operation.kind === 'saving';
  const deleting = model.operation.kind === 'deleting';
  const rollingBackId =
    model.operation.kind === 'rolling_back' ? model.operation.revisionId : null;
  const isDirty = isConfigEditorDirty(model);

  useEffect(() => {
    if (!isDirty) return;
    const handleBeforeUnload = (e: BeforeUnloadEvent) => {
      e.preventDefault();
    };
    window.addEventListener('beforeunload', handleBeforeUnload);
    return () => window.removeEventListener('beforeunload', handleBeforeUnload);
  }, [isDirty]);

  // Execute in-flight async operation modeled by the Elm state machine.
  useEffect(() => {
    const op = model.operation;
    if (op.kind === 'idle') return;

    let cancelled = false;
    switch (op.kind) {
      case 'loading': {
        void api
          .getConfigFile(op.path)
          .then((entry) => {
            if (cancelled) return;
            dispatch({
              type: 'load_succeeded',
              epoch: op.epoch,
              entry,
              fallbackPath: op.path,
            });
          })
          .catch((err: unknown) => {
            if (cancelled) return;
            dispatch({
              type: 'load_failed',
              epoch: op.epoch,
              path: op.path,
              message: getErrorMessage(err, `Failed to load ${op.path}`),
            });
          });
        break;
      }
      case 'saving': {
        void api
          .saveConfigFile(op.request)
          .then((response) => {
            void invalidateAfterConfigChange(qc);
            if (cancelled) return;
            dispatch({
              type: 'save_succeeded',
              epoch: op.epoch,
              response,
              savedAtIso: new Date().toISOString(),
            });
          })
          .catch((err: unknown) => {
            if (cancelled) return;
            if (err instanceof ApiError) {
              dispatch({
                type: 'save_failed',
                epoch: op.epoch,
                message: err.message,
                code: err.code,
                issues: err.errors,
              });
            } else {
              dispatch({
                type: 'save_failed',
                epoch: op.epoch,
                message: getErrorMessage(err, 'Failed to save configuration file'),
              });
            }
          });
        break;
      }
      case 'deleting': {
        void api
          .deleteConfigFile(op.path, op.expectedSha256)
          .then(() => {
            void invalidateAfterConfigChange(qc);
            if (cancelled) return;
            dispatch({ type: 'delete_succeeded', epoch: op.epoch });
          })
          .catch((err: unknown) => {
            if (cancelled) return;
            if (err instanceof ApiError) {
              dispatch({
                type: 'delete_failed',
                epoch: op.epoch,
                message: err.message,
                code: err.code,
                issues: err.errors,
              });
            } else {
              dispatch({
                type: 'delete_failed',
                epoch: op.epoch,
                message: getErrorMessage(err, 'Failed to delete file'),
              });
            }
          });
        break;
      }
      case 'rolling_back': {
        void api
          .rollbackConfigRevision(op.revisionId)
          .then((response) => {
            void invalidateAfterConfigChange(qc);
            if (cancelled) return;
            dispatch({
              type: 'rollback_succeeded',
              epoch: op.epoch,
              response,
            });
          })
          .catch((err: unknown) => {
            if (cancelled) return;
            dispatch({
              type: 'rollback_failed',
              epoch: op.epoch,
              message: getErrorMessage(err, `Rollback failed for revision #${op.revisionId}`),
            });
          });
        break;
      }
      default:
        assertNever(op, 'ConfigFileEditor operation effect');
    }

    return () => {
      cancelled = true;
    };
  }, [model.operation, qc]);

  useEffect(() => {
    const firstFile = files[0];
    if (!model.creatingNew && !model.selectedPath && firstFile) {
      dispatch({ type: 'select_file', path: firstFile.path });
    }
  }, [files, model.creatingNew, model.selectedPath]);

  const revFilterPath =
    model.filterRevsBySelected && model.selectedPath && !model.creatingNew
      ? model.selectedPath
      : undefined;

  const {
    data: revisions = [],
    isLoading: loadingRevisions,
    isError: revisionsIsError,
    error: revisionsError,
    refetch: refetchRevisions,
  } = useQuery({
    queryKey: queryKeys.configRevisions(revFilterPath ?? '__all__'),
    queryFn: () => api.listConfigRevisions(revFilterPath),
    enabled: isAdmin,
    retry: false,
  });

  return (
    <section
      aria-label="Config File Editor and Revisions"
      className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 overflow-hidden"
    >
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-slate-200 dark:border-slate-800 px-5 py-4">
        <div className="flex items-center gap-2.5">
          <FileCode2 className="h-4 w-4 text-sky-500" aria-hidden="true" />
          <div>
            <h2 className="text-base font-semibold">Config File Editor &amp; Revisions</h2>
            <p className="text-xs text-slate-600 dark:text-slate-400">
              Edit live Arbiter .cfg files with optimistic locking, atomic validation, hot reload,
              line-diff history, and 1-click rollback.
            </p>
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            onClick={() => {
              void qc.invalidateQueries({ queryKey: queryKeys.configFiles });
              void qc.invalidateQueries({ queryKey: queryKeys.configRevisions() });
            }}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" /> Refresh Files
          </button>
          {canEditConfig && (
            <button
              type="button"
              disabled={saving || deleting}
              onClick={() => dispatch({ type: 'start_new_file' })}
              className="inline-flex items-center gap-1.5 rounded-lg border border-sky-500/40 bg-sky-500/10 px-3 py-1.5 text-xs font-semibold text-sky-700 dark:text-sky-300 hover:bg-sky-500/20 disabled:cursor-not-allowed disabled:opacity-50"
            >
              <FilePlus2 className="h-3.5 w-3.5" aria-hidden="true" /> New .cfg File
            </button>
          )}
        </div>
      </div>

      <div className="grid grid-cols-1 lg:grid-cols-[260px_1fr] divide-y lg:divide-y-0 lg:divide-x divide-slate-200 dark:divide-slate-800">
        <ConfigFileListSidebar
          canEditConfig={canEditConfig}
          files={files}
          isLoading={loadingFiles}
          isError={filesIsError}
          error={filesError}
          creatingNew={model.creatingNew}
          selectedPath={model.selectedPath}
          mutating={saving || deleting}
          onSelectFile={(path) => dispatch({ type: 'select_file', path })}
          onRetry={() => void refetchFiles()}
        />

        <ConfigCodeEditor
          model={model}
          canEditConfig={canEditConfig}
          isAdmin={isAdmin}
          dispatch={dispatch}
        />
      </div>

      <ConfigRevisionHistory
        isAdmin={isAdmin}
        revisions={revisions}
        isLoading={loadingRevisions}
        isError={revisionsIsError}
        error={revisionsError}
        selectedPath={model.selectedPath}
        creatingNew={model.creatingNew}
        filterRevsBySelected={model.filterRevsBySelected}
        expandedDiffId={model.expandedDiffId}
        rollingBackId={rollingBackId}
        mutating={saving || deleting}
        rollbackBanner={model.rollbackBanner}
        rollbackError={model.rollbackError}
        onSetFilterBySelected={(value) =>
          dispatch({ type: 'set_filter_revs_by_selected', value })
        }
        onToggleDiff={(revisionId) => dispatch({ type: 'toggle_diff', revisionId })}
        onRequestRollback={(revision) =>
          dispatch({ type: 'request_rollback', revision, isAdmin })
        }
        onRetry={() => void refetchRevisions()}
      />
    </section>
  );
};
