// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react';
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
import type { AuthUser, ConfigRevision, ValidationIssue } from '../api/types';
import { useVirtualList } from '../hooks/useVirtualList';
import { assertNever } from '../utils/assertNever';

interface DiffLine {
  kind: 'same' | 'add' | 'del';
  text: string;
}

function diffLinePresentation(kind: DiffLine['kind']): { className: string; prefix: string } {
  switch (kind) {
    case 'add':
      return { className: 'bg-emerald-500/15 text-emerald-300', prefix: '+ ' };
    case 'del':
      return { className: 'bg-rose-500/15 text-rose-300', prefix: '- ' };
    case 'same':
      return { className: 'text-slate-400', prefix: '  ' };
    default:
      return assertNever(kind, 'ConfigFileEditor diff line kind');
  }
}

function computeLineDiff(before: string, after: string): DiffLine[] {
  const a = before ? before.replace(/\r\n/g, '\n').split('\n') : [];
  const b = after ? after.replace(/\r\n/g, '\n').split('\n') : [];

  if (a.length === 0 && b.length === 0) return [];
  if (a.length === 0) return b.map((text) => ({ kind: 'add', text }));
  if (b.length === 0) return a.map((text) => ({ kind: 'del', text }));

  // Trim shared leading/trailing lines so the LCS matrix only spans the changed hunk.
  let prefix = 0;
  while (prefix < a.length && prefix < b.length && a[prefix] === b[prefix]) {
    prefix += 1;
  }
  let suffix = 0;
  while (
    suffix < a.length - prefix &&
    suffix < b.length - prefix &&
    a[a.length - 1 - suffix] === b[b.length - 1 - suffix]
  ) {
    suffix += 1;
  }

  const aMid = a.slice(prefix, a.length - suffix);
  const bMid = b.slice(prefix, b.length - suffix);
  const prefixLines: DiffLine[] = a.slice(0, prefix).map((text) => ({ kind: 'same', text }));
  const suffixLines: DiffLine[] =
    suffix > 0 ? a.slice(a.length - suffix).map((text) => ({ kind: 'same', text })) : [];

  if (aMid.length === 0 && bMid.length === 0) {
    return prefixLines;
  }
  if (aMid.length === 0) {
    return [...prefixLines, ...bMid.map((text) => ({ kind: 'add' as const, text })), ...suffixLines];
  }
  if (bMid.length === 0) {
    return [...prefixLines, ...aMid.map((text) => ({ kind: 'del' as const, text })), ...suffixLines];
  }

  if (aMid.length * bMid.length > 250_000) {
    return [
      ...prefixLines,
      ...aMid.map((text) => ({ kind: 'del' as const, text })),
      ...bMid.map((text) => ({ kind: 'add' as const, text })),
      ...suffixLines,
    ];
  }

  const m = aMid.length;
  const n = bMid.length;
  const dp: number[][] = Array.from({ length: m + 1 }, () => new Array<number>(n + 1).fill(0));
  for (let i = m - 1; i >= 0; i -= 1) {
    const row = dp[i];
    const nextRow = dp[i + 1];
    if (!row || !nextRow) continue;
    for (let j = n - 1; j >= 0; j -= 1) {
      if (aMid[i] === bMid[j]) {
        row[j] = (nextRow[j + 1] ?? 0) + 1;
      } else {
        row[j] = Math.max(nextRow[j] ?? 0, row[j + 1] ?? 0);
      }
    }
  }

  const out: DiffLine[] = [...prefixLines];
  let i = 0;
  let j = 0;
  while (i < m && j < n) {
    const ai = aMid[i] ?? '';
    const bj = bMid[j] ?? '';
    if (ai === bj) {
      out.push({ kind: 'same', text: ai });
      i += 1;
      j += 1;
    } else if ((dp[i + 1]?.[j] ?? 0) >= (dp[i]?.[j + 1] ?? 0)) {
      out.push({ kind: 'del', text: ai });
      i += 1;
    } else {
      out.push({ kind: 'add', text: bj });
      j += 1;
    }
  }
  while (i < m) {
    out.push({ kind: 'del', text: aMid[i] ?? '' });
    i += 1;
  }
  while (j < n) {
    out.push({ kind: 'add', text: bMid[j] ?? '' });
    j += 1;
  }
  return [...out, ...suffixLines];
}

const newFileTemplate = `# Custom configuration
define command {
    command_name check_custom_dummy
    command_line builtin://check_dummy 0 "OK - Custom check"
}
`;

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
  const { scrollRef, virtualItems, paddingTop, paddingBottom } = useVirtualList({
    count: lines.length,
    estimateSize: 20,
    overscan: 16,
  });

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

  const [selectedPath, setSelectedPath] = useState<string>('');
  const [loadedPath, setLoadedPath] = useState<string>('');
  const [creatingNew, setCreatingNew] = useState(false);
  const [newFilePath, setNewFilePath] = useState('');
  const [editorContent, setEditorContent] = useState('');
  const [savedContent, setSavedContent] = useState('');
  const [loadedSha, setLoadedSha] = useState('');
  const [loadedUpdatedAt, setLoadedUpdatedAt] = useState('');
  const [commitMessage, setCommitMessage] = useState('');
  const [loadingFile, setLoadingFile] = useState(false);
  const [saving, setSaving] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [saveSuccess, setSaveSuccess] = useState('');
  const [saveError, setSaveError] = useState('');
  const [saveErrorCode, setSaveErrorCode] = useState('');
  const [saveIssues, setSaveIssues] = useState<ValidationIssue[]>([]);

  const [filterRevsBySelected, setFilterRevsBySelected] = useState(false);
  const [expandedDiffId, setExpandedDiffId] = useState<number | null>(null);
  const [rollingBackId, setRollingBackId] = useState<number | null>(null);
  const [rollbackBanner, setRollbackBanner] = useState('');
  const [rollbackError, setRollbackError] = useState('');
  const [pendingAction, setPendingAction] = useState<{ label: string; run: () => void } | null>(
    null,
  );
  const loadReqIdRef = useRef(0);
  const saveReqIdRef = useRef(0);
  const deleteReqIdRef = useRef(0);
  const selectedPathRef = useRef(selectedPath);
  const textareaRef = useRef<HTMLTextAreaElement | null>(null);
  const gutterRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    selectedPathRef.current = selectedPath;
  }, [selectedPath]);

  const hasLoadedSelected = creatingNew || (Boolean(selectedPath) && loadedPath === selectedPath);
  const isDirty = creatingNew
    ? newFilePath.trim() !== '' || editorContent !== savedContent
    : hasLoadedSelected && editorContent !== savedContent;
  const isConflictError =
    saveErrorCode === 'conflict' ||
    saveErrorCode === 'sha256_mismatch' ||
    saveErrorCode === 'precondition_failed';

  const lineCount = useMemo(() => {
    if (!editorContent) return 1;
    let lines = 1;
    for (let i = 0; i < editorContent.length; i += 1) {
      if (editorContent.charCodeAt(i) === 10) lines += 1;
    }
    return lines;
  }, [editorContent]);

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

  const runOrConfirmDiscard = useCallback(
    (label: string, action: () => void) => {
      if (!isDirty) {
        setPendingAction(null);
        action();
        return;
      }
      setPendingAction({ label, run: action });
    },
    [isDirty],
  );

  const revFilterPath =
    filterRevsBySelected && selectedPath && !creatingNew ? selectedPath : undefined;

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
    if (expandedDiffId === null) return [];
    const rev = revisions.find((r) => r.id === expandedDiffId);
    return rev ? computeLineDiff(rev.previous_content, rev.content) : [];
  }, [revisions, expandedDiffId]);

  const loadFile = useCallback(async (path: string) => {
    const reqId = ++loadReqIdRef.current;
    setSelectedPath(path);
    setLoadedPath('');
    setCreatingNew(false);
    setConfirmDelete(false);
    setPendingAction(null);
    setSaveError('');
    setSaveErrorCode('');
    setSaveIssues([]);
    setLoadingFile(true);
    try {
      const entry = await api.getConfigFile(path);
      if (reqId !== loadReqIdRef.current) return;
      const content = entry.content ?? '';
      setLoadedPath(entry.path || path);
      setEditorContent(content);
      setSavedContent(content);
      setLoadedSha(entry.sha256);
      setLoadedUpdatedAt(entry.updated_at);
    } catch (err) {
      if (reqId !== loadReqIdRef.current) return;
      setLoadedPath('');
      setEditorContent('');
      setSavedContent('');
      setLoadedSha('');
      setLoadedUpdatedAt('');
      setSaveError(err instanceof Error ? err.message : `Failed to load ${path}`);
    } finally {
      if (reqId === loadReqIdRef.current) {
        setLoadingFile(false);
      }
    }
  }, []);

  const handleSelectFile = useCallback(
    (path: string) => {
      if (!creatingNew && path === selectedPath) return;
      runOrConfirmDiscard(`switch to ${path}`, () => {
        void loadFile(path);
      });
    },
    [creatingNew, selectedPath, runOrConfirmDiscard, loadFile],
  );

  useEffect(() => {
    const firstFile = files[0];
    if (!creatingNew && !selectedPath && firstFile) {
      void loadFile(firstFile.path);
    }
  }, [files, creatingNew, selectedPath, loadFile]);

  const startNewFile = () => {
    runOrConfirmDiscard('create a new .cfg file', () => {
      loadReqIdRef.current += 1;
      setLoadingFile(false);
      setCreatingNew(true);
      setSelectedPath('');
      setLoadedPath('');
      setNewFilePath('');
      setEditorContent(newFileTemplate);
      setSavedContent(newFileTemplate);
      setLoadedSha('');
      setLoadedUpdatedAt('');
      setCommitMessage('');
      setConfirmDelete(false);
      setPendingAction(null);
      setSaveSuccess('');
      setSaveError('');
      setSaveErrorCode('');
      setSaveIssues([]);
    });
  };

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
    const next = `${editorContent.slice(0, start)}  ${editorContent.slice(end)}`;
    setEditorContent(next);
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

  const handleSave = async (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    if (!canEditConfig) return;
    const targetPath = (creatingNew ? newFilePath : selectedPath).trim();
    if (!targetPath) {
      setSaveError('File path is required (e.g. custom.cfg).');
      return;
    }
    if (!targetPath.endsWith('.cfg')) {
      setSaveError('Configuration file path must end with .cfg.');
      return;
    }

    const editorEpoch = ++loadReqIdRef.current;
    const activeSaveId = ++saveReqIdRef.current;
    setSaving(true);
    setSaveSuccess('');
    setSaveError('');
    setSaveErrorCode('');
    setSaveIssues([]);
    try {
      const res = await api.saveConfigFile({
        path: targetPath,
        content: editorContent,
        message:
          commitMessage.trim() || (creatingNew ? `Create ${targetPath}` : `Update ${targetPath}`),
        // Optimistic concurrency lock when updating an existing file.
        ...(!creatingNew && loadedSha ? { expected_sha256: loadedSha } : {}),
      });
      void invalidateAfterConfigChange(qc);
      if (editorEpoch !== loadReqIdRef.current) return;
      const savedPath = res.path || targetPath;
      setCreatingNew(false);
      setSelectedPath(savedPath);
      setLoadedPath(savedPath);
      setSavedContent(editorContent);
      setLoadedSha(res.sha256);
      setLoadedUpdatedAt(new Date().toISOString());
      setCommitMessage('');
      setSaveSuccess(
        `Saved ${res.path || targetPath} & reloaded Arbiter · file SHA-256 ${res.sha256.slice(0, 12)}${
          res.config_hash ? ` · config ${res.config_hash}` : ''
        }${res.message ? ` · ${res.message}` : ''}`,
      );
    } catch (err) {
      if (editorEpoch !== loadReqIdRef.current) return;
      if (err instanceof ApiError) {
        setSaveError(err.message);
        setSaveErrorCode(err.code ?? '');
        setSaveIssues(err.errors ?? []);
      } else {
        setSaveError(err instanceof Error ? err.message : 'Failed to save configuration file');
      }
    } finally {
      if (activeSaveId === saveReqIdRef.current) {
        setSaving(false);
      }
    }
  };

  const handleDelete = async () => {
    if (!canEditConfig || !selectedPath || creatingNew) return;
    const targetPath = selectedPath;
    const editorEpoch = ++loadReqIdRef.current;
    const activeDeleteId = ++deleteReqIdRef.current;
    setDeleting(true);
    setSaveError('');
    setSaveErrorCode('');
    setSaveSuccess('');
    try {
      await api.deleteConfigFile(targetPath, loadedSha || undefined);
      void invalidateAfterConfigChange(qc);
      if (editorEpoch !== loadReqIdRef.current) return;
      setConfirmDelete(false);
      setSelectedPath('');
      setLoadedPath('');
      setEditorContent('');
      setSavedContent('');
      setLoadedSha('');
      setLoadedUpdatedAt('');
      setSaveSuccess(`Deleted ${targetPath} and reloaded configuration.`);
    } catch (err) {
      if (editorEpoch !== loadReqIdRef.current) return;
      if (err instanceof ApiError) {
        setSaveError(err.message);
        setSaveErrorCode(err.code ?? '');
        setSaveIssues(err.errors ?? []);
      } else {
        setSaveError(err instanceof Error ? err.message : 'Failed to delete file');
      }
    } finally {
      if (activeDeleteId === deleteReqIdRef.current) {
        setDeleting(false);
      }
    }
  };

  const executeRollback = async (rev: ConfigRevision) => {
    const revPath = rev.path;
    const expectedEpoch = loadReqIdRef.current;
    setRollingBackId(rev.id);
    setRollbackBanner('');
    setRollbackError('');
    try {
      const res = await api.rollbackConfigRevision(rev.id);
      setRollbackBanner(
        `Rolled back ${res.path} to revision #${rev.id}${
          res.config_hash ? ` · config ${res.config_hash}` : ''
        }${res.message ? ` · ${res.message}` : ''}`,
      );
      void invalidateAfterConfigChange(qc);
      if (selectedPathRef.current === revPath && expectedEpoch === loadReqIdRef.current) {
        await loadFile(revPath);
      }
    } catch (err) {
      setRollbackError(
        err instanceof Error ? err.message : `Rollback failed for revision #${rev.id}`,
      );
    } finally {
      setRollingBackId(null);
    }
  };

  const handleRollback = (rev: ConfigRevision) => {
    if (!isAdmin) return;
    runOrConfirmDiscard(`roll back to revision #${rev.id}`, () => {
      void executeRollback(rev);
    });
  };

  const activeTargetPath = creatingNew ? newFilePath : selectedPath;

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
              onClick={startNewFile}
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
                const isSelected = !creatingNew && selectedPath === f.path;
                return (
                  <button
                    key={f.path}
                    type="button"
                    disabled={saving || deleting}
                    onClick={() => handleSelectFile(f.path)}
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
        <form
          onSubmit={(e) => {
            void handleSave(e);
          }}
          className="p-5 space-y-4 min-w-0"
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            {creatingNew ? (
              <div className="flex-1 min-w-[220px]">
                <label
                  htmlFor="new-cfg-path"
                  className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
                >
                  New .cfg File Path
                </label>
                <input
                  id="new-cfg-path"
                  value={newFilePath}
                  onChange={(e) => setNewFilePath(e.target.value)}
                  placeholder="custom-checks.cfg"
                  required
                  className="w-full max-w-sm rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-1.5 font-mono text-xs focus:border-sky-500 focus:outline-none"
                />
              </div>
            ) : (
              <div>
                <div className="font-mono text-sm font-bold text-slate-900 dark:text-slate-100">
                  {selectedPath || 'Select a .cfg file'}
                </div>
                {loadedSha && (
                  <div className="font-mono text-[11px] text-slate-500">
                    sha256={loadedSha.slice(0, 16)}
                    {loadedUpdatedAt ? ` · updated ${new Date(loadedUpdatedAt).toLocaleString()}` : ''}
                  </div>
                )}
              </div>
            )}

            {canEditConfig && selectedPath && !creatingNew && (
              <div className="flex items-center gap-2">
                {confirmDelete ? (
                  <>
                    <button
                      type="button"
                      disabled={deleting}
                      onClick={() => void handleDelete()}
                      className="inline-flex items-center gap-1 rounded-lg bg-rose-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-rose-500 disabled:opacity-50"
                    >
                      <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                      {deleting ? 'Deleting…' : 'Confirm Delete'}
                    </button>
                    <button
                      type="button"
                      disabled={deleting}
                      onClick={() => setConfirmDelete(false)}
                      className="rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-1.5 text-xs disabled:opacity-50"
                    >
                      Cancel
                    </button>
                  </>
                ) : (
                  <button
                    type="button"
                    disabled={saving || deleting || loadingFile || !hasLoadedSelected}
                    onClick={() => setConfirmDelete(true)}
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
              value={editorContent}
              onChange={(e) => setEditorContent(e.target.value)}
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
              Keyboard: press <kbd className="rounded border border-slate-300 dark:border-slate-700 px-1 py-0.5 font-mono text-[10px]">Tab</kbd> to insert 2 spaces, or{' '}
              <kbd className="rounded border border-slate-300 dark:border-slate-700 px-1 py-0.5 font-mono text-[10px]">Esc</kbd> to exit the editor.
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
                value={commitMessage}
                onChange={(e) => setCommitMessage(e.target.value)}
                disabled={!canEditConfig || loadingFile || !hasLoadedSelected}
                placeholder="Describe this configuration change…"
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-2 text-xs focus:border-sky-500 focus:outline-none disabled:opacity-60"
              />
            </div>

            {canEditConfig ? (
              <button
                type="submit"
                disabled={saving || loadingFile || !hasLoadedSelected || !activeTargetPath.trim()}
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

          {pendingAction && (
            <div
              role="alertdialog"
              aria-label="Discard unsaved changes"
              data-testid="discard-confirm-banner"
              className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-amber-500/40 bg-amber-500/10 px-4 py-2.5 text-xs text-amber-800 dark:text-amber-200"
            >
              <span>
                You have unsaved changes. Discard them and {pendingAction.label}?
              </span>
              <div className="flex items-center gap-2">
                <button
                  type="button"
                  onClick={() => {
                    const action = pendingAction.run;
                    setPendingAction(null);
                    action();
                  }}
                  className="rounded-md bg-amber-600 px-2.5 py-1 text-[11px] font-semibold text-white hover:bg-amber-500"
                >
                  Discard &amp; Continue
                </button>
                <button
                  type="button"
                  onClick={() => setPendingAction(null)}
                  className="rounded-md border border-amber-500/40 px-2.5 py-1 text-[11px] font-semibold hover:bg-amber-500/20"
                >
                  Keep Editing
                </button>
              </div>
            </div>
          )}

          {saveSuccess && (
            <div
              role="status"
              className="flex items-center gap-2 rounded-xl border border-emerald-500/35 bg-emerald-500/10 px-4 py-2.5 font-mono text-xs text-emerald-700 dark:text-emerald-300"
            >
              <CheckCircle2 className="h-4 w-4 shrink-0" aria-hidden="true" />
              <span>{saveSuccess}</span>
            </div>
          )}

          {(saveError || saveIssues.length > 0) && (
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
                {isConflictError && selectedPath && (
                  <button
                    type="button"
                    onClick={() => void loadFile(selectedPath)}
                    className="rounded-md border border-rose-500/40 bg-rose-500/20 px-2.5 py-1 text-[11px] font-semibold hover:bg-rose-500/30"
                  >
                    Reload Latest Version
                  </button>
                )}
              </div>
              {saveError && (
                <div className="whitespace-pre-wrap font-mono text-[11px]">{saveError}</div>
              )}
              {saveIssues.length > 0 && (
                <div className="space-y-1.5 pt-1">
                  {saveIssues.map((issue, idx) => (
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
          {selectedPath && !creatingNew && (
            <div className="flex rounded-lg border border-slate-300 dark:border-slate-700 p-0.5 text-[11px]">
              <button
                type="button"
                onClick={() => setFilterRevsBySelected(false)}
                className={`rounded-md px-2.5 py-1 font-medium ${
                  !filterRevsBySelected ? 'bg-sky-600 text-white' : 'text-slate-500'
                }`}
              >
                All Files
              </button>
              <button
                type="button"
                onClick={() => setFilterRevsBySelected(true)}
                className={`rounded-md px-2.5 py-1 font-medium font-mono ${
                  filterRevsBySelected ? 'bg-sky-600 text-white' : 'text-slate-500'
                }`}
              >
                {selectedPath}
              </button>
            </div>
          )}
        </div>

        {rollbackBanner && (
          <div
            role="status"
            className="flex items-center gap-2 rounded-xl border border-emerald-500/35 bg-emerald-500/10 px-4 py-2.5 font-mono text-xs text-emerald-700 dark:text-emerald-300"
          >
            <CheckCircle2 className="h-4 w-4 shrink-0" aria-hidden="true" />
            <span>{rollbackBanner}</span>
          </div>
        )}

        {rollbackError && (
          <div
            role="alert"
            className="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 text-xs text-rose-700 dark:text-rose-300"
          >
            {rollbackError}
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
              const isDiffOpen = expandedDiffId === rev.id;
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
                        onClick={() => setExpandedDiffId(isDiffOpen ? null : rev.id)}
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
                        onClick={() => handleRollback(rev)}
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
