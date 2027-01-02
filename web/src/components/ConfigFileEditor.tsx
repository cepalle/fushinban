// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useReducer, useRef, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { FileCode2, FilePlus2, RefreshCw } from 'lucide-react';
import { api } from '../api/client';
import { queryKeys } from '../api/queryKeys';
import type { AuthUser } from '../api/types';
import { ConfigCodeEditor } from './config/ConfigCodeEditor';
import { ConfigFileListSidebar } from './config/ConfigFileListSidebar';
import { ConfigRevisionHistory } from './config/ConfigRevisionHistory';
import { keepConfigDraft, recallConfigDraft } from './config/configDraftMemory';
import { configOperationResult } from './config/configEditorEffects';
import {
  createInitialConfigEditorModel,
  isConfigEditorDirty,
  updateConfigEditor,
} from './config/configEditorMachine';
import { t } from '../i18n/i18n';

export interface ConfigFileJumpTarget {
  readonly path: string;
  readonly line?: number;
  readonly token: number;
}

export const ConfigFileEditor: React.FC<{
  user: AuthUser;
  jumpTarget?: ConfigFileJumpTarget | null;
  onJumpConsumed?: () => void;
}> = ({ user, jumpTarget = null, onJumpConsumed }) => {
  const qc = useQueryClient();
  const isAdmin = user.role === 'admin';
  const canEditConfig = isAdmin || user.can_manage_config === true;

  const [model, dispatch] = useReducer(
    updateConfigEditor,
    user.username,
    (username) => recallConfigDraft(username) ?? createInitialConfigEditorModel(),
  );
  const [jumpToLine, setJumpToLine] = useState<{
    readonly line: number;
    readonly token: number;
  } | null>(null);
  const handledJumpTokenRef = useRef<number>(-1);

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

  // Open a target file (and optional line) when navigated from ObjectBrowser provenance.
  useEffect(() => {
    if (!jumpTarget || !jumpTarget.path) return;
    if (handledJumpTokenRef.current === jumpTarget.token) return;
    handledJumpTokenRef.current = jumpTarget.token;
    dispatch({ type: 'select_file', path: jumpTarget.path });
    if (jumpTarget.line && jumpTarget.line > 0) {
      setJumpToLine({ line: jumpTarget.line, token: jumpTarget.token });
    }
    onJumpConsumed?.();
  }, [jumpTarget, onJumpConsumed]);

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

  // Runs the operation of the model, or waits for it again after coming back to the screen.
  useEffect(() => {
    if (model.operation.kind === 'idle') return;
    let cancelled = false;
    void configOperationResult(model.operation, qc).then((msg) => {
      if (!cancelled) dispatch(msg);
    });
    return () => {
      cancelled = true;
    };
  }, [model.operation, qc]);

  useEffect(() => {
    const firstFile = files[0];
    if (!model.creatingNew && !model.selectedPath && !jumpTarget?.path && firstFile) {
      dispatch({ type: 'select_file', path: firstFile.path });
    }
  }, [files, model.creatingNew, model.selectedPath, jumpTarget?.path]);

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
      aria-label={t('Config File Editor and Revisions')}
      className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 overflow-hidden"
    >
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-slate-200 dark:border-slate-800 px-5 py-4">
        <div className="flex items-center gap-2.5">
          <FileCode2 className="h-4 w-4 shrink-0 text-sky-500" aria-hidden="true" />
          <div>
            <h2 className="text-base font-semibold">{t('Config File Editor & Revisions')}</h2>
            <p className="text-xs text-slate-600 dark:text-slate-400">
              {t('Edit live Arbiter .cfg files with optimistic locking, dry-run validation, diff preview, hot reload, and confirmed rollback.')}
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
            <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" /> {t('Refresh Files')}
          </button>
          {canEditConfig && (
            <button
              type="button"
              disabled={saving || deleting}
              onClick={() => dispatch({ type: 'start_new_file' })}
              className="inline-flex items-center gap-1.5 rounded-lg border border-sky-500/40 bg-sky-500/10 px-3 py-1.5 text-xs font-semibold text-sky-700 dark:text-sky-300 hover:bg-sky-500/20 disabled:cursor-not-allowed disabled:opacity-50"
            >
              <FilePlus2 className="h-3.5 w-3.5" aria-hidden="true" /> {t('New .cfg File')}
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
          jumpToLine={
            jumpToLine && (!jumpTarget?.path || model.loadedPath === jumpTarget.path)
              ? jumpToLine
              : null
          }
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
        currentContent={model.loadedPath === model.selectedPath ? model.savedContent : undefined}
        editorDirty={isDirty}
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
