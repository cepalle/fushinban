// SPDX-License-Identifier: AGPL-3.0-or-later

import { assertNever } from './assertNever';

export type DiffLineKind = 'same' | 'add' | 'del';

export interface DiffLine {
  readonly kind: DiffLineKind;
  readonly text: string;
}

export interface DiffLinePresentation {
  readonly className: string;
  readonly prefix: string;
}

export const MAX_LCS_CELLS = 250_000;

export function diffLinePresentation(kind: DiffLineKind): DiffLinePresentation {
  switch (kind) {
    case 'add':
      return { className: 'bg-emerald-500/15 text-emerald-300', prefix: '+ ' };
    case 'del':
      return { className: 'bg-rose-500/15 text-rose-300', prefix: '- ' };
    case 'same':
      return { className: 'text-slate-400', prefix: '  ' };
    default:
      return assertNever(kind, 'lineDiff kind');
  }
}

export function computeLineDiff(before: string, after: string): DiffLine[] {
  const a = before ? before.replace(/\r\n/g, '\n').split('\n') : [];
  const b = after ? after.replace(/\r\n/g, '\n').split('\n') : [];

  if (a.length === 0 && b.length === 0) return [];
  if (a.length === 0) return b.map((text) => ({ kind: 'add', text }));
  if (b.length === 0) return a.map((text) => ({ kind: 'del', text }));

  // Trim shared leading/trailing lines so the LCS matrix only spans the changed hunk.
  let prefix = 0;
  while (prefix < a.length && prefix < b.length && a[prefix] === b[prefix]) {
    prefix += 1;
  }
  let suffix = 0;
  while (
    suffix < a.length - prefix &&
    suffix < b.length - prefix &&
    a[a.length - 1 - suffix] === b[b.length - 1 - suffix]
  ) {
    suffix += 1;
  }

  const aMid = a.slice(prefix, a.length - suffix);
  const bMid = b.slice(prefix, b.length - suffix);
  const prefixLines: DiffLine[] = a.slice(0, prefix).map((text) => ({ kind: 'same', text }));
  const suffixLines: DiffLine[] =
    suffix > 0 ? a.slice(a.length - suffix).map((text) => ({ kind: 'same', text })) : [];

  if (aMid.length === 0 && bMid.length === 0) {
    return prefixLines;
  }
  if (aMid.length === 0) {
    return [...prefixLines, ...bMid.map((text) => ({ kind: 'add' as const, text })), ...suffixLines];
  }
  if (bMid.length === 0) {
    return [...prefixLines, ...aMid.map((text) => ({ kind: 'del' as const, text })), ...suffixLines];
  }

  if (aMid.length * bMid.length > MAX_LCS_CELLS) {
    return [
      ...prefixLines,
      ...aMid.map((text) => ({ kind: 'del' as const, text })),
      ...bMid.map((text) => ({ kind: 'add' as const, text })),
      ...suffixLines,
    ];
  }

  const m = aMid.length;
  const n = bMid.length;
  const dp: number[][] = Array.from({ length: m + 1 }, () => new Array<number>(n + 1).fill(0));
  for (let i = m - 1; i >= 0; i -= 1) {
    const row = dp[i];
    const nextRow = dp[i + 1];
    if (!row || !nextRow) continue;
    for (let j = n - 1; j >= 0; j -= 1) {
      if (aMid[i] === bMid[j]) {
        row[j] = (nextRow[j + 1] ?? 0) + 1;
      } else {
        row[j] = Math.max(nextRow[j] ?? 0, row[j + 1] ?? 0);
      }
    }
  }

  const out: DiffLine[] = [...prefixLines];
  let i = 0;
  let j = 0;
  while (i < m && j < n) {
    const ai = aMid[i] ?? '';
    const bj = bMid[j] ?? '';
    if (ai === bj) {
      out.push({ kind: 'same', text: ai });
      i += 1;
      j += 1;
    } else if ((dp[i + 1]?.[j] ?? 0) >= (dp[i]?.[j + 1] ?? 0)) {
      out.push({ kind: 'del', text: ai });
      i += 1;
    } else {
      out.push({ kind: 'add', text: bj });
      j += 1;
    }
  }
  while (i < m) {
    out.push({ kind: 'del', text: aMid[i] ?? '' });
    i += 1;
  }
  while (j < n) {
    out.push({ kind: 'add', text: bMid[j] ?? '' });
    j += 1;
  }
  return [...out, ...suffixLines];
}

/**
 * Renders a standard unified diff string (`---`/`+++`/`@@` hunks) from `before` and `after`
 * suitable for `UnifiedDiffBlock`. Returns an empty string when there are no line changes.
 */
export function buildUnifiedDiff(
  before: string,
  after: string,
  path: string,
  contextLines = 3,
): string {
  const diff = computeLineDiff(before, after);
  if (!diff.some((line) => line.kind !== 'same')) {
    return '';
  }

  const ctx = Math.max(0, Math.floor(contextLines));
  const changedIndices: number[] = [];
  for (let i = 0; i < diff.length; i += 1) {
    if (diff[i]?.kind !== 'same') changedIndices.push(i);
  }
  if (changedIndices.length === 0) return '';

  // Precompute 1-based line numbers in old (a) and new (b) at each diff position.
  const oldLineAt = new Array<number>(diff.length + 1);
  const newLineAt = new Array<number>(diff.length + 1);
  let oldCursor = 1;
  let newCursor = 1;
  for (let i = 0; i < diff.length; i += 1) {
    oldLineAt[i] = oldCursor;
    newLineAt[i] = newCursor;
    const kind = diff[i]?.kind;
    if (kind === 'same' || kind === 'del') oldCursor += 1;
    if (kind === 'same' || kind === 'add') newCursor += 1;
  }
  oldLineAt[diff.length] = oldCursor;
  newLineAt[diff.length] = newCursor;

  // Group nearby changed indices into hunks separated by > 2*ctx unchanged lines.
  const hunks: Array<{ start: number; end: number }> = [];
  for (const idx of changedIndices) {
    const start = Math.max(0, idx - ctx);
    const end = Math.min(diff.length - 1, idx + ctx);
    const prev = hunks[hunks.length - 1];
    if (prev && start <= prev.end + 1) {
      prev.end = Math.max(prev.end, end);
    } else {
      hunks.push({ start, end });
    }
  }

  const lines: string[] = [
    `--- ${before ? `a/${path}` : '/dev/null'}`,
    `+++ ${after ? `b/${path}` : '/dev/null'}`,
  ];

  for (const hunk of hunks) {
    let oldCount = 0;
    let newCount = 0;
    const body: string[] = [];
    for (let i = hunk.start; i <= hunk.end; i += 1) {
      const entry = diff[i];
      if (!entry) continue;
      if (entry.kind === 'same') {
        oldCount += 1;
        newCount += 1;
        body.push(` ${entry.text}`);
      } else if (entry.kind === 'del') {
        oldCount += 1;
        body.push(`-${entry.text}`);
      } else {
        newCount += 1;
        body.push(`+${entry.text}`);
      }
    }
    const oldStart = oldCount === 0 ? Math.max(0, (oldLineAt[hunk.start] ?? 1) - 1) : (oldLineAt[hunk.start] ?? 1);
    const newStart = newCount === 0 ? Math.max(0, (newLineAt[hunk.start] ?? 1) - 1) : (newLineAt[hunk.start] ?? 1);
    lines.push(`@@ -${oldStart},${oldCount} +${newStart},${newCount} @@`);
    lines.push(...body);
  }

  return `${lines.join('\n')}\n`;
}
