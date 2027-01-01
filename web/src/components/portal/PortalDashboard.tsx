// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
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
  type PerfdataBatchTarget,
  type PortalWidgetConfig,
  type PortalWidgetType,
  type SavedView,
  type WeatherGroupBy,
} from '../../api/enterprise';
import { useFallbackRefetchInterval } from '../../api/sse';
import { StateBadge } from '../StateBadge';
import { useWallMode } from '../../hooks/useWallMode';

const SERIES_COLORS = ['#0ea5e9', '#10b981', '#f59e0b', '#f43f5e', '#8b5cf6', '#14b8a6'];

const WIDGET_CATALOG: ReadonlyArray<{ type: PortalWidgetType; label: string; defaultTitle: string; defaultConfig: Record<string, unknown> }> = [
  { type: 'counters', label: 'Overview KPIs', defaultTitle: 'Infrastructure Overview', defaultConfig: {} },
  { type: 'weather', label: 'Service Weather', defaultTitle: 'Service Weather', defaultConfig: { group_by: 'realm' } },
  { type: 'problems', label: 'Root Problems', defaultTitle: 'Active Root Problems', defaultConfig: { limit: 8 } },
  { type: 'events', label: 'Event Console', defaultTitle: 'Event Stream', defaultConfig: { limit: 10, unhandled: false } },
  {
    type: 'multi_perfdata',
    label: 'Multi-Object Chart',
    defaultTitle: 'Comparative Performance',
    defaultConfig: { from: '1h', targets: '' },
  },
  { type: 'sla_summary', label: 'SLA Compliance', defaultTitle: 'SLA Compliance', defaultConfig: { window: '' } },
  {
    type: 'markdown_note',
    label: 'Team Runbook / Note',
    defaultTitle: 'Shift Handoff & Runbook',
    defaultConfig: { text: '- On-call escalation: check Root Problems first.\n- Review SLA error budget weekly.' },
  },
];

function extractWidgets(view: SavedView): PortalWidgetConfig[] {
  const raw = view.layout.widgets;
  if (Array.isArray(raw) && raw.length > 0) {
    return raw
      .filter((w): w is Record<string, unknown> => Boolean(w && typeof w === 'object'))
      .map((w, i) => ({
        id: typeof w.id === 'string' && w.id ? w.id : `w-${i + 1}`,
        type: (typeof w.type === 'string' ? w.type : 'counters') as PortalWidgetType,
        title: typeof w.title === 'string' && w.title ? w.title : 'Widget',
        span: w.span === 2 ? 2 : 1,
        config: w.config && typeof w.config === 'object' ? (w.config as Record<string, unknown>) : {},
      }));
  }
  return [
    { id: 'w-counters', type: 'counters', title: 'Infrastructure Overview', span: 2, config: {} },
    { id: 'w-weather', type: 'weather', title: 'Service Weather', span: 1, config: { group_by: 'realm' } },
    { id: 'w-problems', type: 'problems', title: 'Active Root Problems', span: 1, config: { limit: 8 } },
  ];
}

function isBatchTargetRecord(t: unknown): t is Record<string, unknown> {
  return typeof t === 'object' && t !== null && typeof Reflect.get(t, 'host') === 'string';
}

function formatBatchTargetsInput(raw: unknown): string {
  if (typeof raw === 'string') return raw;
  if (Array.isArray(raw)) {
    return raw
      .map((item) => {
        if (typeof item === 'string') return item.trim();
        if (isBatchTargetRecord(item)) {
          const host = String(item.host).trim();
          if (!host) return '';
          const service = typeof item.service === 'string' ? item.service.trim() : '';
          const metric = typeof item.metric === 'string' ? item.metric.trim() : '';
          if (metric) return `${host}/${service}/${metric}`;
          if (service) return `${host}/${service}`;
          return host;
        }
        return '';
      })
      .filter(Boolean)
      .join('\n');
  }
  return '';
}

function parseBatchTargets(raw: unknown): PerfdataBatchTarget[] {
  if (Array.isArray(raw)) {
    return raw
      .flatMap((item): PerfdataBatchTarget[] => {
        if (typeof item === 'string') {
          return parseBatchTargets(item);
        }
        if (isBatchTargetRecord(item)) {
          const host = String(item.host).trim();
          if (!host) return [];
          return [
            {
              host,
              service: typeof item.service === 'string' ? item.service.trim() || undefined : undefined,
              metric: typeof item.metric === 'string' ? item.metric.trim() || undefined : undefined,
              label: typeof item.label === 'string' ? item.label.trim() || undefined : undefined,
            },
          ];
        }
        return [];
      });
  }
  if (typeof raw === 'string') {
    return raw
      .split(/\r?\n|,/)
      .map((line) => line.trim())
      .filter(Boolean)
      .map((line) => {
        const [host = '', service = '', metric = ''] = line.split('/').map((s) => s.trim());
        return { host, service: service || undefined, metric: metric || undefined };
      })
      .filter((t) => t.host.length > 0);
  }
  return [];
}

const CountersWidget: React.FC = () => {
  const refetchInterval = useFallbackRefetchInterval(15_000);
  const q = useQuery({ queryKey: ['overview'], queryFn: () => api.overview(), refetchInterval });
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
  const groupBy = (typeof config.group_by === 'string' ? config.group_by : 'realm') as WeatherGroupBy;
  const refetchInterval = useFallbackRefetchInterval(20_000);
  const q = useQuery({
    queryKey: ['portal-weather', groupBy],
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
    queryKey: ['portal-problems', limit],
    queryFn: () => api.problemsPage({ limit }),
    refetchInterval,
  });
  const items = q.data?.items ?? [];
  if (q.isLoading) return <div className="text-xs text-slate-400">Loading root problems…</div>;
  if (items.length === 0) return <div className="text-xs text-emerald-600 dark:text-emerald-400">All clear — no open root problems.</div>;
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
    queryKey: ['portal-events', limit, unhandled, kind ?? ''],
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
    queryKey: ['portal-perfdata-batch', from, JSON.stringify(targets)],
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
  const allPoints = series.flatMap((s) => s.points);
  if (allPoints.length === 0) {
    return <div className="text-xs text-slate-500">No perfdata samples recorded in window ({from}).</div>;
  }

  const times = allPoints.map((p) => Date.parse(p.time)).filter((t) => Number.isFinite(t));
  const vals = allPoints.map((p) => p.value);
  const minT = Math.min(...times);
  const maxT = Math.max(...times);
  const minV = Math.min(...vals);
  const maxV = Math.max(...vals);
  const spanT = Math.max(1, maxT - minT);
  const spanV = Math.max(1e-6, maxV - minV);

  return (
    <div className="space-y-2">
      <svg
        viewBox="0 0 420 130"
        role="img"
        aria-label="Multi-object performance chart"
        className="h-36 w-full"
        data-testid="multi-perfdata-svg"
      >
        {series.map((s, idx) => {
          const color = SERIES_COLORS[idx % SERIES_COLORS.length];
          const coords = s.points
            .map((p) => {
              const t = Date.parse(p.time);
              if (!Number.isFinite(t)) return null;
              const x = 10 + ((t - minT) / spanT) * 400;
              const y = 118 - ((p.value - minV) / spanV) * 104;
              return `${x.toFixed(1)},${y.toFixed(1)}`;
            })
            .filter(Boolean)
            .join(' ');
          if (!coords) return null;
          return (
            <polyline
              key={`${s.host}/${s.service ?? ''}/${s.metric}`}
              fill="none"
              stroke={color}
              strokeWidth={2}
              points={coords}
            />
          );
        })}
      </svg>
      <div className="flex flex-wrap gap-3 text-[11px] font-mono text-slate-500">
        {series.map((s, idx) => (
          <span key={s.label} className="inline-flex items-center gap-1.5">
            <span className="h-2 w-2 rounded-full" style={{ backgroundColor: SERIES_COLORS[idx % SERIES_COLORS.length] }} />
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
    queryKey: ['portal-sla', win],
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

export const PortalDashboard: React.FC<{
  view: SavedView;
  canEdit: boolean;
  onSaveLayout: (widgets: PortalWidgetConfig[]) => Promise<void>;
  saving?: boolean;
}> = ({ view, canEdit, onSaveLayout, saving }) => {
  const { wallMode, toggleWallMode } = useWallMode();
  const [widgets, setWidgets] = useState<PortalWidgetConfig[]>(() => extractWidgets(view));
  const [editing, setEditing] = useState(false);
  const [dragIndex, setDragIndex] = useState<number | null>(null);
  const [newWidgetType, setNewWidgetType] = useState<PortalWidgetType>('multi_perfdata');
  const [saveError, setSaveError] = useState<string | null>(null);

  const handleSaveLayout = async () => {
    setSaveError(null);
    try {
      await onSaveLayout(widgets);
      setEditing(false);
    } catch (err) {
      setSaveError(err instanceof Error ? err.message : 'Failed to save portal layout');
    }
  };

  const moveWidget = (from: number, to: number) => {
    if (to < 0 || to >= widgets.length || from === to) return;
    setWidgets((prev) => {
      const next = [...prev];
      const [moved] = next.splice(from, 1);
      if (!moved) return prev;
      next.splice(to, 0, moved);
      return next;
    });
  };

  const addWidget = () => {
    const spec = WIDGET_CATALOG.find((c) => c.type === newWidgetType) ?? WIDGET_CATALOG[0];
    if (!spec) return;
    setWidgets((prev) => [
      ...prev,
      {
        id: `w-${Date.now()}-${prev.length + 1}`,
        type: spec.type,
        title: spec.defaultTitle,
        span: spec.type === 'counters' || spec.type === 'multi_perfdata' ? 2 : 1,
        config: { ...spec.defaultConfig },
      },
    ]);
  };

  const updateWidget = (id: string, patch: Partial<PortalWidgetConfig>) => {
    setWidgets((prev) => prev.map((w) => (w.id === id ? { ...w, ...patch } : w)));
  };

  const removeWidget = (id: string) => {
    setWidgets((prev) => prev.filter((w) => w.id !== id));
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
            {wallMode ? <Minimize2 className="h-3.5 w-3.5" aria-hidden="true" /> : <Maximize2 className="h-3.5 w-3.5" aria-hidden="true" />}
            {wallMode ? 'Exit Wall Mode' : 'Wall Mode'}
          </button>
          {canEdit && (
            <>
              <button
                type="button"
                onClick={() => {
                  setSaveError(null);
                  setEditing((v) => !v);
                }}
                className="rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
              >
                {editing ? 'Done Editing' : 'Edit Widgets'}
              </button>
              {editing && (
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

      {saveError && (
        <div
          role="alert"
          className="flex items-center justify-between gap-2 rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 text-xs text-rose-700 dark:text-rose-300"
        >
          <span>{saveError}</span>
          <button
            type="button"
            onClick={() => setSaveError(null)}
            className="rounded px-2 py-0.5 text-[11px] font-semibold hover:bg-rose-500/20"
          >
            Dismiss
          </button>
        </div>
      )}

      {editing && canEdit && (
        <div className="flex flex-wrap items-center gap-2 rounded-xl border border-sky-500/35 bg-sky-500/10 p-3 text-xs">
          <span className="font-semibold">Add widget:</span>
          <select
            aria-label="New widget type"
            value={newWidgetType}
            onChange={(e) => setNewWidgetType(e.target.value as PortalWidgetType)}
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
            onClick={addWidget}
            className="inline-flex items-center gap-1 rounded-lg bg-sky-600 px-3 py-1.5 font-semibold text-white hover:bg-sky-500"
          >
            <Plus className="h-3.5 w-3.5" aria-hidden="true" /> Add
          </button>
          <span className="text-[11px] text-slate-500">Drag cards or use arrows to reorder widgets.</span>
        </div>
      )}

      <div className="grid gap-4 lg:grid-cols-2">
        {widgets.map((w, idx) => (
          <div
            key={w.id}
            draggable={editing && canEdit}
            onDragStart={() => setDragIndex(idx)}
            onDragOver={(e) => {
              if (editing && canEdit) e.preventDefault();
            }}
            onDrop={() => {
              if (dragIndex !== null && dragIndex !== idx) {
                moveWidget(dragIndex, idx);
              }
              setDragIndex(null);
            }}
            className={`rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4 space-y-3 ${
              w.span === 2 ? 'lg:col-span-2' : ''
            }`}
          >
            <div className="flex items-center justify-between gap-2 border-b border-slate-100 dark:border-slate-800 pb-2">
              <div className="flex items-center gap-2 min-w-0">
                {editing && canEdit && (
                  <GripVertical className="h-4 w-4 cursor-grab text-slate-400" aria-hidden="true" />
                )}
                {editing && canEdit ? (
                  <input
                    type="text"
                    value={w.title}
                    onChange={(e) => updateWidget(w.id, { title: e.target.value })}
                    aria-label="Widget title"
                    className="rounded border border-slate-300 dark:border-slate-700 bg-transparent px-2 py-0.5 text-xs font-semibold"
                  />
                ) : (
                  <h3 className="truncate text-sm font-semibold">{w.title}</h3>
                )}
              </div>
              {editing && canEdit && (
                <div className="flex items-center gap-1">
                  <button
                    type="button"
                    onClick={() => updateWidget(w.id, { span: w.span === 2 ? 1 : 2 })}
                    className="rounded border border-slate-300 dark:border-slate-700 px-1.5 py-0.5 text-[10px] font-mono"
                    title="Toggle full width"
                  >
                    {w.span === 2 ? '2-col' : '1-col'}
                  </button>
                  <button
                    type="button"
                    onClick={() => moveWidget(idx, idx - 1)}
                    disabled={idx === 0}
                    aria-label={`Move ${w.title} up`}
                    className="rounded p-1 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-30"
                  >
                    <ArrowUp className="h-3.5 w-3.5" aria-hidden="true" />
                  </button>
                  <button
                    type="button"
                    onClick={() => moveWidget(idx, idx + 1)}
                    disabled={idx === widgets.length - 1}
                    aria-label={`Move ${w.title} down`}
                    className="rounded p-1 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-30"
                  >
                    <ArrowDown className="h-3.5 w-3.5" aria-hidden="true" />
                  </button>
                  <button
                    type="button"
                    onClick={() => removeWidget(w.id)}
                    aria-label={`Remove ${w.title}`}
                    className="rounded p-1 text-rose-500 hover:bg-rose-500/10"
                  >
                    <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                  </button>
                </div>
              )}
            </div>

            {editing && canEdit && w.type === 'multi_perfdata' && (
              <div className="space-y-1.5 rounded-lg bg-slate-50 dark:bg-slate-950/50 p-2.5 text-xs">
                <label className="block font-medium text-slate-600 dark:text-slate-300">
                  Series targets (one per line: <code className="font-mono">host/service/metric</code>)
                </label>
                <textarea
                  rows={3}
                  value={formatBatchTargetsInput(w.config.targets)}
                  onChange={(e) => updateWidget(w.id, { config: { ...w.config, targets: e.target.value } })}
                  placeholder={'web-01/HTTP/time\nweb-02/HTTP/time'}
                  className="w-full rounded border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 p-1.5 font-mono text-[11px]"
                />
              </div>
            )}

            {editing && canEdit && w.type === 'weather' && (
              <select
                aria-label="Weather widget grouping"
                value={typeof w.config.group_by === 'string' ? w.config.group_by : 'realm'}
                onChange={(e) => updateWidget(w.id, { config: { ...w.config, group_by: e.target.value } })}
                className="rounded border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 py-1 text-xs"
              >
                <option value="realm">By Realm</option>
                <option value="hostgroup">By Host Group</option>
                <option value="servicegroup">By Service Group</option>
                <option value="business_impact">By Business Impact</option>
              </select>
            )}

            {editing && canEdit && w.type === 'markdown_note' && (
              <textarea
                rows={3}
                value={typeof w.config.text === 'string' ? w.config.text : ''}
                onChange={(e) => updateWidget(w.id, { config: { ...w.config, text: e.target.value } })}
                aria-label="Runbook note text"
                className="w-full rounded border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 p-2 text-xs"
              />
            )}

            {w.type === 'counters' && <CountersWidget />}
            {w.type === 'weather' && <WeatherWidget config={w.config} />}
            {w.type === 'problems' && <ProblemsWidget config={w.config} />}
            {w.type === 'events' && <EventsWidget config={w.config} />}
            {w.type === 'multi_perfdata' && <MultiPerfdataWidget config={w.config} />}
            {w.type === 'sla_summary' && <SLASummaryWidget config={w.config} />}
            {w.type === 'markdown_note' && <MarkdownNoteWidget config={w.config} />}
          </div>
        ))}
      </div>
    </div>
  );
};
