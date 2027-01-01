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
    rowKey={(s) => `${s.host_name}/${s.description}`}
    empty={t('No services match the current filter.')}
    columns={[
      {
        label: t('Service'),
        width: 'w-[25%]',
        card: 'title',
        className: 'truncate',
        cell: (s) => (
          <Link
            to={`/services/${encodeURIComponent(s.host_name)}/${encodeURIComponent(s.description)}`}
            className="font-mono font-semibold text-sky-700 dark:text-sky-400 hover:underline"
          >
            {s.host_name} / {s.description}
          </Link>
        ),
      },
      {
        label: t('Realm'),
        width: 'w-[10%]',
        className: 'truncate font-mono text-slate-600 dark:text-slate-400',
        cell: (s) => s.realm || '—',
      },
      {
        label: t('Check Command / BP Rule'),
        width: 'w-[34%]',
        className: 'truncate font-mono text-slate-600 dark:text-slate-300',
        cell: (s) => (
          s.bp_rule ? (
            <span className="rounded border border-sky-500/30 bg-sky-500/10 px-2 py-0.5 text-[11px] text-sky-700 dark:text-sky-300">
              BP: {s.bp_rule}
            </span>
          ) : (
            s.check_command || '—'
          )
        ),
      },
      {
        label: t('Interval'),
        width: 'w-[10%]',
        className: 'font-mono text-[11px] text-slate-600 dark:text-slate-400 tabular-nums',
        cell: (s) => formatGoDuration(s.check_interval),
      },
      {
        label: t('Period'),
        width: 'w-[11%]',
        className: 'truncate font-mono text-slate-600 dark:text-slate-400',
        cell: (s) => s.check_period || '—',
      },
      {
        label: 'BI',
        width: 'w-[10%]',
        cell: (s) => <BusinessImpactBar value={s.business_impact ?? 0} />,
      },
    ]}
  />
);
