// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useReducer } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Play, Radar, RefreshCw } from 'lucide-react';
import { ApiError, api, getErrorMessage } from '../api/client';
import { enterpriseApi } from '../api/enterprise';
import { invalidateAfterConfigChange, queryKeys } from '../api/queryKeys';
import type { AuthUser } from '../api/types';
import { HelpLink } from '../components/HelpLink';
import { QueryStateGuard } from '../components/QueryStateGuard';
import { DiscoveryCfgPreview } from '../components/discovery/DiscoveryCfgPreview';
import { DiscoveryRunHistorySidebar } from '../components/discovery/DiscoveryRunHistorySidebar';
import { DiscoveryScanResultsTable } from '../components/discovery/DiscoveryScanResultsTable';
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
import { Trans } from '../i18n/Trans';
import { msg, show, t } from '../i18n/i18n';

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
              message: getErrorMessage(err, t('Discovery scan failed')),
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
              message: getErrorMessage(err, t('Inventory analysis failed')),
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
          message: getErrorMessage(err, t('Validation request failed')),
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
              message: getErrorMessage(err, t('Failed to apply configuration')),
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
              message: getErrorMessage(err, t('Failed to apply configuration')),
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
                ? t('Config file changed concurrently; retry applying or open Config Editor.')
                : getErrorMessage(err, t('Failed to apply configuration'));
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

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <div className="flex items-center gap-2">
            <h1 className="text-2xl font-bold tracking-tight">{t('Network Discovery')}</h1>
            <HelpLink
              page="extend"
              anchor={{ en: 'discovery', fr: 'découverte' }}
              topic={t('Network Discovery')}
            />
          </div>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t('Probe hosts & CIDRs, match discovery rules, and generate ready-to-validate Nagios/Shinken configuration.')}
          </p>
        </div>
        {isAdmin && (
          <button
            type="button"
            onClick={() => void qc.invalidateQueries({ queryKey: queryKeys.discoveryRuns })}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Refresh History')}
          </button>
        )}
      </div>

      {isAdmin && (
        <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
          <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
            <h2 className="text-base font-semibold">
              {t('Auto-Config Rules ({count})', { count: rulesQuery.data?.length ?? 0 })}
            </h2>
            <p className="text-xs text-slate-600 dark:text-slate-400">
              {t('Active discoveryrule directives automatically assign templates, host groups, services, and realms.')}
            </p>
            <QueryStateGuard
              isLoading={rulesQuery.isLoading}
              isError={rulesQuery.isError}
              error={rulesQuery.error}
              hasData={rulesQuery.data !== undefined}
              loadingLabel={t('Loading discovery rules…')}
              title={t('Unable to load discovery rules')}
              onRetry={() => void rulesQuery.refetch()}
            >
              {(rulesQuery.data?.length ?? 0) === 0 ? (
                <div className="rounded-lg border border-dashed border-slate-300 dark:border-slate-700 p-4 text-xs text-slate-600 dark:text-slate-400">
                  <Trans
                    message={msg('No discovery rules loaded. Add {block} blocks in your config to automate template assignment.')}
                    values={{
                      block: <code>define discoveryrule</code>,
                    }}
                  />
                </div>
              ) : (
                <div tabIndex={0} className="max-h-48 space-y-2 overflow-y-auto text-xs">
                  {rulesQuery.data?.map((r) => (
                    <div
                      key={r.name}
                      className="rounded-lg border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/60 p-2.5 font-mono"
                    >
                      <div className="font-semibold text-sky-700 dark:text-sky-400">{r.name}</div>
                      <div className="text-[11px] text-slate-600 dark:text-slate-400">
                        {[
                          t('ports: {ports}', { ports: r.matches_ports?.join(', ') || t('any') }),
                          r.host_template && t('template: {name}', { name: r.host_template }),
                          r.realm && t('realm: {name}', { name: r.realm }),
                        ]
                          .filter(Boolean)
                          .join(' · ')}
                      </div>
                    </div>
                  ))}
                </div>
              )}
            </QueryStateGuard>
          </div>
          <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
            <h2 className="text-base font-semibold">{t('Collector / API Inventory Import')}</h2>
            <textarea
              rows={5}
              value={model.inventoryJson}
              onChange={(e) => dispatch({ type: 'set_inventory_json', value: e.target.value })}
              aria-label={t('Inventory assets JSON')}
              className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950/60 p-2.5 font-mono text-[11px]"
            />
            <button
              type="button"
              disabled={analyzing}
              onClick={() => dispatch({ type: 'submit_analyze', isAdmin })}
              className="inline-flex items-center gap-1.5 rounded-lg bg-sky-700 px-3 py-1.5 text-xs font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
            >
              <Play className="h-3.5 w-3.5" aria-hidden="true" />
              {analyzing ? t('Analyzing…') : t('Analyze & Auto-Configure')}
            </button>
          </div>
        </div>
      )}

      <form
        onSubmit={(e) => {
          e.preventDefault();
          dispatch({ type: 'submit_scan', isAdmin });
        }}
        className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-4"
      >
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <Radar className="h-4 w-4 text-sky-500" aria-hidden="true" />
            <h2 className="text-base font-semibold">{t('Launch Discovery Scan')}</h2>
          </div>
          {!isAdmin && (
            <span className="rounded-md border border-amber-500/30 bg-amber-500/10 px-2.5 py-0.5 text-[11px] font-medium text-amber-800 dark:text-amber-300">
              {t('Read-only ({role}): Admin role required to run scans', { role: user.role })}
            </span>
          )}
        </div>

        <div className="grid grid-cols-1 gap-4 md:grid-cols-[1fr_1fr_auto] items-end">
          <div>
            <label
              htmlFor="discovery-targets"
              className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
            >
              {t('Targets (IP, hostname, or CIDR)')}
            </label>
            <input
              id="discovery-targets"
              value={model.targets}
              disabled={!isAdmin || scanning}
              onChange={(e) => dispatch({ type: 'set_targets', value: e.target.value })}
              placeholder={t('127.0.0.1 or 10.0.0.0/24')}
              className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 px-3 py-2 font-mono text-sm focus:border-sky-500 focus:outline-none disabled:cursor-not-allowed disabled:opacity-60"
            />
          </div>

          <div>
            <label
              htmlFor="discovery-ports"
              className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
            >
              {t('TCP Ports (comma-separated)')}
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
            className="inline-flex items-center justify-center gap-1.5 rounded-lg bg-sky-700 px-5 py-2 text-xs font-semibold text-white hover:bg-sky-800 disabled:cursor-not-allowed disabled:opacity-50 h-[38px]"
          >
            <Play className="h-3.5 w-3.5" aria-hidden="true" />
            {scanning ? t('Scanning…') : t('Run Scan')}
          </button>
        </div>

        {scanError && (
          <div
            role="alert"
            className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-800 dark:text-rose-300"
          >
            {show(scanError)}
          </div>
        )}
      </form>

      <QueryStateGuard
        isLoading={loadingRuns}
        isError={runsError}
        error={runsErr}
        hasData={persistedRuns !== undefined || model.latestRun !== null}
        loadingLabel={t('Loading previous discovery runs…')}
        title={t('Unable to load discovery scan history')}
        onRetry={() => void refetchRuns()}
      >
        <div className="grid grid-cols-1 gap-6 xl:grid-cols-[1fr_320px]">
          <div className="space-y-6 min-w-0">
            {!activeRun ? (
              <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-12 text-center text-sm text-slate-600 dark:text-slate-400">
                {t('No discovery runs recorded yet. Launch a scan above to inspect open ports and generate configuration.')}
              </div>
            ) : (
              <>
                <DiscoveryScanResultsTable run={activeRun} />
                <DiscoveryCfgPreview
                  run={activeRun}
                  isAdmin={isAdmin}
                  validating={validating}
                  validation={validation}
                  validationError={validationError}
                  applying={applying}
                  apply={model.apply}
                  dispatch={dispatch}
                />
              </>
            )}
          </div>

          <DiscoveryRunHistorySidebar
            runs={allRuns}
            activeRunId={activeRun?.id}
            loading={loadingRuns}
            onSelectRun={(runId) => dispatch({ type: 'select_run', runId })}
          />
        </div>
      </QueryStateGuard>

      {isAdmin && <SourcesAndAnalyzerPanel />}
    </div>
  );
};
