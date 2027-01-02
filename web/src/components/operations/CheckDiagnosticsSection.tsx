// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useRef, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useLocation } from 'react-router-dom';
import {
  Activity,
  AlertTriangle,
  Check,
  ChevronDown,
  ChevronRight,
  Copy,
  Lock,
  Play,
  Search,
  ShieldAlert,
  Terminal,
  Zap,
} from 'lucide-react';
import { api, errorText } from '../../api/client';
import { queryKeys } from '../../api/queryKeys';
import type {
  AuthUser,
  CheckInspectResponse,
  CheckTestResponse,
  ObjectType,
} from '../../api/types';
import { useClipboardCopy } from '../../hooks/useClipboardCopy';
import { useDebouncedValue } from '../../hooks/useDebouncedValue';
import { phrase, show, t } from '../../i18n/i18n';
import { DataTable } from '../DataTable';
import { FilterCombobox } from '../FilterCombobox';
import { ToastBanner, type ToastNotice } from '../ToastBanner';
import { formatLatencyMs } from '../topology/daemonTelemetryPure';
import {
  DEFAULT_CHECK_TEST_TIMEOUT_SEC,
  MAX_CHECK_TEST_TIMEOUT_SEC,
  MIN_CHECK_TEST_TIMEOUT_SEC,
  buildCheckInspectPayload,
  buildCheckTestPayload,
  canUseCommandOverride,
  describeMacroSource,
  formatArgvShellPreview,
  formatPerfdataMinMax,
  formatPerfdataValue,
  getCheckExitStateBadge,
  getPerfdataStatusBadge,
  parseCheckDiagnosticsParams,
} from './checkDiagPure';

export const CheckDiagnosticsSection: React.FC<{ user: AuthUser }> = ({ user }) => {
  const location = useLocation();
  const sectionRef = useRef<HTMLElement | null>(null);
  const testResultRef = useRef<HTMLDivElement | null>(null);

  const isAdmin = user.role === 'admin';
  const allowOverride = canUseCommandOverride(user);

  const initialParams = useMemo(
    () => parseCheckDiagnosticsParams(location.search),
    [location.search],
  );

  const [targetType, setTargetType] = useState<ObjectType>(initialParams.targetType);
  const [hostName, setHostName] = useState(initialParams.host);
  const [hostInput, setHostInput] = useState(initialParams.host);
  const [hostSearchActive, setHostSearchActive] = useState(false);
  const [serviceDesc, setServiceDesc] = useState(initialParams.service);
  const [serviceInput, setServiceInput] = useState(initialParams.service);
  const [commandOverride, setCommandOverride] = useState('');

  const [inspectBusy, setInspectBusy] = useState(false);
  const [inspectNotice, setInspectNotice] = useState<ToastNotice | null>(null);
  const [inspectResult, setInspectResult] = useState<CheckInspectResponse | null>(null);
  const [lastInspectedOverride, setLastInspectedOverride] = useState('');

  const [timeoutSec, setTimeoutSec] = useState(String(DEFAULT_CHECK_TEST_TIMEOUT_SEC));
  const [testBusy, setTestBusy] = useState(false);
  const [testNotice, setTestNotice] = useState<ToastNotice | null>(null);
  const [testResult, setTestResult] = useState<CheckTestResponse | null>(null);
  const [testRunSeq, setTestRunSeq] = useState(0);
  const [longOutputOpen, setLongOutputOpen] = useState(false);

  const {
    copied: argvCopied,
    copyError: argvCopyError,
    copy: copyArgv,
    reset: resetArgvCopy,
  } = useClipboardCopy(1500);

  // Sync deep-link query parameters (?check_host=...&check_service=...#check-diagnostics).
  useEffect(() => {
    const parsed = parseCheckDiagnosticsParams(location.search);
    if (parsed.hasTarget) {
      setTargetType(parsed.targetType);
      setHostName(parsed.host);
      setHostInput(parsed.host);
      setServiceDesc(parsed.service);
      setServiceInput(parsed.service);
    }
  }, [location.search]);

  // Reliable deep-link scroll & focus when #check-diagnostics or ?check_host= is present.
  useEffect(() => {
    const parsed = parseCheckDiagnosticsParams(location.search);
    if (location.hash === '#check-diagnostics' || parsed.hasTarget) {
      const node = sectionRef.current;
      if (node) {
        if (typeof node.scrollIntoView === 'function') {
          node.scrollIntoView({ behavior: 'smooth', block: 'start' });
        }
        if (typeof node.focus === 'function') {
          node.focus({ preventScroll: true });
        }
      }
    }
  }, [location.hash, location.search]);

  // Scroll live check test result card into view whenever a test finishes.
  useEffect(() => {
    if (testRunSeq > 0 && typeof testResultRef.current?.scrollIntoView === 'function') {
      testResultRef.current.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
    }
  }, [testRunSeq]);

  const debouncedHostSearch = useDebouncedValue(hostInput.trim(), 200);
  const debouncedServiceSearch = useDebouncedValue(serviceInput.trim(), 200);

  const { data: hostOptions = [], isFetching: hostsFetching } = useQuery({
    queryKey: [...queryKeys.hosts, 'check-diag-suggest', debouncedHostSearch],
    queryFn: async () => {
      try {
        const res = await api.hostsPage({
          q: debouncedHostSearch || undefined,
          limit: 20,
        });
        return res.items.map((h) => h.name);
      } catch {
        return [];
      }
    },
    enabled: hostSearchActive || debouncedHostSearch.length > 0,
    staleTime: 10_000,
    retry: false,
  });

  const { data: serviceOptions = [], isFetching: servicesFetching } = useQuery({
    queryKey: [
      ...queryKeys.services,
      'check-diag-suggest',
      debouncedHostSearch,
      debouncedServiceSearch,
    ],
    queryFn: async () => {
      try {
        const res = await api.servicesPage({
          host: debouncedHostSearch,
          q: debouncedServiceSearch || undefined,
          limit: 20,
        });
        return res.items.map((s) => s.description);
      } catch {
        return [];
      }
    },
    enabled: targetType === 'service' && debouncedHostSearch.length > 0,
    staleTime: 10_000,
    retry: false,
  });

  const handleSelectTargetType = (nextType: ObjectType) => {
    setTargetType(nextType);
    if (nextType === 'host') {
      setServiceDesc('');
      setServiceInput('');
    }
  };

  const handleInspect = async (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    setInspectNotice(null);
    resetArgvCopy();

    const effectiveOverride = allowOverride ? commandOverride.trim() : '';
    const built = buildCheckInspectPayload({
      targetType,
      hostName: hostInput,
      serviceDesc: serviceInput,
      commandOverride,
      allowOverride,
    });
    if (!built.ok) {
      setInspectNotice({ kind: 'error', message: built.error });
      return;
    }

    setInspectBusy(true);
    try {
      const res = await api.inspectCheck(built.payload);
      setInspectResult(res);
      setLastInspectedOverride(effectiveOverride);
    } catch (err) {
      setInspectNotice({
        kind: 'error',
        message: errorText(err, phrase('Check inspection failed')),
      });
    } finally {
      setInspectBusy(false);
    }
  };

  const handleRunLiveTest = async (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    if (!isAdmin) return;
    setTestNotice(null);

    const built = buildCheckTestPayload({
      targetType,
      hostName: hostInput,
      serviceDesc: serviceInput,
      commandOverride,
      allowOverride,
      timeoutSec,
    });
    if (!built.ok) {
      setTestNotice({ kind: 'error', message: built.error });
      return;
    }

    setTestBusy(true);
    if (built.payload.timeout_sec !== undefined) {
      setTimeoutSec(String(built.payload.timeout_sec));
    }
    try {
      const res = await api.testCheck(built.payload);
      setTestResult(res);
      setLongOutputOpen(false);
      setTestRunSeq((n) => n + 1);
    } catch (err) {
      setTestResult(null);
      setTestNotice({
        kind: 'error',
        message: errorText(err, phrase('Live check test failed')),
      });
    } finally {
      setTestBusy(false);
    }
  };

  const currentHostTrimmed = hostInput.trim();
  const currentServiceTrimmed = targetType === 'service' ? serviceInput.trim() : '';
  const currentOverrideTrimmed = allowOverride ? commandOverride.trim() : '';

  const inspectMatchesCurrentTarget =
    inspectResult !== null &&
    inspectResult.host_name === currentHostTrimmed &&
    (inspectResult.service_desc ?? '') === currentServiceTrimmed &&
    lastInspectedOverride === currentOverrideTrimmed;

  const isBuiltinBlocked = inspectMatchesCurrentTarget && !inspectResult.can_test_builtin;
  const isBPRuleTarget = inspectMatchesCurrentTarget && inspectResult.command_name === 'bp_rule';
  const blockedReason = isBuiltinBlocked
    ? inspectResult.command_name === ''
      ? t('Target has no check command configured.')
      : isBPRuleTarget
        ? t(
            'Evaluated by the Business Process (BP) rule engine rather than a check plugin. Use the BP Rule section on the object detail page to preview evaluation.',
          )
        : t(
            'External OS binaries cannot be executed via the web tester. Only built-in builtin://check_* plugins are supported.',
          )
    : undefined;

  const resolvedShellPreview = useMemo(() => {
    if (!inspectResult) return '';
    const formatted = formatArgvShellPreview(inspectResult.resolved_argv_redacted);
    return formatted || inspectResult.command_line_redacted;
  }, [inspectResult]);

  const testStateBadge = useMemo(
    () =>
      testResult
        ? getCheckExitStateBadge(
            testResult.exit_code,
            testResult.state,
            testResult.blocked_by_policy,
          )
        : null,
    [testResult],
  );

  const longOutputLines = useMemo(() => {
    if (!testResult?.long_output.trim()) return 0;
    return testResult.long_output.split(/\r?\n/).length;
  }, [testResult]);

  return (
    <section
      id="check-diagnostics"
      ref={sectionRef}
      tabIndex={-1}
      data-testid="check-diagnostics-section"
      className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-5 scroll-mt-6 focus:outline-none focus-visible:ring-2 focus-visible:ring-sky-500/60"
    >
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="flex items-start gap-2">
          <Terminal
            className="mt-0.5 h-4 w-4 shrink-0 text-sky-600 dark:text-sky-400"
            aria-hidden="true"
          />
          <div>
            <h2 className="text-base font-semibold">
              {t('Live Check & Plugin Diagnostics Workbench')}
            </h2>
            <p className="text-xs text-slate-600 dark:text-slate-400">
              {t(
                'Inspect effective check commands, macro provenance, and safely run one-shot built-in probes without mutating live state.',
              )}
            </p>
          </div>
        </div>
        <span className="font-mono text-[11px] text-slate-600 dark:text-slate-400">
          POST /api/v1/checks/inspect
        </span>
      </div>

      {/* Part A: Check Inspector (viewer, operator, admin) */}
      <form
        noValidate
        onSubmit={(e) => {
          void handleInspect(e);
        }}
        className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-950/60 p-4 space-y-4"
      >
        <div className="grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-6 items-end">
          <div>
            <span className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
              {t('Target Type')}
            </span>
            <div
              role="group"
              aria-label={t('Check target type')}
              className="inline-flex w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 p-0.5"
            >
              <button
                type="button"
                aria-pressed={targetType === 'host'}
                onClick={() => handleSelectTargetType('host')}
                className={`flex-1 rounded-md px-2.5 py-1.5 text-xs font-semibold transition-colors ${
                  targetType === 'host'
                    ? 'bg-sky-700 text-white'
                    : 'text-slate-700 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800'
                }`}
              >
                {t('Host')}
              </button>
              <button
                type="button"
                aria-pressed={targetType === 'service'}
                onClick={() => handleSelectTargetType('service')}
                className={`flex-1 rounded-md px-2.5 py-1.5 text-xs font-semibold transition-colors ${
                  targetType === 'service'
                    ? 'bg-sky-700 text-white'
                    : 'text-slate-700 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800'
                }`}
              >
                {t('Service')}
              </button>
            </div>
          </div>

          <div
            className={targetType === 'service' ? 'xl:col-span-2' : 'xl:col-span-3'}
            onFocusCapture={() => setHostSearchActive(true)}
          >
            <label
              htmlFor="check-diag-host"
              className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
            >
              {t('Check Host')}
            </label>
            <FilterCombobox
              id="check-diag-host"
              label={t('Check Host')}
              placeholder={t('Select or enter host name…')}
              value={hostName}
              options={hostOptions}
              loading={hostsFetching}
              className="w-full"
              onChange={(next) => {
                setHostName(next);
                setHostInput(next);
                if (next !== hostName) {
                  setServiceDesc('');
                  setServiceInput('');
                }
              }}
              onInputChange={(text) => {
                setHostInput(text);
              }}
            />
          </div>

          {targetType === 'service' && (
            <div className="xl:col-span-2">
              <label
                htmlFor="check-diag-service"
                className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
              >
                {t('Check Service')}
              </label>
              <FilterCombobox
                id="check-diag-service"
                label={t('Check Service')}
                placeholder={t('Select or enter service description…')}
                value={serviceDesc}
                options={serviceOptions}
                loading={servicesFetching}
                disabled={currentHostTrimmed.length === 0}
                className="w-full"
                onChange={(next) => {
                  setServiceDesc(next);
                  setServiceInput(next);
                }}
                onInputChange={(text) => {
                  setServiceInput(text);
                }}
              />
            </div>
          )}

          <div
            className={
              targetType === 'service'
                ? 'md:col-span-2 xl:col-span-1 flex justify-end'
                : 'xl:col-span-2 flex justify-end'
            }
          >
            <button
              type="submit"
              disabled={inspectBusy}
              data-testid="check-inspect-submit"
              className="inline-flex items-center gap-1.5 rounded-lg bg-sky-700 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-800 disabled:cursor-not-allowed disabled:opacity-50"
            >
              <Search className="h-3.5 w-3.5" aria-hidden="true" />
              {inspectBusy ? t('Inspecting…') : t('Inspect Check')}
            </button>
          </div>
        </div>

        {allowOverride && (
          <div>
            <label
              htmlFor="check-diag-override"
              className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
            >
              {t('Command Override (optional)')}
            </label>
            <input
              id="check-diag-override"
              value={commandOverride}
              onChange={(e) => setCommandOverride(e.target.value)}
              placeholder="check_http!-p 443 -S"
              autoComplete="off"
              className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-2 font-mono text-xs focus:border-sky-500 focus:outline-none"
            />
          </div>
        )}
      </form>

      <ToastBanner notice={inspectNotice} onDismiss={() => setInspectNotice(null)} />

      {/* Inspect Check Result View */}
      {inspectResult && (
        <div data-testid="check-inspect-result" className="space-y-4">
          <div className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50/60 dark:bg-slate-950/50 p-4 space-y-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-2">
                <Activity
                  className="h-4 w-4 shrink-0 text-sky-600 dark:text-sky-400"
                  aria-hidden="true"
                />
                <span className="text-xs font-semibold text-slate-900 dark:text-slate-100">
                  {t('Effective Command')}
                </span>
                {inspectResult.command_name ? (
                  <span
                    data-testid="check-command-name"
                    className="rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 py-0.5 font-mono text-xs font-semibold text-slate-900 dark:text-slate-100"
                  >
                    {inspectResult.command_name}
                  </span>
                ) : (
                  <span className="rounded-md border border-slate-300 dark:border-slate-700 bg-slate-100 dark:bg-slate-800 px-2 py-0.5 text-xs text-slate-600 dark:text-slate-400">
                    {t('No check command configured')}
                  </span>
                )}

                {inspectResult.is_builtin ? (
                  <span
                    data-testid="check-builtin-badge"
                    className="inline-flex items-center gap-1 rounded-md border border-emerald-500/40 bg-emerald-500/15 px-2 py-0.5 font-mono text-[11px] font-semibold text-emerald-800 dark:text-emerald-300"
                  >
                    <Zap className="h-3 w-3" aria-hidden="true" />
                    {inspectResult.builtin_plugin
                      ? t('Built-in: {plugin}', { plugin: inspectResult.builtin_plugin })
                      : t('Built-in Plugin')}
                  </span>
                ) : inspectResult.command_name === 'bp_rule' ? (
                  <span
                    data-testid="check-bprule-badge"
                    className="inline-flex items-center gap-1 rounded-md border border-indigo-500/40 bg-indigo-500/15 px-2 py-0.5 text-[11px] font-semibold text-indigo-900 dark:text-indigo-300"
                  >
                    {t('BP Rule Engine')}
                  </span>
                ) : inspectResult.command_name ? (
                  <span
                    data-testid="check-external-badge"
                    className="inline-flex items-center gap-1 rounded-md border border-amber-500/45 bg-amber-500/15 px-2 py-0.5 text-[11px] font-semibold text-amber-900 dark:text-amber-300"
                  >
                    {t('External Plugin')}
                  </span>
                ) : null}
              </div>

              <span className="rounded bg-white/80 dark:bg-slate-900/80 px-2 py-0.5 font-mono text-[11px] border border-slate-200 dark:border-slate-800 text-slate-700 dark:text-slate-300">
                {inspectResult.host_name}
                {inspectResult.service_desc ? ` / ${inspectResult.service_desc}` : ''}
              </span>
            </div>

            {/* Redacted resolved_argv code block with 1-click Copy */}
            <div className="space-y-1.5">
              <div className="flex items-center justify-between gap-2">
                <span className="text-[11px] font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
                  {t('Resolved Command (Redacted)')}
                </span>
                <button
                  type="button"
                  data-testid="check-copy-argv"
                  disabled={!resolvedShellPreview}
                  onClick={() => {
                    void copyArgv(resolvedShellPreview);
                  }}
                  className="inline-flex items-center gap-1 rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 py-1 text-[11px] font-medium text-slate-700 dark:text-slate-200 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-40"
                >
                  {argvCopied ? (
                    <>
                      <Check className="h-3 w-3 text-emerald-600 dark:text-emerald-400" aria-hidden="true" />
                      {t('Copied')}
                    </>
                  ) : (
                    <>
                      <Copy className="h-3 w-3" aria-hidden="true" />
                      {t('Copy')}
                    </>
                  )}
                </button>
              </div>
              <pre
                data-testid="check-resolved-argv"
                className="overflow-x-auto rounded-lg border border-slate-200 dark:border-slate-800 bg-slate-900 text-slate-100 px-3 py-2.5 font-mono text-xs leading-relaxed whitespace-pre-wrap break-all"
              >
                {resolvedShellPreview || '—'}
              </pre>
              {inspectResult.command_line_redacted &&
                inspectResult.command_line_redacted !== resolvedShellPreview && (
                  <div className="text-[11px] text-slate-600 dark:text-slate-400 break-all">
                    <span className="font-medium">{t('Command Template:')}</span>{' '}
                    <code className="font-mono text-slate-700 dark:text-slate-300">
                      {inspectResult.command_line_redacted}
                    </code>
                  </div>
                )}
              {argvCopyError && (
                <p role="alert" className="text-[11px] text-rose-700 dark:text-rose-400">
                  {argvCopyError}
                </p>
              )}
            </div>

            {/* Scheduling Metadata Pills */}
            <div
              data-testid="check-scheduling-meta"
              className="flex flex-wrap items-center gap-1.5 text-[11px]"
            >
              <span className="rounded-md border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 py-0.5 text-slate-700 dark:text-slate-300">
                <span className="text-slate-500 dark:text-slate-400">{t('Interval')}:</span>{' '}
                <strong className="font-mono">{inspectResult.check_interval || '—'}</strong>
              </span>
              <span className="rounded-md border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 py-0.5 text-slate-700 dark:text-slate-300">
                <span className="text-slate-500 dark:text-slate-400">{t('Retry Interval')}:</span>{' '}
                <strong className="font-mono">{inspectResult.retry_interval || '—'}</strong>
              </span>
              <span className="rounded-md border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 py-0.5 text-slate-700 dark:text-slate-300">
                <span className="text-slate-500 dark:text-slate-400">{t('Max Attempts')}:</span>{' '}
                <strong className="font-mono">{inspectResult.max_check_attempts}</strong>
              </span>
              <span className="rounded-md border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 py-0.5 text-slate-700 dark:text-slate-300">
                <span className="text-slate-500 dark:text-slate-400">{t('Period')}:</span>{' '}
                <strong className="font-mono">{inspectResult.check_period || '—'}</strong>
              </span>
              <span className="rounded-md border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 py-0.5 text-slate-700 dark:text-slate-300">
                <span className="text-slate-500 dark:text-slate-400">{t('Poller Tag')}:</span>{' '}
                <strong className="font-mono">{inspectResult.poller_tag || '—'}</strong>
              </span>
              <span className="rounded-md border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 py-0.5 text-slate-700 dark:text-slate-300">
                <span className="text-slate-500 dark:text-slate-400">{t('Realm')}:</span>{' '}
                <strong className="font-mono">{inspectResult.realm || '—'}</strong>
              </span>
              <span
                className={`rounded-md border px-2 py-0.5 font-medium ${
                  inspectResult.active_checks_enabled
                    ? 'border-emerald-500/35 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300'
                    : 'border-slate-300 dark:border-slate-700 bg-slate-100 dark:bg-slate-800 text-slate-600 dark:text-slate-400'
                }`}
              >
                {t('Active Checks')}:{' '}
                {inspectResult.active_checks_enabled ? t('Enabled') : t('Disabled')}
              </span>
              <span
                className={`rounded-md border px-2 py-0.5 font-medium ${
                  inspectResult.passive_checks_enabled
                    ? 'border-sky-500/35 bg-sky-500/10 text-sky-800 dark:text-sky-300'
                    : 'border-slate-300 dark:border-slate-700 bg-slate-100 dark:bg-slate-800 text-slate-600 dark:text-slate-400'
                }`}
              >
                {t('Passive Checks')}:{' '}
                {inspectResult.passive_checks_enabled ? t('Enabled') : t('Disabled')}
              </span>
            </div>
          </div>

          {/* Macro Provenance Table */}
          <div className="space-y-2">
            <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
              {t('Macro Provenance ({count})', { count: inspectResult.macros.length })}
            </h3>
            <div
              tabIndex={0}
              data-testid="check-macro-table"
              className="overflow-x-auto rounded-xl border border-slate-200 dark:border-slate-800"
            >
              <DataTable
                items={inspectResult.macros}
                rowKey={(m, idx) => `${m.token}-${m.source}-${idx}`}
                empty={t('No macros referenced in this command.')}
                columns={[
                  {
                    label: t('Macro Token'),
                    card: 'title',
                    cell: (m) => (
                      <code className="font-mono font-semibold text-sky-700 dark:text-sky-400">
                        {m.token}
                      </code>
                    ),
                  },
                  {
                    label: t('Source'),
                    cell: (m) => (
                      <span className="inline-flex flex-wrap items-center gap-1.5">
                        <span className="rounded border border-slate-300 dark:border-slate-700 bg-slate-100 dark:bg-slate-800 px-1.5 py-0.5 text-[11px] font-medium text-slate-800 dark:text-slate-200">
                          {show(describeMacroSource(m.source))}
                        </span>
                        <code className="font-mono text-[10px] text-slate-500 dark:text-slate-400">
                          {m.source}
                        </code>
                      </span>
                    ),
                  },
                  {
                    label: t('Resolved Value'),
                    cell: (m) => (
                      <div className="flex flex-wrap items-center gap-1.5">
                        {m.redacted && (
                          <span
                            data-testid="macro-redacted-badge"
                            className="inline-flex items-center gap-1 rounded border border-amber-500/45 bg-amber-500/15 px-1.5 py-0.5 text-[10px] font-semibold text-amber-900 dark:text-amber-300"
                          >
                            <Lock className="h-3 w-3" aria-hidden="true" />
                            {t('Redacted')}
                          </span>
                        )}
                        <code className="font-mono text-xs text-slate-800 dark:text-slate-200 break-all">
                          {m.value || '—'}
                        </code>
                      </div>
                    ),
                  },
                ]}
              />
            </div>
          </div>
        </div>
      )}

      {/* Part B: Live One-Shot Built-in Check Tester (Admin only) */}
      <div
        data-testid="live-check-tester-panel"
        className="border-t border-slate-200 dark:border-slate-800 pt-5 space-y-4"
      >
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <Play className="h-4 w-4 text-emerald-600 dark:text-emerald-400" aria-hidden="true" />
            <div>
              <h3 className="text-sm font-semibold">{t('Live One-Shot Built-in Check Tester')}</h3>
              <p className="text-xs text-slate-600 dark:text-slate-400">
                {t(
                  'Execute a non-mutating built-in probe (builtin://check_*) with secret redaction and Nagios perfdata threshold evaluation.',
                )}
              </p>
            </div>
          </div>
          <span className="font-mono text-[11px] text-slate-600 dark:text-slate-400">
            POST /api/v1/admin/checks/test
          </span>
        </div>

        {!isAdmin ? (
          <div
            data-testid="check-test-readonly-notice"
            className="flex flex-wrap items-center gap-2 rounded-xl border border-amber-500/35 bg-amber-500/10 px-4 py-3 text-xs text-amber-900 dark:text-amber-200"
          >
            <ShieldAlert
              className="h-4 w-4 shrink-0 text-amber-600 dark:text-amber-400"
              aria-hidden="true"
            />
            <span>
              {t(
                'Read-only ({role}): Admin role required to run live check tests. Check inspection and macro provenance remain available above.',
                { role: user.role },
              )}
            </span>
          </div>
        ) : (
          <>
            <form
              noValidate
              onSubmit={(e) => {
                void handleRunLiveTest(e);
              }}
              className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-950/60 p-4 space-y-3"
            >
              <div className="flex flex-wrap items-end justify-between gap-4">
                <div className="w-40">
                  <label
                    htmlFor="check-diag-timeout"
                    className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
                  >
                    {t('Timeout (1–15s)')}
                  </label>
                  <input
                    id="check-diag-timeout"
                    type="number"
                    min={MIN_CHECK_TEST_TIMEOUT_SEC}
                    max={MAX_CHECK_TEST_TIMEOUT_SEC}
                    value={timeoutSec}
                    onChange={(e) => setTimeoutSec(e.target.value)}
                    placeholder={String(DEFAULT_CHECK_TEST_TIMEOUT_SEC)}
                    className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-2 font-mono text-xs focus:border-sky-500 focus:outline-none"
                  />
                </div>

                <div className="flex-1 min-w-[14rem] text-xs text-slate-600 dark:text-slate-400">
                  {t(
                    'Runs a one-shot built-in probe without modifying live state, history, perfdata, or notifications.',
                  )}
                </div>

                <button
                  type="submit"
                  disabled={testBusy || isBuiltinBlocked}
                  title={blockedReason}
                  aria-describedby={isBuiltinBlocked ? 'check-test-blocked-note' : undefined}
                  data-testid="check-test-submit"
                  className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-700 px-4 py-2 text-xs font-semibold text-white hover:bg-emerald-800 disabled:cursor-not-allowed disabled:opacity-50"
                >
                  <Play className="h-3.5 w-3.5" aria-hidden="true" />
                  {testBusy ? t('Running Probe…') : t('Run Live Test Check')}
                </button>
              </div>

              {isBuiltinBlocked && blockedReason && (
                <div
                  id="check-test-blocked-note"
                  data-testid="check-test-blocked-notice"
                  className="flex items-start gap-2 rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-900 dark:text-amber-200"
                >
                  <AlertTriangle
                    className="mt-0.5 h-3.5 w-3.5 shrink-0 text-amber-600 dark:text-amber-400"
                    aria-hidden="true"
                  />
                  <span>{blockedReason}</span>
                </div>
              )}
            </form>

            <ToastBanner notice={testNotice} onDismiss={() => setTestNotice(null)} />

            {testResult && testStateBadge && (
              <div
                ref={testResultRef}
                data-testid="check-test-result"
                role="status"
                className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-950/60 p-4 space-y-4 text-xs"
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex flex-wrap items-center gap-2">
                    <span
                      data-testid="check-test-state-badge"
                      className={`inline-flex items-center rounded-md border px-2 py-0.5 font-mono text-[11px] font-bold ${testStateBadge.classes}`}
                    >
                      {testStateBadge.label}
                    </span>
                    <span
                      data-testid="check-test-exit-code"
                      className="rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 py-0.5 font-mono text-[11px] font-semibold text-slate-700 dark:text-slate-300"
                    >
                      {t('Exit {code}', { code: testResult.exit_code })}
                    </span>
                    {testResult.command_name && (
                      <span className="rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 py-0.5 font-mono text-[11px] text-slate-700 dark:text-slate-300">
                        {testResult.command_name}
                      </span>
                    )}
                    {testResult.builtin_plugin && (
                      <span className="rounded-md border border-sky-500/40 bg-sky-500/10 px-2 py-0.5 font-mono text-[11px] font-semibold text-sky-900 dark:text-sky-200">
                        {testResult.builtin_plugin}
                      </span>
                    )}
                  </div>

                  <span
                    data-testid="check-test-duration"
                    className="font-mono text-[11px] font-semibold tabular-nums text-slate-700 dark:text-slate-300"
                  >
                    {t('Duration: {value}', { value: formatLatencyMs(testResult.duration_ms) })}
                  </span>
                </div>

                {testResult.blocked_by_policy && (
                  <div
                    data-testid="check-test-policy-blocked-notice"
                    className="flex items-start gap-2 rounded-lg border border-amber-500/45 bg-amber-500/10 px-3 py-2.5 text-xs text-amber-900 dark:text-amber-200"
                  >
                    <ShieldAlert
                      className="mt-0.5 h-4 w-4 shrink-0 text-amber-600 dark:text-amber-400"
                      aria-hidden="true"
                    />
                    <div className="space-y-0.5">
                      <p className="font-semibold">{t('Blocked by Network Guard Policy')}</p>
                      <p>
                        {t(
                          'This target was blocked by the server SSRF network guard policy rather than failing a live probe. To allow private or loopback targets in this tester, configure FUSHINBAN_DISCOVERY_ALLOWED_CIDRS.',
                        )}
                      </p>
                    </div>
                  </div>
                )}

                {/* Redacted Plugin Output */}
                <div className="space-y-1">
                  <span className="text-[11px] font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
                    {t('Output')}
                  </span>
                  <div
                    data-testid="check-test-output"
                    className="rounded-lg border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 px-3 py-2 font-mono text-xs text-slate-900 dark:text-slate-100 break-words"
                  >
                    {testResult.output || '—'}
                  </div>
                </div>

                {/* Collapsible Long Output */}
                {longOutputLines > 0 && (
                  <div className="space-y-1.5">
                    <button
                      type="button"
                      aria-expanded={longOutputOpen}
                      data-testid="check-test-long-output-toggle"
                      onClick={() => setLongOutputOpen((prev) => !prev)}
                      className="inline-flex items-center gap-1 text-xs font-medium text-sky-700 dark:text-sky-400 hover:underline"
                    >
                      {longOutputOpen ? (
                        <ChevronDown className="h-3.5 w-3.5" aria-hidden="true" />
                      ) : (
                        <ChevronRight className="h-3.5 w-3.5" aria-hidden="true" />
                      )}
                      {t('Long Output ({lines} lines)', { lines: longOutputLines })}
                    </button>
                    {longOutputOpen && (
                      <pre
                        data-testid="check-test-long-output"
                        className="overflow-x-auto rounded-lg border border-slate-200 dark:border-slate-800 bg-slate-900 text-slate-100 px-3 py-2.5 font-mono text-[11px] leading-relaxed whitespace-pre-wrap break-words"
                      >
                        {testResult.long_output}
                      </pre>
                    )}
                  </div>
                )}

                {/* Perfdata & Threshold Evaluation Table */}
                <div className="space-y-2">
                  <h4 className="text-[11px] font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
                    {t('Perfdata & Threshold Evaluation ({count})', {
                      count: testResult.perfdata.length,
                    })}
                  </h4>
                  <div
                    tabIndex={0}
                    data-testid="check-test-perfdata-table"
                    className="overflow-x-auto rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900"
                  >
                    <DataTable
                      items={testResult.perfdata}
                      rowKey={(metric, idx) => `${metric.label}-${idx}`}
                      empty={t('No performance data returned by this check.')}
                      columns={[
                        {
                          label: t('Metric'),
                          card: 'title',
                          cell: (m) => (
                            <span className="font-mono font-semibold text-slate-900 dark:text-slate-100">
                              {m.label}
                            </span>
                          ),
                        },
                        {
                          label: t('Value'),
                          align: 'right',
                          cell: (m) => (
                            <span className="font-mono tabular-nums font-semibold text-slate-900 dark:text-slate-100">
                              {formatPerfdataValue(m.value, m.uom)}
                            </span>
                          ),
                        },
                        {
                          label: t('Warn'),
                          align: 'right',
                          cell: (m) => (
                            <span className="font-mono tabular-nums text-amber-800 dark:text-amber-300">
                              {formatPerfdataValue(m.warn, m.uom)}
                            </span>
                          ),
                        },
                        {
                          label: t('Crit'),
                          align: 'right',
                          cell: (m) => (
                            <span className="font-mono tabular-nums text-rose-800 dark:text-rose-300">
                              {formatPerfdataValue(m.crit, m.uom)}
                            </span>
                          ),
                        },
                        {
                          label: t('Min / Max'),
                          align: 'right',
                          cell: (m) => (
                            <span className="font-mono tabular-nums text-slate-600 dark:text-slate-400">
                              {formatPerfdataMinMax(m.min, m.max, m.uom)}
                            </span>
                          ),
                        },
                        {
                          label: t('Status'),
                          align: 'right',
                          cell: (m) => {
                            const badge = getPerfdataStatusBadge(m.status);
                            return (
                              <span
                                className={`inline-flex items-center rounded border px-1.5 py-0.5 font-mono text-[10px] font-bold ${badge.classes}`}
                              >
                                {badge.label}
                              </span>
                            );
                          },
                        },
                      ]}
                    />
                  </div>
                </div>
              </div>
            )}
          </>
        )}
      </div>
    </section>
  );
};
