// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useReducer, useRef } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import {
  AlertTriangle,
  ArrowRightLeft,
  Download,
  FileUp,
  Sparkles,
  Upload,
  X,
} from 'lucide-react';
import { api, getErrorMessage } from '../api/client';
import { invalidateAfterConfigChange } from '../api/queryKeys';
import type { AuthUser } from '../api/types';
import { downloadTextFile } from '../utils/bulkActions';
import { ToastBanner } from './ToastBanner';
import { ValidationResultPanel } from './config/ValidationResultPanel';
import {
  MAX_UPLOAD_BYTES,
  createInitialLegacyImporterModel,
  updateLegacyImporter,
} from './legacyImporterMachine';

export const LegacyConfigImporter: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const [model, dispatch] = useReducer(
    updateLegacyImporter,
    undefined,
    createInitialLegacyImporterModel,
  );

  const uploadedNames = Object.keys(model.uploadedFiles).sort();
  const busy = model.op.kind === 'running';

  useEffect(() => {
    if (model.op.kind !== 'running') return;
    const { epoch, payload } = model.op;
    let cancelled = false;

    void api
      .migrateConfig(payload)
      .then((response) => {
        if (response.applied) {
          void invalidateAfterConfigChange(qc, { includeRuntime: true });
        }
        if (cancelled) return;
        dispatch({ type: 'convert_succeeded', epoch, response });
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        dispatch({
          type: 'convert_failed',
          epoch,
          message: getErrorMessage(err, 'Migration failed'),
        });
      });

    return () => {
      cancelled = true;
    };
  }, [model.op, qc]);

  const handleFileUpload = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const fileList = e.target.files;
    if (!fileList || fileList.length === 0) return;
    const encoder = new TextEncoder();
    const next: Record<string, string> = { ...model.uploadedFiles };
    let totalBytes = Object.values(next).reduce(
      (sum, txt) => sum + encoder.encode(txt).byteLength,
      0,
    );
    const errors: string[] = [];

    for (const file of Array.from(fileList)) {
      if (!file.name.toLowerCase().endsWith('.cfg')) {
        errors.push(`${file.name}: only .cfg files are supported`);
        continue;
      }
      if (file.size > MAX_UPLOAD_BYTES || totalBytes + file.size > MAX_UPLOAD_BYTES) {
        errors.push(`${file.name}: exceeds 4 MB upload limit`);
        continue;
      }
      try {
        const text = await file.text();
        const byteLen = encoder.encode(text).byteLength;
        if (totalBytes + byteLen > MAX_UPLOAD_BYTES) {
          errors.push(`${file.name}: exceeds 4 MB upload limit`);
          continue;
        }
        next[file.name] = text;
        totalBytes += byteLen;
      } catch (err) {
        errors.push(
          `${file.name}: failed to read file (${getErrorMessage(err, 'read error')})`,
        );
      }
    }

    dispatch({ type: 'files_uploaded', files: next, errorMessage: errors.join('; ') });
    if (fileInputRef.current) {
      fileInputRef.current.value = '';
    }
  };

  const downloadConverted = () => {
    if (!model.report?.combined_cfg) return;
    downloadTextFile('fushinban-migrated.cfg', model.report.combined_cfg, 'text/plain;charset=utf-8');
  };

  const report = model.report;

  return (
    <section
      aria-label="Legacy Config Importer and Auto-Converter"
      className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-4"
    >
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <div className="flex items-center gap-2">
            <ArrowRightLeft className="h-4 w-4 text-indigo-500" aria-hidden="true" />
            <h2 className="text-base font-semibold">
              Legacy Shinken 2.x / Nagios Auto-Converter &amp; Importer
            </h2>
          </div>
          <p className="mt-0.5 text-xs text-slate-600 dark:text-slate-400">
            Drop existing client <code className="font-mono">.cfg</code> files (Shinken 2.x or
            Nagios 3/4): Fushinban supports them natively and auto-converts{' '}
            <code className="font-mono">interval_length</code>,{' '}
            <code className="font-mono">criticity</code>, host-template services,{' '}
            <code className="font-mono">duplicate_foreach</code>, legacy modules, and standard
            Nagios plugins into pure-Go <code className="font-mono">builtin://</code> checks.
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <input
            ref={fileInputRef}
            type="file"
            multiple
            accept=".cfg"
            onChange={(e) => {
              void handleFileUpload(e);
            }}
            className="hidden"
            aria-label="Upload legacy cfg files"
          />
          <button
            type="button"
            onClick={() => fileInputRef.current?.click()}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            <FileUp className="h-3.5 w-3.5" aria-hidden="true" /> Upload .cfg Files
          </button>
          <button
            type="button"
            onClick={() => dispatch({ type: 'load_sample' })}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            <Sparkles className="h-3.5 w-3.5" aria-hidden="true" /> Load Shinken 2.x Sample
          </button>
        </div>
      </div>

      {uploadedNames.length > 0 && (
        <div className="flex flex-wrap items-center gap-2 rounded-xl border border-indigo-500/30 bg-indigo-500/10 px-3 py-2 text-xs">
          <span className="font-semibold text-indigo-700 dark:text-indigo-300">
            Uploaded bundle ({uploadedNames.length} file{uploadedNames.length > 1 ? 's' : ''}):
          </span>
          {uploadedNames.map((name) => (
            <span
              key={name}
              className="inline-flex items-center gap-1 rounded-md bg-white/80 dark:bg-slate-900 px-2 py-0.5 font-mono text-[11px]"
            >
              {name}
              <button
                type="button"
                aria-label={`Remove ${name}`}
                onClick={() => dispatch({ type: 'remove_uploaded_file', name })}
                className="text-slate-600 dark:text-slate-400 hover:text-rose-500"
              >
                <X className="h-3 w-3" aria-hidden="true" />
              </button>
            </span>
          ))}
        </div>
      )}

      <div className="grid grid-cols-1 gap-5 xl:grid-cols-2">
        <div className="space-y-3">
          <label className="block space-y-1">
            <span className="text-[11px] font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
              Legacy Shinken / Nagios Configuration Input
            </span>
            <textarea
              rows={13}
              aria-label="Legacy configuration input"
              value={model.content}
              onChange={(e) => dispatch({ type: 'set_content', value: e.target.value })}
              disabled={uploadedNames.length > 0}
              placeholder="Paste legacy Nagios/Shinken .cfg or upload multiple .cfg files above..."
              className="w-full rounded-xl border border-slate-700 bg-slate-950 p-3 font-mono text-xs text-slate-200 focus:border-indigo-500 focus:outline-none disabled:opacity-50"
            />
          </label>

          <div className="flex flex-wrap items-center justify-between gap-3">
            <label className="inline-flex items-center gap-2 text-xs text-slate-600 dark:text-slate-300">
              <input
                type="checkbox"
                checked={model.convertPlugins}
                onChange={(e) =>
                  dispatch({ type: 'set_convert_plugins', value: e.target.checked })
                }
                className="rounded border-slate-600 text-indigo-700 dark:text-indigo-400 focus:ring-indigo-500"
              />
              Auto-convert standard Nagios plugins to pure-Go{' '}
              <code className="font-mono">builtin://</code>
            </label>

            <button
              type="button"
              disabled={busy || (uploadedNames.length === 0 && !model.content.trim())}
              onClick={() => dispatch({ type: 'request_convert', apply: false })}
              className="inline-flex items-center gap-1.5 rounded-lg bg-indigo-600 px-3.5 py-2 text-xs font-semibold text-white hover:bg-indigo-500 disabled:opacity-50"
            >
              <ArrowRightLeft className="h-3.5 w-3.5" aria-hidden="true" /> Analyze &amp; Convert
            </button>
          </div>
        </div>

        <div className="space-y-3">
          <div className="flex items-center justify-between">
            <span className="text-[11px] font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
              Conversion Report &amp; Canonical Fushinban Output
            </span>
            {report && (
              <button
                type="button"
                onClick={downloadConverted}
                className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-1 text-[11px] font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
              >
                <Download className="h-3 w-3" aria-hidden="true" /> Download .cfg
              </button>
            )}
          </div>

          <ToastBanner
            notice={model.notice}
            onDismiss={() => dispatch({ type: 'dismiss_notice' })}
          />

          {!report ? (
            <div className="rounded-xl border border-dashed border-slate-300 dark:border-slate-700 py-16 text-center text-xs text-slate-600 dark:text-slate-400">
              Click <strong>Analyze &amp; Convert</strong> to inspect automatic directives, module
              mappings, and pure-Go plugin rewrites.
            </div>
          ) : (
            <div className="space-y-3">
              <div className="flex flex-wrap items-center gap-2">
                <span className="rounded-md border border-indigo-500/30 bg-indigo-500/10 px-2 py-0.5 font-mono text-[11px] font-semibold uppercase text-indigo-700 dark:text-indigo-300">
                  Source: {report.source_format}
                </span>
                <span className="rounded-md bg-slate-200 dark:bg-slate-800 px-2 py-0.5 font-mono text-[11px]">
                  {report.conversions.length} conversions
                </span>
                {report.warnings.length > 0 && (
                  <span className="inline-flex items-center gap-1 rounded-md border border-amber-500/30 bg-amber-500/10 px-2 py-0.5 font-mono text-[11px] text-amber-800 dark:text-amber-300">
                    <AlertTriangle className="h-3 w-3" aria-hidden="true" />{' '}
                    {report.warnings.length} warning(s)
                  </span>
                )}
              </div>

              <ValidationResultPanel result={report.validation} validLabel="Valid" compact />

              {report.conversions.length > 0 && (
                <div tabIndex={0} className="max-h-36 overflow-y-auto rounded-xl border border-slate-200 dark:border-slate-800 divide-y divide-slate-200 dark:divide-slate-800 text-[11px]">
                  {report.conversions.map((c, idx) => (
                    <div key={idx} className="px-3 py-1.5 flex flex-col gap-0.5">
                      <div className="flex items-center gap-2">
                        <span className="rounded bg-indigo-500/15 px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase text-indigo-700 dark:text-indigo-300">
                          {c.category}
                        </span>
                        <span className="font-mono font-semibold text-slate-700 dark:text-slate-200">
                          {c.object}
                        </span>
                      </div>
                      <div className="text-slate-600 dark:text-slate-400">{c.message}</div>
                      {c.after && (
                        <div className="font-mono text-[10px] text-emerald-800 dark:text-emerald-400 truncate">
                          → {c.after}
                        </div>
                      )}
                    </div>
                  ))}
                </div>
              )}

              {report.warnings.length > 0 && (
                <div className="space-y-1">
                  {report.warnings.map((w, idx) => (
                    <div
                      key={idx}
                      className="rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-1.5 font-mono text-[11px] text-amber-800 dark:text-amber-300"
                    >
                      [{w.object}] {w.message}
                    </div>
                  ))}
                </div>
              )}

              <pre
                data-testid="migrated-cfg-output"
                tabIndex={0}
                className="max-h-48 overflow-auto rounded-xl border border-slate-700 bg-slate-950 p-3 font-mono text-[11px] text-emerald-300"
              >
                {report.combined_cfg}
              </pre>

              {user.role === 'admin' && (
                <div className="flex flex-wrap items-center gap-2 pt-1">
                  <input
                    aria-label="Import target path"
                    value={model.targetPath}
                    onChange={(e) => dispatch({ type: 'set_target_path', value: e.target.value })}
                    placeholder="packs/imported-legacy.cfg"
                    className="flex-1 min-w-[200px] rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-1.5 font-mono text-xs focus:border-emerald-500 focus:outline-none"
                  />
                  <button
                    type="button"
                    disabled={busy || !report.validation.valid}
                    onClick={() => dispatch({ type: 'request_convert', apply: true })}
                    className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-700 px-3.5 py-2 text-xs font-semibold text-white hover:bg-emerald-800 disabled:opacity-50"
                  >
                    <Upload className="h-3.5 w-3.5" aria-hidden="true" /> Import into Live Arbiter
                  </button>
                </div>
              )}
            </div>
          )}
        </div>
      </div>
    </section>
  );
};
