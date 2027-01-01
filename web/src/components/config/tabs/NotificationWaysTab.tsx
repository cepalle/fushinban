// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { NotificationWay } from '../../../api/types';
import { BusinessImpactBar } from '../../StateBadge';
import { VirtualConfigTable } from '../VirtualConfigTable';
import { t } from '../../../i18n/i18n';

export const NotificationWaysTab: React.FC<{ items: NotificationWay[] }> = ({ items }) => (
  <VirtualConfigTable
    items={items}
    rowKey={(nw) => nw.name}
    empty={t('No notification ways match the current filter.')}
    columns={[
      {
        label: t('Notification Way'),
        width: 'w-[24%]',
        card: 'title',
        className: 'truncate',
        cell: (nw) => (
          <>
            <div className="truncate font-mono font-semibold text-indigo-700 dark:text-indigo-300">
              {nw.name}
            </div>
            {nw.alias && <div className="truncate text-[11px] text-slate-600 dark:text-slate-400">{nw.alias}</div>}
          </>
        ),
      },
      {
        label: t('Min BI'),
        width: 'w-[12%]',
        cell: (nw) => <BusinessImpactBar value={nw.min_business_impact} />,
      },
      {
        label: t('Periods'),
        width: 'w-[18%]',
        className: 'font-mono text-[11px] text-slate-600 dark:text-slate-400',
        cell: (nw) => (
          <>
            <div>H: {nw.host_notification_period || '—'}</div>
            <div>S: {nw.service_notification_period || '—'}</div>
          </>
        ),
      },
      {
        label: t('Options'),
        width: 'w-[18%]',
        className: 'font-mono text-[11px] text-slate-600 dark:text-slate-300',
        cell: (nw) => (
          <>
            <div>H: {(nw.host_notification_options ?? []).join(',') || '—'}</div>
            <div>S: {(nw.service_notification_options ?? []).join(',') || '—'}</div>
          </>
        ),
      },
      {
        label: t('Commands'),
        width: 'w-[28%]',
        className: 'truncate font-mono text-[11px] text-slate-600 dark:text-slate-300',
        cell: (nw) => (
          [...(nw.host_notification_commands ?? []), ...(nw.service_notification_commands ?? [])]
            .filter((v, idx, arr) => arr.indexOf(v) === idx)
            .join(', ') || '—'
        ),
      },
    ]}
  />
);
