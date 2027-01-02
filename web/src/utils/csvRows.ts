// SPDX-License-Identifier: AGPL-3.0-or-later

/**
 * Counts data rows in an RFC 4180 CSV payload (excluding the header row and
 * ignoring any trailing newline). Handles UTF-8 BOM, CRLF/LF/CR endings,
 * escaped double quotes (""), and embedded newlines inside quoted cells in a
 * single O(N) pass without allocating line arrays.
 */
export function countCsvDataRows(csvText: string): number {
  let i = csvText.startsWith('\uFEFF') ? 1 : 0;
  const len = csvText.length;
  if (i >= len) return 0;

  let records = 0;
  let inQuotes = false;
  let hasContent = false;

  for (; i < len; i += 1) {
    const ch = csvText.charCodeAt(i);
    if (ch === 34 /* " */) {
      hasContent = true;
      if (inQuotes && i + 1 < len && csvText.charCodeAt(i + 1) === 34) {
        i += 1;
      } else {
        inQuotes = !inQuotes;
      }
      continue;
    }
    if (!inQuotes && (ch === 13 /* \r */ || ch === 10 /* \n */)) {
      if (ch === 13 && i + 1 < len && csvText.charCodeAt(i + 1) === 10) {
        i += 1;
      }
      if (hasContent) {
        records += 1;
        hasContent = false;
      }
      continue;
    }
    hasContent = true;
  }
  if (hasContent) {
    records += 1;
  }
  return Math.max(0, records - 1);
}
