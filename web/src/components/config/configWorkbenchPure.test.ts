// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { computeLineDiff } from '../../utils/lineDiff';
import {
  CONFIG_SNIPPETS,
  insertSnippetAtCursor,
  lineSelectionRange,
  parseUnifiedDiffText,
  summarizeDiffCounts,
} from './configWorkbenchPure';

describe('configWorkbenchPure', () => {
  it('parses unified diff strings into colorized header, hunk, add, del, and context rows', () => {
    const raw = [
      '--- a/hosts.cfg',
      '+++ b/hosts.cfg',
      '@@ -1,3 +1,3 @@',
      ' define host {',
      '-  address 10.0.0.1',
      '+  address 10.0.0.2',
      ' }',
      '',
    ].join('\n');

    expect(parseUnifiedDiffText(raw)).toEqual([
      { kind: 'header', text: '--- a/hosts.cfg' },
      { kind: 'header', text: '+++ b/hosts.cfg' },
      { kind: 'hunk', text: '@@ -1,3 +1,3 @@' },
      { kind: 'same', text: ' define host {' },
      { kind: 'del', text: '-  address 10.0.0.1' },
      { kind: 'add', text: '+  address 10.0.0.2' },
      { kind: 'same', text: ' }' },
    ]);
    expect(parseUnifiedDiffText('')).toEqual([]);
  });

  it('computes exact 1-indexed line selection ranges across LF, CRLF, and out-of-bounds lines', () => {
    const lf = 'line one\nline two\nline three';
    expect(lineSelectionRange(lf, 1)).toEqual({ start: 0, end: 8 });
    expect(lineSelectionRange(lf, 2)).toEqual({ start: 9, end: 17 });
    expect(lineSelectionRange(lf, 3)).toEqual({ start: 18, end: 28 });
    // Beyond EOF clamps to last line
    expect(lineSelectionRange(lf, 99)).toEqual({ start: 18, end: 28 });
    // Non-positive clamps to line 1
    expect(lineSelectionRange(lf, 0)).toEqual({ start: 0, end: 8 });

    const crlf = 'first\r\nsecond\r\nthird';
    expect(lineSelectionRange(crlf, 2)).toEqual({ start: 7, end: 13 });
    expect(lineSelectionRange('', 1)).toEqual({ start: 0, end: 0 });
  });

  it('summarizes added and removed diff line counts accurately', () => {
    const diff = computeLineDiff('a\nb\nc', 'a\nb2\nc\nd');
    expect(summarizeDiffCounts(diff)).toEqual({ added: 2, removed: 1 });
  });

  it('inserts snippets cleanly with blank-line separation and tracks selection bounds', () => {
    const hostSnippet = CONFIG_SNIPPETS.find((s) => s.id === 'host');
    expect(hostSnippet).toBeDefined();
    if (!hostSnippet) return;

    const emptyRes = insertSnippetAtCursor('', 0, 0, hostSnippet.template);
    expect(emptyRes.content).toBe(`${hostSnippet.template}\n`);
    expect(emptyRes.content.slice(emptyRes.cursorStart, emptyRes.cursorEnd)).toBe(
      hostSnippet.template,
    );

    const appended = insertSnippetAtCursor('# existing', 10, 10, 'define host {}');
    expect(appended.content).toBe('# existing\n\ndefine host {}\n');
    expect(appended.content.slice(appended.cursorStart, appended.cursorEnd)).toBe(
      'define host {}',
    );
  });
});
