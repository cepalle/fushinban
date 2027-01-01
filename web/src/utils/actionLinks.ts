// SPDX-License-Identifier: AGPL-3.0-or-later

import { type DisplayText, phrase } from '../i18n/i18n';

export interface ActionLink {
  url: string;
  label: DisplayText;
}

export function isSafeHttpUrl(raw?: string): boolean {
  if (!raw) return false;
  const trimmed = raw.trim();
  if (!trimmed) return false;
  try {
    const parsed = new URL(trimmed);
    return parsed.protocol === 'http:' || parsed.protocol === 'https:';
  } catch {
    return false;
  }
}

const DEFAULT_ACTION_LABEL: DisplayText = phrase('Action URL');

/** Shinken puts several links in one action_url: "URL,ICON,TEXT|URL,ICON,TEXT". */
export function parseActionLinks(raw?: string): ActionLink[] {
  const text = (raw ?? '').trim();
  const links: ActionLink[] = text
    .split('|')
    .map((part) => part.split(','))
    .filter((fields) => fields.length === 3)
    .map(([url = '', , label = '']) => ({
      url: url.trim(),
      label: label.trim() || DEFAULT_ACTION_LABEL,
    }));
  return (links.length > 0 ? links : [{ url: text, label: DEFAULT_ACTION_LABEL }]).filter((link) =>
    isSafeHttpUrl(link.url),
  );
}
