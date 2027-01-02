// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { buildUnifiedDiff, computeLineDiff, diffLinePresentation } from './lineDiff';

describe('lineDiff', () => {
  it('handles empty inputs cleanly', () => {
    expect(computeLineDiff('', '')).toEqual([]);
    expect(computeLineDiff('', 'a\nb')).toEqual([
      { kind: 'add', text: 'a' },
      { kind: 'add', text: 'b' },
    ]);
    expect(computeLineDiff('a\nb', '')).toEqual([
      { kind: 'del', text: 'a' },
      { kind: 'del', text: 'b' },
    ]);
  });

  it('normalizes CRLF line endings and detects identical content', () => {
    expect(computeLineDiff('line1\r\nline2', 'line1\nline2')).toEqual([
      { kind: 'same', text: 'line1' },
      { kind: 'same', text: 'line2' },
    ]);
  });

  it('computes minimal LCS diff across insertions, deletions, and replacements', () => {
    const before = 'define host {\n  host_name web-01\n  address 10.0.0.1\n}';
    const after = 'define host {\n  host_name web-01\n  alias Web 1\n  address 10.0.0.2\n}';
    expect(computeLineDiff(before, after)).toEqual([
      { kind: 'same', text: 'define host {' },
      { kind: 'same', text: '  host_name web-01' },
      { kind: 'del', text: '  address 10.0.0.1' },
      { kind: 'add', text: '  alias Web 1' },
      { kind: 'add', text: '  address 10.0.0.2' },
      { kind: 'same', text: '}' },
    ]);
  });

  it('handles pure insertion and pure deletion inside shared prefix/suffix', () => {
    expect(computeLineDiff('a\nc', 'a\nb\nc')).toEqual([
      { kind: 'same', text: 'a' },
      { kind: 'add', text: 'b' },
      { kind: 'same', text: 'c' },
    ]);
    expect(computeLineDiff('a\nb\nc', 'a\nc')).toEqual([
      { kind: 'same', text: 'a' },
      { kind: 'del', text: 'b' },
      { kind: 'same', text: 'c' },
    ]);
  });

  it('falls back to hunk replace without OOM when changed region exceeds MAX_LCS_CELLS', () => {
    const before = ['header', ...Array.from({ length: 501 }, (_, i) => `old-${i}`), 'footer'].join('\n');
    const after = ['header', ...Array.from({ length: 501 }, (_, i) => `new-${i}`), 'footer'].join('\n');
    const diff = computeLineDiff(before, after);
    expect(diff[0]).toEqual({ kind: 'same', text: 'header' });
    expect(diff[1]).toEqual({ kind: 'del', text: 'old-0' });
    expect(diff[501]).toEqual({ kind: 'del', text: 'old-500' });
    expect(diff[502]).toEqual({ kind: 'add', text: 'new-0' });
    expect(diff[diff.length - 1]).toEqual({ kind: 'same', text: 'footer' });
    expect(diff).toHaveLength(1004);
  });

  it('maps each diff line kind to presentation classes and prefixes', () => {
    expect(diffLinePresentation('add')).toEqual({
      className: 'bg-emerald-500/15 text-emerald-300',
      prefix: '+ ',
    });
    expect(diffLinePresentation('del')).toEqual({
      className: 'bg-rose-500/15 text-rose-300',
      prefix: '- ',
    });
    expect(diffLinePresentation('same')).toEqual({
      className: 'text-slate-400',
      prefix: '  ',
    });
  });

  it('builds unified diff hunks for modified and brand-new files, and returns empty string when identical', () => {
    expect(buildUnifiedDiff('same\nline', 'same\nline', 'hosts.cfg')).toBe('');

    const added = buildUnifiedDiff('', 'define host {\n  host_name web-01\n}', 'packs/pack-http.cfg');
    expect(added).toContain('--- /dev/null');
    expect(added).toContain('+++ b/packs/pack-http.cfg');
    expect(added).toContain('@@ -0,0 +1,3 @@');
    expect(added).toContain('+define host {');

    const modified = buildUnifiedDiff(
      'line1\nold\nline3',
      'line1\nnew\nline3',
      'packs/pack-http.cfg',
    );
    expect(modified).toContain('--- a/packs/pack-http.cfg');
    expect(modified).toContain('+++ b/packs/pack-http.cfg');
    expect(modified).toContain('-old');
    expect(modified).toContain('+new');
  });
});
