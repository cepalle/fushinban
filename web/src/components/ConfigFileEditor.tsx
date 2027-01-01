// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { memo, useEffect, useMemo, useReducer, useRef } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  FileCode2,
  FilePlus2,
  History,
  RefreshCw,
  RotateCcw,
  Save,
  Trash2,
  XCircle,
} from 'lucide-react';
import { ApiError, api } from '../api/client';
import { invalidateAfterConfigChange, queryKeys } from '../api/queryKeys';
import type { AuthUser } from '../api/types';
import { useVirtualList } from '../hooks/useVirtualList';
import { assertNever } from '../utils/assertNever';
import { computeLineDiff, diffLinePresentation, type DiffLine } from '../utils/lineDiff';
import {
  activeTargetPath,
  createInitialConfigEditorModel,
  hasLoadedSelectedFile,
  isConfigEditorDirty,
  isConflictErrorCode,
  pendingIntentLabel,
  updateConfigEditor,
} from './config/configEditorMachine';

const LineNumberGutter = memo(function LineNumberGutter({
  lineCount,
  gutterRef,
}: {
  lineCount: number;
  gutterRef: React.RefObject<HTMLDivElement | null>;
}) {
  const gutterText = useMemo(() => {
    const lines = new Array<string>(lineCount);
    for (let i = 0; i < lineCount; i += 1) {
      lines[i] = String(i + 1);
    }
    return lines.join('\n');
  }, [lineCount]);

  return (
    <div
      ref={gutterRef}
      aria-hidden="true"
      data-testid="cfg-editor-gutter"
      className="shrink-0 select-none overflow-hidden border-r border-slate-800 bg-slate-900/70 px-2.5 py-3 text-right font-mono text-xs leading-5 text-slate-500 tabular-nums"
      style={{ height: 'calc(14 * 1.25rem + 1.5rem)' }}
    >
      <pre className="m-0 font-mono text-xs leading-5">{gutterText}</pre>
    </div>
  );
});

const VirtualizedDiffViewer: React.FC<{ lines: readonly DiffLine[] }> = ({ lines }) => {
  const { scrollRef, virtualizer, virtualItems, paddingTop, paddingBottom } = useVirtualList({
    count: lines.length,
    estimateSize: 20,
    overscan: 16,
  });

  const firstChangedIndex = useMemo(() => lines.findIndex((line) => line.kind !== 'same'), [lines]);
  const didAutoScrollRef = useRef(false);

  useEffect(() => {
    if (didAutoScrollRef.current || firstChangedIndex <= 0) return;
    const el = scrollRef.current;
    if (!el || typeof el.scrollTo !== 'function') return;
    didAutoScrollRef.current = true;
    virtualizer.scrollToIndex(firstChangedIndex, { align: 'center' });
  }, [firstChangedIndex, scrollRef, virtualizer]);

  if (lines.length === 0) {
    return <div className="px-3 py-2 text-slate-500">No line changes detected.</div>;
  }

  return (
    <div
      ref={scrollRef}
      data-testid="config-diff-virtual-scroll"
      className="max-h-72 overflow-auto"
    >
      {paddingTop > 0 && <div aria-hidden="true" style={{ height: `${paddingTop}px` }} />}
      {virtualItems.map((vItem) => {
        const line = lines[vItem.index];
        if (!line) return null;
        const { className, prefix } = diffLinePresentation(line.kind);
        return (
          <div
            key={vItem.index}
            data-diff-index={vItem.index}
            className={`whitespace-pre px-3 py-0.5 ${className}`}
          >
            {prefix}
            {line.text}
          </div>
        );
      })}
      {paddingBottom > 0 && <div aria-hidden="true" style={{ height: `${paddingBottom}px` }} />}
    </div>
  );
};

export const ConfigFileEditor: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const isAdmin = user.role === 'admin';
  const canEditConfig = isAdmin || user.can_manage_config === true;

  const [model, dispatch] = useReducer(
    updateConfigEditor,
    undefined,
    createInitialConfigEditorModel,
  );
  const textareaRef = useRef<HTMLTextAreaElement | null>(null);
  const gutterRef = useRef<HTMLDivElement | null>(null);

  const {
    data: filesResp,
    isLoading: loadingFiles,
    error: filesError,
  } = useQuery({
    queryKey: queryKeys.configFiles,
    queryFn: api.listConfigFiles,
    enabled: canEditConfig,
    retry: false,
  });

  const files = useMemo(() => filesResp?.files ?? [], [filesResp]);

  const loadingFile = model.operation.kind === 'loading';
  const saving = model.operation.kind === 'saving';
  const deleting = model.operation.kind === 'deleting';
  const rollingBackId =
    model.operation.kind === 'rolling_back' ? model.operation.revisionId : null;
  const hasLoadedSelected = hasLoadedSelectedFile(model);
  const isDirty = isConfigEditorDirty(model);
  const isConflictError = isConflictErrorCode(model.saveErrorCode);
  const targetPath = activeTargetPath(model);

  const lineCount = useMemo(() => {
    if (!model.editorContent) return 1;
    let lines = 1;
    for (let i = 0; i < model.editorContent.length; i += 1) {
      if (model.editorContent.charCodeAt(i) === 10) lines += 1;
    }
    return lines;
  }, [model.editorContent]);

  useEffect(() => {
    const ta = textareaRef.current;
    if (!ta || typeof ResizeObserver === 'undefined') return;
    const syncGutterHeight = () => {
      const gutter = gutterRef.current;
      if (!gutter) return;
      const rectHeight = ta.getBoundingClientRect().height;
      if (rectHeight > 0) {
        gutter.style.height = `${Math.round(rectHeight)}px`;
      }
      gutter.scrollTop = ta.scrollTop;
    };
    syncGutterHeight();
    const ro = new ResizeObserver(syncGutterHeight);
    ro.observe(ta);
    return () => ro.disconnect();
  }, []);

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
              message: err instanceof Error ? err.message : `Failed to load ${op.path}`,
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
                message: err instanceof Error ? err.message : 'Failed to save configuration file',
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
                message: err instanceof Error ? err.message : 'Failed to delete file',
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
              message:
                err instanceof Error
                  ? err.message
                  : `Rollback failed for revision #${op.revisionId}`,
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

  const activeDiffLines = useMemo(() => {
    if (model.expandedDiffId === null) return [];
    const rev = revisions.find((r) => r.id === model.expandedDiffId);
    return rev ? computeLineDiff(rev.previous_content, rev.content) : [];
  }, [revisions, model.expandedDiffId]);

  const handleEditorKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === 'Escape') {
      e.currentTarget.blur();
      return;
    }
    if (e.key !== 'Tab' || e.shiftKey || !canEditConfig) return;
    e.preventDefault();
    const ta = e.currentTarget;
    const start = ta.selectionStart;
    const end = ta.selectionEnd;
    const next = `${model.editorContent.slice(0, start)}  ${model.editorContent.slice(end)}`;
    dispatch({ type: 'set_editor_content', content: next });
    window.requestAnimationFrame(() => {
      if (textareaRef.current) {
        textareaRef.current.selectionStart = start + 2;
        textareaRef.current.selectionEnd = start + 2;
      }
    });
  };

  const handleEditorScroll = (e: React.UIEvent<HTMLTextAreaElement>) => {
    if (gutterRef.current) {
      gutterRef.current.scrollTop = e.currentTarget.scrollTop;
    }
  };

  const handleSave = (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    dispatch({ type: 'request_save', canEditConfig });
  };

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
            <p className="text-xs text-slate-500 dark:text-slate-400">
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

      <div className="grid lg:grid-cols-[260px_1fr] divide-y lg:divide-y-0 lg:divide-x divide-slate-200 dark:divide-slate-800">
        {/* File List Sidebar */}
        <aside className="p-4 space-y-2 bg-slate-50/50 dark:bg-slate-950/40">
          <div className="text-[11px] font-semibold uppercase tracking-wider text-slate-500">
            Managed Files ({files.length})
          </div>
          {!canEditConfig ? (
            <div className="rounded-lg border border-amber-500/30 bg-amber-500/10 p-3 text-xs text-amber-700 dark:text-amber-300">
              Administrator or delegated config editor access required to inspect or edit config files.
            </div>
          ) : loadingFiles ? (
            <div className="py-6 text-center text-xs text-slate-400">Loading .cfg files…</div>
          ) : filesError ? (
            <div className="rounded-lg border border-amber-500/30 bg-amber-500/10 p-3 text-xs text-amber-700 dark:text-amber-300">
              {filesError instanceof Error ? filesError.message : 'Unable to load config files.'}
            </div>
          ) : files.length === 0 ? (
            <div className="py-6 text-center text-xs text-slate-500">
              No editable .cfg files found.
            </div>
          ) : (
            <div className="space-y-1 max-h-[420px] overflow-y-auto pr-1">
              {files.map((f) => {
                const isSelected = !model.creatingNew && model.selectedPath === f.path;
                return (
                  <button
                    key={f.path}
                    type="button"
                    disabled={saving || deleting}
                    onClick={() => dispatch({ type: 'select_file', path: f.path })}
                    className={`w-full rounded-xl border px-3 py-2 text-left transition-colors disabled:cursor-not-allowed disabled:opacity-50 ${
                      isSelected
                        ? 'border-sky-500 bg-sky-500/10 text-sky-700 dark:text-sky-300'
                        : 'border-transparent hover:bg-slate-200/60 dark:hover:bg-slate-800/70 text-slate-700 dark:text-slate-300'
                    }`}
                  >
                    <div className="truncate font-mono text-xs font-semibold">{f.path}</div>
                    <div className="mt-0.5 flex items-center justify-between font-mono text-[10px] text-slate-500 tabular-nums">
                      <span>{f.size} B</span>
                      <span>{f.sha256.slice(0, 8)}</span>
                    </div>
                  </button>
                );
              })}
            </div>
          )}
        </aside>

        {/* File Editor Form */}
        <form onSubmit={handleSave} className="p-5 space-y-4 min-w-0">
          <div className="flex flex-wrap items-center justify-between gap-2">
            {model.creatingNew ? (
              <div className="flex-1 min-w-[220px]">
                <label
                  htmlFor="new-cfg-path"
                  className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
                >
                  New .cfg File Path
                </label>
                <input
                  id="new-cfg-path"
                  value={model.newFilePath}
                  onChange={(e) => dispatch({ type: 'set_new_file_path', path: e.target.value })}
                  placeholder="custom-checks.cfg"
                  required
                  className="w-full max-w-sm rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-1.5 font-mono text-xs focus:border-sky-500 focus:outline-none"
                />
              </div>
            ) : (
              <div>
                <div className="font-mono text-sm font-bold text-slate-900 dark:text-slate-100">
                  {model.selectedPath || 'Select a .cfg file'}
                </div>
                {model.loadedSha && (
                  <div className="font-mono text-[11px] text-slate-500">
                    sha256={model.loadedSha.slice(0, 16)}
                    {model.loadedUpdatedAt
                      ? ` · updated ${new Date(model.loadedUpdatedAt).toLocaleString()}`
                      : ''}
                  </div>
                )}
              </div>
            )}

            {canEditConfig && model.selectedPath && !model.creatingNew && (
              <div className="flex items-center gap-2">
                {model.confirmDelete ? (
                  <>
                    <button
                      type="button"
                      disabled={deleting}
                      onClick={() => dispatch({ type: 'confirm_delete', canEditConfig })}
                      className="inline-flex items-center gap-1 rounded-lg bg-rose-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-rose-500 disabled:opacity-50"
                    >
                      <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                      {deleting ? 'Deleting…' : 'Confirm Delete'}
                    </button>
                    <button
                      type="button"
                      disabled={deleting}
                      onClick={() => dispatch({ type: 'cancel_delete' })}
                      className="rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-1.5 text-xs disabled:opacity-50"
                    >
                      Cancel
                    </button>
                  </>
                ) : (
                  <button
                    type="button"
                    disabled={saving || deleting || loadingFile || !hasLoadedSelected}
                    onClick={() => dispatch({ type: 'prompt_delete' })}
                    className="inline-flex items-center gap-1 rounded-lg border border-rose-500/40 bg-rose-500/10 px-2.5 py-1.5 text-xs font-medium text-rose-600 dark:text-rose-300 hover:bg-rose-500/20 disabled:cursor-not-allowed disabled:opacity-50"
                  >
                    <Trash2 className="h-3.5 w-3.5" aria-hidden="true" /> Delete File
                  </button>
                )}
              </div>
            )}
          </div>

          <div className="flex items-start overflow-hidden rounded-xl border border-slate-700 bg-slate-950 focus-within:border-sky-500">
            <LineNumberGutter lineCount={lineCount} gutterRef={gutterRef} />
            <textarea
              ref={textareaRef}
              aria-label="Config file content"
              aria-describedby={canEditConfig ? 'cfg-editor-kbd-hint' : undefined}
              wrap="off"
              rows={14}
              value={model.editorContent}
              onChange={(e) => dispatch({ type: 'set_editor_content', content: e.target.value })}
              onKeyDown={handleEditorKeyDown}
              onScroll={handleEditorScroll}
              readOnly={!canEditConfig}
              disabled={loadingFile || !hasLoadedSelected}
              placeholder={
                loadingFile
                  ? 'Loading file content…'
                  : 'Select a file on the left or click New .cfg File.'
              }
              className="w-full resize-y bg-transparent p-3 font-mono text-xs leading-5 text-slate-200 focus:outline-none disabled:opacity-60"
            />
          </div>
          {canEditConfig && (
            <p id="cfg-editor-kbd-hint" className="text-[11px] text-slate-500 dark:text-slate-400">
              Keyboard: press{' '}
              <kbd className="rounded border border-slate-300 dark:border-slate-700 px-1 py-0.5 font-mono text-[10px]">
                Tab
              </kbd>{' '}
              to insert 2 spaces, or{' '}
              <kbd className="rounded border border-slate-300 dark:border-slate-700 px-1 py-0.5 font-mono text-[10px]">
                Esc
              </kbd>{' '}
              to exit the editor.
            </p>
          )}

          <div className="flex flex-wrap items-end gap-3">
            <div className="flex-1 min-w-[220px]">
              <label
                htmlFor="cfg-commit-message"
                className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
              >
                Commit Message
              </label>
              <input
                id="cfg-commit-message"
                value={model.commitMessage}
                onChange={(e) => dispatch({ type: 'set_commit_message', message: e.target.value })}
                disabled={!canEditConfig || loadingFile || !hasLoadedSelected}
                placeholder="Describe this configuration change…"
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-2 text-xs focus:border-sky-500 focus:outline-none disabled:opacity-60"
              />
            </div>

            {canEditConfig ? (
              <button
                type="submit"
                disabled={saving || loadingFile || !hasLoadedSelected || !targetPath.trim()}
                className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-600 px-4 py-2 text-xs font-semibold text-white hover:bg-emerald-500 disabled:cursor-not-allowed disabled:opacity-50"
              >
                <Save className="h-3.5 w-3.5" aria-hidden="true" />
                {saving ? 'Validating & Reloading…' : 'Save & Hot Reload'}
              </button>
            ) : (
              <span className="text-xs text-slate-500">
                Admin or delegated config editor role required to save changes.
              </span>
            )}
          </div>

          {model.pendingIntent && (
            <div
              role="alertdialog"
              aria-label="Discard unsaved changes"
              data-testid="discard-confirm-banner"
              className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-amber-500/40 bg-amber-500/10 px-4 py-2.5 text-xs text-amber-800 dark:text-amber-200"
            >
              <span>
                You have unsaved changes. Discard them and {pendingIntentLabel(model.pendingIntent)}?
              </span>
              <div className="flex items-center gap-2">
                <button
                  type="button"
                  onClick={() => dispatch({ type: 'confirm_pending_intent', isAdmin })}
                  className="rounded-md bg-amber-600 px-2.5 py-1 text-[11px] font-semibold text-white hover:bg-amber-500"
                >
                  Discard &amp; Continue
                </button>
                <button
                  type="button"
                  onClick={() => dispatch({ type: 'dismiss_pending_intent' })}
                  className="rounded-md border border-amber-500/40 px-2.5 py-1 text-[11px] font-semibold hover:bg-amber-500/20"
                >
                  Keep Editing
                </button>
              </div>
            </div>
          )}

          {model.saveSuccess && (
            <div
              role="status"
              className="flex items-center gap-2 rounded-xl border border-emerald-500/35 bg-emerald-500/10 px-4 py-2.5 font-mono text-xs text-emerald-700 dark:text-emerald-300"
            >
              <CheckCircle2 className="h-4 w-4 shrink-0" aria-hidden="true" />
              <span>{model.saveSuccess}</span>
            </div>
          )}

          {(model.saveError || model.saveIssues.length > 0) && (
            <div
              role="alert"
              className="rounded-xl border border-rose-500/40 bg-rose-500/10 p-4 space-y-2 text-xs text-rose-700 dark:text-rose-300"
            >
              <div className="flex flex-wrap items-center justify-between gap-2 font-semibold">
                <div className="flex items-center gap-2">
                  <XCircle className="h-4 w-4 shrink-0" aria-hidden="true" />
                  <span>
                    {isConflictError
                      ? 'Concurrent modification conflict detected'
                      : 'Arbiter rejected configuration change'}
                  </span>
                </div>
                {isConflictError && model.selectedPath && (
                  <button
                    type="button"
                    onClick={() => dispatch({ type: 'reload_selected_file' })}
                    className="rounded-md border border-rose-500/40 bg-rose-500/20 px-2.5 py-1 text-[11px] font-semibold hover:bg-rose-500/30"
                  >
                    Reload Latest Version
                  </button>
                )}
              </div>
              {model.saveError && (
                <div className="whitespace-pre-wrap font-mono text-[11px]">{model.saveError}</div>
              )}
              {model.saveIssues.length > 0 && (
                <div className="space-y-1.5 pt-1">
                  {model.saveIssues.map((issue, idx) => (
                    <div
                      key={idx}
                      className="rounded-lg border border-rose-500/30 bg-rose-950/30 px-3 py-1.5 font-mono text-[11px]"
                    >
                      {issue.object ? `[${issue.object}] ` : ''}
                      {issue.file ?? ''}
                      {issue.line ? `:${issue.line}` : ''}
                      {issue.file || issue.line ? ': ' : ''}
                      {issue.message}
                    </div>
                  ))}
                </div>
              )}
            </div>
          )}
        </form>
      </div>

      {/* Revision History & Diff Panel */}
      <div className="border-t border-slate-200 dark:border-slate-800 p-5 space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <History className="h-4 w-4 text-indigo-500" aria-hidden="true" />
            <h3 className="text-sm font-semibold">Revision History ({revisions.length})</h3>
          </div>
          {model.selectedPath && !model.creatingNew && (
            <div className="flex rounded-lg border border-slate-300 dark:border-slate-700 p-0.5 text-[11px]">
              <button
                type="button"
                onClick={() => dispatch({ type: 'set_filter_revs_by_selected', value: false })}
                className={`rounded-md px-2.5 py-1 font-medium ${
                  !model.filterRevsBySelected ? 'bg-sky-600 text-white' : 'text-slate-500'
                }`}
              >
                All Files
              </button>
              <button
                type="button"
                onClick={() => dispatch({ type: 'set_filter_revs_by_selected', value: true })}
                className={`rounded-md px-2.5 py-1 font-medium font-mono ${
                  model.filterRevsBySelected ? 'bg-sky-600 text-white' : 'text-slate-500'
                }`}
              >
                {model.selectedPath}
              </button>
            </div>
          )}
        </div>

        {model.rollbackBanner && (
          <div
            role="status"
            className="flex items-center gap-2 rounded-xl border border-emerald-500/35 bg-emerald-500/10 px-4 py-2.5 font-mono text-xs text-emerald-700 dark:text-emerald-300"
          >
            <CheckCircle2 className="h-4 w-4 shrink-0" aria-hidden="true" />
            <span>{model.rollbackBanner}</span>
          </div>
        )}

        {model.rollbackError && (
          <div
            role="alert"
            className="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 text-xs text-rose-700 dark:text-rose-300"
          >
            {model.rollbackError}
          </div>
        )}

        {!isAdmin ? (
          <div className="py-4 text-center text-xs text-slate-500">
            Administrator access is required to browse full configuration revision history.
          </div>
        ) : loadingRevisions ? (
          <div className="py-6 text-center text-xs text-slate-400">Loading revision history…</div>
        ) : revisionsIsError ? (
          <div
            role="alert"
            data-testid="revisions-error-banner"
            className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-3 text-xs text-rose-700 dark:text-rose-300"
          >
            <span>
              Failed to load revision history:{' '}
              {revisionsError instanceof Error ? revisionsError.message : 'request error'}
            </span>
            <button
              type="button"
              onClick={() => void refetchRevisions()}
              className="rounded-md border border-rose-500/40 bg-rose-500/15 px-2.5 py-1 font-semibold hover:bg-rose-500/25"
            >
              Retry
            </button>
          </div>
        ) : revisions.length === 0 ? (
          <div className="py-6 text-center text-xs text-slate-500">
            No configuration revisions recorded yet. Save an edit above to create the first
            revision.
          </div>
        ) : (
          <div className="space-y-2.5 max-h-[420px] overflow-y-auto pr-1">
            {revisions.map((rev) => {
              const isDiffOpen = model.expandedDiffId === rev.id;
              const diffLines = isDiffOpen ? activeDiffLines : [];
              return (
                <div
                  key={rev.id}
                  data-testid={`config-revision-${rev.id}`}
                  className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-950/60 p-3.5 space-y-2.5"
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex flex-wrap items-center gap-2 text-xs">
                      <span className="rounded bg-indigo-500/15 px-1.5 py-0.5 font-mono text-[11px] font-bold text-indigo-700 dark:text-indigo-300">
                        #{rev.id}
                      </span>
                      <span className="font-mono font-semibold text-sky-600 dark:text-sky-400">
                        {rev.path}
                      </span>
                      <span className="text-slate-700 dark:text-slate-200">
                        {rev.message || 'Config edit'}
                      </span>
                    </div>

                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-mono text-[11px] text-slate-500">
                        by {rev.author} · {rev.sha256.slice(0, 8)} ·{' '}
                        {new Date(rev.created_at).toLocaleString()}
                      </span>
                      <button
                        type="button"
                        aria-expanded={isDiffOpen}
                        onClick={() => dispatch({ type: 'toggle_diff', revisionId: rev.id })}
                        className="inline-flex items-center gap-1 rounded-md border border-slate-300 dark:border-slate-700 px-2 py-1 text-[11px] font-medium hover:bg-slate-200/70 dark:hover:bg-slate-800"
                      >
                        {isDiffOpen ? (
                          <ChevronDown className="h-3 w-3" aria-hidden="true" />
                        ) : (
                          <ChevronRight className="h-3 w-3" aria-hidden="true" />
                        )}
                        Diff
                      </button>
                      <button
                        type="button"
                        disabled={rollingBackId !== null || saving || deleting}
                        onClick={() =>
                          dispatch({ type: 'request_rollback', revision: rev, isAdmin })
                        }
                        className="inline-flex items-center gap-1 rounded-md border border-amber-500/40 bg-amber-500/10 px-2.5 py-1 text-[11px] font-semibold text-amber-700 dark:text-amber-300 hover:bg-amber-500/20 disabled:opacity-50"
                      >
                        <RotateCcw className="h-3 w-3" aria-hidden="true" />
                        {rollingBackId === rev.id ? 'Rolling back…' : 'Rollback'}
                      </button>
                    </div>
                  </div>

                  {isDiffOpen && (
                    <div className="overflow-hidden rounded-lg border border-slate-700 bg-slate-950 font-mono text-[11px]">
                      <VirtualizedDiffViewer lines={diffLines} />
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        )}
      </div>
    </section>
  );
};
