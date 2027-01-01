// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Link } from 'react-router-dom';
import { formatGoDuration, type ConfigService } from '../../../api/types';
import { BusinessImpactBar } from '../../StateBadge';
import { VirtualConfigTable } from '../VirtualConfigTable';
import { t } from '../../../i18n/i18n';

export const ServicesTab: React.FC<{ items: ConfigService[] }> = ({ items }) => (
  <VirtualConfigTable
    items={items}
    colWidths={['w-[25%]', 'w-[10%]', 'w-[34%]', 'w-[10%]', 'w-[11%]', 'w-[10%]']}
    emptyText={t('No services match the current filter.')}
    headers={
      <tr>
        <th className="px-4 py-2.5">{t('Service')}</th>
        <th className="px-4 py-2.5">{t('Realm')}</th>
        <th className="px-4 py-2.5">{t('Check Command / BP Rule')}</th>
        <th className="px-4 py-2.5">{t('Interval')}</th>
        <th className="px-4 py-2.5">{t('Period')}</th>
        <th className="px-4 py-2.5">BI</th>
      </tr>
    }
    renderRow={(s) => (
      <tr
        key={`${s.host_name}/${s.description}`}
        className="border-b border-slate-200 dark:border-slate-800/70 hover:bg-slate-50 dark:hover:bg-slate-800/40"
      >
        <td data-card="title" className="px-4 py-2.5 truncate">
          <Link
            to={`/services/${encodeURIComponent(s.host_name)}/${encodeURIComponent(s.description)}`}
            className="font-mono font-semibold text-sky-700 dark:text-sky-400 hover:underline"
          >
            {s.host_name} / {s.description}
          </Link>
        </td>
        <td data-label={t('Realm')} className="px-4 py-2.5 truncate font-mono text-slate-600 dark:text-slate-400">{s.realm || '—'}</td>
        <td data-label={t('Check Command / BP Rule')} className="px-4 py-2.5 truncate font-mono text-slate-600 dark:text-slate-300">
          {s.bp_rule ? (
            <span className="rounded border border-sky-500/30 bg-sky-500/10 px-2 py-0.5 text-[11px] text-sky-700 dark:text-sky-300">
              BP: {s.bp_rule}
            </span>
          ) : (
            s.check_command || '—'
          )}
        </td>
        <td data-label={t('Interval')} className="px-4 py-2.5 font-mono text-[11px] text-slate-600 dark:text-slate-400 tabular-nums">
          {formatGoDuration(s.check_interval)}
        </td>
        <td data-label={t('Period')} className="px-4 py-2.5 truncate font-mono text-slate-600 dark:text-slate-400">{s.check_period || '—'}</td>
        <td data-label="BI" className="px-4 py-2.5">
          <BusinessImpactBar value={s.business_impact ?? 0} />
        </td>
      </tr>
    )}
  />
);
