// SPDX-License-Identifier: AGPL-3.0-or-later

import { t } from '../i18n/i18n';

export interface ActionLink {
  url: string;
  label: string;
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

/** Shinken puts several links in one action_url: "URL,ICON,TEXT|URL,ICON,TEXT". */
export function parseActionLinks(raw?: string): ActionLink[] {
  const text = (raw ?? '').trim();
  const links = text
    .split('|')
    .map((part) => part.split(','))
    .filter((fields) => fields.length === 3)
    .map(([url = '', , label = '']) => ({ url: url.trim(), label: label.trim() || t('Action URL') }));
  return (links.length > 0 ? links : [{ url: text, label: t('Action URL') }]).filter((link) => isSafeHttpUrl(link.url));
}
