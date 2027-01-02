// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo, useState } from 'react';
import { FileCode2, Search } from 'lucide-react';
import { getErrorMessage } from '../../api/client';
import { enterpriseApi } from '../../api/enterprise';
import type { ConfigObjectsResponse } from '../../api/types';
import { useDebouncedValue } from '../../hooks/useDebouncedValue';
import { assertNever } from '../../utils/assertNever';
import { ToastBanner, type ToastNotice } from '../ToastBanner';
import { matchesSearch, summarizeTimePeriod, type BrowserTab, type ModulationRow } from './ConfigTabs';
import { HostsTab } from './tabs/HostsTab';
import { ServicesTab } from './tabs/ServicesTab';
import { CommandsTab } from './tabs/CommandsTab';
import { TimePeriodsTab } from './tabs/TimePeriodsTab';
import { ContactsTab } from './tabs/ContactsTab';
import { NotificationWaysTab } from './tabs/NotificationWaysTab';
import { TriggersTab } from './tabs/TriggersTab';
import { ModulationsTab } from './tabs/ModulationsTab';
import { DiscoveryRulesTab } from './tabs/DiscoveryRulesTab';
import { RealmsTab } from './tabs/RealmsTab';
import { DepsEscalationsTab } from './tabs/DepsEscalationsTab';
import { HostGroupsTab, ServiceGroupsTab } from './tabs/GroupsTab';
import { t, useTranslate } from '../../i18n/i18n';

export interface ProvenanceLookup {
  readonly type: string;
  readonly name?: string;
  readonly host?: string;
  readonly service?: string;
  readonly label: string;
}

interface Props {
  cfg: ConfigObjectsResponse | undefined;
  onOpenSourceFile?: (file: string, line?: number) => void;
}

export const ObjectBrowser: React.FC<Props> = ({ cfg, onOpenSourceFile }) => {
  const [activeTab, setActiveTab] = useState<BrowserTab>('hosts');
  const [search, setSearch] = useState('');
  const [locatingKey, setLocatingKey] = useState<string | null>(null);
  const [provNotice, setProvNotice] = useState<ToastNotice | null>(null);
  const debouncedSearch = useDebouncedValue(search, 200);
  const translate = useTranslate();

  const locateSource = async (lookup: ProvenanceLookup) => {
    if (!onOpenSourceFile) return;
    const key = `${lookup.type}:${lookup.host ?? ''}:${lookup.service ?? ''}:${lookup.name ?? ''}`;
    setLocatingKey(key);
    setProvNotice(null);
    try {
      const prov = await enterpriseApi.configProvenance({
        type: lookup.type,
        name: lookup.name,
        host: lookup.host,
        service: lookup.service,
      });
      if (!prov.file) {
        setProvNotice({
          kind: 'error',
          message: t('Source file not available for {name}.', { name: lookup.label }),
        });
        return;
      }
      onOpenSourceFile(prov.file, prov.line > 0 ? prov.line : undefined);
    } catch (err) {
      setProvNotice({
        kind: 'error',
        message: getErrorMessage(
          err,
          t('Could not locate source file for {name}.', { name: lookup.label }),
        ),
      });
    } finally {
      setLocatingKey((cur) => (cur === key ? null : cur));
    }
  };

  const handleOpenSource = onOpenSourceFile
    ? (lookup: ProvenanceLookup) => {
        void locateSource(lookup);
      }
    : undefined;

  const hosts = useMemo(() => cfg?.hosts ?? [], [cfg?.hosts]);
  const services = useMemo(() => cfg?.services ?? [], [cfg?.services]);
  const hostGroups = useMemo(() => cfg?.host_groups ?? [], [cfg?.host_groups]);
  const serviceGroups = useMemo(() => cfg?.service_groups ?? [], [cfg?.service_groups]);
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
  const hostEscs = useMemo(() => cfg?.host_escalations ?? [], [cfg?.host_escalations]);
  const serviceEscs = useMemo(() => cfg?.service_escalations ?? [], [cfg?.service_escalations]);

  const totalModulations =
    checkMods.length + resultMods.length + biMods.length + macroMods.length;
  const totalDepsEscs =
    hostDeps.length + serviceDeps.length + hostEscs.length + serviceEscs.length;

  const tabs: Array<{ id: BrowserTab; label: string; count: number }> = [
    { id: 'hosts', label: t('Hosts'), count: hosts.length },
    { id: 'services', label: t('Services'), count: services.length },
    { id: 'host_groups', label: t('Hostgroups'), count: hostGroups.length },
    { id: 'service_groups', label: t('Servicegroups'), count: serviceGroups.length },
    { id: 'commands', label: t('Commands'), count: commands.length },
    { id: 'time_periods', label: t('TimePeriods'), count: timePeriods.length },
    { id: 'contacts', label: t('Contacts'), count: contacts.length },
    { id: 'notification_ways', label: t('Notification Ways'), count: notificationWays.length },
    { id: 'triggers', label: t('Triggers'), count: triggers.length },
    { id: 'modulations', label: t('Modulations'), count: totalModulations },
    { id: 'discovery_rules', label: t('Discovery Rules'), count: discoveryRules.length },
    { id: 'realms', label: t('Realms'), count: realms.length },
    { id: 'deps_escalations', label: t('Dependencies & Escalations'), count: totalDepsEscs },
  ];

  const q = debouncedSearch.trim();

  const filteredHosts = useMemo(
    () =>
      activeTab === 'hosts'
        ? hosts.filter((h) =>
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
          )
        : [],
    [activeTab, hosts, q],
  );

  const filteredServices = useMemo(
    () =>
      activeTab === 'services'
        ? services.filter((s) =>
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
          )
        : [],
    [activeTab, services, q],
  );

  const filteredHostGroups = useMemo(
    () =>
      activeTab === 'host_groups'
        ? hostGroups.filter((g) =>
            matchesSearch(q, [g.name, g.alias, g.members, g.hostgroup_members]),
          )
        : [],
    [activeTab, hostGroups, q],
  );

  const filteredServiceGroups = useMemo(
    () =>
      activeTab === 'service_groups'
        ? serviceGroups.filter((g) =>
            matchesSearch(q, [
              g.name,
              g.alias,
              g.servicegroup_members,
              ...(g.members?.map((m) => `${m.host_name} ${m.description}`) ?? []),
            ]),
          )
        : [],
    [activeTab, serviceGroups, q],
  );

  const filteredCommands = useMemo(
    () =>
      activeTab === 'commands'
        ? commands.filter((c) => matchesSearch(q, [c.name, c.command_line]))
        : [],
    [activeTab, commands, q],
  );

  const filteredTimePeriods = useMemo(
    () =>
      activeTab === 'time_periods'
        ? timePeriods.filter((tp) =>
            matchesSearch(q, [
              tp.name,
              tp.alias,
              tp.exclude,
              summarizeTimePeriod(tp, translate),
              ...(tp.exceptions?.map((e) => e.raw || e.kind) ?? []),
            ]),
          )
        : [],
    [activeTab, timePeriods, q, translate],
  );

  const filteredContacts = useMemo(
    () =>
      activeTab === 'contacts'
        ? contacts.filter((c) =>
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
          )
        : [],
    [activeTab, contacts, q],
  );

  const filteredNotificationWays = useMemo(
    () =>
      activeTab === 'notification_ways'
        ? notificationWays.filter((nw) =>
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
          )
        : [],
    [activeTab, notificationWays, q],
  );

  const filteredTriggers = useMemo(
    () =>
      activeTab === 'triggers'
        ? triggers.filter((t) =>
            matchesSearch(q, [
              t.name,
              t.condition,
              t.action,
              t.target,
              t.value,
              t.enabled ? 'enabled' : 'disabled',
            ]),
          )
        : [],
    [activeTab, triggers, q],
  );

  const modulationRows = useMemo(() => {
    if (activeTab !== 'modulations') return [];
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
        detail: `exit [${m.exit_codes_match.join(', ')}] → ${m.exit_code_modulation}`,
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
        detail: Object.entries(m.macros)
          .map(([k, v]) => `${k}=${v}`)
          .join(', '),
      })),
    ];
    return rows.filter((r) => matchesSearch(q, [r.kind, r.name, r.period, r.detail]));
  }, [activeTab, checkMods, resultMods, biMods, macroMods, q]);

  const filteredDiscoveryRules = useMemo(
    () =>
      activeTab === 'discovery_rules'
        ? discoveryRules.filter((r) =>
            matchesSearch(q, [
              r.name,
              r.matches_ports,
              r.matches_banner,
              r.host_template,
              r.add_host_groups,
              r.add_services,
              r.realm,
            ]),
          )
        : [],
    [activeTab, discoveryRules, q],
  );

  const filteredRealms = useMemo(
    () =>
      activeTab === 'realms'
        ? realms.filter((r) => matchesSearch(q, [r.name, r.realm_members, r.default ? 'default' : '']))
        : [],
    [activeTab, realms, q],
  );

  const filteredHostDeps = useMemo(
    () =>
      activeTab === 'deps_escalations'
        ? hostDeps.filter((d) =>
            matchesSearch(q, [
              d.host_name,
              d.dependent_host_name,
              d.dependency_period,
              d.execution_failure_criteria,
              d.notification_failure_criteria,
            ]),
          )
        : [],
    [activeTab, hostDeps, q],
  );

  const filteredServiceDeps = useMemo(
    () =>
      activeTab === 'deps_escalations'
        ? serviceDeps.filter((d) =>
            matchesSearch(q, [
              d.host_name,
              d.service_description,
              d.dependent_host_name,
              d.dependent_service_description,
              d.dependency_period,
              d.execution_failure_criteria,
              d.notification_failure_criteria,
            ]),
          )
        : [],
    [activeTab, serviceDeps, q],
  );

  const filteredHostEscs = useMemo(
    () =>
      activeTab === 'deps_escalations'
        ? hostEscs.filter((e) =>
            matchesSearch(q, [
              e.host_name,
              e.escalation_period,
              e.escalation_options,
              e.contacts,
              e.contact_groups,
            ]),
          )
        : [],
    [activeTab, hostEscs, q],
  );

  const filteredServiceEscs = useMemo(
    () =>
      activeTab === 'deps_escalations'
        ? serviceEscs.filter((e) =>
            matchesSearch(q, [
              e.host_name,
              e.service_description,
              e.escalation_period,
              e.escalation_options,
              e.contacts,
              e.contact_groups,
            ]),
          )
        : [],
    [activeTab, serviceEscs, q],
  );

  return (
    <section className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 overflow-hidden">
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-slate-200 dark:border-slate-800 px-5 py-4">
        <div>
          <h2 className="text-base font-semibold">{t('Compiled Object Browser')}</h2>
          <p className="text-xs text-slate-600 dark:text-slate-400">
            {t('Inspect compiled Nagios/Shinken definitions active in the Arbiter snapshot.')}
          </p>
        </div>
        <div className="relative w-full sm:w-72">
          <Search className="absolute left-3 top-2.5 h-3.5 w-3.5 text-slate-400" aria-hidden="true" />
          <input
            aria-label={t('Filter compiled objects')}
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder={t('Filter compiled objects…')}
            className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-950 pl-8 pr-3 py-1.5 text-xs focus:border-sky-500 focus:outline-none"
          />
        </div>
      </div>

      {/* Category Tabs */}
      <div
        role="tablist"
        aria-label={t('Compiled object categories')}
        className="flex flex-wrap gap-1.5 border-b border-slate-200 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-950/40 px-4 py-2.5"
      >
        {tabs.map((tab) => (
          <button
            key={tab.id}
            id={`object-tab-${tab.id}`}
            type="button"
            role="tab"
            aria-selected={activeTab === tab.id}
            aria-controls={`object-panel-${tab.id}`}
            onClick={() => setActiveTab(tab.id)}
            className={`inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-medium transition-colors ${
              activeTab === tab.id
                ? 'bg-sky-700 text-white shadow-xs'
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

      <div
        role="tabpanel"
        id={`object-panel-${activeTab}`}
        aria-labelledby={`object-tab-${activeTab}`}
      >
        {(provNotice || locatingKey) && (
          <div className="border-b border-slate-200 dark:border-slate-800 px-4 py-2 space-y-2">
            {locatingKey && (
              <div
                role="status"
                className="inline-flex items-center gap-1.5 text-xs text-sky-700 dark:text-sky-400"
              >
                <FileCode2 className="h-3.5 w-3.5 animate-pulse" aria-hidden="true" />
                <span>{t('Locating source file…')}</span>
              </div>
            )}
            <ToastBanner notice={provNotice} onDismiss={() => setProvNotice(null)} />
          </div>
        )}
        {(() => {
          switch (activeTab) {
            case 'hosts':
              return <HostsTab items={filteredHosts} onOpenSource={handleOpenSource} />;
            case 'services':
              return <ServicesTab items={filteredServices} onOpenSource={handleOpenSource} />;
            case 'host_groups':
              return <HostGroupsTab items={filteredHostGroups} onOpenSource={handleOpenSource} />;
            case 'service_groups':
              return (
                <ServiceGroupsTab items={filteredServiceGroups} onOpenSource={handleOpenSource} />
              );
            case 'commands':
              return <CommandsTab items={filteredCommands} onOpenSource={handleOpenSource} />;
            case 'time_periods':
              return <TimePeriodsTab items={filteredTimePeriods} onOpenSource={handleOpenSource} />;
            case 'contacts':
              return <ContactsTab items={filteredContacts} onOpenSource={handleOpenSource} />;
            case 'notification_ways':
              return <NotificationWaysTab items={filteredNotificationWays} />;
            case 'triggers':
              return <TriggersTab items={filteredTriggers} />;
            case 'modulations':
              return (
                <ModulationsTab
                  items={modulationRows}
                  counts={{
                    check: checkMods.length,
                    result: resultMods.length,
                    bi: biMods.length,
                    macro: macroMods.length,
                  }}
                />
              );
            case 'discovery_rules':
              return <DiscoveryRulesTab items={filteredDiscoveryRules} />;
            case 'realms':
              return <RealmsTab items={filteredRealms} />;
            case 'deps_escalations':
              return (
                <DepsEscalationsTab
                  hostDeps={filteredHostDeps}
                  serviceDeps={filteredServiceDeps}
                  hostEscs={filteredHostEscs}
                  serviceEscs={filteredServiceEscs}
                />
              );
            default:
              return assertNever(activeTab, 'ObjectBrowser activeTab');
          }
        })()}
      </div>
    </section>
  );
};
