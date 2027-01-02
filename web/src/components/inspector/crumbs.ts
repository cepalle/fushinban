// SPDX-License-Identifier: AGPL-3.0-or-later

import { SELECTION_FIELDS, elementLabel, type Selection } from '../../explore/selection';
import { t } from '../../i18n/i18n';
import type { InspectTarget } from './inspectTarget';

/** A step of the way to what the panel shows. */
export interface Crumb {
  readonly label: string;
  readonly target: InspectTarget;
}

/** The way from the whole installation down to a selection: each step is a wider view. */
export function selectionCrumbs(selection: Selection): readonly Crumb[] {
  const crumbs: Crumb[] = [{ label: t('Whole installation'), target: { kind: 'group', selection: {} } }];
  let reached: Selection = {};
  for (const field of SELECTION_FIELDS) {
    const value = selection[field];
    if (!value) continue;
    reached = { ...reached, [field]: value };
    crumbs.push({ label: elementLabel(field, value), target: { kind: 'group', selection: reached } });
  }
  return crumbs;
}
