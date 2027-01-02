// SPDX-License-Identifier: AGPL-3.0-or-later

import type {
  Diagnosis,
  DiagnosisEvent,
  DiagnosisFinding,
  DiagnosisMeasure,
  ExploreAddress,
  ExploreLevel,
  ExploreNode,
  ExploreObject,
  ProblemGroup,
} from '../../api/explore';
import type { Acknowledgement, Comment, Downtime, ProblemSummary } from '../../api/types';
import {
  FIELD_LABELS,
  LEVEL_LABELS,
  SELECTION_FIELDS,
  elementLabel,
  isEmptySelection,
  selectionLabel,
  type Selection,
} from '../../explore/selection';
import { problemGroupLabel } from '../../explore/targets';
import { msg, t, type Message } from '../../i18n/i18n';
import { assertNever } from '../../utils/assertNever';
import { formatCount, formatHealth, formatMeasure } from '../../utils/numberFormat';
import { objectLabel } from '../../utils/objectLink';
import { stateAgeLabel } from '../../utils/relativeTime';
import { findingText } from './findingText';

export type RootCauseConfidence = 'high' | 'medium' | 'low';

export interface RootCauseAssessment {
  readonly summary: string;
  readonly confidence: RootCauseConfidence;
  readonly rootObject?: ExploreAddress;
}

export interface ObjectBriefAnnotations {
  readonly acknowledgements?: readonly Acknowledgement[];
  readonly downtimes?: readonly Downtime[];
  readonly comments?: readonly Comment[];
}

export interface ObjectIncidentBriefInput {
  readonly kind: 'object';
  readonly diagnosis: Diagnosis;
  readonly url: string;
  readonly annotations?: ObjectBriefAnnotations;
}

export interface SymptomIncidentBriefInput {
  readonly kind: 'symptom';
  readonly symptomKey: string;
  readonly group: ProblemGroup;
  readonly selection?: Selection;
  readonly problems?: readonly ProblemSummary[];
  readonly places?: readonly ProblemGroup[];
  readonly sampleDiagnosis?: Diagnosis | null;
  readonly url: string;
}

export interface GroupIncidentBriefInput {
  readonly kind: 'group';
  readonly selection: Selection;
  readonly summary: ExploreNode;
  readonly topProblems?: readonly ProblemGroup[];
  readonly topProblemsTotal?: number;
  readonly members?: readonly ExploreNode[];
  readonly membersLevel?: ExploreLevel;
  readonly url: string;
}

export type IncidentBriefInput =
  | ObjectIncidentBriefInput
  | SymptomIncidentBriefInput
  | GroupIncidentBriefInput;

export interface IncidentBriefOutput {
  readonly title: string;
  readonly filename: string;
  readonly markdown: string;
  readonly plainText: string;
}

const CONFIDENCE_LABELS: Readonly<Record<RootCauseConfidence, Message>> = {
  high: msg('High'),
  medium: msg('Medium'),
  low: msg('Low'),
};

const FINDING_LEVEL_LABELS: Readonly<Record<DiagnosisFinding['level'], Message>> = {
  cause: msg('Cause'),
  clue: msg('Clue'),
  fact: msg('Fact'),
};

const MAX_LIST_ITEMS = 15;
const MAX_GROUP_ITEMS = 10;

/** Builds an absolute deep-link URL matching the current router location. */
export function buildDeepLinkUrl(
  origin: string,
  location: { readonly pathname: string; readonly search: string; readonly hash: string },
  fallbackHref = '',
): string {
  const cleanOrigin = origin && origin !== 'null' ? origin.replace(/\/+$/, '') : '';
  const path = location.pathname.startsWith('/') ? location.pathname : `/${location.pathname}`;
  if (!cleanOrigin) return fallbackHref || `${path}${location.search}${location.hash}`;
  return `${cleanOrigin}${path}${location.search}${location.hash}`;
}

/** Strips unsafe path/filename characters and collapses separators into a clean ASCII slug. */
export function sanitizeFilenameSegment(raw: string, maxLength = 64): string {
  const normalized = raw
    .normalize('NFKD')
    .replace(/[\u0300-\u036f]/g, '')
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .slice(0, maxLength)
    .replace(/-+$/g, '');
  return normalized || 'incident';
}

function formatUtcStamp(nowMs: number): string {
  const safe = Number.isFinite(nowMs) && nowMs > 0 ? nowMs : 0;
  const d = new Date(safe);
  const y = String(d.getUTCFullYear()).padStart(4, '0');
  const m = String(d.getUTCMonth() + 1).padStart(2, '0');
  const day = String(d.getUTCDate()).padStart(2, '0');
  const hh = String(d.getUTCHours()).padStart(2, '0');
  const mm = String(d.getUTCMinutes()).padStart(2, '0');
  return `${y}${m}${day}-${hh}${mm}z`;
}

function formatIsoTimestamp(nowMs: number): string {
  const safe = Number.isFinite(nowMs) && nowMs > 0 ? nowMs : 0;
  return new Date(safe).toISOString();
}

/** Produces a sanitized, deterministic `.md` filename for any incident brief context. */
export function buildIncidentBriefFilename(input: IncidentBriefInput, nowMs: number): string {
  const stamp = formatUtcStamp(nowMs);
  switch (input.kind) {
    case 'object': {
      const { host_name: host, service_desc: service } = input.diagnosis.target;
      const slug = sanitizeFilenameSegment(service ? `${host}-${service}` : host);
      return `incident-${slug}-${stamp}.md`;
    }
    case 'symptom': {
      const rawName = input.group.service_desc || input.symptomKey || 'symptom';
      const slug = sanitizeFilenameSegment(rawName);
      return `incident-symptom-${slug}-${stamp}.md`;
    }
    case 'group': {
      const scopeParts = SELECTION_FIELDS.flatMap((field) => {
        const value = input.selection[field];
        return value ? [value] : [];
      });
      const slug = sanitizeFilenameSegment(
        scopeParts.length > 0 ? scopeParts.join('-') : 'whole-installation',
      );
      return `incident-scope-${slug}-${stamp}.md`;
    }
    default:
      return assertNever(input, 'IncidentBriefInput');
  }
}

function renderFindingText(
  finding: DiagnosisFinding,
  target: Diagnosis['target'],
  nowMs: number,
): string | null {
  const parsed = findingText(finding, target, nowMs);
  if (!parsed) return null;
  const object = finding.object
    ? objectLabel(finding.object.host_name, finding.object.service_desc)
    : '';
  return t(parsed.message, { ...parsed.vars, object });
}

/** Infers the probable root cause and confidence level from a diagnosis snapshot. */
export function inferRootCause(diagnosis: Diagnosis, nowMs: number): RootCauseAssessment {
  const { target } = diagnosis;
  const targetName = objectLabel(target.host_name, target.service_desc);

  if (diagnosis.healthy) {
    return {
      summary: t('No active incident detected (object is currently healthy).'),
      confidence: 'high',
    };
  }

  for (const finding of diagnosis.findings) {
    if (finding.level !== 'cause') continue;
    const text = renderFindingText(finding, target, nowMs);
    if (!text) continue;
    const rootNode = diagnosis.chain.length > 1 ? diagnosis.chain[0] : undefined;
    const rootObject: ExploreAddress | undefined =
      finding.object ??
      (rootNode
        ? {
            host_name: rootNode.host_name,
            ...(rootNode.service_desc ? { service_desc: rootNode.service_desc } : {}),
          }
        : undefined);
    const hasHardConfirmedCause =
      target.state_type === 1 &&
      finding.code !== 'caused_by_hidden' &&
      (Boolean(finding.object) || diagnosis.chain.length > 1);
    return {
      summary: text,
      confidence: hasHardConfirmedCause ? 'high' : 'medium',
      ...(rootObject ? { rootObject } : {}),
    };
  }

  if (diagnosis.chain.length > 1) {
    const root = diagnosis.chain[0];
    if (root) {
      const rootLabel = objectLabel(root.host_name, root.service_desc);
      return {
        summary: t('Upstream dependency {object} is {state}.', {
          object: rootLabel,
          state: root.state,
        }),
        confidence: target.state_type === 1 ? 'high' : 'medium',
        rootObject: {
          host_name: root.host_name,
          ...(root.service_desc ? { service_desc: root.service_desc } : {}),
        },
      };
    }
  }

  for (const finding of diagnosis.findings) {
    if (finding.level !== 'clue') continue;
    const text = renderFindingText(finding, target, nowMs);
    if (!text) continue;
    return {
      summary: text,
      confidence: 'medium',
      ...(finding.object ? { rootObject: finding.object } : {}),
    };
  }

  if (target.is_problem && !target.is_impact) {
    return {
      summary: t('Direct root problem on {object}: {output}', {
        object: targetName,
        output: target.output || t('No output'),
      }),
      confidence: target.state_type === 1 ? 'medium' : 'low',
      rootObject: {
        host_name: target.host_name,
        ...(target.service_desc ? { service_desc: target.service_desc } : {}),
      },
    };
  }

  return {
    summary: t('No isolated upstream cause found yet; inspect the check output and recent events.'),
    confidence: 'low',
  };
}

/**
 * Neutralizes chat mention pings (`@everyone`, `@here`, `@channel`) using a zero-width
 * space so copied briefs never accidentally page entire Slack/Discord/Teams channels.
 */
function neutralizeChatMentions(raw: string): string {
  return raw.replace(/@(everyone|here|channel)\b/gi, '@\u200b$1');
}

/**
 * Escapes Markdown inline control sequences (`\`, `` ` ``, `*`, `_`, `[`, `]`, `<`, `>`,
 * `#`, `!`, `|`), collapses newlines to single spaces, and neutralizes `@everyone`/`@here`.
 */
export function escapeMarkdownInline(raw: string): string {
  return neutralizeChatMentions(
    raw
      .replace(/[\r\n]+/g, ' ')
      .trim()
      .replace(/[\\`*_[\]<>#!|]/g, '\\$&'),
  );
}

/**
 * Wraps untrusted text in a CommonMark inline code span strictly longer than any
 * contiguous backtick run inside `raw`, preventing inline code breakout.
 */
export function inlineCodeSpan(raw: string): string {
  const cleaned = neutralizeChatMentions(raw.replace(/[\r\n]+/g, ' ').trim());
  let maxRun = 0;
  const runs = cleaned.match(/`+/g);
  if (runs) {
    for (const run of runs) {
      if (run.length > maxRun) maxRun = run.length;
    }
  }
  const delim = '`'.repeat(maxRun + 1);
  const needsPadding =
    cleaned.length > 0 &&
    (cleaned.startsWith('`') ||
      cleaned.endsWith('`') ||
      cleaned.startsWith(' ') ||
      cleaned.endsWith(' '));
  return needsPadding ? `${delim} ${cleaned} ${delim}` : `${delim}${cleaned}${delim}`;
}

/**
 * Wraps untrusted text in a CommonMark fenced code block whose delimiter is strictly
 * longer than the longest contiguous backtick run `N` in `raw` (`max(3, N + 1)`),
 * preventing fence breakout and normalizing `\r\n` / `\r` line endings safely to `\n`.
 */
export function fencedCodeBlock(raw: string, info = 'text'): string {
  const normalized = raw.replace(/\r\n?/g, '\n').trimEnd();
  let maxRun = 0;
  const runs = normalized.match(/`+/g);
  if (runs) {
    for (const run of runs) {
      if (run.length > maxRun) maxRun = run.length;
    }
  }
  const fence = '`'.repeat(Math.max(3, maxRun + 1));
  return `${fence}${info}\n${normalized}\n${fence}`;
}

function sanitizeMarkdownUrl(raw: string): string {
  return raw.replace(/[\r\n]+/g, '').trim();
}

function formatStateType(stateType: number): string {
  return stateType === 1 ? 'HARD' : 'SOFT';
}

function formatObjectFlags(obj: {
  readonly acknowledged: boolean;
  readonly in_downtime: boolean;
  readonly flapping: boolean;
  readonly is_problem?: boolean;
  readonly is_impact?: boolean;
}): readonly string[] {
  const flags: string[] = [];
  if (obj.is_problem) flags.push('ROOT PROBLEM');
  if (obj.is_impact) flags.push('IMPACT');
  if (obj.acknowledged) flags.push('ACKNOWLEDGED');
  if (obj.in_downtime) flags.push('IN DOWNTIME');
  if (obj.flapping) flags.push('FLAPPING');
  return flags;
}

function formatSinceWithDuration(since: string | undefined, nowMs: number): string | null {
  if (!since) return null;
  const age = stateAgeLabel(since, nowMs);
  return age ? `${since} (${age})` : since;
}

function formatTimelineEvent(event: DiagnosisEvent): string {
  if (event.kind === 'config') {
    const change = event.author
      ? t('{file} changed by {author}', { file: event.text ?? '', author: event.author })
      : t('{file} changed', { file: event.text ?? '' });
    return `${event.at} — [CONFIG] ${change}`;
  }
  const obj = event.object ? objectLabel(event.object.host_name, event.object.service_desc) : '';
  const stateType = event.hard ? 'HARD' : 'SOFT';
  const marker = event.target ? ` (${t('target')})` : '';
  const state = event.state ?? '';
  return `${event.at} — ${state} (${stateType}) ${obj}${marker}`.trim();
}

function formatMeasureText(m: DiagnosisMeasure): string {
  const parts = [`${m.label}: ${formatMeasure(m.value, m.unit)} [${m.level.toUpperCase()}]`];
  const limits: string[] = [];
  if (m.warn !== undefined) limits.push(`warn=${formatMeasure(m.warn, m.unit)}`);
  if (m.crit !== undefined) limits.push(`crit=${formatMeasure(m.crit, m.unit)}`);
  if (limits.length > 0) parts.push(`(${limits.join(', ')})`);
  return parts.join(' ');
}

function formatRelatedLine(obj: ExploreObject): string {
  const name = objectLabel(obj.host_name, obj.service_desc);
  const flags = formatObjectFlags(obj);
  const flagSuffix = flags.length > 0 ? ` [${flags.join(', ')}]` : '';
  return `${name} — ${obj.state}${flagSuffix}`;
}

function formatRelatedLineMarkdown(obj: ExploreObject): string {
  const name = escapeMarkdownInline(objectLabel(obj.host_name, obj.service_desc));
  const flags = formatObjectFlags(obj);
  const flagSuffix = flags.length > 0 ? ` [${flags.join(', ')}]` : '';
  return `${name} — ${escapeMarkdownInline(obj.state)}${flagSuffix}`;
}

function formatPostmortemChecklistMarkdown(): string[] {
  return [
    `## ${t('Follow-Up Checklist')}`,
    `- [ ] ${t('Confirm root cause and remediation steps')}`,
    `- [ ] ${t('Verify all impacted hosts and services have recovered')}`,
    `- [ ] ${t('Capture preventive actions and alert tuning in postmortem')}`,
  ];
}

/** Generates Markdown + Plain Text incident brief and filename for a host or service diagnosis. */
export function formatObjectIncidentBrief(
  input: ObjectIncidentBriefInput,
  nowMs: number,
): IncidentBriefOutput {
  const { diagnosis, url, annotations } = input;
  const { target } = diagnosis;
  const targetName = objectLabel(target.host_name, target.service_desc);
  const title = t('Incident Brief: {target}', { target: targetName });
  const generatedAt = formatIsoTimestamp(nowMs);
  const since = diagnosis.since ?? target.since;
  const sinceDisplay = formatSinceWithDuration(since, nowMs);
  const flags = formatObjectFlags(target);
  const rootCause = inferRootCause(diagnosis, nowMs);
  const confidenceLabel = t(CONFIDENCE_LABELS[rootCause.confidence]);

  const findings = diagnosis.findings.flatMap((finding) => {
    const text = renderFindingText(finding, target, nowMs);
    if (!text) return [];
    return [{ level: t(FINDING_LEVEL_LABELS[finding.level]), text }];
  });

  const activeAcks = annotations?.acknowledgements ?? [];
  const activeDowntimes = (annotations?.downtimes ?? []).filter((d) => !d.cancelled);
  const activeComments = annotations?.comments ?? [];

  // Markdown output
  const md: string[] = [
    `# ${escapeMarkdownInline(title)}`,
    '',
    `- **${t('Target')}**: ${inlineCodeSpan(targetName)} (${target.service_desc ? t('Service') : t('Host')})`,
    `- **${t('State')}**: **${escapeMarkdownInline(target.state)}** (${formatStateType(target.state_type)}, ${t('attempt {attempt}/{max}', { attempt: target.attempt, max: target.max_attempts })})`,
  ];
  if (sinceDisplay) md.push(`- **${t('Duration')}**: ${escapeMarkdownInline(sinceDisplay)}`);
  if (target.last_check) md.push(`- **${t('Last check')}**: ${escapeMarkdownInline(target.last_check)}`);
  md.push(`- **${t('Business Impact')}**: BI ${target.effective_business_impact}/5`);
  if (target.realm) md.push(`- **${t('Realm')}**: ${escapeMarkdownInline(target.realm)}`);
  if (target.host_groups.length > 0) {
    md.push(`- **${t('Host groups')}**: ${target.host_groups.map(escapeMarkdownInline).join(', ')}`);
  }
  if (target.service_groups.length > 0) {
    md.push(`- **${t('Service groups')}**: ${target.service_groups.map(escapeMarkdownInline).join(', ')}`);
  }
  if (flags.length > 0) md.push(`- **${t('Flags')}**: ${flags.join(', ')}`);
  if (target.bp_rule) md.push(`- **${t('Business Process Rule')}**: ${inlineCodeSpan(target.bp_rule)}`);
  md.push(`- **${t('Generated')}**: ${generatedAt}`);
  if (url) md.push(`- **${t('Link')}**: ${sanitizeMarkdownUrl(url)}`);

  md.push('', `## ${t('Check Output')}`, '', fencedCodeBlock(target.output || t('No output')));

  md.push(
    '',
    `## ${t('Probable Root Cause')}`,
    '',
    `- **${t('Assessment')}**: ${escapeMarkdownInline(rootCause.summary)}`,
    `- **${t('Confidence')}**: ${confidenceLabel}`,
  );
  if (rootCause.rootObject) {
    md.push(
      `- **${t('Origin')}**: ${inlineCodeSpan(objectLabel(rootCause.rootObject.host_name, rootCause.rootObject.service_desc))}`,
    );
  }

  if (diagnosis.chain.length > 1) {
    md.push('', `## ${t('Dependency Chain')}`, '');
    diagnosis.chain.forEach((node, idx) => {
      const name = inlineCodeSpan(objectLabel(node.host_name, node.service_desc));
      const outputSuffix = idx === 0 && node.output ? ` — ${escapeMarkdownInline(node.output)}` : '';
      md.push(`${idx + 1}. ${name} (**${escapeMarkdownInline(node.state)}**)${outputSuffix}`);
    });
  }

  if (
    diagnosis.impacts.total > 0 ||
    diagnosis.similar.total > 0 ||
    diagnosis.same_time.total > 0
  ) {
    md.push('', `## ${t('Blast Radius')}`, '');
    md.push(
      `- **${t('Impacted objects')}**: ${formatCount(diagnosis.impacts.total)}`,
    );
    if (diagnosis.similar.total > 0) {
      md.push(
        `- **${t('Same symptom elsewhere')}**: ${formatCount(diagnosis.similar.total)}`,
      );
    }
    if (diagnosis.same_time.total > 0) {
      md.push(
        `- **${t('Began at the same time')}**: ${formatCount(diagnosis.same_time.total)}`,
      );
    }
    const shownImpacts = diagnosis.impacts.items.slice(0, MAX_LIST_ITEMS);
    if (shownImpacts.length > 0) {
      md.push('');
      for (const obj of shownImpacts) {
        md.push(`- ${formatRelatedLineMarkdown(obj)}`);
      }
      const more = diagnosis.impacts.total - shownImpacts.length;
      if (more > 0) md.push(`- _${t('and {count} more', { count: formatCount(more) })}_`);
    }
  }

  if (findings.length > 0) {
    md.push('', `## ${t('Diagnostic Findings')}`, '');
    for (const item of findings) {
      md.push(`- **[${item.level}]** ${escapeMarkdownInline(item.text)}`);
    }
  }

  if (diagnosis.measures.length > 0) {
    md.push(
      '',
      `## ${t('Key Metrics')}`,
      '',
      `| ${t('Metric')} | ${t('Value')} | ${t('Warning')} | ${t('Critical')} | ${t('Status')} |`,
      '| --- | ---: | ---: | ---: | --- |',
    );
    for (const m of diagnosis.measures) {
      const warn = m.warn !== undefined ? formatMeasure(m.warn, m.unit) : '—';
      const crit = m.crit !== undefined ? formatMeasure(m.crit, m.unit) : '—';
      md.push(
        `| ${escapeMarkdownInline(m.label)} | ${escapeMarkdownInline(formatMeasure(m.value, m.unit))} | ${escapeMarkdownInline(warn)} | ${escapeMarkdownInline(crit)} | ${escapeMarkdownInline(m.level.toUpperCase())} |`,
      );
    }
  }

  if (diagnosis.events.length > 0) {
    md.push('', `## ${t('Recent State Timeline')}`, '');
    for (const event of diagnosis.events) {
      md.push(`- ${escapeMarkdownInline(formatTimelineEvent(event))}`);
    }
  }

  md.push('', `## ${t('Acknowledgements, Downtimes & Comments')}`, '');
  let hasAnnotationLine = false;
  if (activeAcks.length > 0) {
    hasAnnotationLine = true;
    for (const ack of activeAcks) {
      const meta = [
        ack.sticky ? 'sticky' : '',
        ack.persistent ? 'persistent' : '',
        ack.expires_at ? `expires ${escapeMarkdownInline(ack.expires_at)}` : '',
      ]
        .filter(Boolean)
        .join(', ');
      const metaSuffix = meta ? ` (${meta})` : '';
      md.push(
        `- **ACK** by ${inlineCodeSpan(ack.author)} (${escapeMarkdownInline(ack.created_at)}${metaSuffix}): ${escapeMarkdownInline(ack.comment || t('Acknowledged'))}`,
      );
    }
  } else if (target.acknowledged) {
    hasAnnotationLine = true;
    md.push(`- **ACK**: ${t('Acknowledged (active flag set on object)')}`);
  }

  if (activeDowntimes.length > 0) {
    hasAnnotationLine = true;
    for (const dt of activeDowntimes) {
      md.push(
        `- **DOWNTIME** by ${inlineCodeSpan(dt.author)} (${escapeMarkdownInline(dt.start_time)} → ${escapeMarkdownInline(dt.end_time)}): ${escapeMarkdownInline(dt.comment || t('Scheduled maintenance'))}`,
      );
    }
  } else if (target.in_downtime) {
    hasAnnotationLine = true;
    md.push(`- **DOWNTIME**: ${t('Active maintenance window in effect')}`);
  }

  if (activeComments.length > 0) {
    hasAnnotationLine = true;
    for (const c of activeComments) {
      const persist = c.persistent ? ' (persistent)' : '';
      md.push(
        `- **COMMENT** by ${inlineCodeSpan(c.author)} (${escapeMarkdownInline(c.created_at)}${persist}): ${escapeMarkdownInline(c.content)}`,
      );
    }
  }

  if (target.notes) {
    hasAnnotationLine = true;
    md.push(`- **${t('Notes')}**: ${escapeMarkdownInline(target.notes)}`);
  }

  if (!hasAnnotationLine) {
    md.push(`- ${t('No active acknowledgements, downtimes, or comments.')}`);
  }

  md.push('', ...formatPostmortemChecklistMarkdown());

  // Plain text output
  const txt: string[] = [
    `${target.state} · ${targetName} (${formatStateType(target.state_type)}, ${t('attempt {attempt}/{max}', { attempt: target.attempt, max: target.max_attempts })})`,
  ];
  if (sinceDisplay) txt.push(`${t('Duration')}: ${sinceDisplay}`);
  if (target.realm) {
    const groups = target.host_groups.length > 0 ? ` · ${target.host_groups.join(', ')}` : '';
    txt.push(`${t('Realm')}: ${target.realm}${groups} · BI ${target.effective_business_impact}/5`);
  } else {
    txt.push(`${t('Business Impact')}: BI ${target.effective_business_impact}/5`);
  }
  if (flags.length > 0) txt.push(`${t('Flags')}: ${flags.join(', ')}`);
  txt.push(`${t('Output')}: ${target.output || t('No output')}`);

  txt.push(
    '',
    `${t('Probable Root Cause')} (${t('Confidence')}: ${confidenceLabel}):`,
    `- ${rootCause.summary}`,
  );

  if (diagnosis.chain.length > 1) {
    txt.push('', `${t('Dependency Chain')}:`);
    txt.push(
      `  ${diagnosis.chain.map((node) => `${objectLabel(node.host_name, node.service_desc)} (${node.state})`).join(' -> ')}`,
    );
  }

  if (findings.length > 0) {
    txt.push('', `${t('Diagnostic Findings')}:`);
    for (const item of findings) {
      txt.push(`- [${item.level}] ${item.text}`);
    }
  }

  if (
    diagnosis.impacts.total > 0 ||
    diagnosis.similar.total > 0 ||
    diagnosis.same_time.total > 0
  ) {
    txt.push('', `${t('Blast Radius')}:`);
    txt.push(`- ${t('Impacted objects')}: ${formatCount(diagnosis.impacts.total)}`);
    if (diagnosis.similar.total > 0) {
      txt.push(`- ${t('Same symptom elsewhere')}: ${formatCount(diagnosis.similar.total)}`);
    }
    if (diagnosis.same_time.total > 0) {
      txt.push(`- ${t('Began at the same time')}: ${formatCount(diagnosis.same_time.total)}`);
    }
    const shownImpacts = diagnosis.impacts.items.slice(0, MAX_LIST_ITEMS);
    for (const obj of shownImpacts) {
      txt.push(`  * ${formatRelatedLine(obj)}`);
    }
    const more = diagnosis.impacts.total - shownImpacts.length;
    if (more > 0) txt.push(`  * ${t('and {count} more', { count: formatCount(more) })}`);
  }

  if (diagnosis.measures.length > 0) {
    txt.push('', `${t('Key Metrics')}:`);
    for (const m of diagnosis.measures) {
      txt.push(`- ${formatMeasureText(m)}`);
    }
  }

  if (diagnosis.events.length > 0) {
    txt.push('', `${t('Recent State Timeline')}:`);
    for (const event of diagnosis.events) {
      txt.push(`- ${formatTimelineEvent(event)}`);
    }
  }

  if (hasAnnotationLine) {
    txt.push('', `${t('Acknowledgements, Downtimes & Comments')}:`);
    if (activeAcks.length > 0) {
      for (const ack of activeAcks) {
        txt.push(`- ACK by ${ack.author} (${ack.created_at}): ${ack.comment || t('Acknowledged')}`);
      }
    } else if (target.acknowledged) {
      txt.push(`- ACK: ${t('Acknowledged (active flag set on object)')}`);
    }
    if (activeDowntimes.length > 0) {
      for (const dt of activeDowntimes) {
        txt.push(
          `- DOWNTIME by ${dt.author} (${dt.start_time} -> ${dt.end_time}): ${dt.comment || t('Scheduled maintenance')}`,
        );
      }
    } else if (target.in_downtime) {
      txt.push(`- DOWNTIME: ${t('Active maintenance window in effect')}`);
    }
    if (activeComments.length > 0) {
      for (const c of activeComments) {
        txt.push(`- COMMENT by ${c.author} (${c.created_at}): ${c.content}`);
      }
    }
    if (target.notes) {
      txt.push(`- ${t('Notes')}: ${target.notes}`);
    }
  }

  if (url) txt.push('', `${t('Link')}: ${url}`);

  return {
    title,
    filename: buildIncidentBriefFilename(input, nowMs),
    markdown: md.join('\n'),
    plainText: txt.join('\n'),
  };
}

/** Generates Markdown + Plain Text incident brief and filename for a shared-symptom group. */
export function formatSymptomIncidentBrief(
  input: SymptomIncidentBriefInput,
  nowMs: number,
): IncidentBriefOutput {
  const { group, symptomKey, selection = {}, problems = [], places = [], sampleDiagnosis, url } = input;
  const symptomName = problemGroupLabel('symptom', group);
  const title = t('Symptom Incident Brief: {symptom}', { symptom: symptomName });
  const generatedAt = formatIsoTimestamp(nowMs);
  const handled = Math.max(0, group.total - group.unhandled);
  const hasScope = !isEmptySelection(selection);
  const commonTags = [
    ...group.common.realms,
    ...group.common.host_groups,
    ...group.common.service_groups,
  ];
  const firstSeen = formatSinceWithDuration(group.first_started_at, nowMs);
  const latestSeen = formatSinceWithDuration(group.last_started_at, nowMs);
  const sortedPlaces = [...places].sort((a, b) => b.total - a.total).slice(0, MAX_GROUP_ITEMS);

  const affectedEntriesMd: readonly string[] =
    problems.length > 0
      ? problems.slice(0, MAX_LIST_ITEMS).map((p) => {
          const name = escapeMarkdownInline(objectLabel(p.host_name, p.service_desc));
          const flags = formatObjectFlags(p);
          const suffix = flags.length > 0 ? ` [${flags.join(', ')}]` : '';
          return `${name} — ${escapeMarkdownInline(p.state)}${suffix}`;
        })
      : group.samples
          .slice(0, MAX_LIST_ITEMS)
          .map((s) => escapeMarkdownInline(objectLabel(s.host_name, s.service_desc)));
  const affectedEntriesTxt: readonly string[] =
    problems.length > 0
      ? problems.slice(0, MAX_LIST_ITEMS).map((p) => {
          const name = objectLabel(p.host_name, p.service_desc);
          const flags = formatObjectFlags(p);
          const suffix = flags.length > 0 ? ` [${flags.join(', ')}]` : '';
          return `${name} — ${p.state}${suffix}`;
        })
      : group.samples.slice(0, MAX_LIST_ITEMS).map((s) => objectLabel(s.host_name, s.service_desc));
  const moreAffected = Math.max(0, group.total - affectedEntriesTxt.length);

  const sampleRootCause = sampleDiagnosis ? inferRootCause(sampleDiagnosis, nowMs) : null;
  const sampleFindings = sampleDiagnosis
    ? sampleDiagnosis.findings.flatMap((finding) => {
        const text = renderFindingText(finding, sampleDiagnosis.target, nowMs);
        if (!text) return [];
        return [{ level: t(FINDING_LEVEL_LABELS[finding.level]), text }];
      })
    : [];

  // Markdown
  const md: string[] = [
    `# ${escapeMarkdownInline(title)}`,
    '',
    `- **${t('Symptom')}**: ${inlineCodeSpan(symptomName)} (key: ${inlineCodeSpan(symptomKey)})`,
    `- **${t('State')}**: **${escapeMarkdownInline(group.state)}**`,
  ];
  if (hasScope) md.push(`- **${t('Scope')}**: ${escapeMarkdownInline(selectionLabel(selection))}`);
  md.push(
    `- **${t('Affected Problems')}**: ${formatCount(group.total)} (${t('Unhandled')}: ${formatCount(group.unhandled)}, ${t('Handled')}: ${formatCount(handled)})`,
    `- **${t('Handling Breakdown')}**: ${t('Acknowledged')}: ${formatCount(group.acknowledged)} · ${t('In Downtime')}: ${formatCount(group.in_downtime)}`,
    `- **${t('Affected Hosts')}**: ${formatCount(group.hosts)} · **${t('Impacts')}**: ${formatCount(group.impacts)} · **${t('Max BI')}**: ${group.max_business_impact}/5`,
  );
  if (firstSeen) md.push(`- **${t('First one')}**: ${escapeMarkdownInline(firstSeen)}`);
  if (latestSeen) md.push(`- **${t('Latest one')}**: ${escapeMarkdownInline(latestSeen)}`);
  if (commonTags.length > 0) {
    md.push(`- **${t('In common:')}** ${commonTags.map(escapeMarkdownInline).join(' · ')}`);
  }
  md.push(`- **${t('Generated')}**: ${generatedAt}`);
  if (url) md.push(`- **${t('Link')}**: ${sanitizeMarkdownUrl(url)}`);

  md.push('', `## ${t('Shared Output')}`, '', fencedCodeBlock(group.output || t('No output')));

  if (sortedPlaces.length > 0) {
    md.push('', `## ${t('Affected Host Groups')}`, '');
    for (const place of sortedPlaces) {
      md.push(
        `- ${inlineCodeSpan(problemGroupLabel('hostgroup', place))}: ${formatCount(place.total)} (${t('Unhandled')}: ${formatCount(place.unhandled)})`,
      );
    }
  }

  if (affectedEntriesMd.length > 0) {
    md.push('', `## ${t('Top Affected Hosts & Services')}`, '');
    for (const entry of affectedEntriesMd) {
      md.push(`- ${entry}`);
    }
    if (moreAffected > 0) {
      md.push(`- _${t('and {count} more', { count: formatCount(moreAffected) })}_`);
    }
  }

  if (sampleDiagnosis && sampleRootCause) {
    const sampleName = objectLabel(
      sampleDiagnosis.target.host_name,
      sampleDiagnosis.target.service_desc,
    );
    md.push(
      '',
      `## ${t('Sample Root-Cause Diagnosis')}`,
      '',
      `- **${t('Sample Target')}**: ${inlineCodeSpan(sampleName)} (**${escapeMarkdownInline(sampleDiagnosis.target.state)}**)`,
      `- **${t('Assessment')}**: ${escapeMarkdownInline(sampleRootCause.summary)}`,
      `- **${t('Confidence')}**: ${t(CONFIDENCE_LABELS[sampleRootCause.confidence])}`,
    );
    if (sampleDiagnosis.chain.length > 1) {
      md.push(
        `- **${t('Dependency Chain')}**: ${sampleDiagnosis.chain.map((node) => `${inlineCodeSpan(objectLabel(node.host_name, node.service_desc))} (${escapeMarkdownInline(node.state)})`).join(' → ')}`,
      );
    }
    for (const item of sampleFindings.slice(0, 5)) {
      md.push(`- **[${item.level}]** ${escapeMarkdownInline(item.text)}`);
    }
  }

  md.push('', ...formatPostmortemChecklistMarkdown());

  // Plain Text
  const txt: string[] = [
    `${group.state} · ${t('Symptom')}: ${symptomName} (${formatCount(group.total)} ${t('problem(s)')})`,
  ];
  if (hasScope) txt.push(`${t('Scope')}: ${selectionLabel(selection)}`);
  txt.push(
    `${t('Affected Problems')}: ${formatCount(group.total)} (${t('Unhandled')}: ${formatCount(group.unhandled)}, ${t('Handled')}: ${formatCount(handled)}, ${t('Acknowledged')}: ${formatCount(group.acknowledged)}, ${t('In Downtime')}: ${formatCount(group.in_downtime)})`,
    `${t('Affected Hosts')}: ${formatCount(group.hosts)} · ${t('Impacts')}: ${formatCount(group.impacts)} · ${t('Max BI')}: ${group.max_business_impact}/5`,
  );
  if (firstSeen) txt.push(`${t('First one')}: ${firstSeen}`);
  if (latestSeen) txt.push(`${t('Latest one')}: ${latestSeen}`);
  if (commonTags.length > 0) txt.push(`${t('In common:')} ${commonTags.join(' · ')}`);
  txt.push(`${t('Shared Output')}: ${group.output || t('No output')}`);

  if (sortedPlaces.length > 0) {
    txt.push('', `${t('Affected Host Groups')}:`);
    for (const place of sortedPlaces) {
      txt.push(
        `- ${problemGroupLabel('hostgroup', place)}: ${formatCount(place.total)} (${t('Unhandled')}: ${formatCount(place.unhandled)})`,
      );
    }
  }

  if (affectedEntriesTxt.length > 0) {
    txt.push('', `${t('Top Affected Hosts & Services')}:`);
    for (const entry of affectedEntriesTxt) {
      txt.push(`- ${entry}`);
    }
    if (moreAffected > 0) {
      txt.push(`- ${t('and {count} more', { count: formatCount(moreAffected) })}`);
    }
  }

  if (sampleDiagnosis && sampleRootCause) {
    const sampleName = objectLabel(
      sampleDiagnosis.target.host_name,
      sampleDiagnosis.target.service_desc,
    );
    txt.push(
      '',
      `${t('Sample Root-Cause Diagnosis')} (${sampleName}):`,
      `- ${sampleRootCause.summary} (${t('Confidence')}: ${t(CONFIDENCE_LABELS[sampleRootCause.confidence])})`,
    );
    if (sampleDiagnosis.chain.length > 1) {
      txt.push(
        `- ${t('Dependency Chain')}: ${sampleDiagnosis.chain.map((node) => `${objectLabel(node.host_name, node.service_desc)} (${node.state})`).join(' -> ')}`,
      );
    }
    for (const item of sampleFindings.slice(0, 5)) {
      txt.push(`- [${item.level}] ${item.text}`);
    }
  }

  if (url) txt.push('', `${t('Link')}: ${url}`);

  return {
    title,
    filename: buildIncidentBriefFilename(input, nowMs),
    markdown: md.join('\n'),
    plainText: txt.join('\n'),
  };
}

/** Generates Markdown + Plain Text incident brief and filename for a scope/group view. */
export function formatGroupIncidentBrief(
  input: GroupIncidentBriefInput,
  nowMs: number,
): IncidentBriefOutput {
  const {
    selection,
    summary,
    topProblems = [],
    topProblemsTotal,
    members = [],
    membersLevel,
    url,
  } = input;
  const scopeTitle = selectionLabel(selection);
  const title = t('Scope Incident Brief: {scope}', { scope: scopeTitle });
  const generatedAt = formatIsoTimestamp(nowMs);
  const problemSince = formatSinceWithDuration(summary.problem_since, nowMs);
  const scopeFields = SELECTION_FIELDS.flatMap((field) => {
    const value = selection[field];
    return value ? [{ label: t(FIELD_LABELS[field]), value: elementLabel(field, value) }] : [];
  });

  const shownProblems = topProblems.slice(0, MAX_GROUP_ITEMS);
  const totalProblemsGroups = topProblemsTotal ?? topProblems.length;
  const moreProblemGroups = Math.max(0, totalProblemsGroups - shownProblems.length);

  const degradedMembers = members
    .filter(
      (node) =>
        node.unhandled > 0 ||
        node.hosts_down > 0 ||
        node.services_critical > 0 ||
        node.services_warning > 0,
    )
    .slice(0, MAX_GROUP_ITEMS);

  // Markdown
  const md: string[] = [
    `# ${escapeMarkdownInline(title)}`,
    '',
    `- **${t('Scope')}**: ${escapeMarkdownInline(scopeTitle)}`,
    `- **${t('Overall Health')}**: ${formatHealth(summary.health_pct)} (**${escapeMarkdownInline(summary.worst_state)}**)`,
    `- **${t('Max BI')}**: ${summary.max_business_impact}/5`,
  ];
  for (const field of scopeFields) {
    md.push(`- **${field.label}**: ${inlineCodeSpan(field.value)}`);
  }
  if (problemSince) md.push(`- **${t('Problem since')}**: ${escapeMarkdownInline(problemSince)}`);
  md.push(`- **${t('Generated')}**: ${generatedAt}`);
  if (url) md.push(`- **${t('Link')}**: ${sanitizeMarkdownUrl(url)}`);

  md.push(
    '',
    `## ${t('Health Breakdown')}`,
    '',
    `- **${t('Hosts')}**: ${formatCount(summary.hosts_total)} total — UP: ${formatCount(summary.hosts_up)}, DOWN: ${formatCount(summary.hosts_down)}, UNREACHABLE: ${formatCount(summary.hosts_unreachable)}, PENDING: ${formatCount(summary.hosts_pending)}`,
    `- **${t('Services')}**: ${formatCount(summary.services_total)} total — OK: ${formatCount(summary.services_ok)}, CRITICAL: ${formatCount(summary.services_critical)}, WARNING: ${formatCount(summary.services_warning)}, UNKNOWN: ${formatCount(summary.services_unknown)}, PENDING: ${formatCount(summary.services_pending)}`,
    `- **${t('Unhandled')}**: ${formatCount(summary.unhandled)} (CRITICAL: ${formatCount(summary.unhandled_critical)}, WARNING: ${formatCount(summary.unhandled_warning)})`,
    `- **${t('Handled')}**: ${formatCount(summary.handled_problems)} (${t('Acknowledged')}: ${formatCount(summary.acknowledged)}, ${t('In Downtime')}: ${formatCount(summary.in_downtime)})`,
    `- **${t('Impacts')}**: ${formatCount(summary.impacts)}`,
  );

  if (shownProblems.length > 0) {
    md.push('', `## ${t('Top Problems')}`, '');
    for (const pg of shownProblems) {
      const label = problemGroupLabel('symptom', pg);
      const output = pg.output ? ` — ${escapeMarkdownInline(pg.output)}` : '';
      md.push(
        `- **${escapeMarkdownInline(pg.state)}** ${inlineCodeSpan(label)} (${formatCount(pg.total)} total, ${formatCount(pg.unhandled)} ${t('to handle')}, ${formatCount(pg.hosts)} ${t('Hosts')}, ${formatCount(pg.impacts)} ${t('Impacts')})${output}`,
      );
    }
    if (moreProblemGroups > 0) {
      md.push(`- _${t('and {count} more', { count: formatCount(moreProblemGroups) })}_`);
    }
  }

  if (degradedMembers.length > 0 && membersLevel) {
    md.push('', `## ${t('Degraded {level}', { level: t(LEVEL_LABELS[membersLevel]) })}`, '');
    for (const node of degradedMembers) {
      const name = elementLabel(membersLevel, node.key);
      md.push(
        `- ${inlineCodeSpan(name)}: ${formatHealth(node.health_pct)} (${escapeMarkdownInline(node.worst_state)}) — ${formatCount(node.unhandled)} ${t('to handle')}, ${formatCount(node.hosts_down)} ${t('Hosts down')}, ${formatCount(node.impacts)} ${t('Impacts')}`,
      );
    }
  }

  md.push('', ...formatPostmortemChecklistMarkdown());

  // Plain Text
  const txt: string[] = [
    `${summary.worst_state} · ${scopeTitle} (${formatHealth(summary.health_pct)})`,
  ];
  if (problemSince) txt.push(`${t('Problem since')}: ${problemSince}`);
  txt.push(
    `${t('Hosts')}: ${formatCount(summary.hosts_total)} (DOWN: ${formatCount(summary.hosts_down)}, UNREACHABLE: ${formatCount(summary.hosts_unreachable)}, UP: ${formatCount(summary.hosts_up)})`,
    `${t('Services')}: ${formatCount(summary.services_total)} (CRITICAL: ${formatCount(summary.services_critical)}, WARNING: ${formatCount(summary.services_warning)}, UNKNOWN: ${formatCount(summary.services_unknown)}, OK: ${formatCount(summary.services_ok)})`,
    `${t('Unhandled')}: ${formatCount(summary.unhandled)} · ${t('Handled')}: ${formatCount(summary.handled_problems)} · ${t('Impacts')}: ${formatCount(summary.impacts)}`,
  );

  if (shownProblems.length > 0) {
    txt.push('', `${t('Top Problems')}:`);
    for (const pg of shownProblems) {
      const label = problemGroupLabel('symptom', pg);
      const output = pg.output ? ` - ${pg.output}` : '';
      txt.push(
        `- ${pg.state} ${label} (${formatCount(pg.total)}, ${formatCount(pg.unhandled)} ${t('to handle')})${output}`,
      );
    }
    if (moreProblemGroups > 0) {
      txt.push(`- ${t('and {count} more', { count: formatCount(moreProblemGroups) })}`);
    }
  }

  if (degradedMembers.length > 0 && membersLevel) {
    txt.push('', `${t('Degraded {level}', { level: t(LEVEL_LABELS[membersLevel]) })}:`);
    for (const node of degradedMembers) {
      const name = elementLabel(membersLevel, node.key);
      txt.push(
        `- ${name}: ${formatHealth(node.health_pct)} (${node.worst_state}, ${formatCount(node.unhandled)} ${t('to handle')})`,
      );
    }
  }

  if (url) txt.push('', `${t('Link')}: ${url}`);

  return {
    title,
    filename: buildIncidentBriefFilename(input, nowMs),
    markdown: md.join('\n'),
    plainText: txt.join('\n'),
  };
}

/** Unified pure entrypoint producing Markdown, Plain Text, title, and sanitized filename. */
export function buildIncidentBrief(
  input: IncidentBriefInput,
  nowMs: number,
): IncidentBriefOutput {
  switch (input.kind) {
    case 'object':
      return formatObjectIncidentBrief(input, nowMs);
    case 'symptom':
      return formatSymptomIncidentBrief(input, nowMs);
    case 'group':
      return formatGroupIncidentBrief(input, nowMs);
    default:
      return assertNever(input, 'IncidentBriefInput');
  }
}
