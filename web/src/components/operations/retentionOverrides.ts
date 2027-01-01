// SPDX-License-Identifier: AGPL-3.0-or-later

import type { RetentionPruneRequest } from '../../api/types';
import { type Message, msg, type Phrase, phrase } from '../../i18n/i18n';

export interface RetentionOverrideInputs {
  readonly perfdataDays: string;
  readonly rollupDays: string;
  readonly historyDays: string;
  readonly notifDays: string;
  readonly auditDays: string;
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
