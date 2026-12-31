// SPDX-License-Identifier: AGPL-3.0-or-later

import { requestJson as apiFetch } from './client';

export type SLAComplianceStatus = 'met' | 'warning' | 'breached';

export interface SLAComplianceItem {
  object_type: 'host' | 'service';
  host_name: string;
  service_desc?: string;
  status: SLAComplianceStatus;
  target_pct: number;
  warning_threshold_pct: number;
  actual_pct: number;
  margin_pct: number;
  total_seconds: number;
  known_seconds: number;
  unplanned_downtime_seconds: number;
  error_budget_seconds: number;
  downtime_budget_remaining_seconds: number;
  scheduled_downtime_seconds: number;
  indeterminate_seconds: number;
  transitions: number;
  window?: string;
  period?: string;
  configured: boolean;
}

export interface SLADailyRollupPoint {
  day: string;
  object_type: 'host' | 'service';
  host_name: string;
  service_desc?: string;
  time_period?: string;
  total_seconds: number;
  available_seconds: number;
  unplanned_downtime_seconds: number;
  scheduled_downtime_seconds: number;
  indeterminate_seconds: number;
  transitions: number;
}

export interface SLATrendResponse {
  from: string;
  to: string;
  window: string;
  points: SLADailyRollupPoint[];
}

export interface SLAComplianceAlert {
  severity: 'critical' | 'warning';
  object_type: 'host' | 'service';
  host_name: string;
  service_desc?: string;
  target_pct: number;
  actual_pct: number;
  margin_pct: number;
  message: string;
}

export interface SLAComplianceResponse {
  from: string;
  to: string;
  summary: {
    total: number;
    met: number;
    warning: number;
    breached: number;
  };
  items: SLAComplianceItem[];
  alerts: SLAComplianceAlert[];
}

export type SavedViewKind = 'portal' | 'list' | 'events' | 'weather';
export type ShareScope = 'private' | 'groups' | 'all';
export type ShareAccess = 'view' | 'edit';

export type PortalWidgetType =
  | 'counters'
  | 'weather'
  | 'problems'
  | 'events'
  | 'multi_perfdata'
  | 'sla_summary'
  | 'markdown_note';

export interface PortalWidgetConfig {
  id: string;
  type: PortalWidgetType;
  title: string;
  span?: 1 | 2;
  config: Record<string, unknown>;
}

export interface SavedView {
  id: string;
  name: string;
  description?: string;
  kind: SavedViewKind;
  owner: string;
  team?: string;
  shared: boolean;
  share_scope?: ShareScope;
  share_groups?: string[];
  share_access?: ShareAccess;
  default_for_team?: boolean;
  filters: Record<string, unknown>;
  layout: Record<string, unknown>;
  created_at: string;
  updated_at: string;
}

export type WeatherGroupBy = 'realm' | 'hostgroup' | 'servicegroup' | 'business_impact';

export interface WeatherTile {
  key: string;
  group_by: WeatherGroupBy;
  weather: 'sun' | 'partly_cloudy' | 'cloudy' | 'storm' | 'pending';
  worst_state: string;
  health_pct: number;
  hosts_total: number;
  hosts_up: number;
  hosts_down: number;
  hosts_pending?: number;
  services_total: number;
  services_ok: number;
  services_warning: number;
  services_critical: number;
  services_unknown: number;
  services_pending?: number;
  root_problems: number;
  unhandled_critical?: number;
  unhandled_warning?: number;
  handled_problems?: number;
  acknowledged: number;
  in_downtime: number;
  max_business_impact: number;
}

export interface WeatherResponse {
  group_by: WeatherGroupBy;
  generated_at: string;
  tiles: WeatherTile[];
}

export interface ConsoleEvent {
  id: string;
  kind: 'problem' | 'state_change' | 'notification';
  object_type: 'host' | 'service';
  host_name: string;
  service_desc?: string;
  state: string;
  state_type?: string;
  message: string;
  is_root_problem?: boolean;
  acknowledged?: boolean;
  in_downtime?: boolean;
  business_impact?: number;
  occurred_at: string;
}

export interface EventConsoleResponse {
  total: number;
  pinned_problems?: number;
  next_cursor?: string;
  has_more?: boolean;
  events: ConsoleEvent[];
}

export interface PerfdataBatchTarget {
  host: string;
  service?: string;
  metric?: string;
  label?: string;
}

export interface PerfdataBatchSeries {
  host: string;
  service?: string;
  metric: string;
  label: string;
  points: import('./types').PerfdataPoint[];
}

export interface PerfdataBatchResponse {
  from: string;
  to: string;
  series: PerfdataBatchSeries[];
}

export interface BPRulePreviewResponse {
  normalized: string;
  state: string;
  explanation: string;
  dependencies: Array<{ host_name: string; service_desc?: string; state: string }>;
  generated_cfg: string;
}

export interface DiscoveryRule {
  name: string;
  matches_ports?: number[];
  matches_banner?: string;
  host_template?: string;
  add_host_groups?: string[];
  add_services?: string[];
  realm?: string;
  creation_type?: string;
  os?: string;
  isup?: boolean;
  use_templates?: string[];
}

export interface InventoryAsset {
  host_name: string;
  address: string;
  open_ports?: number[];
  os?: string;
  banner?: string;
  http_title?: string;
  realm?: string;
  groups?: string[];
  services?: string[];
}

export const enterpriseApi = {
  slaCompliance: (params: {
    from?: string;
    window?: string;
    target_pct?: number;
    warning_margin_pct?: number;
    include_soft?: boolean;
  }): Promise<SLAComplianceResponse> => {
    const qs = new URLSearchParams();
    if (params.from) qs.set('from', params.from);
    if (params.window) qs.set('window', params.window);
    if (params.target_pct !== undefined) qs.set('target_pct', String(params.target_pct));
    if (params.warning_margin_pct !== undefined) {
      qs.set('warning_margin_pct', String(params.warning_margin_pct));
    }
    if (params.include_soft) qs.set('include_soft', 'true');
    const s = qs.toString();
    return apiFetch<SLAComplianceResponse>(`/api/v1/reports/sla-compliance${s ? `?${s}` : ''}`);
  },
  slaTrend: (params: {
    window?: string;
    host?: string;
    service?: string;
  }): Promise<SLATrendResponse> => {
    const qs = new URLSearchParams();
    if (params.window) qs.set('window', params.window);
    if (params.host) qs.set('host', params.host);
    if (params.service) qs.set('service', params.service);
    const s = qs.toString();
    return apiFetch<SLATrendResponse>(`/api/v1/reports/sla-trend${s ? `?${s}` : ''}`);
  },
  listViews: (params?: { kind?: SavedViewKind; team?: string }): Promise<SavedView[]> => {
    const qs = new URLSearchParams();
    if (params?.kind) qs.set('kind', params.kind);
    if (params?.team) qs.set('team', params.team);
    const s = qs.toString();
    return apiFetch<SavedView[]>(`/api/v1/views${s ? `?${s}` : ''}`);
  },
  defaultView: (): Promise<{ view: SavedView | null }> =>
    apiFetch<{ view: SavedView | null }>('/api/v1/views/default'),
  createView: (payload: {
    name: string;
    description?: string;
    kind: SavedViewKind;
    team?: string;
    shared?: boolean;
    share_scope?: ShareScope;
    share_groups?: string[];
    share_access?: ShareAccess;
    default_for_team?: boolean;
    filters?: Record<string, unknown>;
    layout?: Record<string, unknown>;
  }): Promise<SavedView> =>
    apiFetch<SavedView>('/api/v1/views', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  updateView: (
    id: string,
    payload: Partial<{
      name: string;
      description: string;
      kind: SavedViewKind;
      team: string;
      shared: boolean;
      share_scope: ShareScope;
      share_groups: string[];
      share_access: ShareAccess;
      default_for_team: boolean;
      filters: Record<string, unknown>;
      layout: Record<string, unknown>;
    }>,
  ): Promise<SavedView> =>
    apiFetch<SavedView>(`/api/v1/views/${encodeURIComponent(id)}`, {
      method: 'PUT',
      body: JSON.stringify(payload),
    }),
  deleteView: (id: string): Promise<undefined> =>
    apiFetch<undefined>(`/api/v1/views/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  perfdataBatch: (payload: {
    from?: string;
    to?: string;
    points?: number;
    targets: PerfdataBatchTarget[];
  }): Promise<PerfdataBatchResponse> =>
    apiFetch<PerfdataBatchResponse>('/api/v1/perfdata/batch', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  weather: (groupBy: WeatherGroupBy): Promise<WeatherResponse> =>
    apiFetch<WeatherResponse>(`/api/v1/weather?group_by=${encodeURIComponent(groupBy)}`),
  events: (params: {
    kind?: string;
    state?: string;
    q?: string;
    unhandled?: boolean;
    limit?: number;
    cursor?: string;
  }): Promise<EventConsoleResponse> => {
    const qs = new URLSearchParams();
    if (params.kind) qs.set('kind', params.kind);
    if (params.state) qs.set('state', params.state);
    if (params.q) qs.set('q', params.q);
    if (params.unhandled) qs.set('unhandled', 'true');
    if (params.limit) qs.set('limit', String(params.limit));
    if (params.cursor) qs.set('cursor', params.cursor);
    const s = qs.toString();
    return apiFetch<EventConsoleResponse>(`/api/v1/events${s ? `?${s}` : ''}`);
  },
  previewBPRule: (payload: {
    host_name: string;
    service_description: string;
    expression: string;
    business_impact: number;
    check_interval: number;
  }): Promise<BPRulePreviewResponse> =>
    apiFetch<BPRulePreviewResponse>('/api/v1/bp-rules/preview', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  listDiscoveryRules: (): Promise<DiscoveryRule[]> =>
    apiFetch<DiscoveryRule[]>('/api/v1/discovery/rules'),
  analyzeInventory: (payload: {
    assets: InventoryAsset[];
    omit_defaults?: boolean;
    save?: boolean;
  }): Promise<import('./types').DiscoveryRun> =>
    apiFetch<import('./types').DiscoveryRun>('/api/v1/discovery/analyze', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
};
