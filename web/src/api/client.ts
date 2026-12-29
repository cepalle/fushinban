// SPDX-License-Identifier: AGPL-3.0-or-later

import type {
  Acknowledgement,
  AuditEntry,
  AuthUser,
  CommandOkResponse,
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
  LoginResponse,
  MigrateConfigRequest,
  MigrateConfigResponse,
  NotificationLogEntry,
  ObjectType,
  OIDCConfigResponse,
  OverviewStats,
  PackManifest,
  PaginatedResponse,
  PerfdataPoint,
  ProblemDetails,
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
  StreamTicketResponse,
  TopologySnapshot,
  UpdateUserRequest,
  ValidationIssue,
  ValidationResult,
} from './types';

// In-memory only session metadata (NEVER persist JWTs to localStorage!).
interface SessionState {
  user: AuthUser | null;
  expiresAt: string | null;
  bearerToken: string | null;
}

const sessionState: SessionState = {
  user: null,
  expiresAt: null,
  bearerToken: null,
};

const LEGACY_TOKEN_KEY = 'shinken_token';
const LEGACY_USER_KEY = 'shinken_user';

export class ApiError extends Error {
  status: number;
  code?: string;
  requestId?: string;
  problem?: ProblemDetails;
  errors?: ValidationIssue[];

  constructor(
    status: number,
    message: string,
    errors?: ValidationIssue[],
    problem?: ProblemDetails,
  ) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.errors = errors ?? problem?.errors;
    this.code = problem?.code;
    this.requestId = problem?.request_id;
    this.problem = problem;
  }
}

export function getSessionUser(): AuthUser | null {
  return sessionState.user;
}

export function getSessionExpiry(): string | null {
  return sessionState.expiresAt;
}

export function setSession(user: AuthUser, expiresAt?: string): void {
  sessionState.user = user;
  sessionState.expiresAt = expiresAt ?? null;
}

/**
 * Optional in-memory Bearer token fallback for non-cookie API tools / tests.
 * Never persists to localStorage or sessionStorage.
 */
export function setBearerToken(token: string | null): void {
  sessionState.bearerToken = token;
}

export function getBearerToken(): string | null {
  return sessionState.bearerToken;
}

export function clearSession(): void {
  sessionState.user = null;
  sessionState.expiresAt = null;
  sessionState.bearerToken = null;
  // Clean up any legacy keys left over from earlier versions.
  try {
    localStorage.removeItem(LEGACY_TOKEN_KEY);
    localStorage.removeItem(LEGACY_USER_KEY);
  } catch {
    // ignore storage access errors
  }
}

export interface HostQueryParams {
  q?: string;
  state?: string;
  realm?: string;
  hostgroup?: string;
  problem?: boolean;
  unhandled?: boolean;
  sort?: string;
  limit?: number;
  cursor?: string;
}

export interface ServiceQueryParams {
  q?: string;
  state?: string;
  host?: string;
  realm?: string;
  servicegroup?: string;
  bp_only?: boolean;
  problem?: boolean;
  unhandled?: boolean;
  sort?: string;
  limit?: number;
  cursor?: string;
}

export interface PaginationParams {
  limit?: number;
  cursor?: string;
}

export interface ImpactGraphParams {
  root?: string;
  radius?: number;
  max_nodes?: number;
}

async function apiRequestWithResponse<T>(
  path: string,
  init: RequestInit = {},
): Promise<{ data: T; response: Response }> {
  const headers = new Headers(init.headers);
  if (sessionState.bearerToken && !headers.has('Authorization')) {
    headers.set('Authorization', `Bearer ${sessionState.bearerToken}`);
  }
  if (init.body && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json');
  }
  const resp = await fetch(path, {
    ...init,
    credentials: 'include',
    headers,
  });

  if (
    resp.status === 401 &&
    !path.includes('/auth/login') &&
    !path.includes('/auth/logout') &&
    !path.includes('/auth/oidc/config') &&
    !path.includes('/auth/session') &&
    !path.includes('/auth/me')
  ) {
    clearSession();
    window.dispatchEvent(new Event('shinken:unauthorized'));
  }

  if (!resp.ok) {
    let detail = resp.statusText || `HTTP ${resp.status}`;
    let errors: ValidationIssue[] | undefined;
    let problem: ProblemDetails | undefined;
    try {
      const body = (await resp.json()) as Partial<ProblemDetails> & {
        error?: string;
        message?: string;
      };
      detail = body.detail || body.error || body.message || body.title || detail;
      if (Array.isArray(body.errors)) {
        errors = body.errors;
      }
      problem = {
        type: body.type,
        title: body.title,
        status: typeof body.status === 'number' ? body.status : resp.status,
        detail,
        code: body.code,
        request_id: body.request_id,
        errors,
      };
    } catch {
      // ignore non-JSON error body
    }
    throw new ApiError(resp.status, detail, errors, problem);
  }
  if (resp.status === 204) {
    return { data: undefined as T, response: resp };
  }
  return { data: (await resp.json()) as T, response: resp };
}

export async function apiRequest<T>(path: string, init: RequestInit = {}): Promise<T> {
  const { data } = await apiRequestWithResponse<T>(path, init);
  return data;
}

function buildQuery(entries: Record<string, string | number | boolean | undefined>): string {
  const qs = new URLSearchParams();
  for (const [key, value] of Object.entries(entries)) {
    if (value === undefined || value === '' || value === false) continue;
    qs.set(key, value === true ? '1' : String(value));
  }
  return qs.toString();
}

export const api = {
  login: (username: string, password: string) =>
    apiRequest<LoginResponse>('/api/v1/auth/login', {
      method: 'POST',
      body: JSON.stringify({ username, password }),
    }),
  logout: () =>
    apiRequest<CommandOkResponse>('/api/v1/auth/logout', {
      method: 'POST',
    }),
  oidcConfig: () => apiRequest<OIDCConfigResponse>('/api/v1/auth/oidc/config'),
  session: () =>
    apiRequest<{ authenticated: boolean; user: AuthUser | null }>('/api/v1/auth/session'),
  me: () => apiRequest<AuthUser>('/api/v1/auth/me'),
  createStreamTicket: () =>
    apiRequest<StreamTicketResponse>('/api/v1/stream/ticket', {
      method: 'POST',
    }),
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
    apiRequest<CommandOkResponse>(`/api/v1/users/${id}`, {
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
  hostsPage: (params: HostQueryParams = {}) => {
    const qs = buildQuery({
      q: params.q,
      state: params.state,
      realm: params.realm,
      hostgroup: params.hostgroup,
      problem: params.problem,
      unhandled: params.unhandled,
      sort: params.sort ?? 'impact',
      limit: params.limit ?? 100,
      cursor: params.cursor,
      envelope: 'true',
    });
    return apiRequest<PaginatedResponse<HostStatus>>(`/api/v1/hosts?${qs}`);
  },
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
  servicesPage: (params: ServiceQueryParams = {}) => {
    const qs = buildQuery({
      q: params.q,
      state: params.state,
      host: params.host,
      realm: params.realm,
      servicegroup: params.servicegroup,
      bp_only: params.bp_only,
      problem: params.problem,
      unhandled: params.unhandled,
      sort: params.sort ?? 'impact',
      limit: params.limit ?? 100,
      cursor: params.cursor,
      envelope: 'true',
    });
    return apiRequest<PaginatedResponse<ServiceStatus>>(`/api/v1/services?${qs}`);
  },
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
  problemsPage: (params: PaginationParams = {}) => {
    const qs = buildQuery({
      limit: params.limit ?? 100,
      cursor: params.cursor,
      envelope: 'true',
    });
    return apiRequest<PaginatedResponse<ProblemSummary>>(`/api/v1/problems?${qs}`);
  },
  perfdata: (host: string, service: string, metric: string, range: string) => {
    const qs = new URLSearchParams({ host, service, from: range, points: '180' });
    if (metric) qs.set('metric', metric);
    return apiRequest<{ metric: string; metrics: string[]; points: PerfdataPoint[] }>(
      `/api/v1/perfdata?${qs.toString()}`,
    );
  },
  history: (type: 'state' | 'notification' | 'audit', q = '', limit = 100, offset = 0) => {
    const qs = new URLSearchParams({ type, limit: String(limit) });
    if (offset > 0) qs.set('offset', String(offset));
    if (q) qs.set('q', q);
    return apiRequest<Array<StateHistoryEntry | NotificationLogEntry | AuditEntry>>(
      `/api/v1/history?${qs.toString()}`,
    );
  },
  historyPage: async (
    type: 'state' | 'notification' | 'audit',
    q = '',
    limit = 100,
    params: { cursor?: string; offset?: number } = {},
  ): Promise<{
    items: Array<StateHistoryEntry | NotificationLogEntry | AuditEntry>;
    next_cursor?: string;
    total?: number;
  }> => {
    const qs = new URLSearchParams({ type, limit: String(limit), envelope: 'true' });
    if (params.cursor) {
      qs.set('cursor', params.cursor);
    } else if (params.offset && params.offset > 0) {
      qs.set('offset', String(params.offset));
    }
    if (q) qs.set('q', q);
    const { data, response } = await apiRequestWithResponse<
      | Array<StateHistoryEntry | NotificationLogEntry | AuditEntry>
      | PaginatedResponse<StateHistoryEntry | NotificationLogEntry | AuditEntry>
    >(`/api/v1/history?${qs.toString()}`);
    const headerCursor = response.headers.get('X-Next-Cursor') || undefined;
    if (Array.isArray(data)) {
      return { items: data, next_cursor: headerCursor };
    }
    return {
      items: data.items ?? [],
      next_cursor: data.next_cursor || headerCursor,
      total: data.total,
    };
  },
  topology: () => apiRequest<TopologySnapshot>('/api/v1/topology'),
  impactGraph: (params: ImpactGraphParams = {}) => {
    const qs = buildQuery({
      root: params.root,
      radius: params.radius,
      max_nodes: params.max_nodes,
    });
    return apiRequest<ImpactGraphData>(`/api/v1/impact-graph${qs ? `?${qs}` : ''}`);
  },
  configObjects: () => apiRequest<ConfigObjectsResponse>('/api/v1/config'),
  getConfigContacts: () => apiRequest<string[]>('/api/v1/config/contacts'),
  validateConfig: (content: string, filename = 'sandbox.cfg') =>
    apiRequest<ValidationResult>('/api/v1/config/validate', {
      method: 'POST',
      body: JSON.stringify({ filename, content }),
    }),
  reloadConfig: () =>
    apiRequest<{ ok: boolean; config_hash?: string; message?: string }>('/api/v1/config/reload', {
      method: 'POST',
    }),
  livestatus: (query: string) =>
    apiRequest<LivestatusResult>('/api/v1/livestatus', {
      method: 'POST',
      body: JSON.stringify({ query }),
    }),
  forceCheck: (object_type: ObjectType, host_name: string, service_desc?: string) =>
    apiRequest<CommandOkResponse>('/api/v1/commands/force-check', {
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
    apiRequest<CommandOkResponse>('/api/v1/commands/acknowledge', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  removeAck: (object_type: ObjectType, host_name: string, service_desc?: string) =>
    apiRequest<CommandOkResponse>('/api/v1/commands/remove-ack', {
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
    apiRequest<CommandOkResponse>('/api/v1/commands/downtime', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  cancelDowntime: (id: string, host: string) =>
    apiRequest<CommandOkResponse>(
      `/api/v1/commands/downtime/${encodeURIComponent(id)}?host=${encodeURIComponent(host)}`,
      {
        method: 'DELETE',
      },
    ),
  addComment: (payload: {
    object_type: ObjectType;
    host_name: string;
    service_desc?: string;
    content: string;
    persistent: boolean;
  }) =>
    apiRequest<CommandOkResponse>('/api/v1/commands/comment', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  deleteComment: (id: string, host: string) =>
    apiRequest<CommandOkResponse>(
      `/api/v1/commands/comment/${encodeURIComponent(id)}?host=${encodeURIComponent(host)}`,
      {
        method: 'DELETE',
      },
    ),
  toggleFeature: (payload: {
    object_type: ObjectType;
    host_name: string;
    service_desc?: string;
    feature: 'checks' | 'notifications';
    enabled: boolean;
  }) =>
    apiRequest<CommandOkResponse>('/api/v1/commands/toggle', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  submitPassive: (payload: {
    host_name: string;
    service_desc?: string;
    exit_code: number;
    output: string;
    perfdata_raw?: string;
  }) =>
    apiRequest<CommandOkResponse>('/api/v1/passive', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  // v3: Contact Downtimes
  listContactDowntimes: () => apiRequest<ContactDowntime[]>('/api/v1/contact-downtimes'),
  scheduleContactDowntime: (payload: ScheduleContactDowntimeRequest) =>
    apiRequest<CommandOkResponse>('/api/v1/commands/contact-downtime', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  cancelContactDowntime: (id: string) =>
    apiRequest<CommandOkResponse>(`/api/v1/commands/contact-downtime/${encodeURIComponent(id)}`, {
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
  deleteConfigFile: (path: string, expectedSha256?: string) => {
    const qs = new URLSearchParams({ path });
    if (expectedSha256) qs.set('expected_sha256', expectedSha256);
    return apiRequest<CommandOkResponse>(`/api/v1/config/file?${qs.toString()}`, {
      method: 'DELETE',
    });
  },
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
