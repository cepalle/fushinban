// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { SLABurnRateSummary, SLAComplianceItem } from '../../api/enterprise';
import { SLAComplianceItemSchema, SLAComplianceResponseSchema } from '../../api/schemas';
import { show, t } from '../../i18n/i18n';
import {
  burnMultiplierClass,
  burnMultiplierTone,
  burnRateSeverityMeta,
  countBurnRateStatuses,
  formatBurnRateMultiplier,
  formatExhaustionForecast,
  formatHoursToExhaustion,
  isBurnRateAtRisk,
  sortByWorstBurn,
  worstBurnRate,
} from './sloBurnRatePure';

function makeBurnRate(overrides: Partial<SLABurnRateSummary> = {}): SLABurnRateSummary {
  return {
    status: 'ok',
    burn_rate_1h: 0,
    burn_rate_6h: 0,
    burn_rate_24h: 0,
    avail_1h_pct: 100,
    avail_6h_pct: 100,
    avail_24h_pct: 100,
    error_budget_total_sec: 2592,
    error_budget_remaining_sec: 2592,
    error_budget_consumed_pct: 0,
    ...overrides,
  };
}

function makeItem(overrides: Partial<SLAComplianceItem> = {}): SLAComplianceItem {
  return {
    object_type: 'service',
    host_name: 'api-01',
    service_desc: 'HTTP',
    status: 'met',
    target_pct: 99.9,
    warning_threshold_pct: 99.95,
    actual_pct: 99.98,
    margin_pct: 0.08,
    total_seconds: 2_592_000,
    known_seconds: 2_592_000,
    unplanned_downtime_seconds: 500,
    error_budget_seconds: 2592,
    downtime_budget_remaining_seconds: 2092,
    scheduled_downtime_seconds: 0,
    indeterminate_seconds: 0,
    transitions: 1,
    window: '30d',
    configured: true,
    ...overrides,
  };
}

describe('sloBurnRatePure', () => {
  it('formats burn multipliers cleanly without negative zero or NaN', () => {
    expect(formatBurnRateMultiplier(14.8)).toBe('14.8×');
    expect(formatBurnRateMultiplier(6)).toBe('6.0×');
    expect(formatBurnRateMultiplier(0)).toBe('0.0×');
    expect(formatBurnRateMultiplier(-0.04)).toBe('0.0×');
    expect(formatBurnRateMultiplier(Number.NaN)).toBe('—');
    expect(formatBurnRateMultiplier(Number.POSITIVE_INFINITY)).toBe('—');
    expect(formatBurnRateMultiplier(undefined)).toBe('—');
    expect(formatBurnRateMultiplier(null)).toBe('—');
  });

  it('classifies burn multiplier tones and classes at 14.4x, 6.0x, and 1.0x thresholds', () => {
    expect(burnMultiplierTone(14.4)).toBe('critical');
    expect(burnMultiplierTone(20.1)).toBe('critical');
    expect(burnMultiplierClass(14.4)).toContain('rose');

    expect(burnMultiplierTone(14.39)).toBe('warning');
    expect(burnMultiplierTone(6.0)).toBe('warning');
    expect(burnMultiplierClass(6.0)).toContain('amber');

    expect(burnMultiplierTone(5.99)).toBe('elevated');
    expect(burnMultiplierTone(1.0)).toBe('elevated');
    expect(burnMultiplierClass(1.5)).toContain('sky');

    expect(burnMultiplierTone(0.99)).toBe('ok');
    expect(burnMultiplierTone(0)).toBe('ok');
    expect(burnMultiplierTone(Number.NaN)).toBe('ok');
    expect(burnMultiplierClass(0)).toContain('slate');
  });

  it('formats human-friendly time-to-exhaustion across all horizons', () => {
    expect(show(formatHoursToExhaustion(0.45))).toBe('< 1h');
    expect(show(formatHoursToExhaustion(4.2))).toBe('4.2h');
    expect(show(formatHoursToExhaustion(23.96))).toBe('1d 0h');
    expect(show(formatHoursToExhaustion(54))).toBe('2d 6h');
    expect(show(formatHoursToExhaustion(0))).toBe('Budget exhausted');
    expect(show(formatHoursToExhaustion(-3))).toBe('Budget exhausted');
    expect(show(formatHoursToExhaustion(undefined, 'exhausted'))).toBe('Budget exhausted');
    expect(show(formatHoursToExhaustion(undefined, 'ok'))).toBe('—');
    expect(show(formatHoursToExhaustion(null, 'ok'))).toBe('—');
  });

  it('formats exhaustion forecast phrases and returns null when no exhaustion is projected', () => {
    expect(formatExhaustionForecast(undefined)).toBeNull();
    expect(formatExhaustionForecast(makeBurnRate({ status: 'ok' }))).toBeNull();

    const fast = formatExhaustionForecast(
      makeBurnRate({
        status: 'fast_burn',
        burn_rate_1h: 18.2,
        hours_to_exhaustion: 4.2,
      }),
    );
    expect(fast && show(fast)).toBe('Exhausts in 4.2h');

    const subHour = formatExhaustionForecast(
      makeBurnRate({
        status: 'fast_burn',
        burn_rate_1h: 42.0,
        hours_to_exhaustion: 0.4,
      }),
    );
    expect(subHour && show(subHour)).toBe('Exhausts in < 1h');

    const slow = formatExhaustionForecast(
      makeBurnRate({
        status: 'slow_burn',
        burn_rate_6h: 6.4,
        hours_to_exhaustion: 54,
      }),
    );
    expect(slow && show(slow)).toBe('Exhausts in 2d 6h');

    const exhausted = formatExhaustionForecast(
      makeBurnRate({
        status: 'exhausted',
        error_budget_remaining_sec: 0,
        error_budget_consumed_pct: 100,
      }),
    );
    expect(exhausted && show(exhausted)).toBe('Budget exhausted');

    const zeroBudgetRemaining = formatExhaustionForecast(
      makeBurnRate({
        status: 'fast_burn',
        error_budget_remaining_sec: -10,
        hours_to_exhaustion: 1.5,
      }),
    );
    expect(zeroBudgetRemaining && show(zeroBudgetRemaining)).toBe('Budget exhausted');
  });

  it('returns distinct SRE severity metadata for every burn status', () => {
    const fast = burnRateSeverityMeta('fast_burn');
    expect(fast.severity).toBe('critical');
    expect(fast.tone).toBe('rose');
    expect(t(fast.label)).toBe('Fast Burn (Page)');
    expect(t(fast.shortLabel)).toBe('Fast Burn');

    const slow = burnRateSeverityMeta('slow_burn');
    expect(slow.severity).toBe('warning');
    expect(slow.tone).toBe('amber');
    expect(t(slow.label)).toBe('Slow Burn (Ticket)');
    expect(t(slow.shortLabel)).toBe('Slow Burn');

    const exhausted = burnRateSeverityMeta('exhausted');
    expect(exhausted.severity).toBe('critical');
    expect(exhausted.tone).toBe('red');
    expect(t(exhausted.label)).toBe('Budget Exhausted');
    expect(t(exhausted.shortLabel)).toBe('Exhausted');

    const ok = burnRateSeverityMeta('ok');
    expect(ok.severity).toBe('ok');
    expect(ok.tone).toBe('emerald');
    expect(t(ok.label)).toBe('Healthy Burn');
    expect(t(ok.shortLabel)).toBe('OK');
  });

  it('counts burn statuses and detects at-risk burn targets', () => {
    const items = [
      makeItem({ host_name: 'a', burn_rate: makeBurnRate({ status: 'exhausted', error_budget_remaining_sec: 0 }) }),
      makeItem({ host_name: 'b', burn_rate: makeBurnRate({ status: 'fast_burn', burn_rate_1h: 16 }) }),
      makeItem({ host_name: 'c', burn_rate: makeBurnRate({ status: 'slow_burn', burn_rate_6h: 6.5 }) }),
      makeItem({ host_name: 'd', burn_rate: makeBurnRate({ status: 'ok' }) }),
      makeItem({ host_name: 'e', burn_rate: undefined }),
    ];

    expect(countBurnRateStatuses(items)).toEqual({
      atRisk: 3,
      exhausted: 1,
      fastBurn: 1,
      slowBurn: 1,
      ok: 1,
      unavailable: 1,
    });
    expect(isBurnRateAtRisk(items[0]?.burn_rate)).toBe(true);
    expect(isBurnRateAtRisk(items[1]?.burn_rate)).toBe(true);
    expect(isBurnRateAtRisk(items[2]?.burn_rate)).toBe(true);
    expect(isBurnRateAtRisk(items[3]?.burn_rate)).toBe(false);
    expect(isBurnRateAtRisk(items[4]?.burn_rate)).toBe(false);
    expect(worstBurnRate(undefined)).toBe(-1);
    expect(worstBurnRate(makeBurnRate({ burn_rate_1h: 3.1, burn_rate_6h: 8.4, burn_rate_24h: 2.0 }))).toBe(8.4);
  });

  it('sorts burning SLOs to the top without mutating input and preserves compliance order for non-burning rows', () => {
    const healthyMet = makeItem({
      host_name: 'web-01',
      status: 'met',
      margin_pct: 0.08,
      burn_rate: makeBurnRate({ status: 'ok' }),
    });
    const historicalBreached = makeItem({
      host_name: 'legacy-01',
      status: 'breached',
      margin_pct: -0.2,
      burn_rate: undefined,
    });
    const slowBurn = makeItem({
      host_name: 'auth-01',
      status: 'met',
      margin_pct: 0.05,
      burn_rate: makeBurnRate({ status: 'slow_burn', burn_rate_6h: 7.2, hours_to_exhaustion: 40 }),
    });
    const fastBurnModerate = makeItem({
      host_name: 'pay-02',
      status: 'warning',
      margin_pct: 0.02,
      burn_rate: makeBurnRate({ status: 'fast_burn', burn_rate_1h: 15.0, hours_to_exhaustion: 4.5 }),
    });
    const fastBurnSevere = makeItem({
      host_name: 'pay-01',
      status: 'met',
      margin_pct: 0.06,
      burn_rate: makeBurnRate({ status: 'fast_burn', burn_rate_1h: 24.5, hours_to_exhaustion: 1.8 }),
    });
    const exhausted = makeItem({
      host_name: 'db-01',
      status: 'breached',
      margin_pct: -0.5,
      burn_rate: makeBurnRate({ status: 'exhausted', error_budget_remaining_sec: 0 }),
    });

    const input = [
      healthyMet,
      historicalBreached,
      slowBurn,
      fastBurnModerate,
      fastBurnSevere,
      exhausted,
    ];
    const sorted = sortByWorstBurn(input);

    // Input array is not mutated.
    expect(input[0]?.host_name).toBe('web-01');
    expect(sorted.map((item) => item.host_name)).toEqual([
      'db-01',
      'pay-01',
      'pay-02',
      'auth-01',
      'legacy-01',
      'web-01',
    ]);
  });

  it('validates optional burn_rate payloads via Zod schemas with nullish-to-undefined coercion', () => {
    const parsedWithBurn = SLAComplianceResponseSchema.parse({
      from: '2027-03-01T00:00:00Z',
      to: '2027-03-31T00:00:00Z',
      summary: { total: 2, met: 1, warning: 1, breached: 0 },
      alerts: [],
      items: [
        {
          ...makeItem({ host_name: 'pay-01' }),
          burn_rate: {
            status: 'fast_burn',
            burn_rate_1h: 18.4,
            burn_rate_6h: 12.2,
            burn_rate_24h: 3.1,
            avail_1h_pct: 98.16,
            avail_6h_pct: 98.78,
            avail_24h_pct: 99.69,
            error_budget_total_sec: 2592,
            error_budget_remaining_sec: 640,
            error_budget_consumed_pct: 75.3,
            hours_to_exhaustion: 4.2,
            estimated_exhaustion_at: '2027-03-31T04:12:00Z',
          },
        },
        {
          ...makeItem({ host_name: 'hist-01' }),
          burn_rate: null,
        },
      ],
    });

    expect(parsedWithBurn.items[0]?.burn_rate?.status).toBe('fast_burn');
    expect(parsedWithBurn.items[0]?.burn_rate?.hours_to_exhaustion).toBe(4.2);
    expect(parsedWithBurn.items[1]?.burn_rate).toBeUndefined();

    const parsedNullableForecast = SLAComplianceItemSchema.parse({
      ...makeItem({ host_name: 'ok-01' }),
      burn_rate: {
        status: 'ok',
        burn_rate_1h: 0,
        burn_rate_6h: 0,
        burn_rate_24h: 0,
        avail_1h_pct: 100,
        avail_6h_pct: 100,
        avail_24h_pct: 100,
        error_budget_total_sec: 2592,
        error_budget_remaining_sec: 2592,
        error_budget_consumed_pct: 0,
        hours_to_exhaustion: null,
        estimated_exhaustion_at: null,
      },
    });
    expect(parsedNullableForecast.burn_rate?.hours_to_exhaustion).toBeUndefined();
    expect(parsedNullableForecast.burn_rate?.estimated_exhaustion_at).toBeUndefined();
  });
});
