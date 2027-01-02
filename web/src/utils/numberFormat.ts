// SPDX-License-Identifier: AGPL-3.0-or-later

import { getLocale, t, type Locale } from '../i18n/i18n';

const formatters = new Map<string, Intl.NumberFormat>();

function formatter(locale: Locale, key: string, options: Intl.NumberFormatOptions): Intl.NumberFormat {
  const id = `${locale} ${key}`;
  let found = formatters.get(id);
  if (!found) {
    found = new Intl.NumberFormat(locale, options);
    formatters.set(id, found);
  }
  return found;
}

/** A count in full, as the language writes it: "83,700" or "83 700". */
export function formatCount(value: number): string {
  return formatter(getLocale(), 'full', { maximumFractionDigits: 0 }).format(value);
}

/** A count for a narrow place: in full up to 9,999, then "84K". */
export function formatCompact(value: number): string {
  if (Math.abs(value) < 10_000) return formatCount(value);
  return formatter(getLocale(), 'compact', {
    notation: 'compact',
    maximumFractionDigits: Math.abs(value) < 100_000 ? 1 : 0,
  }).format(value);
}

/** A measure with its unit: as many decimals as its size deserves. */
export function formatMeasure(value: number, unit = ''): string {
  const size = Math.abs(value);
  const digits = size !== 0 && size < 1 ? 3 : size < 100 ? 2 : size < 1000 ? 1 : 0;
  const locale = getLocale();
  if (unit === '%') {
    return formatter(locale, `percent ${digits}`, { style: 'percent', maximumFractionDigits: digits }).format(
      value / 100,
    );
  }
  const text = formatter(locale, `measure ${digits}`, { maximumFractionDigits: digits }).format(value);
  return unit ? `${text} ${unit}` : text;
}

/** A health in percent, never rounded up to 100 while something is wrong. */
export function formatHealth(percent: number): string {
  const shown = percent < 100 ? Math.min(percent, 99.99) : 100;
  const digits = shown >= 99.9 && shown < 100 ? 2 : 1;
  return formatter(getLocale(), `percent ${digits}`, {
    style: 'percent',
    maximumFractionDigits: digits,
  }).format(shown / 100);
}

export function hostCount(count: number): string {
  return count === 1 ? t('1 host') : t('{count} hosts', { count: formatCount(count) });
}

export function serviceCount(count: number): string {
  return count === 1 ? t('1 service') : t('{count} services', { count: formatCount(count) });
}

export function problemCount(count: number): string {
  return count === 1 ? t('1 problem') : t('{count} problems', { count: formatCount(count) });
}

export function toHandleCount(count: number): string {
  return count === 1 ? t('1 to handle') : t('{count} to handle', { count: formatCount(count) });
}

export function impactCount(count: number): string {
  return count === 1 ? t('1 impact') : t('{count} impacts', { count: formatCount(count) });
}
