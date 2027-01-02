// SPDX-License-Identifier: AGPL-3.0-or-later

import type { components, paths } from './openapi.generated';

type Schemas = components['schemas'];
type MakeOptional<T, K extends keyof T> = Omit<T, K> & Partial<Pick<T, K>>;

export type ObjectType = Schemas['ObjectType'];
export type UserRole = Schemas['User']['role'];
export type HostState = Schemas['HostState'];
export type ServiceState = Schemas['ServiceState'];
export type StateType = Schemas['StateType'];
export type DaemonRole = Schemas['DaemonRole'];
export type DaemonStats = Schemas['DaemonStats'];
export type ImpactGraphEdgeKind = Schemas['ImpactGraphEdge']['kind'];
export type MigrationSeverity = Schemas['MigrationItem']['severity'];

/**
 * Console/API user returned by both session endpoints (`UserSummary`) and
 * admin user-management endpoints (`User`).
 */
export type AuthUser = Schemas['UserSummary'] &
  Partial<Omit<Schemas['User'], keyof Schemas['UserSummary']>>;

export type LoginResponse = Omit<Schemas['LoginResponse'], 'user'> & {
  user: AuthUser;
};

export type SessionResponse = Omit<Schemas['SessionResponse'], 'user'> & {
  user: AuthUser | null;
};

export type StreamTicketResponse = Schemas['StreamTicketResponse'];

export type CommandOkResponse = Schemas['OkResponse'];

export type StateTypeFilter = 'soft' | 'hard';

export type BulkCommandAction =
  | 'acknowledge'
  | 'downtime'
  | 'force_check'
  | 'enable_notifications'
  | 'disable_notifications'
  | 'enable_checks'
  | 'disable_checks';

export type BulkCommandResultStatus = 'ok' | 'failed' | 'denied';

export interface BulkCommandTarget {
  host_name: string;
  service_desc?: string;
}

export interface BulkCommandRequest {
  action: BulkCommandAction;
  targets: BulkCommandTarget[];
  comment?: string;
  sticky?: boolean;
  notify?: boolean;
  persistent?: boolean;
  expire_time?: string | null;
  start_time?: string | null;
  end_time?: string | null;
  duration_sec?: number | null;
  duration?: number;
  fixed?: boolean | null;
}

export interface BulkCommandResult {
  host_name: string;
  service_desc?: string;
  status: BulkCommandResultStatus;
  error?: string;
}

export interface BulkCommandResponse {
  action: BulkCommandAction;
  requested: number;
  succeeded: number;
  failed: number;
  denied: number;
  results: BulkCommandResult[];
}

export interface CsvExportResult {
  blob: Blob;
  truncated: boolean;
  rowCount: number;
}

export type PaginatedResponse<T> = Omit<Schemas['PaginatedResponse'], 'items'> & {
  items: T[];
};

export type ValidationIssue = MakeOptional<Schemas['ValidationIssue'], 'severity' | 'object'>;

export type ProblemDetails = Omit<
  MakeOptional<Schemas['ProblemDetails'], 'type' | 'title'>,
  'errors'
> & {
  errors?: ValidationIssue[];
};

export type CreateUserRequest = Schemas['CreateUserRequest'];

export type UpdateUserRequest = Schemas['UpdateUserRequest'];

export type DiscoveryHostResult = Omit<Schemas['DiscoveryHostResult'], 'config_host_name'> & {
  config_host_name?: string;
};

export type DiscoveryRun = Omit<Schemas['DiscoveryRun'], 'results'> & {
  results: DiscoveryHostResult[];
};

export type DiscoveryScanRequest = Schemas['DiscoveryScanRequest'];

export type PerfMetric = Schemas['PerfMetric'];

export type HostStatus = MakeOptional<
  Schemas['HostStatus'],
  'last_hard_state' | 'notification_number' | 'downtime_depth' | 'event_handler_enabled'
>;

export type ServiceStatus = MakeOptional<
  Schemas['ServiceStatus'],
  'last_hard_state' | 'notification_number' | 'downtime_depth' | 'event_handler_enabled'
>;

export type ProblemSummary = Schemas['ProblemSummary'];

export type OverviewStats = Schemas['OverviewStats'];

export type DaemonInfo = Schemas['DaemonInfo'];

export type TopologySnapshot = Schemas['TopologySnapshot'];

export type ResyncDaemonResponse = Schemas['ResyncDaemonResponse'];

export type NotificationSimulateRequest = Schemas['NotificationSimulateRequest'];

export type SimulatedContactRoute = Schemas['SimulatedContactRoute'];

export type NotificationSimulationResult = Schemas['NotificationSimulationResult'];

export type NotificationTestRequest = Schemas['NotificationTestRequest'];

export type NotificationTestResponse = Schemas['NotificationTestResponse'];

export interface CheckInspectRequest {
  host_name: string;
  service_desc?: string;
  command_override?: string;
}

export interface CheckMacroResolution {
  token: string;
  source: string;
  value: string;
  redacted: boolean;
}

export interface CheckInspectResponse {
  host_name: string;
  service_desc?: string;
  object_type: ObjectType;
  command_name: string;
  command_line_redacted: string;
  resolved_argv_redacted: string[];
  macros: CheckMacroResolution[];
  is_builtin: boolean;
  builtin_plugin?: string;
  can_test_builtin: boolean;
  check_interval: string;
  retry_interval: string;
  max_check_attempts: number;
  check_period: string;
  active_checks_enabled: boolean;
  passive_checks_enabled: boolean;
  poller_tag?: string;
  realm: string;
}

export interface CheckTestRequest {
  host_name: string;
  service_desc?: string;
  command_override?: string;
  timeout_sec?: number;
}

export type CheckPerfdataStatus = 'ok' | 'warning' | 'critical';

export interface CheckPerfdataMetric {
  label: string;
  value: number;
  uom?: string;
  warn?: number;
  crit?: number;
  min?: number;
  max?: number;
  status: CheckPerfdataStatus;
}

export interface CheckTestResponse {
  ok: boolean;
  exit_code: number;
  state: string;
  blocked_by_policy?: boolean;
  duration_ms: number;
  output: string;
  long_output: string;
  resolved_argv: string[];
  command_name: string;
  builtin_plugin: string;
  perfdata: CheckPerfdataMetric[];
}

export type ImpactGraphNode = Schemas['ImpactGraphNode'];

export type ImpactGraphEdge = Schemas['ImpactGraphEdge'];

export type ImpactGraphData = Schemas['ImpactGraphResponse'];

export type PerfdataPoint = Schemas['PerfdataPoint'];

export type PerfdataResponse = Schemas['PerfdataResponse'];

export type Downtime = Schemas['Downtime'];

export type GroupDowntimeTargetType = 'hostgroup' | 'servicegroup' | 'realm';

export type RecurringDowntimeTargetType =
  | 'host'
  | 'service'
  | 'hostgroup'
  | 'servicegroup'
  | 'realm';

export type RecurringScheduleKind = 'daily' | 'weekly' | 'monthly';

export interface GroupDowntimeRequest {
  target_type: GroupDowntimeTargetType;
  target_name: string;
  include_services?: boolean;
  start_time?: string | null;
  end_time?: string | null;
  fixed?: boolean | null;
  duration?: number;
  comment: string;
  propagate?: boolean;
}

export interface GroupDowntimeResponse {
  target_type: string;
  target_name: string;
  scheduled: number;
  failed: number;
  denied: number;
}

export interface RecurringDowntime {
  id: string;
  name: string;
  target_type: RecurringDowntimeTargetType;
  host_name?: string;
  service_desc?: string;
  target_name?: string;
  include_services?: boolean;
  schedule_kind: RecurringScheduleKind;
  weekdays?: number[];
  day_of_month?: number;
  start_hour: number;
  start_minute: number;
  duration_minutes: number;
  timezone: string;
  fixed: boolean;
  comment: string;
  author: string;
  enabled: boolean;
  next_occurrences?: string[];
  created_at: string;
  updated_at: string;
}

export interface RecurringDowntimeRequest {
  name: string;
  target_type: RecurringDowntimeTargetType;
  host_name?: string;
  service_desc?: string;
  target_name?: string;
  include_services?: boolean;
  schedule_kind: RecurringScheduleKind;
  weekdays?: number[];
  day_of_month?: number;
  start_hour: number;
  start_minute: number;
  duration_minutes: number;
  timezone?: string;
  fixed?: boolean | null;
  comment?: string;
  enabled?: boolean | null;
}

export interface RecurringDowntimePreviewRequest {
  schedule_kind: RecurringScheduleKind;
  weekdays?: number[];
  day_of_month?: number;
  start_hour: number;
  start_minute: number;
  duration_minutes: number;
  timezone?: string;
  count?: number;
}

export interface RecurringDowntimeOccurrence {
  start_time: string;
  end_time: string;
}

export interface RecurringDowntimePreviewResponse {
  timezone: string;
  occurrences: RecurringDowntimeOccurrence[];
}

export type Acknowledgement = Schemas['Acknowledgement'];

export type Comment = Schemas['Comment'];

export type StateHistoryEntry = Omit<Schemas['StateHistoryEntry'], 'state_type'> & {
  state_type: number;
};

export type NotificationLogEntry = Schemas['NotificationLogEntry'];

export type AuditEntry = Omit<Schemas['AuditEntry'], 'details'> & {
  details?: Record<string, unknown> | unknown[] | string | number | boolean | null;
};

export type HistoryEntry = StateHistoryEntry | NotificationLogEntry | AuditEntry;

export type PaginatedHistoryResponse = Omit<Schemas['PaginatedHistoryResponse'], 'items'> & {
  items: HistoryEntry[];
};

export type HostDetailResponse = Omit<Schemas['HostDetailResponse'], 'host' | 'services'> & {
  host: HostStatus;
  services: ServiceStatus[];
};

export type ServiceDetailResponse = Omit<Schemas['ServiceDetailResponse'], 'service'> & {
  service: ServiceStatus;
};

export type ValidationResult = Omit<
  MakeOptional<Schemas['ValidationResult'], 'errors' | 'warnings' | 'counts'>,
  'errors' | 'warnings'
> & {
  errors?: ValidationIssue[];
  warnings?: ValidationIssue[];
};

export type OIDCConfigResponse = Schemas['OIDCConfigResponse'];

export type ContactDowntime = Schemas['ContactDowntime'];

export type ScheduleContactDowntimeRequest = Schemas['ScheduleContactDowntimeRequest'];

export type RawCommandResponse = Schemas['RawExternalCommandResponse'];

export type ReloadResponse = Schemas['ReloadResponse'];

export type ConfigFileEntry = Schemas['ConfigFileEntry'];

export type ConfigFilterValues = Schemas['ConfigFilterValues'];
export type ConfigFilesResponse = Schemas['ConfigFilesResponse'];

export type SaveConfigFileRequest = Schemas['SaveConfigFileRequest'];

export type SaveConfigFileResponse = Schemas['SaveConfigFileResponse'];

export type ConfigRevision = Schemas['ConfigRevision'];

export type RollbackRevisionResponse = Schemas['RollbackConfigResponse'];

export type MigrationItem = Schemas['MigrationItem'];

export type MigratedFile = Schemas['MigratedFile'];

export type MigrationReport = Omit<Schemas['MigrationReport'], 'validation'> & {
  validation: ValidationResult;
};

export type MigrateConfigRequest = Partial<Schemas['MigrateConfigRequest']>;

export type MigrateConfigResponse = Omit<Schemas['MigrateConfigResponse'], 'report'> & {
  report: MigrationReport;
};

export type PackManifest = Schemas['PackManifest'];

export type InstallPackRequest = NonNullable<
  paths['/api/v1/packs/{name}/install']['post']['requestBody']
>['content']['application/json'];

export type InstallPackResponse = Schemas['InstallPackResponse'];

export interface EffectiveRetentionPolicy {
  perfdata_days: number;
  hourly_rollup_days: number;
  history_days: number;
  notification_days: number;
  audit_days: number;
  comments_days: number;
  output_dict_days: number;
}

export type RetentionStats = Omit<Schemas['RetentionStats'], 'effective_policy'> & {
  effective_policy?: EffectiveRetentionPolicy;
};

export type RetentionPruneRequest = Schemas['MaintenancePruneRequest'];

export type AvailabilityEntry = Schemas['AvailabilityEntry'];

export type AvailabilityReport = Schemas['AvailabilityReport'];

export type AlertSummaryEntry = Schemas['AlertSummaryEntry'];

export type AlertSummaryReport = Schemas['AlertSummaryReport'];

export type HistogramBucket = Schemas['HistogramBucket'];

export type HistogramReport = Schemas['HistogramReport'];

export type SLABurnRateStatus = 'ok' | 'slow_burn' | 'fast_burn' | 'exhausted';

export interface SLABurnRateSummary {
  status: SLABurnRateStatus;
  burn_rate_1h: number;
  burn_rate_6h: number;
  burn_rate_24h: number;
  avail_1h_pct: number;
  avail_6h_pct: number;
  avail_24h_pct: number;
  error_budget_total_sec: number;
  error_budget_remaining_sec: number;
  error_budget_consumed_pct: number;
  hours_to_exhaustion?: number;
  estimated_exhaustion_at?: string;
}

export type SLAReport = Omit<Schemas['SLAComplianceItem'], 'object_type' | 'burn_rate'> & {
  object_type: ObjectType;
  burn_rate?: SLABurnRateSummary;
};

export type PassiveCheckRequest = Schemas['PassiveCheckRequest'];

export type LivestatusCell =
  | string
  | number
  | boolean
  | null
  | Array<string | number | boolean | null>;

export type LivestatusResult = Omit<Schemas['LivestatusResult'], 'rows'> & {
  rows: LivestatusCell[][];
};

export type StreamEvent = Omit<Schemas['StreamEvent'], 'data'> & {
  data: Record<string, unknown>;
};

// --- Compiled configuration object browser types (`GET /api/v1/config`) ---
// Modeled after `internal/domain/objects.go` (`api/openapi.yaml` uses open object
// schemas on `/api/v1/config` items to stay resilient to custom object extensions).

export interface ConfigTimeRange {
  start_min: number;
  end_min: number;
}

export interface ConfigDateException {
  kind: string;
  year?: number;
  month?: number;
  day?: number;
  weekday?: number;
  nth?: number;
  end_year?: number;
  end_month?: number;
  end_day?: number;
  end_weekday?: number;
  end_nth?: number;
  skip_interval?: number;
  ranges?: ConfigTimeRange[];
  raw?: string;
}

export interface ConfigTimePeriod {
  name: string;
  alias?: string;
  weekdays?: Record<string, ConfigTimeRange[]>;
  exceptions?: ConfigDateException[];
  exclude?: string[];
}

export interface ConfigCommand {
  name: string;
  command_line: string;
}

export interface ConfigContact {
  name: string;
  alias?: string;
  email?: string;
  pager?: string;
  host_notification_period?: string;
  service_notification_period?: string;
  host_notification_options?: string[];
  service_notification_options?: string[];
  host_notification_commands?: string[];
  service_notification_commands?: string[];
  host_notifications_enabled?: boolean;
  service_notifications_enabled?: boolean;
  notification_ways?: string[];
  contact_groups?: string[];
  custom_vars?: Record<string, string>;
}

export interface NotificationWay {
  name: string;
  alias?: string;
  host_notification_period?: string;
  service_notification_period?: string;
  host_notification_options?: string[];
  service_notification_options?: string[];
  host_notification_commands?: string[];
  service_notification_commands?: string[];
  min_business_impact: number;
}

export interface ConfigTrigger {
  name: string;
  condition: string;
  action: string;
  target?: string;
  value: string;
  enabled: boolean;
}

export interface ConfigHost {
  name: string;
  display_name?: string;
  alias?: string;
  address: string;
  parents?: string[];
  host_groups?: string[];
  check_command?: string;
  check_period?: string;
  /** Go time.Duration serialized in nanoseconds. */
  check_interval?: number;
  /** Go time.Duration serialized in nanoseconds. */
  retry_interval?: number;
  max_check_attempts?: number;
  /** Go time.Duration serialized in nanoseconds. */
  check_timeout?: number;
  check_freshness?: boolean;
  /** Go time.Duration serialized in nanoseconds. */
  freshness_threshold?: number;
  active_checks_enabled?: boolean;
  passive_checks_enabled?: boolean;
  notifications_enabled?: boolean;
  /** Go time.Duration serialized in nanoseconds. */
  notification_interval?: number;
  notification_period?: string;
  notification_options?: string[];
  /** Go time.Duration serialized in nanoseconds. */
  first_notification_delay?: number;
  contacts?: string[];
  contact_groups?: string[];
  flap_detection_enabled?: boolean;
  flap_detection_options?: string[];
  stalking_options?: string[];
  initial_state?: string;
  low_flap_threshold?: number;
  high_flap_threshold?: number;
  business_impact?: number;
  realm?: string;
  event_handler?: string;
  event_handler_enabled?: boolean;
  check_modulations?: string[];
  result_modulations?: string[];
  business_impact_modulations?: string[];
  macro_modulations?: string[];
  triggers?: string[];
  notes?: string;
  notes_url?: string;
  action_url?: string;
  icon_image?: string;
  icon_image_alt?: string;
  statusmap_image?: string;
  coords_2d?: string;
  custom_vars?: Record<string, string>;
}

export interface ConfigService {
  host_name: string;
  description: string;
  display_name?: string;
  service_groups?: string[];
  check_command?: string;
  bp_rule?: string;
  check_period?: string;
  /** Go time.Duration serialized in nanoseconds. */
  check_interval?: number;
  /** Go time.Duration serialized in nanoseconds. */
  retry_interval?: number;
  max_check_attempts?: number;
  /** Go time.Duration serialized in nanoseconds. */
  check_timeout?: number;
  check_freshness?: boolean;
  /** Go time.Duration serialized in nanoseconds. */
  freshness_threshold?: number;
  active_checks_enabled?: boolean;
  passive_checks_enabled?: boolean;
  is_volatile?: boolean;
  notifications_enabled?: boolean;
  /** Go time.Duration serialized in nanoseconds. */
  notification_interval?: number;
  notification_period?: string;
  notification_options?: string[];
  /** Go time.Duration serialized in nanoseconds. */
  first_notification_delay?: number;
  contacts?: string[];
  contact_groups?: string[];
  flap_detection_enabled?: boolean;
  flap_detection_options?: string[];
  stalking_options?: string[];
  initial_state?: string;
  low_flap_threshold?: number;
  high_flap_threshold?: number;
  business_impact?: number;
  realm?: string;
  event_handler?: string;
  event_handler_enabled?: boolean;
  check_modulations?: string[];
  result_modulations?: string[];
  business_impact_modulations?: string[];
  macro_modulations?: string[];
  triggers?: string[];
  notes?: string;
  notes_url?: string;
  action_url?: string;
  icon_image?: string;
  icon_image_alt?: string;
  statusmap_image?: string;
  coords_2d?: string;
  custom_vars?: Record<string, string>;
}

export type ConfigRealm = Schemas['Realm'];

export interface ConfigHostDependency {
  host_name: string;
  dependent_host_name: string;
  execution_failure_criteria?: string[];
  notification_failure_criteria?: string[];
  dependency_period?: string;
  inherits_parent?: boolean;
}

export interface ConfigServiceDependency {
  host_name: string;
  service_description: string;
  dependent_host_name: string;
  dependent_service_description: string;
  execution_failure_criteria?: string[];
  notification_failure_criteria?: string[];
  dependency_period?: string;
  inherits_parent?: boolean;
}

export interface ConfigServiceEscalation {
  host_name: string;
  service_description: string;
  first_notification: number;
  last_notification: number;
  /** Go time.Duration serialized in nanoseconds. */
  notification_interval?: number;
  escalation_period?: string;
  escalation_options?: string[];
  contacts?: string[];
  contact_groups?: string[];
}

export interface CheckModulation {
  name: string;
  check_command: string;
  check_period: string;
}

export interface ResultModulation {
  name: string;
  exit_codes_match: number[];
  exit_code_modulation: number;
  modulation_period: string;
}

export interface BusinessImpactModulation {
  name: string;
  business_impact: number;
  modulation_period: string;
}

export interface MacroModulation {
  name: string;
  modulation_period: string;
  macros: Record<string, string>;
}

export type DiscoveryRule = Schemas['DiscoveryRule'];

export interface ConfigServiceKey {
  host_name: string;
  description: string;
}

export interface ConfigContactGroup {
  name: string;
  alias?: string;
  members?: string[];
  contactgroup_members?: string[];
}

export interface ConfigHostGroup {
  name: string;
  alias?: string;
  members?: string[];
  hostgroup_members?: string[];
}

export interface ConfigServiceGroup {
  name: string;
  alias?: string;
  members?: ConfigServiceKey[];
  servicegroup_members?: string[];
}

export interface ConfigHostEscalation {
  host_name: string;
  first_notification: number;
  last_notification: number;
  /** Go time.Duration serialized in nanoseconds. */
  notification_interval?: number;
  escalation_period?: string;
  escalation_options?: string[];
  contacts?: string[];
  contact_groups?: string[];
}

export interface ConfigObjectsResponse {
  hash: string;
  source: string;
  loaded_at: string;
  counts?: Record<string, number>;
  hosts?: ConfigHost[];
  services?: ConfigService[];
  commands?: ConfigCommand[];
  contacts?: ConfigContact[];
  contact_groups?: ConfigContactGroup[];
  host_groups?: ConfigHostGroup[];
  service_groups?: ConfigServiceGroup[];
  time_periods?: ConfigTimePeriod[];
  realms?: ConfigRealm[];
  host_dependencies?: ConfigHostDependency[];
  service_dependencies?: ConfigServiceDependency[];
  host_escalations?: ConfigHostEscalation[];
  service_escalations?: ConfigServiceEscalation[];
  check_modulations?: CheckModulation[];
  result_modulations?: ResultModulation[];
  business_impact_modulations?: BusinessImpactModulation[];
  macro_modulations?: MacroModulation[];
  discovery_rules?: DiscoveryRule[];
  notification_ways?: NotificationWay[];
  triggers?: ConfigTrigger[];
  user_macros?: Record<string, string>;
}

// Compile-time OpenAPI <-> TypeScript compatibility checks (zero runtime cost).
type _AssertAssignable<From, To> = From extends To ? true : never;
type _AssertKey<T, K extends PropertyKey> = K extends keyof T ? true : never;
type _OpenAPIConfig200 = paths['/api/v1/config']['get']['responses']['200']['content']['application/json'];
type _OpenAPIOIDCLoginQuery = NonNullable<
  paths['/api/v1/auth/oidc/login']['get']['parameters']['query']
>;
type _OpenAPICompatibilityChecks = [
  _AssertAssignable<Schemas['User'], AuthUser>,
  _AssertAssignable<Schemas['UserSummary'], AuthUser>,
  _AssertAssignable<Schemas['LoginResponse'], LoginResponse>,
  _AssertAssignable<Schemas['SessionResponse'], SessionResponse>,
  _AssertAssignable<Schemas['ProblemDetails'], ProblemDetails>,
  _AssertAssignable<Schemas['ValidationIssue'], ValidationIssue>,
  _AssertAssignable<Schemas['ValidationResult'], ValidationResult>,
  _AssertAssignable<Schemas['HostStatus'], HostStatus>,
  _AssertAssignable<Schemas['ServiceStatus'], ServiceStatus>,
  _AssertAssignable<Schemas['HostDetailResponse'], HostDetailResponse>,
  _AssertAssignable<Schemas['ServiceDetailResponse'], ServiceDetailResponse>,
  _AssertAssignable<Schemas['PaginatedHostsResponse'], PaginatedResponse<HostStatus>>,
  _AssertAssignable<Schemas['PaginatedServicesResponse'], PaginatedResponse<ServiceStatus>>,
  _AssertAssignable<Schemas['PaginatedProblemsResponse'], PaginatedResponse<ProblemSummary>>,
  _AssertAssignable<Schemas['StateHistoryEntry'], StateHistoryEntry>,
  _AssertAssignable<Schemas['MigrationReport'], MigrationReport>,
  _AssertAssignable<Schemas['MigrateConfigRequest'], MigrateConfigRequest>,
  _AssertAssignable<Schemas['MigrateConfigResponse'], MigrateConfigResponse>,
  _AssertAssignable<Schemas['InstallPackResponse'], InstallPackResponse>,
  _AssertAssignable<Schemas['MaintenancePruneRequest'], RetentionPruneRequest>,
  _AssertAssignable<Schemas['PassiveCheckRequest'], PassiveCheckRequest>,
  _AssertKey<RetentionPruneRequest, 'comments_days'>,
  _AssertKey<MigrateConfigRequest, 'expected_sha256'>,
  _AssertKey<InstallPackRequest, 'expected_sha256'>,
  _AssertKey<MigrateConfigResponse, 'sha256'>,
  _AssertKey<InstallPackResponse, 'sha256'>,
  _AssertKey<PassiveCheckRequest, 'long_output'>,
  _AssertKey<_OpenAPIOIDCLoginQuery, 'returnTo'>,
  _AssertKey<_OpenAPIOIDCLoginQuery, 'return_to'>,
  _AssertAssignable<AuditEntry, Schemas['AuditEntry']>,
  _AssertAssignable<LivestatusResult, Schemas['LivestatusResult']>,
  _AssertAssignable<StreamEvent, Schemas['StreamEvent']>,
  _AssertAssignable<PaginatedResponse<unknown>, Schemas['PaginatedResponse']>,
  _AssertKey<AuthUser, 'can_manage_config'>,
  _AssertKey<CreateUserRequest, 'can_manage_config'>,
  _AssertKey<UpdateUserRequest, 'can_manage_config'>,
  _AssertAssignable<Schemas['DiscoveryRule'], DiscoveryRule>,
  _AssertAssignable<ConfigObjectsResponse, _OpenAPIConfig200>,
  _AssertKey<DaemonStats, 'exec_p95_ms'>,
  _AssertKey<DaemonStats, 'exec_p95_5m_ms'>,
  _AssertKey<DaemonStats, 'latency_p95_ms'>,
  _AssertKey<DaemonStats, 'latency_p95_5m_ms'>,
  _AssertKey<DaemonStats, 'timeouts_1m'>,
  _AssertKey<DaemonStats, 'max_slots'>,
  _AssertKey<DaemonStats, 'external_in_flight'>,
  _AssertKey<DaemonStats, 'overdue_checks'>,
  _AssertKey<DaemonInfo, 'last_push_error'>,
  _AssertKey<DaemonInfo, 'needs_config_streak'>,
  _AssertAssignable<Schemas['ResyncDaemonResponse'], ResyncDaemonResponse>,
  _AssertAssignable<Schemas['NotificationSimulateRequest'], NotificationSimulateRequest>,
  _AssertKey<NotificationSimulateRequest, 'problem_duration_sec'>,
  _AssertAssignable<Schemas['SimulatedContactRoute'], SimulatedContactRoute>,
  _AssertAssignable<Schemas['NotificationSimulationResult'], NotificationSimulationResult>,
  _AssertAssignable<Schemas['NotificationTestRequest'], NotificationTestRequest>,
  _AssertAssignable<Schemas['NotificationTestResponse'], NotificationTestResponse>,
];
export type OpenAPITypeCompatibilityVerified = _OpenAPICompatibilityChecks;

export function hostStateName(state: number): string {
  switch (state) {
    case 0:
      return 'UP';
    case 1:
      return 'DOWN';
    case 2:
      return 'UNREACHABLE';
    default:
      return 'PENDING';
  }
}

export function serviceStateName(state: number): string {
  switch (state) {
    case 0:
      return 'OK';
    case 1:
      return 'WARNING';
    case 2:
      return 'CRITICAL';
    case 3:
      return 'UNKNOWN';
    default:
      return 'PENDING';
  }
}

/**
 * Formats a Go time.Duration integer (nanoseconds) into a human-readable string (e.g. "1m", "30s", "500ms").
 */
export function formatGoDuration(ns?: number | null): string {
  if (ns === undefined || ns === null || !Number.isFinite(ns) || ns <= 0) {
    return '—';
  }
  const ms = ns / 1_000_000;
  if (ms < 1000) {
    return `${Math.round(ms)}ms`;
  }
  const totalSec = Math.round(ms / 1000);
  if (totalSec < 60) {
    return `${totalSec}s`;
  }
  const hours = Math.floor(totalSec / 3600);
  const mins = Math.floor((totalSec % 3600) / 60);
  const secs = totalSec % 60;
  const parts: string[] = [];
  if (hours > 0) parts.push(`${hours}h`);
  if (mins > 0) parts.push(`${mins}m`);
  if (secs > 0) parts.push(`${secs}s`);
  return parts.join('') || '0s';
}

/** Whether the host is in trouble: neither UP nor waiting for its first check. */
export function hostHasProblem(state: number): boolean {
  return state === 1 || state === 2;
}

/** Whether the service is in trouble: neither OK nor waiting for its first check. */
export function serviceHasProblem(state: number): boolean {
  return state >= 1 && state <= 3;
}
