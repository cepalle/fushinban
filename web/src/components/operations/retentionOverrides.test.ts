// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it } from 'vitest';
import { setLocale, show, t } from '../../i18n/i18n';
import { parseRetentionOverrides } from './retentionOverrides';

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
});
