// SPDX-License-Identifier: AGPL-3.0-or-later

import type {
  EffectiveRetentionPolicy,
  RetentionPruneRequest,
  RetentionStats,
} from '../../api/types';
import { type Message, msg, type Phrase, phrase } from '../../i18n/i18n';

export interface RetentionOverrideInputs {
  readonly perfdataDays: string;
  readonly rollupDays: string;
  readonly historyDays: string;
  readonly notifDays: string;
  readonly auditDays: string;
}

export interface RetentionPolicyRow {
  readonly key: keyof EffectiveRetentionPolicy;
  readonly label: Message;
  readonly defaultDays: number;
  readonly effectiveDays: number;
  readonly overridden: boolean;
  readonly aggressive: boolean;
}

export interface RetentionStorageSegment {
  readonly table: string;
  readonly label: Message;
  readonly rows: number;
  readonly sharePct: number;
  readonly barClass: string;
  readonly dotClass: string;
}

export function buildEffectiveRetentionSummary(
  payload: RetentionPruneRequest,
  serverPolicy: EffectiveRetentionPolicy,
): readonly RetentionPolicyRow[] {
  const entries: ReadonlyArray<{
    readonly key: keyof EffectiveRetentionPolicy;
    readonly label: Message;
    readonly defaultDays: number;
    readonly overrideValue?: number;
  }> = [
    {
      key: 'perfdata_days',
      label: msg('Raw Perfdata'),
      defaultDays: serverPolicy.perfdata_days,
      overrideValue: payload.perfdata_days,
    },
    {
      key: 'hourly_rollup_days',
      label: msg('Hourly Rollups'),
      defaultDays: serverPolicy.hourly_rollup_days,
      overrideValue: payload.hourly_rollup_days,
    },
    {
      key: 'history_days',
      label: msg('State History'),
      defaultDays: serverPolicy.history_days,
      overrideValue: payload.history_days,
    },
    {
      key: 'notification_days',
      label: msg('Notifications'),
      defaultDays: serverPolicy.notification_days,
      overrideValue: payload.notification_days,
    },
    {
      key: 'audit_days',
      label: msg('Audit Log'),
      defaultDays: serverPolicy.audit_days,
      overrideValue: payload.audit_days,
    },
    {
      key: 'comments_days',
      label: msg('Comments'),
      defaultDays: serverPolicy.comments_days,
      overrideValue: payload.comments_days,
    },
    {
      key: 'output_dict_days',
      label: msg('Output Dictionary'),
      defaultDays: serverPolicy.output_dict_days,
    },
  ];

  return entries.map((item) => {
    const overridden = item.overrideValue !== undefined;
    const effectiveDays = item.overrideValue ?? item.defaultDays;
    return {
      key: item.key,
      label: item.label,
      defaultDays: item.defaultDays,
      effectiveDays,
      overridden,
      aggressive: overridden && effectiveDays < item.defaultDays,
    };
  });
}

export function buildRetentionStorageSegments(
  stats: RetentionStats,
): { readonly totalRows: number; readonly segments: readonly RetentionStorageSegment[] } {
  const raw: ReadonlyArray<Omit<RetentionStorageSegment, 'sharePct'>> = [
    {
      table: 'perfdata_points',
      label: msg('Raw Perfdata'),
      rows: Math.max(0, stats.perfdata_rows),
      barClass: 'bg-sky-500',
      dotClass: 'bg-sky-500',
    },
    {
      table: 'perfdata_hourly',
      label: msg('Hourly Rollups'),
      rows: Math.max(0, stats.hourly_rollup_rows),
      barClass: 'bg-indigo-500',
      dotClass: 'bg-indigo-500',
    },
    {
      table: 'state_history',
      label: msg('State History'),
      rows: Math.max(0, stats.history_rows),
      barClass: 'bg-amber-500',
      dotClass: 'bg-amber-500',
    },
    {
      table: 'notifications',
      label: msg('Notifications'),
      rows: Math.max(0, stats.notification_rows),
      barClass: 'bg-rose-500',
      dotClass: 'bg-rose-500',
    },
    {
      table: 'audit_log',
      label: msg('Audit Log'),
      rows: Math.max(0, stats.audit_rows),
      barClass: 'bg-emerald-500',
      dotClass: 'bg-emerald-500',
    },
    {
      table: 'output_dictionary',
      label: msg('Output Dictionary'),
      rows: Math.max(0, stats.output_dictionary_rows),
      barClass: 'bg-violet-500',
      dotClass: 'bg-violet-500',
    },
  ];

  let totalRows = 0;
  for (const item of raw) {
    totalRows += item.rows;
  }

  const segments = raw.map((item) => ({
    ...item,
    sharePct: totalRows > 0 ? (item.rows / totalRows) * 100 : 0,
  }));

  return { totalRows, segments };
}

export type RetentionOverridesResult =
  | { readonly ok: true; readonly payload: RetentionPruneRequest }
  | { readonly ok: false; readonly error: Phrase; readonly invalidFields: readonly Message[] };

function parsePositiveInteger(raw: string): number | null | 'empty' {
  const trimmed = raw.trim();
  if (!trimmed) return 'empty';
  if (!/^\d+$/.test(trimmed)) return null;
  const n = Number(trimmed);
  if (!Number.isSafeInteger(n) || n <= 0) return null;
  return n;
}

/**
 * Pure parser and validator for optional SQL retention TTL overrides.
 * Blank fields inherit server defaults; non-empty values must be positive whole integers.
 */
export function parseRetentionOverrides(
  inputs: RetentionOverrideInputs,
): RetentionOverridesResult {
  const payload: RetentionPruneRequest = {};
  const invalidFields: Message[] = [];

  const specs: ReadonlyArray<{
    readonly raw: string;
    readonly label: Message;
    readonly assign: (n: number) => void;
  }> = [
    {
      raw: inputs.perfdataDays,
      label: msg('Perfdata Days'),
      assign: (n) => {
        payload.perfdata_days = n;
      },
    },
    {
      raw: inputs.rollupDays,
      label: msg('Hourly Rollup Days'),
      assign: (n) => {
        payload.hourly_rollup_days = n;
      },
    },
    {
      raw: inputs.historyDays,
      label: msg('State History Days'),
      assign: (n) => {
        payload.history_days = n;
      },
    },
    {
      raw: inputs.notifDays,
      label: msg('Notification Days'),
      assign: (n) => {
        payload.notification_days = n;
      },
    },
    {
      raw: inputs.auditDays,
      label: msg('Audit Log Days'),
      assign: (n) => {
        payload.audit_days = n;
      },
    },
  ];

  for (const spec of specs) {
    const parsed = parsePositiveInteger(spec.raw);
    if (parsed === null) {
      invalidFields.push(spec.label);
    } else if (parsed !== 'empty') {
      spec.assign(parsed);
    }
  }

  if (invalidFields.length > 0) {
    return {
      ok: false,
      invalidFields,
      error: phrase('TTL overrides must be positive whole numbers (invalid: {fields}).', {
        fields: invalidFields.map((field) => phrase(field)),
      }),
    };
  }

  return { ok: true, payload };
}
