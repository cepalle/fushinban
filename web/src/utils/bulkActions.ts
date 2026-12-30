// SPDX-License-Identifier: AGPL-3.0-or-later

import type { PerfdataPoint } from '../api/types';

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
        const msg = err instanceof Error ? err.message : 'Request failed';
        errors.push(`${label}: ${msg}`);
      }
    }
  };

  await Promise.all(Array.from({ length: limit }, () => runWorker()));
  return { succeeded, failed, errors };
}

/**
 * Escapes a CSV cell using RFC 4180 quoting and neutralizes spreadsheet
 * formula injection (leading =, +, -, @, tab, or CR).
 */
export function csvEscapeCell(value: string | number | boolean | null | undefined): string {
  if (value === null || value === undefined) return '';
  let str = String(value);
  if (typeof value === 'string' && /^[=+\-@\t\r]/.test(str)) {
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
 * Triggers a browser download of a UTF-8 CSV string.
 */
export function downloadCsvFile(filename: string, csvContent: string): void {
  const blob = new Blob([csvContent], { type: 'text/csv;charset=utf-8;' });
  const url = URL.createObjectURL(blob);
  const link = document.createElement('a');
  link.href = url;
  link.download = filename;
  link.style.display = 'none';
  document.body.appendChild(link);
  link.click();
  document.body.removeChild(link);
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}

/**
 * Sanitizes text intended for Nagios/Shinken semicolon-delimited external commands
 * so embedded semicolons or newlines cannot split or inject extra commands.
 */
export function sanitizeCommandField(raw: string): string {
  return raw.replace(/[;\r\n]+/g, ' ').trim();
}
