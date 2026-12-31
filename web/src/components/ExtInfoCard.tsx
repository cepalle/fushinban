// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { ExternalLink, FileText, Image, MapPin, Wrench } from 'lucide-react';

export interface ExtInfoMetadata {
  notes?: string;
  notes_url?: string;
  action_url?: string;
  icon_image?: string;
  icon_image_alt?: string;
  coords_2d?: string;
}

function isSafeHttpUrl(raw?: string): boolean {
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

interface ActionLink {
  url: string;
  label: string;
}

/** Shinken puts several links in one action_url: "URL,ICON,TEXT|URL,ICON,TEXT". */
export function parseActionLinks(raw?: string): ActionLink[] {
  const text = (raw ?? '').trim();
  const links = text
    .split('|')
    .map((part) => part.split(','))
    .filter((fields) => fields.length === 3)
    .map(([url, , label]) => ({ url: url.trim(), label: label.trim() || 'Action URL' }));
  return (links.length > 0 ? links : [{ url: text, label: 'Action URL' }]).filter((l) => isSafeHttpUrl(l.url));
}

export const ExtInfoCard: React.FC<{ info: ExtInfoMetadata }> = ({ info }) => {
  const hasNotes = Boolean(info.notes?.trim());
  const hasNotesUrl = Boolean(info.notes_url?.trim());
  const hasActionUrl = Boolean(info.action_url?.trim());
  const hasIcon = Boolean(info.icon_image?.trim());
  const hasCoords = Boolean(info.coords_2d?.trim());

  if (!hasNotes && !hasNotesUrl && !hasActionUrl && !hasIcon && !hasCoords) {
    return null;
  }

  const safeNotesUrl = isSafeHttpUrl(info.notes_url) ? (info.notes_url ?? '').trim() : null;
  const actionLinks = parseActionLinks(info.action_url);

  return (
    <div
      data-testid="extinfo-section"
      className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/60 px-4 py-3 text-xs space-y-2.5"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="text-[11px] font-semibold uppercase tracking-wider text-slate-500 dark:text-slate-400">
          Extended Info &amp; Runbooks
        </span>
        <div className="flex flex-wrap items-center gap-2">
          {hasIcon && (
            <span
              title={info.icon_image_alt || info.icon_image}
              className="inline-flex items-center gap-1.5 rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 py-0.5 font-mono text-[11px] text-slate-700 dark:text-slate-300"
            >
              <Image className="h-3 w-3 text-sky-500" />
              {info.icon_image}
              {info.icon_image_alt ? ` (${info.icon_image_alt})` : ''}
            </span>
          )}
          {hasCoords && (
            <span className="inline-flex items-center gap-1 rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 py-0.5 font-mono text-[11px] text-slate-700 dark:text-slate-300">
              <MapPin className="h-3 w-3 text-emerald-500" />
              coords: {info.coords_2d}
            </span>
          )}
        </div>
      </div>

      {hasNotes && (
        <div className="flex items-start gap-2 text-slate-700 dark:text-slate-300">
          <FileText className="mt-0.5 h-3.5 w-3.5 shrink-0 text-slate-400" />
          <p className="leading-relaxed">{info.notes}</p>
        </div>
      )}

      {(safeNotesUrl || actionLinks.length > 0) && (
        <div className="flex flex-wrap items-center gap-2 pt-0.5">
          {safeNotesUrl && (
            <a
              href={safeNotesUrl}
              target="_blank"
              rel="noopener noreferrer"
              className="inline-flex items-center gap-1.5 rounded-lg border border-sky-500/35 bg-sky-500/10 px-2.5 py-1 font-medium text-sky-700 dark:text-sky-300 hover:bg-sky-500/20"
            >
              <ExternalLink className="h-3 w-3" />
              Notes / Runbook
            </a>
          )}
          {actionLinks.map((link) => (
            <a
              key={`${link.url} ${link.label}`}
              href={link.url}
              target="_blank"
              rel="noopener noreferrer"
              className="inline-flex items-center gap-1.5 rounded-lg border border-indigo-500/35 bg-indigo-500/10 px-2.5 py-1 font-medium text-indigo-700 dark:text-indigo-300 hover:bg-indigo-500/20"
            >
              <Wrench className="h-3 w-3" />
              {link.label}
              <ExternalLink className="h-3 w-3" />
            </a>
          ))}
        </div>
      )}
    </div>
  );
};
