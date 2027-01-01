// SPDX-License-Identifier: AGPL-3.0-or-later

import { suspendConfigEditor, type ConfigEditorModel } from './configEditorMachine';

let kept: { readonly username: string; readonly model: ConfigEditorModel } | null = null;

/**
 * Keeps the unsaved edits of a user, and the change being saved, while the editor is not on screen
 * (another tab, another page).
 * In memory only: configuration files may hold secrets.
 */
export function keepConfigDraft(username: string, model: ConfigEditorModel): void {
  const suspended = suspendConfigEditor(model);
  kept = suspended === null ? null : { username, model: suspended };
}

/** The edits kept for this user, if any. Those of another user are never given. */
export function recallConfigDraft(username: string): ConfigEditorModel | null {
  return kept?.username === username ? kept.model : null;
}
