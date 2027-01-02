// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useRef, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useLocation } from 'react-router-dom';
import {
  AlertTriangle,
  ArrowUpRight,
  Ban,
  BellRing,
  CheckCircle2,
  Clock,
  Play,
  Send,
  ShieldAlert,
  XCircle,
} from 'lucide-react';
import { ApiError, api, errorText } from '../../api/client';
import { queryKeys } from '../../api/queryKeys';
import type {
  AuthUser,
  NotificationSimulationResult,
  NotificationTestRequest,
  NotificationTestResponse,
  ObjectType,
  SimulatedContactRoute,
} from '../../api/types';
import { useDebouncedValue } from '../../hooks/useDebouncedValue';
import { phrase, show, t } from '../../i18n/i18n';
import { toLocalDateTimeInput } from '../../utils/commandBuilder';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import { DataTable } from '../DataTable';
import { ToastBanner, type ToastNotice } from '../ToastBanner';
import { formatLatencyMs } from '../topology/daemonTelemetryPure';
import {
  MAX_SIM_PROBLEM_DURATION_MIN,
  SIM_NOTIFICATION_TYPES,
  TEST_NOTIFICATION_CHANNELS,
  buildSimulatePayload,
  buildTestNotificationPayload,
  coerceStateForTarget,
  defaultStateForTarget,
  describeContactSuppressionReason,
  describeObjectSuppressionReason,
  parseNotifySimulatorParams,
  statesForTarget,
  summarizeSimulationContacts,
  type SuppressionTone,
} from './notifyDiagPure';

function suppressionBadgeClasses(tone: SuppressionTone): string {
  switch (tone) {
    case 'rose':
      return 'border-rose-500/40 bg-rose-500/10 text-rose-900 dark:text-rose-200';
    case 'violet':
      return 'border-violet-500/40 bg-violet-500/10 text-violet-900 dark:text-violet-200';
    case 'amber':
      return 'border-amber-500/40 bg-amber-500/15 text-amber-900 dark:text-amber-200';
    case 'slate':
      return 'border-slate-300 dark:border-slate-700 bg-slate-100 dark:bg-slate-800/80 text-slate-800 dark:text-slate-200';
  }
}

export const NotificationDiagnosticsSection: React.FC<{ user: AuthUser }> = ({ user }) => {
  const location = useLocation();
  const [dateFormat] = useDateFormat();
  const sectionRef = useRef<HTMLElement | null>(null);
  const hostInputRef = useRef<HTMLInputElement | null>(null);
  const liveTestPanelRef = useRef<HTMLDivElement | null>(null);
  const testResultRef = useRef<HTMLDivElement | null>(null);
  const pendingScrollTestResultRef = useRef(false);
  const isAdmin = user.role === 'admin';

  const initialParams = useMemo(() => parseNotifySimulatorParams(location.search), [location.search]);

  const [targetType, setTargetType] = useState<ObjectType>(initialParams.targetType);
  const [hostName, setHostName] = useState(initialParams.host);
  const [serviceDesc, setServiceDesc] = useState(initialParams.service);
  const [simState, setSimState] = useState(() => defaultStateForTarget(initialParams.targetType));
  const [notifType, setNotifType] = useState<string>('PROBLEM');
  const [notifNumber, setNotifNumber] = useState('1');
  const [problemDurationMin, setProblemDurationMin] = useState('');
  const [atTime, setAtTime] = useState('');

  const [simBusy, setSimBusy] = useState(false);
  const [simNotice, setSimNotice] = useState<ToastNotice | null>(null);
  const [simResult, setSimResult] = useState<NotificationSimulationResult | null>(null);

  const [testContact, setTestContact] = useState('');
  const [testChannel, setTestChannel] = useState('');
  const [testMessage, setTestMessage] = useState('');
  const [testBusy, setTestBusy] = useState(false);
  const [testingRowContact, setTestingRowContact] = useState<string | null>(null);
  const [testNotice, setTestNotice] = useState<ToastNotice | null>(null);
  const [testResult, setTestResult] = useState<NotificationTestResponse | null>(null);

  // Sync deep-link query parameters (?host=...&service=...#notify-diagnostics) when navigated from detail pages.
  useEffect(() => {
    const parsed = parseNotifySimulatorParams(location.search);
    if (parsed.hasTarget) {
      setTargetType(parsed.targetType);
      setHostName(parsed.host);
      setServiceDesc(parsed.service);
      setSimState(defaultStateForTarget(parsed.targetType));
    }
  }, [location.search]);

  useEffect(() => {
    const isDeepLink =
      location.hash === '#notify-diagnostics' || parseNotifySimulatorParams(location.search).hasTarget;
    if (!isDeepLink) return;

    let cancelled = false;
    let raf1 = 0;
    let raf2 = 0;

    const scrollToSection = (focusHost: boolean) => {
      if (cancelled) return;
      if (typeof sectionRef.current?.scrollIntoView === 'function') {
        sectionRef.current.scrollIntoView({ behavior: 'smooth', block: 'start' });
      }
      if (focusHost && typeof hostInputRef.current?.focus === 'function') {
        hostInputRef.current.focus({ preventScroll: true });
      }
    };

    const cancelFollowUp = () => {
      cancelled = true;
    };

    window.addEventListener('wheel', cancelFollowUp, { passive: true, once: true });
    window.addEventListener('touchstart', cancelFollowUp, { passive: true, once: true });

    raf1 = window.requestAnimationFrame(() => {
      scrollToSection(true);
    });
    // Upper sections on OperationsPage (ContactDowntimes, RetentionMaintenance) expand
    // asynchronously after their React Query fetches resolve; re-align once layout settles.
    const t1 = window.setTimeout(() => {
      raf2 = window.requestAnimationFrame(() => {
        scrollToSection(false);
      });
    }, 250);

    return () => {
      cancelled = true;
      window.cancelAnimationFrame(raf1);
      window.cancelAnimationFrame(raf2);
      window.clearTimeout(t1);
      window.removeEventListener('wheel', cancelFollowUp);
      window.removeEventListener('touchstart', cancelFollowUp);
    };
  }, [location.hash, location.search]);

  useEffect(() => {
    if (!pendingScrollTestResultRef.current || (!testResult && !testNotice)) return;
    pendingScrollTestResultRef.current = false;
    const raf = window.requestAnimationFrame(() => {
      const target = testResultRef.current ?? liveTestPanelRef.current;
      if (typeof target?.scrollIntoView === 'function') {
        target.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
      }
    });
    return () => {
      window.cancelAnimationFrame(raf);
    };
  }, [testResult, testNotice]);

  const debouncedHost = useDebouncedValue(hostName.trim(), 200);
  const debouncedService = useDebouncedValue(serviceDesc.trim(), 200);

  const { data: hostSuggestions = [] } = useQuery({
    queryKey: [...queryKeys.hosts, 'notify-sim-suggest', debouncedHost],
    queryFn: async () => {
      try {
        const res = await api.hostsPage({ q: debouncedHost, limit: 20 });
        return res.items.map((h) => h.name);
      } catch {
        return [];
      }
    },
    enabled: debouncedHost.length > 0,
    staleTime: 10_000,
    retry: false,
  });

  const { data: serviceSuggestions = [] } = useQuery({
    queryKey: [...queryKeys.services, 'notify-sim-suggest', debouncedHost, debouncedService],
    queryFn: async () => {
      try {
        const res = await api.servicesPage({
          host: debouncedHost,
          q: debouncedService || undefined,
          limit: 20,
        });
        return res.items.map((s) => s.description);
      } catch {
        return [];
      }
    },
    enabled: targetType === 'service' && debouncedHost.length > 0,
    staleTime: 10_000,
    retry: false,
  });

  const { data: contactSuggestions = [] } = useQuery({
    queryKey: queryKeys.configContacts,
    queryFn: async () => {
      try {
        return await api.getConfigContacts();
      } catch (err) {
        if (err instanceof ApiError && (err.status === 404 || err.status === 405)) {
          return [];
        }
        throw err;
      }
    },
    enabled: isAdmin,
  });

  const availableStates = statesForTarget(targetType);

  const handleSelectTargetType = (nextType: ObjectType) => {
    setTargetType(nextType);
    setSimState((prev) => coerceStateForTarget(nextType, prev));
    if (nextType === 'host') {
      setServiceDesc('');
    }
  };

  const handleSimulate = async (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    setSimNotice(null);

    const built = buildSimulatePayload({
      targetType,
      hostName,
      serviceDesc,
      state: simState,
      notificationType: notifType,
      notificationNumber: notifNumber,
      problemDurationMin,
      atTime,
    });
    if (!built.ok) {
      setSimNotice({ kind: 'error', message: built.error });
      return;
    }

    setSimBusy(true);
    try {
      const res = await api.simulateNotifications(built.payload);
      setSimResult(res);
    } catch (err) {
      setSimNotice({
        kind: 'error',
        message: errorText(err, phrase('Notification routing simulation failed')),
      });
    } finally {
      setSimBusy(false);
    }
  };

  const dispatchTestAlert = async (
    payload: NotificationTestRequest,
    rowContact: string | null = null,
  ) => {
    if (!isAdmin) return;
    setTestNotice(null);
    setTestBusy(true);
    setTestingRowContact(rowContact);
    try {
      const res = await api.testNotification(payload);
      setTestResult(res);
    } catch (err) {
      setTestResult(null);
      setTestNotice({
        kind: 'error',
        message: errorText(err, phrase('Live test alert delivery failed')),
      });
    } finally {
      setTestBusy(false);
      setTestingRowContact(null);
    }
  };

  const handleTestSubmit = async (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    if (!isAdmin) return;
    const built = buildTestNotificationPayload({
      contactName: testContact,
      channel: testChannel,
      hostName: hostName.trim() || undefined,
      serviceDesc: targetType === 'service' ? serviceDesc.trim() || undefined : undefined,
      message: testMessage,
    });
    if (!built.ok) {
      setTestNotice({ kind: 'error', message: built.error });
      return;
    }
    await dispatchTestAlert(built.payload, null);
  };

  const handleRowSendTest = async (route: SimulatedContactRoute) => {
    if (!isAdmin || !simResult) return;
    pendingScrollTestResultRef.current = true;
    setTestContact(route.contact_name);
    const payload: NotificationTestRequest = {
      contact_name: route.contact_name,
      host_name: simResult.host_name,
    };
    if (simResult.service_desc) {
      payload.service_desc = simResult.service_desc;
    }
    const firstCmd = route.commands[0]?.trim();
    if (firstCmd) {
      payload.command_name = firstCmd;
    }
    const msgText = testMessage.trim();
    if (msgText) {
      payload.message = msgText;
    }
    await dispatchTestAlert(payload, route.contact_name);
  };

  const contactStats = useMemo(
    () => summarizeSimulationContacts(simResult?.contacts ?? []),
    [simResult],
  );

  return (
    <section
      id="notify-diagnostics"
      ref={sectionRef}
      data-testid="notify-diagnostics-section"
      className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-5 scroll-mt-6"
    >
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="flex items-start gap-2">
          <BellRing className="mt-0.5 h-4 w-4 shrink-0 text-sky-600 dark:text-sky-400" aria-hidden="true" />
          <div>
            <h2 className="text-base font-semibold">
              {t('Notification Routing Simulator & Live Delivery Diagnostics')}
            </h2>
            <p className="text-xs text-slate-600 dark:text-slate-400">
              {t('Dry-run suppression gates, escalations, timeperiods, and contact notification ways without mutating live state.')}
            </p>
          </div>
        </div>
        <span className="font-mono text-[11px] text-slate-600 dark:text-slate-400">
          POST /api/v1/notifications/simulate
        </span>
      </div>

      {/* Part A: Routing Simulator (viewer, operator, admin) */}
      <form
        onSubmit={(e) => {
          void handleSimulate(e);
        }}
        className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-950/60 p-4 space-y-4"
      >
        <div className="grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-6">
          <div>
            <span className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
              {t('Target Type')}
            </span>
            <div
              role="group"
              aria-label={t('Simulation target type')}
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

          <div className={targetType === 'service' ? 'xl:col-span-2' : 'xl:col-span-3'}>
            <label
              htmlFor="sim-host-name"
              className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
            >
              {t('Target Host')}
            </label>
            <input
              ref={hostInputRef}
              id="sim-host-name"
              list="sim-hosts-datalist"
              value={hostName}
              onChange={(e) => setHostName(e.target.value)}
              placeholder="web-01"
              autoComplete="off"
              className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-2 font-mono text-xs focus:border-sky-500 focus:outline-none"
            />
            <datalist id="sim-hosts-datalist">
              {hostSuggestions.map((h) => (
                <option key={h} value={h} />
              ))}
            </datalist>
          </div>

          {targetType === 'service' && (
            <div className="xl:col-span-2">
              <label
                htmlFor="sim-service-desc"
                className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
              >
                {t('Target Service')}
              </label>
              <input
                id="sim-service-desc"
                list="sim-services-datalist"
                value={serviceDesc}
                onChange={(e) => setServiceDesc(e.target.value)}
                placeholder={t('e.g. HTTP Latency')}
                autoComplete="off"
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-2 font-mono text-xs focus:border-sky-500 focus:outline-none"
              />
              <datalist id="sim-services-datalist">
                {serviceSuggestions.map((s) => (
                  <option key={s} value={s} />
                ))}
              </datalist>
            </div>
          )}

          <div>
            <label
              htmlFor="sim-state"
              className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
            >
              {t('Simulated State')}
            </label>
            <select
              id="sim-state"
              value={simState}
              onChange={(e) => setSimState(e.target.value)}
              className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-2 font-mono text-xs focus:border-sky-500 focus:outline-none"
            >
              {availableStates.map((st) => (
                <option key={st} value={st}>
                  {st}
                </option>
              ))}
            </select>
          </div>

          {targetType === 'host' && (
            <div>
              <label
                htmlFor="sim-notif-type"
                className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
              >
                {t('Notification Type')}
              </label>
              <select
                id="sim-notif-type"
                value={notifType}
                onChange={(e) => setNotifType(e.target.value)}
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-2 font-mono text-xs focus:border-sky-500 focus:outline-none"
              >
                {SIM_NOTIFICATION_TYPES.map((nt) => (
                  <option key={nt} value={nt}>
                    {nt}
                  </option>
                ))}
              </select>
            </div>
          )}
        </div>

        <div className="grid grid-cols-1 gap-4 md:grid-cols-3 xl:grid-cols-6 items-end">
          {targetType === 'service' && (
            <div>
              <label
                htmlFor="sim-notif-type"
                className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
              >
                {t('Notification Type')}
              </label>
              <select
                id="sim-notif-type"
                value={notifType}
                onChange={(e) => setNotifType(e.target.value)}
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-2 font-mono text-xs focus:border-sky-500 focus:outline-none"
              >
                {SIM_NOTIFICATION_TYPES.map((nt) => (
                  <option key={nt} value={nt}>
                    {nt}
                  </option>
                ))}
              </select>
            </div>
          )}

          <div>
            <label
              htmlFor="sim-notif-number"
              className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
            >
              {t('Notification # (Escalation)')}
            </label>
            <input
              id="sim-notif-number"
              type="number"
              min={1}
              value={notifNumber}
              onChange={(e) => setNotifNumber(e.target.value)}
              placeholder="1"
              className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-2 font-mono text-xs focus:border-sky-500 focus:outline-none"
            />
          </div>

          <div>
            <label
              htmlFor="sim-problem-duration"
              className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
            >
              {t('Problem Duration (min)')}
            </label>
            <input
              id="sim-problem-duration"
              type="number"
              min={0}
              max={MAX_SIM_PROBLEM_DURATION_MIN}
              step={1}
              value={problemDurationMin}
              onChange={(e) => setProblemDurationMin(e.target.value)}
              placeholder="0"
              className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-2 font-mono text-xs focus:border-sky-500 focus:outline-none"
            />
          </div>

          <div className={targetType === 'service' ? 'md:col-span-2 xl:col-span-2' : 'md:col-span-2 xl:col-span-3'}>
            <label
              htmlFor="sim-at-time"
              className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
            >
              {t('At Time (optional — test off-hours or contact downtime)')}
            </label>
            <div className="flex flex-wrap items-center gap-2">
              <input
                id="sim-at-time"
                type="datetime-local"
                value={atTime}
                onChange={(e) => setAtTime(e.target.value)}
                className="flex-1 min-w-[12rem] rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-2 font-mono text-xs focus:border-sky-500 focus:outline-none"
              />
              <button
                type="button"
                onClick={() => setAtTime(toLocalDateTimeInput(Date.now()))}
                className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-2 text-xs font-medium text-slate-700 dark:text-slate-200 hover:bg-slate-100 dark:hover:bg-slate-800"
              >
                <Clock className="h-3.5 w-3.5" aria-hidden="true" />
                {t('Now')}
              </button>
              {atTime && (
                <button
                  type="button"
                  onClick={() => setAtTime('')}
                  className="rounded-lg border border-slate-300 dark:border-slate-700 px-2.5 py-2 text-xs font-medium text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800"
                >
                  {t('Clear time')}
                </button>
              )}
            </div>
          </div>

          <div className="xl:col-span-1 flex justify-end">
            <button
              type="submit"
              disabled={simBusy}
              data-testid="sim-submit-btn"
              className="inline-flex items-center gap-1.5 rounded-lg bg-sky-700 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-800 disabled:cursor-not-allowed disabled:opacity-50"
            >
              <Play className="h-3.5 w-3.5" aria-hidden="true" />
              {simBusy ? t('Simulating…') : t('Simulate Routing')}
            </button>
          </div>
        </div>
      </form>

      <ToastBanner notice={simNotice} onDismiss={() => setSimNotice(null)} />

      {/* Simulation Result View */}
      {simResult && (
        <div data-testid="sim-result-panel" className="space-y-4">
          <div
            data-testid="sim-verdict-banner"
            role="status"
            className={`rounded-xl border p-4 space-y-3 ${
              simResult.would_notify
                ? 'border-emerald-500/40 bg-emerald-500/10'
                : 'border-amber-500/45 bg-amber-500/10'
            }`}
          >
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                {simResult.would_notify ? (
                  <CheckCircle2
                    className="h-5 w-5 shrink-0 text-emerald-700 dark:text-emerald-400"
                    aria-hidden="true"
                  />
                ) : (
                  <Ban
                    className="h-5 w-5 shrink-0 text-amber-700 dark:text-amber-400"
                    aria-hidden="true"
                  />
                )}
                <span
                  className={`text-sm font-bold ${
                    simResult.would_notify
                      ? 'text-emerald-900 dark:text-emerald-200'
                      : 'text-amber-900 dark:text-amber-200'
                  }`}
                >
                  {simResult.would_notify
                    ? t('Would Notify ({count} eligible contact(s))', {
                        count: contactStats.eligible,
                      })
                    : t('Suppressed — No alert would be sent')}
                </span>
              </div>
              <div className="flex flex-wrap items-center gap-1.5 font-mono text-[11px] text-slate-700 dark:text-slate-300">
                <span className="rounded bg-white/70 dark:bg-slate-900/70 px-2 py-0.5 border border-slate-300/60 dark:border-slate-700/60">
                  {simResult.host_name}
                  {simResult.service_desc ? ` / ${simResult.service_desc}` : ''}
                </span>
                <span className="rounded bg-white/70 dark:bg-slate-900/70 px-2 py-0.5 border border-slate-300/60 dark:border-slate-700/60">
                  {simResult.state} · {simResult.notification_type} · #{simResult.notification_number}
                </span>
                <span className="rounded bg-white/70 dark:bg-slate-900/70 px-2 py-0.5 border border-slate-300/60 dark:border-slate-700/60 tabular-nums">
                  {formatNagiosDate(simResult.timestamp, dateFormat)}
                </span>
              </div>
            </div>

            {simResult.suppression_reasons.length > 0 && (
              <div data-testid="sim-suppression-gates" className="space-y-2">
                <div className="text-[11px] font-semibold uppercase tracking-wider text-amber-900 dark:text-amber-200">
                  {t('Object Suppression Gates ({count})', {
                    count: simResult.suppression_reasons.length,
                  })}
                </div>
                <div className="flex flex-wrap gap-2">
                  {simResult.suppression_reasons.map((reason) => {
                    const info = describeObjectSuppressionReason(reason);
                    return (
                      <div
                        key={reason}
                        title={show(info.description)}
                        className={`rounded-lg border px-2.5 py-1.5 text-xs ${suppressionBadgeClasses(info.tone)}`}
                      >
                        <div className="flex items-center gap-1.5 font-semibold">
                          <AlertTriangle className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
                          <span>{show(info.label)}</span>
                          <code className="rounded bg-black/10 dark:bg-white/10 px-1 py-0.5 font-mono text-[10px] font-normal">
                            {reason}
                          </code>
                        </div>
                        <p className="mt-0.5 text-[11px] opacity-90">{show(info.description)}</p>
                      </div>
                    );
                  })}
                </div>
              </div>
            )}
          </div>

          {simResult.matched_escalations.length > 0 && (
            <div
              data-testid="sim-matched-escalations"
              className="flex flex-wrap items-center gap-2 rounded-xl border border-violet-500/40 bg-violet-500/10 px-4 py-2.5 text-xs"
            >
              <span className="inline-flex items-center gap-1.5 font-semibold text-violet-900 dark:text-violet-200">
                <ArrowUpRight className="h-4 w-4" aria-hidden="true" />
                {t('Matched Escalations:')}
              </span>
              {simResult.matched_escalations.map((esc) => (
                <span
                  key={esc}
                  className="rounded-md border border-violet-500/40 bg-white/70 dark:bg-slate-900/70 px-2 py-0.5 font-mono text-[11px] font-semibold text-violet-900 dark:text-violet-200"
                >
                  {esc}
                </span>
              ))}
            </div>
          )}

          <div
            tabIndex={0}
            data-testid="sim-contacts-table"
            className="overflow-x-auto rounded-xl border border-slate-200 dark:border-slate-800"
          >
            <DataTable
              items={simResult.contacts}
              rowKey={(c) => c.contact_name}
              empty={t('No contacts resolved for this target.')}
              columns={[
                {
                  label: t('Contact'),
                  card: 'title',
                  cell: (route) => (
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="font-mono font-semibold text-sky-700 dark:text-sky-400">
                        {route.contact_name}
                      </span>
                      {route.from_escalation && (
                        <span className="rounded bg-violet-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-violet-800 dark:text-violet-300">
                          {t('Escalated')}
                        </span>
                      )}
                    </div>
                  ),
                },
                {
                  label: t('Status'),
                  cell: (route) => (
                    <span
                      className={`inline-flex items-center gap-1 rounded px-2 py-0.5 text-[11px] font-semibold ${
                        route.eligible
                          ? 'bg-emerald-500/20 text-emerald-800 dark:text-emerald-300'
                          : 'bg-amber-500/20 text-amber-900 dark:text-amber-300'
                      }`}
                    >
                      {route.eligible ? t('Eligible') : t('Blocked')}
                    </span>
                  ),
                },
                {
                  label: t('Reasons & Gates'),
                  cell: (route) => {
                    if (route.suppressed_reason) {
                      const info = describeContactSuppressionReason(route.suppressed_reason);
                      return (
                        <div className="space-y-0.5">
                          <span
                            title={show(info.description)}
                            className={`inline-flex items-center gap-1 rounded border px-1.5 py-0.5 text-[11px] font-medium ${suppressionBadgeClasses(info.tone)}`}
                          >
                            {show(info.label)}
                            <code className="font-mono text-[10px] opacity-80">
                              ({route.suppressed_reason})
                            </code>
                          </span>
                          <div className="text-[11px] text-slate-600 dark:text-slate-400">
                            {show(info.description)}
                          </div>
                        </div>
                      );
                    }
                    return (
                      <span className="text-xs text-slate-600 dark:text-slate-400">
                        {route.from_escalation
                          ? t('Matched via escalation rule')
                          : t('All contact gates passed')}
                      </span>
                    );
                  },
                },
                {
                  label: t('Notification Ways & Commands'),
                  cell: (route) => (
                    <div className="flex flex-wrap gap-1.5">
                      {route.notification_ways.map((way) => (
                        <span
                          key={`way-${way}`}
                          className="rounded border border-sky-500/35 bg-sky-500/10 px-1.5 py-0.5 font-mono text-[10px] text-sky-800 dark:text-sky-300"
                        >
                          {way}
                        </span>
                      ))}
                      {route.commands.map((cmd) => (
                        <span
                          key={`cmd-${cmd}`}
                          className="rounded border border-slate-300 dark:border-slate-700 bg-slate-100 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px] text-slate-700 dark:text-slate-300"
                        >
                          {cmd}
                        </span>
                      ))}
                      {route.notification_ways.length === 0 && route.commands.length === 0 && (
                        <span className="text-slate-500">—</span>
                      )}
                    </div>
                  ),
                },
                ...(isAdmin
                  ? [
                      {
                        label: t('Actions'),
                        card: 'actions' as const,
                        align: 'right' as const,
                        cell: (route: SimulatedContactRoute) =>
                          route.eligible ? (
                            <button
                              type="button"
                              disabled={testBusy}
                              data-testid={`sim-send-test-${route.contact_name}`}
                              onClick={() => void handleRowSendTest(route)}
                              className="inline-flex items-center gap-1 rounded-md border border-sky-500/40 bg-sky-500/10 px-2.5 py-1 text-[11px] font-semibold text-sky-800 dark:text-sky-300 hover:bg-sky-500/20 disabled:opacity-50"
                            >
                              <Send className="h-3 w-3" aria-hidden="true" />
                              {testingRowContact === route.contact_name
                                ? t('Sending…')
                                : t('Send Test Alert')}
                            </button>
                          ) : null,
                      },
                    ]
                  : []),
              ]}
            />
          </div>
        </div>
      )}

      {/* Part B: Live Test-Alert Delivery Runner (Admin only) */}
      <div
        ref={liveTestPanelRef}
        data-testid="live-test-alert-panel"
        className="border-t border-slate-200 dark:border-slate-800 pt-5 space-y-4"
      >
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <Send className="h-4 w-4 text-emerald-600 dark:text-emerald-400" aria-hidden="true" />
            <div>
              <h3 className="text-sm font-semibold">{t('Live Test-Alert Delivery')}</h3>
              <p className="text-xs text-slate-600 dark:text-slate-400">
                {t('Dispatch a synthetic [FUSHINBAN TEST] alert through a safe built-in notifier channel (notify_log, notify_webhook, or notify_smtp).')}
              </p>
            </div>
          </div>
          <span className="font-mono text-[11px] text-slate-600 dark:text-slate-400">
            POST /api/v1/admin/notifications/test
          </span>
        </div>

        {!isAdmin ? (
          <div
            data-testid="test-alert-readonly-notice"
            className="flex flex-wrap items-center gap-2 rounded-xl border border-amber-500/35 bg-amber-500/10 px-4 py-3 text-xs text-amber-900 dark:text-amber-200"
          >
            <ShieldAlert className="h-4 w-4 shrink-0 text-amber-600 dark:text-amber-400" aria-hidden="true" />
            <span>
              {t('Read-only ({role}): Admin role required to send live test alerts. Routing simulations above remain fully available.', {
                role: user.role,
              })}
            </span>
          </div>
        ) : (
          <>
            <form
              onSubmit={(e) => {
                void handleTestSubmit(e);
              }}
              className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-950/60 p-4 space-y-4"
            >
              <div className="grid grid-cols-1 gap-4 md:grid-cols-4">
                <div>
                  <label
                    htmlFor="test-alert-contact"
                    className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
                  >
                    {t('Target Contact')}
                  </label>
                  <input
                    id="test-alert-contact"
                    list="test-alert-contacts-datalist"
                    value={testContact}
                    onChange={(e) => setTestContact(e.target.value)}
                    placeholder="oncall-sre"
                    autoComplete="off"
                    className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-2 font-mono text-xs focus:border-sky-500 focus:outline-none"
                  />
                  <datalist id="test-alert-contacts-datalist">
                    {contactSuggestions.map((c) => (
                      <option key={c} value={c} />
                    ))}
                  </datalist>
                </div>

                <div>
                  <label
                    htmlFor="test-alert-channel"
                    className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
                  >
                    {t('Channel (optional)')}
                  </label>
                  <select
                    id="test-alert-channel"
                    value={testChannel}
                    onChange={(e) => setTestChannel(e.target.value)}
                    className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-2 font-mono text-xs focus:border-sky-500 focus:outline-none"
                  >
                    {TEST_NOTIFICATION_CHANNELS.map((ch) => (
                      <option key={ch || 'auto'} value={ch}>
                        {ch === '' ? t('Auto (contact default)') : ch}
                      </option>
                    ))}
                  </select>
                </div>

                <div className="md:col-span-2">
                  <label
                    htmlFor="test-alert-message"
                    className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300"
                  >
                    {t('Custom Test Message (optional)')}
                  </label>
                  <input
                    id="test-alert-message"
                    value={testMessage}
                    onChange={(e) => setTestMessage(e.target.value)}
                    placeholder={t('[FUSHINBAN TEST] On-call delivery check')}
                    className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-2 text-xs focus:border-sky-500 focus:outline-none"
                  />
                </div>
              </div>

              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="text-xs text-slate-600 dark:text-slate-400">
                  {t('Dispatched alerts are prefixed with [FUSHINBAN TEST] and recorded in the audit log.')}
                </span>
                <button
                  type="submit"
                  disabled={testBusy}
                  data-testid="test-alert-submit"
                  className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-700 px-4 py-2 text-xs font-semibold text-white hover:bg-emerald-800 disabled:cursor-not-allowed disabled:opacity-50"
                >
                  <Send className="h-3.5 w-3.5" aria-hidden="true" />
                  {testBusy && testingRowContact === null ? t('Sending…') : t('Send Test Alert')}
                </button>
              </div>
            </form>

            <ToastBanner notice={testNotice} onDismiss={() => setTestNotice(null)} />

            {testResult && (
              <div
                ref={testResultRef}
                data-testid="test-alert-result"
                role="status"
                className={`rounded-xl border p-4 space-y-2.5 text-xs ${
                  testResult.ok
                    ? 'border-emerald-500/40 bg-emerald-500/10'
                    : 'border-rose-500/45 bg-rose-500/10'
                }`}
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex flex-wrap items-center gap-2">
                    {testResult.ok ? (
                      <span className="inline-flex items-center gap-1 rounded bg-emerald-600 px-2 py-0.5 font-mono text-[11px] font-bold text-white">
                        <CheckCircle2 className="h-3.5 w-3.5" aria-hidden="true" />
                        OK
                      </span>
                    ) : (
                      <span className="inline-flex items-center gap-1 rounded bg-rose-600 px-2 py-0.5 font-mono text-[11px] font-bold text-white">
                        <XCircle className="h-3.5 w-3.5" aria-hidden="true" />
                        {t('Failed')}
                      </span>
                    )}
                    <span className="font-mono font-semibold text-slate-900 dark:text-slate-100">
                      {testResult.contact_name}
                    </span>
                    <span className="rounded border border-sky-500/40 bg-sky-500/15 px-1.5 py-0.5 font-mono text-[11px] font-semibold text-sky-900 dark:text-sky-200">
                      {testResult.channel}
                    </span>
                    <span className="rounded border border-slate-300 dark:border-slate-700 bg-white/70 dark:bg-slate-900/70 px-1.5 py-0.5 font-mono text-[11px] text-slate-700 dark:text-slate-300">
                      {testResult.command}
                    </span>
                  </div>
                  <span className="font-mono text-[11px] font-semibold tabular-nums text-slate-700 dark:text-slate-300">
                    {t('Latency: {value}', { value: formatLatencyMs(testResult.latency_ms) })}
                  </span>
                </div>

                {testResult.output && (
                  <div className="rounded-lg bg-white/80 dark:bg-slate-950/80 border border-slate-200 dark:border-slate-800 px-3 py-2 font-mono text-[11px] text-slate-800 dark:text-slate-200 break-words">
                    {testResult.output}
                  </div>
                )}

                {testResult.error && (
                  <div className="rounded-lg bg-rose-500/15 border border-rose-500/40 px-3 py-2 font-mono text-[11px] text-rose-900 dark:text-rose-200 break-words">
                    {testResult.error}
                  </div>
                )}
              </div>
            )}
          </>
        )}
      </div>
    </section>
  );
};
