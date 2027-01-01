// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useReducer } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  Check,
  CheckCircle2,
  Clock,
  Copy,
  FileCode2,
  Play,
  Radar,
  RefreshCw,
  Save,
  ShieldCheck,
  XCircle,
} from 'lucide-react';
import { ApiError, api } from '../api/client';
import { enterpriseApi } from '../api/enterprise';
import { invalidateAfterConfigChange, queryKeys } from '../api/queryKeys';
import type { AuthUser } from '../api/types';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { SourcesAndAnalyzerPanel } from '../components/discovery/SourcesAndAnalyzerPanel';
import { assertNever } from '../utils/assertNever';
import { DEFAULT_PORTS } from '../utils/discoveryParsers';
import {
  createInitialDiscoveryModel,
  isApplyingConfig,
  selectActiveRun,
  selectAllRuns,
  updateDiscoveryModel,
} from './discoveryMachine';

export const DiscoveryPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const isAdmin = user.role === 'admin';
  const [model, dispatch] = useReducer(
    updateDiscoveryModel,
    undefined,
    createInitialDiscoveryModel,
  );

  const {
    data: persistedRuns,
    isLoading: loadingRuns,
    isError: runsError,
    error: runsErr,
    refetch: refetchRuns,
  } = useQuery({
    queryKey: queryKeys.discoveryRuns,
    queryFn: api.listDiscoveryRuns,
    enabled: isAdmin,
  });

  const rulesQuery = useQuery({
    queryKey: queryKeys.discoveryRules,
    queryFn: enterpriseApi.listDiscoveryRules,
    enabled: isAdmin,
  });

  // Execute active scan or inventory-analysis operation driven by model.runOp.
  useEffect(() => {
    const op = model.runOp;
    if (op.kind === 'idle') return;
    let cancelled = false;
    switch (op.kind) {
      case 'scanning': {
        void api
          .runDiscovery({
            targets: op.targets,
            ...(op.ports ? { ports: [...op.ports] } : {}),
          })
          .then((run) => {
            void qc.invalidateQueries({ queryKey: queryKeys.discoveryRuns });
            if (cancelled) return;
            dispatch({ type: 'scan_succeeded', epoch: op.epoch, run });
          })
          .catch((err: unknown) => {
            if (cancelled) return;
            dispatch({
              type: 'scan_failed',
              epoch: op.epoch,
              message: err instanceof Error ? err.message : 'Discovery scan failed',
            });
          });
        break;
      }
      case 'analyzing': {
        void enterpriseApi
          .analyzeInventory({
            assets: [...op.assets],
            omit_defaults: true,
            save: true,
          })
          .then((run) => {
            void qc.invalidateQueries({ queryKey: queryKeys.discoveryRuns });
            if (cancelled) return;
            dispatch({ type: 'analyze_succeeded', epoch: op.epoch, run });
          })
          .catch((err: unknown) => {
            if (cancelled) return;
            dispatch({
              type: 'analyze_failed',
              epoch: op.epoch,
              message: err instanceof Error ? err.message : 'Inventory analysis failed',
            });
          });
        break;
      }
      default:
        assertNever(op, 'DiscoveryPage runOp effect');
    }
    return () => {
      cancelled = true;
    };
  }, [model.runOp, qc]);

  // Execute sandbox validation effect driven by model.validation.
  useEffect(() => {
    if (model.validation.kind !== 'validating') return;
    const { epoch, content, filename } = model.validation;
    let cancelled = false;
    void api
      .validateConfig(content, filename)
      .then((result) => {
        if (cancelled) return;
        dispatch({ type: 'validate_succeeded', epoch, result });
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        dispatch({
          type: 'validate_failed',
          epoch,
          message: err instanceof Error ? err.message : 'Validation request failed',
        });
      });
    return () => {
      cancelled = true;
    };
  }, [model.validation]);

  // Execute 3-step Apply pipeline (validating -> checking_existing -> saving).
  useEffect(() => {
    const op = model.apply.op;
    if (op.step === 'idle') return;
    let cancelled = false;
    switch (op.step) {
      case 'validating': {
        void api
          .validateConfig(op.content, op.path)
          .then((result) => {
            if (cancelled) return;
            dispatch({ type: 'apply_validated', epoch: op.epoch, result });
          })
          .catch((err: unknown) => {
            if (cancelled) return;
            dispatch({
              type: 'apply_failed',
              epoch: op.epoch,
              message: err instanceof Error ? err.message : 'Failed to apply configuration',
            });
          });
        break;
      }
      case 'checking_existing': {
        void api
          .getConfigFile(op.path)
          .then((existing) => {
            if (cancelled) return;
            dispatch({
              type: 'apply_existing_checked',
              epoch: op.epoch,
              expectedSha256: existing.sha256 || undefined,
            });
          })
          .catch((err: unknown) => {
            if (cancelled) return;
            if (err instanceof ApiError && err.status === 404) {
              dispatch({
                type: 'apply_existing_checked',
                epoch: op.epoch,
                expectedSha256: undefined,
              });
              return;
            }
            dispatch({
              type: 'apply_failed',
              epoch: op.epoch,
              message: err instanceof Error ? err.message : 'Failed to apply configuration',
            });
          });
        break;
      }
      case 'saving': {
        void api
          .saveConfigFile({
            path: op.path,
            content: op.content,
            message: op.message,
            ...(op.expectedSha256 ? { expected_sha256: op.expectedSha256 } : {}),
          })
          .then(async (response) => {
            await invalidateAfterConfigChange(qc, { includeRuntime: true });
            if (cancelled) return;
            dispatch({ type: 'apply_saved', epoch: op.epoch, response });
          })
          .catch((err: unknown) => {
            if (cancelled) return;
            const message =
              err instanceof ApiError && (err.status === 409 || err.status === 412)
                ? 'Config file changed concurrently; retry applying or open Config Editor.'
                : err instanceof Error
                  ? err.message
                  : 'Failed to apply configuration';
            dispatch({ type: 'apply_failed', epoch: op.epoch, message });
          });
        break;
      }
      default:
        assertNever(op, 'DiscoveryPage apply step effect');
    }
    return () => {
      cancelled = true;
    };
  }, [model.apply.op, qc]);

  // Auto-reset copied badge and guarantee timer cleanup on unmount.
  useEffect(() => {
    if (model.copy.kind !== 'copied') return;
    const timer = setTimeout(() => {
      dispatch({ type: 'copy_reset' });
    }, 2000);
    return () => clearTimeout(timer);
  }, [model.copy]);

  const allRuns = useMemo(
    () => selectAllRuns(model.latestRun, persistedRuns),
    [model.latestRun, persistedRuns],
  );

  const activeRun = useMemo(
    () => selectActiveRun(allRuns, model.selectedRunId),
    [allRuns, model.selectedRunId],
  );

  const scanning = model.runOp.kind === 'scanning';
  const analyzing = model.runOp.kind === 'analyzing';
  const scanError = model.runOp.kind === 'idle' ? model.runOp.error : '';
  const validating = model.validation.kind === 'validating';
  const validation = model.validation.kind === 'done' ? model.validation.result : null;
  const validationError = model.validation.kind === 'error' ? model.validation.message : '';
  const applying = isApplyingConfig(model.apply.op);
  const copied = model.copy.kind === 'copied';
  const copyError = model.copy.kind === 'error' ? model.copy.message : '';

  const handleCopyCfg = async () => {
    if (!activeRun?.generated_cfg) return;
    try {
      const clipboard: unknown = Reflect.get(navigator, 'clipboard');
      if (
        typeof clipboard !== 'object' ||
        clipboard === null ||
        typeof Reflect.get(clipboard, 'writeText') !== 'function'
      ) {
        throw new Error('Clipboard API unavailable');
      }
      await navigator.clipboard.writeText(activeRun.generated_cfg);
      dispatch({ type: 'copy_succeeded' });
    } catch (err) {
      dispatch({
        type: 'copy_failed',
        message:
          err instanceof Error
            ? `Unable to copy to clipboard: ${err.message}`
            : 'Unable to copy to clipboard. Please copy the generated .cfg manually.',
      });
    }
  };

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">Network Discovery</h1>
          <p className="text-sm text-slate-500 dark:text-slate-400">
            Probe hosts &amp; CIDRs, match discovery rules, and generate ready-to-validate Nagios/Shinken configuration.
          </p>
        </div>
        {isAdmin && (
          <button
            type="button"
            onClick={() => void qc.invalidateQueries({ queryKey: queryKeys.discoveryRuns })}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            <RefreshCw className="h-3.5 w-3.5" /> Refresh History
          </button>
        )}
      </div>

      {/* Rules & Collector Inventory Import */}
      {isAdmin && (
        <div className="grid gap-4 lg:grid-cols-2">
          <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
            <h2 className="text-base font-semibold">Auto-Config Rules ({rulesQuery.data?.length ?? 0})</h2>
            <p className="text-xs text-slate-500">
              Active discoveryrule directives automatically assign templates, host groups, services, and realms.
            </p>
            <QueryStateGuard
              isLoading={rulesQuery.isLoading}
              isError={rulesQuery.isError}
              error={rulesQuery.error}
              hasData={rulesQuery.data !== undefined}
              loadingLabel="Loading discovery rules…"
              title="Unable to load discovery rules"
              onRetry={() => void rulesQuery.refetch()}
            >
              {(rulesQuery.data?.length ?? 0) === 0 ? (
                <div className="rounded-lg border border-dashed border-slate-300 dark:border-slate-700 p-4 text-xs text-slate-500">
                  No discovery rules loaded. Add <code>define discoveryrule</code> blocks in your config to automate template assignment.
                </div>
              ) : (
                <div className="max-h-48 space-y-2 overflow-y-auto text-xs">
                  {rulesQuery.data?.map((r) => (
                    <div key={r.name} className="rounded-lg border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/60 p-2.5 font-mono">
                      <div className="font-semibold text-sky-600 dark:text-sky-400">{r.name}</div>
                      <div className="text-[11px] text-slate-500">
                        ports: {r.matches_ports?.join(', ') || 'any'}
                        {r.host_template ? ` · template: ${r.host_template}` : ''}
                        {r.realm ? ` · realm: ${r.realm}` : ''}
                      </div>
                    </div>
                  ))}
                </div>
              )}
            </QueryStateGuard>
          </div>
          <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
            <h2 className="text-base font-semibold">Collector / API Inventory Import</h2>
            <textarea
              rows={5}
              value={model.inventoryJson}
              onChange={(e) => dispatch({ type: 'set_inventory_json', value: e.target.value })}
              aria-label="Inventory assets JSON"
              className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950/60 p-2.5 font-mono text-[11px]"
            />
            <button
              type="button"
              disabled={analyzing}
              onClick={() => dispatch({ type: 'submit_analyze', isAdmin })}
              className="inline-flex items-center gap-1.5 rounded-lg bg-sky-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-50"
            >
              <Play className="h-3.5 w-3.5" aria-hidden="true" />
              {analyzing ? 'Analyzing…' : 'Analyze & Auto-Configure'}
            </button>
          </div>
        </div>
      )}

      {/* Scan Launcher Form */}
      <form
        onSubmit={(e) => {
          e.preventDefault();
          dispatch({ type: 'submit_scan', isAdmin });
        }}
        className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-4"
      >
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <Radar className="h-4 w-4 text-sky-500" />
            <h2 className="text-base font-semibold">Launch Discovery Scan</h2>
          </div>
          {!isAdmin && (
            <span className="rounded-md border border-amber-500/30 bg-amber-500/10 px-2.5 py-0.5 text-[11px] font-medium text-amber-600 dark:text-amber-300">
              Read-only ({user.role}): Admin role required to run scans
            </span>
          )}
        </div>

        <div className="grid gap-4 md:grid-cols-[1fr_1fr_auto] items-end">
          <div>
            <label htmlFor="discovery-targets" className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
              Targets (IP, hostname, or CIDR)
            </label>
            <input
              id="discovery-targets"
              value={model.targets}
              disabled={!isAdmin || scanning}
              onChange={(e) => dispatch({ type: 'set_targets', value: e.target.value })}
              placeholder="127.0.0.1 or 10.0.0.0/24"
              className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-2 font-mono text-sm focus:border-sky-500 focus:outline-none disabled:cursor-not-allowed disabled:opacity-60"
            />
          </div>

          <div>
            <label htmlFor="discovery-ports" className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
              TCP Ports (comma-separated)
            </label>
            <input
              id="discovery-ports"
              value={model.portsInput}
              disabled={!isAdmin || scanning}
              onChange={(e) => dispatch({ type: 'set_ports_input', value: e.target.value })}
              placeholder={DEFAULT_PORTS}
              className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-2 font-mono text-sm focus:border-sky-500 focus:outline-none disabled:cursor-not-allowed disabled:opacity-60"
            />
          </div>

          <button
            type="submit"
            disabled={!isAdmin || scanning}
            className="inline-flex items-center justify-center gap-1.5 rounded-lg bg-sky-600 px-5 py-2 text-xs font-semibold text-white hover:bg-sky-500 disabled:cursor-not-allowed disabled:opacity-50 h-[38px]"
          >
            <Play className="h-3.5 w-3.5" />
            {scanning ? 'Scanning…' : 'Run Scan'}
          </button>
        </div>

        {scanError && (
          <div
            role="alert"
            className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-600 dark:text-rose-300"
          >
            {scanError}
          </div>
        )}
      </form>

      <QueryStateGuard
        isLoading={loadingRuns}
        isError={runsError}
        error={runsErr}
        hasData={persistedRuns !== undefined || model.latestRun !== null}
        loadingLabel="Loading previous discovery runs…"
        title="Unable to load discovery scan history"
        onRetry={() => void refetchRuns()}
      >
        <div className="grid gap-6 xl:grid-cols-[1fr_320px]">
          {/* Active Run Results & Generated CFG */}
          <div className="space-y-6 min-w-0">
            {!activeRun ? (
              <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-12 text-center text-sm text-slate-500">
                No discovery runs recorded yet. Launch a scan above to inspect open ports and generate configuration.
              </div>
            ) : (
              <>
                {/* Results Table */}
                <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 overflow-hidden">
                  <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-200 dark:border-slate-800 px-5 py-4">
                    <div>
                      <h2 className="text-base font-semibold">
                        Scan Results · <span className="font-mono text-sky-600 dark:text-sky-400">{activeRun.targets}</span>
                      </h2>
                      <div className="mt-0.5 font-mono text-[11px] text-slate-500 dark:text-slate-400">
                        run={activeRun.id} · triggered by {activeRun.triggered_by} · ports=[{activeRun.ports.join(', ')}] ·{' '}
                        {new Date(activeRun.started_at).toLocaleString()}
                      </div>
                    </div>
                    <span className="rounded-full border border-emerald-500/30 bg-emerald-500/10 px-3 py-1 font-mono text-xs font-semibold text-emerald-600 dark:text-emerald-400 tabular-nums">
                      {activeRun.hosts_found} host{activeRun.hosts_found === 1 ? '' : 's'} found
                    </span>
                  </div>

                  <div className="overflow-x-auto">
                    <table className="w-full text-left text-xs">
                      <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-500">
                        <tr>
                          <th className="px-4 py-2.5">Host</th>
                          <th className="px-4 py-2.5">IP</th>
                          <th className="px-4 py-2.5">Open Ports</th>
                          <th className="px-4 py-2.5">HTTP Title</th>
                          <th className="px-4 py-2.5">Matched Rules</th>
                          <th className="px-4 py-2.5">Template &amp; Services</th>
                        </tr>
                      </thead>
                      <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70">
                        {activeRun.results.length === 0 ? (
                          <tr>
                            <td colSpan={6} className="px-4 py-8 text-center text-slate-500">
                              No responsive hosts discovered for this run.
                            </td>
                          </tr>
                        ) : (
                          activeRun.results.map((host) => (
                            <tr key={`${host.address}-${host.hostname}`} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                              <td className="px-4 py-3 font-mono font-semibold text-slate-900 dark:text-slate-100">
                                {host.hostname || host.address}
                              </td>
                              <td className="px-4 py-3 font-mono text-slate-500 dark:text-slate-400">{host.address}</td>
                              <td className="px-4 py-3">
                                <div className="flex flex-wrap gap-1">
                                  {host.open_ports.map((p) => (
                                    <span
                                      key={p}
                                      className="rounded border border-emerald-500/30 bg-emerald-500/10 px-1.5 py-0.5 font-mono text-[11px] font-semibold text-emerald-700 dark:text-emerald-300 tabular-nums"
                                    >
                                      {p}
                                    </span>
                                  ))}
                                </div>
                              </td>
                              <td className="px-4 py-3 max-w-[200px] truncate text-slate-700 dark:text-slate-300">
                                {host.http_title || '—'}
                              </td>
                              <td className="px-4 py-3">
                                {host.matched_rules && host.matched_rules.length > 0 ? (
                                  <div className="flex flex-wrap gap-1">
                                    {host.matched_rules.map((rule) => (
                                      <span
                                        key={rule}
                                        className="rounded border border-violet-500/30 bg-violet-500/10 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-violet-700 dark:text-violet-300"
                                      >
                                        {rule}
                                      </span>
                                    ))}
                                  </div>
                                ) : (
                                  <span className="text-slate-500">—</span>
                                )}
                              </td>
                              <td className="px-4 py-3 space-y-1">
                                {host.host_template && (
                                  <div>
                                    <span className="rounded border border-sky-500/30 bg-sky-500/10 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-sky-700 dark:text-sky-300">
                                      tpl: {host.host_template}
                                    </span>
                                  </div>
                                )}
                                {host.suggested_groups && host.suggested_groups.length > 0 && (
                                  <div className="flex flex-wrap gap-1">
                                    {host.suggested_groups.map((grp) => (
                                      <span
                                        key={grp}
                                        className="rounded bg-slate-200 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px] text-slate-700 dark:text-slate-300"
                                      >
                                        @{grp}
                                      </span>
                                    ))}
                                  </div>
                                )}
                                {host.suggested_services && host.suggested_services.length > 0 && (
                                  <div className="flex flex-wrap gap-1">
                                    {host.suggested_services.map((svc) => (
                                      <span
                                        key={svc}
                                        className="rounded border border-amber-500/30 bg-amber-500/10 px-1.5 py-0.5 font-mono text-[10px] text-amber-700 dark:text-amber-300"
                                      >
                                        {svc}
                                      </span>
                                    ))}
                                  </div>
                                )}
                                {!host.host_template &&
                                  (!host.suggested_groups || host.suggested_groups.length === 0) &&
                                  (!host.suggested_services || host.suggested_services.length === 0) && (
                                    <span className="text-slate-500">—</span>
                                  )}
                              </td>
                            </tr>
                          ))
                        )}
                      </tbody>
                    </table>
                  </div>
                </div>

                {/* Generated CFG Preview */}
                <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-2">
                      <FileCode2 className="h-4 w-4 text-sky-500" />
                      <h2 className="text-base font-semibold">Generated Nagios/Shinken .cfg Preview</h2>
                    </div>
                    <div className="flex flex-wrap items-center gap-2">
                      <button
                        type="button"
                        disabled={!activeRun.generated_cfg}
                        onClick={() => void handleCopyCfg()}
                        className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
                      >
                        {copied ? <Check className="h-3.5 w-3.5 text-emerald-500" /> : <Copy className="h-3.5 w-3.5" />}
                        {copied ? 'Copied' : 'Copy'}
                      </button>
                      <button
                        type="button"
                        disabled={!activeRun.generated_cfg || validating}
                        onClick={() => dispatch({ type: 'request_validate', run: activeRun })}
                        className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-emerald-500 disabled:opacity-50"
                      >
                        <ShieldCheck className="h-3.5 w-3.5" />
                        {validating ? 'Validating…' : 'Validate in Sandbox'}
                      </button>
                      {isAdmin && (
                        <button
                          type="button"
                          disabled={!activeRun.generated_cfg || applying}
                          onClick={() => dispatch({ type: 'toggle_apply_form', run: activeRun })}
                          className="inline-flex items-center gap-1.5 rounded-lg bg-sky-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-50"
                        >
                          <Save className="h-3.5 w-3.5" aria-hidden="true" />
                          Apply to Config
                        </button>
                      )}
                    </div>
                  </div>

                  {model.apply.success && (
                    <div
                      role="status"
                      className="rounded-lg border border-emerald-500/40 bg-emerald-500/10 px-3 py-2 font-mono text-xs text-emerald-700 dark:text-emerald-300"
                    >
                      {model.apply.success}
                    </div>
                  )}

                  {model.apply.error && (
                    <div
                      role="alert"
                      className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-700 dark:text-rose-300"
                    >
                      {model.apply.error}
                    </div>
                  )}

                  {isAdmin && model.apply.open && (
                    <form
                      onSubmit={(e) => {
                        e.preventDefault();
                        dispatch({ type: 'submit_apply', isAdmin, run: activeRun });
                      }}
                      className="flex flex-wrap items-end gap-3 rounded-xl border border-sky-500/35 bg-sky-500/5 p-3"
                    >
                      <div className="flex-1 min-w-[220px]">
                        <label
                          htmlFor="discovery-apply-path"
                          className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
                        >
                          Target Config File (.cfg)
                        </label>
                        <input
                          id="discovery-apply-path"
                          value={model.apply.path}
                          onChange={(e) => dispatch({ type: 'set_apply_path', path: e.target.value })}
                          placeholder="discovery-scan.cfg"
                          required
                          className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 py-1.5 font-mono text-xs focus:border-sky-500 focus:outline-none"
                        />
                      </div>
                      <button
                        type="submit"
                        disabled={applying}
                        className="rounded-lg bg-sky-600 px-4 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-50"
                      >
                        {applying ? 'Applying…' : 'Validate & Apply'}
                      </button>
                      <button
                        type="button"
                        disabled={applying}
                        onClick={() => dispatch({ type: 'close_apply_form' })}
                        className="rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
                      >
                        Cancel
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
                      className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-600 dark:text-rose-300"
                    >
                      {validationError}
                    </div>
                  )}

                  {validation && (
                    <div className="space-y-2">
                      <div
                        className={`inline-flex items-center gap-2 rounded-xl border px-3.5 py-2 text-xs font-semibold ${
                          validation.valid
                            ? 'border-emerald-500/35 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300'
                            : 'border-rose-500/35 bg-rose-500/10 text-rose-700 dark:text-rose-300'
                        }`}
                      >
                        {validation.valid ? <CheckCircle2 className="h-4 w-4" /> : <XCircle className="h-4 w-4" />}
                        {validation.valid
                          ? `Sandbox Valid${validation.hash ? ` · SHA-256 ${validation.hash}` : ''}`
                          : `Sandbox Failed · ${validation.errors?.length ?? 0} error(s)`}
                      </div>
                      {validation.errors?.map((err, idx) => (
                        <div
                          key={idx}
                          className="rounded-lg border border-rose-500/30 bg-rose-500/10 px-3 py-1.5 font-mono text-xs text-rose-700 dark:text-rose-300"
                        >
                          [{err.object}]{err.line ? ` line ${err.line}` : ''}: {err.message}
                        </div>
                      ))}
                      {validation.warnings?.map((warn, idx) => (
                        <div
                          key={idx}
                          className="rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-1.5 font-mono text-xs text-amber-700 dark:text-amber-300"
                        >
                          WARNING [{warn.object}]: {warn.message}
                        </div>
                      ))}
                    </div>
                  )}

                  <pre className="max-h-96 overflow-auto rounded-xl border border-slate-700 bg-slate-950 p-4 font-mono text-xs text-slate-200">
                    {activeRun.generated_cfg || '# No configuration generated for this run.'}
                  </pre>
                </div>
              </>
            )}
          </div>

          {/* Persisted Scan History */}
          <aside className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4 space-y-3 h-fit">
            <div className="flex items-center justify-between">
              <h2 className="inline-flex items-center gap-2 text-sm font-semibold">
                <Clock className="h-4 w-4 text-slate-400" />
                Scan History ({allRuns.length})
              </h2>
            </div>

            {loadingRuns ? (
              <div className="py-6 text-center text-xs text-slate-400">Loading history…</div>
            ) : allRuns.length === 0 ? (
              <div className="py-6 text-center text-xs text-slate-500">No persisted scans yet.</div>
            ) : (
              <div className="space-y-2 max-h-[600px] overflow-y-auto pr-1">
                {allRuns.map((run) => {
                  const isSelected = activeRun?.id === run.id;
                  return (
                    <button
                      key={run.id}
                      type="button"
                      onClick={() => dispatch({ type: 'select_run', runId: run.id })}
                      className={`w-full rounded-xl border p-3 text-left transition-colors ${
                        isSelected
                          ? 'border-sky-500 bg-sky-500/10'
                          : 'border-slate-200 dark:border-slate-800 hover:bg-slate-50 dark:hover:bg-slate-800/60'
                      }`}
                    >
                      <div className="flex items-center justify-between gap-2">
                        <span className="truncate font-mono text-xs font-semibold text-slate-900 dark:text-slate-100">
                          {run.targets}
                        </span>
                        <span className="shrink-0 rounded bg-emerald-500/15 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-emerald-700 dark:text-emerald-300 tabular-nums">
                          {run.hosts_found} found
                        </span>
                      </div>
                      <div className="mt-1 flex items-center justify-between text-[11px] text-slate-500 dark:text-slate-400 font-mono">
                        <span>by {run.triggered_by}</span>
                        <span className="tabular-nums">{new Date(run.started_at).toLocaleTimeString()}</span>
                      </div>
                    </button>
                  );
                })}
              </div>
            )}
          </aside>
        </div>
      </QueryStateGuard>

      {isAdmin && <SourcesAndAnalyzerPanel />}
    </div>
  );
};
