// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import { Link } from 'react-router-dom';
import { Search } from 'lucide-react';
import { formatGoDuration, type ConfigObjectsResponse } from '../../api/types';
import { BusinessImpactBar } from '../StateBadge';
import { useVirtualList } from '../../hooks/useVirtualList';
import {
  MODULATION_KIND_STYLES,
  matchesSearch,
  summarizeTimePeriod,
  type BrowserTab,
  type ModulationRow,
} from './ConfigTabs';

interface Props {
  cfg: ConfigObjectsResponse | undefined;
}

interface VirtualTableProps<T> {
  items: T[];
  colCount: number;
  emptyText: string;
  headers: React.ReactNode;
  estimateSize?: number;
  renderRow: (item: T, index: number) => React.ReactNode;
}

function VirtualConfigTable<T>({
  items,
  colCount,
  emptyText,
  headers,
  estimateSize = 48,
  renderRow,
}: VirtualTableProps<T>) {
  const { scrollRef, virtualItems, paddingTop, paddingBottom } = useVirtualList({
    count: items.length,
    estimateSize,
    overscan: 8,
  });

  return (
    <div ref={scrollRef} className="max-h-[520px] overflow-auto">
      <table className="w-full text-left text-xs">
        <thead className="sticky top-0 z-10 border-b border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 text-[11px] uppercase tracking-wider text-slate-500">
          {headers}
        </thead>
        <tbody className="divide-y divide-slate-200 dark:divide-slate-800/70">
          {items.length === 0 ? (
            <tr>
              <td colSpan={colCount} className="px-4 py-8 text-center text-slate-500">
                {emptyText}
              </td>
            </tr>
          ) : (
            <>
              {paddingTop > 0 && (
                <tr aria-hidden="true">
                  <td colSpan={colCount} style={{ height: `${paddingTop}px`, padding: 0 }} />
                </tr>
              )}
              {virtualItems.map((vItem) => {
                const item = items[vItem.index];
                if (item === undefined) return null;
                return renderRow(item, vItem.index);
              })}
              {paddingBottom > 0 && (
                <tr aria-hidden="true">
                  <td colSpan={colCount} style={{ height: `${paddingBottom}px`, padding: 0 }} />
                </tr>
              )}
            </>
          )}
        </tbody>
      </table>
    </div>
  );
}

export const ObjectBrowser: React.FC<Props> = ({ cfg }) => {
  const [activeTab, setActiveTab] = useState<BrowserTab>('hosts');
  const [search, setSearch] = useState('');

  const hosts = useMemo(() => cfg?.hosts ?? [], [cfg?.hosts]);
  const services = useMemo(() => cfg?.services ?? [], [cfg?.services]);
  const commands = useMemo(() => cfg?.commands ?? [], [cfg?.commands]);
  const timePeriods = useMemo(() => cfg?.time_periods ?? [], [cfg?.time_periods]);
  const contacts = useMemo(() => cfg?.contacts ?? [], [cfg?.contacts]);
  const notificationWays = useMemo(() => cfg?.notification_ways ?? [], [cfg?.notification_ways]);
  const triggers = useMemo(() => cfg?.triggers ?? [], [cfg?.triggers]);
  const checkMods = useMemo(() => cfg?.check_modulations ?? [], [cfg?.check_modulations]);
  const resultMods = useMemo(() => cfg?.result_modulations ?? [], [cfg?.result_modulations]);
  const biMods = useMemo(
    () => cfg?.business_impact_modulations ?? [],
    [cfg?.business_impact_modulations],
  );
  const macroMods = useMemo(() => cfg?.macro_modulations ?? [], [cfg?.macro_modulations]);
  const discoveryRules = useMemo(() => cfg?.discovery_rules ?? [], [cfg?.discovery_rules]);
  const realms = useMemo(() => cfg?.realms ?? [], [cfg?.realms]);
  const hostDeps = useMemo(() => cfg?.host_dependencies ?? [], [cfg?.host_dependencies]);
  const serviceDeps = useMemo(() => cfg?.service_dependencies ?? [], [cfg?.service_dependencies]);
  const serviceEscs = useMemo(() => cfg?.service_escalations ?? [], [cfg?.service_escalations]);

  const totalModulations =
    checkMods.length + resultMods.length + biMods.length + macroMods.length;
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
        matchesSearch(q, [
          t.name,
          t.condition,
          t.action,
          t.target,
          t.value,
          t.enabled ? 'enabled' : 'disabled',
        ]),
      ),
    [triggers, q],
  );

  const modulationRows = useMemo(() => {
    const rows: ModulationRow[] = [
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

  return (
    <section className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 overflow-hidden">
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-slate-200 dark:border-slate-800 px-5 py-4">
        <div>
          <h2 className="text-base font-semibold">Compiled Object Browser</h2>
          <p className="text-xs text-slate-500 dark:text-slate-400">
            Inspect compiled Nagios/Shinken definitions active in the Arbiter snapshot.
          </p>
        </div>
        <div className="relative w-full sm:w-72">
          <Search className="absolute left-3 top-2.5 h-3.5 w-3.5 text-slate-400" aria-hidden="true" />
          <input
            aria-label="Filter compiled objects"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder="Filter compiled objects…"
            className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 pl-8 pr-3 py-1.5 text-xs focus:border-sky-500 focus:outline-none"
          />
        </div>
      </div>

      {/* Category Tabs */}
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
                activeTab === tab.id
                  ? 'bg-white/20 text-white'
                  : 'bg-slate-200 dark:bg-slate-800 text-slate-600 dark:text-slate-400'
              }`}
            >
              {tab.count}
            </span>
          </button>
        ))}
      </div>

      {/* Virtualized Tab Panels */}
      <div>
        {activeTab === 'hosts' && (
          <VirtualConfigTable
            items={filteredHosts}
            colCount={7}
            emptyText="No hosts match the current filter."
            headers={
              <tr>
                <th className="px-4 py-2.5">Host</th>
                <th className="px-4 py-2.5">Address</th>
                <th className="px-4 py-2.5">Realm</th>
                <th className="px-4 py-2.5">Check Command</th>
                <th className="px-4 py-2.5">Interval</th>
                <th className="px-4 py-2.5">BI</th>
                <th className="px-4 py-2.5">Parents / Groups / Modulations</th>
              </tr>
            }
            renderRow={(h) => {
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
                  <td className="px-4 py-2.5 font-mono text-slate-600 dark:text-slate-300">
                    {h.address}
                  </td>
                  <td className="px-4 py-2.5 font-mono text-slate-500">{h.realm || '—'}</td>
                  <td className="px-4 py-2.5 font-mono text-slate-600 dark:text-slate-300">
                    <div>{h.check_command || '—'}</div>
                    {h.event_handler && (
                      <div className="text-[10px] text-amber-600 dark:text-amber-400">
                        handler: {h.event_handler}
                      </div>
                    )}
                  </td>
                  <td className="px-4 py-2.5 font-mono text-[11px] text-slate-500 tabular-nums">
                    {formatGoDuration(h.check_interval)}
                  </td>
                  <td className="px-4 py-2.5">
                    <BusinessImpactBar value={h.business_impact ?? 0} />
                  </td>
                  <td className="px-4 py-2.5">
                    <div className="flex flex-wrap gap-1">
                      {h.parents?.map((p) => (
                        <span
                          key={`p-${p}`}
                          className="rounded bg-slate-200 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px]"
                        >
                          parent:{p}
                        </span>
                      ))}
                      {h.host_groups?.map((g) => (
                        <span
                          key={`g-${g}`}
                          className="rounded bg-sky-500/10 px-1.5 py-0.5 font-mono text-[10px] text-sky-700 dark:text-sky-300"
                        >
                          @{g}
                        </span>
                      ))}
                      {mods.map((m) => (
                        <span
                          key={`m-${m}`}
                          className="rounded bg-indigo-500/15 px-1.5 py-0.5 font-mono text-[10px] text-indigo-700 dark:text-indigo-300"
                        >
                          mod:{m}
                        </span>
                      ))}
                    </div>
                  </td>
                </tr>
              );
            }}
          />
        )}

        {activeTab === 'services' && (
          <VirtualConfigTable
            items={filteredServices}
            colCount={6}
            emptyText="No services match the current filter."
            headers={
              <tr>
                <th className="px-4 py-2.5">Service</th>
                <th className="px-4 py-2.5">Realm</th>
                <th className="px-4 py-2.5">Check Command / BP Rule</th>
                <th className="px-4 py-2.5">Interval</th>
                <th className="px-4 py-2.5">Period</th>
                <th className="px-4 py-2.5">BI</th>
              </tr>
            }
            renderRow={(s) => (
              <tr
                key={`${s.host_name}/${s.description}`}
                className="hover:bg-slate-50 dark:hover:bg-slate-800/40"
              >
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
                <td className="px-4 py-2.5 font-mono text-[11px] text-slate-500 tabular-nums">
                  {formatGoDuration(s.check_interval)}
                </td>
                <td className="px-4 py-2.5 font-mono text-slate-500">{s.check_period || '—'}</td>
                <td className="px-4 py-2.5">
                  <BusinessImpactBar value={s.business_impact ?? 0} />
                </td>
              </tr>
            )}
          />
        )}

        {activeTab === 'commands' && (
          <VirtualConfigTable
            items={filteredCommands}
            colCount={2}
            emptyText="No commands match the current filter."
            estimateSize={40}
            headers={
              <tr>
                <th className="px-4 py-2.5">Command Name</th>
                <th className="px-4 py-2.5">Command Line</th>
              </tr>
            }
            renderRow={(c) => (
              <tr key={c.name} className="font-mono hover:bg-slate-50 dark:hover:bg-slate-800/40">
                <td className="px-4 py-2.5 font-semibold text-sky-600 dark:text-sky-400 whitespace-nowrap">
                  {c.name}
                </td>
                <td className="px-4 py-2.5 text-slate-700 dark:text-slate-300 break-all">
                  {c.command_line}
                </td>
              </tr>
            )}
          />
        )}

        {activeTab === 'time_periods' && (
          <VirtualConfigTable
            items={filteredTimePeriods}
            colCount={4}
            emptyText="No time periods match the current filter."
            headers={
              <tr>
                <th className="px-4 py-2.5">Name</th>
                <th className="px-4 py-2.5">Alias</th>
                <th className="px-4 py-2.5">Windows</th>
                <th className="px-4 py-2.5">Exceptions / Excludes</th>
              </tr>
            }
            renderRow={(tp) => (
              <tr key={tp.name} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                <td className="px-4 py-2.5 font-mono font-semibold text-sky-600 dark:text-sky-400">
                  {tp.name}
                </td>
                <td className="px-4 py-2.5 text-slate-600 dark:text-slate-300">
                  {tp.alias || '—'}
                </td>
                <td className="px-4 py-2.5 font-mono text-[11px] text-slate-600 dark:text-slate-300">
                  {summarizeTimePeriod(tp)}
                </td>
                <td className="px-4 py-2.5 font-mono text-[11px] text-slate-500 space-y-1">
                  {tp.exceptions?.map((ex, i) => (
                    <div key={i}>{ex.raw || ex.kind}</div>
                  ))}
                  {tp.exclude && tp.exclude.length > 0 && (
                    <div className="text-amber-600 dark:text-amber-400">
                      exclude: {tp.exclude.join(', ')}
                    </div>
                  )}
                  {(!tp.exceptions || tp.exceptions.length === 0) &&
                    (!tp.exclude || tp.exclude.length === 0) &&
                    '—'}
                </td>
              </tr>
            )}
          />
        )}

        {activeTab === 'contacts' && (
          <VirtualConfigTable
            items={filteredContacts}
            colCount={5}
            emptyText="No contacts match the current filter."
            headers={
              <tr>
                <th className="px-4 py-2.5">Contact</th>
                <th className="px-4 py-2.5">Email</th>
                <th className="px-4 py-2.5">Notification Periods</th>
                <th className="px-4 py-2.5">Commands</th>
                <th className="px-4 py-2.5">Groups</th>
              </tr>
            }
            renderRow={(c) => (
              <tr key={c.name} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                <td className="px-4 py-2.5">
                  <div className="font-mono font-semibold text-sky-600 dark:text-sky-400">
                    {c.name}
                  </div>
                  {c.alias && <div className="text-[11px] text-slate-500">{c.alias}</div>}
                </td>
                <td className="px-4 py-2.5 font-mono text-slate-600 dark:text-slate-300">
                  {c.email || '—'}
                </td>
                <td className="px-4 py-2.5 font-mono text-[11px] text-slate-500">
                  <div>H: {c.host_notification_period || '—'}</div>
                  <div>S: {c.service_notification_period || '—'}</div>
                </td>
                <td className="px-4 py-2.5 font-mono text-[11px] text-slate-600 dark:text-slate-300">
                  {[
                    ...(c.host_notification_commands ?? []),
                    ...(c.service_notification_commands ?? []),
                  ]
                    .filter((v, idx, arr) => arr.indexOf(v) === idx)
                    .join(', ') || '—'}
                </td>
                <td className="px-4 py-2.5">
                  {(c.contact_groups && c.contact_groups.length > 0) ||
                  (c.notification_ways && c.notification_ways.length > 0) ? (
                    <div className="flex flex-wrap gap-1">
                      {c.contact_groups?.map((g) => (
                        <span
                          key={g}
                          className="rounded bg-slate-200 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px]"
                        >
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
            )}
          />
        )}

        {activeTab === 'notification_ways' && (
          <VirtualConfigTable
            items={filteredNotificationWays}
            colCount={5}
            emptyText="No notification ways match the current filter."
            headers={
              <tr>
                <th className="px-4 py-2.5">Notification Way</th>
                <th className="px-4 py-2.5">Min BI</th>
                <th className="px-4 py-2.5">Periods</th>
                <th className="px-4 py-2.5">Options</th>
                <th className="px-4 py-2.5">Commands</th>
              </tr>
            }
            renderRow={(nw) => (
              <tr key={nw.name} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                <td className="px-4 py-2.5">
                  <div className="font-mono font-semibold text-indigo-600 dark:text-indigo-300">
                    {nw.name}
                  </div>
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
                  {[
                    ...(nw.host_notification_commands ?? []),
                    ...(nw.service_notification_commands ?? []),
                  ]
                    .filter((v, idx, arr) => arr.indexOf(v) === idx)
                    .join(', ') || '—'}
                </td>
              </tr>
            )}
          />
        )}

        {activeTab === 'triggers' && (
          <VirtualConfigTable
            items={filteredTriggers}
            colCount={5}
            emptyText="No triggers match the current filter."
            headers={
              <tr>
                <th className="px-4 py-2.5">Trigger</th>
                <th className="px-4 py-2.5">Status</th>
                <th className="px-4 py-2.5">Condition</th>
                <th className="px-4 py-2.5">Action</th>
                <th className="px-4 py-2.5">Target / Value</th>
              </tr>
            }
            renderRow={(t) => (
              <tr key={t.name} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                <td className="px-4 py-2.5 font-mono font-semibold text-sky-600 dark:text-sky-400">
                  {t.name}
                </td>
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
                <td className="px-4 py-2.5 font-mono text-slate-700 dark:text-slate-300">
                  {t.condition}
                </td>
                <td className="px-4 py-2.5">
                  <span className="rounded border border-amber-500/30 bg-amber-500/10 px-2 py-0.5 font-mono text-[10px] font-semibold text-amber-700 dark:text-amber-300">
                    {t.action}
                  </span>
                </td>
                <td className="px-4 py-2.5 font-mono text-slate-600 dark:text-slate-300">
                  {t.target ? `${t.target} = ${t.value}` : t.value}
                </td>
              </tr>
            )}
          />
        )}

        {activeTab === 'modulations' && (
          <div>
            <div className="flex flex-wrap gap-2 border-b border-slate-200 dark:border-slate-800 px-4 py-2.5 text-[11px] font-mono">
              <span className="rounded bg-sky-500/10 px-2 py-0.5 text-sky-700 dark:text-sky-300">
                Check: {checkMods.length}
              </span>
              <span className="rounded bg-amber-500/10 px-2 py-0.5 text-amber-700 dark:text-amber-300">
                Result: {resultMods.length}
              </span>
              <span className="rounded bg-rose-500/10 px-2 py-0.5 text-rose-700 dark:text-rose-300">
                BI: {biMods.length}
              </span>
              <span className="rounded bg-indigo-500/10 px-2 py-0.5 text-indigo-700 dark:text-indigo-300">
                Macro: {macroMods.length}
              </span>
            </div>
            <VirtualConfigTable
              items={modulationRows}
              colCount={4}
              emptyText="No modulations match the current filter."
              estimateSize={40}
              headers={
                <tr>
                  <th className="px-4 py-2.5">Kind</th>
                  <th className="px-4 py-2.5">Name</th>
                  <th className="px-4 py-2.5">Period</th>
                  <th className="px-4 py-2.5">Effect</th>
                </tr>
              }
              renderRow={(m) => (
                <tr key={m.id} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                  <td className="px-4 py-2.5">
                    <span
                      className={`rounded border px-2 py-0.5 font-mono text-[10px] font-semibold uppercase ${MODULATION_KIND_STYLES[m.kind]}`}
                    >
                      {m.kind}
                    </span>
                  </td>
                  <td className="px-4 py-2.5 font-mono font-semibold text-slate-900 dark:text-slate-100">
                    {m.name}
                  </td>
                  <td className="px-4 py-2.5 font-mono text-slate-500">{m.period}</td>
                  <td className="px-4 py-2.5 font-mono text-slate-700 dark:text-slate-300">
                    {m.detail || '—'}
                  </td>
                </tr>
              )}
            />
          </div>
        )}

        {activeTab === 'discovery_rules' && (
          <VirtualConfigTable
            items={filteredDiscoveryRules}
            colCount={6}
            emptyText="No discovery rules match the current filter."
            headers={
              <tr>
                <th className="px-4 py-2.5">Rule</th>
                <th className="px-4 py-2.5">Matches Ports</th>
                <th className="px-4 py-2.5">Matches Banner</th>
                <th className="px-4 py-2.5">Host Template</th>
                <th className="px-4 py-2.5">Adds Groups / Services</th>
                <th className="px-4 py-2.5">Realm</th>
              </tr>
            }
            renderRow={(r) => (
              <tr key={r.name} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                <td className="px-4 py-2.5 font-mono font-semibold text-violet-600 dark:text-violet-300">
                  {r.name}
                </td>
                <td className="px-4 py-2.5">
                  <div className="flex flex-wrap gap-1">
                    {r.matches_ports && r.matches_ports.length > 0
                      ? r.matches_ports.map((p) => (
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
                <td className="px-4 py-2.5 font-mono text-slate-600 dark:text-slate-300">
                  {r.matches_banner || '—'}
                </td>
                <td className="px-4 py-2.5 font-mono text-sky-600 dark:text-sky-400">
                  {r.host_template || '—'}
                </td>
                <td className="px-4 py-2.5">
                  <div className="flex flex-wrap gap-1">
                    {r.add_host_groups?.map((g) => (
                      <span
                        key={`g-${g}`}
                        className="rounded bg-slate-200 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px]"
                      >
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
            )}
          />
        )}

        {activeTab === 'realms' && (
          <VirtualConfigTable
            items={filteredRealms}
            colCount={3}
            emptyText="No realms match the current filter."
            estimateSize={40}
            headers={
              <tr>
                <th className="px-4 py-2.5">Realm</th>
                <th className="px-4 py-2.5">Default</th>
                <th className="px-4 py-2.5">Sub-Realms / Members</th>
              </tr>
            }
            renderRow={(r) => (
              <tr key={r.name} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                <td className="px-4 py-2.5 font-mono font-semibold text-sky-600 dark:text-sky-400">
                  {r.name}
                </td>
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
                        <span
                          key={m}
                          className="rounded bg-slate-200 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px]"
                        >
                          {m}
                        </span>
                      ))}
                    </div>
                  ) : (
                    <span className="text-slate-500">—</span>
                  )}
                </td>
              </tr>
            )}
          />
        )}

        {activeTab === 'deps_escalations' && (
          <div className="divide-y divide-slate-200 dark:divide-slate-800">
            <div className="p-4 space-y-2">
              <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-500">
                Host Dependencies ({filteredHostDeps.length})
              </h3>
              {filteredHostDeps.length === 0 ? (
                <div className="text-xs text-slate-500">None matching filter.</div>
              ) : (
                <div className="space-y-1.5 max-h-60 overflow-y-auto">
                  {filteredHostDeps.map((d, i) => (
                    <div
                      key={i}
                      className="flex flex-wrap items-center justify-between gap-2 rounded-lg bg-slate-50 dark:bg-slate-950/60 px-3 py-2 font-mono text-xs"
                    >
                      <span>
                        <span className="font-semibold text-sky-600 dark:text-sky-400">
                          {d.host_name}
                        </span>{' '}
                        → <span className="font-semibold">{d.dependent_host_name}</span>
                      </span>
                      <span className="text-[11px] text-slate-500">
                        exec=[{(d.execution_failure_criteria ?? []).join(',') || '—'}] · notif=[
                        {(d.notification_failure_criteria ?? []).join(',') || '—'}] · period=
                        {d.dependency_period || '24x7'}
                      </span>
                    </div>
                  ))}
                </div>
              )}
            </div>

            <div className="p-4 space-y-2">
              <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-500">
                Service Dependencies ({filteredServiceDeps.length})
              </h3>
              {filteredServiceDeps.length === 0 ? (
                <div className="text-xs text-slate-500">None matching filter.</div>
              ) : (
                <div className="space-y-1.5 max-h-60 overflow-y-auto">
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
                        {(d.notification_failure_criteria ?? []).join(',') || '—'}] · period=
                        {d.dependency_period || '24x7'}
                      </span>
                    </div>
                  ))}
                </div>
              )}
            </div>

            <div className="p-4 space-y-2">
              <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-500">
                Service Escalations ({filteredServiceEscs.length})
              </h3>
              {filteredServiceEscs.length === 0 ? (
                <div className="text-xs text-slate-500">None matching filter.</div>
              ) : (
                <div className="space-y-1.5 max-h-60 overflow-y-auto">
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
                        period={e.escalation_period || '24x7'} · contacts=
                        {[
                          ...(e.contacts ?? []),
                          ...(e.contact_groups ?? []).map((g) => `@${g}`),
                        ].join(', ') || '—'}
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
  );
};
