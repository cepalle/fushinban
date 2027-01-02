// SPDX-License-Identifier: AGPL-3.0-or-later

import {
  SELECTION_FIELDS,
  cleanSelection,
  isEmptySelection,
  selectionLabel,
  type Selection,
} from '../../explore/selection';
import { objectLabel } from '../../utils/objectLink';
import { t } from '../../i18n/i18n';

/** What the side panel shows, from a part of the installation down to one measure. */
export type InspectTarget =
  | { readonly kind: 'group'; readonly selection: Selection }
  | { readonly kind: 'symptom'; readonly symptom: string; readonly selection?: Selection }
  | {
      readonly kind: 'object';
      readonly host: string;
      readonly service?: string;
      readonly metric?: string;
    };

/** The parameter of the address that opens the panel: it can be sent to someone else as it is. */
export const INSPECT_PARAM = 'inspect';

export function inspectObject(host: string, service?: string, metric?: string): InspectTarget {
  return { kind: 'object', host, ...(service ? { service } : {}), ...(metric ? { metric } : {}) };
}

function writeSelection(params: URLSearchParams, selection: Selection): void {
  for (const field of SELECTION_FIELDS) {
    const value = selection[field];
    if (value) params.set(field, value);
  }
}

/** Writes a target as one value of an address: "object?host=web-1&service=HTTP". */
export function encodeTarget(target: InspectTarget): string {
  const params = new URLSearchParams();
  switch (target.kind) {
    case 'group':
      writeSelection(params, target.selection);
      break;
    case 'symptom':
      params.set('key', target.symptom);
      writeSelection(params, target.selection ?? {});
      break;
    case 'object':
      params.set('host', target.host);
      if (target.service) params.set('service', target.service);
      if (target.metric) params.set('metric', target.metric);
      break;
  }
  return `${target.kind}?${params.toString()}`;
}

/** Reads a target back. Anything else than what encodeTarget writes opens nothing. */
export function parseTarget(raw: string | null): InspectTarget | null {
  if (!raw) return null;
  const mark = raw.indexOf('?');
  if (mark < 0) return null;
  const params = new URLSearchParams(raw.slice(mark + 1));
  const selection = cleanSelection(Object.fromEntries(params));
  switch (raw.slice(0, mark)) {
    case 'group':
      return { kind: 'group', selection };
    case 'symptom': {
      const symptom = params.get('key') ?? '';
      if (!/^[0-9a-f]{1,32}$/.test(symptom)) return null;
      return { kind: 'symptom', symptom, ...(isEmptySelection(selection) ? {} : { selection }) };
    }
    case 'object': {
      const host = params.get('host') ?? '';
      if (host === '') return null;
      return inspectObject(host, params.get('service') ?? undefined, params.get('metric') ?? undefined);
    }
    default:
      return null;
  }
}

/** The address of the same page with the panel open on `target`, or closed without one. */
export function searchWithTarget(search: string, target: InspectTarget | null): string {
  const params = new URLSearchParams(search);
  if (target === null) params.delete(INSPECT_PARAM);
  else params.set(INSPECT_PARAM, encodeTarget(target));
  const next = params.toString();
  return next ? `?${next}` : '';
}

export function targetLabel(target: InspectTarget): string {
  switch (target.kind) {
    case 'group':
      return selectionLabel(target.selection);
    case 'symptom':
      return t('Same symptom');
    case 'object':
      return objectLabel(target.host, target.service);
  }
}

export function sameTarget(a: InspectTarget | null, b: InspectTarget | null): boolean {
  if (a === null || b === null) return a === b;
  return encodeTarget(a) === encodeTarget(b);
}
