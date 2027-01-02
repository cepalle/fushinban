// SPDX-License-Identifier: AGPL-3.0-or-later

import type { DiffLine } from '../../utils/lineDiff';
import { type Message, msg } from '../../i18n/i18n';

export type UnifiedDiffRowKind = 'header' | 'hunk' | 'add' | 'del' | 'same';

export interface UnifiedDiffRow {
  readonly kind: UnifiedDiffRowKind;
  readonly text: string;
}

export interface LineRange {
  readonly start: number;
  readonly end: number;
}

export interface ConfigSnippet {
  readonly id: string;
  readonly label: Message;
  readonly template: string;
}

export const CONFIG_SNIPPETS: readonly ConfigSnippet[] = [
  {
    id: 'host',
    label: msg('Host block'),
    template: `define host {
    use                     generic-host
    host_name               app-01
    alias                   Application Server 01
    address                 10.0.1.10
    realm                   All
    business_impact         3
}`,
  },
  {
    id: 'service',
    label: msg('Service block'),
    template: `define service {
    use                     generic-service
    host_name               app-01
    service_description     HTTP Health
    check_command           check_http
    check_interval          60
    retry_interval          15
    max_check_attempts      3
}`,
  },
  {
    id: 'command',
    label: msg('Command block'),
    template: `define command {
    command_name            check_custom_http
    command_line            builtin://check_http -H $HOSTADDRESS$ -p 8080 -u /healthz
}`,
  },
  {
    id: 'contact',
    label: msg('Contact block'),
    template: `define contact {
    contact_name            oncall-sre
    alias                   On-Call SRE
    email                   sre@example.internal
    host_notification_period    24x7
    service_notification_period 24x7
}`,
  },
  {
    id: 'timeperiod',
    label: msg('Timeperiod block'),
    template: `define timeperiod {
    timeperiod_name         workhours
    alias                   Business Hours
    monday                  08:00-18:00
    tuesday                 08:00-18:00
    wednesday               08:00-18:00
    thursday                08:00-18:00
    friday                  08:00-18:00
}`,
  },
  {
    id: 'servicedependency',
    label: msg('Service dependency'),
    template: `define servicedependency {
    host_name                       db-01
    service_description             PostgreSQL
    dependent_host_name             app-01
    dependent_service_description   HTTP Health
    execution_failure_criteria      w,u,c
    notification_failure_criteria   w,u,c
}`,
  },
  {
    id: 'bp_rule',
    label: msg('BP Rule service'),
    template: `define service {
    host_name               business-services
    service_description     Checkout Availability
    check_command           bp_rule!(app-01,HTTP Health & db-01,PostgreSQL)
    business_impact         5
}`,
  },
];

/**
 * Parses a raw unified diff string into colorizable rows while preserving exact line text.
 */
export function parseUnifiedDiffText(rawDiff: string): UnifiedDiffRow[] {
  if (!rawDiff) return [];
  const rawLines = rawDiff.replace(/\r\n/g, '\n').split('\n');
  // Trim trailing empty split entry caused by terminal newline.
  if (rawLines.length > 0 && rawLines[rawLines.length - 1] === '') {
    rawLines.pop();
  }
  return rawLines.map((text): UnifiedDiffRow => {
    if (text.startsWith('+++ ') || text.startsWith('--- ') || text.startsWith('diff ')) {
      return { kind: 'header', text };
    }
    if (text.startsWith('@@')) {
      return { kind: 'hunk', text };
    }
    if (text.startsWith('+')) {
      return { kind: 'add', text };
    }
    if (text.startsWith('-')) {
      return { kind: 'del', text };
    }
    return { kind: 'same', text };
  });
}

/**
 * Computes the character selection `[start, end]` spanning a 1-indexed line in `content`.
 */
export function lineSelectionRange(content: string, lineNumber: number): LineRange {
  if (!content) return { start: 0, end: 0 };
  const target = Math.max(1, Math.floor(lineNumber));
  let curLine = 1;
  let lineStart = 0;

  for (let i = 0; i < content.length; i += 1) {
    if (content.charCodeAt(i) === 10) {
      if (curLine === target) {
        const end = i > lineStart && content.charCodeAt(i - 1) === 13 ? i - 1 : i;
        return { start: lineStart, end };
      }
      curLine += 1;
      lineStart = i + 1;
    }
  }

  const end =
    content.length > lineStart && content.charCodeAt(content.length - 1) === 13
      ? content.length - 1
      : content.length;
  return { start: lineStart, end };
}

/** Counts added and removed lines in a computed `DiffLine[]`. */
export function summarizeDiffCounts(lines: readonly DiffLine[]): {
  readonly added: number;
  readonly removed: number;
} {
  let added = 0;
  let removed = 0;
  for (const line of lines) {
    if (line.kind === 'add') added += 1;
    else if (line.kind === 'del') removed += 1;
  }
  return { added, removed };
}

/**
 * Inserts a Nagios/Shinken config snippet at the cursor with clean blank-line separation
 * and returns the updated text plus the selection range of the inserted block.
 */
export function insertSnippetAtCursor(
  content: string,
  selectionStart: number,
  selectionEnd: number,
  snippet: string,
): { readonly content: string; readonly cursorStart: number; readonly cursorEnd: number } {
  const safeStart = Math.max(0, Math.min(selectionStart, content.length));
  const safeEnd = Math.max(safeStart, Math.min(selectionEnd, content.length));
  const before = content.slice(0, safeStart);
  const after = content.slice(safeEnd);

  const leading =
    before.length === 0 ? '' : before.endsWith('\n\n') ? '' : before.endsWith('\n') ? '\n' : '\n\n';
  const trailing = after.length === 0 ? '\n' : after.startsWith('\n') ? '\n' : '\n\n';

  const block = `${leading}${snippet}${trailing}`;
  const cursorStart = before.length + leading.length;
  const cursorEnd = cursorStart + snippet.length;
  return {
    content: `${before}${block}${after}`,
    cursorStart,
    cursorEnd,
  };
}
