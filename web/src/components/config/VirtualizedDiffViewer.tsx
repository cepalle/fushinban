// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useRef } from 'react';
import { useVirtualList } from '../../hooks/useVirtualList';
import { assertNever } from '../../utils/assertNever';
import { diffLinePresentation, type DiffLine } from '../../utils/lineDiff';
import { t } from '../../i18n/i18n';
import { parseUnifiedDiffText, type UnifiedDiffRowKind } from './configWorkbenchPure';

export const VirtualizedDiffViewer: React.FC<{
  lines: readonly DiffLine[];
  maxHeightClass?: string;
  testId?: string;
  emptyLabel?: string;
}> = ({
  lines,
  maxHeightClass = 'max-h-72',
  testId = 'config-diff-virtual-scroll',
  emptyLabel,
}) => {
  const { scrollRef, virtualizer, virtualItems, paddingTop, paddingBottom } = useVirtualList({
    count: lines.length,
    estimateSize: 20,
    overscan: 16,
  });

  const firstChangedIndex = useMemo(() => lines.findIndex((line) => line.kind !== 'same'), [lines]);
  const didAutoScrollRef = useRef(false);

  useEffect(() => {
    didAutoScrollRef.current = false;
  }, [lines]);

  useEffect(() => {
    if (didAutoScrollRef.current || firstChangedIndex <= 0) return;
    const el = scrollRef.current;
    if (!el || typeof el.scrollTo !== 'function') return;
    didAutoScrollRef.current = true;
    virtualizer.scrollToIndex(firstChangedIndex, { align: 'center' });
  }, [firstChangedIndex, scrollRef, virtualizer]);

  if (lines.length === 0) {
    return (
      <div className="px-3 py-3 text-xs text-slate-400">
        {emptyLabel ?? t('No line changes detected.')}
      </div>
    );
  }

  return (
    <div
      ref={scrollRef}
      data-testid={testId}
      className={`${maxHeightClass} overflow-auto font-mono text-[11px] leading-5`}
    >
      {paddingTop > 0 && <div aria-hidden="true" style={{ height: `${paddingTop}px` }} />}
      {virtualItems.map((vItem) => {
        const line = lines[vItem.index];
        if (!line) return null;
        const { className, prefix } = diffLinePresentation(line.kind);
        return (
          <div
            key={vItem.index}
            data-diff-index={vItem.index}
            className={`whitespace-pre px-3 py-0.5 ${className}`}
          >
            {prefix}
            {line.text}
          </div>
        );
      })}
      {paddingBottom > 0 && <div aria-hidden="true" style={{ height: `${paddingBottom}px` }} />}
    </div>
  );
};

function unifiedRowClass(kind: UnifiedDiffRowKind): string {
  switch (kind) {
    case 'header':
      return 'bg-slate-900 font-semibold text-slate-300';
    case 'hunk':
      return 'bg-sky-500/15 text-sky-300';
    case 'add':
      return 'bg-emerald-500/15 text-emerald-300';
    case 'del':
      return 'bg-rose-500/15 text-rose-300';
    case 'same':
      return 'text-slate-400';
    default:
      return assertNever(kind, 'UnifiedDiffRowKind');
  }
}

/** Colorized unified diff viewer for pre-rendered unified diff payloads (e.g. DraftWorkbench). */
export const UnifiedDiffBlock: React.FC<{
  diff: string;
  path?: string;
  maxHeightClass?: string;
}> = ({ diff, path, maxHeightClass = 'max-h-72' }) => {
  const rows = useMemo(() => parseUnifiedDiffText(diff), [diff]);
  if (rows.length === 0) return null;

  return (
    <div
      data-testid={path ? `unified-diff-${path}` : 'unified-diff-block'}
      className="overflow-hidden rounded-lg border border-slate-700 bg-slate-950 font-mono text-[11px]"
    >
      {path && (
        <div className="border-b border-slate-800 bg-slate-900/90 px-3 py-1.5 text-[11px] font-semibold text-sky-400">
          {path}
        </div>
      )}
      <div tabIndex={0} className={`${maxHeightClass} overflow-auto py-1`}>
        {rows.map((row, idx) => (
          <div
            key={idx}
            data-diff-kind={row.kind}
            className={`whitespace-pre px-3 py-0.5 leading-5 ${unifiedRowClass(row.kind)}`}
          >
            {row.text}
          </div>
        ))}
      </div>
    </div>
  );
};
