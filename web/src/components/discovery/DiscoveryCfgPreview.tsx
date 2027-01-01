// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect } from 'react';
import { Check, Copy, FileCode2, Save, ShieldCheck } from 'lucide-react';
import type { DiscoveryRun, ValidationResult } from '../../api/types';
import { useClipboardCopy } from '../../hooks/useClipboardCopy';
import type { ApplyState, DiscoveryMsg } from '../../pages/discoveryMachine';
import { ValidationResultPanel } from '../config/ValidationResultPanel';
import { type DisplayText, show, t } from '../../i18n/i18n';

interface Props {
  run: DiscoveryRun;
  isAdmin: boolean;
  validating: boolean;
  validation: ValidationResult | null;
  validationError: DisplayText;
  applying: boolean;
  apply: ApplyState;
  dispatch: React.Dispatch<DiscoveryMsg>;
}

export const DiscoveryCfgPreview: React.FC<Props> = ({
  run,
  isAdmin,
  validating,
  validation,
  validationError,
  applying,
  apply,
  dispatch,
}) => {
  const { copied, copyError, copy, reset } = useClipboardCopy(2000);

  useEffect(() => {
    reset();
  }, [run.id, reset]);

  return (
    <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <FileCode2 className="h-4 w-4 text-sky-500" aria-hidden="true" />
          <h2 className="text-base font-semibold">{t('Generated Nagios/Shinken .cfg Preview')}</h2>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            disabled={!run.generated_cfg}
            onClick={() => void copy(run.generated_cfg)}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
          >
            {copied ? (
              <Check className="h-3.5 w-3.5 text-emerald-500" aria-hidden="true" />
            ) : (
              <Copy className="h-3.5 w-3.5" aria-hidden="true" />
            )}
            {copied ? t('Copied') : t('Copy')}
          </button>
          <button
            type="button"
            disabled={!run.generated_cfg || validating}
            onClick={() => dispatch({ type: 'request_validate', run })}
            className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-700 px-3 py-1.5 text-xs font-semibold text-white hover:bg-emerald-800 disabled:opacity-50"
          >
            <ShieldCheck className="h-3.5 w-3.5" aria-hidden="true" />
            {validating ? t('Validating…') : t('Validate in Sandbox')}
          </button>
          {isAdmin && (
            <button
              type="button"
              disabled={!run.generated_cfg || applying}
              onClick={() => dispatch({ type: 'toggle_apply_form', run })}
              className="inline-flex items-center gap-1.5 rounded-lg bg-sky-700 px-3 py-1.5 text-xs font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
            >
              <Save className="h-3.5 w-3.5" aria-hidden="true" />
              {t('Apply to Config')}
            </button>
          )}
        </div>
      </div>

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
            dispatch({ type: 'submit_apply', isAdmin, run });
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

      <pre tabIndex={0} className="max-h-96 overflow-auto rounded-xl border border-slate-700 bg-slate-950 p-4 font-mono text-xs text-slate-200">
        {run.generated_cfg || t('# No configuration generated for this run.')}
      </pre>
    </div>
  );
};
