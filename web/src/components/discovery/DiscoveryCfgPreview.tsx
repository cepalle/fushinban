// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { Check, Copy, FileCode2, FileDiff, FilePlus2, Save, ShieldCheck } from 'lucide-react';
import { ApiError, api, getErrorMessage } from '../../api/client';
import { enterpriseApi } from '../../api/enterprise';
import { queryKeys } from '../../api/queryKeys';
import type { DiscoveryRun, ValidationResult } from '../../api/types';
import { useClipboardCopy } from '../../hooks/useClipboardCopy';
import type { ApplyState, DiscoveryMsg } from '../../pages/discoveryMachine';
import { buildUnifiedDiff } from '../../utils/lineDiff';
import { ValidationResultPanel } from '../config/ValidationResultPanel';
import { UnifiedDiffBlock } from '../config/VirtualizedDiffViewer';
import { type DisplayText, show, t } from '../../i18n/i18n';

interface Props {
  run: DiscoveryRun;
  cfgContent?: string;
  selectedHostCount?: number;
  totalHostCount?: number;
  isAdmin: boolean;
  validating: boolean;
  validation: ValidationResult | null;
  validationError: DisplayText;
  applying: boolean;
  apply: ApplyState;
  dispatch: React.Dispatch<DiscoveryMsg>;
}

interface DiffPreviewState {
  readonly status: 'idle' | 'loading' | 'ready' | 'error';
  readonly path: string;
  readonly existingFound: boolean;
  readonly diff: string;
  readonly error?: string;
}

function defaultTargetPath(runId: string): string {
  const safeId = runId.replace(/[^a-zA-Z0-9._-]+/g, '-');
  return `discovery-${safeId}.cfg`;
}

export const DiscoveryCfgPreview: React.FC<Props> = ({
  run,
  cfgContent,
  selectedHostCount,
  totalHostCount,
  isAdmin,
  validating,
  validation,
  validationError,
  applying,
  apply,
  dispatch,
}) => {
  const qc = useQueryClient();
  const { copied, copyError, copy, reset } = useClipboardCopy(2000);
  const activeCfg = cfgContent !== undefined ? cfgContent : run.generated_cfg;
  const targetPath = (apply.open && apply.path.trim()) || defaultTargetPath(run.id);

  const [stagingDraft, setStagingDraft] = useState(false);
  const [stagedDraftId, setStagedDraftId] = useState<string | null>(null);
  const [stageError, setStageError] = useState('');
  const [showDiff, setShowDiff] = useState(false);
  const [diffState, setDiffState] = useState<DiffPreviewState>({
    status: 'idle',
    path: '',
    existingFound: false,
    diff: '',
  });

  useEffect(() => {
    reset();
    setStagedDraftId(null);
    setStageError('');
  }, [run.id, activeCfg, reset]);

  useEffect(() => {
    setShowDiff(false);
  }, [run.id]);

  useEffect(() => {
    if (!showDiff || !isAdmin || !activeCfg) return;
    let cancelled = false;
    setDiffState({ status: 'loading', path: targetPath, existingFound: false, diff: '' });

    void api
      .getConfigFile(targetPath)
      .then((existing) => {
        if (cancelled) return;
        const diff = buildUnifiedDiff(existing.content ?? '', activeCfg, targetPath);
        setDiffState({ status: 'ready', path: targetPath, existingFound: true, diff });
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        if (err instanceof ApiError && err.status === 404) {
          const diff = buildUnifiedDiff('', activeCfg, targetPath);
          setDiffState({ status: 'ready', path: targetPath, existingFound: false, diff });
          return;
        }
        setDiffState({
          status: 'error',
          path: targetPath,
          existingFound: false,
          diff: '',
          error: getErrorMessage(err, t('Unable to load existing config file for diff')),
        });
      });

    return () => {
      cancelled = true;
    };
  }, [showDiff, isAdmin, targetPath, activeCfg]);

  const handleStageToDraft = async () => {
    if (!isAdmin || !activeCfg || stagingDraft) return;
    setStagingDraft(true);
    setStageError('');
    setStagedDraftId(null);
    try {
      const draft = await enterpriseApi.createConfigDraft({
        title: t('Discovery scan {id} ({targets})', { id: run.id, targets: run.targets }),
        changes: [
          {
            path: targetPath,
            action: 'upsert',
            content: activeCfg,
            summary: `Discovery scan ${run.id}`,
          },
        ],
      });
      setStagedDraftId(draft.id);
      await qc.invalidateQueries({ queryKey: queryKeys.configDrafts });
    } catch (err) {
      setStageError(getErrorMessage(err, t('Draft staging failed')));
    } finally {
      setStagingDraft(false);
    }
  };

  const isFilteredSubset =
    selectedHostCount !== undefined &&
    totalHostCount !== undefined &&
    totalHostCount > 0 &&
    selectedHostCount < totalHostCount;

  return (
    <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <FileCode2 className="h-4 w-4 text-sky-500" aria-hidden="true" />
          <h2 className="text-base font-semibold">{t('Generated Nagios/Shinken .cfg Preview')}</h2>
          {isFilteredSubset && (
            <span className="rounded-full border border-amber-500/35 bg-amber-500/10 px-2 py-0.5 font-mono text-[10px] font-semibold text-amber-800 dark:text-amber-300">
              {t('Filtered to {selected} of {total} hosts', {
                selected: selectedHostCount,
                total: totalHostCount,
              })}
            </span>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            disabled={!activeCfg}
            onClick={() => void copy(activeCfg)}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
          >
            {copied ? (
              <Check className="h-3.5 w-3.5 text-emerald-500" aria-hidden="true" />
            ) : (
              <Copy className="h-3.5 w-3.5" aria-hidden="true" />
            )}
            {copied ? t('Copied') : t('Copy')}
          </button>
          {isAdmin && (
            <button
              type="button"
              aria-pressed={showDiff}
              disabled={!activeCfg}
              onClick={() => setShowDiff((v) => !v)}
              className={`inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium disabled:opacity-50 ${
                showDiff
                  ? 'border-sky-500 bg-sky-500/15 text-sky-800 dark:text-sky-300'
                  : 'border-slate-300 hover:bg-slate-100 dark:border-slate-700 dark:hover:bg-slate-800'
              }`}
            >
              <FileDiff className="h-3.5 w-3.5" aria-hidden="true" />
              {showDiff ? t('Hide Diff') : t('Preview Diff')}
            </button>
          )}
          <button
            type="button"
            disabled={!activeCfg || validating}
            onClick={() =>
              dispatch({ type: 'request_validate', run, contentOverride: activeCfg })
            }
            className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-700 px-3 py-1.5 text-xs font-semibold text-white hover:bg-emerald-800 disabled:opacity-50"
          >
            <ShieldCheck className="h-3.5 w-3.5" aria-hidden="true" />
            {validating ? t('Validating…') : t('Validate in Sandbox')}
          </button>
          {isAdmin && (
            <>
              <button
                type="button"
                disabled={!activeCfg || stagingDraft}
                onClick={() => void handleStageToDraft()}
                className="inline-flex items-center gap-1.5 rounded-lg border border-emerald-500/40 bg-emerald-500/10 px-3 py-1.5 text-xs font-semibold text-emerald-800 hover:bg-emerald-500/20 disabled:opacity-50 dark:text-emerald-300"
              >
                <FilePlus2 className="h-3.5 w-3.5" aria-hidden="true" />
                {stagingDraft ? t('Staging…') : t('Stage to Change Draft')}
              </button>
              <button
                type="button"
                disabled={!activeCfg || applying}
                onClick={() => dispatch({ type: 'toggle_apply_form', run })}
                className="inline-flex items-center gap-1.5 rounded-lg bg-sky-700 px-3 py-1.5 text-xs font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
              >
                <Save className="h-3.5 w-3.5" aria-hidden="true" />
                {t('Apply to Config')}
              </button>
            </>
          )}
        </div>
      </div>

      {stagedDraftId && (
        <div
          role="status"
          className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-emerald-500/40 bg-emerald-500/10 px-3 py-2 text-xs text-emerald-800 dark:text-emerald-300"
        >
          <span>
            {t('Staged change draft')} <code className="font-mono font-semibold">{stagedDraftId}</code>{' '}
            (<code className="font-mono">{targetPath}</code>)
          </span>
          <Link
            to="/config?section=drafts"
            className="font-semibold text-sky-800 hover:underline dark:text-sky-300"
          >
            {t('Open Change Drafts')}
          </Link>
        </div>
      )}

      {stageError && (
        <div
          role="alert"
          className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-800 dark:text-rose-300"
        >
          {stageError}
        </div>
      )}

      {apply.success && (
        <div
          role="status"
          className="rounded-lg border border-emerald-500/40 bg-emerald-500/10 px-3 py-2 font-mono text-xs text-emerald-800 dark:text-emerald-300"
        >
          {show(apply.success)}
        </div>
      )}

      {apply.error && (
        <div
          role="alert"
          className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-800 dark:text-rose-300"
        >
          {show(apply.error)}
        </div>
      )}

      {isAdmin && apply.open && (
        <form
          onSubmit={(e) => {
            e.preventDefault();
            dispatch({ type: 'submit_apply', isAdmin, run, contentOverride: activeCfg });
          }}
          className="flex flex-wrap items-end gap-3 rounded-xl border border-sky-500/35 bg-sky-500/5 p-3"
        >
          <div className="flex-1 min-w-[220px]">
            <label
              htmlFor="discovery-apply-path"
              className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
            >
              {t('Target Config File (.cfg)')}
            </label>
            <input
              id="discovery-apply-path"
              value={apply.path}
              onChange={(e) => dispatch({ type: 'set_apply_path', path: e.target.value })}
              placeholder="discovery-scan.cfg"
              required
              className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 py-1.5 font-mono text-xs focus:border-sky-500 focus:outline-none"
            />
          </div>
          <button
            type="submit"
            disabled={applying}
            className="rounded-lg bg-sky-700 px-4 py-1.5 text-xs font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
          >
            {applying ? t('Applying…') : t('Validate & Apply')}
          </button>
          <button
            type="button"
            disabled={applying}
            onClick={() => dispatch({ type: 'close_apply_form' })}
            className="rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            {t('Cancel')}
          </button>
        </form>
      )}

      {copyError && (
        <div
          role="alert"
          className="rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-800 dark:text-amber-300"
        >
          {copyError}
        </div>
      )}

      {validationError && (
        <div
          role="alert"
          className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-800 dark:text-rose-300"
        >
          {show(validationError)}
        </div>
      )}

      {validation && (
        <ValidationResultPanel
          result={validation}
          validLabel={t('Sandbox Valid')}
          invalidLabel={t('Sandbox Failed')}
          compact
        />
      )}

      {showDiff && isAdmin && (
        <div data-testid="discovery-diff-preview" className="space-y-2">
          {diffState.status === 'loading' && (
            <div className="rounded-lg border border-slate-200 bg-slate-50 px-3 py-3 text-xs text-slate-600 dark:border-slate-800 dark:bg-slate-950/60 dark:text-slate-400">
              {t('Comparing against existing {path}…', { path: diffState.path })}
            </div>
          )}
          {diffState.status === 'error' && (
            <div
              role="alert"
              className="rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-800 dark:text-amber-300"
            >
              {diffState.error}
            </div>
          )}
          {diffState.status === 'ready' && (
            <>
              <div className="text-[11px] font-mono text-slate-600 dark:text-slate-400">
                {diffState.existingFound
                  ? t('Diff against existing file {path}', { path: diffState.path })
                  : t('New file preview ({path} does not exist yet)', { path: diffState.path })}
              </div>
              {diffState.diff ? (
                <UnifiedDiffBlock
                  diff={diffState.diff}
                  path={diffState.path}
                  maxHeightClass="max-h-72"
                />
              ) : (
                <div className="rounded-lg border border-emerald-500/35 bg-emerald-500/10 px-3 py-2 text-xs text-emerald-800 dark:text-emerald-300">
                  {t('No line changes detected.')}
                </div>
              )}
            </>
          )}
        </div>
      )}

      <pre
        tabIndex={0}
        className="max-h-96 overflow-auto rounded-xl border border-slate-700 bg-slate-950 p-4 font-mono text-xs text-slate-200"
      >
        {activeCfg || t('# No configuration generated for this run.')}
      </pre>
    </div>
  );
};
