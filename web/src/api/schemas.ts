// SPDX-License-Identifier: AGPL-3.0-or-later

import { z } from 'zod';
import type { components } from './openapi.generated';
import type {
  ApplyConfigDraftResponse,
  BPRulePreviewResponse,
  CollectorRun,
  CollectorSource,
  ConfigDraft,
  ConfigDraftChange,
  ConfigObjectSchemaResponse,
  ConsoleEvent,
  DefaultSavedViewResponse,
  DraftValidationResponse,
  EventConsoleResponse,
  FieldProvenance,
  FormFieldSchema,
  HostAnalysisResult,
  ObjectProvenance,
  PerfdataBatchResponse,
  PerfdataBatchSeries,
  RenderBlockResponse,
  SLAComplianceAlert,
  SLAComplianceItem,
  SLAComplianceResponse,
  SLADailyRollupPoint,
  SLATrendResponse,
  SavedView,
  SourceListItem,
  SourceSyncOutcome,
  WeatherResponse,
  WeatherTile,
} from './enterprise';
import type {
  Acknowledgement,
  AlertSummaryEntry,
  AlertSummaryReport,
  AuditEntry,
  AuthUser,
  AvailabilityEntry,
  AvailabilityReport,
  BulkCommandResponse,
  BulkCommandResult,
  CheckInspectRequest,
  CheckInspectResponse,
  CheckMacroResolution,
  CheckPerfdataMetric,
  CheckTestRequest,
  CheckTestResponse,
  CommandOkResponse,
  Comment,
  ConfigFileEntry,
  ConfigFilesResponse,
  ConfigObjectsResponse,
  ConfigRevision,
  ContactDowntime,
  DaemonInfo,
  DiscoveryHostResult,
  DiscoveryRule,
  DiscoveryRun,
  Downtime,
  GroupDowntimeResponse,
  HistogramBucket,
  HistogramReport,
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
  NotificationSimulateRequest,
  NotificationSimulationResult,
  NotificationTestResponse,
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
  RecurringDowntime,
  RecurringDowntimeOccurrence,
  RecurringDowntimePreviewResponse,
  ReloadResponse,
  ResyncDaemonResponse,
  RetentionStats,
  RollbackRevisionResponse,
  SLABurnRateSummary,
  SaveConfigFileResponse,
  ServiceDetailResponse,
  ServiceStatus,
  SessionResponse,
  SimulatedContactRoute,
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
  can_manage_config: z.boolean().optional(),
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

export const BulkCommandActionSchema = z.enum([
  'acknowledge',
  'downtime',
  'force_check',
  'enable_notifications',
  'disable_notifications',
  'enable_checks',
  'disable_checks',
]);

export const BulkCommandResultStatusSchema = z.enum(['ok', 'failed', 'denied']);

export const BulkCommandResultSchema = z.looseObject({
  host_name: z.string(),
  service_desc: z.string().optional(),
  status: BulkCommandResultStatusSchema,
  error: z.string().optional(),
});

export const BulkCommandResponseSchema = z.looseObject({
  action: BulkCommandActionSchema,
  requested: z.number(),
  succeeded: z.number(),
  failed: z.number(),
  denied: z.number(),
  results: z.array(BulkCommandResultSchema),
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

export const GroupDowntimeTargetTypeSchema = z.enum(['hostgroup', 'servicegroup', 'realm']);

export const RecurringDowntimeTargetTypeSchema = z.enum([
  'host',
  'service',
  'hostgroup',
  'servicegroup',
  'realm',
]);

export const RecurringScheduleKindSchema = z.enum(['daily', 'weekly', 'monthly']);

export const GroupDowntimeResponseSchema = z.looseObject({
  target_type: z.string(),
  target_name: z.string(),
  scheduled: z.number(),
  failed: z.number(),
  denied: z.number(),
});

export const RecurringDowntimeSchema = z.looseObject({
  id: z.string(),
  name: z.string(),
  target_type: RecurringDowntimeTargetTypeSchema,
  host_name: nullishToUndefined(z.string()),
  service_desc: nullishToUndefined(z.string()),
  target_name: nullishToUndefined(z.string()),
  include_services: nullishToUndefined(z.boolean()),
  schedule_kind: RecurringScheduleKindSchema,
  weekdays: nullishToUndefined(z.array(z.number().int())),
  day_of_month: nullishToUndefined(z.number().int()),
  start_hour: z.number().int(),
  start_minute: z.number().int(),
  duration_minutes: z.number().int(),
  timezone: z.string(),
  fixed: z.boolean(),
  comment: z.string(),
  author: z.string(),
  enabled: z.boolean(),
  next_occurrences: nullishToUndefined(z.array(z.string())),
  created_at: z.string(),
  updated_at: z.string(),
});

export const RecurringDowntimeOccurrenceSchema = z.looseObject({
  start_time: z.string(),
  end_time: z.string(),
});

export const RecurringDowntimePreviewResponseSchema = z.looseObject({
  timezone: z.string(),
  occurrences: nullishArray(RecurringDowntimeOccurrenceSchema),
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
  host_history: z.array(StateHistoryEntrySchema),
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
  external_in_flight: z.number().optional(),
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
  exec_p95_ms: z.number().optional(),
  exec_p95_5m_ms: z.number().optional(),
  latency_p95_ms: z.number().optional(),
  latency_p95_5m_ms: z.number().optional(),
  timeouts_1m: z.number().optional(),
  max_slots: z.number().optional(),
  overdue_checks: z.number().optional(),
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
  last_push_error: z.string().optional(),
  needs_config_streak: z.number().optional(),
});

export const ResyncDaemonResponseSchema = z.looseObject({
  ok: z.boolean(),
  daemon: z.string(),
  role: DaemonRoleSchema.optional(),
  config_hash: z.string().optional(),
  message: z.string().optional(),
  error: z.string().optional(),
});

export const SimulatedContactRouteSchema = z.looseObject({
  contact_name: z.string(),
  eligible: z.boolean(),
  commands: z
    .array(z.string())
    .nullish()
    .transform((v) => v ?? []),
  notification_ways: z
    .array(z.string())
    .nullish()
    .transform((v) => v ?? []),
  suppressed_reason: z.string().optional(),
  from_escalation: z.boolean().optional(),
});

export const NotificationSimulateRequestSchema = z.looseObject({
  host_name: z.string(),
  service_desc: z.string().optional(),
  state: z.string().optional(),
  notification_type: z.string().optional(),
  notification_number: z.number().int().optional(),
  problem_duration_sec: z.number().int().min(0).max(2592000).optional(),
  timestamp: z.string().optional(),
});

export const NotificationSimulationResultSchema = z.looseObject({
  object_type: ObjectTypeSchema,
  host_name: z.string(),
  service_desc: z.string().optional(),
  state: z.string(),
  notification_type: z.string(),
  notification_number: z.number(),
  timestamp: z.string(),
  would_notify: z.boolean(),
  suppression_reasons: z
    .array(z.string())
    .nullish()
    .transform((v) => v ?? []),
  matched_escalations: z
    .array(z.string())
    .nullish()
    .transform((v) => v ?? []),
  contacts: z
    .array(SimulatedContactRouteSchema)
    .nullish()
    .transform((v) => v ?? []),
});

export const NotificationTestResponseSchema = z.looseObject({
  ok: z.boolean(),
  contact_name: z.string(),
  command: z.string(),
  channel: z.string(),
  latency_ms: z.number(),
  output: z.string(),
  error: z.string().optional(),
});

export const CheckInspectRequestSchema = z.looseObject({
  host_name: z.string(),
  service_desc: z.string().optional(),
  command_override: z.string().optional(),
});

export const CheckMacroResolutionSchema = z.looseObject({
  token: z.string(),
  source: z.string(),
  value: z.string(),
  redacted: z.boolean(),
});

export const CheckInspectResponseSchema = z.looseObject({
  host_name: z.string(),
  service_desc: z.string().optional(),
  object_type: ObjectTypeSchema,
  command_name: z.string(),
  command_line_redacted: z.string(),
  resolved_argv_redacted: z
    .array(z.string())
    .nullish()
    .transform((v) => v ?? []),
  macros: z
    .array(CheckMacroResolutionSchema)
    .nullish()
    .transform((v) => v ?? []),
  is_builtin: z.boolean(),
  builtin_plugin: z.string().optional(),
  can_test_builtin: z.boolean(),
  check_interval: z.string(),
  retry_interval: z.string(),
  max_check_attempts: z.number(),
  check_period: z.string(),
  active_checks_enabled: z.boolean(),
  passive_checks_enabled: z.boolean(),
  poller_tag: z.string().optional(),
  realm: z.string(),
});

export const CheckTestRequestSchema = z.looseObject({
  host_name: z.string(),
  service_desc: z.string().optional(),
  command_override: z.string().optional(),
  timeout_sec: z.number().int().min(0).max(15).optional(),
});

export const CheckPerfdataStatusSchema = z.enum(['ok', 'warning', 'critical']);

export const CheckPerfdataMetricSchema = z.looseObject({
  label: z.string(),
  value: z.number(),
  uom: z.string().optional(),
  warn: z
    .number()
    .nullish()
    .transform((v) => v ?? undefined),
  crit: z
    .number()
    .nullish()
    .transform((v) => v ?? undefined),
  min: z
    .number()
    .nullish()
    .transform((v) => v ?? undefined),
  max: z
    .number()
    .nullish()
    .transform((v) => v ?? undefined),
  status: CheckPerfdataStatusSchema,
});

export const CheckTestResponseSchema = z.looseObject({
  ok: z.boolean(),
  exit_code: z.number(),
  state: z.string(),
  blocked_by_policy: z.boolean().optional(),
  duration_ms: z.number(),
  output: z.string(),
  long_output: z.string(),
  resolved_argv: z
    .array(z.string())
    .nullish()
    .transform((v) => v ?? []),
  command_name: z.string(),
  builtin_plugin: z.string(),
  perfdata: z
    .array(CheckPerfdataMetricSchema)
    .nullish()
    .transform((v) => v ?? []),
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
  config_host_name: z.string().optional(),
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

export const EffectiveRetentionPolicySchema = z.looseObject({
  perfdata_days: z.number(),
  hourly_rollup_days: z.number(),
  history_days: z.number(),
  notification_days: z.number(),
  audit_days: z.number(),
  comments_days: z.number(),
  output_dict_days: z.number(),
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
  effective_policy: EffectiveRetentionPolicySchema.optional(),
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

function nullishToUndefined<T extends z.ZodType>(schema: T) {
  return schema.nullish().transform((v) => v ?? undefined);
}

function nullishArray<T extends z.ZodType>(itemSchema: T) {
  return z
    .array(itemSchema)
    .nullish()
    .transform((v) => v ?? []);
}

export const DiscoveryRuleSchema = z.looseObject({
  name: z.string(),
  matches_ports: nullishToUndefined(z.array(z.number())),
  ports_pattern: z.string().optional(),
  matches_banner: z.string().optional(),
  matches_labels: nullishToUndefined(z.array(z.string())),
  matches_folder: z.string().optional(),
  host_pattern: z.string().optional(),
  host_template: z.string().optional(),
  add_host_groups: nullishToUndefined(z.array(z.string())),
  add_services: nullishToUndefined(z.array(z.string())),
  realm: z.string().optional(),
  creation_type: z.string().optional(),
  os: z.string().optional(),
  not_os: z.string().optional(),
  isup: z.boolean().nullable().optional(),
  use_templates: nullishToUndefined(z.array(z.string())),
});

export const DiscoveryRuleListSchema = z.array(DiscoveryRuleSchema);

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

export const AvailabilityEntrySchema = z.looseObject({
  object_type: ObjectTypeSchema,
  host_name: z.string(),
  service_desc: z.string().optional(),
  total_seconds: z.number(),
  state_seconds: z.record(z.string(), z.number()),
  state_percent: z.record(z.string(), z.number()),
  scheduled_downtime_seconds: z.number(),
  scheduled_downtime_percent: z.number(),
  indeterminate_seconds: z.number(),
  indeterminate_percent: z.number(),
  availability_percent: z.number(),
  transitions: z.number(),
});

export const AvailabilityReportSchema = z.looseObject({
  from: z.string(),
  to: z.string(),
  include_soft: z.boolean(),
  items: z.array(AvailabilityEntrySchema),
});

export const AlertSummaryEntrySchema = z.looseObject({
  object_type: ObjectTypeSchema,
  host_name: z.string(),
  service_desc: z.string().optional(),
  total_alerts: z.number(),
  hard_alerts: z.number(),
  soft_alerts: z.number(),
  counts: z.record(z.string(), z.number()),
  last_alert_at: z.string().nullable().optional(),
});

export const AlertSummaryReportSchema = z.looseObject({
  from: z.string(),
  to: z.string(),
  total: z.number(),
  items: z.array(AlertSummaryEntrySchema),
});

export const HistogramBucketSchema = z.looseObject({
  timestamp: z.string(),
  label: z.string(),
  total: z.number(),
  counts: z.record(z.string(), z.number()),
});

export const HistogramReportSchema = z.looseObject({
  from: z.string(),
  to: z.string(),
  bucket: z.string(),
  total: z.number(),
  buckets: z.array(HistogramBucketSchema),
});

export const StringArraySchema = z.array(z.string());

export const ConfigFilterValuesSchema = z.looseObject({
  realms: z.array(z.string()),
  host_groups: z.array(z.string()),
  service_groups: z.array(z.string()),
});
export const AuthUserListSchema = z.array(AuthUserSchema);
export const DiscoveryRunListSchema = z.array(DiscoveryRunSchema);
export const HostStatusListSchema = z.array(HostStatusSchema);
export const ServiceStatusListSchema = z.array(ServiceStatusSchema);
export const DowntimeListSchema = z.array(DowntimeSchema);
export const RecurringDowntimeListSchema = z.array(RecurringDowntimeSchema);
export const CommentListSchema = z.array(CommentSchema);
export const AcknowledgementListSchema = z.array(AcknowledgementSchema);
export const ContactDowntimeListSchema = z.array(ContactDowntimeSchema);
export const ConfigRevisionListSchema = z.array(ConfigRevisionSchema);
export const PackManifestListSchema = z.array(PackManifestSchema);

// --- Enterprise APIs (SLA, Portals, Weather, Events, BP Rules, Forms/Drafts, Collectors) ---

export const SLAComplianceStatusSchema = z.enum(['met', 'warning', 'breached']);

export const SLABurnRateStatusSchema = z.enum(['ok', 'slow_burn', 'fast_burn', 'exhausted']);

export const SLABurnRateSummarySchema = z.looseObject({
  status: SLABurnRateStatusSchema,
  burn_rate_1h: z.number(),
  burn_rate_6h: z.number(),
  burn_rate_24h: z.number(),
  avail_1h_pct: z.number(),
  avail_6h_pct: z.number(),
  avail_24h_pct: z.number(),
  error_budget_total_sec: z.number(),
  error_budget_remaining_sec: z.number(),
  error_budget_consumed_pct: z.number(),
  hours_to_exhaustion: nullishToUndefined(z.number()),
  estimated_exhaustion_at: nullishToUndefined(z.string()),
});

export const SLAComplianceItemSchema = z.looseObject({
  object_type: ObjectTypeSchema,
  host_name: z.string(),
  service_desc: z.string().optional(),
  status: SLAComplianceStatusSchema,
  target_pct: z.number(),
  warning_threshold_pct: z.number(),
  actual_pct: z.number(),
  margin_pct: z.number(),
  total_seconds: z.number(),
  known_seconds: z.number(),
  unplanned_downtime_seconds: z.number(),
  error_budget_seconds: z.number(),
  downtime_budget_remaining_seconds: z.number(),
  scheduled_downtime_seconds: z.number(),
  indeterminate_seconds: z.number(),
  transitions: z.number(),
  window: z.string().optional(),
  period: z.string().optional(),
  configured: z.boolean(),
  burn_rate: nullishToUndefined(SLABurnRateSummarySchema),
});

export const SLAComplianceAlertSchema = z.looseObject({
  severity: z.enum(['critical', 'warning']),
  object_type: ObjectTypeSchema,
  host_name: z.string(),
  service_desc: z.string().optional(),
  target_pct: z.number(),
  actual_pct: z.number(),
  margin_pct: z.number(),
  message: z.string(),
});

export const SLAComplianceSummarySchema = z.looseObject({
  total: z.number(),
  met: z.number(),
  warning: z.number(),
  breached: z.number(),
});

export const SLAComplianceResponseSchema = z.looseObject({
  from: z.string(),
  to: z.string(),
  summary: SLAComplianceSummarySchema,
  items: nullishArray(SLAComplianceItemSchema),
  alerts: nullishArray(SLAComplianceAlertSchema),
});

export const SLADailyRollupPointSchema = z.looseObject({
  day: z.string(),
  object_type: ObjectTypeSchema,
  host_name: z.string(),
  service_desc: z.string().optional(),
  time_period: z.string().optional(),
  total_seconds: z.number(),
  available_seconds: z.number(),
  unplanned_downtime_seconds: z.number(),
  scheduled_downtime_seconds: z.number(),
  indeterminate_seconds: z.number(),
  transitions: z.number(),
});

export const SLATrendResponseSchema = z.looseObject({
  from: z.string(),
  to: z.string(),
  window: z.string(),
  points: nullishArray(SLADailyRollupPointSchema),
});

export const SavedViewKindSchema = z.enum(['portal', 'list', 'events', 'weather']);
export const ShareScopeSchema = z.enum(['private', 'groups', 'all']);
export const ShareAccessSchema = z.enum(['view', 'edit']);

export const SavedViewSchema = z.looseObject({
  id: z.string(),
  name: z.string(),
  description: z.string().optional(),
  kind: SavedViewKindSchema,
  owner: z.string(),
  team: z.string().optional(),
  shared: z.boolean(),
  share_scope: ShareScopeSchema.optional(),
  share_groups: nullishToUndefined(z.array(z.string())),
  share_access: ShareAccessSchema.optional(),
  default_for_team: z.boolean().optional(),
  filters: z
    .record(z.string(), z.unknown())
    .nullish()
    .transform((v) => v ?? {}),
  layout: z
    .record(z.string(), z.unknown())
    .nullish()
    .transform((v) => v ?? {}),
  created_at: z.string(),
  updated_at: z.string(),
});

export const SavedViewListSchema = z.array(SavedViewSchema);

export const DefaultSavedViewResponseSchema = z.looseObject({
  view: SavedViewSchema.nullable().default(null),
});

export const PerfdataBatchSeriesSchema = z.looseObject({
  host: z.string(),
  service: z.string().optional(),
  metric: z.string(),
  label: z.string(),
  points: nullishArray(PerfdataPointSchema),
});

export const PerfdataBatchResponseSchema = z.looseObject({
  from: z.string(),
  to: z.string(),
  series: nullishArray(PerfdataBatchSeriesSchema),
});

export const WeatherGroupBySchema = z.enum([
  'realm',
  'hostgroup',
  'servicegroup',
  'business_impact',
]);

export const WeatherTileSchema = z.looseObject({
  key: z.string(),
  group_by: WeatherGroupBySchema,
  weather: z.enum(['sun', 'partly_cloudy', 'cloudy', 'storm', 'pending']),
  worst_state: z.string(),
  health_pct: z.number(),
  hosts_total: z.number(),
  hosts_up: z.number(),
  hosts_down: z.number(),
  hosts_pending: z.number().default(0),
  services_total: z.number(),
  services_ok: z.number(),
  services_warning: z.number(),
  services_critical: z.number(),
  services_unknown: z.number(),
  services_pending: z.number().default(0),
  root_problems: z.number(),
  unhandled_critical: z.number().default(0),
  unhandled_warning: z.number().default(0),
  handled_problems: z.number().default(0),
  acknowledged: z.number(),
  in_downtime: z.number(),
  max_business_impact: z.number(),
});

export const WeatherResponseSchema = z.looseObject({
  group_by: WeatherGroupBySchema,
  generated_at: z.string(),
  tiles: nullishArray(WeatherTileSchema),
});

export const ExploreAddressSchema = z.looseObject({
  host_name: z.string(),
  service_desc: z.string().optional(),
});

export const ExploreObjectSchema = z.looseObject({
  host_name: z.string(),
  service_desc: z.string().optional(),
  display_name: z.string().optional(),
  realm: z.string(),
  state: z.string(),
  state_type: StateTypeSchema,
  output: z.string(),
  since: z.string().optional(),
  last_check: z.string().optional(),
  acknowledged: z.boolean(),
  in_downtime: z.boolean(),
  flapping: z.boolean(),
  is_problem: z.boolean(),
  is_impact: z.boolean(),
});

export const ExploreNodeSchema = z.looseObject({
  ...WeatherTileSchema.shape,
  group_by: z.string(),
  hosts_unreachable: z.number(),
  unhandled: z.number(),
  impacts: z.number(),
  problem_since: z.string().optional(),
  latest_problem_at: z.string().optional(),
  object: ExploreObjectSchema.optional(),
});

export const ExploreLevelSchema = z.enum([
  'realm',
  'hostgroup',
  'servicegroup',
  'business_impact',
  'check',
  'host',
  'service',
]);

export const ExploreResponseSchema = z.looseObject({
  group_by: ExploreLevelSchema,
  total: z.number(),
  summary: ExploreNodeSchema,
  items: z.array(ExploreNodeSchema),
  limit: z.number(),
  offset: z.number(),
  generated_at: z.string(),
});

export const ProblemGroupBySchema = z.enum([
  'symptom',
  'check',
  'host',
  'hostgroup',
  'servicegroup',
  'realm',
]);

const ProblemCommonSchema = z.looseObject({
  realms: z.array(z.string()),
  host_groups: z.array(z.string()),
  service_groups: z.array(z.string()),
});

export const ProblemGroupSchema = z.looseObject({
  key: z.string(),
  group_by: z.string(),
  service_desc: z.string().optional(),
  state: z.string(),
  output: z.string(),
  total: z.number(),
  unhandled: z.number(),
  acknowledged: z.number(),
  in_downtime: z.number(),
  hosts: z.number(),
  impacts: z.number(),
  max_business_impact: z.number(),
  first_started_at: z.string().optional(),
  last_started_at: z.string().optional(),
  common: ProblemCommonSchema,
  samples: z.array(ExploreAddressSchema),
});

export const ProblemGroupsResponseSchema = z.looseObject({
  group_by: ProblemGroupBySchema,
  total: z.number(),
  problems: z.number(),
  unhandled: z.number(),
  states: z.record(z.string(), z.number()),
  items: z.array(ProblemGroupSchema),
  limit: z.number(),
  offset: z.number(),
  generated_at: z.string(),
});

const DiagnosisObjectsSchema = z.looseObject({
  total: z.number(),
  items: z.array(ExploreObjectSchema),
});

export const DiagnosisFindingSchema = z.looseObject({
  // A newer server may find more: the console leaves out what it has no words for.
  code: z.string(),
  level: z.enum(['cause', 'clue', 'fact']),
  object: ExploreAddressSchema.optional(),
  state: z.string().optional(),
  name: z.string().optional(),
  count: z.number().optional(),
  value: z.number().optional(),
  limit: z.number().optional(),
  unit: z.string().optional(),
  at: z.string().optional(),
});

export const DiagnosisMeasureSchema = z.looseObject({
  label: z.string(),
  value: z.number(),
  unit: z.string().optional(),
  warn: z.number().optional(),
  crit: z.number().optional(),
  min: z.number().optional(),
  max: z.number().optional(),
  level: z.enum(['critical', 'warning', 'ok']),
});

export const DiagnosisEventSchema = z.looseObject({
  at: z.string(),
  kind: z.enum(['state', 'config']),
  object: ExploreAddressSchema.optional(),
  state: z.string().optional(),
  hard: z.boolean(),
  text: z.string().optional(),
  author: z.string().optional(),
  target: z.boolean(),
});

export const DiagnosisSchema = z.looseObject({
  target: z.looseObject({
    ...ExploreObjectSchema.shape,
    attempt: z.number(),
    max_attempts: z.number(),
    effective_business_impact: z.number(),
    host_groups: z.array(z.string()),
    service_groups: z.array(z.string()),
    check_command: z.string().optional(),
    bp_rule: z.string().optional(),
    notes: z.string().optional(),
    notes_url: z.string().optional(),
    action_url: z.string().optional(),
  }),
  healthy: z.boolean(),
  since: z.string().optional(),
  findings: z.array(DiagnosisFindingSchema),
  chain: z.array(ExploreObjectSchema),
  measures: z.array(DiagnosisMeasureSchema),
  impacts: DiagnosisObjectsSchema,
  similar: z.looseObject({
    ...DiagnosisObjectsSchema.shape,
    symptom: z.string().optional(),
    common: ProblemCommonSchema,
  }),
  same_time: DiagnosisObjectsSchema,
  events: z.array(DiagnosisEventSchema),
});

/** What became of a command about many problems at once. */
export const ProblemCommandResponseSchema = z.object({
  matched: z.number(),
  succeeded: z.number(),
  failed: z.number(),
  skipped: z.number(),
  errors: z.array(z.string()),
});

export const ConsoleEventSchema = z.looseObject({
  id: z.string(),
  kind: z.enum(['problem', 'state_change', 'notification']),
  object_type: ObjectTypeSchema,
  host_name: z.string(),
  service_desc: z.string().optional(),
  state: z.string(),
  state_type: z.string().optional(),
  realm: z.string().optional(),
  message: z.string(),
  is_root_problem: z.boolean().optional(),
  acknowledged: z.boolean().optional(),
  in_downtime: z.boolean().optional(),
  business_impact: z.number().optional(),
  occurred_at: z.string(),
});

export const EventConsoleResponseSchema = z.looseObject({
  total: z.number(),
  open_problems_count: z.number().default(0),
  next_cursor: z.string().default(''),
  has_more: z.boolean().optional(),
  events: nullishArray(ConsoleEventSchema),
});

export const BPRuleDependencySchema = z.looseObject({
  host_name: z.string(),
  service_desc: z.string().optional(),
  state: z.string(),
});

export const BPRulePreviewResponseSchema = z.looseObject({
  normalized: z.string(),
  state: z.string(),
  explanation: z.string(),
  dependencies: nullishArray(BPRuleDependencySchema),
  resolved_refs: nullishToUndefined(z.record(z.string(), nullishArray(BPRuleDependencySchema))),
  generated_cfg: z.string(),
});

export const FormFieldSchemaSchema = z.looseObject({
  key: z.string(),
  label: z.string(),
  kind: z.enum(['text', 'number', 'select', 'csv', 'template']),
  required: z.boolean().optional(),
  placeholder: z.string().optional(),
  help: z.string().optional(),
  options: nullishToUndefined(z.array(z.string())),
});

export const ConfigObjectSchemaResponseSchema = z.looseObject({
  schemas: z.record(z.string(), z.array(FormFieldSchemaSchema)),
  templates: z.looseObject({
    host: nullishToUndefined(z.array(z.string())),
    service: nullishToUndefined(z.array(z.string())),
    contact: nullishToUndefined(z.array(z.string())),
  }),
  time_periods: nullishArray(z.string()),
  contacts: nullishArray(z.string()),
  contact_groups: nullishArray(z.string()),
  realms: nullishArray(z.string()),
});

export const FieldProvenanceSchema = z.looseObject({
  key: z.string(),
  value: z.string(),
  source_type: z.enum(['local', 'template']),
  source_name: z.string(),
  file: z.string().optional(),
  line: z.number().optional(),
});

export const ObjectProvenanceSchema = z.looseObject({
  type: z.string(),
  name: z.string(),
  host_name: z.string().optional(),
  file: z.string(),
  line: z.number(),
  templates: nullishArray(z.string()),
  fields: nullishArray(FieldProvenanceSchema),
});

export const RenderBlockResponseSchema = z.looseObject({
  path: z.string(),
  matched: z.boolean(),
  previous_content: z.string(),
  content: z.string(),
  expected_sha256: z.string(),
  diff: z.string(),
});

export const ConfigDraftChangeSchema = z.looseObject({
  path: z.string(),
  action: z.enum(['upsert', 'delete']),
  content: z.string().optional(),
  previous_content: z.string().optional(),
  expected_sha256: z.string().optional(),
  summary: z.string().optional(),
});

export const ConfigDraftSchema = z.looseObject({
  id: z.string(),
  title: z.string(),
  description: z.string().optional(),
  author: z.string(),
  delegated_contact: z.string().optional(),
  status: z.enum(['draft', 'pending_review', 'applied', 'discarded']),
  changes: nullishArray(ConfigDraftChangeSchema),
  reviewer: z.string().optional(),
  review_note: z.string().optional(),
  created_at: z.string(),
  updated_at: z.string(),
  applied_at: z.string().nullable().optional(),
});

export const ConfigDraftListSchema = z.array(ConfigDraftSchema);

export const ConfigDraftDiffEntrySchema = z.looseObject({
  path: z.string(),
  action: z.string(),
  diff: z.string(),
});

export const DraftValidationResponseSchema = z.looseObject({
  draft_id: z.string(),
  valid: z.boolean(),
  errors: nullishArray(ValidationIssueSchema),
  warnings: nullishArray(ValidationIssueSchema),
  counts: z
    .record(z.string(), z.number())
    .nullish()
    .transform((v) => v ?? {}),
  diffs: nullishArray(ConfigDraftDiffEntrySchema),
});

export const ApplyConfigDraftResponseSchema = z.looseObject({
  ok: z.boolean(),
  draft: ConfigDraftSchema,
  applied_paths: nullishArray(z.string()),
});

export const CollectorSourceSchema = z.looseObject({
  name: z.string(),
  source_type: z.string(),
  address: z.string(),
  credentials_env: z.string().optional(),
  credentials_file: z.string().optional(),
  interval: z.number(),
  rules: nullishToUndefined(z.array(z.string())),
  output_file: z.string().optional(),
  realm: z.string().optional(),
  enabled: z.boolean(),
  options: nullishToUndefined(z.record(z.string(), z.string())),
});

export const CollectorRunSchema = z.looseObject({
  id: z.string(),
  source_name: z.string(),
  source_type: z.string(),
  status: z.enum(['ok', 'error']),
  assets_seen: z.number(),
  added_count: z.number(),
  changed_count: z.number(),
  missing_count: z.number(),
  draft_id: z.string().optional(),
  error_message: z.string().optional(),
  details: nullishToUndefined(z.record(z.string(), z.unknown())),
  started_at: z.string(),
  completed_at: z.string(),
});

export const CollectorRunListSchema = z.array(CollectorRunSchema);

export const SourceListItemSchema = z.looseObject({
  source: CollectorSourceSchema,
  last_run: nullishToUndefined(CollectorRunSchema),
});

export const SourceListSchema = z.array(SourceListItemSchema);

export const SourceSyncOutcomeSchema = z.looseObject({
  run: CollectorRunSchema,
  added_assets: nullishArray(z.string()),
  changed_assets: nullishArray(z.string()),
  missing_assets: nullishArray(z.string()),
  proposed_path: z.string().optional(),
  proposed_cfg: z.string().optional(),
  diff: z.string().optional(),
  draft: nullishToUndefined(ConfigDraftSchema),
});

export const HostAnalysisResultSchema = z.looseObject({
  host_name: z.string(),
  address: z.string(),
  protocol: z.string(),
  detected_os: z.string(),
  system_description: z.string().optional(),
  discovered_disks: nullishArray(z.string()),
  discovered_services: nullishArray(z.string()),
  interfaces: nullishArray(z.string()),
  suggested_templates: nullishArray(z.string()),
  suggested_packs: nullishArray(z.string()),
  generated_cfg: z.string(),
});

// Compile-time assertions verifying every Zod output type is assignable to its domain TS type
// and generated OpenAPI schema type.
type _OpenAPISchemas = components['schemas'];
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
  _AssertAssignable<z.output<typeof BulkCommandResultSchema>, BulkCommandResult>,
  _AssertAssignable<z.output<typeof BulkCommandResponseSchema>, BulkCommandResponse>,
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
  _AssertAssignable<z.output<typeof GroupDowntimeResponseSchema>, GroupDowntimeResponse>,
  _AssertAssignable<z.output<typeof RecurringDowntimeSchema>, RecurringDowntime>,
  _AssertAssignable<z.output<typeof RecurringDowntimeOccurrenceSchema>, RecurringDowntimeOccurrence>,
  _AssertAssignable<
    z.output<typeof RecurringDowntimePreviewResponseSchema>,
    RecurringDowntimePreviewResponse
  >,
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
  _AssertAssignable<z.output<typeof ResyncDaemonResponseSchema>, ResyncDaemonResponse>,
  _AssertAssignable<
    z.output<typeof ResyncDaemonResponseSchema>,
    _OpenAPISchemas['ResyncDaemonResponse']
  >,
  _AssertAssignable<z.output<typeof SimulatedContactRouteSchema>, SimulatedContactRoute>,
  _AssertAssignable<
    z.output<typeof NotificationSimulateRequestSchema>,
    NotificationSimulateRequest
  >,
  _AssertAssignable<
    z.output<typeof NotificationSimulateRequestSchema>,
    _OpenAPISchemas['NotificationSimulateRequest']
  >,
  _AssertAssignable<
    z.output<typeof NotificationSimulationResultSchema>,
    NotificationSimulationResult
  >,
  _AssertAssignable<
    z.output<typeof NotificationSimulationResultSchema>,
    _OpenAPISchemas['NotificationSimulationResult']
  >,
  _AssertAssignable<z.output<typeof NotificationTestResponseSchema>, NotificationTestResponse>,
  _AssertAssignable<
    z.output<typeof NotificationTestResponseSchema>,
    _OpenAPISchemas['NotificationTestResponse']
  >,
  _AssertAssignable<z.output<typeof CheckInspectRequestSchema>, CheckInspectRequest>,
  _AssertAssignable<z.output<typeof CheckMacroResolutionSchema>, CheckMacroResolution>,
  _AssertAssignable<z.output<typeof CheckInspectResponseSchema>, CheckInspectResponse>,
  _AssertAssignable<z.output<typeof CheckTestRequestSchema>, CheckTestRequest>,
  _AssertAssignable<z.output<typeof CheckPerfdataMetricSchema>, CheckPerfdataMetric>,
  _AssertAssignable<z.output<typeof CheckTestResponseSchema>, CheckTestResponse>,
  _AssertAssignable<
    z.output<typeof CheckTestResponseSchema>,
    _OpenAPISchemas['CheckTestResponse']
  >,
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
  _AssertAssignable<z.output<typeof AvailabilityEntrySchema>, AvailabilityEntry>,
  _AssertAssignable<z.output<typeof AvailabilityReportSchema>, AvailabilityReport>,
  _AssertAssignable<z.output<typeof AlertSummaryEntrySchema>, AlertSummaryEntry>,
  _AssertAssignable<z.output<typeof AlertSummaryReportSchema>, AlertSummaryReport>,
  _AssertAssignable<z.output<typeof HistogramBucketSchema>, HistogramBucket>,
  _AssertAssignable<z.output<typeof HistogramReportSchema>, HistogramReport>,
  _AssertAssignable<z.output<typeof DiscoveryRuleSchema>, DiscoveryRule>,
  _AssertAssignable<z.output<typeof DiscoveryRuleSchema>, _OpenAPISchemas['DiscoveryRule']>,
  _AssertAssignable<z.output<typeof SLABurnRateSummarySchema>, SLABurnRateSummary>,
  _AssertAssignable<z.output<typeof SLAComplianceItemSchema>, SLAComplianceItem>,
  _AssertAssignable<z.output<typeof SLAComplianceAlertSchema>, SLAComplianceAlert>,
  _AssertAssignable<z.output<typeof SLAComplianceResponseSchema>, SLAComplianceResponse>,
  _AssertAssignable<
    z.output<typeof SLAComplianceResponseSchema>,
    _OpenAPISchemas['ComplianceResult']
  >,
  _AssertAssignable<z.output<typeof SLADailyRollupPointSchema>, SLADailyRollupPoint>,
  _AssertAssignable<z.output<typeof SLATrendResponseSchema>, SLATrendResponse>,
  _AssertAssignable<z.output<typeof SLATrendResponseSchema>, _OpenAPISchemas['SLATrendResponse']>,
  _AssertAssignable<z.output<typeof SavedViewSchema>, SavedView>,
  _AssertAssignable<z.output<typeof SavedViewSchema>, _OpenAPISchemas['SavedView']>,
  _AssertAssignable<z.output<typeof DefaultSavedViewResponseSchema>, DefaultSavedViewResponse>,
  _AssertAssignable<
    z.output<typeof DefaultSavedViewResponseSchema>,
    _OpenAPISchemas['DefaultSavedViewResponse']
  >,
  _AssertAssignable<z.output<typeof PerfdataBatchSeriesSchema>, PerfdataBatchSeries>,
  _AssertAssignable<z.output<typeof PerfdataBatchResponseSchema>, PerfdataBatchResponse>,
  _AssertAssignable<
    z.output<typeof PerfdataBatchResponseSchema>,
    _OpenAPISchemas['PerfdataBatchResponse']
  >,
  _AssertAssignable<z.output<typeof WeatherTileSchema>, WeatherTile>,
  _AssertAssignable<z.output<typeof WeatherResponseSchema>, WeatherResponse>,
  _AssertAssignable<z.output<typeof WeatherResponseSchema>, _OpenAPISchemas['WeatherResponse']>,
  _AssertAssignable<z.output<typeof ConsoleEventSchema>, ConsoleEvent>,
  _AssertAssignable<z.output<typeof EventConsoleResponseSchema>, EventConsoleResponse>,
  _AssertAssignable<
    z.output<typeof EventConsoleResponseSchema>,
    _OpenAPISchemas['EventConsoleResponse']
  >,
  _AssertAssignable<z.output<typeof BPRulePreviewResponseSchema>, BPRulePreviewResponse>,
  _AssertAssignable<
    z.output<typeof BPRulePreviewResponseSchema>,
    _OpenAPISchemas['BPRulePreview']
  >,
  _AssertAssignable<z.output<typeof FormFieldSchemaSchema>, FormFieldSchema>,
  _AssertAssignable<z.output<typeof ConfigObjectSchemaResponseSchema>, ConfigObjectSchemaResponse>,
  _AssertAssignable<
    z.output<typeof ConfigObjectSchemaResponseSchema>,
    _OpenAPISchemas['ConfigObjectSchemaResponse']
  >,
  _AssertAssignable<z.output<typeof FieldProvenanceSchema>, FieldProvenance>,
  _AssertAssignable<z.output<typeof ObjectProvenanceSchema>, ObjectProvenance>,
  _AssertAssignable<
    z.output<typeof ObjectProvenanceSchema>,
    _OpenAPISchemas['ObjectProvenance']
  >,
  _AssertAssignable<z.output<typeof RenderBlockResponseSchema>, RenderBlockResponse>,
  _AssertAssignable<
    z.output<typeof RenderBlockResponseSchema>,
    _OpenAPISchemas['RenderConfigBlockResponse']
  >,
  _AssertAssignable<z.output<typeof ConfigDraftChangeSchema>, ConfigDraftChange>,
  _AssertAssignable<z.output<typeof ConfigDraftSchema>, ConfigDraft>,
  _AssertAssignable<z.output<typeof ConfigDraftSchema>, _OpenAPISchemas['ConfigDraft']>,
  _AssertAssignable<z.output<typeof DraftValidationResponseSchema>, DraftValidationResponse>,
  _AssertAssignable<
    _OpenAPISchemas['ValidateConfigDraftResponse'],
    DraftValidationResponse
  >,
  _AssertAssignable<z.output<typeof ApplyConfigDraftResponseSchema>, ApplyConfigDraftResponse>,
  _AssertAssignable<
    z.output<typeof ApplyConfigDraftResponseSchema>,
    _OpenAPISchemas['ApplyConfigDraftResponse']
  >,
  _AssertAssignable<z.output<typeof CollectorSourceSchema>, CollectorSource>,
  _AssertAssignable<z.output<typeof CollectorRunSchema>, CollectorRun>,
  _AssertAssignable<z.output<typeof CollectorRunSchema>, _OpenAPISchemas['CollectorRun']>,
  _AssertAssignable<z.output<typeof SourceListItemSchema>, SourceListItem>,
  _AssertAssignable<
    z.output<typeof SourceListItemSchema>,
    _OpenAPISchemas['CollectorSourceView']
  >,
  _AssertAssignable<z.output<typeof SourceSyncOutcomeSchema>, SourceSyncOutcome>,
  _AssertAssignable<z.output<typeof SourceSyncOutcomeSchema>, _OpenAPISchemas['SyncOutcome']>,
  _AssertAssignable<z.output<typeof HostAnalysisResultSchema>, HostAnalysisResult>,
  _AssertAssignable<z.output<typeof ConfigFilterValuesSchema>, _OpenAPISchemas['ConfigFilterValues']>,
  _AssertAssignable<
    z.output<typeof HostAnalysisResultSchema>,
    _OpenAPISchemas['HostAnalysisResult']
  >,
];
export type SchemaTypeAlignmentVerified = _SchemaTypeAlignment;
