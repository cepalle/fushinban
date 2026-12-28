// SPDX-License-Identifier: AGPL-3.0-or-later

import type {
  Acknowledgement,
  AuditEntry,
  AuthUser,
  Comment,
  ConfigFileEntry,
  ConfigFilesResponse,
  ConfigObjectsResponse,
  ConfigRevision,
  ContactDowntime,
  CreateUserRequest,
  DiscoveryRun,
  DiscoveryScanRequest,
  Downtime,
  HostStatus,
  ImpactGraphData,
  InstallPackResponse,
  LivestatusResult,
  MigrateConfigRequest,
  MigrateConfigResponse,
  NotificationLogEntry,
  ObjectType,
  OIDCConfigResponse,
  OverviewStats,
  PackManifest,
  PerfdataPoint,
  ProblemSummary,
  RawCommandResponse,
  RetentionPruneRequest,
  RetentionStats,
  RollbackRevisionResponse,
  SaveConfigFileRequest,
  SaveConfigFileResponse,
  ScheduleContactDowntimeRequest,
  ServiceStatus,
  StateHistoryEntry,
  TopologySnapshot,
  UpdateUserRequest,
  ValidationIssue,
  ValidationResult,
} from './types';

const TOKEN_KEY = 'shinken_token';
const USER_KEY = 'shinken_user';

export class ApiError extends Error {
  status: number;
  errors?: ValidationIssue[];
  constructor(status: number, message: string, errors?: ValidationIssue[]) {
    super(message);
    this.status = status;
    this.errors = errors;
  }
}

export function getStoredToken(): string | null {
  return localStorage.getItem(TOKEN_KEY);
}

export function setStoredToken(token: string): void {
  localStorage.setItem(TOKEN_KEY, token);
}

export function getStoredUser(): AuthUser | null {
  const raw = localStorage.getItem(USER_KEY);
  if (!raw) return null;
  try {
    return JSON.parse(raw) as AuthUser;
  } catch {
    return null;
  }
}

export function saveAuth(token: string, user: AuthUser): void {
  localStorage.setItem(TOKEN_KEY, token);
  localStorage.setItem(USER_KEY, JSON.stringify(user));
}

export function clearAuth(): void {
  localStorage.removeItem(TOKEN_KEY);
  localStorage.removeItem(USER_KEY);
}

export async function apiRequest<T>(path: string, init: RequestInit = {}): Promise<T> {
  const token = getStoredToken();
  const headers = new Headers(init.headers);
  if (token) {
    headers.set('Authorization', `Bearer ${token}`);
  }
  if (init.body && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json');
  }
  const resp = await fetch(path, { ...init, headers });
  if (resp.status === 401 && !path.includes('/auth/login') && !path.includes('/auth/oidc/config')) {
    clearAuth();
    window.dispatchEvent(new Event('shinken:unauthorized'));
  }
  if (!resp.ok) {
    let detail = resp.statusText;
    let errors: ValidationIssue[] | undefined;
    try {
      const body = (await resp.json()) as {
        detail?: string;
        error?: string;
        message?: string;
        errors?: ValidationIssue[];
      };
      detail = body.detail || body.error || body.message || detail;
      if (Array.isArray(body.errors)) {
        errors = body.errors;
      }
    } catch {
      // ignore parse failure
    }
    throw new ApiError(resp.status, detail, errors);
  }
  return (await resp.json()) as T;
}

export const api = {
  login: (username: string, password: string) =>
    apiRequest<{ token: string; user: AuthUser }>('/api/v1/auth/login', {
      method: 'POST',
      body: JSON.stringify({ username, password }),
    }),
  oidcConfig: () => apiRequest<OIDCConfigResponse>('/api/v1/auth/oidc/config'),
  me: () => apiRequest<AuthUser>('/api/v1/auth/me'),
  listUsers: () => apiRequest<AuthUser[]>('/api/v1/users'),
  createUser: (payload: CreateUserRequest) =>
    apiRequest<AuthUser>('/api/v1/users', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  updateUser: (id: number, payload: UpdateUserRequest) =>
    apiRequest<AuthUser>(`/api/v1/users/${id}`, {
      method: 'PUT',
      body: JSON.stringify(payload),
    }),
  deleteUser: (id: number) =>
    apiRequest<{ ok: boolean }>(`/api/v1/users/${id}`, {
      method: 'DELETE',
    }),
  runDiscovery: (payload: DiscoveryScanRequest) =>
    apiRequest<DiscoveryRun>('/api/v1/discovery/scan', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  listDiscoveryRuns: () => apiRequest<DiscoveryRun[]>('/api/v1/discovery/runs'),
  overview: () => apiRequest<OverviewStats>('/api/v1/overview'),
  hosts: (params = '') => apiRequest<HostStatus[]>(`/api/v1/hosts${params ? `?${params}` : ''}`),
  hostDetail: (name: string) =>
    apiRequest<{
      host: HostStatus;
      services: ServiceStatus[];
      downtimes: Downtime[];
      acknowledgements: Acknowledgement[];
      comments: Comment[];
      history: StateHistoryEntry[];
      metrics: string[];
    }>(`/api/v1/hosts/${encodeURIComponent(name)}`),
  services: (params = '') => apiRequest<ServiceStatus[]>(`/api/v1/services${params ? `?${params}` : ''}`),
  serviceDetail: (host: string, desc: string) =>
    apiRequest<{
      service: ServiceStatus;
      downtimes: Downtime[];
      acknowledgements: Acknowledgement[];
      comments: Comment[];
      history: StateHistoryEntry[];
      metrics: string[];
    }>(`/api/v1/services/${encodeURIComponent(host)}/${encodeURIComponent(desc)}`),
  problems: () => apiRequest<ProblemSummary[]>('/api/v1/problems'),
  perfdata: (host: string, service: string, metric: string, range: string) => {
    const qs = new URLSearchParams({ host, service, from: range, points: '180' });
    if (metric) qs.set('metric', metric);
    return apiRequest<{ metric: string; metrics: string[]; points: PerfdataPoint[] }>(`/api/v1/perfdata?${qs.toString()}`);
  },
  history: (type: 'state' | 'notification' | 'audit', q = '') => {
    const qs = new URLSearchParams({ type, limit: '150' });
    if (q) qs.set('q', q);
    return apiRequest<Array<StateHistoryEntry | NotificationLogEntry | AuditEntry>>(`/api/v1/history?${qs.toString()}`);
  },
  topology: () => apiRequest<TopologySnapshot>('/api/v1/topology'),
  impactGraph: () => apiRequest<ImpactGraphData>('/api/v1/impact-graph'),
  configObjects: () => apiRequest<ConfigObjectsResponse>('/api/v1/config'),
  validateConfig: (content: string, filename = 'sandbox.cfg') =>
    apiRequest<ValidationResult>('/api/v1/config/validate', {
      method: 'POST',
      body: JSON.stringify({ filename, content }),
    }),
  reloadConfig: () => apiRequest<{ ok: boolean; config_hash?: string; message?: string }>('/api/v1/config/reload', { method: 'POST' }),
  livestatus: (query: string) =>
    apiRequest<LivestatusResult>('/api/v1/livestatus', {
      method: 'POST',
      body: JSON.stringify({ query }),
    }),
  forceCheck: (object_type: ObjectType, host_name: string, service_desc?: string) =>
    apiRequest('/api/v1/commands/force-check', {
      method: 'POST',
      body: JSON.stringify({ object_type, host_name, service_desc }),
    }),
  acknowledge: (payload: {
    object_type: ObjectType;
    host_name: string;
    service_desc?: string;
    comment: string;
    sticky: boolean;
    persistent: boolean;
    notify: boolean;
  }) =>
    apiRequest('/api/v1/commands/acknowledge', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  removeAck: (object_type: ObjectType, host_name: string, service_desc?: string) =>
    apiRequest('/api/v1/commands/remove-ack', {
      method: 'POST',
      body: JSON.stringify({ object_type, host_name, service_desc }),
    }),
  scheduleDowntime: (payload: {
    object_type: ObjectType;
    host_name: string;
    service_desc?: string;
    comment: string;
    start_time: string;
    end_time: string;
  }) =>
    apiRequest('/api/v1/commands/downtime', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  cancelDowntime: (id: string, host: string) =>
    apiRequest(`/api/v1/commands/downtime/${encodeURIComponent(id)}?host=${encodeURIComponent(host)}`, {
      method: 'DELETE',
    }),
  addComment: (payload: { object_type: ObjectType; host_name: string; service_desc?: string; content: string; persistent: boolean }) =>
    apiRequest('/api/v1/commands/comment', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  deleteComment: (id: string, host: string) =>
    apiRequest(`/api/v1/commands/comment/${encodeURIComponent(id)}?host=${encodeURIComponent(host)}`, {
      method: 'DELETE',
    }),
  toggleFeature: (payload: { object_type: ObjectType; host_name: string; service_desc?: string; feature: 'checks' | 'notifications'; enabled: boolean }) =>
    apiRequest('/api/v1/commands/toggle', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  submitPassive: (payload: { host_name: string; service_desc?: string; exit_code: number; output: string; perfdata_raw?: string }) =>
    apiRequest('/api/v1/passive', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  // v3: Contact Downtimes
  listContactDowntimes: () => apiRequest<ContactDowntime[]>('/api/v1/contact-downtimes'),
  scheduleContactDowntime: (payload: ScheduleContactDowntimeRequest) =>
    apiRequest<{ ok: boolean }>('/api/v1/commands/contact-downtime', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  cancelContactDowntime: (id: string) =>
    apiRequest<{ ok: boolean }>(`/api/v1/commands/contact-downtime/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),
  // v3: Raw Nagios/Shinken External Command Pipe
  sendRawCommand: (command: string) =>
    apiRequest<RawCommandResponse>('/api/v1/commands/raw', {
      method: 'POST',
      body: JSON.stringify({ command }),
    }),
  // v3: Config File Editor & Revision Rollback
  listConfigFiles: () => apiRequest<ConfigFilesResponse>('/api/v1/config/files'),
  getConfigFile: (path: string) =>
    apiRequest<ConfigFileEntry>(`/api/v1/config/file?path=${encodeURIComponent(path)}`),
  saveConfigFile: (payload: SaveConfigFileRequest) =>
    apiRequest<SaveConfigFileResponse>('/api/v1/config/file', {
      method: 'PUT',
      body: JSON.stringify(payload),
    }),
  deleteConfigFile: (path: string) =>
    apiRequest<{ ok: boolean }>(`/api/v1/config/file?path=${encodeURIComponent(path)}`, {
      method: 'DELETE',
    }),
  listConfigRevisions: (path?: string) =>
    apiRequest<ConfigRevision[]>(
      `/api/v1/config/revisions${path ? `?path=${encodeURIComponent(path)}` : ''}`,
    ),
  rollbackConfigRevision: (id: number) =>
    apiRequest<RollbackRevisionResponse>(`/api/v1/config/revisions/${id}/rollback`, {
      method: 'POST',
    }),
  migrateConfig: (payload: MigrateConfigRequest) =>
    apiRequest<MigrateConfigResponse>('/api/v1/config/migrate', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  // v3: Monitoring Packs
  listPacks: () => apiRequest<PackManifest[]>('/api/v1/packs'),
  installPack: (name: string) =>
    apiRequest<InstallPackResponse>(`/api/v1/packs/${encodeURIComponent(name)}/install`, {
      method: 'POST',
    }),
  // v3: PostgreSQL Retention & Maintenance
  maintenanceStats: () => apiRequest<RetentionStats>('/api/v1/admin/maintenance/stats'),
  runMaintenancePrune: (payload?: RetentionPruneRequest) =>
    apiRequest<RetentionStats>('/api/v1/admin/maintenance/prune', {
      method: 'POST',
      body: JSON.stringify(payload ?? {}),
    }),
};
