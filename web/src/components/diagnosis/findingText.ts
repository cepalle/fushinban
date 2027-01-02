// SPDX-License-Identifier: AGPL-3.0-or-later

import type { Diagnosis, DiagnosisFinding } from '../../api/explore';
import { type Message, type MessageVars, msg, t } from '../../i18n/i18n';
import { formatCount, formatMeasure } from '../../utils/numberFormat';
import { relativeTimeLabel } from '../../utils/relativeTime';

export interface FindingText {
  /** `{object}`, when it is there, stands for the object of the finding. */
  readonly message: Message;
  readonly vars: MessageVars;
}

const CHECK_FAILURES: Readonly<Record<string, Message>> = {
  missing: msg('The check itself cannot run: its command or a file is missing on the poller or on the host.'),
  permission: msg('The check is refused access: review its rights or its credentials.'),
  timeout: msg('The check ran out of time: the target is slow to answer, or something blocks the way to it.'),
  unknown: msg('The check could not tell the state: its output says why.'),
};

/** Words a finding. Null for one this console does not know, which a newer server may send. */
export function findingText(finding: DiagnosisFinding, target: Diagnosis['target'], nowMs: number): FindingText | null {
  const count = formatCount(finding.count ?? 0);
  const name = finding.name ?? '';
  const state = finding.state ?? '';
  const when = relativeTimeLabel(finding.at, nowMs) ?? '—';
  switch (finding.code) {
    case 'caused_by':
      return { message: msg('{object} is {state}, and brings this one down: repair it first.'), vars: { state } };
    case 'caused_by_hidden':
      return { message: msg('The cause is an object you are not allowed to see: ask an administrator who looks after it.'), vars: {} };
    case 'host_down':
      return { message: msg('Its host {object} is {state}.'), vars: { state } };
    case 'parent_down':
      return { message: msg('{object}, which it is reached through, is {state}.'), vars: { state } };
    case 'business_rule':
      return { message: msg('Business rule: {name}'), vars: { name } };
    case 'shared_symptom':
      return { message: msg('{count} other objects have the same symptom, nearly all in {name}: look for what they share.'), vars: { count, name } };
    case 'same_host':
      return finding.count === 1
        ? { message: msg('{object} failed at the same time on this host.'), vars: {} }
        : { message: msg('{count} other checks of this host failed at the same time, {object} among them.'), vars: { count } };
    case 'same_time':
      return { message: msg('{count} other problems began within five minutes in {name}.'), vars: { count, name } };
    case 'config_changed':
      return { message: msg('The configuration file {name} was changed shortly before, {when}.'), vars: { name, when } };
    case 'downtime_ended':
      return name
        ? { message: msg('A maintenance window ({name}) ended shortly before, {when}.'), vars: { name, when } }
        : { message: msg('A maintenance window ended shortly before, {when}.'), vars: { when } };
    case 'check_failed':
      return { message: CHECK_FAILURES[name] ?? msg('The check could not tell the state: its output says why.'), vars: {} };
    case 'threshold':
      return {
        message: msg('{name} is at {value}, beyond its threshold of {limit}.'),
        vars: {
          name,
          value: formatMeasure(finding.value ?? 0, finding.unit),
          limit: formatMeasure(finding.limit ?? 0, finding.unit),
        },
      };
    case 'recurrent':
      return { message: msg('It already happened {count} times over the last 7 days, last {when}.'), vars: { count, when } };
    case 'flapping':
      return { message: msg('Its state keeps changing.'), vars: {} };
    case 'not_confirmed':
      return {
        message: msg('Not confirmed yet: attempt {attempt} of {max}.'),
        vars: { attempt: target.attempt, max: target.max_attempts },
      };
    case 'checks_off':
      return { message: msg('Its active checks are off: what it shows may be old.'), vars: {} };
    default:
      return null;
  }
}

/** The whole diagnosis as plain text, to paste in a ticket or a chat. */
export function diagnosisReport(diagnosis: Diagnosis, address: string, nowMs: number): string {
  const { target } = diagnosis;
  const name = target.service_desc ? `${target.host_name} / ${target.service_desc}` : target.host_name;
  const lines = [`${target.state} · ${name}`, target.output];
  if (diagnosis.since) lines.push(t('Since {date}', { date: diagnosis.since }));
  for (const finding of diagnosis.findings) {
    const text = findingText(finding, target, nowMs);
    if (!text) continue;
    const object = finding.object
      ? [finding.object.host_name, finding.object.service_desc].filter(Boolean).join(' / ')
      : '';
    lines.push(`- ${t(text.message, { ...text.vars, object })}`);
  }
  if (diagnosis.impacts.total > 0) {
    lines.push(`- ${t('{count} objects suffer from it', { count: formatCount(diagnosis.impacts.total) })}`);
  }
  lines.push(address);
  return lines.filter((line) => line !== '').join('\n');
}
