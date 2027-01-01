// SPDX-License-Identifier: AGPL-3.0-or-later

/** Whether a key pressed there belongs to a field being filled in rather than to the page. */
export function isTypingTarget(target: EventTarget | null): boolean {
  return (
    target instanceof HTMLElement &&
    (target.matches('input, textarea, select') || target.isContentEditable)
  );
}
