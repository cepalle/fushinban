// SPDX-License-Identifier: AGPL-3.0-or-later

import { z } from 'zod';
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
  DaemonInfo,
  DiscoveryHostResult,
  DiscoveryRun,
  Downtime,
  HistoryEntry,
  HostDetailResponse,
  HostStatus,
  ImpactGraphData,
  ImpactGraphEdge,
  ImpactGraphNode,
  InstallPackResponse,
  LivestatusResult,
  LoginResponse,
  MigrateConfigResponse,
  MigratedFile,
  MigrationItem,
  MigrationReport,
  NotificationLogEntry,
  OIDCConfigResponse,
  OverviewStats,
  PackManifest,
  PaginatedHistoryResponse,
  PaginatedResponse,
  PerfMetric,
  PerfdataPoint,
  PerfdataResponse,
  ProblemDetails,
  ProblemSummary,
  RawCommandResponse,
  ReloadResponse,
  RetentionStats,
  RollbackRevisionResponse,
  SaveConfigFileResponse,
  ServiceDetailResponse,
  ServiceStatus,
  SessionResponse,
  StateHistoryEntry,
  StreamEvent,
  StreamTicketResponse,
  TopologySnapshot,
  ValidationIssue,
  ValidationResult,
} from './types';

// --- Primitives & Enums ---

export const ObjectTypeSchema = z.enum(['host', 'service']);
export const UserRoleSchema = z.enum(['admin', 'operator', 'viewer']);
export const HostStateSchema = z.union([z.literal(0), z.literal(1), z.literal(2), z.literal(3)]);
export const ServiceStateSchema = z.union([
  z.literal(0),
  z.literal(1),
  z.literal(2),
  z.literal(3),
  z.literal(4),
]);
export const StateTypeSchema = z.union([z.literal(0), z.literal(1)]);
export const DaemonRoleSchema = z.enum([
  'arbiter',
  'scheduler',
  'poller',
  'reactionner',
  'broker',
  'receiver',
]);
export const ImpactGraphEdgeKindSchema = z.enum([
  'parent',
  'host_service',
  'host_dependency',
  'service_dependency',
  'bp_rule',
]);
export const MigrationSeveritySchema = z.enum(['converted', 'mapped', 'warning', 'dropped']);

// --- RFC 7807 Problem Details & Validation ---

export const ValidationIssueSchema = z.looseObject({
  severity: z.enum(['error', 'warning']).optional(),
  object: z.string().optional(),
  file: z.string().optional(),
  line: z.number().optional(),
  message: z.string(),
});

export const ProblemDetailsSchema = z.looseObject({
  type: z.string().optional(),
  title: z.string().optional(),
  status: z.number(),
  detail: z.string(),
  code: z.string().optional(),
  request_id: z.string().optional(),
  errors: z.array(ValidationIssueSchema).optional(),
});

/**
 * Tolerant RFC 7807 + legacy JSON error parser used by the HTTP error path so
 * non-conforming optional fields never discard the server's primary error message.
 */
const TolerantErrorBodySchema = z.looseObject({
  type: z.string().optional().catch(undefined),
  title: z.string().optional().catch(undefined),
  status: z.number().optional().catch(undefined),
  detail: z.string().optional().catch(undefined),
  error: z.string().optional().catch(undefined),
  message: z.string().optional().catch(undefined),
  code: z.string().optional().catch(undefined),
  request_id: z.string().optional().catch(undefined),
  errors: z.array(ValidationIssueSchema).optional().catch(undefined),
});

export function parseProblemDetails(
  raw: unknown,
  fallbackStatus: number,
  fallbackDetail: string,
): { detail: string; errors?: ValidationIssue[]; problem?: ProblemDetails } {
  const parsed = TolerantErrorBodySchema.safeParse(raw);
  if (!parsed.success) {
    return { detail: fallbackDetail };
  }
  const body = parsed.data;
  const detail = body.detail || body.error || body.message || body.title || fallbackDetail;
  const errors = body.errors;
  const problem: ProblemDetails = {
    type: body.type,
    title: body.title,
    status: body.status ?? fallbackStatus,
    detail,
    code: body.code,
    request_id: body.request_id,
    errors,
  };
  return { detail, errors, problem };
}

export const ValidationResultSchema = z.looseObject({
  valid: z.boolean(),
  errors: z
    .array(ValidationIssueSchema)
    .nullish()
    .transform((v) => v ?? undefined),
  warnings: z
    .array(ValidationIssueSchema)
    .nullish()
    .transform((v) => v ?? undefined),
  counts: z
    .record(z.string(), z.number())
    .nullish()
    .transform((v) => v ?? undefined),
  hash: z.string().optional(),
});

// --- Auth, Session & Commands ---

export const AuthUserSchema = z.looseObject({
  id: z.number(),
  username: z.string(),
  role: UserRoleSchema,
  display_name: z.string(),
  contact_name: z.string().optional(),
  auth_source: z.enum(['local', 'oidc']).optional(),
  oidc_issuer: z.string().optional(),
  oidc_subject: z.string().optional(),
  created_at: z.string().optional(),
  updated_at: z.string().optional(),
});

export const LoginResponseSchema = z.looseObject({
  token: z.string().optional(),
  expires_at: z.string().nullable().optional(),
  user: AuthUserSchema,
});

export const SessionResponseSchema = z.looseObject({
  authenticated: z.boolean(),
  user: AuthUserSchema.nullable().default(null),
});

export const OIDCConfigResponseSchema = z.looseObject({
  enabled: z.boolean(),
  provider_name: z.string(),
  login_url: z.string(),
});

export const StreamTicketResponseSchema = z.looseObject({
  ticket: z.string().min(1),
  expires_at: z.string().nullable().optional(),
});

export const CommandOkResponseSchema = z.looseObject({
  ok: z.boolean(),
});

export const RawCommandResponseSchema = z.looseObject({
  ok: z.boolean(),
  parsed_kind: z.string(),
});

export const ReloadResponseSchema = z.looseObject({
  ok: z.boolean(),
  config_hash: z.string().optional(),
  message: z.string().optional(),
});

// --- Real-Time SSE Stream ---

export const StreamEventSchema = z.looseObject({
  type: z.string(),
  source: z.string(),
  timestamp: z.string(),
  data: z.record(z.string(), z.unknown()),
  long_output_sha256: z.string().optional(),
  long_output_changed: z.boolean().optional(),
});

// --- Monitoring, Status & Pagination ---

export const PerfMetricSchema = z.looseObject({
  label: z.string(),
  value: z.number(),
  uom: z.string().optional(),
  warn: z.number().nullable().optional(),
  crit: z.number().nullable().optional(),
  min: z.number().nullable().optional(),
  max: z.number().nullable().optional(),
  warn_raw: z.string().optional(),
  crit_raw: z.string().optional(),
});

export const HostStatusSchema = z.looseObject({
  name: z.string(),
  alias: z.string(),
  address: z.string(),
  realm: z.string(),
  host_groups: z.array(z.string()).optional(),
  parents: z.array(z.string()).optional(),
  state: HostStateSchema,
  state_type: StateTypeSchema,
  attempt: z.number(),
  max_attempts: z.number(),
  output: z.string(),
  long_output: z.string().optional(),
  perfdata: z.array(PerfMetricSchema).optional(),
  perfdata_raw: z.string().optional(),
  latency_ms: z.number(),
  execution_time_ms: z.number(),
  last_check: z.string().nullable().optional(),
  next_check: z.string().nullable().optional(),
  last_state_change: z.string().nullable().optional(),
  last_hard_state_change: z.string().nullable().optional(),
  last_hard_state: HostStateSchema.optional(),
  last_notification: z.string().nullable().optional(),
  notification_number: z.number().optional(),
  problem_started_at: z.string().nullable().optional(),
  flapping: z.boolean(),
  percent_state_change: z.number(),
  state_history: z.array(z.number()).optional(),
  acknowledged: z.boolean(),
  in_downtime: z.boolean(),
  downtime_depth: z.number().optional(),
  active_checks_enabled: z.boolean(),
  passive_checks_enabled: z.boolean(),
  notifications_enabled: z.boolean(),
  business_impact: z.number(),
  effective_business_impact: z.number(),
  is_problem: z.boolean(),
  is_impact: z.boolean(),
  source_problems: z.array(z.string()).optional(),
  impacts: z.array(z.string()).optional(),
  check_command: z.string().optional(),
  event_handler: z.string().optional(),
  event_handler_enabled: z.boolean().optional(),
  active_modulations: z.array(z.string()).optional(),
  notes: z.string().optional(),
  notes_url: z.string().optional(),
  action_url: z.string().optional(),
  icon_image: z.string().optional(),
  icon_image_alt: z.string().optional(),
  coords_2d: z.string().optional(),
  scheduler_name: z.string().optional(),
  custom_vars: z.record(z.string(), z.string()).optional(),
  updated_at: z.string(),
});

export const ServiceStatusSchema = z.looseObject({
  host_name: z.string(),
  description: z.string(),
  display_name: z.string(),
  realm: z.string(),
  service_groups: z.array(z.string()).optional(),
  state: ServiceStateSchema,
  state_type: StateTypeSchema,
  attempt: z.number(),
  max_attempts: z.number(),
  output: z.string(),
  long_output: z.string().optional(),
  perfdata: z.array(PerfMetricSchema).optional(),
  perfdata_raw: z.string().optional(),
  latency_ms: z.number(),
  execution_time_ms: z.number(),
  last_check: z.string().nullable().optional(),
  next_check: z.string().nullable().optional(),
  last_state_change: z.string().nullable().optional(),
  last_hard_state_change: z.string().nullable().optional(),
  last_hard_state: ServiceStateSchema.optional(),
  last_notification: z.string().nullable().optional(),
  notification_number: z.number().optional(),
  problem_started_at: z.string().nullable().optional(),
  flapping: z.boolean(),
  percent_state_change: z.number(),
  state_history: z.array(z.number()).optional(),
  acknowledged: z.boolean(),
  in_downtime: z.boolean(),
  downtime_depth: z.number().optional(),
  active_checks_enabled: z.boolean(),
  passive_checks_enabled: z.boolean(),
  notifications_enabled: z.boolean(),
  business_impact: z.number(),
  effective_business_impact: z.number(),
  is_problem: z.boolean(),
  is_impact: z.boolean(),
  source_problems: z.array(z.string()).optional(),
  impacts: z.array(z.string()).optional(),
  bp_rule: z.string().optional(),
  bp_explanation: z.string().optional(),
  check_command: z.string().optional(),
  event_handler: z.string().optional(),
  event_handler_enabled: z.boolean().optional(),
  active_modulations: z.array(z.string()).optional(),
  notes: z.string().optional(),
  notes_url: z.string().optional(),
  action_url: z.string().optional(),
  icon_image: z.string().optional(),
  icon_image_alt: z.string().optional(),
  coords_2d: z.string().optional(),
  scheduler_name: z.string().optional(),
  custom_vars: z.record(z.string(), z.string()).optional(),
  updated_at: z.string(),
});

export const ProblemSummarySchema = z.looseObject({
  object_type: ObjectTypeSchema,
  host_name: z.string(),
  service_desc: z.string().optional(),
  state: z.string(),
  state_type: StateTypeSchema,
  output: z.string(),
  business_impact: z.number(),
  effective_business_impact: z.number(),
  acknowledged: z.boolean(),
  in_downtime: z.boolean(),
  flapping: z.boolean(),
  impacts: z.array(z.string()).optional(),
  problem_started_at: z.string().nullable().optional(),
  last_check: z.string().nullable().optional(),
  realm: z.string(),
});

export const OverviewStatsSchema = z.looseObject({
  hosts_by_state: z.record(z.string(), z.number()),
  services_by_state: z.record(z.string(), z.number()),
  total_hosts: z.number(),
  total_services: z.number(),
  unhandled_problems: z.number(),
  root_problems: z.number(),
  impacted_nodes: z.number(),
  bp_rule_services: z.number(),
  daemons_total: z.number(),
  daemons_healthy: z.number(),
  storage_backend: z.string().optional(),
  top_impacts: z.array(ProblemSummarySchema),
});

export function createPaginatedResponseSchema<T extends z.ZodType>(itemSchema: T) {
  return z.looseObject({
    items: z.array(itemSchema),
    total: z.number(),
    limit: z.number(),
    next_cursor: z.string().optional(),
  });
}

export const PaginatedResponseSchema = createPaginatedResponseSchema(z.unknown());
export const PaginatedHostsResponseSchema = createPaginatedResponseSchema(HostStatusSchema);
export const PaginatedServicesResponseSchema = createPaginatedResponseSchema(ServiceStatusSchema);
export const PaginatedProblemsResponseSchema = createPaginatedResponseSchema(ProblemSummarySchema);

export const DowntimeSchema = z.looseObject({
  id: z.string(),
  object_type: ObjectTypeSchema,
  host_name: z.string(),
  service_desc: z.string().optional(),
  author: z.string(),
  comment: z.string(),
  start_time: z.string(),
  end_time: z.string(),
  active: z.boolean(),
  cancelled: z.boolean(),
  created_at: z.string().optional(),
});

export const ContactDowntimeSchema = z.looseObject({
  id: z.string(),
  contact_name: z.string(),
  author: z.string(),
  comment: z.string(),
  start_time: z.string(),
  end_time: z.string(),
  active: z.boolean(),
  cancelled: z.boolean(),
  created_at: z.string(),
});

export const AcknowledgementSchema = z.looseObject({
  id: z.string(),
  object_type: ObjectTypeSchema.optional(),
  host_name: z.string().optional(),
  service_desc: z.string().optional(),
  author: z.string(),
  comment: z.string(),
  sticky: z.boolean(),
  persistent: z.boolean(),
  notify: z.boolean().optional(),
  active: z.boolean().optional(),
  created_at: z.string(),
  expires_at: z.string().nullable().optional(),
});

export const CommentSchema = z.looseObject({
  id: z.string(),
  object_type: ObjectTypeSchema.optional(),
  host_name: z.string().optional(),
  service_desc: z.string().optional(),
  author: z.string(),
  content: z.string(),
  persistent: z.boolean(),
  created_at: z.string(),
});

export const StateHistoryEntrySchema = z.looseObject({
  id: z.number(),
  object_type: ObjectTypeSchema,
  host_name: z.string(),
  service_desc: z.string().optional(),
  state: z.string(),
  state_type: StateTypeSchema,
  attempt: z.number(),
  output: z.string(),
  occurred_at: z.string(),
});

export const NotificationLogEntrySchema = z.looseObject({
  id: z.number(),
  object_type: ObjectTypeSchema,
  host_name: z.string(),
  service_desc: z.string().optional(),
  notification_type: z.string(),
  state: z.string(),
  contact_name: z.string(),
  command_name: z.string(),
  output: z.string(),
  success: z.boolean(),
  occurred_at: z.string(),
});

const AuditDetailsSchema = z.union([
  z.record(z.string(), z.unknown()),
  z.array(z.unknown()),
  z.string(),
  z.number(),
  z.boolean(),
  z.null(),
]);

export const AuditEntrySchema = z.looseObject({
  id: z.number(),
  actor: z.string(),
  action: z.string(),
  target: z.string(),
  details: AuditDetailsSchema.optional(),
  occurred_at: z.string(),
});

export const HistoryEntrySchema = z.union([
  StateHistoryEntrySchema,
  NotificationLogEntrySchema,
  AuditEntrySchema,
]);

export function createKeysetPaginatedResponseSchema<T extends z.ZodType>(itemSchema: T) {
  return z.looseObject({
    items: z.array(itemSchema),
    limit: z.number(),
    total: z.number().optional(),
    next_cursor: z.string().optional(),
  });
}

export const PaginatedHistoryResponseSchema =
  createKeysetPaginatedResponseSchema(HistoryEntrySchema);

export const HostDetailResponseSchema = z.looseObject({
  host: HostStatusSchema,
  services: z.array(ServiceStatusSchema),
  downtimes: z.array(DowntimeSchema),
  acknowledgements: z.array(AcknowledgementSchema),
  comments: z.array(CommentSchema),
  history: z.array(StateHistoryEntrySchema),
  metrics: z.array(z.string()),
});

export const ServiceDetailResponseSchema = z.looseObject({
  service: ServiceStatusSchema,
  downtimes: z.array(DowntimeSchema),
  acknowledgements: z.array(AcknowledgementSchema),
  comments: z.array(CommentSchema),
  history: z.array(StateHistoryEntrySchema),
  metrics: z.array(z.string()),
});

export const PerfdataPointSchema = z.looseObject({
  time: z.string(),
  host_name: z.string(),
  service_desc: z.string().optional(),
  metric: z.string(),
  value: z.number(),
  uom: z.string().optional(),
  warn: z.number().nullable().optional(),
  crit: z.number().nullable().optional(),
  min: z.number().nullable().optional(),
  max: z.number().nullable().optional(),
});

export const PerfdataResponseSchema = z.looseObject({
  metric: z.string().optional(),
  metrics: z.array(z.string()),
  points: z.array(PerfdataPointSchema),
});

// --- Topology & Impact Graph ---

export const RealmSchema = z.looseObject({
  name: z.string(),
  default: z.boolean(),
  realm_members: z.array(z.string()).optional(),
});

export const DaemonStatsSchema = z.looseObject({
  checks_scheduled: z.number().optional(),
  checks_executed: z.number().optional(),
  checks_in_flight: z.number().optional(),
  actions_queued: z.number().optional(),
  actions_sent: z.number().optional(),
  alerts_held: z.number().optional(),
  alerts_unconfirmed: z.number().optional(),
  passive_received: z.number().optional(),
  broks_emitted: z.number().optional(),
  broks_processed: z.number().optional(),
  ingest_lag_seconds: z.number().optional(),
  host_count: z.number().optional(),
  service_count: z.number().optional(),
  avg_exec_ms: z.number().optional(),
  errors: z.number().optional(),
  missed_heartbeats: z.number().optional(),
  output_dict_count: z.number().optional(),
  output_encode_standalone_total: z.number().optional(),
  output_encode_dict_total: z.number().optional(),
  output_dict_train_total: z.number().optional(),
  output_bytes_in_total: z.number().optional(),
  output_bytes_out_total: z.number().optional(),
  output_dict_train_failures: z.number().optional(),
});

export const DaemonInfoSchema = z.looseObject({
  name: z.string(),
  role: DaemonRoleSchema,
  realm: z.string(),
  address: z.string(),
  port: z.number(),
  spare: z.boolean(),
  active: z.boolean(),
  healthy: z.boolean(),
  config_hash: z.string(),
  version: z.string(),
  last_heartbeat: z.string(),
  started_at: z.string(),
  stats: DaemonStatsSchema,
});

export const TopologySnapshotSchema = z.looseObject({
  config_hash: z.string(),
  source: z.string(),
  realms: z.array(RealmSchema),
  daemons: z.array(DaemonInfoSchema),
  counts: z.record(z.string(), z.number()).optional(),
  leader_epoch: z.number().optional(),
});

export const ImpactGraphNodeSchema = z.looseObject({
  id: z.string(),
  object_type: ObjectTypeSchema,
  host_name: z.string(),
  service_desc: z.string().optional(),
  label: z.string(),
  state: z.string(),
  is_problem: z.boolean(),
  is_impact: z.boolean(),
  is_bp_rule: z.boolean(),
  business_impact: z.number(),
  effective_business_impact: z.number(),
  realm: z.string(),
});

export const ImpactGraphEdgeSchema = z.looseObject({
  from: z.string(),
  to: z.string(),
  kind: ImpactGraphEdgeKindSchema,
});

export const ImpactGraphDataSchema = z.looseObject({
  nodes: z.array(ImpactGraphNodeSchema),
  edges: z.array(ImpactGraphEdgeSchema),
  truncated: z.boolean().optional(),
  total_nodes: z.number().optional(),
});

// --- Livestatus ---

const LivestatusScalarSchema = z.union([z.string(), z.number(), z.boolean(), z.null()]);
export const LivestatusCellSchema = z.union([
  LivestatusScalarSchema,
  z.array(LivestatusScalarSchema),
]);

export const LivestatusResultSchema = z.looseObject({
  columns: z.array(z.string()),
  rows: z.array(z.array(LivestatusCellSchema)),
  count: z.number(),
  duration_ms: z.number(),
});

// --- Config Editor, Revisions, Migration, Packs, Discovery & Maintenance ---

export const ConfigFileEntrySchema = z.looseObject({
  path: z.string(),
  content: z.string().optional(),
  sha256: z.string(),
  size: z.number(),
  updated_at: z.string(),
});

export const ConfigFilesResponseSchema = z.looseObject({
  files: z.array(ConfigFileEntrySchema),
});

export const SaveConfigFileResponseSchema = z.looseObject({
  ok: z.boolean(),
  path: z.string(),
  sha256: z.string(),
  config_hash: z.string().optional(),
  message: z.string().optional(),
});

export const ConfigRevisionSchema = z.looseObject({
  id: z.number(),
  path: z.string(),
  content: z.string(),
  previous_content: z.string(),
  author: z.string(),
  message: z.string(),
  sha256: z.string(),
  created_at: z.string(),
});

export const RollbackRevisionResponseSchema = z.looseObject({
  ok: z.boolean(),
  path: z.string(),
  config_hash: z.string().optional(),
  message: z.string().optional(),
});

export const MigrationItemSchema = z.looseObject({
  severity: MigrationSeveritySchema,
  category: z.string(),
  object: z.string(),
  before: z.string().optional(),
  after: z.string().optional(),
  message: z.string(),
});

export const MigratedFileSchema = z.looseObject({
  path: z.string(),
  content: z.string(),
});

export const MigrationReportSchema = z.looseObject({
  source_format: z.string(),
  interval_length: z.number(),
  files_read: z.number(),
  blocks_read: z.number(),
  conversions: z.array(MigrationItemSchema),
  warnings: z.array(MigrationItemSchema),
  files: z.array(MigratedFileSchema),
  combined_cfg: z.string(),
  validation: ValidationResultSchema,
  object_counts: z.record(z.string(), z.number()),
});

export const MigrateConfigResponseSchema = z.looseObject({
  ok: z.boolean(),
  applied: z.boolean(),
  path: z.string().optional(),
  sha256: z.string().optional(),
  config_hash: z.string().optional(),
  message: z.string().optional(),
  report: MigrationReportSchema,
});

export const PackManifestSchema = z.looseObject({
  name: z.string(),
  version: z.string(),
  description: z.string(),
  category: z.string(),
  tags: z.array(z.string()).optional(),
  files: z.record(z.string(), z.string()).optional(),
  installed: z.boolean(),
});

export const InstallPackResponseSchema = z.looseObject({
  ok: z.boolean(),
  pack: z.string(),
  path: z.string(),
  sha256: z.string().optional(),
  config_hash: z.string().optional(),
  message: z.string().optional(),
});

export const DiscoveryHostResultSchema = z.looseObject({
  address: z.string(),
  hostname: z.string(),
  open_ports: z.array(z.number()),
  http_title: z.string().optional(),
  matched_rules: z.array(z.string()).optional(),
  host_template: z.string().optional(),
  suggested_groups: z.array(z.string()).optional(),
  suggested_services: z.array(z.string()).optional(),
});

export const DiscoveryRunSchema = z.looseObject({
  id: z.string(),
  targets: z.string(),
  ports: z.array(z.number()),
  triggered_by: z.string(),
  started_at: z.string(),
  completed_at: z.string(),
  hosts_found: z.number(),
  results: z.array(DiscoveryHostResultSchema),
  generated_cfg: z.string(),
});

export const RetentionStatsSchema = z.looseObject({
  perfdata_rows: z.number(),
  hourly_rollup_rows: z.number(),
  history_rows: z.number(),
  notification_rows: z.number(),
  audit_rows: z.number(),
  output_dictionary_rows: z.number().default(0),
  pruned_last_run: z.number(),
  rolled_up_last_run: z.number(),
  last_run_at: z.string().nullable().optional(),
});

// --- Compiled Config Object Browser (`GET /api/v1/config`) ---

const ConfigTimeRangeSchema = z.looseObject({
  start_min: z.number(),
  end_min: z.number(),
});

const ConfigDateExceptionSchema = z.looseObject({
  kind: z.string(),
  year: z.number().optional(),
  month: z.number().optional(),
  day: z.number().optional(),
  weekday: z.number().optional(),
  nth: z.number().optional(),
  end_year: z.number().optional(),
  end_month: z.number().optional(),
  end_day: z.number().optional(),
  end_weekday: z.number().optional(),
  end_nth: z.number().optional(),
  skip_interval: z.number().optional(),
  ranges: z.array(ConfigTimeRangeSchema).optional(),
  raw: z.string().optional(),
});

const ConfigTimePeriodSchema = z.looseObject({
  name: z.string(),
  alias: z.string().optional(),
  weekdays: z.record(z.string(), z.array(ConfigTimeRangeSchema)).optional(),
  exceptions: z.array(ConfigDateExceptionSchema).optional(),
  exclude: z.array(z.string()).optional(),
});

const ConfigCommandSchema = z.looseObject({
  name: z.string(),
  command_line: z.string(),
});

const ConfigContactSchema = z.looseObject({
  name: z.string(),
  alias: z.string().optional(),
  email: z.string().optional(),
  pager: z.string().optional(),
  host_notification_period: z.string().optional(),
  service_notification_period: z.string().optional(),
  host_notification_options: z.array(z.string()).optional(),
  service_notification_options: z.array(z.string()).optional(),
  host_notification_commands: z.array(z.string()).optional(),
  service_notification_commands: z.array(z.string()).optional(),
  host_notifications_enabled: z.boolean().optional(),
  service_notifications_enabled: z.boolean().optional(),
  notification_ways: z.array(z.string()).optional(),
  contact_groups: z.array(z.string()).optional(),
  custom_vars: z.record(z.string(), z.string()).optional(),
});

const NotificationWaySchema = z.looseObject({
  name: z.string(),
  alias: z.string().optional(),
  host_notification_period: z.string().optional(),
  service_notification_period: z.string().optional(),
  host_notification_options: z.array(z.string()).optional(),
  service_notification_options: z.array(z.string()).optional(),
  host_notification_commands: z.array(z.string()).optional(),
  service_notification_commands: z.array(z.string()).optional(),
  min_business_impact: z.number(),
});

const ConfigTriggerSchema = z.looseObject({
  name: z.string(),
  condition: z.string(),
  action: z.string(),
  target: z.string().optional(),
  value: z.string(),
  enabled: z.boolean(),
});

const ConfigHostSchema = z.looseObject({
  name: z.string(),
  display_name: z.string().optional(),
  alias: z.string().optional(),
  address: z.string(),
  parents: z.array(z.string()).optional(),
  host_groups: z.array(z.string()).optional(),
  check_command: z.string().optional(),
  check_period: z.string().optional(),
  check_interval: z.number().optional(),
  retry_interval: z.number().optional(),
  max_check_attempts: z.number().optional(),
  check_timeout: z.number().optional(),
  check_freshness: z.boolean().optional(),
  freshness_threshold: z.number().optional(),
  active_checks_enabled: z.boolean().optional(),
  passive_checks_enabled: z.boolean().optional(),
  notifications_enabled: z.boolean().optional(),
  notification_interval: z.number().optional(),
  notification_period: z.string().optional(),
  notification_options: z.array(z.string()).optional(),
  first_notification_delay: z.number().optional(),
  contacts: z.array(z.string()).optional(),
  contact_groups: z.array(z.string()).optional(),
  flap_detection_enabled: z.boolean().optional(),
  flap_detection_options: z.array(z.string()).optional(),
  stalking_options: z.array(z.string()).optional(),
  initial_state: z.string().optional(),
  low_flap_threshold: z.number().optional(),
  high_flap_threshold: z.number().optional(),
  business_impact: z.number().optional(),
  realm: z.string().optional(),
  event_handler: z.string().optional(),
  event_handler_enabled: z.boolean().optional(),
  check_modulations: z.array(z.string()).optional(),
  result_modulations: z.array(z.string()).optional(),
  business_impact_modulations: z.array(z.string()).optional(),
  macro_modulations: z.array(z.string()).optional(),
  triggers: z.array(z.string()).optional(),
  notes: z.string().optional(),
  notes_url: z.string().optional(),
  action_url: z.string().optional(),
  icon_image: z.string().optional(),
  icon_image_alt: z.string().optional(),
  statusmap_image: z.string().optional(),
  coords_2d: z.string().optional(),
  custom_vars: z.record(z.string(), z.string()).optional(),
});

const ConfigServiceSchema = z.looseObject({
  host_name: z.string(),
  description: z.string(),
  display_name: z.string().optional(),
  service_groups: z.array(z.string()).optional(),
  check_command: z.string().optional(),
  bp_rule: z.string().optional(),
  check_period: z.string().optional(),
  check_interval: z.number().optional(),
  retry_interval: z.number().optional(),
  max_check_attempts: z.number().optional(),
  check_timeout: z.number().optional(),
  check_freshness: z.boolean().optional(),
  freshness_threshold: z.number().optional(),
  active_checks_enabled: z.boolean().optional(),
  passive_checks_enabled: z.boolean().optional(),
  is_volatile: z.boolean().optional(),
  notifications_enabled: z.boolean().optional(),
  notification_interval: z.number().optional(),
  notification_period: z.string().optional(),
  notification_options: z.array(z.string()).optional(),
  first_notification_delay: z.number().optional(),
  contacts: z.array(z.string()).optional(),
  contact_groups: z.array(z.string()).optional(),
  flap_detection_enabled: z.boolean().optional(),
  flap_detection_options: z.array(z.string()).optional(),
  stalking_options: z.array(z.string()).optional(),
  initial_state: z.string().optional(),
  low_flap_threshold: z.number().optional(),
  high_flap_threshold: z.number().optional(),
  business_impact: z.number().optional(),
  realm: z.string().optional(),
  event_handler: z.string().optional(),
  event_handler_enabled: z.boolean().optional(),
  check_modulations: z.array(z.string()).optional(),
  result_modulations: z.array(z.string()).optional(),
  business_impact_modulations: z.array(z.string()).optional(),
  macro_modulations: z.array(z.string()).optional(),
  triggers: z.array(z.string()).optional(),
  notes: z.string().optional(),
  notes_url: z.string().optional(),
  action_url: z.string().optional(),
  icon_image: z.string().optional(),
  icon_image_alt: z.string().optional(),
  statusmap_image: z.string().optional(),
  coords_2d: z.string().optional(),
  custom_vars: z.record(z.string(), z.string()).optional(),
});

const ConfigHostDependencySchema = z.looseObject({
  host_name: z.string(),
  dependent_host_name: z.string(),
  execution_failure_criteria: z.array(z.string()).optional(),
  notification_failure_criteria: z.array(z.string()).optional(),
  dependency_period: z.string().optional(),
  inherits_parent: z.boolean().optional(),
});

const ConfigServiceDependencySchema = z.looseObject({
  host_name: z.string(),
  service_description: z.string(),
  dependent_host_name: z.string(),
  dependent_service_description: z.string(),
  execution_failure_criteria: z.array(z.string()).optional(),
  notification_failure_criteria: z.array(z.string()).optional(),
  dependency_period: z.string().optional(),
  inherits_parent: z.boolean().optional(),
});

const ConfigHostEscalationSchema = z.looseObject({
  host_name: z.string(),
  first_notification: z.number(),
  last_notification: z.number(),
  notification_interval: z.number().optional(),
  escalation_period: z.string().optional(),
  escalation_options: z.array(z.string()).optional(),
  contacts: z.array(z.string()).optional(),
  contact_groups: z.array(z.string()).optional(),
});

const ConfigServiceEscalationSchema = z.looseObject({
  host_name: z.string(),
  service_description: z.string(),
  first_notification: z.number(),
  last_notification: z.number(),
  notification_interval: z.number().optional(),
  escalation_period: z.string().optional(),
  escalation_options: z.array(z.string()).optional(),
  contacts: z.array(z.string()).optional(),
  contact_groups: z.array(z.string()).optional(),
});

const CheckModulationSchema = z.looseObject({
  name: z.string(),
  check_command: z.string(),
  check_period: z.string(),
});

const ResultModulationSchema = z.looseObject({
  name: z.string(),
  exit_codes_match: z.array(z.number()),
  exit_code_modulation: z.number(),
  modulation_period: z.string(),
});

const BusinessImpactModulationSchema = z.looseObject({
  name: z.string(),
  business_impact: z.number(),
  modulation_period: z.string(),
});

const MacroModulationSchema = z.looseObject({
  name: z.string(),
  modulation_period: z.string(),
  macros: z.record(z.string(), z.string()),
});

const DiscoveryRuleSchema = z.looseObject({
  name: z.string(),
  matches_ports: z.array(z.number()).optional(),
  matches_banner: z.string().optional(),
  host_template: z.string().optional(),
  add_host_groups: z.array(z.string()).optional(),
  add_services: z.array(z.string()).optional(),
  realm: z.string().optional(),
});

const ConfigServiceKeySchema = z.looseObject({
  host_name: z.string(),
  description: z.string(),
});

const ConfigContactGroupSchema = z.looseObject({
  name: z.string(),
  alias: z.string().optional(),
  members: z.array(z.string()).optional(),
  contactgroup_members: z.array(z.string()).optional(),
});

const ConfigHostGroupSchema = z.looseObject({
  name: z.string(),
  alias: z.string().optional(),
  members: z.array(z.string()).optional(),
  hostgroup_members: z.array(z.string()).optional(),
});

const ConfigServiceGroupSchema = z.looseObject({
  name: z.string(),
  alias: z.string().optional(),
  members: z.array(ConfigServiceKeySchema).optional(),
  servicegroup_members: z.array(z.string()).optional(),
});

function nullishToUndefined<T extends z.ZodType>(schema: T) {
  return schema.nullish().transform((v) => v ?? undefined);
}

export const ConfigObjectsResponseSchema = z.looseObject({
  hash: z.string(),
  source: z.string(),
  loaded_at: z.string(),
  counts: nullishToUndefined(z.record(z.string(), z.number())),
  hosts: nullishToUndefined(z.array(ConfigHostSchema)),
  services: nullishToUndefined(z.array(ConfigServiceSchema)),
  commands: nullishToUndefined(z.array(ConfigCommandSchema)),
  contacts: nullishToUndefined(z.array(ConfigContactSchema)),
  contact_groups: nullishToUndefined(z.array(ConfigContactGroupSchema)),
  host_groups: nullishToUndefined(z.array(ConfigHostGroupSchema)),
  service_groups: nullishToUndefined(z.array(ConfigServiceGroupSchema)),
  time_periods: nullishToUndefined(z.array(ConfigTimePeriodSchema)),
  realms: nullishToUndefined(z.array(RealmSchema)),
  host_dependencies: nullishToUndefined(z.array(ConfigHostDependencySchema)),
  service_dependencies: nullishToUndefined(z.array(ConfigServiceDependencySchema)),
  host_escalations: nullishToUndefined(z.array(ConfigHostEscalationSchema)),
  service_escalations: nullishToUndefined(z.array(ConfigServiceEscalationSchema)),
  check_modulations: nullishToUndefined(z.array(CheckModulationSchema)),
  result_modulations: nullishToUndefined(z.array(ResultModulationSchema)),
  business_impact_modulations: nullishToUndefined(z.array(BusinessImpactModulationSchema)),
  macro_modulations: nullishToUndefined(z.array(MacroModulationSchema)),
  discovery_rules: nullishToUndefined(z.array(DiscoveryRuleSchema)),
  notification_ways: nullishToUndefined(z.array(NotificationWaySchema)),
  triggers: nullishToUndefined(z.array(ConfigTriggerSchema)),
  user_macros: nullishToUndefined(z.record(z.string(), z.string())),
});

export const StringArraySchema = z.array(z.string());
export const AuthUserListSchema = z.array(AuthUserSchema);
export const DiscoveryRunListSchema = z.array(DiscoveryRunSchema);
export const HostStatusListSchema = z.array(HostStatusSchema);
export const ServiceStatusListSchema = z.array(ServiceStatusSchema);
export const ProblemSummaryListSchema = z.array(ProblemSummarySchema);
export const ContactDowntimeListSchema = z.array(ContactDowntimeSchema);
export const ConfigRevisionListSchema = z.array(ConfigRevisionSchema);
export const PackManifestListSchema = z.array(PackManifestSchema);

// Compile-time assertions verifying every Zod output type is assignable to its domain TS type.
type _AssertAssignable<From, To> = From extends To ? true : never;
type _SchemaTypeAlignment = [
  _AssertAssignable<z.output<typeof ValidationIssueSchema>, ValidationIssue>,
  _AssertAssignable<z.output<typeof ProblemDetailsSchema>, ProblemDetails>,
  _AssertAssignable<z.output<typeof ValidationResultSchema>, ValidationResult>,
  _AssertAssignable<z.output<typeof AuthUserSchema>, AuthUser>,
  _AssertAssignable<z.output<typeof LoginResponseSchema>, LoginResponse>,
  _AssertAssignable<z.output<typeof SessionResponseSchema>, SessionResponse>,
  _AssertAssignable<z.output<typeof OIDCConfigResponseSchema>, OIDCConfigResponse>,
  _AssertAssignable<z.output<typeof StreamTicketResponseSchema>, StreamTicketResponse>,
  _AssertAssignable<z.output<typeof CommandOkResponseSchema>, CommandOkResponse>,
  _AssertAssignable<z.output<typeof RawCommandResponseSchema>, RawCommandResponse>,
  _AssertAssignable<z.output<typeof ReloadResponseSchema>, ReloadResponse>,
  _AssertAssignable<z.output<typeof StreamEventSchema>, StreamEvent>,
  _AssertAssignable<z.output<typeof PerfMetricSchema>, PerfMetric>,
  _AssertAssignable<z.output<typeof HostStatusSchema>, HostStatus>,
  _AssertAssignable<z.output<typeof ServiceStatusSchema>, ServiceStatus>,
  _AssertAssignable<z.output<typeof ProblemSummarySchema>, ProblemSummary>,
  _AssertAssignable<z.output<typeof OverviewStatsSchema>, OverviewStats>,
  _AssertAssignable<z.output<typeof PaginatedResponseSchema>, PaginatedResponse<unknown>>,
  _AssertAssignable<z.output<typeof PaginatedHostsResponseSchema>, PaginatedResponse<HostStatus>>,
  _AssertAssignable<
    z.output<typeof PaginatedServicesResponseSchema>,
    PaginatedResponse<ServiceStatus>
  >,
  _AssertAssignable<
    z.output<typeof PaginatedProblemsResponseSchema>,
    PaginatedResponse<ProblemSummary>
  >,
  _AssertAssignable<z.output<typeof DowntimeSchema>, Downtime>,
  _AssertAssignable<z.output<typeof ContactDowntimeSchema>, ContactDowntime>,
  _AssertAssignable<z.output<typeof AcknowledgementSchema>, Acknowledgement>,
  _AssertAssignable<z.output<typeof CommentSchema>, Comment>,
  _AssertAssignable<z.output<typeof StateHistoryEntrySchema>, StateHistoryEntry>,
  _AssertAssignable<z.output<typeof NotificationLogEntrySchema>, NotificationLogEntry>,
  _AssertAssignable<z.output<typeof AuditEntrySchema>, AuditEntry>,
  _AssertAssignable<z.output<typeof HistoryEntrySchema>, HistoryEntry>,
  _AssertAssignable<z.output<typeof PaginatedHistoryResponseSchema>, PaginatedHistoryResponse>,
  _AssertAssignable<z.output<typeof HostDetailResponseSchema>, HostDetailResponse>,
  _AssertAssignable<z.output<typeof ServiceDetailResponseSchema>, ServiceDetailResponse>,
  _AssertAssignable<z.output<typeof PerfdataPointSchema>, PerfdataPoint>,
  _AssertAssignable<z.output<typeof PerfdataResponseSchema>, PerfdataResponse>,
  _AssertAssignable<z.output<typeof DaemonInfoSchema>, DaemonInfo>,
  _AssertAssignable<z.output<typeof TopologySnapshotSchema>, TopologySnapshot>,
  _AssertAssignable<z.output<typeof ImpactGraphNodeSchema>, ImpactGraphNode>,
  _AssertAssignable<z.output<typeof ImpactGraphEdgeSchema>, ImpactGraphEdge>,
  _AssertAssignable<z.output<typeof ImpactGraphDataSchema>, ImpactGraphData>,
  _AssertAssignable<z.output<typeof LivestatusResultSchema>, LivestatusResult>,
  _AssertAssignable<z.output<typeof ConfigFileEntrySchema>, ConfigFileEntry>,
  _AssertAssignable<z.output<typeof ConfigFilesResponseSchema>, ConfigFilesResponse>,
  _AssertAssignable<z.output<typeof SaveConfigFileResponseSchema>, SaveConfigFileResponse>,
  _AssertAssignable<z.output<typeof ConfigRevisionSchema>, ConfigRevision>,
  _AssertAssignable<z.output<typeof RollbackRevisionResponseSchema>, RollbackRevisionResponse>,
  _AssertAssignable<z.output<typeof MigrationItemSchema>, MigrationItem>,
  _AssertAssignable<z.output<typeof MigratedFileSchema>, MigratedFile>,
  _AssertAssignable<z.output<typeof MigrationReportSchema>, MigrationReport>,
  _AssertAssignable<z.output<typeof MigrateConfigResponseSchema>, MigrateConfigResponse>,
  _AssertAssignable<z.output<typeof PackManifestSchema>, PackManifest>,
  _AssertAssignable<z.output<typeof InstallPackResponseSchema>, InstallPackResponse>,
  _AssertAssignable<z.output<typeof DiscoveryHostResultSchema>, DiscoveryHostResult>,
  _AssertAssignable<z.output<typeof DiscoveryRunSchema>, DiscoveryRun>,
  _AssertAssignable<z.output<typeof RetentionStatsSchema>, RetentionStats>,
  _AssertAssignable<z.output<typeof ConfigObjectsResponseSchema>, ConfigObjectsResponse>,
];
export type SchemaTypeAlignmentVerified = _SchemaTypeAlignment;
