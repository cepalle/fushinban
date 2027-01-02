// SPDX-License-Identifier: AGPL-3.0-or-later

import type { ExploreLevel, ExploreNode, ProblemGroup, ProblemGroupBy } from '../api/explore';
import { inspectObject, type InspectTarget } from '../components/inspector/inspectTarget';
import { t } from '../i18n/i18n';
import { objectLabel } from '../utils/objectLink';
import { elementLabel, narrowSelection, type Selection } from './selection';

/** What an element of a level opens in the side panel: an object, or a smaller part. */
export function nodeTarget(selection: Selection, level: ExploreLevel, node: ExploreNode): InspectTarget {
  if (node.object && (level === 'host' || level === 'service')) {
    return inspectObject(node.object.host_name, node.object.service_desc);
  }
  return { kind: 'group', selection: narrowSelection(selection, level, node.key) };
}

export function nodeLabel(level: ExploreLevel, node: ExploreNode, selection: Selection = {}): string {
  const { object } = node;
  if (level === 'service' && object) {
    return selection.host ? (object.service_desc ?? object.host_name) : objectLabel(object.host_name, object.service_desc);
  }
  return elementLabel(level, node.key);
}

/** What a group of problems opens in the side panel. */
export function problemGroupTarget(selection: Selection, by: ProblemGroupBy, group: ProblemGroup): InspectTarget {
  if (by === 'symptom') return { kind: 'symptom', symptom: group.key, selection };
  if (by === 'host') return inspectObject(group.key);
  return { kind: 'group', selection: narrowSelection(selection, by, group.key) };
}

/** Names a group of problems: its check, or what the problems were grouped by. */
export function problemGroupLabel(by: ProblemGroupBy, group: ProblemGroup): string {
  if (by === 'symptom') return group.service_desc || t('Host check');
  return elementLabel(by, group.key);
}
