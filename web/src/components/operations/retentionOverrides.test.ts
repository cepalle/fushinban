// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it } from 'vitest';
import { setLocale, show, t } from '../../i18n/i18n';
import {
  buildEffectiveRetentionSummary,
  buildRetentionStorageSegments,
  parseRetentionOverrides,
} from './retentionOverrides';

afterEach(async () => {
  await setLocale('en');
});

const EMPTY = {
  perfdataDays: '',
  rollupDays: '',
  historyDays: '',
  notifDays: '',
  auditDays: '',
};

describe('parseRetentionOverrides', () => {
  it('returns an empty payload when all fields are blank or whitespace', () => {
    expect(
      parseRetentionOverrides({
        perfdataDays: '  ',
        rollupDays: '',
        historyDays: '\t',
        notifDays: '',
        auditDays: '',
      }),
    ).toEqual({ ok: true, payload: {} });
  });

  it('parses valid positive integer overrides', () => {
    expect(
      parseRetentionOverrides({
        perfdataDays: '14',
        rollupDays: ' 180 ',
        historyDays: '90',
        notifDays: '60',
        auditDays: '365',
      }),
    ).toEqual({
      ok: true,
      payload: {
        perfdata_days: 14,
        hourly_rollup_days: 180,
        history_days: 90,
        notification_days: 60,
        audit_days: 365,
      },
    });
  });

  it('rejects zero, negative, decimal, scientific, and non-numeric values with field names', () => {
    const res = parseRetentionOverrides({
      ...EMPTY,
      perfdataDays: '0',
      rollupDays: '3.5',
      historyDays: '1e2',
      notifDays: 'abc',
      auditDays: '-5',
    });
    expect(res.ok).toBe(false);
    if (!res.ok) {
      expect(res.invalidFields).toEqual([
        'Perfdata Days',
        'Hourly Rollup Days',
        'State History Days',
        'Notification Days',
        'Audit Log Days',
      ]);
      expect(show(res.error)).toContain('positive whole numbers');
    }
  });

  it('translates invalid field names when displayed in French', async () => {
    const res = parseRetentionOverrides({ ...EMPTY, perfdataDays: '0', auditDays: '-1' });
    expect(res.ok).toBe(false);
    if (!res.ok) {
      await setLocale('fr');
      const rendered = show(res.error);
      expect(rendered).toContain(t('Perfdata Days'));
      expect(rendered).toContain(t('Audit Log Days'));
      expect(rendered).not.toContain('Perfdata Days');
      expect(rendered).not.toContain('Audit Log Days');
    }
  });

  it('builds effective retention summary against the server effective_policy and flags aggressive overrides', () => {
    const customServerPolicy = {
      perfdata_days: 7,
      hourly_rollup_days: 90,
      history_days: 400,
      notification_days: 120,
      audit_days: 365,
      comments_days: 90,
      output_dict_days: 30,
    };

    const summary = buildEffectiveRetentionSummary(
      { perfdata_days: 2, history_days: 180, audit_days: 400 },
      customServerPolicy,
    );
    expect(summary).toHaveLength(7);
    expect(summary.find((r) => r.key === 'perfdata_days')).toMatchObject({
      defaultDays: 7,
      effectiveDays: 2,
      overridden: true,
      aggressive: true,
    });
    // Server history_days is 400, so entering 180 MUST warn as aggressive even though 180 > 90
    expect(summary.find((r) => r.key === 'history_days')).toMatchObject({
      defaultDays: 400,
      effectiveDays: 180,
      overridden: true,
      aggressive: true,
    });
    expect(summary.find((r) => r.key === 'audit_days')).toMatchObject({
      defaultDays: 365,
      effectiveDays: 400,
      overridden: true,
      aggressive: false,
    });
    expect(summary.find((r) => r.key === 'notification_days')).toMatchObject({
      defaultDays: 120,
      effectiveDays: 120,
      overridden: false,
      aggressive: false,
    });
    expect(summary.find((r) => r.key === 'comments_days')).toMatchObject({
      defaultDays: 90,
      effectiveDays: 90,
      overridden: false,
      aggressive: false,
    });
    expect(summary.find((r) => r.key === 'output_dict_days')).toMatchObject({
      defaultDays: 30,
      effectiveDays: 30,
      overridden: false,
      aggressive: false,
    });

    // Tighter in-memory policy: perfdata_days=2 is NOT aggressive when server default is 1
    const memoryPolicy = {
      perfdata_days: 1,
      hourly_rollup_days: 7,
      history_days: 7,
      notification_days: 7,
      audit_days: 30,
      comments_days: 7,
      output_dict_days: 30,
    };
    const memSummary = buildEffectiveRetentionSummary(
      { perfdata_days: 2, history_days: 3 },
      memoryPolicy,
    );
    expect(memSummary.find((r) => r.key === 'perfdata_days')).toMatchObject({
      defaultDays: 1,
      effectiveDays: 2,
      overridden: true,
      aggressive: false,
    });
    expect(memSummary.find((r) => r.key === 'history_days')).toMatchObject({
      defaultDays: 7,
      effectiveDays: 3,
      overridden: true,
      aggressive: true,
    });
  });

  it('builds proportional storage distribution segments including output_dictionary_rows', () => {
    const res = buildRetentionStorageSegments({
      perfdata_rows: 500,
      hourly_rollup_rows: 100,
      history_rows: 200,
      notification_rows: 50,
      audit_rows: 50,
      output_dictionary_rows: 100,
      pruned_last_run: 0,
      rolled_up_last_run: 0,
    });
    expect(res.totalRows).toBe(1000);
    expect(res.segments).toHaveLength(6);
    expect(res.segments.find((s) => s.table === 'perfdata_points')?.sharePct).toBeCloseTo(50, 5);
    expect(res.segments.find((s) => s.table === 'output_dictionary')?.sharePct).toBeCloseTo(10, 5);

    const empty = buildRetentionStorageSegments({
      perfdata_rows: 0,
      hourly_rollup_rows: 0,
      history_rows: 0,
      notification_rows: 0,
      audit_rows: 0,
      output_dictionary_rows: 0,
      pruned_last_run: 0,
      rolled_up_last_run: 0,
    });
    expect(empty.totalRows).toBe(0);
    expect(empty.segments.every((s) => s.sharePct === 0)).toBe(true);
  });
});
