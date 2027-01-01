// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useReducer } from 'react';
import {
  ArrowDown,
  ArrowUp,
  GripVertical,
  Plus,
  Save,
  Trash2,
} from 'lucide-react';
import { getErrorMessage } from '../../api/client';
import type { PortalWidgetConfig, SavedView } from '../../api/enterprise';
import { assertNever } from '../../utils/assertNever';
import { ToastBanner } from '../ToastBanner';
import { WallModeButton } from '../WallModeButton';
import {
  createInitialPortalBuilderModel,
  updatePortalBuilder,
  type PortalBuilderMsg,
} from './portalBuilderMachine';
import {
  WIDGET_CATALOG,
  formatBatchTargetsInput,
  parsePortalWidgetType,
  parseWeatherGroupBy,
  widgetTitle,
} from './portalWidgets';
import { CountersWidget } from './widgets/CountersWidget';
import { EventsWidget } from './widgets/EventsWidget';
import { MarkdownNoteWidget } from './widgets/MarkdownNoteWidget';
import { MultiPerfdataWidget } from './widgets/MultiPerfdataWidget';
import { ProblemsWidget } from './widgets/ProblemsWidget';
import { SLASummaryWidget } from './widgets/SLASummaryWidget';
import { WeatherWidget } from './widgets/WeatherWidget';
import { Trans } from '../../i18n/Trans';
import { msg, t } from '../../i18n/i18n';

function renderWidgetBody(w: PortalWidgetConfig): React.ReactNode {
  switch (w.type) {
    case 'counters':
      return <CountersWidget />;
    case 'weather':
      return <WeatherWidget config={w.config} />;
    case 'problems':
      return <ProblemsWidget config={w.config} />;
    case 'events':
      return <EventsWidget config={w.config} />;
    case 'multi_perfdata':
      return <MultiPerfdataWidget config={w.config} />;
    case 'sla_summary':
      return <SLASummaryWidget config={w.config} />;
    case 'markdown_note':
      return <MarkdownNoteWidget config={w.config} />;
    default:
      return assertNever(w.type, 'PortalDashboard widget body');
  }
}

function renderWidgetEditorControls(
  w: PortalWidgetConfig,
  dispatch: React.Dispatch<PortalBuilderMsg>,
): React.ReactNode {
  switch (w.type) {
    case 'multi_perfdata':
      return (
        <div className="space-y-1.5 rounded-lg bg-slate-50 dark:bg-slate-950/50 p-2.5 text-xs">
          <label className="block font-medium text-slate-600 dark:text-slate-300">
            <Trans
              message={msg('Series targets (one per line: {format})')}
              values={{
                format: <code className="font-mono">host/service/metric</code>,
              }}
            />
          </label>
          <textarea
            rows={3}
            value={formatBatchTargetsInput(w.config.targets)}
            onChange={(e) =>
              dispatch({
                type: 'update_widget_config',
                id: w.id,
                patch: { targets: e.target.value },
              })
            }
            placeholder={'web-01/HTTP/time\nweb-02/HTTP/time'}
            className="w-full rounded border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 p-1.5 font-mono text-[11px]"
          />
        </div>
      );
    case 'weather':
      return (
        <select
          aria-label={t('Weather widget grouping')}
          value={parseWeatherGroupBy(w.config.group_by)}
          onChange={(e) =>
            dispatch({
              type: 'update_widget_config',
              id: w.id,
              patch: { group_by: parseWeatherGroupBy(e.target.value) },
            })
          }
          className="rounded border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 py-1 text-xs"
        >
          <option value="realm">{t('By Realm')}</option>
          <option value="hostgroup">{t('By Host Group')}</option>
          <option value="servicegroup">{t('By Service Group')}</option>
          <option value="business_impact">{t('By Business Impact')}</option>
        </select>
      );
    case 'markdown_note':
      return (
        <textarea
          rows={3}
          value={typeof w.config.text === 'string' ? w.config.text : ''}
          onChange={(e) =>
            dispatch({
              type: 'update_widget_config',
              id: w.id,
              patch: { text: e.target.value },
            })
          }
          aria-label={t('Runbook note text')}
          className="w-full rounded border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 p-2 text-xs"
        />
      );
    case 'counters':
    case 'problems':
    case 'events':
    case 'sla_summary':
      return null;
    default:
      return assertNever(w.type, 'PortalDashboard widget editor controls');
  }
}

export const PortalDashboard: React.FC<{
  view: SavedView;
  canEdit: boolean;
  onSaveLayout: (widgets: PortalWidgetConfig[]) => Promise<void>;
  saving?: boolean;
}> = ({ view, canEdit, onSaveLayout, saving }) => {
  const [model, dispatch] = useReducer(
    updatePortalBuilder,
    view,
    createInitialPortalBuilderModel,
  );

  useEffect(() => {
    dispatch({ type: 'sync_from_server', view });
  }, [view]);

  const handleSaveLayout = async () => {
    dispatch({ type: 'save_started' });
    try {
      await onSaveLayout([...model.widgets]);
      dispatch({ type: 'save_succeeded' });
    } catch (err) {
      dispatch({
        type: 'save_failed',
        message: getErrorMessage(err, t('Failed to save portal layout')),
      });
    }
  };

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-2 rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4">
        <div>
          <h2 className="text-lg font-bold">{view.name}</h2>
          <p className="text-xs text-slate-600 dark:text-slate-400">
            {view.description || t('Live multi-widget team portal')} ·{' '}
            {t('owner: {owner}', { owner: view.owner })}
            {view.team && ` · ${t('team: {team}', { team: view.team })}`}
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <WallModeButton />
          {canEdit && (
            <>
              <button
                type="button"
                onClick={() => dispatch({ type: 'toggle_editing' })}
                className="rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
              >
                {model.editing ? t('Done Editing') : t('Edit Widgets')}
              </button>
              {model.editing && (
                <button
                  type="button"
                  disabled={saving}
                  onClick={() => void handleSaveLayout()}
                  className="inline-flex items-center gap-1.5 rounded-lg bg-sky-700 px-3 py-1.5 text-xs font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
                >
                  <Save className="h-3.5 w-3.5" aria-hidden="true" />
                  {t('Save Layout')}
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

      {model.editing && canEdit && (
        <div className="flex flex-wrap items-center gap-2 rounded-xl border border-sky-500/35 bg-sky-500/10 p-3 text-xs">
          <span className="font-semibold">{t('Add widget:')}</span>
          <select
            aria-label={t('New widget type')}
            value={model.newWidgetType}
            onChange={(e) =>
              dispatch({
                type: 'set_new_widget_type',
                widgetType: parsePortalWidgetType(e.target.value, model.newWidgetType),
              })
            }
            className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-1.5 text-xs"
          >
            {WIDGET_CATALOG.map((w) => (
              <option key={w.type} value={w.type}>
                {t(w.label)}
              </option>
            ))}
          </select>
          <button
            type="button"
            onClick={() => dispatch({ type: 'add_widget' })}
            className="inline-flex items-center gap-1 rounded-lg bg-sky-700 px-3 py-1.5 font-semibold text-white hover:bg-sky-800"
          >
            <Plus className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Add')}
          </button>
          <span className="text-[11px] text-slate-600 dark:text-slate-400">
            {t('Drag cards or use arrows to reorder widgets.')}
          </span>
        </div>
      )}

      <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
        {model.widgets.map((w, idx) => (
          <div
            key={w.id}
            draggable={model.editing && canEdit}
            onDragStart={() => dispatch({ type: 'drag_start', index: idx })}
            onDragEnd={() => dispatch({ type: 'drag_end' })}
            onDragOver={(e) => {
              if (model.editing && canEdit) e.preventDefault();
            }}
            onDrop={() => dispatch({ type: 'drop_on', targetIndex: idx })}
            className={`rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4 space-y-3 ${
              w.span === 2 ? 'lg:col-span-2' : ''
            }`}
          >
            <div className="flex items-center justify-between gap-2 border-b border-slate-100 dark:border-slate-800 pb-2">
              <div className="flex items-center gap-2 min-w-0">
                {model.editing && canEdit && (
                  <GripVertical className="h-4 w-4 cursor-grab text-slate-400" aria-hidden="true" />
                )}
                {model.editing && canEdit ? (
                  <input
                    type="text"
                    value={widgetTitle(w)}
                    onChange={(e) =>
                      dispatch({ type: 'update_widget_title', id: w.id, title: e.target.value })
                    }
                    aria-label={t('Widget title')}
                    className="rounded border border-slate-300 dark:border-slate-700 bg-transparent px-2 py-0.5 text-xs font-semibold"
                  />
                ) : (
                  <h3 className="truncate text-sm font-semibold">{widgetTitle(w)}</h3>
                )}
              </div>
              {model.editing && canEdit && (
                <div className="flex items-center gap-1">
                  <button
                    type="button"
                    onClick={() => dispatch({ type: 'toggle_widget_span', id: w.id })}
                    className="rounded border border-slate-300 dark:border-slate-700 px-1.5 py-0.5 text-[10px] font-mono"
                    title={t('Toggle full width')}
                  >
                    {w.span === 2 ? '2-col' : '1-col'}
                  </button>
                  <button
                    type="button"
                    onClick={() => dispatch({ type: 'move_widget', from: idx, to: idx - 1 })}
                    disabled={idx === 0}
                    aria-label={t('Move {title} up', { title: widgetTitle(w) })}
                    className="rounded p-1 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-30"
                  >
                    <ArrowUp className="h-3.5 w-3.5" aria-hidden="true" />
                  </button>
                  <button
                    type="button"
                    onClick={() => dispatch({ type: 'move_widget', from: idx, to: idx + 1 })}
                    disabled={idx === model.widgets.length - 1}
                    aria-label={t('Move {title} down', { title: widgetTitle(w) })}
                    className="rounded p-1 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-30"
                  >
                    <ArrowDown className="h-3.5 w-3.5" aria-hidden="true" />
                  </button>
                  <button
                    type="button"
                    onClick={() => dispatch({ type: 'remove_widget', id: w.id })}
                    aria-label={t('Remove {title}', { title: widgetTitle(w) })}
                    className="rounded p-1 text-rose-800 dark:text-rose-400 hover:bg-rose-500/10"
                  >
                    <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                  </button>
                </div>
              )}
            </div>

            {model.editing && canEdit && renderWidgetEditorControls(w, dispatch)}
            {renderWidgetBody(w)}
          </div>
        ))}
      </div>
    </div>
  );
};
