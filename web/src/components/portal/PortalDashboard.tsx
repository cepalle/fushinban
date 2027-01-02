// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useCallback, useEffect, useMemo, useReducer, useRef, useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { Pause, Pencil, Play, Redo2, RefreshCw, Save, Undo2 } from 'lucide-react';
import { useSearchParams } from 'react-router-dom';
import { getErrorMessage } from '../../api/client';
import type { SavedView } from '../../api/enterprise';
import { queryKeys } from '../../api/queryKeys';
import { acquireDashboardPause } from '../../api/sse';
import { isEmptySelection, type Selection } from '../../explore/selection';
import { type Message, msg, t } from '../../i18n/i18n';
import { isTypingTarget } from '../../utils/keyboard';
import { SegmentedControl } from '../SegmentedControl';
import { ToastBanner } from '../ToastBanner';
import { WallModeButton } from '../WallModeButton';
import { DashboardCard, type ResizeFeedback } from './DashboardCard';
import { EditorSide } from './EditorSide';
import { BUTTON, PRIMARY_BUTTON } from './formStyles';
import {
  canRedo,
  canUndo,
  createInitialPortalBuilderModel,
  isDirty,
  updatePortalBuilder,
} from './portalBuilderMachine';
import {
  GRID_COLUMNS,
  TIME_RANGES,
  decodeScope,
  encodeScope,
  type DashboardLayout,
  type TimeRange,
} from './portalWidgets';
import { ScopePicker } from './ScopePicker';
import { widgetRange, widgetSelection } from './widgetLink';
import {
  REFRESH_CADENCES,
  cadenceToRefetchInterval,
  isRefreshCadence,
  type RefreshCadence,
} from './widgets/widgetProps';

/** What a reader changes for themselves is in the address, and changes nothing for the others. */
const SCOPE_PARAM = 'scope';
const RANGE_PARAM = 'range';

const CADENCE_LABELS: Readonly<Record<RefreshCadence, Message>> = {
  live: msg('Live'),
  '15s': msg('15s'),
  '30s': msg('30s'),
  '60s': msg('60s'),
  paused: msg('Paused'),
};

const DASHBOARD_QUERY_ROOTS = new Set<string>([
  queryKeys.explore[0],
  queryKeys.problemGroups[0],
  queryKeys.portalProblems[0],
  queryKeys.portalEvents[0],
  queryKeys.portalSla[0],
  queryKeys.portalPerfdataBatch[0],
]);

const SNAP_COLUMNS = Array.from({ length: GRID_COLUMNS }, (_, i) => i);

/**
 * One dashboard. Anybody narrows it to a place or a period; those who may edit it change a draft,
 * seen as it will be, until they save or cancel.
 */
export const PortalDashboard: React.FC<{
  view: SavedView;
  canEdit: boolean;
  startEditing?: boolean;
  onEditingChange?: (editing: boolean) => void;
  onSaveLayout: (layout: DashboardLayout) => Promise<void>;
  saving?: boolean;
}> = ({ view, canEdit, startEditing = false, onEditingChange, onSaveLayout, saving = false }) => {
  const qc = useQueryClient();
  const [searchParams, setSearchParams] = useSearchParams();
  const [model, dispatch] = useReducer(updatePortalBuilder, view, (initial) => {
    const fresh = createInitialPortalBuilderModel(initial);
    return startEditing && canEdit ? updatePortalBuilder(fresh, { type: 'start_editing' }) : fresh;
  });
  const [cadence, setCadence] = useState<RefreshCadence>('live');
  const [lastActiveCadence, setLastActiveCadence] = useState<Exclude<RefreshCadence, 'paused'>>('live');
  const [refreshingAll, setRefreshingAll] = useState(false);
  const [resizingWidget, setResizingWidget] = useState<ResizeFeedback | null>(null);
  const [editorCollapsed, setEditorCollapsed] = useState(false);
  const [stickyTopPx, setStickyTopPx] = useState(128);
  const toolbarRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    dispatch({ type: 'sync_from_server', view });
  }, [view]);

  const { draft, editing } = model;
  const dirty = isDirty(model);
  const undoEnabled = canUndo(model);
  const redoEnabled = canRedo(model);

  useEffect(() => {
    if (!dirty) return;
    const warn = (e: BeforeUnloadEvent) => e.preventDefault();
    window.addEventListener('beforeunload', warn);
    return () => window.removeEventListener('beforeunload', warn);
  }, [dirty]);

  // Measure sticky edit toolbar height so xl EditorSide never overlaps wrapped toolbars.
  useEffect(() => {
    const el = toolbarRef.current;
    if (!editing || !el) return;
    const updateOffset = () => {
      const rect = el.getBoundingClientRect();
      // Header is 56px + top-16 (64px) + measured toolbar height + 12px gap
      const next = Math.max(120, Math.round(64 + rect.height + 12));
      setStickyTopPx(next);
    };
    updateOffset();
    if (typeof ResizeObserver === 'undefined') return;
    const ro = new ResizeObserver(updateOffset);
    ro.observe(el);
    return () => ro.disconnect();
  }, [editing]);

  useEffect(() => {
    onEditingChange?.(editing);
    return () => onEditingChange?.(false);
  }, [editing, onEditingChange]);

  // Global Ctrl+Z / Ctrl+Shift+Z / Ctrl+Y undo/redo while editing (outside text inputs).
  useEffect(() => {
    if (!editing) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (!(e.ctrlKey || e.metaKey) || e.altKey) return;
      if (
        e.target instanceof HTMLElement &&
        e.target.tagName !== 'SELECT' &&
        isTypingTarget(e.target)
      ) {
        return;
      }
      const key = e.key.toLowerCase();
      if (key === 'z' && !e.shiftKey) {
        e.preventDefault();
        dispatch({ type: 'undo' });
      } else if ((key === 'z' && e.shiftKey) || key === 'y') {
        e.preventDefault();
        dispatch({ type: 'redo' });
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [editing]);

  const refetchDashboardQueries = useCallback(async () => {
    setRefreshingAll(true);
    try {
      await qc.refetchQueries({
        type: 'active',
        predicate: (query) => {
          const head = query.queryKey[0];
          return typeof head === 'string' && DASHBOARD_QUERY_ROOTS.has(head);
        },
      });
    } finally {
      setRefreshingAll(false);
    }
  }, [qc]);

  const refetchInterval = editing ? undefined : cadenceToRefetchInterval(cadence);
  const isPaused = !editing && cadence === 'paused';

  // Suppress SSE-driven auto-invalidations while paused without disabling Refresh All.
  useEffect(() => {
    if (!isPaused) return;
    return acquireDashboardPause();
  }, [isPaused]);

  // Fixed cadence timer refreshes all active dashboard widgets (including MeasuresWidget).
  useEffect(() => {
    if (editing || typeof refetchInterval !== 'number') return;
    const id = window.setInterval(() => {
      void refetchDashboardQueries();
    }, refetchInterval);
    return () => window.clearInterval(id);
  }, [editing, refetchInterval, refetchDashboardQueries]);

  const handleCadenceChange = (next: RefreshCadence) => {
    setCadence(next);
    if (next !== 'paused') {
      setLastActiveCadence(next);
    }
  };

  const togglePause = () => {
    if (cadence === 'paused') {
      setCadence(lastActiveCadence);
    } else {
      setLastActiveCadence(cadence);
      setCadence('paused');
    }
  };

  const askedScope = searchParams.get(SCOPE_PARAM);
  const readerScope = useMemo(
    () => (askedScope === null ? undefined : decodeScope(askedScope)),
    [askedScope],
  );
  const readerRange = TIME_RANGES.find((range) => range === searchParams.get(RANGE_PARAM));
  const scope = editing ? draft.scope : (readerScope ?? draft.scope);
  const chosenRange = editing ? undefined : readerRange;

  const setParam = (name: string, value: string | null) =>
    setSearchParams(
      (previous) => {
        const next = new URLSearchParams(previous);
        if (value === null) next.delete(name);
        else next.set(name, value);
        return next;
      },
      { replace: true },
    );
  const changeScope = (next: Selection) => {
    if (editing) dispatch({ type: 'set_scope', scope: next });
    else
      setParam(SCOPE_PARAM, encodeScope(next) === encodeScope(draft.scope) ? null : encodeScope(next));
  };
  const changeRange = (range: TimeRange) => {
    if (editing) dispatch({ type: 'set_range', range });
    else setParam(RANGE_PARAM, range);
  };

  const save = async () => {
    dispatch({ type: 'save_started' });
    try {
      await onSaveLayout(draft);
      dispatch({ type: 'save_succeeded' });
    } catch (err) {
      dispatch({
        type: 'save_failed',
        message: getErrorMessage(err, t('The dashboard could not be saved')),
      });
    }
  };

  return (
    <div className="space-y-4">
      <div
        ref={toolbarRef}
        className={`flex flex-wrap items-center gap-2 rounded-2xl border p-2.5 ${
          editing
            ? 'z-20 border-sky-500 bg-sky-50 lg:sticky lg:top-16 dark:bg-sky-950'
            : 'border-slate-200 bg-white dark:border-slate-800 dark:bg-slate-900/70'
        }`}
      >
        <ScopePicker
          scope={scope}
          onChange={changeScope}
          fieldClassName="min-w-28 flex-1 sm:w-44 sm:flex-none"
        />
        <SegmentedControl
          label={t('Period')}
          value={chosenRange ?? draft.range}
          segments={TIME_RANGES.map((value) => ({ value, label: value }))}
          onChange={changeRange}
        />
        {!editing && (readerScope !== undefined || readerRange !== undefined) && (
          <button
            type="button"
            onClick={() =>
              setSearchParams(
                (previous) => {
                  const next = new URLSearchParams(previous);
                  next.delete(SCOPE_PARAM);
                  next.delete(RANGE_PARAM);
                  return next;
                },
                { replace: true },
              )
            }
            className="text-xs font-semibold text-sky-700 hover:underline dark:text-sky-400"
          >
            {t('Back to its own settings')}
          </button>
        )}
        <div className="ml-auto flex flex-wrap items-center gap-2">
          {editing ? (
            <>
              <div className="inline-flex items-center gap-1">
                <button
                  type="button"
                  disabled={!undoEnabled}
                  onClick={() => dispatch({ type: 'undo' })}
                  aria-label={t('Undo layout change')}
                  title={t('Undo (Ctrl+Z)')}
                  className={BUTTON}
                >
                  <Undo2 className="h-3.5 w-3.5" aria-hidden="true" />
                  <span className="hidden sm:inline">{t('Undo')}</span>
                </button>
                <button
                  type="button"
                  disabled={!redoEnabled}
                  onClick={() => dispatch({ type: 'redo' })}
                  aria-label={t('Redo layout change')}
                  title={t('Redo (Ctrl+Shift+Z)')}
                  className={BUTTON}
                >
                  <Redo2 className="h-3.5 w-3.5" aria-hidden="true" />
                  <span className="hidden sm:inline">{t('Redo')}</span>
                </button>
              </div>
              <span className="text-xs text-slate-700 dark:text-slate-300" role="status">
                {dirty ? t('Not saved yet') : t('No change yet')}
              </span>
              <button
                type="button"
                disabled={saving}
                onClick={() => dispatch({ type: 'cancel_editing' })}
                className={BUTTON}
              >
                {t('Cancel')}
              </button>
              <button
                type="button"
                disabled={saving || !dirty}
                onClick={() => void save()}
                className={PRIMARY_BUTTON}
              >
                <Save className="h-3.5 w-3.5" aria-hidden="true" />
                {t('Save')}
              </button>
            </>
          ) : (
            <>
              <div className="inline-flex items-center gap-1">
                <select
                  aria-label={t('Refresh cadence')}
                  value={cadence}
                  onChange={(e) => {
                    if (isRefreshCadence(e.target.value)) handleCadenceChange(e.target.value);
                  }}
                  className={`h-8 rounded-lg border px-2 text-xs font-medium ${
                    isPaused
                      ? 'border-amber-500/60 bg-amber-500/10 text-amber-800 dark:text-amber-300'
                      : 'border-slate-300 bg-white text-slate-800 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-200'
                  }`}
                >
                  {REFRESH_CADENCES.map((c) => (
                    <option key={c} value={c}>
                      {t(CADENCE_LABELS[c])}
                    </option>
                  ))}
                </select>
                <button
                  type="button"
                  aria-pressed={isPaused}
                  aria-label={isPaused ? t('Resume auto-refresh') : t('Pause auto-refresh')}
                  title={isPaused ? t('Resume') : t('Pause')}
                  onClick={togglePause}
                  className={`${BUTTON} h-8 px-2`}
                >
                  {isPaused ? (
                    <Play className="h-3.5 w-3.5 text-amber-600 dark:text-amber-400" aria-hidden="true" />
                  ) : (
                    <Pause className="h-3.5 w-3.5" aria-hidden="true" />
                  )}
                </button>
                <button
                  type="button"
                  disabled={refreshingAll}
                  onClick={() => void refetchDashboardQueries()}
                  aria-label={t('Refresh all widgets')}
                  title={t('Refresh All')}
                  className={`${BUTTON} h-8`}
                >
                  <RefreshCw
                    className={`h-3.5 w-3.5 ${refreshingAll ? 'animate-spin' : ''}`}
                    aria-hidden="true"
                  />
                  <span className="hidden md:inline">{t('Refresh All')}</span>
                </button>
              </div>
              <WallModeButton />
              {canEdit && (
                <button
                  type="button"
                  onClick={() => dispatch({ type: 'start_editing' })}
                  className={PRIMARY_BUTTON}
                >
                  <Pencil className="h-3.5 w-3.5" aria-hidden="true" />
                  {t('Edit')}
                </button>
              )}
            </>
          )}
        </div>
      </div>

      <ToastBanner
        notice={model.saveError ? { kind: 'error', message: model.saveError } : null}
        onDismiss={() => dispatch({ type: 'dismiss_save_error' })}
      />

      <div
        className={
          editing
            ? `${editorCollapsed ? 'pb-16' : 'pb-[46vh]'} xl:flex xl:items-start xl:gap-4 xl:pb-0`
            : ''
        }
      >
        <div className="relative min-w-0 flex-1">
          {editing && resizingWidget !== null && (
            <div
              aria-hidden="true"
              data-testid="portal-snap-guides"
              className="pointer-events-none absolute inset-0 z-0 hidden grid-cols-12 gap-4 lg:grid"
            >
              {SNAP_COLUMNS.map((col) => (
                <div
                  key={col}
                  className="rounded-xl border border-dashed border-sky-400/40 bg-sky-500/[0.04]"
                />
              ))}
            </div>
          )}
          <div className="relative z-10 grid grid-cols-2 gap-4 lg:grid-cols-12">
            {draft.widgets.length === 0 && (
              <p className="col-span-full rounded-2xl border border-dashed border-slate-300 p-10 text-center text-sm text-slate-600 dark:border-slate-700 dark:text-slate-400">
                {editing
                  ? t('Choose a first element to add to this dashboard.')
                  : canEdit
                    ? t('This dashboard is empty: edit it to add its first element.')
                    : t('This dashboard is empty.')}
              </p>
            )}
            {draft.widgets.map((widget, i) => (
              <DashboardCard
                key={widget.id}
                widget={widget}
                selection={widgetSelection(widget, scope)}
                range={widgetRange(widget, draft, chosenRange)}
                model={model}
                position={i}
                dispatch={dispatch}
                refetchInterval={refetchInterval}
                paused={isPaused}
                isResizing={resizingWidget?.id === widget.id}
                onResizeFeedback={setResizingWidget}
                onSelectWidget={() => setEditorCollapsed(false)}
              />
            ))}
          </div>
        </div>
        {editing && (
          <EditorSide
            model={model}
            dispatch={dispatch}
            collapsed={editorCollapsed}
            onToggleCollapsed={() => setEditorCollapsed((v) => !v)}
            stickyTopPx={stickyTopPx}
          />
        )}
      </div>
      {!editing &&
        !isEmptySelection(scope) &&
        draft.widgets.some(({ type }) => type === 'sla_summary' || type === 'multi_perfdata') && (
          <p className="text-[11px] text-slate-600 dark:text-slate-400">
            {t('Measures and service levels are those chosen for this dashboard, whatever its scope.')}
          </p>
        )}
    </div>
  );
};
