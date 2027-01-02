// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useReducer } from 'react';
import { Pencil, Save } from 'lucide-react';
import { useSearchParams } from 'react-router-dom';
import { getErrorMessage } from '../../api/client';
import type { SavedView } from '../../api/enterprise';
import { isEmptySelection, type Selection } from '../../explore/selection';
import { t } from '../../i18n/i18n';
import { SegmentedControl } from '../SegmentedControl';
import { ToastBanner } from '../ToastBanner';
import { WallModeButton } from '../WallModeButton';
import { DashboardCard } from './DashboardCard';
import { EditorSide } from './EditorSide';
import { BUTTON, PRIMARY_BUTTON } from './formStyles';
import { createInitialPortalBuilderModel, isDirty, updatePortalBuilder } from './portalBuilderMachine';
import { TIME_RANGES, decodeScope, encodeScope, type DashboardLayout, type TimeRange } from './portalWidgets';
import { ScopePicker } from './ScopePicker';
import { widgetRange, widgetSelection } from './widgetLink';

/** What a reader changes for themselves is in the address, and changes nothing for the others. */
const SCOPE_PARAM = 'scope';
const RANGE_PARAM = 'range';

/**
 * One dashboard. Anybody narrows it to a place or a period; those who may edit it change a draft,
 * seen as it will be, until they save or cancel.
 */
export const PortalDashboard: React.FC<{
  view: SavedView;
  canEdit: boolean;
  startEditing?: boolean;
  onSaveLayout: (layout: DashboardLayout) => Promise<void>;
  saving?: boolean;
}> = ({ view, canEdit, startEditing = false, onSaveLayout, saving = false }) => {
  const [searchParams, setSearchParams] = useSearchParams();
  const [model, dispatch] = useReducer(updatePortalBuilder, view, (initial) => {
    const fresh = createInitialPortalBuilderModel(initial);
    return startEditing && canEdit ? updatePortalBuilder(fresh, { type: 'start_editing' }) : fresh;
  });
  useEffect(() => {
    dispatch({ type: 'sync_from_server', view });
  }, [view]);

  const { draft, editing } = model;
  const dirty = isDirty(model);
  useEffect(() => {
    if (!dirty) return;
    const warn = (e: BeforeUnloadEvent) => e.preventDefault();
    window.addEventListener('beforeunload', warn);
    return () => window.removeEventListener('beforeunload', warn);
  }, [dirty]);

  const askedScope = searchParams.get(SCOPE_PARAM);
  const readerScope = useMemo(() => (askedScope === null ? undefined : decodeScope(askedScope)), [askedScope]);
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
    else setParam(SCOPE_PARAM, encodeScope(next) === encodeScope(draft.scope) ? null : encodeScope(next));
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
      dispatch({ type: 'save_failed', message: getErrorMessage(err, t('The dashboard could not be saved')) });
    }
  };

  return (
    <div className="space-y-4">
      <div
        className={`flex flex-wrap items-center gap-2 rounded-2xl border p-2.5 ${
          editing ? 'z-20 border-sky-500 lg:sticky lg:top-16 bg-sky-50 dark:bg-sky-950' : 'border-slate-200 bg-white dark:border-slate-800 dark:bg-slate-900/70'
        }`}
      >
        <ScopePicker scope={scope} onChange={changeScope} fieldClassName="min-w-28 flex-1 sm:w-44 sm:flex-none" />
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
              <span className="text-xs text-slate-700 dark:text-slate-300" role="status">
                {dirty ? t('Not saved yet') : t('No change yet')}
              </span>
              <button type="button" disabled={saving} onClick={() => dispatch({ type: 'cancel_editing' })} className={BUTTON}>
                {t('Cancel')}
              </button>
              <button type="button" disabled={saving || !dirty} onClick={() => void save()} className={PRIMARY_BUTTON}>
                <Save className="h-3.5 w-3.5" aria-hidden="true" />
                {t('Save')}
              </button>
            </>
          ) : (
            <>
              <WallModeButton />
              {canEdit && (
                <button type="button" onClick={() => dispatch({ type: 'start_editing' })} className={PRIMARY_BUTTON}>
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

      <div className={editing ? 'pb-[45vh] xl:flex xl:items-start xl:gap-4 xl:pb-0' : ''}>
        <div className="grid min-w-0 flex-1 grid-cols-2 gap-4 lg:grid-cols-12">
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
            />
          ))}
        </div>
        {editing && <EditorSide model={model} dispatch={dispatch} />}
      </div>
      {!editing && !isEmptySelection(scope) && draft.widgets.some(({ type }) => type === 'sla_summary' || type === 'multi_perfdata') && (
        <p className="text-[11px] text-slate-600 dark:text-slate-400">
          {t('Measures and service levels are those chosen for this dashboard, whatever its scope.')}
        </p>
      )}
    </div>
  );
};
