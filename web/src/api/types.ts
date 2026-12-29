// SPDX-License-Identifier: AGPL-3.0-or-later

export type ObjectType = 'host' | 'service';
export type UserRole = 'admin' | 'operator' | 'viewer';

export interface AuthUser {
  id: number;
  username: string;
  role: UserRole;
  display_name: string;
  auth_source?: string;
  oidc_issuer?: string;
  oidc_subject?: string;
  created_at?: string;
  updated_at?: string;
}

export interface LoginResponse {
  token?: string;
  expires_at?: string | null;
  user: AuthUser;
}

export interface StreamTicketResponse {
  ticket: string;
  expires_at?: string | null;
}

export interface CommandOkResponse {
  ok: boolean;
}

export interface PaginatedResponse<T> {
  items: T[];
  total: number;
  limit: number;
  next_cursor?: string;
}

export interface ProblemDetails {
  type?: string;
  title?: string;
  status: number;
  detail: string;
  code?: string;
  request_id?: string;
  errors?: ValidationIssue[];
}

export interface CreateUserRequest {
  username: string;
  password: string;
  role: UserRole;
  display_name: string;
}

export interface UpdateUserRequest {
  role?: UserRole;
  display_name?: string;
  password?: string;
}

export interface DiscoveryHostResult {
  address: string;
  hostname: string;
  open_ports: number[];
  http_title?: string;
  matched_rules?: string[];
  host_template?: string;
  suggested_groups?: string[];
  suggested_services?: string[];
}

export interface DiscoveryRun {
  id: string;
  targets: string;
  ports: number[];
  triggered_by: string;
  started_at: string;
  completed_at: string;
  hosts_found: number;
  results: DiscoveryHostResult[];
  generated_cfg: string;
}

export interface DiscoveryScanRequest {
  targets: string;
  ports?: number[];
  timeout_ms?: number;
}

export interface PerfMetric {
  label: string;
  value: number;
  uom?: string;
  warn?: number | null;
  crit?: number | null;
  min?: number | null;
  max?: number | null;
  warn_raw?: string;
  crit_raw?: string;
}

export interface HostStatus {
  name: string;
  alias: string;
  address: string;
  realm: string;
  host_groups?: string[];
  parents?: string[];
  state: number; // 0=UP 1=DOWN 2=UNREACHABLE 3=PENDING
  state_type: number; // 0=SOFT 1=HARD
  attempt: number;
  max_attempts: number;
  output: string;
  long_output?: string;
  perfdata?: PerfMetric[];
  perfdata_raw?: string;
  latency_ms: number;
  execution_time_ms: number;
  last_check?: string | null;
  next_check?: string | null;
  last_state_change?: string | null;
  last_hard_state_change?: string | null;
  last_hard_state?: number;
  last_notification?: string | null;
  notification_number?: number;
  problem_started_at?: string | null;
  flapping: boolean;
  percent_state_change: number;
  state_history?: number[];
  acknowledged: boolean;
  in_downtime: boolean;
  downtime_depth?: number;
  active_checks_enabled: boolean;
  passive_checks_enabled: boolean;
  notifications_enabled: boolean;
  business_impact: number;
  effective_business_impact: number;
  is_problem: boolean;
  is_impact: boolean;
  source_problems?: string[];
  impacts?: string[];
  check_command?: string;
  event_handler?: string;
  event_handler_enabled?: boolean;
  active_modulations?: string[];
  notes?: string;
  notes_url?: string;
  action_url?: string;
  icon_image?: string;
  icon_image_alt?: string;
  coords_2d?: string;
  scheduler_name?: string;
  custom_vars?: Record<string, string>;
  updated_at: string;
}

export interface ServiceStatus {
  host_name: string;
  description: string;
  display_name: string;
  realm: string;
  service_groups?: string[];
  state: number; // 0=OK 1=WARNING 2=CRITICAL 3=UNKNOWN 4=PENDING
  state_type: number;
  attempt: number;
  max_attempts: number;
  output: string;
  long_output?: string;
  perfdata?: PerfMetric[];
  perfdata_raw?: string;
  latency_ms: number;
  execution_time_ms: number;
  last_check?: string | null;
  next_check?: string | null;
  last_state_change?: string | null;
  last_hard_state_change?: string | null;
  last_hard_state?: number;
  last_notification?: string | null;
  notification_number?: number;
  problem_started_at?: string | null;
  flapping: boolean;
  percent_state_change: number;
  state_history?: number[];
  acknowledged: boolean;
  in_downtime: boolean;
  downtime_depth?: number;
  active_checks_enabled: boolean;
  passive_checks_enabled: boolean;
  notifications_enabled: boolean;
  business_impact: number;
  effective_business_impact: number;
  is_problem: boolean;
  is_impact: boolean;
  source_problems?: string[];
  impacts?: string[];
  bp_rule?: string;
  bp_explanation?: string;
  check_command?: string;
  event_handler?: string;
  event_handler_enabled?: boolean;
  active_modulations?: string[];
  notes?: string;
  notes_url?: string;
  action_url?: string;
  icon_image?: string;
  icon_image_alt?: string;
  coords_2d?: string;
  scheduler_name?: string;
  custom_vars?: Record<string, string>;
  updated_at: string;
}

export interface ProblemSummary {
  object_type: ObjectType;
  host_name: string;
  service_desc?: string;
  state: string;
  state_type: number;
  output: string;
  business_impact: number;
  effective_business_impact: number;
  acknowledged: boolean;
  in_downtime: boolean;
  flapping: boolean;
  impacts?: string[];
  problem_started_at?: string | null;
  last_check?: string | null;
  realm: string;
}

export interface OverviewStats {
  hosts_by_state: Record<string, number>;
  services_by_state: Record<string, number>;
  total_hosts: number;
  total_services: number;
  unhandled_problems: number;
  root_problems: number;
  impacted_nodes: number;
  bp_rule_services: number;
  daemons_total: number;
  daemons_healthy: number;
  storage_backend?: string;
  top_impacts: ProblemSummary[];
}

export interface DaemonInfo {
  name: string;
  role: 'arbiter' | 'scheduler' | 'poller' | 'reactionner' | 'broker' | 'receiver';
  realm: string;
  address: string;
  port: number;
  spare: boolean;
  active: boolean;
  healthy: boolean;
  config_hash: string;
  version: string;
  last_heartbeat: string;
  started_at: string;
  stats: {
    checks_scheduled?: number;
    checks_executed?: number;
    checks_in_flight?: number;
    actions_queued?: number;
    actions_sent?: number;
    alerts_held?: number;
    alerts_unconfirmed?: number;
    passive_received?: number;
    broks_emitted?: number;
    broks_processed?: number;
    ingest_lag_seconds?: number;
    host_count?: number;
    service_count?: number;
    avg_exec_ms?: number;
    errors?: number;
    missed_heartbeats?: number;
    output_dict_count?: number;
    output_encode_standalone_total?: number;
    output_encode_dict_total?: number;
    output_dict_train_total?: number;
    output_bytes_in_total?: number;
    output_bytes_out_total?: number;
    output_dict_train_failures?: number;
  };
}

export interface TopologySnapshot {
  config_hash: string;
  source: string;
  realms: Array<{ name: string; default: boolean; realm_members?: string[] }>;
  daemons: DaemonInfo[];
  counts?: Record<string, number>;
  leader_epoch?: number;
}

export interface ImpactGraphNode {
  id: string;
  object_type: ObjectType;
  host_name: string;
  service_desc?: string;
  label: string;
  state: string;
  is_problem: boolean;
  is_impact: boolean;
  is_bp_rule: boolean;
  business_impact: number;
  effective_business_impact: number;
  realm: string;
}

export interface ImpactGraphEdge {
  from: string;
  to: string;
  kind: string;
}

export interface ImpactGraphData {
  nodes: ImpactGraphNode[];
  edges: ImpactGraphEdge[];
  truncated?: boolean;
  total_nodes?: number;
}

export interface PerfdataPoint {
  time: string;
  host_name: string;
  service_desc?: string;
  metric: string;
  value: number;
  uom?: string;
  warn?: number | null;
  crit?: number | null;
  min?: number | null;
  max?: number | null;
}

export interface Downtime {
  id: string;
  object_type: ObjectType;
  host_name: string;
  service_desc?: string;
  author: string;
  comment: string;
  start_time: string;
  end_time: string;
  active: boolean;
  cancelled: boolean;
  created_at?: string;
}

export interface Acknowledgement {
  id: string;
  object_type?: ObjectType;
  host_name?: string;
  service_desc?: string;
  author: string;
  comment: string;
  sticky: boolean;
  persistent: boolean;
  notify?: boolean;
  active?: boolean;
  created_at: string;
  expires_at?: string | null;
}

export interface Comment {
  id: string;
  object_type?: ObjectType;
  host_name?: string;
  service_desc?: string;
  author: string;
  content: string;
  persistent: boolean;
  created_at: string;
}

export interface StateHistoryEntry {
  id: number;
  object_type: ObjectType;
  host_name: string;
  service_desc?: string;
  state: string;
  state_type: number;
  attempt: number;
  output: string;
  occurred_at: string;
}

export interface NotificationLogEntry {
  id: number;
  object_type: ObjectType;
  host_name: string;
  service_desc?: string;
  notification_type: string;
  state: string;
  contact_name: string;
  command_name: string;
  output: string;
  success: boolean;
  occurred_at: string;
}

export interface AuditEntry {
  id: number;
  actor: string;
  action: string;
  target: string;
  details?: Record<string, unknown> | unknown[] | string | number | boolean | null;
  occurred_at: string;
}

export interface ValidationIssue {
  severity?: string;
  object?: string;
  file?: string;
  line?: number;
  message: string;
}

export interface ValidationResult {
  valid: boolean;
  errors?: ValidationIssue[];
  warnings?: ValidationIssue[];
  counts?: Record<string, number>;
  hash?: string;
}

export interface OIDCConfigResponse {
  enabled: boolean;
  provider_name: string;
  login_url: string;
}

export interface ContactDowntime {
  id: string;
  contact_name: string;
  author: string;
  comment: string;
  start_time: string;
  end_time: string;
  active: boolean;
  cancelled: boolean;
  created_at: string;
}

export interface ScheduleContactDowntimeRequest {
  contact_name: string;
  comment?: string;
  start_time?: string | null;
  end_time?: string | null;
}

export interface RawCommandResponse {
  ok: boolean;
  parsed_kind: string;
}

export interface ConfigFileEntry {
  path: string;
  content?: string;
  sha256: string;
  size: number;
  updated_at: string;
}

export interface ConfigFilesResponse {
  files: ConfigFileEntry[];
}

export interface SaveConfigFileRequest {
  path: string;
  content: string;
  message: string;
  expected_sha256?: string;
}

export interface SaveConfigFileResponse {
  ok: boolean;
  path: string;
  sha256: string;
  config_hash?: string;
  message?: string;
}

export interface ConfigRevision {
  id: number;
  path: string;
  content: string;
  previous_content: string;
  author: string;
  message: string;
  sha256: string;
  created_at: string;
}

export interface RollbackRevisionResponse {
  ok: boolean;
  path: string;
  config_hash?: string;
  message?: string;
}

export interface MigrationItem {
  severity: 'converted' | 'mapped' | 'warning' | 'dropped' | string;
  category: string;
  object: string;
  before?: string;
  after?: string;
  message: string;
}

export interface MigratedFile {
  path: string;
  content: string;
}

export interface MigrationReport {
  source_format: string;
  interval_length: number;
  files_read: number;
  blocks_read: number;
  conversions: MigrationItem[];
  warnings: MigrationItem[];
  files: MigratedFile[];
  combined_cfg: string;
  validation: ValidationResult;
  object_counts: Record<string, number>;
}

export interface MigrateConfigRequest {
  filename?: string;
  content?: string;
  files?: Record<string, string>;
  convert_plugins?: boolean;
  target_mode?: 'all-in-one' | 'cluster';
  apply?: boolean;
  target_path?: string;
  message?: string;
}

export interface MigrateConfigResponse {
  ok: boolean;
  applied: boolean;
  path?: string;
  config_hash?: string;
  message?: string;
  report: MigrationReport;
}

export interface PackManifest {
  name: string;
  version: string;
  description: string;
  category: string;
  tags?: string[];
  files?: Record<string, string>;
  installed: boolean;
}

export interface InstallPackResponse {
  ok: boolean;
  pack: string;
  path: string;
  config_hash?: string;
  message?: string;
}

export interface RetentionStats {
  perfdata_rows: number;
  hourly_rollup_rows: number;
  history_rows: number;
  notification_rows: number;
  audit_rows: number;
  output_dictionary_rows: number;
  pruned_last_run: number;
  rolled_up_last_run: number;
  last_run_at?: string | null;
}

export interface RetentionPruneRequest {
  perfdata_days?: number;
  hourly_rollup_days?: number;
  history_days?: number;
  notification_days?: number;
  audit_days?: number;
}

export type LivestatusCell =
  | string
  | number
  | boolean
  | null
  | Array<string | number | boolean | null>;

export interface LivestatusResult {
  columns: string[];
  rows: LivestatusCell[][];
  count: number;
  duration_ms: number;
}

export interface StreamEvent {
  type: string;
  source: string;
  timestamp: string;
  data: Record<string, unknown>;
  long_output_sha256?: string;
  long_output_changed?: boolean;
}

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

export interface ConfigRealm {
  name: string;
  default: boolean;
  realm_members?: string[];
}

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

export interface DiscoveryRule {
  name: string;
  matches_ports?: number[];
  matches_banner?: string;
  host_template?: string;
  add_host_groups?: string[];
  add_services?: string[];
  realm?: string;
}

export interface ConfigServiceKey {
  host_name: string;
  description: string;
}

export interface ConfigContactGroup {
  name: string;
  alias?: string;
  members?: string[];
}

export interface ConfigHostGroup {
  name: string;
  alias?: string;
  members?: string[];
}

export interface ConfigServiceGroup {
  name: string;
  alias?: string;
  members?: ConfigServiceKey[];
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
export function formatGoDuration(ns?: number): string {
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
