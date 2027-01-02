// SPDX-License-Identifier: AGPL-3.0-or-later

import { z } from 'zod';
import { formatMessage, show, type DisplayText, type Phrase } from '../i18n/i18n';
import { assertNever } from '../utils/assertNever';
import { countCsvDataRows } from '../utils/csvRows';
import {
  AcknowledgementListSchema,
  AlertSummaryReportSchema,
  AuditEntrySchema,
  AuthUserListSchema,
  AuthUserSchema,
  AvailabilityReportSchema,
  BulkCommandResponseSchema,
  CheckInspectResponseSchema,
  CheckTestResponseSchema,
  CommandOkResponseSchema,
  CommentListSchema,
  ConfigFileEntrySchema,
  ConfigFilesResponseSchema,
  ConfigFilterValuesSchema,
  ConfigObjectsResponseSchema,
  ConfigRevisionListSchema,
  ContactDowntimeListSchema,
  DiscoveryRunListSchema,
  DiscoveryRunSchema,
  DowntimeListSchema,
  GroupDowntimeResponseSchema,
  HistogramReportSchema,
  HostDetailResponseSchema,
  HostStatusListSchema,
  ImpactGraphDataSchema,
  InstallPackResponseSchema,
  LivestatusResultSchema,
  LoginResponseSchema,
  MigrateConfigResponseSchema,
  NotificationLogEntrySchema,
  NotificationSimulationResultSchema,
  NotificationTestResponseSchema,
  OIDCConfigResponseSchema,
  OverviewStatsSchema,
  PackManifestListSchema,
  PaginatedHostsResponseSchema,
  PaginatedServicesResponseSchema,
  PerfdataResponseSchema,
  RawCommandResponseSchema,
  RecurringDowntimeListSchema,
  RecurringDowntimePreviewResponseSchema,
  RecurringDowntimeSchema,
  ReloadResponseSchema,
  ResyncDaemonResponseSchema,
  RetentionStatsSchema,
  RollbackRevisionResponseSchema,
  SaveConfigFileResponseSchema,
  ServiceDetailResponseSchema,
  ServiceStatusListSchema,
  SessionResponseSchema,
  StateHistoryEntrySchema,
  StreamTicketResponseSchema,
  StringArraySchema,
  TopologySnapshotSchema,
  ValidationResultSchema,
  createKeysetPaginatedResponseSchema,
  parseProblemDetails,
} from './schemas';
import type {
  Acknowledgement,
  AlertSummaryReport,
  AuthUser,
  AvailabilityReport,
  BulkCommandRequest,
  BulkCommandResponse,
  CheckInspectRequest,
  CheckInspectResponse,
  CheckTestRequest,
  CheckTestResponse,
  CommandOkResponse,
  Comment,
  ConfigFileEntry,
  ConfigFilesResponse,
  ConfigFilterValues,
  ConfigObjectsResponse,
  ConfigRevision,
  ContactDowntime,
  CreateUserRequest,
  CsvExportResult,
  DiscoveryRun,
  DiscoveryScanRequest,
  Downtime,
  GroupDowntimeRequest,
  GroupDowntimeResponse,
  HistogramReport,
  HistoryEntry,
  HostDetailResponse,
  HostStatus,
  ImpactGraphData,
  InstallPackRequest,
  InstallPackResponse,
  LivestatusResult,
  LoginResponse,
  MigrateConfigRequest,
  MigrateConfigResponse,
  NotificationSimulateRequest,
  NotificationSimulationResult,
  NotificationTestRequest,
  NotificationTestResponse,
  OIDCConfigResponse,
  ObjectType,
  OverviewStats,
  PackManifest,
  PaginatedResponse,
  PassiveCheckRequest,
  PerfdataResponse,
  ProblemDetails,
  RawCommandResponse,
  RecurringDowntime,
  RecurringDowntimePreviewRequest,
  RecurringDowntimePreviewResponse,
  RecurringDowntimeRequest,
  ReloadResponse,
  ResyncDaemonResponse,
  RetentionPruneRequest,
  RetentionStats,
  RollbackRevisionResponse,
  SaveConfigFileRequest,
  SaveConfigFileResponse,
  ScheduleContactDowntimeRequest,
  ServiceDetailResponse,
  ServiceStatus,
  SessionResponse,
  StateTypeFilter,
  StreamTicketResponse,
  TopologySnapshot,
  UpdateUserRequest,
  ValidationIssue,
  ValidationResult,
} from './types';
import { requestTimeout } from './requestTimeout';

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

/** No answer came in time. Said by the console, not by the API: hence translated. */
export class RequestTimeoutError extends ApiError {
  readonly phrase: Phrase;

  constructor(reason: Phrase) {
    const detail = formatMessage(reason.message, reason.vars);
    super(0, detail, undefined, { status: 0, detail, code: 'request_timeout' });
    this.name = 'RequestTimeoutError';
    this.phrase = reason;
  }
}

export class ResponseValidationError extends ApiError {
  readonly issues: readonly z.core.$ZodIssue[];

  constructor(path: string, status: number, issues: readonly z.core.$ZodIssue[]) {
    const summary = issues
      .slice(0, 3)
      .map((issue) => `${issue.path.length > 0 ? issue.path.join('.') : '<root>'}: ${issue.message}`)
      .join('; ');
    const detail = `Invalid API response from ${path}: ${summary || 'schema validation failed'}`;
    super(status, detail, undefined, {
      status,
      detail,
      code: 'invalid_response_payload',
    });
    this.name = 'ResponseValidationError';
    this.issues = issues;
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
}

export interface HostQueryParams {
  q?: string;
  state?: string;
  realm?: string;
  hostgroup?: string;
  problem?: boolean;
  unhandled?: boolean;
  flapping?: boolean;
  in_downtime?: boolean;
  acknowledged?: boolean;
  state_type?: StateTypeFilter;
  checks_disabled?: boolean;
  notifications_disabled?: boolean;
  sort?: string;
  limit?: number;
  cursor?: string;
}

export interface ServiceQueryParams {
  q?: string;
  state?: string;
  host?: string;
  realm?: string;
  hostgroup?: string;
  servicegroup?: string;
  bp_only?: boolean;
  problem?: boolean;
  unhandled?: boolean;
  flapping?: boolean;
  in_downtime?: boolean;
  acknowledged?: boolean;
  state_type?: StateTypeFilter;
  checks_disabled?: boolean;
  notifications_disabled?: boolean;
  sort?: string;
  limit?: number;
  cursor?: string;
}

export type HostExportParams = Omit<HostQueryParams, 'limit' | 'cursor'>;
export type ServiceExportParams = Omit<ServiceQueryParams, 'limit' | 'cursor'>;

export interface PaginationParams {
  limit?: number;
  cursor?: string;
}

export interface ImpactGraphParams {
  root?: string;
  radius?: number;
  max_nodes?: number;
  realm?: string;
  problems_only?: boolean;
}

/** What a caller decides of its request, including optional caller-driven cancellation. */
type RequestOptions = Omit<RequestInit, 'signal'> & { signal?: AbortSignal };

function createRequestAbortError(): Error {
  const err = new Error('Request aborted');
  err.name = 'AbortError';
  return err;
}

/** Sends a request, and reads its answer within the time it is given. */
async function performFetch<T>(
  path: string,
  init: RequestOptions,
  read: (resp: Response) => T | Promise<T>,
): Promise<T> {
  const { signal: externalSignal, ...fetchInit } = init;
  if (externalSignal?.aborted) {
    throw createRequestAbortError();
  }
  const timeout = requestTimeout(path, fetchInit.method);
  const controller = new AbortController();
  const onExternalAbort = () => controller.abort();
  externalSignal?.addEventListener('abort', onExternalAbort, { once: true });
  const timer = setTimeout(() => controller.abort(), timeout.ms);
  try {
    return await read(await fetchChecked(path, { ...fetchInit, signal: controller.signal }));
  } catch (err) {
    if (externalSignal?.aborted) {
      throw createRequestAbortError();
    }
    if (controller.signal.aborted) {
      throw new RequestTimeoutError(timeout.message);
    }
    throw err;
  } finally {
    clearTimeout(timer);
    externalSignal?.removeEventListener('abort', onExternalAbort);
  }
}

async function fetchChecked(path: string, init: RequestInit): Promise<Response> {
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
    !path.includes('/auth/me') &&
    !path.includes('/stream/ticket')
  ) {
    clearSession();
    window.dispatchEvent(new Event('fushinban:unauthorized'));
  }

  if (!resp.ok) {
    const fallbackDetail = resp.statusText || `HTTP ${resp.status}`;
    let detail = fallbackDetail;
    let errors: ValidationIssue[] | undefined;
    let problem: ProblemDetails | undefined;
    try {
      const rawError: unknown = await resp.json();
      const parsed = parseProblemDetails(rawError, resp.status, fallbackDetail);
      detail = parsed.detail;
      errors = parsed.errors;
      problem = parsed.problem;
    } catch {
      // ignore non-JSON error body
    }
    throw new ApiError(resp.status, detail, errors, problem);
  }

  return resp;
}

async function parseJsonBody(resp: Response, path: string): Promise<unknown> {
  try {
    const raw: unknown = await resp.json();
    return raw;
  } catch {
    const detail = `Invalid JSON response from ${path}`;
    throw new ApiError(resp.status, detail, undefined, {
      status: resp.status,
      detail,
      code: 'invalid_json_response',
    });
  }
}

/** What went wrong, to keep in a state and `show` where it is displayed. */
export function errorText(err: unknown, fallback: DisplayText): DisplayText {
  if (err instanceof RequestTimeoutError) return err.phrase;
  return err instanceof Error && err.message ? err.message : fallback;
}

/** What went wrong, to display at once. */
export function getErrorMessage(err: unknown, fallback: string): string {
  return show(errorText(err, fallback));
}

export async function requestVoid(path: string, init: RequestOptions = {}): Promise<void> {
  await performFetch(path, init, () => undefined);
}

export async function requestJson<T>(path: string, init: RequestOptions = {}): Promise<T> {
  return performFetch(path, init, async (resp) =>
    resp.status === 204 ? (undefined as T) : ((await parseJsonBody(resp, path)) as T),
  );
}

async function requestValidatedWithResponse<T>(
  path: string,
  schema: z.ZodType<T>,
  init: RequestOptions = {},
): Promise<{ data: T; response: Response }> {
  return performFetch(path, init, async (response) => {
    const raw: unknown =
      response.status === 204 ? undefined : await parseJsonBody(response, path);
    const parsed = schema.safeParse(raw);
    if (!parsed.success) {
      throw new ResponseValidationError(path, response.status, parsed.error.issues);
    }
    return { data: parsed.data, response };
  });
}

export async function requestValidated<T>(
  path: string,
  schema: z.ZodType<T>,
  init: RequestOptions = {},
): Promise<T> {
  const { data } = await requestValidatedWithResponse(path, schema, init);
  return data;
}

export async function apiRequest<T = unknown>(
  path: string,
  init: RequestOptions = {},
  schema?: z.ZodType<T>,
): Promise<T> {
  if (schema !== undefined) {
    return requestValidated(path, schema, init);
  }
  return requestJson<T>(path, init);
}

export function buildQuery(
  entries: Record<string, string | number | boolean | undefined>,
): string {
  const qs = new URLSearchParams();
  for (const [key, value] of Object.entries(entries)) {
    if (value === undefined || value === '' || value === false) continue;
    qs.set(key, value === true ? '1' : String(value));
  }
  return qs.toString();
}

function optionalBoolParam(value: boolean | undefined): string | undefined {
  return value === undefined ? undefined : String(value);
}

function hostFilterQueryEntries(params: HostExportParams) {
  return {
    q: params.q,
    state: params.state,
    realm: params.realm,
    hostgroup: params.hostgroup,
    problem: params.problem,
    unhandled: params.unhandled,
    flapping: optionalBoolParam(params.flapping),
    in_downtime: optionalBoolParam(params.in_downtime),
    acknowledged: optionalBoolParam(params.acknowledged),
    state_type: params.state_type,
    checks_disabled: optionalBoolParam(params.checks_disabled),
    notifications_disabled: optionalBoolParam(params.notifications_disabled),
    sort: params.sort,
  };
}

function serviceFilterQueryEntries(params: ServiceExportParams) {
  return {
    q: params.q,
    state: params.state,
    host: params.host,
    realm: params.realm,
    hostgroup: params.hostgroup,
    servicegroup: params.servicegroup,
    bp_only: params.bp_only,
    problem: params.problem,
    unhandled: params.unhandled,
    flapping: optionalBoolParam(params.flapping),
    in_downtime: optionalBoolParam(params.in_downtime),
    acknowledged: optionalBoolParam(params.acknowledged),
    state_type: params.state_type,
    checks_disabled: optionalBoolParam(params.checks_disabled),
    notifications_disabled: optionalBoolParam(params.notifications_disabled),
    sort: params.sort,
  };
}

async function requestCsvExport(path: string, signal?: AbortSignal): Promise<CsvExportResult> {
  return performFetch(
    path,
    {
      headers: { Accept: 'text/csv' },
      ...(signal ? { signal } : {}),
    },
    async (resp) => {
      const text = await resp.text();
      const contentType = resp.headers.get('Content-Type') ?? 'text/csv; charset=utf-8';
      return {
        blob: new Blob([text], { type: contentType }),
        truncated: resp.headers.get('X-Export-Truncated')?.toLowerCase() === 'true',
        rowCount: countCsvDataRows(text),
      };
    },
  );
}

function historyEntrySchemaFor(type: 'state' | 'notification' | 'audit'): z.ZodType<HistoryEntry> {
  switch (type) {
    case 'state':
      return StateHistoryEntrySchema;
    case 'notification':
      return NotificationLogEntrySchema;
    case 'audit':
      return AuditEntrySchema;
    default:
      return assertNever(type, 'history type');
  }
}

export const api = {
  login: (username: string, password: string): Promise<LoginResponse> =>
    requestValidated('/api/v1/auth/login', LoginResponseSchema, {
      method: 'POST',
      body: JSON.stringify({ username, password }),
    }),
  logout: (): Promise<CommandOkResponse> =>
    requestValidated('/api/v1/auth/logout', CommandOkResponseSchema, {
      method: 'POST',
    }),
  oidcConfig: (): Promise<OIDCConfigResponse> =>
    requestValidated('/api/v1/auth/oidc/config', OIDCConfigResponseSchema),
  session: (): Promise<SessionResponse> =>
    requestValidated('/api/v1/auth/session', SessionResponseSchema),
  me: (): Promise<AuthUser> => requestValidated('/api/v1/auth/me', AuthUserSchema),
  createStreamTicket: (): Promise<StreamTicketResponse> =>
    requestValidated('/api/v1/stream/ticket', StreamTicketResponseSchema, {
      method: 'POST',
    }),
  listUsers: (): Promise<AuthUser[]> => requestValidated('/api/v1/users', AuthUserListSchema),
  createUser: (payload: CreateUserRequest): Promise<AuthUser> =>
    requestValidated('/api/v1/users', AuthUserSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  updateUser: (id: number, payload: UpdateUserRequest): Promise<AuthUser> =>
    requestValidated(`/api/v1/users/${id}`, AuthUserSchema, {
      method: 'PUT',
      body: JSON.stringify(payload),
    }),
  deleteUser: (id: number): Promise<CommandOkResponse> =>
    requestValidated(`/api/v1/users/${id}`, CommandOkResponseSchema, {
      method: 'DELETE',
    }),
  runDiscovery: (payload: DiscoveryScanRequest): Promise<DiscoveryRun> =>
    requestValidated('/api/v1/discovery/scan', DiscoveryRunSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  listDiscoveryRuns: (): Promise<DiscoveryRun[]> =>
    requestValidated('/api/v1/discovery/runs', DiscoveryRunListSchema),
  overview: (): Promise<OverviewStats> =>
    requestValidated('/api/v1/overview', OverviewStatsSchema),
  hosts: (params = ''): Promise<HostStatus[]> =>
    requestValidated(`/api/v1/hosts${params ? `?${params}` : ''}`, HostStatusListSchema),
  hostsPage: (
    params: HostQueryParams = {},
    options?: { readonly signal?: AbortSignal },
  ): Promise<PaginatedResponse<HostStatus>> => {
    const qs = buildQuery({
      ...hostFilterQueryEntries(params),
      sort: params.sort ?? 'impact',
      limit: params.limit ?? 100,
      cursor: params.cursor,
      envelope: 'true',
    });
    return requestValidated(
      `/api/v1/hosts?${qs}`,
      PaginatedHostsResponseSchema,
      options?.signal ? { signal: options.signal } : {},
    );
  },
  exportHostsCSV: (
    params: HostExportParams = {},
    signal?: AbortSignal,
  ): Promise<CsvExportResult> => {
    const qs = buildQuery(hostFilterQueryEntries(params));
    return requestCsvExport(`/api/v1/hosts/export.csv${qs ? `?${qs}` : ''}`, signal);
  },
  hostDetail: (name: string): Promise<HostDetailResponse> =>
    requestValidated(`/api/v1/hosts/${encodeURIComponent(name)}`, HostDetailResponseSchema),
  services: (params = ''): Promise<ServiceStatus[]> =>
    requestValidated(`/api/v1/services${params ? `?${params}` : ''}`, ServiceStatusListSchema),
  servicesPage: (
    params: ServiceQueryParams = {},
    options?: { readonly signal?: AbortSignal },
  ): Promise<PaginatedResponse<ServiceStatus>> => {
    const qs = buildQuery({
      ...serviceFilterQueryEntries(params),
      sort: params.sort ?? 'impact',
      limit: params.limit ?? 100,
      cursor: params.cursor,
      envelope: 'true',
    });
    return requestValidated(
      `/api/v1/services?${qs}`,
      PaginatedServicesResponseSchema,
      options?.signal ? { signal: options.signal } : {},
    );
  },
  exportServicesCSV: (
    params: ServiceExportParams = {},
    signal?: AbortSignal,
  ): Promise<CsvExportResult> => {
    const qs = buildQuery(serviceFilterQueryEntries(params));
    return requestCsvExport(`/api/v1/services/export.csv${qs ? `?${qs}` : ''}`, signal);
  },
  serviceDetail: (host: string, desc: string): Promise<ServiceDetailResponse> =>
    requestValidated(
      `/api/v1/services/${encodeURIComponent(host)}/${encodeURIComponent(desc)}`,
      ServiceDetailResponseSchema,
    ),
  perfdata: (
    host: string,
    service: string,
    metric: string,
    range: string,
    to?: string,
  ): Promise<PerfdataResponse> => {
    const qs = new URLSearchParams({ host, service, from: range, points: '180' });
    if (to) qs.set('to', to);
    if (metric) qs.set('metric', metric);
    return requestValidated(`/api/v1/perfdata?${qs.toString()}`, PerfdataResponseSchema);
  },
  history: (
    type: 'state' | 'notification' | 'audit',
    q = '',
    limit = 100,
    offset = 0,
  ): Promise<HistoryEntry[]> => {
    const qs = new URLSearchParams({ type, limit: String(limit) });
    if (offset > 0) qs.set('offset', String(offset));
    if (q) qs.set('q', q);
    return requestValidated(
      `/api/v1/history?${qs.toString()}`,
      z.array(historyEntrySchemaFor(type)),
    );
  },
  historyPage: async (
    type: 'state' | 'notification' | 'audit',
    q = '',
    limit = 100,
    params: {
      cursor?: string;
      offset?: number;
      host?: string;
      service?: string;
      state?: string;
      state_type?: string;
      from?: string;
      to?: string;
    } = {},
  ): Promise<{
    items: HistoryEntry[];
    next_cursor?: string;
    total?: number;
  }> => {
    const qs = new URLSearchParams({ type, limit: String(limit), envelope: 'true' });
    if (params.cursor) {
      qs.set('cursor', params.cursor);
    } else if (params.offset !== undefined && params.offset > 0) {
      qs.set('offset', String(params.offset));
    }
    if (q) qs.set('q', q);
    if (params.host) qs.set('host', params.host);
    if (params.service) qs.set('service', params.service);
    if (params.state) qs.set('state', params.state);
    if (params.state_type) qs.set('state_type', params.state_type);
    if (params.from) qs.set('from', params.from);
    if (params.to) qs.set('to', params.to);

    const itemSchema = historyEntrySchemaFor(type);
    const responseSchema = z.union([
      z.array(itemSchema),
      createKeysetPaginatedResponseSchema(itemSchema),
    ]);
    const { data, response } = await requestValidatedWithResponse(
      `/api/v1/history?${qs.toString()}`,
      responseSchema,
    );
    const rawHeaderCursor = response.headers.get('X-Next-Cursor');
    const headerCursor = rawHeaderCursor ? rawHeaderCursor : undefined;
    if (Array.isArray(data)) {
      return { items: data, next_cursor: headerCursor };
    }
    return {
      items: data.items,
      next_cursor: data.next_cursor || headerCursor,
      total: data.total,
    };
  },
  topology: (): Promise<TopologySnapshot> =>
    requestValidated('/api/v1/topology', TopologySnapshotSchema),
  resyncDaemon: (name: string): Promise<ResyncDaemonResponse> =>
    requestValidated(
      `/api/v1/topology/daemons/${encodeURIComponent(name)}/resync`,
      ResyncDaemonResponseSchema,
      { method: 'POST' },
    ),
  simulateNotifications: (
    payload: NotificationSimulateRequest,
  ): Promise<NotificationSimulationResult> =>
    requestValidated('/api/v1/notifications/simulate', NotificationSimulationResultSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  testNotification: (payload: NotificationTestRequest): Promise<NotificationTestResponse> =>
    requestValidated('/api/v1/admin/notifications/test', NotificationTestResponseSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  inspectCheck: (payload: CheckInspectRequest): Promise<CheckInspectResponse> =>
    requestValidated('/api/v1/checks/inspect', CheckInspectResponseSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  testCheck: (payload: CheckTestRequest): Promise<CheckTestResponse> =>
    requestValidated('/api/v1/admin/checks/test', CheckTestResponseSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  impactGraph: (params: ImpactGraphParams = {}): Promise<ImpactGraphData> => {
    const qs = buildQuery({
      root: params.root,
      radius: params.radius,
      max_nodes: params.max_nodes,
      realm: params.realm,
      problems_only: params.problems_only,
    });
    return requestValidated(
      `/api/v1/impact-graph${qs ? `?${qs}` : ''}`,
      ImpactGraphDataSchema,
    );
  },
  configObjects: (): Promise<ConfigObjectsResponse> =>
    requestValidated('/api/v1/config', ConfigObjectsResponseSchema),
  getConfigContacts: (): Promise<string[]> =>
    requestValidated('/api/v1/config/contacts', StringArraySchema),
  getFilterValues: (): Promise<ConfigFilterValues> =>
    requestValidated('/api/v1/config/filter-values', ConfigFilterValuesSchema),
  validateConfig: (
    content: string,
    filename = 'sandbox.cfg',
    overlay = false,
  ): Promise<ValidationResult> =>
    requestValidated('/api/v1/config/validate', ValidationResultSchema, {
      method: 'POST',
      body: JSON.stringify(overlay ? { filename, content, overlay: true } : { filename, content }),
    }),
  reloadConfig: (): Promise<ReloadResponse> =>
    requestValidated('/api/v1/config/reload', ReloadResponseSchema, {
      method: 'POST',
    }),
  livestatus: (query: string): Promise<LivestatusResult> =>
    requestValidated('/api/v1/livestatus', LivestatusResultSchema, {
      method: 'POST',
      body: JSON.stringify({ query }),
    }),
  forceCheck: (
    object_type: ObjectType,
    host_name: string,
    service_desc?: string,
  ): Promise<CommandOkResponse> =>
    requestValidated('/api/v1/commands/force-check', CommandOkResponseSchema, {
      method: 'POST',
      body: JSON.stringify({ object_type, host_name, service_desc }),
    }),
  bulkCommand: (req: BulkCommandRequest): Promise<BulkCommandResponse> =>
    requestValidated('/api/v1/commands/bulk', BulkCommandResponseSchema, {
      method: 'POST',
      body: JSON.stringify(req),
    }),
  acknowledge: (payload: {
    object_type: ObjectType;
    host_name: string;
    service_desc?: string;
    comment: string;
    sticky: boolean;
    persistent: boolean;
    notify: boolean;
    expire_time?: string;
  }): Promise<CommandOkResponse> =>
    requestValidated('/api/v1/commands/acknowledge', CommandOkResponseSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  removeAck: (
    object_type: ObjectType,
    host_name: string,
    service_desc?: string,
  ): Promise<CommandOkResponse> =>
    requestValidated('/api/v1/commands/remove-ack', CommandOkResponseSchema, {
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
  }): Promise<CommandOkResponse> =>
    requestValidated('/api/v1/commands/downtime', CommandOkResponseSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  scheduleGroupDowntime: (payload: GroupDowntimeRequest): Promise<GroupDowntimeResponse> =>
    requestValidated('/api/v1/downtimes/group', GroupDowntimeResponseSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  listRecurringDowntimes: (): Promise<RecurringDowntime[]> =>
    requestValidated('/api/v1/recurring-downtimes', RecurringDowntimeListSchema),
  createRecurringDowntime: (payload: RecurringDowntimeRequest): Promise<RecurringDowntime> =>
    requestValidated('/api/v1/recurring-downtimes', RecurringDowntimeSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  updateRecurringDowntime: (
    id: string,
    payload: RecurringDowntimeRequest,
  ): Promise<RecurringDowntime> =>
    requestValidated(
      `/api/v1/recurring-downtimes/${encodeURIComponent(id)}`,
      RecurringDowntimeSchema,
      {
        method: 'PUT',
        body: JSON.stringify(payload),
      },
    ),
  deleteRecurringDowntime: (id: string): Promise<void> =>
    requestVoid(`/api/v1/recurring-downtimes/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),
  previewRecurringDowntime: (
    payload: RecurringDowntimePreviewRequest,
    options?: { readonly signal?: AbortSignal },
  ): Promise<RecurringDowntimePreviewResponse> =>
    requestValidated(
      '/api/v1/recurring-downtimes/preview',
      RecurringDowntimePreviewResponseSchema,
      {
        method: 'POST',
        body: JSON.stringify(payload),
        ...(options?.signal ? { signal: options.signal } : {}),
      },
    ),
  cancelDowntime: (id: string, host: string): Promise<CommandOkResponse> =>
    requestValidated(
      `/api/v1/commands/downtime/${encodeURIComponent(id)}?host=${encodeURIComponent(host)}`,
      CommandOkResponseSchema,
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
  }): Promise<CommandOkResponse> =>
    requestValidated('/api/v1/commands/comment', CommandOkResponseSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  deleteComment: (id: string, host: string): Promise<CommandOkResponse> =>
    requestValidated(
      `/api/v1/commands/comment/${encodeURIComponent(id)}?host=${encodeURIComponent(host)}`,
      CommandOkResponseSchema,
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
  }): Promise<CommandOkResponse> =>
    requestValidated('/api/v1/commands/toggle', CommandOkResponseSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  submitPassive: (payload: PassiveCheckRequest): Promise<CommandOkResponse> =>
    requestValidated('/api/v1/passive', CommandOkResponseSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  // v3: Contact Downtimes
  listContactDowntimes: (): Promise<ContactDowntime[]> =>
    requestValidated('/api/v1/contact-downtimes', ContactDowntimeListSchema),
  scheduleContactDowntime: (payload: ScheduleContactDowntimeRequest): Promise<CommandOkResponse> =>
    requestValidated('/api/v1/commands/contact-downtime', CommandOkResponseSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  cancelContactDowntime: (id: string): Promise<CommandOkResponse> =>
    requestValidated(
      `/api/v1/commands/contact-downtime/${encodeURIComponent(id)}`,
      CommandOkResponseSchema,
      {
        method: 'DELETE',
      },
    ),
  // v3: Raw Nagios/Shinken External Command Pipe
  sendRawCommand: (command: string): Promise<RawCommandResponse> =>
    requestValidated('/api/v1/commands/raw', RawCommandResponseSchema, {
      method: 'POST',
      body: JSON.stringify({ command }),
    }),
  // v3: Config File Editor & Revision Rollback
  listConfigFiles: (): Promise<ConfigFilesResponse> =>
    requestValidated('/api/v1/config/files', ConfigFilesResponseSchema),
  getConfigFile: (path: string): Promise<ConfigFileEntry> =>
    requestValidated(
      `/api/v1/config/file?path=${encodeURIComponent(path)}`,
      ConfigFileEntrySchema,
    ),
  saveConfigFile: (payload: SaveConfigFileRequest): Promise<SaveConfigFileResponse> =>
    requestValidated('/api/v1/config/file', SaveConfigFileResponseSchema, {
      method: 'PUT',
      body: JSON.stringify(payload),
    }),
  deleteConfigFile: (path: string, expectedSha256?: string): Promise<CommandOkResponse> => {
    const qs = new URLSearchParams({ path });
    if (expectedSha256) qs.set('expected_sha256', expectedSha256);
    return requestValidated(`/api/v1/config/file?${qs.toString()}`, CommandOkResponseSchema, {
      method: 'DELETE',
    });
  },
  listConfigRevisions: (path?: string): Promise<ConfigRevision[]> =>
    requestValidated(
      `/api/v1/config/revisions${path ? `?path=${encodeURIComponent(path)}` : ''}`,
      ConfigRevisionListSchema,
    ),
  rollbackConfigRevision: (id: number): Promise<RollbackRevisionResponse> =>
    requestValidated(`/api/v1/config/revisions/${id}/rollback`, RollbackRevisionResponseSchema, {
      method: 'POST',
    }),
  migrateConfig: (
    payload: MigrateConfigRequest,
    options?: { ifMatch?: string },
  ): Promise<MigrateConfigResponse> => {
    const init: RequestOptions = {
      method: 'POST',
      body: JSON.stringify(payload),
    };
    if (options?.ifMatch) {
      init.headers = { 'If-Match': options.ifMatch };
    }
    return requestValidated('/api/v1/config/migrate', MigrateConfigResponseSchema, init);
  },
  // v3: Monitoring Packs
  listPacks: (): Promise<PackManifest[]> =>
    requestValidated('/api/v1/packs', PackManifestListSchema),
  installPack: (
    name: string,
    payload?: InstallPackRequest,
    options?: { ifMatch?: string },
  ): Promise<InstallPackResponse> => {
    const init: RequestOptions = { method: 'POST' };
    if (payload !== undefined) {
      init.body = JSON.stringify(payload);
    }
    if (options?.ifMatch) {
      init.headers = { 'If-Match': options.ifMatch };
    }
    return requestValidated(
      `/api/v1/packs/${encodeURIComponent(name)}/install`,
      InstallPackResponseSchema,
      init,
    );
  },
  // v3: PostgreSQL Retention & Maintenance
  maintenanceStats: (): Promise<RetentionStats> =>
    requestValidated('/api/v1/admin/maintenance/stats', RetentionStatsSchema),
  runMaintenancePrune: (payload?: RetentionPruneRequest): Promise<RetentionStats> =>
    requestValidated('/api/v1/admin/maintenance/prune', RetentionStatsSchema, {
      method: 'POST',
      body: JSON.stringify(payload ?? {}),
    }),
  // Downtimes, comments, acknowledgements, and reports
  listDowntimes: (params: { host?: string; service?: string; active?: boolean } = {}): Promise<Downtime[]> => {
    const qs = buildQuery({ host: params.host, service: params.service, active: params.active });
    return requestValidated(`/api/v1/downtimes${qs ? `?${qs}` : ''}`, DowntimeListSchema);
  },
  listComments: (params: { host?: string; service?: string } = {}): Promise<Comment[]> => {
    const qs = buildQuery({ host: params.host, service: params.service });
    return requestValidated(`/api/v1/comments${qs ? `?${qs}` : ''}`, CommentListSchema);
  },
  listAcknowledgements: (params: { host?: string; service?: string; active?: boolean } = {}): Promise<Acknowledgement[]> => {
    const qs = new URLSearchParams();
    if (params.host) qs.set('host', params.host);
    if (params.service) qs.set('service', params.service);
    if (params.active !== undefined) qs.set('active', String(params.active));
    const s = qs.toString();
    return requestValidated(`/api/v1/acknowledgements${s ? `?${s}` : ''}`, AcknowledgementListSchema);
  },
  availabilityReport: (params: { from?: string; to?: string; host?: string; service?: string; include_soft?: boolean } = {}): Promise<AvailabilityReport> => {
    const qs = buildQuery({
      from: params.from,
      to: params.to,
      host: params.host,
      service: params.service,
      include_soft: params.include_soft,
    });
    return requestValidated(`/api/v1/reports/availability${qs ? `?${qs}` : ''}`, AvailabilityReportSchema);
  },
  alertSummaryReport: (params: { from?: string; to?: string; limit?: number } = {}): Promise<AlertSummaryReport> => {
    const qs = buildQuery({ from: params.from, to: params.to, limit: params.limit });
    return requestValidated(`/api/v1/reports/summary${qs ? `?${qs}` : ''}`, AlertSummaryReportSchema);
  },
  histogramReport: (params: { from?: string; to?: string; bucket?: 'hour' | 'day' } = {}): Promise<HistogramReport> => {
    const qs = buildQuery({ from: params.from, to: params.to, bucket: params.bucket });
    return requestValidated(`/api/v1/reports/histogram${qs ? `?${qs}` : ''}`, HistogramReportSchema);
  },
};
