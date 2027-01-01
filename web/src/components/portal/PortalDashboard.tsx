// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useReducer } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import {
  ArrowDown,
  ArrowUp,
  GripVertical,
  Maximize2,
  Minimize2,
  Plus,
  Save,
  Trash2,
} from 'lucide-react';
import { api } from '../../api/client';
import {
  enterpriseApi,
  type PortalWidgetConfig,
  type SavedView,
} from '../../api/enterprise';
import { queryKeys } from '../../api/queryKeys';
import { useFallbackRefetchInterval } from '../../api/sse';
import { useWallMode } from '../../hooks/useWallMode';
import { assertNever } from '../../utils/assertNever';
import { StateBadge } from '../StateBadge';
import {
  createInitialPortalBuilderModel,
  updatePortalBuilder,
  type PortalBuilderMsg,
} from './portalBuilderMachine';
import {
  SERIES_COLORS,
  WIDGET_CATALOG,
  computeMultiSeriesGeometry,
  formatBatchTargetsInput,
  parseBatchTargets,
  parsePortalWidgetType,
  parseWeatherGroupBy,
} from './portalWidgets';

const CountersWidget: React.FC = () => {
  const refetchInterval = useFallbackRefetchInterval(15_000);
  const q = useQuery({ queryKey: queryKeys.overview, queryFn: () => api.overview(), refetchInterval });
  if (!q.data) return <div className="text-xs text-slate-400">Loading KPIs…</div>;
  const o = q.data;
  const hostsUp = o.hosts_by_state.UP ?? 0;
  const servicesOk = o.services_by_state.OK ?? 0;
  const servicesWarn = o.services_by_state.WARNING ?? 0;
  return (
    <div className="grid grid-cols-2 gap-2.5 sm:grid-cols-4 font-mono">
      <div className="rounded-xl bg-emerald-500/10 border border-emerald-500/25 p-3">
        <div className="text-[10px] uppercase text-emerald-600 dark:text-emerald-400">Hosts UP</div>
        <div className="mt-1 text-xl font-bold">{hostsUp}/{o.total_hosts}</div>
      </div>
      <div className="rounded-xl bg-emerald-500/10 border border-emerald-500/25 p-3">
        <div className="text-[10px] uppercase text-emerald-600 dark:text-emerald-400">Services OK</div>
        <div className="mt-1 text-xl font-bold">{servicesOk}/{o.total_services}</div>
      </div>
      <div className="rounded-xl bg-amber-500/10 border border-amber-500/25 p-3">
        <div className="text-[10px] uppercase text-amber-600 dark:text-amber-400">Warnings</div>
        <div className="mt-1 text-xl font-bold">{servicesWarn}</div>
      </div>
      <div className="rounded-xl bg-rose-500/10 border border-rose-500/25 p-3">
        <div className="text-[10px] uppercase text-rose-600 dark:text-rose-400">Root Problems</div>
        <div className="mt-1 text-xl font-bold">{o.root_problems}</div>
      </div>
    </div>
  );
};

const WeatherWidget: React.FC<{ config: Record<string, unknown> }> = ({ config }) => {
  const groupBy = parseWeatherGroupBy(config.group_by);
  const refetchInterval = useFallbackRefetchInterval(20_000);
  const q = useQuery({
    queryKey: [...queryKeys.portalWeather, groupBy],
    queryFn: () => enterpriseApi.weather(groupBy),
    refetchInterval,
  });
  const tiles = q.data?.tiles ?? [];
  if (q.isLoading) return <div className="text-xs text-slate-400">Loading weather…</div>;
  if (tiles.length === 0) return <div className="text-xs text-slate-500">No tiles available.</div>;
  return (
    <div className="grid gap-2 sm:grid-cols-2">
      {tiles.slice(0, 6).map((t) => (
        <div
          key={t.key}
          className="flex items-center justify-between rounded-xl border border-slate-200 dark:border-slate-800 px-3 py-2 text-xs"
        >
          <div className="min-w-0">
            <div className="truncate font-semibold">{t.key}</div>
            <div className="font-mono text-[10px] uppercase text-slate-500">
              {t.weather.replace('_', ' ')} · {t.root_problems} root
            </div>
          </div>
          <span className="font-mono font-bold tabular-nums">{t.health_pct.toFixed(0)}%</span>
        </div>
      ))}
    </div>
  );
};

const ProblemsWidget: React.FC<{ config: Record<string, unknown> }> = ({ config }) => {
  const limit = typeof config.limit === 'number' && config.limit > 0 ? config.limit : 8;
  const refetchInterval = useFallbackRefetchInterval(15_000);
  const q = useQuery({
    queryKey: [...queryKeys.portalProblems, limit],
    queryFn: () => api.problemsPage({ limit }),
    refetchInterval,
  });
  const items = q.data?.items ?? [];
  if (q.isLoading) return <div className="text-xs text-slate-400">Loading root problems…</div>;
  if (items.length === 0) {
    return (
      <div className="text-xs text-emerald-600 dark:text-emerald-400">
        All clear — no open root problems.
      </div>
    );
  }
  return (
    <ul className="space-y-1.5 text-xs">
      {items.map((p) => (
        <li
          key={`${p.object_type}:${p.host_name}:${p.service_desc ?? ''}`}
          className="flex items-center justify-between gap-2 rounded-lg border border-slate-200 dark:border-slate-800 px-2.5 py-1.5"
        >
          <div className="min-w-0 truncate font-mono">
            <Link to={`/hosts/${encodeURIComponent(p.host_name)}`} className="font-semibold hover:underline">
              {p.host_name}
            </Link>
            {p.service_desc ? <span className="text-slate-500"> / {p.service_desc}</span> : null}
          </div>
          <StateBadge state={p.state} />
        </li>
      ))}
    </ul>
  );
};

const EventsWidget: React.FC<{ config: Record<string, unknown> }> = ({ config }) => {
  const limit = typeof config.limit === 'number' && config.limit > 0 ? config.limit : 10;
  const unhandled = Boolean(config.unhandled);
  const kind = typeof config.kind === 'string' ? config.kind : undefined;
  const refetchInterval = useFallbackRefetchInterval(15_000);
  const q = useQuery({
    queryKey: [...queryKeys.portalEvents, limit, unhandled, kind ?? ''],
    queryFn: () => enterpriseApi.events({ limit, unhandled: unhandled || undefined, kind: kind || undefined }),
    refetchInterval,
  });
  const events = q.data?.events ?? [];
  if (q.isLoading) return <div className="text-xs text-slate-400">Loading events…</div>;
  if (events.length === 0) return <div className="text-xs text-slate-500">No recent events.</div>;
  return (
    <ul className="space-y-1.5 text-xs">
      {events.slice(0, limit).map((ev) => (
        <li key={ev.id} className="flex items-center justify-between gap-2 border-b border-slate-100 dark:border-slate-800/70 pb-1 last:border-0">
          <div className="min-w-0 truncate font-mono">
            <span className="font-semibold">{ev.host_name}</span>
            {ev.service_desc ? <span className="text-slate-500">/{ev.service_desc}</span> : null}
            <span className="ml-2 font-sans text-slate-500">{ev.message}</span>
          </div>
          <StateBadge state={ev.state} />
        </li>
      ))}
    </ul>
  );
};

const MultiPerfdataWidget: React.FC<{ config: Record<string, unknown> }> = ({ config }) => {
  const targets = parseBatchTargets(config.targets);
  const from = typeof config.from === 'string' && config.from ? config.from : '1h';
  const refetchInterval = useFallbackRefetchInterval(30_000, 60_000);
  const q = useQuery({
    queryKey: [...queryKeys.portalPerfdataBatch, from, JSON.stringify(targets)],
    queryFn: () => enterpriseApi.perfdataBatch({ from, points: 120, targets }),
    enabled: targets.length > 0,
    refetchInterval,
  });

  if (targets.length === 0) {
    return (
      <div className="text-xs text-slate-500">
        Configure targets as <code className="font-mono">host/service/metric</code> (one per line) to compare multiple objects on one chart.
      </div>
    );
  }
  if (q.isLoading) return <div className="text-xs text-slate-400">Loading multi-object metrics…</div>;
  if (q.isError) return <div className="text-xs text-rose-500">Unable to load perfdata batch.</div>;

  const series = q.data?.series ?? [];
  const geometry = computeMultiSeriesGeometry(series);
  if (geometry === null) {
    return <div className="text-xs text-slate-500">No perfdata samples recorded in window ({from}).</div>;
  }

  return (
    <div className="space-y-2">
      <svg
        viewBox="0 0 420 130"
        role="img"
        aria-label="Multi-object performance chart"
        className="h-36 w-full"
        data-testid="multi-perfdata-svg"
      >
        {geometry.polylines.map((line) => (
          <polyline
            key={line.key}
            fill="none"
            stroke={line.color}
            strokeWidth={2}
            points={line.points}
          />
        ))}
      </svg>
      <div className="flex flex-wrap gap-3 text-[11px] font-mono text-slate-500">
        {series.map((s, idx) => (
          <span key={s.label} className="inline-flex items-center gap-1.5">
            <span
              className="h-2 w-2 rounded-full"
              style={{ backgroundColor: SERIES_COLORS[idx % SERIES_COLORS.length] }}
            />
            {s.label}
          </span>
        ))}
      </div>
    </div>
  );
};

const SLASummaryWidget: React.FC<{ config: Record<string, unknown> }> = ({ config }) => {
  const win = typeof config.window === 'string' ? config.window : '';
  const refetchInterval = useFallbackRefetchInterval(60_000);
  const q = useQuery({
    queryKey: [...queryKeys.portalSla, win],
    queryFn: () => enterpriseApi.slaCompliance({ window: win || undefined }),
    refetchInterval,
  });
  if (q.isLoading) return <div className="text-xs text-slate-400">Evaluating SLAs…</div>;
  if (!q.data) return <div className="text-xs text-slate-500">SLA data unavailable.</div>;
  const { summary, items } = q.data;
  return (
    <div className="space-y-2.5 text-xs">
      <div className="grid grid-cols-3 gap-2 font-mono text-center">
        <div className="rounded-lg bg-emerald-500/10 py-1.5 text-emerald-600 dark:text-emerald-400">
          <div className="font-bold">{summary.met}</div>
          <div className="text-[10px]">Met</div>
        </div>
        <div className="rounded-lg bg-amber-500/10 py-1.5 text-amber-600 dark:text-amber-400">
          <div className="font-bold">{summary.warning}</div>
          <div className="text-[10px]">At Risk</div>
        </div>
        <div className="rounded-lg bg-rose-500/10 py-1.5 text-rose-600 dark:text-rose-400">
          <div className="font-bold">{summary.breached}</div>
          <div className="text-[10px]">Breached</div>
        </div>
      </div>
      {items.slice(0, 4).map((it) => (
        <div key={`${it.host_name}:${it.service_desc ?? ''}`} className="flex items-center justify-between font-mono">
          <span className="truncate">{it.host_name}{it.service_desc ? ` / ${it.service_desc}` : ''}</span>
          <span className={it.status === 'breached' ? 'text-rose-500 font-bold' : 'text-emerald-500'}>
            {it.actual_pct.toFixed(2)}% / {it.target_pct.toFixed(2)}%
          </span>
        </div>
      ))}
    </div>
  );
};

const MarkdownNoteWidget: React.FC<{ config: Record<string, unknown> }> = ({ config }) => {
  const text = typeof config.text === 'string' ? config.text : '';
  const lines = text.split(/\r?\n/);
  return (
    <div className="space-y-1 text-xs text-slate-600 dark:text-slate-300">
      {lines.map((line, i) => {
        const trimmed = line.trim();
        if (!trimmed) return <div key={i} className="h-1.5" />;
        if (trimmed.startsWith('- ') || trimmed.startsWith('* ')) {
          return (
            <div key={i} className="flex gap-1.5">
              <span className="text-sky-500">•</span>
              <span>{trimmed.slice(2)}</span>
            </div>
          );
        }
        return <p key={i}>{trimmed}</p>;
      })}
    </div>
  );
};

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
            Series targets (one per line: <code className="font-mono">host/service/metric</code>)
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
          aria-label="Weather widget grouping"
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
          <option value="realm">By Realm</option>
          <option value="hostgroup">By Host Group</option>
          <option value="servicegroup">By Service Group</option>
          <option value="business_impact">By Business Impact</option>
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
          aria-label="Runbook note text"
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
  const { wallMode, toggleWallMode } = useWallMode();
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
        message: err instanceof Error ? err.message : 'Failed to save portal layout',
      });
    }
  };

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-2 rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4">
        <div>
          <h2 className="text-lg font-bold">{view.name}</h2>
          <p className="text-xs text-slate-500 dark:text-slate-400">
            {view.description || 'Live multi-widget team portal'} · owner: {view.owner}
            {view.team ? ` · team: ${view.team}` : ''}
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            aria-pressed={wallMode}
            onClick={toggleWallMode}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            {wallMode ? (
              <Minimize2 className="h-3.5 w-3.5" aria-hidden="true" />
            ) : (
              <Maximize2 className="h-3.5 w-3.5" aria-hidden="true" />
            )}
            {wallMode ? 'Exit Wall Mode' : 'Wall Mode'}
          </button>
          {canEdit && (
            <>
              <button
                type="button"
                onClick={() => dispatch({ type: 'toggle_editing' })}
                className="rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
              >
                {model.editing ? 'Done Editing' : 'Edit Widgets'}
              </button>
              {model.editing && (
                <button
                  type="button"
                  disabled={saving}
                  onClick={() => void handleSaveLayout()}
                  className="inline-flex items-center gap-1.5 rounded-lg bg-sky-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-50"
                >
                  <Save className="h-3.5 w-3.5" aria-hidden="true" />
                  Save Layout
                </button>
              )}
            </>
          )}
        </div>
      </div>

      {model.saveError && (
        <div
          role="alert"
          className="flex items-center justify-between gap-2 rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 text-xs text-rose-700 dark:text-rose-300"
        >
          <span>{model.saveError}</span>
          <button
            type="button"
            onClick={() => dispatch({ type: 'dismiss_save_error' })}
            className="rounded px-2 py-0.5 text-[11px] font-semibold hover:bg-rose-500/20"
          >
            Dismiss
          </button>
        </div>
      )}

      {model.editing && canEdit && (
        <div className="flex flex-wrap items-center gap-2 rounded-xl border border-sky-500/35 bg-sky-500/10 p-3 text-xs">
          <span className="font-semibold">Add widget:</span>
          <select
            aria-label="New widget type"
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
                {w.label}
              </option>
            ))}
          </select>
          <button
            type="button"
            onClick={() => dispatch({ type: 'add_widget' })}
            className="inline-flex items-center gap-1 rounded-lg bg-sky-600 px-3 py-1.5 font-semibold text-white hover:bg-sky-500"
          >
            <Plus className="h-3.5 w-3.5" aria-hidden="true" /> Add
          </button>
          <span className="text-[11px] text-slate-500">
            Drag cards or use arrows to reorder widgets.
          </span>
        </div>
      )}

      <div className="grid gap-4 lg:grid-cols-2">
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
                    value={w.title}
                    onChange={(e) =>
                      dispatch({ type: 'update_widget_title', id: w.id, title: e.target.value })
                    }
                    aria-label="Widget title"
                    className="rounded border border-slate-300 dark:border-slate-700 bg-transparent px-2 py-0.5 text-xs font-semibold"
                  />
                ) : (
                  <h3 className="truncate text-sm font-semibold">{w.title}</h3>
                )}
              </div>
              {model.editing && canEdit && (
                <div className="flex items-center gap-1">
                  <button
                    type="button"
                    onClick={() => dispatch({ type: 'toggle_widget_span', id: w.id })}
                    className="rounded border border-slate-300 dark:border-slate-700 px-1.5 py-0.5 text-[10px] font-mono"
                    title="Toggle full width"
                  >
                    {w.span === 2 ? '2-col' : '1-col'}
                  </button>
                  <button
                    type="button"
                    onClick={() => dispatch({ type: 'move_widget', from: idx, to: idx - 1 })}
                    disabled={idx === 0}
                    aria-label={`Move ${w.title} up`}
                    className="rounded p-1 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-30"
                  >
                    <ArrowUp className="h-3.5 w-3.5" aria-hidden="true" />
                  </button>
                  <button
                    type="button"
                    onClick={() => dispatch({ type: 'move_widget', from: idx, to: idx + 1 })}
                    disabled={idx === model.widgets.length - 1}
                    aria-label={`Move ${w.title} down`}
                    className="rounded p-1 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-30"
                  >
                    <ArrowDown className="h-3.5 w-3.5" aria-hidden="true" />
                  </button>
                  <button
                    type="button"
                    onClick={() => dispatch({ type: 'remove_widget', id: w.id })}
                    aria-label={`Remove ${w.title}`}
                    className="rounded p-1 text-rose-500 hover:bg-rose-500/10"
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
