// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useRef, useState } from 'react';
import { ArrowUpRight, PanelRightOpen, X } from 'lucide-react';
import { Link, type To } from 'react-router-dom';
import type { ExploreLevel, ExploreNode } from '../../api/explore';
import type { Selection } from '../../explore/selection';
import {
  availableNodeTones,
  countNodesByTone,
  filterNodesByTone,
} from '../../explore/explorerTriage';
import { nodeLabel, nodeTarget } from '../../explore/targets';
import { t } from '../../i18n/i18n';
import { objectPath } from '../../utils/objectLink';
import { InspectLink } from '../inspector/InspectLink';
import { CELL_SIZES, cellSizeFor, nodeHeadline, type CellSize } from './nodeText';
import { ToneMark } from './ToneMark';
import { TONE_STYLES, nodeTone, type Tone } from './tone';

function readPointerType(event: React.SyntheticEvent): string {
  const native: unknown = event.nativeEvent;
  if (typeof native === 'object' && native !== null && 'pointerType' in native) {
    const pt: unknown = Reflect.get(native, 'pointerType');
    if (typeof pt === 'string') return pt;
  }
  return '';
}

/** The tones of a mosaic or level; interactive filter pills when `onToggle` is supplied. */
export const ToneLegend: React.FC<{
  tones: readonly Tone[];
  counts?: Readonly<Partial<Record<Tone, number>>>;
  activeTone?: Tone | null;
  onToggle?: (tone: Tone) => void;
}> = ({ tones, counts, activeTone = null, onToggle }) => {
  if (tones.length === 0) return null;

  if (!onToggle) {
    return (
      <ul className="flex flex-wrap gap-x-3 gap-y-1 text-[11px] text-slate-600 dark:text-slate-400">
        {tones.map((tone) => (
          <li key={tone} className="inline-flex items-center gap-1.5">
            <ToneMark tone={tone} className="h-3.5! w-3.5!" />
            {t(TONE_STYLES[tone].label)}
          </li>
        ))}
      </ul>
    );
  }

  return (
    <div
      role="group"
      aria-label={t('Filter by state tone')}
      className="flex flex-wrap items-center gap-1.5 text-[11px]"
    >
      {tones.map((tone) => {
        const active = activeTone === tone;
        const count = counts?.[tone];
        return (
          <button
            key={tone}
            type="button"
            data-tone={tone}
            aria-pressed={active}
            onClick={() => onToggle(tone)}
            className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-1 transition-colors ${
              active
                ? 'border-sky-500 bg-sky-500/15 font-semibold text-sky-900 ring-1 ring-sky-500/40 dark:text-sky-200'
                : 'border-slate-200 bg-slate-50/80 text-slate-700 hover:border-slate-300 hover:bg-slate-100 dark:border-slate-800 dark:bg-slate-900/70 dark:text-slate-300 dark:hover:border-slate-700 dark:hover:bg-slate-800'
            }`}
          >
            <ToneMark tone={tone} className="h-3.5! w-3.5!" />
            <span>{t(TONE_STYLES[tone].label)}</span>
            {count !== undefined && (
              <span className="font-mono text-[10px] tabular-nums opacity-75">{count}</span>
            )}
          </button>
        );
      })}
      {activeTone !== null && (
        <button
          type="button"
          onClick={() => onToggle(activeTone)}
          className="inline-flex items-center gap-1 rounded-full px-2 py-1 text-[11px] font-medium text-sky-700 hover:bg-sky-500/10 hover:underline dark:text-sky-400"
        >
          <X className="h-3 w-3" aria-hidden="true" />
          {t('Clear filter')}
        </button>
      )}
    </div>
  );
};

/** Each element of a level as one square, the worst first: hundreds of them at a glance. */
export const NodeMosaic: React.FC<{
  nodes: readonly ExploreNode[];
  level: ExploreLevel;
  selection: Selection;
  size?: CellSize;
  /** Where a click on a group leads; the side panel opens without it. */
  linkFor?: (node: ExploreNode) => To;
  /** Optional controlled state-tone filter; falls back to internal state when omitted. */
  activeTone?: Tone | null;
  onToggleTone?: (tone: Tone) => void;
  /** Keyboard-highlighted node key (for Explorer j/k navigation). */
  activeKey?: string | null;
}> = ({
  nodes,
  level,
  selection,
  size = cellSizeFor(nodes.length),
  linkFor,
  activeTone,
  onToggleTone,
  activeKey = null,
}) => {
  const [localTone, setLocalTone] = useState<Tone | null>(null);
  const [pointedKey, setPointedKey] = useState<string | null>(null);
  const [touchSelectedKey, setTouchSelectedKey] = useState<string | null>(null);
  const lastPointerTypeRef = useRef<string>('');

  const effectiveTone = onToggleTone !== undefined ? (activeTone ?? null) : localTone;
  const handleToggleTone = (tone: Tone) => {
    if (onToggleTone) {
      onToggleTone(tone);
    } else {
      setLocalTone((prev) => (prev === tone ? null : tone));
    }
  };

  const availableTones = availableNodeTones(nodes);
  const counts = countNodesByTone(nodes);
  const visibleNodes = filterNodesByTone(nodes, effectiveTone);

  const touchSelectedNode =
    touchSelectedKey !== null
      ? (visibleNodes.find((n) => n.key === touchSelectedKey) ?? null)
      : null;
  const pointedNode =
    pointedKey !== null ? (visibleNodes.find((n) => n.key === pointedKey) ?? null) : null;
  const keyboardNode =
    activeKey !== null ? (visibleNodes.find((n) => n.key === activeKey) ?? null) : null;
  const previewNode = touchSelectedNode ?? pointedNode ?? keyboardNode;

  const openDestinationFor = (node: ExploreNode): To | null => {
    if (linkFor) return linkFor(node);
    if (node.object) return objectPath(node.object.host_name, node.object.service_desc);
    return null;
  };

  const handleSquareClick = (e: React.MouseEvent, node: ExploreNode) => {
    const pointerType = readPointerType(e) || lastPointerTypeRef.current;
    lastPointerTypeRef.current = '';
    if (pointerType === 'touch') {
      if (touchSelectedKey !== node.key) {
        e.preventDefault();
        setTouchSelectedKey(node.key);
        setPointedKey(node.key);
        return;
      }
      setTouchSelectedKey(null);
    }
  };

  return (
    <div onMouseLeave={() => setPointedKey(null)}>
      {visibleNodes.length === 0 ? (
        <div className="py-6 text-center text-xs text-slate-600 dark:text-slate-400">
          <p>{t('Nothing matches this state filter.')}</p>
          {effectiveTone !== null && (
            <button
              type="button"
              onClick={() => handleToggleTone(effectiveTone)}
              className="mt-2 font-semibold text-sky-700 hover:underline dark:text-sky-400"
            >
              {t('Show all')}
            </button>
          )}
        </div>
      ) : (
        <ul className="flex flex-wrap gap-0.5">
          {visibleNodes.map((node) => {
            const tone = nodeTone(node);
            const { fill, sign } = TONE_STYLES[tone];
            const isTouchSelected = touchSelectedKey === node.key;
            const isKeyboardActive = activeKey === node.key;
            const isHighlighted = isTouchSelected || isKeyboardActive;
            const sharedProps = {
              'aria-label': `${nodeLabel(level, node, selection)}: ${nodeHeadline(node)}`,
              'data-mosaic-selected': isTouchSelected ? 'true' : undefined,
              'data-explorer-active': isKeyboardActive ? 'true' : undefined,
              onPointerDown: (e: React.PointerEvent) => {
                lastPointerTypeRef.current = readPointerType(e);
              },
              onTouchStart: () => {
                lastPointerTypeRef.current = 'touch';
              },
              onKeyDown: () => {
                lastPointerTypeRef.current = '';
              },
              onMouseEnter: () => setPointedKey(node.key),
              onFocus: () => setPointedKey(node.key),
              onClick: (e: React.MouseEvent) => handleSquareClick(e, node),
              className: `flex items-center justify-center rounded-[3px] font-bold leading-none hover:outline-2 hover:outline-offset-1 hover:outline-sky-500 focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-sky-500 aria-[current]:outline-2 aria-[current]:outline-offset-1 aria-[current]:outline-sky-500 ${
                isHighlighted ? 'outline-2 outline-offset-1 outline-sky-500 ring-2 ring-sky-500/40' : ''
              } ${CELL_SIZES[size]} ${fill}`,
            };
            return (
              <li key={node.key}>
                {linkFor ? (
                  <Link to={linkFor(node)} {...sharedProps}>
                    {sign}
                  </Link>
                ) : (
                  <InspectLink target={nodeTarget(selection, level, node)} {...sharedProps}>
                    {sign}
                  </InspectLink>
                )}
              </li>
            );
          })}
        </ul>
      )}

      <div className="mt-3 space-y-2">
        <ToneLegend
          tones={availableTones}
          counts={counts}
          activeTone={effectiveTone}
          onToggle={handleToggleTone}
        />
        <div
          data-testid="mosaic-preview-bar"
          className={`flex min-h-9 flex-wrap items-center justify-between gap-2 rounded-xl border px-3 py-1.5 text-xs ${
            previewNode
              ? 'border-sky-500/35 bg-sky-500/[0.06] dark:bg-sky-500/[0.08]'
              : 'border-slate-200/80 bg-slate-50/70 dark:border-slate-800 dark:bg-slate-950/40'
          }`}
        >
          {previewNode ? (
            <>
              <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-0.5">
                <ToneMark tone={nodeTone(previewNode)} className="h-3.5! w-3.5!" />
                <span className="truncate font-mono font-semibold text-slate-900 dark:text-slate-100">
                  {nodeLabel(level, previewNode, selection)}
                </span>
                <span className={`font-semibold ${TONE_STYLES[nodeTone(previewNode)].text}`}>
                  {nodeHeadline(previewNode)}
                </span>
                {previewNode.object?.output && (
                  <span
                    title={previewNode.object.output}
                    className="min-w-0 truncate font-mono text-[11px] text-slate-600 dark:text-slate-400"
                  >
                    {previewNode.object.output}
                  </span>
                )}
              </div>
              <div className="flex shrink-0 items-center gap-1.5">
                {(() => {
                  const openTo = openDestinationFor(previewNode);
                  return openTo ? (
                    <Link
                      to={openTo}
                      onClick={() => setTouchSelectedKey(null)}
                      className="inline-flex min-h-7 items-center gap-1 rounded-lg bg-sky-700 px-2.5 py-1 text-[11px] font-semibold text-white hover:bg-sky-800"
                    >
                      <ArrowUpRight className="h-3 w-3" aria-hidden="true" />
                      {t('Open')}
                    </Link>
                  ) : null;
                })()}
                <InspectLink
                  target={nodeTarget(selection, level, previewNode)}
                  onClick={() => setTouchSelectedKey(null)}
                  className="inline-flex min-h-7 items-center gap-1 rounded-lg border border-slate-300 bg-white px-2.5 py-1 text-[11px] font-medium text-slate-800 hover:bg-slate-100 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-200 dark:hover:bg-slate-800"
                >
                  <PanelRightOpen className="h-3 w-3" aria-hidden="true" />
                  {t('Inspect')}
                </InspectLink>
                {touchSelectedNode && (
                  <button
                    type="button"
                    aria-label={t('Clear selection')}
                    onClick={() => {
                      setTouchSelectedKey(null);
                      setPointedKey(null);
                    }}
                    className="inline-flex h-7 w-7 items-center justify-center rounded-lg text-slate-500 hover:bg-slate-200/70 dark:text-slate-400 dark:hover:bg-slate-800"
                  >
                    <X className="h-3.5 w-3.5" aria-hidden="true" />
                  </button>
                )}
              </div>
            </>
          ) : (
            <span className="text-slate-600 dark:text-slate-400">
              {t('Point at a square to see what it is.')}
            </span>
          )}
        </div>
      </div>
    </div>
  );
};
