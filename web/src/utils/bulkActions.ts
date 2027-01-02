// SPDX-License-Identifier: AGPL-3.0-or-later

import { api, getErrorMessage } from '../api/client';
import type { ConsoleEvent, PerfdataBatchSeries } from '../api/enterprise';
import {
  hostStateName,
  serviceStateName,
  type AuditEntry,
  type AvailabilityEntry,
  type BulkCommandRequest,
  type BulkCommandResponse,
  type BulkCommandResult,
  type HistoryEntry,
  type HostStatus,
  type NotificationLogEntry,
  type PerfdataPoint,
  type ProblemSummary,
  type ServiceStatus,
  type StateHistoryEntry,
} from '../api/types';
import type { ToastNotice } from '../components/ToastBanner';
import { type DisplayText, phrase, t } from '../i18n/i18n';

export interface BulkResult {
  succeeded: number;
  failed: number;
  errors: string[];
}

/**
 * Executes an async operation across items with bounded concurrency,
 * collecting per-item successes and error messages without aborting on first failure.
 */
export async function runBounded<T>(
  items: readonly T[],
  concurrency: number,
  worker: (item: T) => Promise<unknown>,
  describe?: (item: T) => string,
): Promise<BulkResult> {
  const limit = Math.max(1, Math.min(concurrency, items.length || 1));
  let nextIndex = 0;
  let succeeded = 0;
  let failed = 0;
  const errors: string[] = [];

  const runWorker = async () => {
    while (nextIndex < items.length) {
      const idx = nextIndex;
      nextIndex += 1;
      const item = items[idx];
      if (item === undefined) continue;
      try {
        await worker(item);
        succeeded += 1;
      } catch (err) {
        failed += 1;
        const label = describe ? describe(item) : `#${idx + 1}`;
        const msg = getErrorMessage(err, t('Request failed'));
        errors.push(`${label}: ${msg}`);
      }
    }
  };

  await Promise.all(Array.from({ length: limit }, () => runWorker()));
  return { succeeded, failed, errors };
}

/**
 * Escapes a CSV cell using RFC 4180 quoting and neutralizes spreadsheet
 * formula injection (leading =, +, -, @ — even after leading whitespace — or leading tab/CR/LF).
 */
export function csvEscapeCell(value: string | number | boolean | null | undefined): string {
  if (value === null || value === undefined) return '';
  let str = String(value);
  if (typeof value === 'string' && (/^[\t\r\n]/.test(str) || /^\s*[=+\-@]/.test(str))) {
    str = `'${str}`;
  }
  if (/[",\r\n]/.test(str)) {
    return `"${str.replace(/"/g, '""')}"`;
  }
  return str;
}

/**
 * Builds an RFC 4180 CSV document from loaded perfdata samples.
 */
export function buildPerfdataCsv(metric: string, points: readonly PerfdataPoint[]): string {
  const header = ['time', 'metric', 'value', 'uom', 'warn', 'crit', 'min', 'max'].join(',');
  const lines = points.map((p) =>
    [
      csvEscapeCell(p.time),
      csvEscapeCell(metric),
      csvEscapeCell(p.value),
      csvEscapeCell(p.uom ?? ''),
      csvEscapeCell(p.warn),
      csvEscapeCell(p.crit),
      csvEscapeCell(p.min),
      csvEscapeCell(p.max),
    ].join(','),
  );
  return [header, ...lines].join('\r\n');
}

/**
 * Builds a formula-safe RFC 4180 CSV document merging timestamps chronologically across
 * multiple overlaid perfdata series (`time,<series1>,<series2>,...`).
 */
export function buildMultiMetricPerfdataCsv(series: readonly PerfdataBatchSeries[]): string {
  if (series.length === 0) return 'time';
  const headers = ['time', ...series.map((s) => s.label || s.metric)];
  const timedRows = new Map<number, { time: string; values: Array<number | string> }>();
  const rawRows = new Map<string, { time: string; values: Array<number | string> }>();

  const emptyValues = () => Array<number | string>(series.length).fill('');

  for (let idx = 0; idx < series.length; idx += 1) {
    const one = series[idx];
    if (!one) continue;
    for (const pt of one.points) {
      const ms = Date.parse(pt.time);
      if (Number.isFinite(ms)) {
        let row = timedRows.get(ms);
        if (!row) {
          row = { time: pt.time, values: emptyValues() };
          timedRows.set(ms, row);
        }
        row.values[idx] = pt.value;
      } else {
        let row = rawRows.get(pt.time);
        if (!row) {
          row = { time: pt.time, values: emptyValues() };
          rawRows.set(pt.time, row);
        }
        row.values[idx] = pt.value;
      }
    }
  }

  const orderedRows = [
    ...Array.from(timedRows.entries())
      .sort(([a], [b]) => a - b)
      .map(([, row]) => [row.time, ...row.values]),
    ...Array.from(rawRows.values()).map((row) => [row.time, ...row.values]),
  ];

  return buildCsv(headers, orderedRows);
}

function buildCsv(headers: readonly string[], rows: readonly (readonly (string | number | boolean | null | undefined)[])[]): string {
  return [
    headers.map((h) => csvEscapeCell(h)).join(','),
    ...rows.map((r) => r.map((cell) => csvEscapeCell(cell)).join(',')),
  ].join('\r\n');
}

/**
 * Builds an RFC 4180 formula-safe CSV export for loaded hosts.
 */
export function buildHostsCsv(hosts: readonly HostStatus[]): string {
  return buildCsv(
    ['name', 'alias', 'address', 'realm', 'state', 'state_type', 'business_impact', 'effective_business_impact', 'acknowledged', 'in_downtime', 'flapping', 'output', 'last_check'],
    hosts.map((h) => [
      h.name,
      h.alias,
      h.address,
      h.realm,
      hostStateName(h.state),
      h.state_type === 1 ? 'HARD' : 'SOFT',
      h.business_impact,
      h.effective_business_impact,
      h.acknowledged,
      h.in_downtime,
      h.flapping,
      h.output,
      h.last_check,
    ]),
  );
}

/**
 * Builds an RFC 4180 formula-safe CSV export for loaded services.
 */
export function buildServicesCsv(services: readonly ServiceStatus[]): string {
  return buildCsv(
    ['host_name', 'description', 'realm', 'state', 'state_type', 'bp_rule', 'business_impact', 'effective_business_impact', 'acknowledged', 'in_downtime', 'flapping', 'output', 'last_check'],
    services.map((s) => [
      s.host_name,
      s.description,
      s.realm,
      serviceStateName(s.state),
      s.state_type === 1 ? 'HARD' : 'SOFT',
      s.bp_rule ?? '',
      s.business_impact,
      s.effective_business_impact,
      s.acknowledged,
      s.in_downtime,
      s.flapping,
      s.output,
      s.last_check,
    ]),
  );
}

/**
 * Builds an RFC 4180 formula-safe CSV export for loaded root problems.
 */
export function buildProblemsCsv(problems: readonly ProblemSummary[]): string {
  return buildCsv(
    ['object_type', 'host_name', 'service_desc', 'realm', 'state', 'state_type', 'effective_business_impact', 'impacted_count', 'acknowledged', 'in_downtime', 'flapping', 'output'],
    problems.map((p) => [
      p.object_type,
      p.host_name,
      p.service_desc ?? '',
      p.realm,
      p.state,
      p.state_type === 1 ? 'HARD' : 'SOFT',
      p.effective_business_impact,
      p.impacts?.length ?? 0,
      p.acknowledged,
      p.in_downtime,
      p.flapping,
      p.output,
    ]),
  );
}

/**
 * Builds an RFC 4180 formula-safe CSV export for visible Event Console entries.
 */
export function buildEventsCsv(events: readonly ConsoleEvent[]): string {
  return buildCsv(
    [
      'occurred_at',
      'kind',
      'object_type',
      'host_name',
      'service_desc',
      'state',
      'acknowledged',
      'in_downtime',
      'message',
    ],
    events.map((ev) => [
      ev.occurred_at,
      ev.kind,
      ev.object_type,
      ev.host_name,
      ev.service_desc ?? '',
      ev.state,
      Boolean(ev.acknowledged),
      Boolean(ev.in_downtime),
      ev.message,
    ]),
  );
}

/**
 * Builds an RFC 4180 formula-safe CSV export for History & Audit tabs.
 */
export function buildHistoryCsv(
  tab: 'state' | 'notification' | 'audit',
  rows: readonly HistoryEntry[],
): string {
  if (tab === 'notification') {
    const entries = rows.filter(
      (r): r is NotificationLogEntry => 'notification_type' in r && 'contact_name' in r,
    );
    return buildCsv(
      ['occurred_at', 'notification_type', 'object_type', 'host_name', 'service_desc', 'contact_name', 'command_name', 'output'],
      entries.map((e) => [
        e.occurred_at,
        e.notification_type,
        e.object_type,
        e.host_name,
        e.service_desc ?? '',
        e.contact_name,
        e.command_name,
        e.output,
      ]),
    );
  }
  if (tab === 'audit') {
    const entries = rows.filter((r): r is AuditEntry => 'actor' in r && 'action' in r);
    return buildCsv(
      ['occurred_at', 'actor', 'action', 'target', 'details'],
      entries.map((e) => [
        e.occurred_at,
        e.actor,
        e.action,
        e.target,
        e.details === null || e.details === undefined
          ? ''
          : typeof e.details === 'string'
            ? e.details
            : JSON.stringify(e.details),
      ]),
    );
  }
  const entries = rows.filter((r): r is StateHistoryEntry => 'attempt' in r && 'state_type' in r);
  return buildCsv(
    ['occurred_at', 'object_type', 'host_name', 'service_desc', 'state', 'state_type', 'attempt', 'output'],
    entries.map((e) => [
      e.occurred_at,
      e.object_type,
      e.host_name,
      e.service_desc ?? '',
      e.state,
      e.state_type === 1 ? 'HARD' : 'SOFT',
      e.attempt,
      e.output,
    ]),
  );
}

/**
 * Builds an RFC 4180 formula-safe CSV export for SLA availability report rows.
 */
export function buildAvailabilityCsv(items: readonly AvailabilityEntry[]): string {
  return buildCsv(
    [
      'object_type',
      'host_name',
      'service_desc',
      'availability_percent',
      'ok_up_percent',
      'warning_percent',
      'critical_down_percent',
      'unknown_unreachable_percent',
      'scheduled_downtime_percent',
      'indeterminate_percent',
      'transitions',
    ],
    items.map((item) => [
      item.object_type,
      item.host_name,
      item.service_desc ?? '',
      item.availability_percent,
      item.object_type === 'host'
        ? (item.state_percent.UP ?? 0)
        : (item.state_percent.OK ?? 0),
      item.state_percent.WARNING ?? 0,
      item.object_type === 'host'
        ? (item.state_percent.DOWN ?? 0)
        : (item.state_percent.CRITICAL ?? 0),
      item.object_type === 'host'
        ? (item.state_percent.UNREACHABLE ?? 0)
        : (item.state_percent.UNKNOWN ?? 0),
      item.scheduled_downtime_percent,
      item.indeterminate_percent,
      item.transitions,
    ]),
  );
}

/**
 * Builds an RFC 4180 formula-safe CSV export for SLA compliance rows.
 */
export function buildSLAComplianceCsv(
  items: ReadonlyArray<{
    object_type: string;
    host_name: string;
    service_desc?: string;
    status: string;
    actual_pct: number;
    target_pct: number;
    margin_pct: number;
    window?: string;
    period?: string;
    downtime_budget_remaining_seconds: number;
    unplanned_downtime_seconds: number;
    configured: boolean;
  }>,
): string {
  return buildCsv(
    [
      'object_type',
      'host_name',
      'service_desc',
      'status',
      'actual_pct',
      'target_pct',
      'margin_pct',
      'window',
      'period',
      'budget_remaining_seconds',
      'unplanned_downtime_seconds',
      'configured',
    ],
    items.map((item) => [
      item.object_type,
      item.host_name,
      item.service_desc ?? '',
      item.status,
      item.actual_pct.toFixed(4),
      item.target_pct.toFixed(4),
      item.margin_pct.toFixed(4),
      item.window ?? '',
      item.period ?? '',
      Math.round(item.downtime_budget_remaining_seconds),
      Math.round(item.unplanned_downtime_seconds),
      item.configured,
    ]),
  );
}

/**
 * Formats a standardized success or partial-failure toast notice for bounded bulk operations.
 */
export function formatBulkNotice(
  action: DisplayText,
  objectLabel: DisplayText,
  res: BulkResult,
): ToastNotice {
  if (res.failed === 0) {
    return { kind: 'success', message: phrase('{action}: {count} {objectLabel} updated.', { action, count: res.succeeded, objectLabel }) };
  }
  const sample = res.errors[0] ? ` (${res.errors[0]})` : '';
  return {
    kind: 'error',
    message: phrase('{action}: {succeeded} succeeded, {failed} failed{sample}', { action, succeeded: res.succeeded, failed: res.failed, sample }),
  };
}

function firstBulkProblemSample(results: readonly BulkCommandResult[]): string {
  const issue = results.find((r) => r.status !== 'ok');
  if (!issue) return '';
  const target = issue.service_desc
    ? `${issue.host_name}/${issue.service_desc}`
    : issue.host_name;
  const detail = issue.error?.trim();
  return detail ? ` (${target}: ${detail})` : ` (${target}: ${issue.status})`;
}

export const MAX_BULK_COMMAND_TARGETS = 500;

export interface BulkCommandChunkOutcome {
  readonly response: BulkCommandResponse;
  readonly completedChunks: number;
  readonly abortedTargets: number;
  readonly chunkError?: unknown;
}

/**
 * Dispatches a `POST /api/v1/commands/bulk` request, chunking transparently at the API's
 * 500-target ceiling. If a later chunk throws, earlier chunks' succeeded/failed/denied counts
 * are preserved alongside `abortedTargets` and `chunkError` instead of being discarded.
 */
export async function executeBulkCommand(
  req: BulkCommandRequest,
  send: (chunkReq: BulkCommandRequest) => Promise<BulkCommandResponse> = api.bulkCommand,
): Promise<BulkCommandChunkOutcome> {
  if (req.targets.length <= MAX_BULK_COMMAND_TARGETS) {
    try {
      const res = await send(req);
      return { response: res, completedChunks: 1, abortedTargets: 0 };
    } catch (err) {
      return {
        response: {
          action: req.action,
          requested: 0,
          succeeded: 0,
          failed: 0,
          denied: 0,
          results: [],
        },
        completedChunks: 0,
        abortedTargets: req.targets.length,
        chunkError: err,
      };
    }
  }

  const aggregated: BulkCommandResponse = {
    action: req.action,
    requested: 0,
    succeeded: 0,
    failed: 0,
    denied: 0,
    results: [],
  };
  let completedChunks = 0;
  let processedTargets = 0;

  for (let i = 0; i < req.targets.length; i += MAX_BULK_COMMAND_TARGETS) {
    const chunk = req.targets.slice(i, i + MAX_BULK_COMMAND_TARGETS);
    try {
      const res = await send({ ...req, targets: chunk });
      aggregated.requested += res.requested;
      aggregated.succeeded += res.succeeded;
      aggregated.failed += res.failed;
      aggregated.denied += res.denied;
      aggregated.results.push(...res.results);
      completedChunks += 1;
      processedTargets += chunk.length;
    } catch (err) {
      return {
        response: aggregated,
        completedChunks,
        abortedTargets: req.targets.length - processedTargets,
        chunkError: err,
      };
    }
  }
  return { response: aggregated, completedChunks, abortedTargets: 0 };
}

/**
 * Formats a standardized toast notice for a single-call `POST /api/v1/commands/bulk` response,
 * reporting exact succeeded, failed, and denied counts cleanly.
 */
export function formatBulkCommandNotice(
  action: DisplayText,
  objectLabel: DisplayText,
  res: BulkCommandResponse,
): ToastNotice {
  if (res.failed === 0 && res.denied === 0) {
    return {
      kind: 'success',
      message: phrase('{action}: {count} {objectLabel} updated.', {
        action,
        count: res.succeeded,
        objectLabel,
      }),
    };
  }
  const sample = firstBulkProblemSample(res.results);
  if (res.failed > 0 && res.denied > 0) {
    return {
      kind: 'error',
      message: phrase('{action}: {succeeded} succeeded, {failed} failed, {denied} denied{sample}', {
        action,
        succeeded: res.succeeded,
        failed: res.failed,
        denied: res.denied,
        sample,
      }),
    };
  }
  if (res.denied > 0) {
    return {
      kind: 'error',
      message: phrase('{action}: {succeeded} succeeded, {denied} denied{sample}', {
        action,
        succeeded: res.succeeded,
        denied: res.denied,
        sample,
      }),
    };
  }
  return {
    kind: 'error',
    message: phrase('{action}: {succeeded} succeeded, {failed} failed{sample}', {
      action,
      succeeded: res.succeeded,
      failed: res.failed,
      sample,
    }),
  };
}

/**
 * Formats a partial-success + error toast when a multi-chunk bulk command (> 500 targets)
 * fails on a later chunk after one or more earlier chunks already completed.
 */
export function formatBulkCommandChunkFailureNotice(
  action: DisplayText,
  res: BulkCommandResponse,
  abortedTargets: number,
  chunkError: unknown,
): ToastNotice {
  const totalFailed = res.failed + abortedTargets;
  const detail = getErrorMessage(chunkError, t('Bulk command failed'));
  const sample = detail ? ` (${detail})` : '';
  if (res.denied > 0) {
    return {
      kind: 'error',
      message: phrase('{action}: {succeeded} succeeded, {failed} failed, {denied} denied{sample}', {
        action,
        succeeded: res.succeeded,
        failed: totalFailed,
        denied: res.denied,
        sample,
      }),
    };
  }
  return {
    kind: 'error',
    message: phrase('{action}: {succeeded} succeeded, {failed} failed{sample}', {
      action,
      succeeded: res.succeeded,
      failed: totalFailed,
      sample,
    }),
  };
}

/**
 * Triggers a browser download of a Blob with deferred Blob URL revocation.
 */
export function downloadBlobFile(filename: string, blob: Blob): void {
  const url = URL.createObjectURL(blob);
  const link = document.createElement('a');
  link.href = url;
  link.download = filename;
  link.style.display = 'none';
  document.body.appendChild(link);
  link.click();
  document.body.removeChild(link);
  window.setTimeout(() => {
    if (typeof URL.revokeObjectURL === 'function') {
      URL.revokeObjectURL(url);
    }
  }, 1000);
}

/**
 * Triggers a browser download of a UTF-8 text payload with deferred Blob URL revocation.
 */
export function downloadTextFile(
  filename: string,
  content: string,
  mimeType = 'text/plain;charset=utf-8',
): void {
  downloadBlobFile(filename, new Blob([content], { type: mimeType }));
}

/**
 * Triggers a browser download of a UTF-8 CSV string.
 */
export function downloadCsvFile(filename: string, csvContent: string): void {
  downloadTextFile(filename, csvContent, 'text/csv;charset=utf-8;');
}

/**
 * Sanitizes text intended for Nagios/Shinken semicolon-delimited external commands
 * so embedded semicolons or newlines cannot split or inject extra commands.
 */
export function sanitizeCommandField(raw: string): string {
  return raw.replace(/[;\r\n]+/g, ' ').trim();
}
