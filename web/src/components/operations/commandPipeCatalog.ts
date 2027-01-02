// SPDX-License-Identifier: AGPL-3.0-or-later

import { type Message, msg } from '../../i18n/i18n';

export type CommandPipeCategory = 'host' | 'service' | 'contact' | 'notifications';

export interface CommandPipeCatalogEntry {
  readonly command: string;
  readonly category: CommandPipeCategory;
  readonly syntax: string;
  readonly summary: Message;
  readonly buildTemplate: (nowSec: number) => string;
}

export const COMMAND_PIPE_CATALOG: readonly CommandPipeCatalogEntry[] = [
  {
    command: 'SCHEDULE_FORCED_HOST_CHECK',
    category: 'host',
    syntax: 'SCHEDULE_FORCED_HOST_CHECK;<host>;<check_time>',
    summary: msg('Force an immediate active check on a host'),
    buildTemplate: (ts) => `[${ts}] SCHEDULE_FORCED_HOST_CHECK;<host>;${ts}`,
  },
  {
    command: 'SCHEDULE_FORCED_SVC_CHECK',
    category: 'service',
    syntax: 'SCHEDULE_FORCED_SVC_CHECK;<host>;<service>;<check_time>',
    summary: msg('Force an immediate active check on a service'),
    buildTemplate: (ts) => `[${ts}] SCHEDULE_FORCED_SVC_CHECK;<host>;<service>;${ts}`,
  },
  {
    command: 'ACKNOWLEDGE_HOST_PROBLEM',
    category: 'host',
    syntax: 'ACKNOWLEDGE_HOST_PROBLEM;<host>;<sticky>;<notify>;<persistent>;<author>;<comment>',
    summary: msg('Acknowledge a host problem and silence repeat alerts'),
    buildTemplate: (ts) =>
      `[${ts}] ACKNOWLEDGE_HOST_PROBLEM;<host>;1;1;0;admin;Investigating`,
  },
  {
    command: 'ACKNOWLEDGE_SVC_PROBLEM',
    category: 'service',
    syntax: 'ACKNOWLEDGE_SVC_PROBLEM;<host>;<service>;<sticky>;<notify>;<persistent>;<author>;<comment>',
    summary: msg('Acknowledge a service problem and silence repeat alerts'),
    buildTemplate: (ts) =>
      `[${ts}] ACKNOWLEDGE_SVC_PROBLEM;<host>;<service>;1;1;0;admin;Investigating`,
  },
  {
    command: 'REMOVE_HOST_ACKNOWLEDGEMENT',
    category: 'host',
    syntax: 'REMOVE_HOST_ACKNOWLEDGEMENT;<host>',
    summary: msg('Clear an active acknowledgement on a host'),
    buildTemplate: (ts) => `[${ts}] REMOVE_HOST_ACKNOWLEDGEMENT;<host>`,
  },
  {
    command: 'REMOVE_SVC_ACKNOWLEDGEMENT',
    category: 'service',
    syntax: 'REMOVE_SVC_ACKNOWLEDGEMENT;<host>;<service>',
    summary: msg('Clear an active acknowledgement on a service'),
    buildTemplate: (ts) => `[${ts}] REMOVE_SVC_ACKNOWLEDGEMENT;<host>;<service>`,
  },
  {
    command: 'ADD_HOST_COMMENT',
    category: 'host',
    syntax: 'ADD_HOST_COMMENT;<host>;<persistent>;<author>;<comment>',
    summary: msg('Attach an operator comment to a host'),
    buildTemplate: (ts) => `[${ts}] ADD_HOST_COMMENT;<host>;1;admin;Maintenance note`,
  },
  {
    command: 'ADD_SVC_COMMENT',
    category: 'service',
    syntax: 'ADD_SVC_COMMENT;<host>;<service>;<persistent>;<author>;<comment>',
    summary: msg('Attach an operator comment to a service'),
    buildTemplate: (ts) => `[${ts}] ADD_SVC_COMMENT;<host>;<service>;1;admin;Maintenance note`,
  },
  {
    command: 'SCHEDULE_HOST_DOWNTIME',
    category: 'host',
    syntax: 'SCHEDULE_HOST_DOWNTIME;<host>;<start>;<end>;<fixed>;<trigger_id>;<duration>;<author>;<comment>',
    summary: msg('Schedule a maintenance window for a host'),
    buildTemplate: (ts) =>
      `[${ts}] SCHEDULE_HOST_DOWNTIME;<host>;${ts};${ts + 3600};1;0;0;admin;Planned maintenance`,
  },
  {
    command: 'SCHEDULE_SVC_DOWNTIME',
    category: 'service',
    syntax: 'SCHEDULE_SVC_DOWNTIME;<host>;<service>;<start>;<end>;<fixed>;<trigger_id>;<duration>;<author>;<comment>',
    summary: msg('Schedule a maintenance window for a service'),
    buildTemplate: (ts) =>
      `[${ts}] SCHEDULE_SVC_DOWNTIME;<host>;<service>;${ts};${ts + 3600};1;0;0;admin;Planned maintenance`,
  },
  {
    command: 'SCHEDULE_CONTACT_DOWNTIME',
    category: 'contact',
    syntax: 'SCHEDULE_CONTACT_DOWNTIME;<contact>;<start>;<end>;<author>;<comment>',
    summary: msg('Silence alert deliveries for a contact during a window'),
    buildTemplate: (ts) =>
      `[${ts}] SCHEDULE_CONTACT_DOWNTIME;<contact>;${ts};${ts + 3600};admin;Shift handoff`,
  },
  {
    command: 'PROCESS_HOST_CHECK_RESULT',
    category: 'host',
    syntax: 'PROCESS_HOST_CHECK_RESULT;<host>;<status_code>;<plugin_output>',
    summary: msg('Submit a passive check result for a host'),
    buildTemplate: (ts) => `[${ts}] PROCESS_HOST_CHECK_RESULT;<host>;0;UP - Passive check OK`,
  },
  {
    command: 'PROCESS_SERVICE_CHECK_RESULT',
    category: 'service',
    syntax: 'PROCESS_SERVICE_CHECK_RESULT;<host>;<service>;<return_code>;<plugin_output>',
    summary: msg('Submit a passive check result for a service'),
    buildTemplate: (ts) =>
      `[${ts}] PROCESS_SERVICE_CHECK_RESULT;<host>;<service>;0;OK - Passive check`,
  },
  {
    command: 'DISABLE_HOST_NOTIFICATIONS',
    category: 'notifications',
    syntax: 'DISABLE_HOST_NOTIFICATIONS;<host>',
    summary: msg('Disable notifications for a host'),
    buildTemplate: (ts) => `[${ts}] DISABLE_HOST_NOTIFICATIONS;<host>`,
  },
  {
    command: 'ENABLE_HOST_NOTIFICATIONS',
    category: 'notifications',
    syntax: 'ENABLE_HOST_NOTIFICATIONS;<host>',
    summary: msg('Re-enable notifications for a host'),
    buildTemplate: (ts) => `[${ts}] ENABLE_HOST_NOTIFICATIONS;<host>`,
  },
  {
    command: 'DISABLE_SVC_NOTIFICATIONS',
    category: 'notifications',
    syntax: 'DISABLE_SVC_NOTIFICATIONS;<host>;<service>',
    summary: msg('Disable notifications for a service'),
    buildTemplate: (ts) => `[${ts}] DISABLE_SVC_NOTIFICATIONS;<host>;<service>`,
  },
  {
    command: 'ENABLE_SVC_NOTIFICATIONS',
    category: 'notifications',
    syntax: 'ENABLE_SVC_NOTIFICATIONS;<host>;<service>',
    summary: msg('Re-enable notifications for a service'),
    buildTemplate: (ts) => `[${ts}] ENABLE_SVC_NOTIFICATIONS;<host>;<service>`,
  },
  {
    command: 'SEND_CUSTOM_HOST_NOTIFICATION',
    category: 'notifications',
    syntax: 'SEND_CUSTOM_HOST_NOTIFICATION;<host>;<options>;<author>;<comment>',
    summary: msg('Send a one-off custom notification for a host'),
    buildTemplate: (ts) =>
      `[${ts}] SEND_CUSTOM_HOST_NOTIFICATION;<host>;0;admin;Manual notification`,
  },
  {
    command: 'SEND_CUSTOM_SVC_NOTIFICATION',
    category: 'notifications',
    syntax: 'SEND_CUSTOM_SVC_NOTIFICATION;<host>;<service>;<options>;<author>;<comment>',
    summary: msg('Send a one-off custom notification for a service'),
    buildTemplate: (ts) =>
      `[${ts}] SEND_CUSTOM_SVC_NOTIFICATION;<host>;<service>;0;admin;Manual notification`,
  },
];

/** Filters the external command catalog by case-insensitive keyword across command name, syntax, and category. */
export function filterCommandPipeCatalog(
  query: string,
  extraText?: (entry: CommandPipeCatalogEntry) => string,
): readonly CommandPipeCatalogEntry[] {
  const needle = query.trim().toLowerCase();
  if (!needle) return COMMAND_PIPE_CATALOG;
  return COMMAND_PIPE_CATALOG.filter((entry) => {
    const hay = `${entry.command} ${entry.category} ${entry.syntax} ${extraText ? extraText(entry) : ''}`.toLowerCase();
    return hay.includes(needle);
  });
}
