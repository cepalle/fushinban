// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { assertNever } from '../../utils/assertNever';
import { GRID_COLUMNS, statusConfig, type DashboardWidget, type WidgetType } from './portalWidgets';

interface WireframeBox {
  readonly x: number;
  readonly y: number;
  readonly w: number;
  readonly h: number;
  readonly widget: DashboardWidget;
}

/**
 * Packs template widgets into miniature 12-column wireframe rectangles for the template picker SVG.
 */
function layoutWireframe(widgets: readonly DashboardWidget[]): {
  readonly boxes: readonly WireframeBox[];
  readonly totalHeight: number;
} {
  const boxes: WireframeBox[] = [];
  const gap = 3;
  const colW = (120 - gap * (GRID_COLUMNS - 1)) / GRID_COLUMNS;
  let curCol = 0;
  let curY = 4;
  let rowH = 0;

  for (const widget of widgets) {
    const span = Math.min(GRID_COLUMNS, Math.max(2, widget.width));
    if (curCol + span > GRID_COLUMNS) {
      curY += rowH + gap;
      curCol = 0;
      rowH = 0;
    }
    const isCompactBar =
      widget.type === 'status' &&
      (statusConfig(widget.config).detail === 'number' || statusConfig(widget.config).detail === 'bar');
    const h = isCompactBar ? 13 : widget.height > 0 ? 19 : 17;
    const x = 4 + curCol * (colW + gap);
    const w = span * colW + (span - 1) * gap;
    boxes.push({ x, y: curY, w, h, widget });
    curCol += span;
    if (h > rowH) rowH = h;
  }

  return { boxes, totalHeight: Math.max(60, curY + rowH + 4) };
}

function accentFor(widget: DashboardWidget): string {
  switch (widget.type) {
    case 'problems':
      return 'fill-rose-500/25 stroke-rose-500/60';
    case 'events':
      return 'fill-amber-500/20 stroke-amber-500/50';
    case 'multi_perfdata':
      return 'fill-sky-500/20 stroke-sky-500/60';
    case 'sla_summary':
      return 'fill-emerald-500/20 stroke-emerald-500/60';
    case 'markdown_note':
      return 'fill-indigo-500/20 stroke-indigo-500/50';
    case 'status':
      return 'fill-sky-500/15 stroke-sky-500/50';
    default:
      return assertNever(widget.type, 'TemplateThumbnail accentFor');
  }
}

/** Crisp miniature wireframe preview of a dashboard template's 12-column grid layout. */
export const TemplateThumbnail: React.FC<{ widgets: readonly DashboardWidget[] }> = ({ widgets }) => {
  if (widgets.length === 0) {
    return (
      <svg
        viewBox="0 0 128 60"
        aria-hidden="true"
        className="h-12 w-24 shrink-0 rounded-lg border border-slate-200 bg-slate-50 dark:border-slate-800 dark:bg-slate-950"
      >
        <rect
          x="8"
          y="8"
          width="112"
          height="44"
          rx="4"
          fill="none"
          stroke="currentColor"
          strokeWidth="1.2"
          strokeDasharray="4 3"
          className="text-slate-400 dark:text-slate-600"
        />
        <path
          d="M64 23v14M57 30h14"
          stroke="currentColor"
          strokeWidth="1.6"
          strokeLinecap="round"
          className="text-sky-600 dark:text-sky-400"
        />
      </svg>
    );
  }

  const { boxes, totalHeight } = layoutWireframe(widgets);
  return (
    <svg
      viewBox={`0 0 128 ${totalHeight}`}
      preserveAspectRatio="xMidYMid meet"
      aria-hidden="true"
      className="h-12 w-24 shrink-0 rounded-lg border border-slate-200 bg-slate-50 dark:border-slate-800 dark:bg-slate-950"
    >
      {boxes.map((box) => {
        const isNumber =
          box.widget.type === 'status' && statusConfig(box.widget.config).detail === 'number';
        const isMosaic =
          box.widget.type === 'status' && statusConfig(box.widget.config).detail === 'mosaic';
        return (
          <g key={box.widget.id}>
            <rect
              x={box.x}
              y={box.y}
              width={box.w}
              height={box.h}
              rx="2.5"
              strokeWidth="1"
              className={accentFor(box.widget)}
            />
            {isNumber ? (
              <>
                <rect x={box.x + 5} y={box.y + 4} width={16} height={5} rx="1" className="fill-sky-600/70 dark:fill-sky-400/70" />
                <rect x={box.x + 28} y={box.y + 4} width={16} height={5} rx="1" className="fill-emerald-600/70 dark:fill-emerald-400/70" />
                <rect x={box.x + 51} y={box.y + 4} width={16} height={5} rx="1" className="fill-rose-500/70" />
              </>
            ) : isMosaic ? (
              <>
                {[0, 1, 2, 3, 4].map((idx) => (
                  <rect
                    key={idx}
                    x={box.x + 4 + idx * 9}
                    y={box.y + 5}
                    width={6}
                    height={6}
                    rx="1"
                    className={idx === 2 ? 'fill-rose-500/80' : 'fill-emerald-500/70'}
                  />
                ))}
              </>
            ) : (
              <>
                <line
                  x1={box.x + 4}
                  y1={box.y + 6}
                  x2={box.x + Math.max(10, box.w - 10)}
                  y2={box.y + 6}
                  stroke="currentColor"
                  strokeWidth="1.5"
                  strokeLinecap="round"
                  className="text-slate-500/70 dark:text-slate-400/70"
                />
                <line
                  x1={box.x + 4}
                  y1={box.y + 11}
                  x2={box.x + Math.max(8, box.w * 0.6)}
                  y2={box.y + 11}
                  stroke="currentColor"
                  strokeWidth="1.2"
                  strokeLinecap="round"
                  className="text-slate-400/70 dark:text-slate-500/70"
                />
              </>
            )}
          </g>
        );
      })}
    </svg>
  );
};

/** Crisp miniature wireframe preview for each widget gallery entry. */
export const WidgetThumbnail: React.FC<{ type: WidgetType }> = ({ type }) => (
  <svg
    viewBox="0 0 56 36"
    aria-hidden="true"
    className="h-9 w-14 shrink-0 rounded-lg border border-slate-200 bg-slate-50 dark:border-slate-800 dark:bg-slate-950"
  >
    {(() => {
      switch (type) {
        case 'status':
          return (
            <>
              <rect x="4" y="5" width="14" height="11" rx="2" className="fill-emerald-500/30 stroke-emerald-600/70" strokeWidth="1" />
              <rect x="21" y="5" width="14" height="11" rx="2" className="fill-amber-500/30 stroke-amber-600/70" strokeWidth="1" />
              <rect x="38" y="5" width="14" height="11" rx="2" className="fill-rose-500/30 stroke-rose-600/70" strokeWidth="1" />
              <rect x="4" y="21" width="32" height="5" rx="1.5" className="fill-emerald-500/70" />
              <rect x="37" y="21" width="9" height="5" rx="1.5" className="fill-amber-500/70" />
              <rect x="47" y="21" width="5" height="5" rx="1.5" className="fill-rose-500/80" />
            </>
          );
        case 'problems':
          return (
            <>
              <rect x="5" y="6" width="3" height="6" rx="1" className="fill-rose-500" />
              <rect x="11" y="7" width="30" height="4" rx="1" className="fill-slate-400/70 dark:fill-slate-500" />
              <rect x="44" y="7" width="7" height="4" rx="1" className="fill-rose-500/40" />
              <rect x="5" y="15" width="3" height="6" rx="1" className="fill-amber-500" />
              <rect x="11" y="16" width="24" height="4" rx="1" className="fill-slate-400/70 dark:fill-slate-500" />
              <rect x="44" y="16" width="7" height="4" rx="1" className="fill-amber-500/40" />
              <rect x="5" y="24" width="3" height="6" rx="1" className="fill-rose-500/70" />
              <rect x="11" y="25" width="28" height="4" rx="1" className="fill-slate-400/60 dark:fill-slate-600" />
            </>
          );
        case 'multi_perfdata':
          return (
            <>
              <line x1="6" y1="28" x2="50" y2="28" className="stroke-slate-300 dark:stroke-slate-700" strokeWidth="1" />
              <path
                d="M6 24 L15 18 L24 21 L33 10 L42 15 L50 8"
                fill="none"
                className="stroke-sky-500"
                strokeWidth="1.8"
                strokeLinecap="round"
                strokeLinejoin="round"
              />
              <path
                d="M6 27 L15 24 L24 25 L33 19 L42 22 L50 17"
                fill="none"
                className="stroke-emerald-500/80"
                strokeWidth="1.3"
                strokeLinecap="round"
                strokeLinejoin="round"
              />
            </>
          );
        case 'events':
          return (
            <>
              <circle cx="8" cy="9" r="2" className="fill-rose-500" />
              <rect x="13" y="7.5" width="25" height="3" rx="1" className="fill-slate-400/70 dark:fill-slate-500" />
              <rect x="42" y="7.5" width="9" height="3" rx="1" className="fill-slate-300 dark:fill-slate-700" />
              <circle cx="8" cy="18" r="2" className="fill-amber-500" />
              <rect x="13" y="16.5" width="22" height="3" rx="1" className="fill-slate-400/70 dark:fill-slate-500" />
              <rect x="42" y="16.5" width="9" height="3" rx="1" className="fill-slate-300 dark:fill-slate-700" />
              <circle cx="8" cy="27" r="2" className="fill-emerald-500" />
              <rect x="13" y="25.5" width="27" height="3" rx="1" className="fill-slate-400/60 dark:fill-slate-600" />
            </>
          );
        case 'sla_summary':
          return (
            <>
              <line x1="6" y1="12" x2="50" y2="12" className="stroke-sky-500/70" strokeWidth="1" strokeDasharray="2 2" />
              <rect x="8" y="14" width="7" height="15" rx="1.5" className="fill-emerald-500/75" />
              <rect x="18" y="10" width="7" height="19" rx="1.5" className="fill-emerald-500/75" />
              <rect x="28" y="17" width="7" height="12" rx="1.5" className="fill-amber-500/80" />
              <rect x="38" y="21" width="7" height="8" rx="1.5" className="fill-rose-500/80" />
            </>
          );
        case 'markdown_note':
          return (
            <>
              <rect x="6" y="7" width="24" height="4" rx="1" className="fill-indigo-500/70" />
              <rect x="6" y="15" width="44" height="2.8" rx="1" className="fill-slate-400/70 dark:fill-slate-500" />
              <rect x="6" y="21" width="38" height="2.8" rx="1" className="fill-slate-400/70 dark:fill-slate-500" />
              <rect x="6" y="27" width="30" height="2.8" rx="1" className="fill-slate-300 dark:fill-slate-600" />
            </>
          );
        default:
          return assertNever(type, 'WidgetThumbnail');
      }
    })()}
  </svg>
);
