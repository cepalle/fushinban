// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { memo, useEffect, useMemo, useRef } from 'react';
import { CheckCircle2, Save, Trash2, XCircle } from 'lucide-react';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import {
  activeTargetPath,
  hasLoadedSelectedFile,
  isConfigEditorDirty,
  isConflictErrorCode,
  pendingIntentLabel,
  type ConfigEditorModel,
  type ConfigEditorMsg,
} from './configEditorMachine';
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

interface Props {
  model: ConfigEditorModel;
  canEditConfig: boolean;
  isAdmin: boolean;
  dispatch: React.Dispatch<ConfigEditorMsg>;
}

export const ConfigCodeEditor: React.FC<Props> = ({
  model,
  canEditConfig,
  isAdmin,
  dispatch,
}) => {
  const [dateFormat] = useDateFormat();
  const textareaRef = useRef<HTMLTextAreaElement | null>(null);
  const gutterRef = useRef<HTMLDivElement | null>(null);

  const loadingFile = model.operation.kind === 'loading';
  const saving = model.operation.kind === 'saving';
  const deleting = model.operation.kind === 'deleting';
  const hasLoadedSelected = hasLoadedSelectedFile(model);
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
    <form onSubmit={handleSave} className="p-5 space-y-4 min-w-0">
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
              {isConfigEditorDirty(model) && (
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
                <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Delete File')}
              </button>
            )}
          </div>
        )}
      </div>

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
      {canEditConfig && (
        <p id="cfg-editor-kbd-hint" className="text-[11px] text-slate-600 dark:text-slate-400">
          <Trans
            message={msg('Keyboard: press {tab} to insert 2 spaces, or {escape} to exit the editor.')}
            values={{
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
          <button
            type="submit"
            disabled={saving || loadingFile || !hasLoadedSelected || !targetPath.trim()}
            className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-700 px-4 py-2 text-xs font-semibold text-white hover:bg-emerald-800 disabled:cursor-not-allowed disabled:opacity-50"
          >
            <Save className="h-3.5 w-3.5" aria-hidden="true" />
            {saving ? t('Validating & Reloading…') : t('Save & Hot Reload')}
          </button>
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
            {t('You have unsaved changes. Discard them and {pendingIntent}?', { pendingIntent: pendingIntentLabel(model.pendingIntent) })}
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
  );
};
