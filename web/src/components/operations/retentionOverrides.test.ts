// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { show } from '../../i18n/i18n';
import { parseRetentionOverrides } from './retentionOverrides';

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
});
