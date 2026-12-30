// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useRef, useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import {
  AlertTriangle,
  ArrowRightLeft,
  CheckCircle2,
  Download,
  FileUp,
  Sparkles,
  Upload,
  X,
  XCircle,
} from 'lucide-react';
import { api } from '../api/client';
import type { AuthUser, MigrationReport } from '../api/types';

const MAX_UPLOAD_BYTES = 4 * 1024 * 1024;

const LEGACY_SAMPLE_CFG = `# Legacy Shinken 2.x / Nagios 3.4 Client Configuration Sample
interval_length=60

define module {
    module_name livestatus
    module_type livestatus
    port        50000
}

define command {
    command_name legacy_check_ping
    command_line /usr/lib/nagios/plugins/check_ping -H $HOSTADDRESS$ -w 200,20% -c 500,60% -p 3
}

define command {
    command_name legacy_check_http
    command_line /usr/lib/nagios/plugins/check_http -H $HOSTADDRESS$ -p $ARG1$ -u $ARG2$ -t 10
}

define host {
    name                  legacy-linux-tpl
    check_command         legacy_check_ping
    normal_check_interval 2
    retry_check_interval  1
    max_check_attempts    3
    check_period          24x7
    notification_period   24x7
    process_perf_data     1
    register              0
}

define host {
    use       legacy-linux-tpl
    host_name legacy-app-01
    alias     Migrated Legacy App 01
    address   127.0.0.1
    criticity 4
}

# Attached via host template name (Shinken 2.x Pack idiom)
define service {
    host_name             legacy-linux-tpl
    service_description   Legacy Health API
    check_command         legacy_check_http!8090!/healthz
    normal_check_interval 1
    retry_check_interval  1
    max_check_attempts    3
    check_period          24x7
    notification_period   24x7
}

# Classic Shinken 2.x bp_rule inside check_command
define service {
    host_name           legacy-app-01
    service_description Legacy App SLA
    check_command       bp_rule!legacy-app-01,Legacy Health API
    check_period        24x7
    notification_period 24x7
}`;

export const LegacyConfigImporter: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const [content, setContent] = useState(LEGACY_SAMPLE_CFG);
  const [uploadedFiles, setUploadedFiles] = useState<Record<string, string>>({});
  const [convertPlugins, setConvertPlugins] = useState(true);
  const [targetPath, setTargetPath] = useState('packs/imported-legacy.cfg');
  const [report, setReport] = useState<MigrationReport | null>(null);
  const [busy, setBusy] = useState(false);
  const [errorMsg, setErrorMsg] = useState('');
  const [successMsg, setSuccessMsg] = useState('');

  const uploadedNames = Object.keys(uploadedFiles).sort();

  const handleFileUpload = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const fileList = e.target.files;
    if (!fileList || fileList.length === 0) return;
    const encoder = new TextEncoder();
    const next: Record<string, string> = { ...uploadedFiles };
    let totalBytes = Object.values(next).reduce((sum, txt) => sum + encoder.encode(txt).byteLength, 0);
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
          `${file.name}: failed to read file (${err instanceof Error ? err.message : 'read error'})`,
        );
      }
    }

    setUploadedFiles(next);
    setErrorMsg(errors.join('; '));
    setSuccessMsg('');
    if (fileInputRef.current) {
      fileInputRef.current.value = '';
    }
  };

  const removeUploadedFile = (name: string) => {
    setUploadedFiles((prev) =>
      Object.fromEntries(Object.entries(prev).filter(([k]) => k !== name)),
    );
  };

  const runConvert = async (apply: boolean) => {
    setBusy(true);
    setErrorMsg('');
    setSuccessMsg('');
    try {
      const payload =
        uploadedNames.length > 0
          ? {
              files: uploadedFiles,
              convert_plugins: convertPlugins,
              apply,
              target_path: targetPath.trim() || 'packs/imported-legacy.cfg',
            }
          : {
              filename: 'legacy.cfg',
              content,
              convert_plugins: convertPlugins,
              apply,
              target_path: targetPath.trim() || 'packs/imported-legacy.cfg',
            };
      const res = await api.migrateConfig(payload);
      setReport(res.report);
      if (res.applied) {
        const destPath = res.path || targetPath.trim() || 'packs/imported-legacy.cfg';
        setSuccessMsg(
          `Imported converted configuration into ${destPath} & hot-reloaded Arbiter${res.config_hash ? ` (hash ${res.config_hash})` : ''}.`,
        );
        void qc.invalidateQueries({ queryKey: ['config'] });
        void qc.invalidateQueries({ queryKey: ['config-files'] });
        void qc.invalidateQueries({ queryKey: ['config-revisions'] });
        void qc.invalidateQueries({ queryKey: ['topology'] });
        void qc.invalidateQueries({ queryKey: ['overview'] });
        void qc.invalidateQueries({ queryKey: ['hosts'] });
        void qc.invalidateQueries({ queryKey: ['services'] });
      }
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : 'Migration failed');
    } finally {
      setBusy(false);
    }
  };

  const downloadConverted = () => {
    if (!report?.combined_cfg) return;
    const blob = new Blob([report.combined_cfg], { type: 'text/plain;charset=utf-8' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = 'shinken-go-migrated.cfg';
    a.click();
    URL.revokeObjectURL(url);
  };

  return (
    <section
      aria-label="Legacy Config Importer and Auto-Converter"
      className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-4"
    >
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <div className="flex items-center gap-2">
            <ArrowRightLeft className="h-4 w-4 text-indigo-500" />
            <h2 className="text-base font-semibold">Legacy Shinken 2.x / Nagios Auto-Converter &amp; Importer</h2>
          </div>
          <p className="mt-0.5 text-xs text-slate-500 dark:text-slate-400">
            Drop existing client <code className="font-mono">.cfg</code> files (Shinken 2.x or Nagios 3/4): Shinken-Go supports them natively and auto-converts <code className="font-mono">interval_length</code>, <code className="font-mono">criticity</code>, <code className="font-mono">bp_rule!</code>, host-template services, <code className="font-mono">duplicate_foreach</code>, legacy modules, and standard Nagios plugins into pure-Go <code className="font-mono">builtin://</code> checks.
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
            <FileUp className="h-3.5 w-3.5" /> Upload .cfg Files
          </button>
          <button
            type="button"
            onClick={() => {
              setUploadedFiles({});
              setContent(LEGACY_SAMPLE_CFG);
              setErrorMsg('');
              setSuccessMsg('');
            }}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            <Sparkles className="h-3.5 w-3.5" /> Load Shinken 2.x Sample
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
                onClick={() => removeUploadedFile(name)}
                className="text-slate-400 hover:text-rose-500"
              >
                <X className="h-3 w-3" />
              </button>
            </span>
          ))}
        </div>
      )}

      <div className="grid gap-5 xl:grid-cols-2">
        <div className="space-y-3">
          <label className="block space-y-1">
            <span className="text-[11px] font-semibold uppercase tracking-wider text-slate-500">
              Legacy Shinken / Nagios Configuration Input
            </span>
            <textarea
              rows={13}
              aria-label="Legacy configuration input"
              value={content}
              onChange={(e) => setContent(e.target.value)}
              disabled={uploadedNames.length > 0}
              placeholder="Paste legacy Nagios/Shinken .cfg or upload multiple .cfg files above..."
              className="w-full rounded-xl border border-slate-700 bg-slate-950 p-3 font-mono text-xs text-slate-200 focus:border-indigo-500 focus:outline-none disabled:opacity-50"
            />
          </label>

          <div className="flex flex-wrap items-center justify-between gap-3">
            <label className="inline-flex items-center gap-2 text-xs text-slate-600 dark:text-slate-300">
              <input
                type="checkbox"
                checked={convertPlugins}
                onChange={(e) => setConvertPlugins(e.target.checked)}
                className="rounded border-slate-600 text-indigo-600 focus:ring-indigo-500"
              />
              Auto-convert standard Nagios plugins to pure-Go <code className="font-mono">builtin://</code>
            </label>

            <button
              type="button"
              disabled={busy || (uploadedNames.length === 0 && !content.trim())}
              onClick={() => {
                void runConvert(false);
              }}
              className="inline-flex items-center gap-1.5 rounded-lg bg-indigo-600 px-3.5 py-2 text-xs font-semibold text-white hover:bg-indigo-500 disabled:opacity-50"
            >
              <ArrowRightLeft className="h-3.5 w-3.5" /> Analyze &amp; Convert
            </button>
          </div>
        </div>

        <div className="space-y-3">
          <div className="flex items-center justify-between">
            <span className="text-[11px] font-semibold uppercase tracking-wider text-slate-500">
              Conversion Report &amp; Canonical Shinken-Go Output
            </span>
            {report && (
              <button
                type="button"
                onClick={downloadConverted}
                className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-1 text-[11px] font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
              >
                <Download className="h-3 w-3" /> Download .cfg
              </button>
            )}
          </div>

          {errorMsg && (
            <div
              role="alert"
              className="rounded-xl border border-rose-500/30 bg-rose-500/10 px-3 py-2 font-mono text-xs text-rose-700 dark:text-rose-300"
            >
              {errorMsg}
            </div>
          )}
          {successMsg && (
            <div className="rounded-xl border border-emerald-500/30 bg-emerald-500/10 px-3 py-2 font-mono text-xs text-emerald-700 dark:text-emerald-300">
              {successMsg}
            </div>
          )}

          {!report ? (
            <div className="rounded-xl border border-dashed border-slate-300 dark:border-slate-700 py-16 text-center text-xs text-slate-500">
              Click <strong>Analyze &amp; Convert</strong> to inspect automatic directives, module mappings, and pure-Go plugin rewrites.
            </div>
          ) : (
            <div className="space-y-3">
              <div className="flex flex-wrap items-center gap-2">
                <span className="rounded-md border border-indigo-500/30 bg-indigo-500/10 px-2 py-0.5 font-mono text-[11px] font-semibold uppercase text-indigo-700 dark:text-indigo-300">
                  Source: {report.source_format}
                </span>
                <span
                  className={`inline-flex items-center gap-1 rounded-md border px-2 py-0.5 font-mono text-[11px] font-semibold ${
                    report.validation.valid
                      ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300'
                      : 'border-rose-500/30 bg-rose-500/10 text-rose-700 dark:text-rose-300'
                  }`}
                >
                  {report.validation.valid ? <CheckCircle2 className="h-3.5 w-3.5" /> : <XCircle className="h-3.5 w-3.5" />}
                  {report.validation.valid
                    ? report.validation.hash
                      ? `Valid · ${report.validation.hash}`
                      : 'Valid'
                    : `${report.validation.errors?.length ?? 0} error(s)`}
                </span>
                <span className="rounded-md bg-slate-200 dark:bg-slate-800 px-2 py-0.5 font-mono text-[11px]">
                  {report.conversions.length} conversions
                </span>
                {report.warnings.length > 0 && (
                  <span className="inline-flex items-center gap-1 rounded-md border border-amber-500/30 bg-amber-500/10 px-2 py-0.5 font-mono text-[11px] text-amber-700 dark:text-amber-300">
                    <AlertTriangle className="h-3 w-3" /> {report.warnings.length} warning(s)
                  </span>
                )}
              </div>

              {report.conversions.length > 0 && (
                <div className="max-h-36 overflow-y-auto rounded-xl border border-slate-200 dark:border-slate-800 divide-y divide-slate-200 dark:divide-slate-800 text-[11px]">
                  {report.conversions.map((c, idx) => (
                    <div key={idx} className="px-3 py-1.5 flex flex-col gap-0.5">
                      <div className="flex items-center gap-2">
                        <span className="rounded bg-indigo-500/15 px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase text-indigo-700 dark:text-indigo-300">
                          {c.category}
                        </span>
                        <span className="font-mono font-semibold text-slate-700 dark:text-slate-200">{c.object}</span>
                      </div>
                      <div className="text-slate-600 dark:text-slate-400">{c.message}</div>
                      {c.after && (
                        <div className="font-mono text-[10px] text-emerald-600 dark:text-emerald-400 truncate">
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
                      className="rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-1.5 font-mono text-[11px] text-amber-700 dark:text-amber-300"
                    >
                      [{w.object}] {w.message}
                    </div>
                  ))}
                </div>
              )}

              <pre
                data-testid="migrated-cfg-output"
                className="max-h-48 overflow-auto rounded-xl border border-slate-700 bg-slate-950 p-3 font-mono text-[11px] text-emerald-300"
              >
                {report.combined_cfg}
              </pre>

              {user.role === 'admin' && (
                <div className="flex flex-wrap items-center gap-2 pt-1">
                  <input
                    aria-label="Import target path"
                    value={targetPath}
                    onChange={(e) => setTargetPath(e.target.value)}
                    placeholder="packs/imported-legacy.cfg"
                    className="flex-1 min-w-[200px] rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-1.5 font-mono text-xs focus:border-emerald-500 focus:outline-none"
                  />
                  <button
                    type="button"
                    disabled={busy || !report.validation.valid}
                    onClick={() => {
                      void runConvert(true);
                    }}
                    className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-600 px-3.5 py-2 text-xs font-semibold text-white hover:bg-emerald-500 disabled:opacity-50"
                  >
                    <Upload className="h-3.5 w-3.5" /> Import into Live Arbiter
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
