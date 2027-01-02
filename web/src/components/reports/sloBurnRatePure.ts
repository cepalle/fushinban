// SPDX-License-Identifier: AGPL-3.0-or-later

import type {
  SLABurnRateStatus,
  SLABurnRateSummary,
  SLAComplianceItem,
  SLAComplianceStatus,
} from '../../api/enterprise';
import { type DisplayText, type Message, msg, phrase } from '../../i18n/i18n';
import { assertNever } from '../../utils/assertNever';

/** Google SRE multi-window burn-rate alert thresholds. */
export const FAST_BURN_THRESHOLD = 14.4;
export const SLOW_BURN_THRESHOLD = 6.0;
export const ELEVATED_BURN_THRESHOLD = 1.0;

export type BurnMultiplierTone = 'critical' | 'warning' | 'elevated' | 'ok';

export interface BurnRateBadgeMeta {
  readonly status: SLABurnRateStatus;
  readonly severity: 'critical' | 'warning' | 'ok';
  readonly tone: 'red' | 'rose' | 'amber' | 'emerald';
  /** Full SRE severity label (e.g. "Fast Burn (Page)"). */
  readonly label: Message;
  /** Compact badge label for tables and dashboard pills (e.g. "Fast Burn"). */
  readonly shortLabel: Message;
  readonly badgeClass: string;
  readonly textClass: string;
  /** Lower rank = higher operational urgency. */
  readonly rank: number;
}

export interface BurnRateCounts {
  readonly atRisk: number;
  readonly exhausted: number;
  readonly fastBurn: number;
  readonly slowBurn: number;
  readonly ok: number;
  readonly unavailable: number;
}

const BURN_RATE_META: Readonly<Record<SLABurnRateStatus, BurnRateBadgeMeta>> = {
  exhausted: {
    status: 'exhausted',
    severity: 'critical',
    tone: 'red',
    label: msg('Budget Exhausted'),
    shortLabel: msg('Exhausted'),
    badgeClass: 'bg-red-600/15 text-red-800 dark:text-red-300 border-red-600/40',
    textClass: 'text-red-700 dark:text-red-400',
    rank: 0,
  },
  fast_burn: {
    status: 'fast_burn',
    severity: 'critical',
    tone: 'rose',
    label: msg('Fast Burn (Page)'),
    shortLabel: msg('Fast Burn'),
    badgeClass: 'bg-rose-500/15 text-rose-800 dark:text-rose-400 border-rose-500/35',
    textClass: 'text-rose-700 dark:text-rose-400',
    rank: 1,
  },
  slow_burn: {
    status: 'slow_burn',
    severity: 'warning',
    tone: 'amber',
    label: msg('Slow Burn (Ticket)'),
    shortLabel: msg('Slow Burn'),
    badgeClass: 'bg-amber-500/15 text-amber-800 dark:text-amber-400 border-amber-500/35',
    textClass: 'text-amber-700 dark:text-amber-400',
    rank: 2,
  },
  ok: {
    status: 'ok',
    severity: 'ok',
    tone: 'emerald',
    label: msg('Healthy Burn'),
    shortLabel: msg('OK'),
    badgeClass: 'bg-emerald-500/15 text-emerald-800 dark:text-emerald-400 border-emerald-500/30',
    textClass: 'text-emerald-800 dark:text-emerald-400',
    rank: 3,
  },
};

/** Returns badge tone, classes, and i18n labels for an SLO burn-rate status. */
export function burnRateSeverityMeta(status: SLABurnRateStatus): BurnRateBadgeMeta {
  switch (status) {
    case 'exhausted':
      return BURN_RATE_META.exhausted;
    case 'fast_burn':
      return BURN_RATE_META.fast_burn;
    case 'slow_burn':
      return BURN_RATE_META.slow_burn;
    case 'ok':
      return BURN_RATE_META.ok;
    default:
      return assertNever(status, 'SLABurnRateStatus');
  }
}

/** True when a target is actively burning fast/slow or has exhausted its error budget. */
export function isBurnRateAtRisk(burnRate?: SLABurnRateSummary): boolean {
  return burnRate !== undefined && burnRate.status !== 'ok';
}

/** Formats a burn-rate multiplier such as `14.8×` or `0.0×` (never `-0.0×`). */
export function formatBurnRateMultiplier(rate: number | null | undefined): string {
  if (rate === null || rate === undefined || !Number.isFinite(rate)) return '—';
  const clamped = Math.max(0, rate);
  return `${clamped.toFixed(1)}×`;
}

/** Classifies an individual window burn multiplier against SRE alerting thresholds. */
export function burnMultiplierTone(rate: number): BurnMultiplierTone {
  if (!Number.isFinite(rate) || rate < ELEVATED_BURN_THRESHOLD) return 'ok';
  if (rate >= FAST_BURN_THRESHOLD) return 'critical';
  if (rate >= SLOW_BURN_THRESHOLD) return 'warning';
  return 'elevated';
}

/** Returns Tailwind typography classes matching a window burn-rate multiplier's threshold tier. */
export function burnMultiplierClass(rate: number): string {
  const tone = burnMultiplierTone(rate);
  switch (tone) {
    case 'critical':
      return 'text-rose-700 dark:text-rose-400 font-semibold';
    case 'warning':
      return 'text-amber-700 dark:text-amber-400 font-semibold';
    case 'elevated':
      return 'text-sky-700 dark:text-sky-300 font-medium';
    case 'ok':
      return 'text-slate-600 dark:text-slate-400';
    default:
      return assertNever(tone, 'BurnMultiplierTone');
  }
}

/**
 * Formats estimated hours until error-budget exhaustion into human-friendly text:
 * - `Budget exhausted` when exhausted or `<= 0`
 * - `< 1h` when under one hour
 * - `4.2h` when under 24 hours
 * - `2d 6h` (localized) when 24 hours or longer
 * - `—` when no exhaustion is projected
 */
export function formatHoursToExhaustion(
  hours: number | null | undefined,
  status?: SLABurnRateStatus,
): DisplayText {
  if (status === 'exhausted') return phrase('Budget exhausted');
  if (hours === null || hours === undefined || !Number.isFinite(hours)) return '—';
  if (hours <= 0) return phrase('Budget exhausted');
  if (hours < 1) return '< 1h';
  if (Math.round(hours * 10) < 240) {
    return `${hours.toFixed(1)}h`;
  }
  const totalHours = Math.round(hours);
  const days = Math.floor(totalHours / 24);
  const remHours = totalHours % 24;
  return phrase('{days}d {hours}h', { days, hours: remHours });
}

/**
 * Formats a concise exhaustion forecast phrase for tables and dashboard widgets:
 * - `Budget exhausted` when budget is depleted
 * - `Exhausts in 4.2h` / `Exhausts in < 1h` / `Exhausts in 2d 6h` when burning toward depletion
 * - `null` when no exhaustion is projected (caller renders subtle `—`)
 */
export function formatExhaustionForecast(burnRate?: SLABurnRateSummary): DisplayText | null {
  if (!burnRate) return null;
  if (burnRate.status === 'exhausted' || burnRate.error_budget_remaining_sec <= 0) {
    return phrase('Budget exhausted');
  }
  const hours = burnRate.hours_to_exhaustion;
  if (hours === undefined || !Number.isFinite(hours)) return null;
  if (hours <= 0) return phrase('Budget exhausted');
  return phrase('Exhausts in {duration}', {
    duration: formatHoursToExhaustion(hours, burnRate.status),
  });
}

/** Returns the peak finite burn rate across 1h, 6h, and 24h windows (`-1` when absent). */
export function worstBurnRate(burnRate?: SLABurnRateSummary): number {
  if (!burnRate) return -1;
  let peak = 0;
  for (const value of [burnRate.burn_rate_1h, burnRate.burn_rate_6h, burnRate.burn_rate_24h]) {
    if (Number.isFinite(value) && value > peak) {
      peak = value;
    }
  }
  return peak;
}

/** Aggregates burn-rate status counts across compliance rows for KPI pills & widget headers. */
export function countBurnRateStatuses(
  items: readonly Pick<SLAComplianceItem, 'burn_rate'>[],
): BurnRateCounts {
  let exhausted = 0;
  let fastBurn = 0;
  let slowBurn = 0;
  let ok = 0;
  let unavailable = 0;
  for (const item of items) {
    const status = item.burn_rate?.status;
    if (!status) {
      unavailable += 1;
      continue;
    }
    switch (status) {
      case 'exhausted':
        exhausted += 1;
        break;
      case 'fast_burn':
        fastBurn += 1;
        break;
      case 'slow_burn':
        slowBurn += 1;
        break;
      case 'ok':
        ok += 1;
        break;
      default:
        assertNever(status, 'SLABurnRateStatus');
    }
  }
  return {
    atRisk: exhausted + fastBurn + slowBurn,
    exhausted,
    fastBurn,
    slowBurn,
    ok,
    unavailable,
  };
}

function complianceStatusRank(status: SLAComplianceStatus): number {
  switch (status) {
    case 'breached':
      return 0;
    case 'warning':
      return 1;
    case 'met':
      return 2;
    default:
      return assertNever(status, 'SLAComplianceStatus');
  }
}

function burnRiskTier(burnRate?: SLABurnRateSummary): number {
  if (!burnRate || burnRate.status === 'ok') return 3;
  return burnRateSeverityMeta(burnRate.status).rank;
}

type BurnSortableItem = Pick<
  SLAComplianceItem,
  'status' | 'margin_pct' | 'host_name' | 'service_desc' | 'burn_rate'
>;

/**
 * Comparator that floats burning SLOs (`exhausted` -> `fast_burn` -> `slow_burn`) to the top,
 * ordering ties by highest peak burn multiplier and shortest exhaustion horizon, while preserving
 * standard SLA compliance ordering (`breached` -> `warning` -> `met`, lowest margin) for healthy
 * and historical rows.
 */
export function compareByWorstBurn(a: BurnSortableItem, b: BurnSortableItem): number {
  const tierA = burnRiskTier(a.burn_rate);
  const tierB = burnRiskTier(b.burn_rate);
  if (tierA !== tierB) return tierA - tierB;

  if (tierA < 3) {
    const rateDiff = worstBurnRate(b.burn_rate) - worstBurnRate(a.burn_rate);
    if (rateDiff !== 0) return rateDiff;

    const etaA =
      a.burn_rate?.hours_to_exhaustion !== undefined &&
      Number.isFinite(a.burn_rate.hours_to_exhaustion)
        ? a.burn_rate.hours_to_exhaustion
        : Number.POSITIVE_INFINITY;
    const etaB =
      b.burn_rate?.hours_to_exhaustion !== undefined &&
      Number.isFinite(b.burn_rate.hours_to_exhaustion)
        ? b.burn_rate.hours_to_exhaustion
        : Number.POSITIVE_INFINITY;
    if (etaA !== etaB) return etaA - etaB;
  }

  const statusDiff = complianceStatusRank(a.status) - complianceStatusRank(b.status);
  if (statusDiff !== 0) return statusDiff;

  if (a.margin_pct !== b.margin_pct) return a.margin_pct - b.margin_pct;

  const hostDiff = a.host_name.localeCompare(b.host_name, undefined, { numeric: true });
  if (hostDiff !== 0) return hostDiff;
  return (a.service_desc ?? '').localeCompare(b.service_desc ?? '', undefined, { numeric: true });
}

/** Non-mutating sort placing the most urgent burning SLOs at the top. */
export function sortByWorstBurn<T extends BurnSortableItem>(items: readonly T[]): T[] {
  return [...items].sort(compareByWorstBurn);
}
