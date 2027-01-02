// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  AlertTriangle,
  CheckCircle2,
  ChevronDown,
  Code2,
  FileCheck2,
  FileDiff,
  Pencil,
  Save,
  Trash2,
  XCircle,
} from 'lucide-react';
import type { ValidationIssue } from '../../api/types';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import { computeLineDiff } from '../../utils/lineDiff';
import {
  activeTargetPath,
  hasLoadedSelectedFile,
  isConfigEditorDirty,
  isConflictErrorCode,
  pendingIntentLabel,
  type ConfigEditorModel,
  type ConfigEditorMsg,
} from './configEditorMachine';
import {
  CONFIG_SNIPPETS,
  insertSnippetAtCursor,
  lineSelectionRange,
  summarizeDiffCounts,
} from './configWorkbenchPure';
import { VirtualizedDiffViewer } from './VirtualizedDiffViewer';
import { Trans } from '../../i18n/Trans';
import { msg, show, t } from '../../i18n/i18n';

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
      className="shrink-0 select-none overflow-hidden border-r border-slate-800 bg-slate-900/70 px-2.5 py-3 text-right font-mono text-xs leading-5 text-slate-400 tabular-nums"
      style={{ height: 'calc(14 * 1.25rem + 1.5rem)' }}
    >
      <pre className="m-0 font-mono text-xs leading-5">{gutterText}</pre>
    </div>
  );
});

function issueMatchesFile(issueFile: string | undefined, activeFile: string): boolean {
  if (!issueFile) return true;
  const normIssue = issueFile.replace(/\\/g, '/').trim();
  const normActive = activeFile.replace(/\\/g, '/').trim();
  if (!normIssue || !normActive) return true;
  return (
    normIssue === normActive ||
    normIssue.endsWith(`/${normActive}`) ||
    normActive.endsWith(`/${normIssue}`)
  );
}

const IssueList: React.FC<{
  issues: readonly ValidationIssue[];
  tone: 'error' | 'warning';
  activeFile: string;
  onJumpToLine: (line: number) => void;
}> = ({ issues, tone, activeFile, onJumpToLine }) => {
  const rowClass =
    tone === 'error'
      ? 'border-rose-500/30 bg-rose-950/30 text-rose-800 dark:text-rose-200'
      : 'border-amber-500/30 bg-amber-500/10 text-amber-900 dark:text-amber-200';
  return (
    <div className="space-y-1.5 pt-1">
      {issues.map((issue, idx) => {
        const lineNum = typeof issue.line === 'number' && issue.line > 0 ? issue.line : null;
        const canJump = lineNum !== null && issueMatchesFile(issue.file, activeFile);
        const prefix = `${issue.object ? `[${issue.object}] ` : ''}${issue.file ?? ''}${
          lineNum !== null ? `:${lineNum}` : ''
        }${issue.file || lineNum !== null ? ': ' : ''}`;
        return (
          <div
            key={idx}
            className={`flex flex-wrap items-center justify-between gap-2 rounded-lg border px-3 py-1.5 font-mono text-[11px] ${rowClass}`}
          >
            <span className="min-w-0 flex-1 break-words">
              {prefix}
              {issue.message}
            </span>
            {canJump && (
              <button
                type="button"
                onClick={() => onJumpToLine(lineNum)}
                className="shrink-0 rounded border border-current/40 px-2 py-0.5 font-sans text-[10px] font-semibold hover:bg-black/10 dark:hover:bg-white/10"
              >
                {t('Line {line}', { line: lineNum })}
              </button>
            )}
          </div>
        );
      })}
    </div>
  );
};

interface Props {
  model: ConfigEditorModel;
  canEditConfig: boolean;
  isAdmin: boolean;
  dispatch: React.Dispatch<ConfigEditorMsg>;
  jumpToLine?: { readonly line: number; readonly token: number } | null;
}

export const ConfigCodeEditor: React.FC<Props> = ({
  model,
  canEditConfig,
  isAdmin,
  dispatch,
  jumpToLine = null,
}) => {
  const [dateFormat] = useDateFormat();
  const [editorMode, setEditorMode] = useState<'write' | 'diff'>('write');
  const [snippetsOpen, setSnippetsOpen] = useState(false);
  const textareaRef = useRef<HTMLTextAreaElement | null>(null);
  const gutterRef = useRef<HTMLDivElement | null>(null);
  const snippetMenuRef = useRef<HTMLDivElement | null>(null);
  const lastJumpTokenRef = useRef<number>(-1);

  const loadingFile = model.operation.kind === 'loading';
  const validating = model.operation.kind === 'validating';
  const saving = model.operation.kind === 'saving';
  const deleting = model.operation.kind === 'deleting';
  const hasLoadedSelected = hasLoadedSelectedFile(model);
  const isConflictError = isConflictErrorCode(model.saveErrorCode);
  const targetPath = activeTargetPath(model);
  const dirty = isConfigEditorDirty(model);

  const lineCount = useMemo(() => {
    if (!model.editorContent) return 1;
    let lines = 1;
    for (let i = 0; i < model.editorContent.length; i += 1) {
      if (model.editorContent.charCodeAt(i) === 10) lines += 1;
    }
    return lines;
  }, [model.editorContent]);

  const diffBaseline = model.creatingNew ? '' : model.savedContent;
  const previewDiffLines = useMemo(
    () => (dirty || editorMode === 'diff' ? computeLineDiff(diffBaseline, model.editorContent) : []),
    [dirty, editorMode, diffBaseline, model.editorContent],
  );
  const diffCounts = useMemo(() => summarizeDiffCounts(previewDiffLines), [previewDiffLines]);

  const jumpToEditorLine = useCallback(
    (lineNumber: number) => {
      setEditorMode('write');
      const { start, end } = lineSelectionRange(model.editorContent, lineNumber);
      const focusLine = () => {
        const ta = textareaRef.current;
        if (!ta) return;
        ta.focus();
        ta.setSelectionRange(start, end);
        const scrollTop = Math.max(0, (Math.max(1, lineNumber) - 4) * 20);
        ta.scrollTop = scrollTop;
        if (gutterRef.current) {
          gutterRef.current.scrollTop = scrollTop;
        }
      };
      if (editorMode === 'diff') {
        window.requestAnimationFrame(focusLine);
      } else {
        focusLine();
      }
    },
    [model.editorContent, editorMode],
  );

  // Apply external jump-to-line (e.g. from ObjectBrowser provenance) once target file is loaded.
  useEffect(() => {
    if (!jumpToLine || !hasLoadedSelected || loadingFile) return;
    if (lastJumpTokenRef.current === jumpToLine.token) return;
    lastJumpTokenRef.current = jumpToLine.token;
    jumpToEditorLine(jumpToLine.line);
  }, [jumpToLine, hasLoadedSelected, loadingFile, jumpToEditorLine]);

  // Close snippet dropdown on outside click or Escape.
  useEffect(() => {
    if (!snippetsOpen) return;
    const onPointerDown = (e: PointerEvent) => {
      if (
        snippetMenuRef.current &&
        e.target instanceof Node &&
        !snippetMenuRef.current.contains(e.target)
      ) {
        setSnippetsOpen(false);
      }
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setSnippetsOpen(false);
    };
    document.addEventListener('pointerdown', onPointerDown);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('pointerdown', onPointerDown);
      document.removeEventListener('keydown', onKeyDown);
    };
  }, [snippetsOpen]);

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
  }, [editorMode]);

  const insertSnippet = (template: string) => {
    setSnippetsOpen(false);
    setEditorMode('write');
    const ta = textareaRef.current;
    const start = ta ? ta.selectionStart : model.editorContent.length;
    const end = ta ? ta.selectionEnd : model.editorContent.length;
    const inserted = insertSnippetAtCursor(model.editorContent, start, end, template);
    dispatch({ type: 'set_editor_content', content: inserted.content });
    window.requestAnimationFrame(() => {
      const nextTa = textareaRef.current;
      if (nextTa) {
        nextTa.focus();
        nextTa.setSelectionRange(inserted.cursorStart, inserted.cursorEnd);
      }
    });
  };

  const handleEditorKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's') {
      e.preventDefault();
      if (canEditConfig && hasLoadedSelected && dirty && targetPath.trim()) {
        dispatch({ type: 'request_save', canEditConfig });
      }
      return;
    }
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

  const handleFormKeyDown = (e: React.KeyboardEvent<HTMLFormElement>) => {
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's') {
      e.preventDefault();
      if (canEditConfig && hasLoadedSelected && dirty && targetPath.trim()) {
        dispatch({ type: 'request_save', canEditConfig });
      }
    }
  };

  return (
    <form onSubmit={handleSave} onKeyDown={handleFormKeyDown} className="p-5 space-y-4 min-w-0">
      <div className="flex flex-wrap items-center justify-between gap-2">
        {model.creatingNew ? (
          <div className="flex-1 min-w-[220px]">
            <label
              htmlFor="new-cfg-path"
              className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
            >
              {t('New .cfg File Path')}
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
              {model.selectedPath || t('Select a .cfg file')}
              {dirty && (
                <span className="ml-2 rounded bg-amber-500/20 px-1.5 py-0.5 font-sans text-[10px] font-semibold text-amber-800 dark:text-amber-300">
                  {t('Unsaved changes')}
                </span>
              )}
            </div>
            {model.loadedSha && (
              <div className="font-mono text-[11px] text-slate-600 dark:text-slate-400">
                sha256={model.loadedSha.slice(0, 16)}
                {model.loadedUpdatedAt &&
                  ` · ${t('updated {date}', { date: formatNagiosDate(model.loadedUpdatedAt, dateFormat) })}`}
              </div>
            )}
          </div>
        )}

        <div className="flex flex-wrap items-center gap-2">
          {hasLoadedSelected && (
            <div
              role="group"
              aria-label={t('Editor view mode')}
              className="inline-flex rounded-lg border border-slate-300 dark:border-slate-700 p-0.5 text-[11px]"
            >
              <button
                type="button"
                aria-pressed={editorMode === 'write'}
                onClick={() => setEditorMode('write')}
                className={`inline-flex items-center gap-1 rounded-md px-2.5 py-1 font-medium ${
                  editorMode === 'write'
                    ? 'bg-sky-700 text-white'
                    : 'text-slate-600 hover:bg-slate-100 dark:text-slate-400 dark:hover:bg-slate-800'
                }`}
              >
                <Pencil className="h-3 w-3" aria-hidden="true" />
                {t('Write')}
              </button>
              <button
                type="button"
                aria-pressed={editorMode === 'diff'}
                onClick={() => setEditorMode('diff')}
                className={`inline-flex items-center gap-1 rounded-md px-2.5 py-1 font-medium ${
                  editorMode === 'diff'
                    ? 'bg-sky-700 text-white'
                    : 'text-slate-600 hover:bg-slate-100 dark:text-slate-400 dark:hover:bg-slate-800'
                }`}
              >
                <FileDiff className="h-3 w-3" aria-hidden="true" />
                <span>{t('Diff Preview')}</span>
                {(diffCounts.added > 0 || diffCounts.removed > 0) && (
                  <span className="ml-0.5 font-mono text-[10px] tabular-nums opacity-90">
                    +{diffCounts.added}/-{diffCounts.removed}
                  </span>
                )}
              </button>
            </div>
          )}

          {canEditConfig && hasLoadedSelected && (
            <div ref={snippetMenuRef} className="relative">
              <button
                type="button"
                aria-expanded={snippetsOpen}
                aria-haspopup="menu"
                disabled={loadingFile || saving || deleting}
                onClick={() => setSnippetsOpen((v) => !v)}
                className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
              >
                <Code2 className="h-3.5 w-3.5 text-sky-600 dark:text-sky-400" aria-hidden="true" />
                <span>{t('Insert snippet')}</span>
                <ChevronDown className="h-3 w-3" aria-hidden="true" />
              </button>
              {snippetsOpen && (
                <div
                  role="menu"
                  aria-label={t('Configuration block snippets')}
                  className="absolute right-0 top-full z-30 mt-1 w-52 rounded-xl border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 py-1 shadow-xl"
                >
                  {CONFIG_SNIPPETS.map((snippet) => (
                    <button
                      key={snippet.id}
                      type="button"
                      role="menuitem"
                      onClick={() => insertSnippet(snippet.template)}
                      className="block w-full px-3 py-1.5 text-left text-xs text-slate-700 hover:bg-slate-100 dark:text-slate-200 dark:hover:bg-slate-800"
                    >
                      {t(snippet.label)}
                    </button>
                  ))}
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
                    {deleting ? t('Deleting…') : t('Confirm Delete')}
                  </button>
                  <button
                    type="button"
                    disabled={deleting}
                    onClick={() => dispatch({ type: 'cancel_delete' })}
                    className="rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-1.5 text-xs disabled:opacity-50"
                  >
                    {t('Cancel')}
                  </button>
                </>
              ) : (
                <button
                  type="button"
                  disabled={saving || deleting || loadingFile || !hasLoadedSelected}
                  onClick={() => dispatch({ type: 'prompt_delete' })}
                  className="inline-flex items-center gap-1 rounded-lg border border-rose-500/40 bg-rose-500/10 px-2.5 py-1.5 text-xs font-medium text-rose-800 dark:text-rose-300 hover:bg-rose-500/20 disabled:cursor-not-allowed disabled:opacity-50"
                >
                  <Trash2 className="h-3.5 w-3.5" aria-hidden="true" /> {t('Delete File')}
                </button>
              )}
            </div>
          )}
        </div>
      </div>

      {editorMode === 'diff' && hasLoadedSelected ? (
        <div
          data-testid="cfg-editor-diff-preview"
          className="overflow-hidden rounded-xl border border-slate-700 bg-slate-950"
        >
          <div className="flex items-center justify-between border-b border-slate-800 bg-slate-900/90 px-3 py-2 text-[11px] font-mono text-slate-300">
            <span>{targetPath || t('Unsaved file')}</span>
            <span className="tabular-nums">
              <span className="text-emerald-400">+{diffCounts.added}</span>{' '}
              <span className="text-rose-400">-{diffCounts.removed}</span>
            </span>
          </div>
          <VirtualizedDiffViewer
            lines={previewDiffLines}
            maxHeightClass="max-h-80"
            testId="cfg-preview-diff-scroll"
            emptyLabel={t('No unsaved changes to preview.')}
          />
        </div>
      ) : (
        <div className="flex items-start overflow-hidden rounded-xl border border-slate-700 bg-slate-950 focus-within:border-sky-500">
          <LineNumberGutter lineCount={lineCount} gutterRef={gutterRef} />
          <textarea
            ref={textareaRef}
            aria-label={t('Config file content')}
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
                ? t('Loading file content…')
                : t('Select a file on the left or click New .cfg File.')
            }
            className="w-full resize-y bg-transparent p-3 font-mono text-xs leading-5 text-slate-200 focus:outline-none disabled:opacity-60"
          />
        </div>
      )}

      {canEditConfig && (
        <p id="cfg-editor-kbd-hint" className="text-[11px] text-slate-600 dark:text-slate-400">
          <Trans
            message={msg('Keyboard: press {save} to save, {tab} to insert 2 spaces, or {escape} to exit the editor.')}
            values={{
              save: (
                <kbd className="rounded border border-slate-300 dark:border-slate-700 px-1 py-0.5 font-mono text-[10px]">
                  {'Ctrl+S'}
                </kbd>
              ),
              tab: (
                <kbd className="rounded border border-slate-300 dark:border-slate-700 px-1 py-0.5 font-mono text-[10px]">
                  Tab
                </kbd>
              ),
              escape: (
                <kbd className="rounded border border-slate-300 dark:border-slate-700 px-1 py-0.5 font-mono text-[10px]">
                  Esc
                </kbd>
              ),
            }}
          />
        </p>
      )}

      <div className="flex flex-wrap items-end gap-3">
        <div className="flex-1 min-w-[220px]">
          <label
            htmlFor="cfg-commit-message"
            className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
          >
            {t('Commit Message')}
          </label>
          <input
            id="cfg-commit-message"
            value={model.commitMessage}
            onChange={(e) => dispatch({ type: 'set_commit_message', message: e.target.value })}
            disabled={!canEditConfig || loadingFile || !hasLoadedSelected}
            placeholder={t('Describe this configuration change…')}
            className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-2 text-xs focus:border-sky-500 focus:outline-none disabled:opacity-60"
          />
        </div>

        {canEditConfig ? (
          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              disabled={validating || saving || deleting || loadingFile || !hasLoadedSelected}
              onClick={() => dispatch({ type: 'request_validate' })}
              className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3.5 py-2 text-xs font-semibold text-slate-800 dark:text-slate-100 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:cursor-not-allowed disabled:opacity-50"
            >
              <FileCheck2 className="h-3.5 w-3.5 text-sky-600 dark:text-sky-400" aria-hidden="true" />
              {validating ? t('Validating…') : t('Validate')}
            </button>
            <button
              type="submit"
              disabled={saving || validating || loadingFile || !hasLoadedSelected || !targetPath.trim()}
              className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-700 px-4 py-2 text-xs font-semibold text-white hover:bg-emerald-800 disabled:cursor-not-allowed disabled:opacity-50"
            >
              <Save className="h-3.5 w-3.5" aria-hidden="true" />
              {saving ? t('Validating & Reloading…') : t('Save & Hot Reload')}
            </button>
          </div>
        ) : (
          <span className="text-xs text-slate-600 dark:text-slate-400">
            {t('Admin or delegated config editor role required to save changes.')}
          </span>
        )}
      </div>

      {model.pendingIntent && (
        <div
          role="alertdialog"
          aria-label={t('Discard unsaved changes')}
          data-testid="discard-confirm-banner"
          className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-amber-500/40 bg-amber-500/10 px-4 py-2.5 text-xs text-amber-800 dark:text-amber-200"
        >
          <span>
            {t('You have unsaved changes. Discard them and {pendingIntent}?', {
              pendingIntent: pendingIntentLabel(model.pendingIntent),
            })}
          </span>
          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={() => dispatch({ type: 'confirm_pending_intent', isAdmin })}
              className="rounded-md bg-amber-700 px-2.5 py-1 text-[11px] font-semibold text-white hover:bg-amber-800"
            >
              {t('Discard & Continue')}
            </button>
            <button
              type="button"
              onClick={() => dispatch({ type: 'dismiss_pending_intent' })}
              className="rounded-md border border-amber-500/40 px-2.5 py-1 text-[11px] font-semibold hover:bg-amber-500/20"
            >
              {t('Keep Editing')}
            </button>
          </div>
        </div>
      )}

      {model.validationError && (
        <div
          role="alert"
          data-testid="cfg-validate-error"
          className="flex items-center gap-2 rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 text-xs text-rose-800 dark:text-rose-300"
        >
          <XCircle className="h-4 w-4 shrink-0" aria-hidden="true" />
          <span>{show(model.validationError)}</span>
        </div>
      )}

      {model.validationResult && (() => {
        const valErrors = model.validationResult.errors ?? [];
        const valWarnings = model.validationResult.warnings ?? [];
        const valCounts = model.validationResult.counts ?? {};
        return (
          <div
            role={model.validationResult.valid ? 'status' : 'alert'}
            data-testid="cfg-validate-result"
            className={`rounded-xl border p-4 space-y-2 text-xs ${
              model.validationResult.valid
                ? 'border-emerald-500/35 bg-emerald-500/10 text-emerald-900 dark:text-emerald-200'
                : 'border-rose-500/40 bg-rose-500/10 text-rose-800 dark:text-rose-300'
            }`}
          >
            <div className="flex flex-wrap items-center justify-between gap-2 font-semibold">
              <div className="flex items-center gap-2">
                {model.validationResult.valid ? (
                  <CheckCircle2 className="h-4 w-4 shrink-0 text-emerald-600 dark:text-emerald-400" aria-hidden="true" />
                ) : (
                  <XCircle className="h-4 w-4 shrink-0 text-rose-600 dark:text-rose-400" aria-hidden="true" />
                )}
                <span>
                  {model.validationResult.valid
                    ? t('Dry-run validation passed')
                    : t('Dry-run validation found {count} error(s)', {
                        count: valErrors.length,
                      })}
                </span>
              </div>
              {Object.keys(valCounts).length > 0 && (
                <div className="flex flex-wrap gap-2 font-mono text-[11px] font-normal opacity-90">
                  {Object.entries(valCounts).map(([k, v]) => (
                    <span key={k}>
                      {k}={v}
                    </span>
                  ))}
                </div>
              )}
            </div>
            {valErrors.length > 0 && (
              <IssueList
                issues={valErrors}
                tone="error"
                activeFile={targetPath}
                onJumpToLine={jumpToEditorLine}
              />
            )}
            {valWarnings.length > 0 && (
              <div className="space-y-1.5 pt-1">
                <div className="flex items-center gap-1.5 font-semibold text-amber-800 dark:text-amber-300">
                  <AlertTriangle className="h-3.5 w-3.5" aria-hidden="true" />
                  <span>
                    {t('{count} warning(s)', { count: valWarnings.length })}
                  </span>
                </div>
                <IssueList
                  issues={valWarnings}
                  tone="warning"
                  activeFile={targetPath}
                  onJumpToLine={jumpToEditorLine}
                />
              </div>
            )}
          </div>
        );
      })()}

      {model.saveSuccess && (
        <div
          role="status"
          className="flex items-center gap-2 rounded-xl border border-emerald-500/35 bg-emerald-500/10 px-4 py-2.5 font-mono text-xs text-emerald-800 dark:text-emerald-300"
        >
          <CheckCircle2 className="h-4 w-4 shrink-0" aria-hidden="true" />
          <span>{show(model.saveSuccess)}</span>
        </div>
      )}

      {(model.saveError || model.saveIssues.length > 0) && (
        <div
          role="alert"
          className="rounded-xl border border-rose-500/40 bg-rose-500/10 p-4 space-y-2 text-xs text-rose-800 dark:text-rose-300"
        >
          <div className="flex flex-wrap items-center justify-between gap-2 font-semibold">
            <div className="flex items-center gap-2">
              <XCircle className="h-4 w-4 shrink-0" aria-hidden="true" />
              <span>
                {isConflictError
                  ? t('Concurrent modification conflict detected')
                  : t('Arbiter rejected configuration change')}
              </span>
            </div>
            {isConflictError && model.selectedPath && (
              <button
                type="button"
                onClick={() => dispatch({ type: 'reload_selected_file' })}
                className="rounded-md border border-rose-500/40 bg-rose-500/20 px-2.5 py-1 text-[11px] font-semibold hover:bg-rose-500/30"
              >
                {t('Reload Latest Version')}
              </button>
            )}
          </div>
          {model.saveError && (
            <div className="whitespace-pre-wrap font-mono text-[11px]">{show(model.saveError)}</div>
          )}
          {model.saveIssues.length > 0 && (
            <IssueList
              issues={model.saveIssues}
              tone="error"
              activeFile={targetPath}
              onJumpToLine={jumpToEditorLine}
            />
          )}
        </div>
      )}
    </form>
  );
};
