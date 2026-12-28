// SPDX-License-Identifier: AGPL-3.0-or-later

export type ObjectType = 'host' | 'service';
export type UserRole = 'admin' | 'operator' | 'viewer';

export interface AuthUser {
  id: number;
  username: string;
  role: UserRole;
  display_name: string;
}

export interface PerfMetric {
  label: string;
  value: number;
  uom?: string;
  warn?: number;
  crit?: number;
  min?: number;
  max?: number;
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
  last_check?: string;
  next_check?: string;
  last_state_change?: string;
  problem_started_at?: string;
  flapping: boolean;
  percent_state_change: number;
  acknowledged: boolean;
  in_downtime: boolean;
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
  last_check?: string;
  next_check?: string;
  last_state_change?: string;
  problem_started_at?: string;
  flapping: boolean;
  percent_state_change: number;
  acknowledged: boolean;
  in_downtime: boolean;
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
  problem_started_at?: string;
  last_check?: string;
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
  top_impacts: ProblemSummary[] | null;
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
    passive_received?: number;
    broks_emitted?: number;
    broks_processed?: number;
    host_count?: number;
    service_count?: number;
    avg_exec_ms?: number;
    errors?: number;
    missed_heartbeats?: number;
  };
}

export interface TopologySnapshot {
  config_hash: string;
  source: string;
  realms: Array<{ name: string; default: boolean; realm_members?: string[] }>;
  daemons: DaemonInfo[];
  counts?: Record<string, number>;
}

export interface ImpactGraphData {
  nodes: Array<{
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
  }>;
  edges: Array<{
    from: string;
    to: string;
    kind: string;
  }>;
}

export interface PerfdataPoint {
  time: string;
  host_name: string;
  service_desc?: string;
  metric: string;
  value: number;
  uom?: string;
  warn?: number;
  crit?: number;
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
}

export interface Acknowledgement {
  id: string;
  author: string;
  comment: string;
  sticky: boolean;
  persistent: boolean;
  created_at: string;
}

export interface Comment {
  id: string;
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
  details?: Record<string, unknown>;
  occurred_at: string;
}

export interface ValidationResult {
  valid: boolean;
  errors?: Array<{ severity: string; object: string; file?: string; line?: number; message: string }>;
  warnings?: Array<{ severity: string; object: string; file?: string; line?: number; message: string }>;
  counts?: Record<string, number>;
  hash?: string;
}

export interface LivestatusResult {
  columns: string[];
  rows: Array<Array<string | number | null>>;
  count: number;
  duration_ms: number;
}

export interface StreamEvent {
  type: string;
  source: string;
  timestamp: string;
  data: Record<string, unknown>;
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
