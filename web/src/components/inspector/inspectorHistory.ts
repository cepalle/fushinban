// SPDX-License-Identifier: AGPL-3.0-or-later

import { assertNever } from '../../utils/assertNever';
import { encodeTarget, type InspectTarget } from './inspectTarget';

const MAX_INSPECTOR_HISTORY = 25;

export interface InspectorHistoryState {
  readonly current: InspectTarget | null;
  readonly stack: readonly InspectTarget[];
}

export type InspectorHistoryMsg =
  | {
      readonly type: 'sync';
      readonly target: InspectTarget | null;
      readonly navType?: 'POP' | 'PUSH' | 'REPLACE';
    }
  | { readonly type: 'pop' };

/** What the panel is about, ignoring which perfdata metric is selected on the same object. */
export function inspectorSubjectKey(target: InspectTarget | null): string | null {
  if (target === null) return null;
  return encodeTarget(target.kind === 'object' ? { ...target, metric: undefined } : target);
}

export function createInspectorHistory(initial: InspectTarget | null): InspectorHistoryState {
  return { current: initial, stack: [] };
}

export function inspectorPreviousTarget(state: InspectorHistoryState): InspectTarget | null {
  return state.stack.length > 0 ? (state.stack[state.stack.length - 1] ?? null) : null;
}

/**
 * Pure reducer maintaining the in-panel navigation trail (`Group -> Symptom -> Host -> Service`).
 * - Closing the panel clears the trail.
 * - Switching only the selected metric on the same object does not push a duplicate history step.
 * - Browser POP matching the top of the stack pops it so the `Back` button stays in sync.
 */
export function updateInspectorHistory(
  state: InspectorHistoryState,
  msg: InspectorHistoryMsg,
): InspectorHistoryState {
  switch (msg.type) {
    case 'pop': {
      if (state.stack.length === 0) return state;
      const previous = state.stack[state.stack.length - 1];
      if (!previous) return state;
      return {
        current: previous,
        stack: state.stack.slice(0, -1),
      };
    }
    case 'sync': {
      if (msg.target === null) {
        return state.current === null && state.stack.length === 0
          ? state
          : { current: null, stack: [] };
      }
      if (state.current === null) {
        return { current: msg.target, stack: [] };
      }
      const prevSubject = inspectorSubjectKey(state.current);
      const nextSubject = inspectorSubjectKey(msg.target);
      if (prevSubject === nextSubject) {
        return encodeTarget(state.current) === encodeTarget(msg.target)
          ? state
          : { current: msg.target, stack: state.stack };
      }
      const top = state.stack[state.stack.length - 1];
      if (msg.navType === 'POP' && top && inspectorSubjectKey(top) === nextSubject) {
        return {
          current: msg.target,
          stack: state.stack.slice(0, -1),
        };
      }
      const nextStack = [...state.stack, state.current].slice(-MAX_INSPECTOR_HISTORY);
      return {
        current: msg.target,
        stack: nextStack,
      };
    }
    default:
      return assertNever(msg, 'InspectorHistoryMsg');
  }
}
