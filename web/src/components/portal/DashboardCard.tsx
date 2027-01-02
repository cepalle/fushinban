// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useRef } from 'react';
import { ArrowDown, ArrowUp, CopyPlus, GripVertical, MapPin, Settings2, SquareArrowOutUpRight, Trash2 } from 'lucide-react';
import { Link } from 'react-router-dom';
import { selectionLabel, type Selection } from '../../explore/selection';
import { t } from '../../i18n/i18n';
import { assertNever } from '../../utils/assertNever';
import { ICON_BUTTON } from './formStyles';
import type { PortalBuilderModel, PortalBuilderMsg } from './portalBuilderMachine';
import { GRID_COLUMNS, HEIGHT_STEP, clampHeight, clampWidth, statusConfig, widgetTitle, type DashboardWidget, type TimeRange } from './portalWidgets';
import { widgetPath } from './widgetLink';
import { EventsWidget } from './widgets/EventsWidget';
import { MeasuresWidget } from './widgets/MeasuresWidget';
import { NoteWidget } from './widgets/NoteWidget';
import { ProblemsWidget } from './widgets/ProblemsWidget';
import { SLASummaryWidget } from './widgets/SLASummaryWidget';
import { StatusWidget } from './widgets/StatusWidget';
import { useStatusLevel } from './widgets/useStatusLevel';
import type { WidgetProps } from './widgets/widgetProps';

function bodyOf(widget: DashboardWidget, props: WidgetProps): React.ReactNode {
  switch (widget.type) {
    case 'status':
      return <StatusWidget {...props} />;
    case 'problems':
      return <ProblemsWidget {...props} />;
    case 'events':
      return <EventsWidget {...props} />;
    case 'multi_perfdata':
      return <MeasuresWidget {...props} />;
    case 'sla_summary':
      return <SLASummaryWidget {...props} />;
    case 'markdown_note':
      return <NoteWidget {...props} />;
    default:
      return assertNever(widget.type, 'DashboardCard');
  }
}

/**
 * The corner that changes the size of an element. It follows the columns of the grid; the keyboard
 * and the settings do the same.
 */
const ResizeHandle: React.FC<{
  widget: DashboardWidget;
  cardRef: React.RefObject<HTMLElement | null>;
  title: string;
  dispatch: React.Dispatch<PortalBuilderMsg>;
}> = ({ widget, cardRef, title, dispatch }) => {
  const resize = (width: number, height: number) => {
    const next = { width: clampWidth(width), height: clampHeight(height) };
    if (next.width !== widget.width || next.height !== widget.height) {
      dispatch({ type: 'update_widget', id: widget.id, patch: next });
    }
  };
  return (
    <button
      type="button"
      aria-label={t('Resize {title}: drag, or use the arrow keys', { title })}
      title={t('Drag to resize')}
      onPointerDown={(e) => {
        e.preventDefault();
        e.currentTarget.setPointerCapture(e.pointerId);
      }}
      onPointerMove={(e) => {
        const card = cardRef.current;
        if (!card?.parentElement || !e.currentTarget.hasPointerCapture(e.pointerId)) return;
        const { left, top } = card.getBoundingClientRect();
        const column = card.parentElement.getBoundingClientRect().width / GRID_COLUMNS;
        const tall = (e.clientY - top) / HEIGHT_STEP;
        // A move to the side leaves a height nobody set as it is.
        const moved = widget.height !== 0 || Math.abs(e.clientY - card.getBoundingClientRect().bottom) > HEIGHT_STEP / 2;
        resize((e.clientX - left) / column, moved ? Math.max(1, tall) : 0);
      }}
      onKeyDown={(e) => {
        const by = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] }[e.key];
        if (!by) return;
        e.preventDefault();
        resize(widget.width + (by[0] ?? 0), widget.height + (by[1] ?? 0));
      }}
      className="absolute bottom-0 right-0 h-5 w-5 cursor-nwse-resize touch-none rounded-br-2xl border-b-4 border-r-4 border-sky-600 opacity-60 hover:opacity-100 focus-visible:opacity-100"
    />
  );
};

/** One element in its frame: named, leading to the page that says more, and movable when edited. */
export const DashboardCard: React.FC<{
  widget: DashboardWidget;
  selection: Selection;
  range: TimeRange;
  model: PortalBuilderModel;
  position: number;
  dispatch: React.Dispatch<PortalBuilderMsg>;
}> = ({ widget, selection, range, model, position, dispatch }) => {
  const cardRef = useRef<HTMLElement | null>(null);
  const level = useStatusLevel(widget.type === 'status' ? statusConfig(widget.config).level : 'auto', selection);
  const title = widgetTitle(widget, level);
  const path = widgetPath(widget, selection, level);
  const { id, width, height } = widget;
  const { editing, dragId, dropId, panel } = model;
  const isSelected = editing && panel.kind === 'widget' && panel.id === id;
  const isTarget = dropId === id && dragId !== id;

  return (
    <section
      ref={cardRef}
      aria-label={title}
      draggable={editing}
      onDragStart={(e) => {
        e.dataTransfer.effectAllowed = 'move';
        dispatch({ type: 'drag_start', id });
      }}
      onDragOver={(e) => {
        if (dragId === null) return;
        e.preventDefault();
        dispatch({ type: 'drag_over', id });
      }}
      onDrop={(e) => {
        e.preventDefault();
        dispatch({ type: 'drop' });
      }}
      onDragEnd={() => dispatch({ type: 'drag_end' })}
      // Tailwind cannot name a width only known here.
      style={{ '--columns': width, ...(height > 0 ? { height: height * HEIGHT_STEP } : {}) } as React.CSSProperties}
      className={`@container relative flex min-w-0 flex-col rounded-2xl border bg-white dark:bg-slate-900/70 lg:col-[span_var(--columns)] ${
        width > 3 ? 'col-span-2' : 'col-span-2 sm:col-span-1'
      } ${
        isTarget
          ? 'border-sky-500 ring-2 ring-sky-500'
          : isSelected
            ? 'border-sky-500 ring-1 ring-sky-500'
            : 'border-slate-200 dark:border-slate-800'
      } ${dragId === id ? 'opacity-40' : ''}`}
    >
      <header className={`flex items-center gap-2 px-4 pb-2 pt-3 ${editing ? 'flex-wrap @xs:flex-nowrap' : ''}`}>
        {editing && <GripVertical className="-ml-1.5 h-4 w-4 shrink-0 cursor-grab text-slate-500" aria-hidden="true" />}
        <h2 className={`min-w-0 truncate text-sm font-semibold ${editing ? 'flex-1 @xs:flex-initial' : ''}`}>{title}</h2>
        {widget.scope && (
          <span className="inline-flex min-w-0 items-center gap-1 text-[11px] text-slate-600 dark:text-slate-400">
            <MapPin className="h-3 w-3 shrink-0" aria-hidden="true" />
            <span className="truncate">{selectionLabel(widget.scope)}</span>
          </span>
        )}
        {/* A narrow element keeps its name: what edits it goes under it. */}
        <span className={`flex shrink-0 items-center ${editing ? '-ml-1 basis-full @xs:ml-auto @xs:basis-auto' : 'ml-auto'}`}>
          {editing ? (
            <>
              <button
                type="button"
                disabled={position === 0}
                onClick={() => dispatch({ type: 'move_widget', id, by: -1 })}
                aria-label={t('Move {title} up', { title })}
                className={ICON_BUTTON}
              >
                <ArrowUp className="h-3.5 w-3.5" aria-hidden="true" />
              </button>
              <button
                type="button"
                disabled={position === model.draft.widgets.length - 1}
                onClick={() => dispatch({ type: 'move_widget', id, by: 1 })}
                aria-label={t('Move {title} down', { title })}
                className={ICON_BUTTON}
              >
                <ArrowDown className="h-3.5 w-3.5" aria-hidden="true" />
              </button>
              <button
                type="button"
                onClick={() => dispatch({ type: 'duplicate_widget', id })}
                aria-label={t('Duplicate {title}', { title })}
                title={t('Duplicate')}
                className={ICON_BUTTON}
              >
                <CopyPlus className="h-3.5 w-3.5" aria-hidden="true" />
              </button>
              <button
                type="button"
                onClick={() => dispatch({ type: 'remove_widget', id })}
                aria-label={t('Remove {title}', { title })}
                title={t('Remove')}
                className={ICON_BUTTON}
              >
                <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
              </button>
              <button
                type="button"
                aria-pressed={isSelected}
                onClick={() => dispatch({ type: 'open_panel', panel: { kind: 'widget', id } })}
                aria-label={t('Settings of "{title}"', { title })}
                title={t('Settings')}
                className={`ml-auto inline-flex items-center gap-1 rounded-lg px-2 py-1 text-[11px] font-semibold ${
                  isSelected ? 'bg-sky-700 text-white' : 'border border-slate-300 hover:bg-slate-100 dark:border-slate-700 dark:hover:bg-slate-800'
                }`}
              >
                <Settings2 className="h-3.5 w-3.5" aria-hidden="true" />
                <span className="hidden @sm:inline">{t('Settings')}</span>
              </button>
            </>
          ) : (
            path && (
              <Link to={path} aria-label={t('Open {title} in full', { title })} title={t('Open in full')} className={ICON_BUTTON}>
                <SquareArrowOutUpRight className="h-3.5 w-3.5" aria-hidden="true" />
              </Link>
            )
          )}
        </span>
      </header>
      {/* While the dashboard is edited, a click is about the element, not about what it shows. */}
      <div inert={editing} className={`min-h-0 flex-1 px-4 pb-4 ${height > 0 ? 'overflow-y-auto overscroll-contain' : 'overflow-hidden'}`}>
        {bodyOf(widget, { config: widget.config, selection, range })}
      </div>
      {editing && <ResizeHandle widget={widget} cardRef={cardRef} title={title} dispatch={dispatch} />}
    </section>
  );
};
