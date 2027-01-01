// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useRef, useState } from 'react';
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
import { enterpriseApi, type InventoryAsset } from '../api/enterprise';
import { invalidateAfterConfigChange } from '../api/queryKeys';
import type { AuthUser, DiscoveryRun, ValidationResult } from '../api/types';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { SourcesAndAnalyzerPanel } from '../components/discovery/SourcesAndAnalyzerPanel';

const DEFAULT_PORTS = '80,443,5432,6379,8090';

function parsePorts(raw: string): { ports?: number[]; error?: string } {
  const trimmed = raw.trim();
  if (!trimmed) return { ports: undefined };
  const parts = trimmed.split(/[,\s]+/).filter(Boolean);
  const parsed: number[] = [];
  for (const part of parts) {
    if (!/^\d+$/.test(part)) {
      return { error: `Invalid port value: "${part}"` };
    }
    const n = Number(part);
    if (n < 1 || n > 65535) {
      return { error: `Port out of range (1-65535): ${n}` };
    }
    if (!parsed.includes(n)) parsed.push(n);
  }
  return { ports: parsed };
}

export const DiscoveryPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const isAdmin = user.role === 'admin';
  const copyTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const scanReqIdRef = useRef(0);
  const validateReqIdRef = useRef(0);

  useEffect(() => {
    return () => {
      if (copyTimerRef.current !== null) {
        clearTimeout(copyTimerRef.current);
        copyTimerRef.current = null;
      }
    };
  }, []);

  const {
    data: persistedRuns,
    isLoading: loadingRuns,
    isError: runsError,
    error: runsErr,
    refetch: refetchRuns,
  } = useQuery({
    queryKey: ['discovery-runs'],
    queryFn: api.listDiscoveryRuns,
    enabled: isAdmin,
  });

  const [targets, setTargets] = useState('127.0.0.1');
  const [portsInput, setPortsInput] = useState(DEFAULT_PORTS);
  const [scanning, setScanning] = useState(false);
  const [scanError, setScanError] = useState('');

  const [latestRun, setLatestRun] = useState<DiscoveryRun | null>(null);
  const [selectedRunId, setSelectedRunId] = useState<string | null>(null);

  const [copied, setCopied] = useState(false);
  const [copyError, setCopyError] = useState('');
  const [validating, setValidating] = useState(false);
  const [validation, setValidation] = useState<ValidationResult | null>(null);
  const [validationError, setValidationError] = useState('');
  const [applyOpen, setApplyOpen] = useState(false);
  const [applyPath, setApplyPath] = useState('');
  const [applying, setApplying] = useState(false);
  const [applySuccess, setApplySuccess] = useState('');
  const [applyError, setApplyError] = useState('');
  const [inventoryJson, setInventoryJson] = useState(
    JSON.stringify(
      [{ host_name: 'app-01', address: '10.0.1.25', os: 'Ubuntu Linux', open_ports: [22, 443] }],
      null,
      2,
    ),
  );
  const [analyzing, setAnalyzing] = useState(false);

  const rulesQuery = useQuery({
    queryKey: ['discovery-rules'],
    queryFn: enterpriseApi.listDiscoveryRules,
    enabled: isAdmin,
  });

  const handleAnalyzeInventory = async () => {
    setAnalyzing(true);
    setScanError('');
    try {
      const parsed = JSON.parse(inventoryJson) as InventoryAsset[];
      if (!Array.isArray(parsed) || parsed.length === 0) {
        throw new Error('Provide a non-empty JSON array of assets.');
      }
      const run = await enterpriseApi.analyzeInventory({
        assets: parsed,
        omit_defaults: true,
        save: true,
      });
      setLatestRun(run);
      setSelectedRunId(run.id);
      void qc.invalidateQueries({ queryKey: ['discovery-runs'] });
    } catch (err) {
      setScanError(err instanceof Error ? err.message : 'Inventory analysis failed');
    } finally {
      setAnalyzing(false);
    }
  };

  const allRuns = useMemo(() => {
    const base = persistedRuns ?? [];
    if (!latestRun) return base;
    if (base.some((r) => r.id === latestRun.id)) return base;
    return [latestRun, ...base];
  }, [latestRun, persistedRuns]);

  const activeRun = useMemo(() => {
    if (selectedRunId) {
      const found = allRuns.find((r) => r.id === selectedRunId);
      if (found) return found;
    }
    return allRuns[0] ?? null;
  }, [allRuns, selectedRunId]);

  const selectRun = (id: string) => {
    validateReqIdRef.current += 1;
    setValidating(false);
    setSelectedRunId(id);
    setValidation(null);
    setValidationError('');
    setApplyOpen(false);
    setApplySuccess('');
    setApplyError('');
    setCopied(false);
    setCopyError('');
  };

  const handleScan = async (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    if (!isAdmin) return;
    setScanError('');

    const cleanTargets = targets.trim();
    if (!cleanTargets) {
      setScanError('Enter at least one target IP, hostname, or CIDR block.');
      return;
    }
    const { ports, error } = parsePorts(portsInput);
    if (error) {
      setScanError(error);
      return;
    }

    const reqId = ++scanReqIdRef.current;
    validateReqIdRef.current += 1;
    setValidating(false);
    setScanning(true);
    setValidation(null);
    setValidationError('');
    setCopied(false);
    setCopyError('');
    try {
      const run = await api.runDiscovery({ targets: cleanTargets, ...(ports ? { ports } : {}) });
      if (reqId !== scanReqIdRef.current) return;
      setLatestRun(run);
      setSelectedRunId(run.id);
      void qc.invalidateQueries({ queryKey: ['discovery-runs'] });
    } catch (err) {
      if (reqId !== scanReqIdRef.current) return;
      setScanError(err instanceof Error ? err.message : 'Discovery scan failed');
    } finally {
      if (reqId === scanReqIdRef.current) {
        setScanning(false);
      }
    }
  };

  const handleCopyCfg = async () => {
    if (!activeRun?.generated_cfg) return;
    setCopyError('');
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
      setCopied(true);
      if (copyTimerRef.current !== null) {
        clearTimeout(copyTimerRef.current);
      }
      copyTimerRef.current = setTimeout(() => {
        copyTimerRef.current = null;
        setCopied(false);
      }, 2000);
    } catch (err) {
      setCopied(false);
      setCopyError(
        err instanceof Error
          ? `Unable to copy to clipboard: ${err.message}`
          : 'Unable to copy to clipboard. Please copy the generated .cfg manually.',
      );
    }
  };

  const handleValidateCfg = async () => {
    if (!activeRun?.generated_cfg) return;
    const reqId = ++validateReqIdRef.current;
    setValidating(true);
    setValidationError('');
    try {
      const res = await api.validateConfig(activeRun.generated_cfg, `discovery-${activeRun.id}.cfg`);
      if (reqId !== validateReqIdRef.current) return;
      setValidation(res);
    } catch (err) {
      if (reqId !== validateReqIdRef.current) return;
      setValidationError(err instanceof Error ? err.message : 'Validation request failed');
      setValidation(null);
    } finally {
      if (reqId === validateReqIdRef.current) {
        setValidating(false);
      }
    }
  };

  const openApplyForm = () => {
    if (!activeRun) return;
    const safeId = activeRun.id.replace(/[^a-zA-Z0-9._-]+/g, '-');
    setApplyPath(`discovery-${safeId}.cfg`);
    setApplySuccess('');
    setApplyError('');
    setApplyOpen((v) => !v);
  };

  const handleApplyCfg = async (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    if (!isAdmin || !activeRun?.generated_cfg) return;
    const targetPath = applyPath.trim();
    if (!targetPath || !targetPath.endsWith('.cfg')) {
      setApplyError('Target path must end with .cfg (e.g. discovery-scan.cfg).');
      return;
    }

    setApplying(true);
    setApplySuccess('');
    setApplyError('');
    try {
      const val = await api.validateConfig(activeRun.generated_cfg, targetPath);
      setValidation(val);
      if (!val.valid) {
        setApplyError('Validation failed; generated configuration was not applied.');
        return;
      }

      let expectedSha: string | undefined;
      try {
        const existing = await api.getConfigFile(targetPath);
        if (existing.sha256) {
          expectedSha = existing.sha256;
        }
      } catch (err) {
        if (!(err instanceof ApiError && err.status === 404)) {
          throw err;
        }
      }

      const saved = await api.saveConfigFile({
        path: targetPath,
        content: activeRun.generated_cfg,
        message: `Apply discovery scan ${activeRun.id} (${activeRun.targets})`,
        ...(expectedSha ? { expected_sha256: expectedSha } : {}),
      });
      await invalidateAfterConfigChange(qc, { includeRuntime: true });
      setApplyOpen(false);
      setApplySuccess(
        `Applied ${saved.path || targetPath}${saved.sha256 ? ` · SHA-256 ${saved.sha256.slice(0, 12)}` : ''}${saved.config_hash ? ` · config ${saved.config_hash}` : ''}`,
      );
    } catch (err) {
      if (err instanceof ApiError && (err.status === 409 || err.status === 412)) {
        setApplyError('Config file changed concurrently; retry applying or open Config Editor.');
      } else {
        setApplyError(err instanceof Error ? err.message : 'Failed to apply configuration');
      }
    } finally {
      setApplying(false);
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
            onClick={() => void qc.invalidateQueries({ queryKey: ['discovery-runs'] })}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            <RefreshCw className="h-3.5 w-3.5" /> Refresh History
          </button>
        )}
      </div>

      {/* Scan Launcher Form */}
      {isAdmin && (
        <div className="grid gap-4 lg:grid-cols-2">
          <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
            <h2 className="text-base font-semibold">Auto-Config Rules ({rulesQuery.data?.length ?? 0})</h2>
            <p className="text-xs text-slate-500">
              Active discoveryrule directives automatically assign templates, host groups, services, and realms.
            </p>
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
          </div>
          <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
            <h2 className="text-base font-semibold">Collector / API Inventory Import</h2>
            <textarea
              rows={5}
              value={inventoryJson}
              onChange={(e) => setInventoryJson(e.target.value)}
              aria-label="Inventory assets JSON"
              className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950/60 p-2.5 font-mono text-[11px]"
            />
            <button
              type="button"
              disabled={analyzing}
              onClick={() => void handleAnalyzeInventory()}
              className="inline-flex items-center gap-1.5 rounded-lg bg-sky-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-50"
            >
              <Play className="h-3.5 w-3.5" aria-hidden="true" />
              {analyzing ? 'Analyzing…' : 'Analyze & Auto-Configure'}
            </button>
          </div>
        </div>
      )}

      <form
        onSubmit={(e) => {
          void handleScan(e);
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
              value={targets}
              disabled={!isAdmin || scanning}
              onChange={(e) => setTargets(e.target.value)}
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
              value={portsInput}
              disabled={!isAdmin || scanning}
              onChange={(e) => setPortsInput(e.target.value)}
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
        hasData={persistedRuns !== undefined || latestRun !== null}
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
                      onClick={() => void handleValidateCfg()}
                      className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-emerald-500 disabled:opacity-50"
                    >
                      <ShieldCheck className="h-3.5 w-3.5" />
                      {validating ? 'Validating…' : 'Validate in Sandbox'}
                    </button>
                    {isAdmin && (
                      <button
                        type="button"
                        disabled={!activeRun.generated_cfg || applying}
                        onClick={openApplyForm}
                        className="inline-flex items-center gap-1.5 rounded-lg bg-sky-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-50"
                      >
                        <Save className="h-3.5 w-3.5" aria-hidden="true" />
                        Apply to Config
                      </button>
                    )}
                  </div>
                </div>

                {applySuccess && (
                  <div
                    role="status"
                    className="rounded-lg border border-emerald-500/40 bg-emerald-500/10 px-3 py-2 font-mono text-xs text-emerald-700 dark:text-emerald-300"
                  >
                    {applySuccess}
                  </div>
                )}

                {applyError && (
                  <div
                    role="alert"
                    className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-700 dark:text-rose-300"
                  >
                    {applyError}
                  </div>
                )}

                {isAdmin && applyOpen && (
                  <form
                    onSubmit={(e) => {
                      void handleApplyCfg(e);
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
                        value={applyPath}
                        onChange={(e) => setApplyPath(e.target.value)}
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
                      onClick={() => setApplyOpen(false)}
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
                    onClick={() => selectRun(run.id)}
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
