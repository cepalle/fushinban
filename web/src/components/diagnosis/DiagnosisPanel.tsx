// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { ArrowDown, FileCog, Info, Lightbulb, Target } from 'lucide-react';
import type {
  Diagnosis,
  DiagnosisEvent,
  DiagnosisFinding,
  DiagnosisMeasure,
  ExploreObject,
} from '../../api/explore';
import { useNow } from '../../hooks/useNow';
import { Trans } from '../../i18n/Trans';
import { type Message, msg, t } from '../../i18n/i18n';
import { formatNagiosDate, useDateFormat } from '../../utils/dateFormat';
import { formatCount, formatMeasure } from '../../utils/numberFormat';
import { objectLabel } from '../../utils/objectLink';
import { ObjectRow } from '../explore/ObjectRow';
import { InspectLink } from '../inspector/InspectLink';
import { inspectObject, type InspectTarget } from '../inspector/inspectTarget';
import { StateBadge } from '../StateBadge';
import { findingText } from './findingText';

const LEVELS: Readonly<
  Record<DiagnosisFinding['level'], { readonly label: Message; readonly icon: typeof Target; readonly style: string }>
> = {
  cause: {
    label: msg('Cause'),
    icon: Target,
    style: 'border-rose-500/40 bg-rose-500/10 text-rose-800 dark:text-rose-300',
  },
  clue: {
    label: msg('Clue'),
    icon: Lightbulb,
    style: 'border-amber-500/40 bg-amber-500/10 text-amber-800 dark:text-amber-300',
  },
  fact: {
    label: msg('Fact'),
    icon: Info,
    style: 'border-slate-300 bg-slate-500/10 text-slate-700 dark:border-slate-700 dark:text-slate-300',
  },
};

export const Findings: React.FC<{ diagnosis: Diagnosis }> = ({ diagnosis }) => {
  const now = useNow();
  const found = diagnosis.findings.flatMap((finding) => {
    const text = findingText(finding, diagnosis.target, now);
    return text ? [{ finding, text }] : [];
  });
  if (found.length === 0) {
    return (
      <p className="text-xs text-slate-600 dark:text-slate-400">
        {t('Nothing around it explains the problem: start from the output of the check.')}
      </p>
    );
  }
  return (
    <ul className="space-y-1.5" data-testid="diagnosis-findings">
      {found.map(({ finding, text }, i) => {
        const { label, icon: Icon, style } = LEVELS[finding.level];
        return (
          <li key={`${finding.code}-${i}`} className="flex items-start gap-2 text-xs leading-5">
            <span
              className={`mt-px inline-flex w-16 shrink-0 items-center gap-1 rounded border px-1.5 text-[10px] font-semibold ${style}`}
            >
              <Icon className="h-3 w-3" aria-hidden="true" />
              {t(label)}
            </span>
            <span className="min-w-0 break-words text-slate-800 dark:text-slate-200">
              <Trans
                message={text.message}
                values={{
                  ...text.vars,
                  object: finding.object && (
                    <InspectLink
                      target={inspectObject(finding.object.host_name, finding.object.service_desc)}
                      className="font-mono font-semibold text-sky-700 hover:underline dark:text-sky-400"
                    >
                      {objectLabel(finding.object.host_name, finding.object.service_desc)}
                    </InspectLink>
                  ),
                }}
              />
            </span>
          </li>
        );
      })}
    </ul>
  );
};

/** From what started it all down to the object in question. */
export const CauseChain: React.FC<{ chain: readonly ExploreObject[] }> = ({ chain }) => (
  <ol className="space-y-0.5">
    {chain.map((link, i) => (
      <li key={`${link.host_name}/${link.service_desc ?? ''}`}>
        {i > 0 && <ArrowDown className="ml-12 h-3.5 w-3.5 text-slate-500 dark:text-slate-500" aria-hidden="true" />}
        <ObjectRow object={link} showOutput={i === 0} />
      </li>
    ))}
  </ol>
);

const MEASURE_STYLES: Readonly<Record<DiagnosisMeasure['level'], string>> = {
  critical: 'bg-rose-600',
  warning: 'bg-amber-500',
  ok: 'bg-sky-600',
};

/** A measure on a scale that holds its thresholds. */
export const MeasureRow: React.FC<{
  measure: DiagnosisMeasure;
  target: InspectTarget;
  selected?: boolean;
}> = ({ measure, target, selected = false }) => {
  const { label, value, unit, warn, crit, max, level } = measure;
  const top = Math.max(max ?? 0, (crit ?? 0) * 1.1, (warn ?? 0) * 1.1, value, Number.EPSILON);
  const at = (v: number) => `${Math.min(Math.max((v / top) * 100, 0), 100)}%`;
  return (
    <InspectLink
      target={target}
      className={`block rounded-lg px-2 py-1.5 hover:bg-slate-100 dark:hover:bg-slate-800/70 ${selected ? 'bg-sky-500/10' : ''}`}
    >
      <span className="flex items-baseline justify-between gap-2 font-mono text-[11px]">
        <span className="truncate text-slate-700 dark:text-slate-300">{label}</span>
        <span className="shrink-0 font-semibold tabular-nums text-slate-900 dark:text-slate-100">
          {formatMeasure(value, unit)}
        </span>
      </span>
      <span className="relative mt-1 block h-1.5 rounded-full bg-slate-200 dark:bg-slate-800">
        <span className={`absolute inset-y-0 left-0 rounded-full ${MEASURE_STYLES[level]}`} style={{ width: at(value) }} />
        {warn !== undefined && (
          <span className="absolute -inset-y-0.5 w-0.5 bg-amber-500" style={{ left: at(warn) }} title={t('Warning from {value}', { value: formatMeasure(warn, unit) })} />
        )}
        {crit !== undefined && (
          <span className="absolute -inset-y-0.5 w-0.5 bg-rose-600" style={{ left: at(crit) }} title={t('Critical from {value}', { value: formatMeasure(crit, unit) })} />
        )}
      </span>
    </InspectLink>
  );
};

/** What happened around the start of the problem, in order. */
export const EventTimeline: React.FC<{ events: readonly DiagnosisEvent[] }> = ({ events }) => {
  const [dateFormat] = useDateFormat();
  return (
    <ol className="space-y-1 border-l-2 border-slate-200 pl-3 dark:border-slate-800">
      {events.map((event, i) => (
        <li key={`${event.at}-${i}`} className={`text-[11px] leading-5 ${event.target ? 'font-semibold' : ''}`}>
          <time dateTime={event.at} className="mr-2 font-mono tabular-nums text-slate-600 dark:text-slate-400">
            {formatNagiosDate(event.at, dateFormat)}
          </time>
          {event.kind === 'config' ? (
            <span className="inline-flex items-center gap-1 text-slate-800 dark:text-slate-200">
              <FileCog className="h-3 w-3" aria-hidden="true" />
              {event.author
                ? t('{file} changed by {author}', { file: event.text, author: event.author })
                : t('{file} changed', { file: event.text })}
            </span>
          ) : (
            event.object && (
              <>
                <StateBadge state={event.state ?? ''} className="mr-1.5 py-0! text-[10px]!" />
                <InspectLink
                  target={inspectObject(event.object.host_name, event.object.service_desc)}
                  className="font-mono text-sky-700 hover:underline dark:text-sky-400"
                >
                  {objectLabel(event.object.host_name, event.object.service_desc)}
                </InspectLink>
              </>
            )
          )}
        </li>
      ))}
    </ol>
  );
};

export const DiagnosisSection: React.FC<{
  title: string;
  count?: number;
  action?: React.ReactNode;
  children: React.ReactNode;
}> = ({ title, count, action, children }) => (
  <section className="space-y-2">
    <div className="flex items-center justify-between gap-2">
      <h3 className="text-[11px] font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
        {title}
        {count !== undefined && ` (${formatCount(count)})`}
      </h3>
      {action}
    </div>
    {children}
  </section>
);

/** The objects that go with a problem: what suffers from it, or what failed along with it. */
export const RelatedObjects: React.FC<{
  title: string;
  total: number;
  items: readonly ExploreObject[];
  action?: React.ReactNode;
}> = ({ title, total, items, action }) => {
  if (total === 0) return null;
  const more = total - items.length;
  return (
    <DiagnosisSection title={title} count={total} action={action}>
      <div>
        {items.map((object) => (
          <ObjectRow key={`${object.host_name}/${object.service_desc ?? ''}`} object={object} showOutput={false} />
        ))}
        {more > 0 && (
          <p className="px-2 pt-1 text-[11px] text-slate-600 dark:text-slate-400">
            {t('and {count} more', { count: formatCount(more) })}
          </p>
        )}
      </div>
    </DiagnosisSection>
  );
};
