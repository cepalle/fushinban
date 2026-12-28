// SPDX-License-Identifier: AGPL-3.0-or-later

import React, { useMemo, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { CheckCircle2, Play, RefreshCw, Search, XCircle } from 'lucide-react';
import { api } from '../api/client';
import type {
  AuthUser,
  ConfigTimePeriod,
  ConfigTimeRange,
  ValidationResult,
} from '../api/types';
import { BusinessImpactBar } from '../components/StateBadge';
import { ConfigFileEditor } from '../components/ConfigFileEditor';
import { LegacyConfigImporter } from '../components/LegacyConfigImporter';

const sampleCfg = `define timeperiod {
    timeperiod_name 24x7
    monday          00:00-24:00
}

define command {
    command_name check_dummy
    command_line builtin://check_dummy $ARG1$ $ARG2$
}

define host {
    host_name           api-edge-01
    address             10.0.5.10
    check_command       check_dummy!0!OK
    check_period        24x7
    notification_period 24x7
    business_impact     4
}

define service {
    host_name           api-edge-01
    service_description Edge BP
    bp_rule             api-edge-01
    check_period        24x7
    notification_period 24x7
}`;

type BrowserTab =
  | 'hosts'
  | 'services'
  | 'commands'
  | 'time_periods'
  | 'contacts'
  | 'notification_ways'
  | 'triggers'
  | 'modulations'
  | 'discovery_rules'
  | 'realms'
  | 'deps_escalations';

const weekdayLabels: Record<string, string> = {
  '0': 'Sun',
  '1': 'Mon',
  '2': 'Tue',
  '3': 'Wed',
  '4': 'Thu',
  '5': 'Fri',
  '6': 'Sat',
  sunday: 'Sun',
  monday: 'Mon',
  tuesday: 'Tue',
  wednesday: 'Wed',
  thursday: 'Thu',
  friday: 'Fri',
  saturday: 'Sat',
};

function formatMinute(m: number): string {
  const h = Math.floor(m / 60);
  const min = m % 60;
  return `${String(h).padStart(2, '0')}:${String(min).padStart(2, '0')}`;
}

function formatRanges(ranges: ConfigTimeRange[]): string {
  return ranges.map((r) => `${formatMinute(r.start_min)}-${formatMinute(r.end_min)}`).join(', ');
}

function summarizeTimePeriod(tp: ConfigTimePeriod): string {
  const parts: string[] = [];
  if (tp.weekdays) {
    for (const [day, ranges] of Object.entries(tp.weekdays)) {
      if (ranges && ranges.length > 0) {
        const label = weekdayLabels[day.toLowerCase()] ?? day;
        parts.push(`${label} ${formatRanges(ranges)}`);
      }
    }
  }
  return parts.length > 0 ? parts.join(' · ') : '—';
}

function matchesSearch(query: string, fields: Array<string | number | string[] | number[] | Record<string, string> | undefined>): boolean {
  if (!query) return true;
  const q = query.toLowerCase();
  for (const field of fields) {
    if (field === undefined || field === null) continue;
    if (typeof field === 'string' && field.toLowerCase().includes(q)) return true;
    if (typeof field === 'number' && String(field).includes(q)) return true;
    if (Array.isArray(field)) {
      if (field.some((item) => String(item).toLowerCase().includes(q))) return true;
    } else if (typeof field === 'object') {
      for (const [k, v] of Object.entries(field)) {
        if (k.toLowerCase().includes(q) || String(v).toLowerCase().includes(q)) return true;
      }
    }
  }
  return false;
}

export const ConfigPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const { data: cfg } = useQuery({ queryKey: ['config'], queryFn: api.configObjects });
  const [text, setText] = useState(sampleCfg);
  const [valResult, setValResult] = useState<ValidationResult | null>(null);
  const [reloadMsg, setReloadMsg] = useState('');
  const [busy, setBusy] = useState(false);

  const [activeTab, setActiveTab] = useState<BrowserTab>('hosts');
  const [search, setSearch] = useState('');

  const runValidate = async () => {
    setBusy(true);
    try {
      setValResult(await api.validateConfig(text));
    } finally {
      setBusy(false);
    }
  };

  const runReload = async () => {
    setReloadMsg('');
    try {
      const res = await api.reloadConfig();
      setReloadMsg(res.message || `Reloaded (${res.config_hash})`);
      void qc.invalidateQueries();
    } catch (err) {
      setReloadMsg(err instanceof Error ? err.message : 'Reload failed');
    }
  };

  const counts = cfg?.counts ?? {};
  const hosts = cfg?.hosts ?? [];
  const services = cfg?.services ?? [];
  const commands = cfg?.commands ?? [];
  const timePeriods = cfg?.time_periods ?? [];
  const contacts = cfg?.contacts ?? [];
  const notificationWays = cfg?.notification_ways ?? [];
  const triggers = cfg?.triggers ?? [];
  const checkMods = cfg?.check_modulations ?? [];
  const resultMods = cfg?.result_modulations ?? [];
  const biMods = cfg?.business_impact_modulations ?? [];
  const macroMods = cfg?.macro_modulations ?? [];
  const discoveryRules = cfg?.discovery_rules ?? [];
  const realms = cfg?.realms ?? [];
  const hostDeps = cfg?.host_dependencies ?? [];
  const serviceDeps = cfg?.service_dependencies ?? [];
  const serviceEscs = cfg?.service_escalations ?? [];

  const totalModulations = checkMods.length + resultMods.length + biMods.length + macroMods.length;
  const totalDepsEscs = hostDeps.length + serviceDeps.length + serviceEscs.length;

  const tabs: Array<{ id: BrowserTab; label: string; count: number }> = [
    { id: 'hosts', label: 'Hosts', count: hosts.length },
    { id: 'services', label: 'Services', count: services.length },
    { id: 'commands', label: 'Commands', count: commands.length },
    { id: 'time_periods', label: 'TimePeriods', count: timePeriods.length },
    { id: 'contacts', label: 'Contacts', count: contacts.length },
    { id: 'notification_ways', label: 'Notification Ways', count: notificationWays.length },
    { id: 'triggers', label: 'Triggers', count: triggers.length },
    { id: 'modulations', label: 'Modulations', count: totalModulations },
    { id: 'discovery_rules', label: 'Discovery Rules', count: discoveryRules.length },
    { id: 'realms', label: 'Realms', count: realms.length },
    { id: 'deps_escalations', label: 'Dependencies & Escalations', count: totalDepsEscs },
  ];

  const q = search.trim();

  const filteredHosts = useMemo(
    () =>
      hosts.filter((h) =>
        matchesSearch(q, [
          h.name,
          h.alias,
          h.address,
          h.realm,
          h.check_command,
          h.check_period,
          h.event_handler,
          h.parents,
          h.host_groups,
          h.check_modulations,
          h.result_modulations,
          h.business_impact_modulations,
          h.macro_modulations,
        ]),
      ),
    [hosts, q],
  );

  const filteredServices = useMemo(
    () =>
      services.filter((s) =>
        matchesSearch(q, [
          s.host_name,
          s.description,
          s.display_name,
          s.realm,
          s.check_command,
          s.bp_rule,
          s.check_period,
          s.event_handler,
          s.service_groups,
        ]),
      ),
    [services, q],
  );

  const filteredCommands = useMemo(
    () => commands.filter((c) => matchesSearch(q, [c.name, c.command_line])),
    [commands, q],
  );

  const filteredTimePeriods = useMemo(
    () =>
      timePeriods.filter((tp) =>
        matchesSearch(q, [
          tp.name,
          tp.alias,
          tp.exclude,
          summarizeTimePeriod(tp),
          ...(tp.exceptions?.map((e) => e.raw || e.kind) ?? []),
        ]),
      ),
    [timePeriods, q],
  );

  const filteredContacts = useMemo(
    () =>
      contacts.filter((c) =>
        matchesSearch(q, [
          c.name,
          c.alias,
          c.email,
          c.host_notification_period,
          c.service_notification_period,
          c.host_notification_commands,
          c.service_notification_commands,
          c.notification_ways,
          c.contact_groups,
        ]),
      ),
    [contacts, q],
  );

  const filteredNotificationWays = useMemo(
    () =>
      notificationWays.filter((nw) =>
        matchesSearch(q, [
          nw.name,
          nw.alias,
          nw.host_notification_period,
          nw.service_notification_period,
          nw.host_notification_options,
          nw.service_notification_options,
          nw.host_notification_commands,
          nw.service_notification_commands,
          nw.min_business_impact,
        ]),
      ),
    [notificationWays, q],
  );

  const filteredTriggers = useMemo(
    () =>
      triggers.filter((t) =>
        matchesSearch(q, [t.name, t.condition, t.action, t.target, t.value, t.enabled ? 'enabled' : 'disabled']),
      ),
    [triggers, q],
  );

  const modulationRows = useMemo(() => {
    const rows: Array<{
      id: string;
      kind: 'Check' | 'Result' | 'Business Impact' | 'Macro';
      name: string;
      period: string;
      detail: string;
    }> = [
      ...checkMods.map((m) => ({
        id: `check:${m.name}`,
        kind: 'Check' as const,
        name: m.name,
        period: m.check_period || '—',
        detail: `check_command = ${m.check_command}`,
      })),
      ...resultMods.map((m) => ({
        id: `result:${m.name}`,
        kind: 'Result' as const,
        name: m.name,
        period: m.modulation_period || '—',
        detail: `exit [${(m.exit_codes_match ?? []).join(', ')}] → ${m.exit_code_modulation}`,
      })),
      ...biMods.map((m) => ({
        id: `bi:${m.name}`,
        kind: 'Business Impact' as const,
        name: m.name,
        period: m.modulation_period || '—',
        detail: `business_impact = ${m.business_impact}`,
      })),
      ...macroMods.map((m) => ({
        id: `macro:${m.name}`,
        kind: 'Macro' as const,
        name: m.name,
        period: m.modulation_period || '—',
        detail: Object.entries(m.macros ?? {})
          .map(([k, v]) => `${k}=${v}`)
          .join(', '),
      })),
    ];
    return rows.filter((r) => matchesSearch(q, [r.kind, r.name, r.period, r.detail]));
  }, [checkMods, resultMods, biMods, macroMods, q]);

  const filteredDiscoveryRules = useMemo(
    () =>
      discoveryRules.filter((r) =>
        matchesSearch(q, [
          r.name,
          r.matches_ports,
          r.matches_banner,
          r.host_template,
          r.add_host_groups,
          r.add_services,
          r.realm,
        ]),
      ),
    [discoveryRules, q],
  );

  const filteredRealms = useMemo(
    () => realms.filter((r) => matchesSearch(q, [r.name, r.realm_members, r.default ? 'default' : ''])),
    [realms, q],
  );

  const filteredHostDeps = useMemo(
    () =>
      hostDeps.filter((d) =>
        matchesSearch(q, [
          d.host_name,
          d.dependent_host_name,
          d.dependency_period,
          d.execution_failure_criteria,
          d.notification_failure_criteria,
        ]),
      ),
    [hostDeps, q],
  );

  const filteredServiceDeps = useMemo(
    () =>
      serviceDeps.filter((d) =>
        matchesSearch(q, [
          d.host_name,
          d.service_description,
          d.dependent_host_name,
          d.dependent_service_description,
          d.dependency_period,
          d.execution_failure_criteria,
          d.notification_failure_criteria,
        ]),
      ),
    [serviceDeps, q],
  );

  const filteredServiceEscs = useMemo(
    () =>
      serviceEscs.filter((e) =>
        matchesSearch(q, [
          e.host_name,
          e.service_description,
          e.escalation_period,
          e.escalation_options,
          e.contacts,
          e.contact_groups,
        ]),
      ),
    [serviceEscs, q],
  );

  const modulationKindStyle: Record<string, string> = {
    Check: 'border-sky-500/30 bg-sky-500/10 text-sky-700 dark:text-sky-300',
    Result: 'border-amber-500/30 bg-amber-500/10 text-amber-700 dark:text-amber-300',
    'Business Impact': 'border-rose-500/30 bg-rose-500/10 text-rose-700 dark:text-rose-300',
    Macro: 'border-indigo-500/30 bg-indigo-500/10 text-indigo-700 dark:text-indigo-300',
  };

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">Config &amp; Validator</h1>
          <p className="text-sm text-slate-500 dark:text-slate-400">
            Active compiled snapshot, live hot reload, and Nagios/Shinken .cfg validation sandbox.
          </p>
          {cfg?.hash && (
            <div className="mt-1 font-mono text-[11px] text-slate-500 dark:text-slate-400">
              hash={cfg.hash} · source={cfg.source || '—'}
              {cfg.loaded_at ? ` · loaded ${new Date(cfg.loaded_at).toLocaleString()}` : ''}
            </div>
          )}
        </div>
        {user.role === 'admin' && (
          <button
            type="button"
            onClick={runReload}
            className="inline-flex items-center gap-1.5 rounded-lg bg-sky-600 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-500"
          >
            <RefreshCw className="h-3.5 w-3.5" /> Hot Reload Arbiter
          </button>
        )}
      </div>

      {reloadMsg && (
        <div className="rounded-xl border border-sky-500/30 bg-sky-500/10 px-4 py-2.5 font-mono text-xs text-sky-700 dark:text-sky-300">
          {reloadMsg}
        </div>
      )}

      <div className="grid gap-3 sm:grid-cols-3 lg:grid-cols-6">
        {['hosts', 'services', 'commands', 'contacts', 'time_periods', 'realms'].map((k) => (
          <div key={k} className="rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-3">
            <div className="text-[10px] font-semibold uppercase tracking-wider text-slate-500">{k.replace('_', ' ')}</div>
            <div className="mt-1 font-mono text-xl font-bold tabular-nums">{counts[k] ?? 0}</div>
          </div>
        ))}
      </div>

      <div className="grid gap-6 xl:grid-cols-2">
        <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
          <div className="flex items-center justify-between">
            <h2 className="text-base font-semibold">Nagios/Shinken .cfg Validator Sandbox</h2>
            <button
              type="button"
              onClick={runValidate}
              disabled={busy}
              className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-emerald-500 disabled:opacity-50"
            >
              <Play className="h-3.5 w-3.5" /> Validate
            </button>
          </div>
          <textarea
            rows={16}
            value={text}
            onChange={(e) => setText(e.target.value)}
            className="w-full rounded-xl border border-slate-700 bg-slate-950 p-3 font-mono text-xs text-slate-200 focus:border-sky-500 focus:outline-none"
          />
        </div>

        <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-4">
          <h2 className="text-base font-semibold">Validation Output</h2>
          {!valResult ? (
            <div className="py-16 text-center text-sm text-slate-500">
              Click <strong>Validate</strong> to compile and verify inheritance, parent cycles, and bp_rule syntax.
            </div>
          ) : (
            <div className="space-y-3">
              <div
                className={`flex items-center gap-2 rounded-xl border px-4 py-3 text-sm font-semibold ${
                  valResult.valid
                    ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-600 dark:text-emerald-400'
                    : 'border-rose-500/30 bg-rose-500/10 text-rose-600 dark:text-rose-400'
                }`}
              >
                {valResult.valid ? <CheckCircle2 className="h-5 w-5" /> : <XCircle className="h-5 w-5" />}
                {valResult.valid ? `Valid configuration · SHA-256 ${valResult.hash}` : `${valResult.errors?.length ?? 0} error(s) found`}
              </div>
              {valResult.errors?.map((e, i) => (
                <div
                  key={i}
                  className="rounded-lg border border-rose-500/30 bg-rose-500/10 px-3 py-2 font-mono text-xs text-rose-700 dark:text-rose-300"
                >
                  [{e.object}]{e.line ? ` line ${e.line}` : ''}: {e.message}
                </div>
              ))}
              {valResult.warnings?.map((w, i) => (
                <div
                  key={i}
                  className="rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-2 font-mono text-xs text-amber-700 dark:text-amber-300"
                >
                  WARNING [{w.object}]: {w.message}
                </div>
              ))}
            </div>
          )}
        </div>
      </div>

      {/* Config File Editor & Revision Rollback */}
      <ConfigFileEditor user={user} />

      {/* Legacy Shinken 2.x / Nagios Auto-Converter & Importer */}
      <LegacyConfigImporter user={user} />

      {/* Compiled Object Browser */}
      <section className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 overflow-hidden">
        <div className="flex flex-wrap items-center justify-between gap-3 border-b border-slate-200 dark:border-slate-800 px-5 py-4">
          <div>
            <h2 className="text-base font-semibold">Compiled Object Browser</h2>
            <p className="text-xs text-slate-500 dark:text-slate-400">
              Inspect compiled Nagios/Shinken definitions active in the Arbiter snapshot.
            </p>
          </div>
          <div className="relative w-full sm:w-72">
            <Search className="absolute left-3 top-2.5 h-3.5 w-3.5 text-slate-400" />
            <input
              aria-label="Filter compiled objects"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder="Filter compiled objects…"
              className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 pl-8 pr-3 py-1.5 text-xs focus:border-sky-500 focus:outline-none"
            />
          </div>
        </div>

        {/* Tabs */}
        <div
          role="tablist"
          aria-label="Compiled object categories"
          className="flex flex-wrap gap-1.5 border-b border-slate-200 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-950/40 px-4 py-2.5"
        >
          {tabs.map((tab) => (
            <button
              key={tab.id}
              type="button"
              role="tab"
              aria-selected={activeTab === tab.id}
              onClick={() => setActiveTab(tab.id)}
              className={`inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-medium transition-colors ${
                activeTab === tab.id
                  ? 'bg-sky-600 text-white shadow-xs'
                  : 'text-slate-600 dark:text-slate-400 hover:bg-slate-200/70 dark:hover:bg-slate-800'
              }`}
            >
              <span>{tab.label}</span>
              <span
                className={`rounded px-1.5 py-0.5 font-mono text-[10px] tabular-nums ${
                  activeTab === tab.id ? 'bg-white/20 text-white' : 'bg-slate-200 dark:bg-slate-800 text-slate-600 dark:text-slate-400'
                }`}
              >
                {tab.count}
              </span>
            </button>
          ))}
        </div>

        {/* Tab Panels */}
        <div className="overflow-x-auto">
          {activeTab === 'hosts' && (
            <table className="w-full text-left text-xs">
              <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-500">
                <tr>
                  <th className="px-4 py-2.5">Host</th>
                  <th className="px-4 py-2.5">Address</th>
                  <th className="px-4 py-2.5">Realm</th>
                  <th className="px-4 py-2.5">Check Command</th>
                  <th className="px-4 py-2.5">BI</th>
                  <th className="px-4 py-2.5">Parents / Groups / Modulations</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70">
                {filteredHosts.length === 0 ? (
                  <tr>
                    <td colSpan={6} className="px-4 py-8 text-center text-slate-500">
                      No hosts match the current filter.
                    </td>
                  </tr>
                ) : (
                  filteredHosts.map((h) => {
                    const mods = [
                      ...(h.check_modulations ?? []),
                      ...(h.result_modulations ?? []),
                      ...(h.business_impact_modulations ?? []),
                      ...(h.macro_modulations ?? []),
                    ];
                    return (
                      <tr key={h.name} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                        <td className="px-4 py-2.5">
                          <Link
                            to={`/hosts/${encodeURIComponent(h.name)}`}
                            className="font-mono font-semibold text-sky-600 dark:text-sky-400 hover:underline"
                          >
                            {h.name}
                          </Link>
                          {h.alias && <div className="text-[11px] text-slate-500">{h.alias}</div>}
                        </td>
                        <td className="px-4 py-2.5 font-mono text-slate-600 dark:text-slate-300">{h.address}</td>
                        <td className="px-4 py-2.5 font-mono text-slate-500">{h.realm || '—'}</td>
                        <td className="px-4 py-2.5 font-mono text-slate-600 dark:text-slate-300">
                          <div>{h.check_command || '—'}</div>
                          {h.event_handler && (
                            <div className="text-[10px] text-amber-600 dark:text-amber-400">handler: {h.event_handler}</div>
                          )}
                        </td>
                        <td className="px-4 py-2.5">
                          <BusinessImpactBar value={h.business_impact ?? 0} />
                        </td>
                        <td className="px-4 py-2.5">
                          <div className="flex flex-wrap gap-1">
                            {h.parents?.map((p) => (
                              <span key={`p-${p}`} className="rounded bg-slate-200 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px]">
                                parent:{p}
                              </span>
                            ))}
                            {h.host_groups?.map((g) => (
                              <span key={`g-${g}`} className="rounded bg-sky-500/10 px-1.5 py-0.5 font-mono text-[10px] text-sky-700 dark:text-sky-300">
                                @{g}
                              </span>
                            ))}
                            {mods.map((m) => (
                              <span key={`m-${m}`} className="rounded bg-indigo-500/15 px-1.5 py-0.5 font-mono text-[10px] text-indigo-700 dark:text-indigo-300">
                                mod:{m}
                              </span>
                            ))}
                          </div>
                        </td>
                      </tr>
                    );
                  })
                )}
              </tbody>
            </table>
          )}

          {activeTab === 'services' && (
            <table className="w-full text-left text-xs">
              <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-500">
                <tr>
                  <th className="px-4 py-2.5">Service</th>
                  <th className="px-4 py-2.5">Realm</th>
                  <th className="px-4 py-2.5">Check Command / BP Rule</th>
                  <th className="px-4 py-2.5">Period</th>
                  <th className="px-4 py-2.5">BI</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70">
                {filteredServices.length === 0 ? (
                  <tr>
                    <td colSpan={5} className="px-4 py-8 text-center text-slate-500">
                      No services match the current filter.
                    </td>
                  </tr>
                ) : (
                  filteredServices.map((s) => (
                    <tr key={`${s.host_name}/${s.description}`} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                      <td className="px-4 py-2.5">
                        <Link
                          to={`/services/${encodeURIComponent(s.host_name)}/${encodeURIComponent(s.description)}`}
                          className="font-mono font-semibold text-sky-600 dark:text-sky-400 hover:underline"
                        >
                          {s.host_name} / {s.description}
                        </Link>
                      </td>
                      <td className="px-4 py-2.5 font-mono text-slate-500">{s.realm || '—'}</td>
                      <td className="px-4 py-2.5 font-mono text-slate-600 dark:text-slate-300">
                        {s.bp_rule ? (
                          <span className="rounded border border-sky-500/30 bg-sky-500/10 px-2 py-0.5 text-[11px] text-sky-700 dark:text-sky-300">
                            BP: {s.bp_rule}
                          </span>
                        ) : (
                          s.check_command || '—'
                        )}
                      </td>
                      <td className="px-4 py-2.5 font-mono text-slate-500">{s.check_period || '—'}</td>
                      <td className="px-4 py-2.5">
                        <BusinessImpactBar value={s.business_impact ?? 0} />
                      </td>
                    </tr>
                  ))
                )}
              </tbody>
            </table>
          )}

          {activeTab === 'commands' && (
            <table className="w-full text-left text-xs">
              <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-500">
                <tr>
                  <th className="px-4 py-2.5">Command Name</th>
                  <th className="px-4 py-2.5">Command Line</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70 font-mono">
                {filteredCommands.length === 0 ? (
                  <tr>
                    <td colSpan={2} className="px-4 py-8 text-center font-sans text-slate-500">
                      No commands match the current filter.
                    </td>
                  </tr>
                ) : (
                  filteredCommands.map((c) => (
                    <tr key={c.name} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                      <td className="px-4 py-2.5 font-semibold text-sky-600 dark:text-sky-400 whitespace-nowrap">{c.name}</td>
                      <td className="px-4 py-2.5 text-slate-700 dark:text-slate-300 break-all">{c.command_line}</td>
                    </tr>
                  ))
                )}
              </tbody>
            </table>
          )}

          {activeTab === 'time_periods' && (
            <table className="w-full text-left text-xs">
              <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-500">
                <tr>
                  <th className="px-4 py-2.5">Name</th>
                  <th className="px-4 py-2.5">Alias</th>
                  <th className="px-4 py-2.5">Windows</th>
                  <th className="px-4 py-2.5">Exceptions / Excludes</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70">
                {filteredTimePeriods.length === 0 ? (
                  <tr>
                    <td colSpan={4} className="px-4 py-8 text-center text-slate-500">
                      No time periods match the current filter.
                    </td>
                  </tr>
                ) : (
                  filteredTimePeriods.map((tp) => (
                    <tr key={tp.name} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                      <td className="px-4 py-2.5 font-mono font-semibold text-sky-600 dark:text-sky-400">{tp.name}</td>
                      <td className="px-4 py-2.5 text-slate-600 dark:text-slate-300">{tp.alias || '—'}</td>
                      <td className="px-4 py-2.5 font-mono text-[11px] text-slate-600 dark:text-slate-300">
                        {summarizeTimePeriod(tp)}
                      </td>
                      <td className="px-4 py-2.5 font-mono text-[11px] text-slate-500 space-y-1">
                        {tp.exceptions?.map((ex, i) => (
                          <div key={i}>{ex.raw || ex.kind}</div>
                        ))}
                        {tp.exclude && tp.exclude.length > 0 && (
                          <div className="text-amber-600 dark:text-amber-400">exclude: {tp.exclude.join(', ')}</div>
                        )}
                        {(!tp.exceptions || tp.exceptions.length === 0) && (!tp.exclude || tp.exclude.length === 0) && '—'}
                      </td>
                    </tr>
                  ))
                )}
              </tbody>
            </table>
          )}

          {activeTab === 'contacts' && (
            <table className="w-full text-left text-xs">
              <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-500">
                <tr>
                  <th className="px-4 py-2.5">Contact</th>
                  <th className="px-4 py-2.5">Email</th>
                  <th className="px-4 py-2.5">Notification Periods</th>
                  <th className="px-4 py-2.5">Commands</th>
                  <th className="px-4 py-2.5">Groups</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70">
                {filteredContacts.length === 0 ? (
                  <tr>
                    <td colSpan={5} className="px-4 py-8 text-center text-slate-500">
                      No contacts match the current filter.
                    </td>
                  </tr>
                ) : (
                  filteredContacts.map((c) => (
                    <tr key={c.name} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                      <td className="px-4 py-2.5">
                        <div className="font-mono font-semibold text-sky-600 dark:text-sky-400">{c.name}</div>
                        {c.alias && <div className="text-[11px] text-slate-500">{c.alias}</div>}
                      </td>
                      <td className="px-4 py-2.5 font-mono text-slate-600 dark:text-slate-300">{c.email || '—'}</td>
                      <td className="px-4 py-2.5 font-mono text-[11px] text-slate-500">
                        <div>H: {c.host_notification_period || '—'}</div>
                        <div>S: {c.service_notification_period || '—'}</div>
                      </td>
                      <td className="px-4 py-2.5 font-mono text-[11px] text-slate-600 dark:text-slate-300">
                        {[...(c.host_notification_commands ?? []), ...(c.service_notification_commands ?? [])]
                          .filter((v, idx, arr) => arr.indexOf(v) === idx)
                          .join(', ') || '—'}
                      </td>
                      <td className="px-4 py-2.5">
                        {(c.contact_groups && c.contact_groups.length > 0) ||
                        (c.notification_ways && c.notification_ways.length > 0) ? (
                          <div className="flex flex-wrap gap-1">
                            {c.contact_groups?.map((g) => (
                              <span key={g} className="rounded bg-slate-200 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px]">
                                {g}
                              </span>
                            ))}
                            {c.notification_ways?.map((nw) => (
                              <span
                                key={`nw-${nw}`}
                                className="rounded border border-indigo-500/30 bg-indigo-500/10 px-1.5 py-0.5 font-mono text-[10px] text-indigo-700 dark:text-indigo-300"
                              >
                                way:{nw}
                              </span>
                            ))}
                          </div>
                        ) : (
                          '—'
                        )}
                      </td>
                    </tr>
                  ))
                )}
              </tbody>
            </table>
          )}

          {activeTab === 'notification_ways' && (
            <table className="w-full text-left text-xs">
              <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-500">
                <tr>
                  <th className="px-4 py-2.5">Notification Way</th>
                  <th className="px-4 py-2.5">Min BI</th>
                  <th className="px-4 py-2.5">Periods</th>
                  <th className="px-4 py-2.5">Options</th>
                  <th className="px-4 py-2.5">Commands</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70">
                {filteredNotificationWays.length === 0 ? (
                  <tr>
                    <td colSpan={5} className="px-4 py-8 text-center text-slate-500">
                      No notification ways match the current filter.
                    </td>
                  </tr>
                ) : (
                  filteredNotificationWays.map((nw) => (
                    <tr key={nw.name} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                      <td className="px-4 py-2.5">
                        <div className="font-mono font-semibold text-indigo-600 dark:text-indigo-300">{nw.name}</div>
                        {nw.alias && <div className="text-[11px] text-slate-500">{nw.alias}</div>}
                      </td>
                      <td className="px-4 py-2.5">
                        <BusinessImpactBar value={nw.min_business_impact ?? 0} />
                      </td>
                      <td className="px-4 py-2.5 font-mono text-[11px] text-slate-500">
                        <div>H: {nw.host_notification_period || '—'}</div>
                        <div>S: {nw.service_notification_period || '—'}</div>
                      </td>
                      <td className="px-4 py-2.5 font-mono text-[11px] text-slate-600 dark:text-slate-300">
                        <div>H: {(nw.host_notification_options ?? []).join(',') || '—'}</div>
                        <div>S: {(nw.service_notification_options ?? []).join(',') || '—'}</div>
                      </td>
                      <td className="px-4 py-2.5 font-mono text-[11px] text-slate-600 dark:text-slate-300">
                        {[...(nw.host_notification_commands ?? []), ...(nw.service_notification_commands ?? [])]
                          .filter((v, idx, arr) => arr.indexOf(v) === idx)
                          .join(', ') || '—'}
                      </td>
                    </tr>
                  ))
                )}
              </tbody>
            </table>
          )}

          {activeTab === 'triggers' && (
            <table className="w-full text-left text-xs">
              <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-500">
                <tr>
                  <th className="px-4 py-2.5">Trigger</th>
                  <th className="px-4 py-2.5">Status</th>
                  <th className="px-4 py-2.5">Condition</th>
                  <th className="px-4 py-2.5">Action</th>
                  <th className="px-4 py-2.5">Target / Value</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70">
                {filteredTriggers.length === 0 ? (
                  <tr>
                    <td colSpan={5} className="px-4 py-8 text-center text-slate-500">
                      No triggers match the current filter.
                    </td>
                  </tr>
                ) : (
                  filteredTriggers.map((t) => (
                    <tr key={t.name} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                      <td className="px-4 py-2.5 font-mono font-semibold text-sky-600 dark:text-sky-400">{t.name}</td>
                      <td className="px-4 py-2.5">
                        <span
                          className={`rounded border px-2 py-0.5 font-mono text-[10px] font-semibold uppercase ${
                            t.enabled
                              ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300'
                              : 'border-slate-500/30 bg-slate-500/10 text-slate-500'
                          }`}
                        >
                          {t.enabled ? 'ENABLED' : 'DISABLED'}
                        </span>
                      </td>
                      <td className="px-4 py-2.5 font-mono text-slate-700 dark:text-slate-300">{t.condition}</td>
                      <td className="px-4 py-2.5">
                        <span className="rounded border border-amber-500/30 bg-amber-500/10 px-2 py-0.5 font-mono text-[10px] font-semibold text-amber-700 dark:text-amber-300">
                          {t.action}
                        </span>
                      </td>
                      <td className="px-4 py-2.5 font-mono text-slate-600 dark:text-slate-300">
                        {t.target ? `${t.target} = ${t.value}` : t.value}
                      </td>
                    </tr>
                  ))
                )}
              </tbody>
            </table>
          )}

          {activeTab === 'modulations' && (
            <div>
              <div className="flex flex-wrap gap-2 border-b border-slate-200 dark:border-slate-800 px-4 py-2.5 text-[11px] font-mono">
                <span className="rounded bg-sky-500/10 px-2 py-0.5 text-sky-700 dark:text-sky-300">Check: {checkMods.length}</span>
                <span className="rounded bg-amber-500/10 px-2 py-0.5 text-amber-700 dark:text-amber-300">Result: {resultMods.length}</span>
                <span className="rounded bg-rose-500/10 px-2 py-0.5 text-rose-700 dark:text-rose-300">BI: {biMods.length}</span>
                <span className="rounded bg-indigo-500/10 px-2 py-0.5 text-indigo-700 dark:text-indigo-300">Macro: {macroMods.length}</span>
              </div>
              <table className="w-full text-left text-xs">
                <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-500">
                  <tr>
                    <th className="px-4 py-2.5">Kind</th>
                    <th className="px-4 py-2.5">Name</th>
                    <th className="px-4 py-2.5">Period</th>
                    <th className="px-4 py-2.5">Effect</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70">
                  {modulationRows.length === 0 ? (
                    <tr>
                      <td colSpan={4} className="px-4 py-8 text-center text-slate-500">
                        No modulations match the current filter.
                      </td>
                    </tr>
                  ) : (
                    modulationRows.map((m) => (
                      <tr key={m.id} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                        <td className="px-4 py-2.5">
                          <span className={`rounded border px-2 py-0.5 font-mono text-[10px] font-semibold uppercase ${modulationKindStyle[m.kind]}`}>
                            {m.kind}
                          </span>
                        </td>
                        <td className="px-4 py-2.5 font-mono font-semibold text-slate-900 dark:text-slate-100">{m.name}</td>
                        <td className="px-4 py-2.5 font-mono text-slate-500">{m.period}</td>
                        <td className="px-4 py-2.5 font-mono text-slate-700 dark:text-slate-300">{m.detail || '—'}</td>
                      </tr>
                    ))
                  )}
                </tbody>
              </table>
            </div>
          )}

          {activeTab === 'discovery_rules' && (
            <table className="w-full text-left text-xs">
              <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-500">
                <tr>
                  <th className="px-4 py-2.5">Rule</th>
                  <th className="px-4 py-2.5">Matches Ports</th>
                  <th className="px-4 py-2.5">Matches Banner</th>
                  <th className="px-4 py-2.5">Host Template</th>
                  <th className="px-4 py-2.5">Adds Groups / Services</th>
                  <th className="px-4 py-2.5">Realm</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70">
                {filteredDiscoveryRules.length === 0 ? (
                  <tr>
                    <td colSpan={6} className="px-4 py-8 text-center text-slate-500">
                      No discovery rules match the current filter.
                    </td>
                  </tr>
                ) : (
                  filteredDiscoveryRules.map((r) => (
                    <tr key={r.name} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                      <td className="px-4 py-2.5 font-mono font-semibold text-violet-600 dark:text-violet-300">{r.name}</td>
                      <td className="px-4 py-2.5">
                        <div className="flex flex-wrap gap-1">
                          {(r.matches_ports ?? []).length > 0
                            ? r.matches_ports!.map((p) => (
                                <span
                                  key={p}
                                  className="rounded border border-emerald-500/30 bg-emerald-500/10 px-1.5 py-0.5 font-mono text-[10px] text-emerald-700 dark:text-emerald-300"
                                >
                                  {p}
                                </span>
                              ))
                            : '—'}
                        </div>
                      </td>
                      <td className="px-4 py-2.5 font-mono text-slate-600 dark:text-slate-300">{r.matches_banner || '—'}</td>
                      <td className="px-4 py-2.5 font-mono text-sky-600 dark:text-sky-400">{r.host_template || '—'}</td>
                      <td className="px-4 py-2.5">
                        <div className="flex flex-wrap gap-1">
                          {r.add_host_groups?.map((g) => (
                            <span key={`g-${g}`} className="rounded bg-slate-200 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px]">
                              @{g}
                            </span>
                          ))}
                          {r.add_services?.map((s) => (
                            <span
                              key={`s-${s}`}
                              className="rounded border border-amber-500/30 bg-amber-500/10 px-1.5 py-0.5 font-mono text-[10px] text-amber-700 dark:text-amber-300"
                            >
                              {s}
                            </span>
                          ))}
                        </div>
                      </td>
                      <td className="px-4 py-2.5 font-mono text-slate-500">{r.realm || '—'}</td>
                    </tr>
                  ))
                )}
              </tbody>
            </table>
          )}

          {activeTab === 'realms' && (
            <table className="w-full text-left text-xs">
              <thead className="border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase tracking-wider text-slate-500">
                <tr>
                  <th className="px-4 py-2.5">Realm</th>
                  <th className="px-4 py-2.5">Default</th>
                  <th className="px-4 py-2.5">Sub-Realms / Members</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70">
                {filteredRealms.length === 0 ? (
                  <tr>
                    <td colSpan={3} className="px-4 py-8 text-center text-slate-500">
                      No realms match the current filter.
                    </td>
                  </tr>
                ) : (
                  filteredRealms.map((r) => (
                    <tr key={r.name} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                      <td className="px-4 py-2.5 font-mono font-semibold text-sky-600 dark:text-sky-400">{r.name}</td>
                      <td className="px-4 py-2.5">
                        {r.default ? (
                          <span className="rounded border border-emerald-500/30 bg-emerald-500/10 px-2 py-0.5 font-mono text-[10px] font-semibold text-emerald-700 dark:text-emerald-300">
                            DEFAULT
                          </span>
                        ) : (
                          <span className="text-slate-500">—</span>
                        )}
                      </td>
                      <td className="px-4 py-2.5">
                        {r.realm_members && r.realm_members.length > 0 ? (
                          <div className="flex flex-wrap gap-1">
                            {r.realm_members.map((m) => (
                              <span key={m} className="rounded bg-slate-200 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px]">
                                {m}
                              </span>
                            ))}
                          </div>
                        ) : (
                          <span className="text-slate-500">—</span>
                        )}
                      </td>
                    </tr>
                  ))
                )}
              </tbody>
            </table>
          )}

          {activeTab === 'deps_escalations' && (
            <div className="divide-y divide-slate-200 dark:divide-slate-800">
              {/* Host Dependencies */}
              <div className="p-4 space-y-2">
                <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-500">
                  Host Dependencies ({filteredHostDeps.length})
                </h3>
                {filteredHostDeps.length === 0 ? (
                  <div className="text-xs text-slate-500">None matching filter.</div>
                ) : (
                  <div className="space-y-1.5">
                    {filteredHostDeps.map((d, i) => (
                      <div
                        key={i}
                        className="flex flex-wrap items-center justify-between gap-2 rounded-lg bg-slate-50 dark:bg-slate-950/60 px-3 py-2 font-mono text-xs"
                      >
                        <span>
                          <span className="font-semibold text-sky-600 dark:text-sky-400">{d.host_name}</span> →{' '}
                          <span className="font-semibold">{d.dependent_host_name}</span>
                        </span>
                        <span className="text-[11px] text-slate-500">
                          exec=[{(d.execution_failure_criteria ?? []).join(',') || '—'}] · notif=[
                          {(d.notification_failure_criteria ?? []).join(',') || '—'}] · period={d.dependency_period || '24x7'}
                        </span>
                      </div>
                    ))}
                  </div>
                )}
              </div>

              {/* Service Dependencies */}
              <div className="p-4 space-y-2">
                <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-500">
                  Service Dependencies ({filteredServiceDeps.length})
                </h3>
                {filteredServiceDeps.length === 0 ? (
                  <div className="text-xs text-slate-500">None matching filter.</div>
                ) : (
                  <div className="space-y-1.5">
                    {filteredServiceDeps.map((d, i) => (
                      <div
                        key={i}
                        className="flex flex-wrap items-center justify-between gap-2 rounded-lg bg-slate-50 dark:bg-slate-950/60 px-3 py-2 font-mono text-xs"
                      >
                        <span>
                          <span className="font-semibold text-sky-600 dark:text-sky-400">
                            {d.host_name}/{d.service_description}
                          </span>{' '}
                          →{' '}
                          <span className="font-semibold">
                            {d.dependent_host_name}/{d.dependent_service_description}
                          </span>
                        </span>
                        <span className="text-[11px] text-slate-500">
                          exec=[{(d.execution_failure_criteria ?? []).join(',') || '—'}] · notif=[
                          {(d.notification_failure_criteria ?? []).join(',') || '—'}] · period={d.dependency_period || '24x7'}
                        </span>
                      </div>
                    ))}
                  </div>
                )}
              </div>

              {/* Service Escalations */}
              <div className="p-4 space-y-2">
                <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-500">
                  Service Escalations ({filteredServiceEscs.length})
                </h3>
                {filteredServiceEscs.length === 0 ? (
                  <div className="text-xs text-slate-500">None matching filter.</div>
                ) : (
                  <div className="space-y-1.5">
                    {filteredServiceEscs.map((e, i) => (
                      <div
                        key={i}
                        className="flex flex-wrap items-center justify-between gap-2 rounded-lg bg-slate-50 dark:bg-slate-950/60 px-3 py-2 font-mono text-xs"
                      >
                        <span className="font-semibold text-amber-600 dark:text-amber-300">
                          {e.host_name}/{e.service_description} (#{e.first_notification}..
                          {e.last_notification === 0 ? '∞' : `#${e.last_notification}`})
                        </span>
                        <span className="text-[11px] text-slate-500">
                          period={e.escalation_period || '24x7'} · contacts={[...(e.contacts ?? []), ...(e.contact_groups ?? []).map((g) => `@${g}`)].join(', ') || '—'}
                        </span>
                      </div>
                    ))}
                  </div>
                )}
              </div>
            </div>
          )}
        </div>
      </section>
    </div>
  );
};
