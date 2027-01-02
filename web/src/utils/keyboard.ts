// SPDX-License-Identifier: AGPL-3.0-or-later

const NON_TYPING_INPUT_TYPES = new Set([
  'checkbox',
  'radio',
  'range',
  'button',
  'submit',
  'reset',
  'file',
  'color',
  'image',
]);

/** Whether a key pressed there belongs to a text/select field being filled in rather than to the page. */
export function isTypingTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  if (target.isContentEditable) return true;
  if (target.tagName === 'TEXTAREA' || target.tagName === 'SELECT') return true;
  if (target instanceof HTMLInputElement) {
    return !NON_TYPING_INPUT_TYPES.has(target.type.toLowerCase());
  }
  return false;
}

/** Alias for `isTypingTarget`, used by page-level keyboard shortcut handlers. */
export const isEditableTarget = isTypingTarget;
