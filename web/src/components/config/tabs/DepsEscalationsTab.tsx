// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type {
  ConfigHostDependency,
  ConfigHostEscalation,
  ConfigServiceDependency,
  ConfigServiceEscalation,
} from '../../../api/types';
import { VirtualConfigTable } from '../VirtualConfigTable';
import { t } from '../../../i18n/i18n';

interface Props {
  hostDeps: ConfigHostDependency[];
  serviceDeps: ConfigServiceDependency[];
  hostEscs: ConfigHostEscalation[];
  serviceEscs: ConfigServiceEscalation[];
}

export const DepsEscalationsTab: React.FC<Props> = ({
  hostDeps,
  serviceDeps,
  hostEscs,
  serviceEscs,
}) => (
  <div className="divide-y divide-slate-200 dark:divide-slate-800">
    <div className="p-4 space-y-2">
      <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
        {t('Host Dependencies ({count})', { count: hostDeps.length })}
      </h3>
      <VirtualConfigTable
        items={hostDeps}
        rowKey={(d, i) => `${d.host_name}-${d.dependent_host_name}-${i}`}
        empty={t('None matching filter.')}
        estimateSize={36}
        maxHeightClass="max-h-60"
        cellPadding="px-3 py-2"
        rowClassName="font-mono text-xs bg-slate-50/40 dark:bg-slate-950/40"
        columns={[
          {
            label: t('Edge'),
            width: 'w-[45%]',
            card: 'title',
            className: 'truncate',
            cell: (d) => (
              <>
                <span className="font-semibold text-sky-700 dark:text-sky-400">{d.host_name}</span> →{' '}
                <span className="font-semibold">{d.dependent_host_name}</span>
              </>
            ),
          },
          {
            label: t('Criteria & Period'),
            width: 'w-[55%]',
            className: 'truncate text-[11px] text-slate-600 dark:text-slate-400',
            cell: (d) => `exec=[${(d.execution_failure_criteria ?? []).join(',') || '—'}] · notif=[${(d.notification_failure_criteria ?? []).join(',') || '—'}] · period=${d.dependency_period || '24x7'}`,
          },
        ]}
      />
    </div>

    <div className="p-4 space-y-2">
      <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
        {t('Service Dependencies ({count})', { count: serviceDeps.length })}
      </h3>
      <VirtualConfigTable
        items={serviceDeps}
        rowKey={(d, i) => `${d.host_name}/${d.service_description}-${d.dependent_host_name}/${d.dependent_service_description}-${i}`}
        empty={t('None matching filter.')}
        estimateSize={36}
        maxHeightClass="max-h-60"
        cellPadding="px-3 py-2"
        rowClassName="font-mono text-xs bg-slate-50/40 dark:bg-slate-950/40"
        columns={[
          {
            label: t('Edge'),
            width: 'w-[48%]',
            card: 'title',
            className: 'truncate',
            cell: (d) => (
              <>
                <span className="font-semibold text-sky-700 dark:text-sky-400">
                  {d.host_name}/{d.service_description}
                </span>{' '}
                →{' '}
                <span className="font-semibold">
                  {d.dependent_host_name}/{d.dependent_service_description}
                </span>
              </>
            ),
          },
          {
            label: t('Criteria & Period'),
            width: 'w-[52%]',
            className: 'truncate text-[11px] text-slate-600 dark:text-slate-400',
            cell: (d) => `exec=[${(d.execution_failure_criteria ?? []).join(',') || '—'}] · notif=[${(d.notification_failure_criteria ?? []).join(',') || '—'}] · period=${d.dependency_period || '24x7'}`,
          },
        ]}
      />
    </div>

    <div className="p-4 space-y-2">
      <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
        {t('Host Escalations ({count})', { count: hostEscs.length })}
      </h3>
      <VirtualConfigTable
        items={hostEscs}
        rowKey={(e, i) => `${e.host_name}-${e.first_notification}-${i}`}
        empty={t('None matching filter.')}
        estimateSize={36}
        maxHeightClass="max-h-60"
        cellPadding="px-3 py-2"
        rowClassName="font-mono text-xs bg-slate-50/40 dark:bg-slate-950/40"
        columns={[
          {
            label: t('Host & Range'),
            width: 'w-[45%]',
            card: 'title',
            className: 'truncate font-semibold text-amber-800 dark:text-amber-300',
            cell: (e) => (
              <>
                {e.host_name} (#{e.first_notification}..
                {e.last_notification === 0 ? '∞' : `#${e.last_notification}`})
              </>
            ),
          },
          {
            label: t('Period & Contacts'),
            width: 'w-[55%]',
            className: 'truncate text-[11px] text-slate-600 dark:text-slate-400',
            cell: (e) => (
              t('period={period} · contacts={contacts}', { period: e.escalation_period || '24x7', contacts: [...(e.contacts ?? []), ...(e.contact_groups ?? []).map((g) => `@${g}`)].join(
                ', ',
              ) || '—' })
            ),
          },
        ]}
      />
    </div>

    <div className="p-4 space-y-2">
      <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
        {t('Service Escalations ({count})', { count: serviceEscs.length })}
      </h3>
      <VirtualConfigTable
        items={serviceEscs}
        rowKey={(e, i) => `${e.host_name}/${e.service_description}-${e.first_notification}-${i}`}
        empty={t('None matching filter.')}
        estimateSize={36}
        maxHeightClass="max-h-60"
        cellPadding="px-3 py-2"
        rowClassName="font-mono text-xs bg-slate-50/40 dark:bg-slate-950/40"
        columns={[
          {
            label: t('Service & Range'),
            width: 'w-[45%]',
            card: 'title',
            className: 'truncate font-semibold text-amber-800 dark:text-amber-300',
            cell: (e) => (
              <>
                {e.host_name}/{e.service_description} (#{e.first_notification}..
                {e.last_notification === 0 ? '∞' : `#${e.last_notification}`})
              </>
            ),
          },
          {
            label: t('Period & Contacts'),
            width: 'w-[55%]',
            className: 'truncate text-[11px] text-slate-600 dark:text-slate-400',
            cell: (e) => (
              t('period={period} · contacts={contacts}', { period: e.escalation_period || '24x7', contacts: [...(e.contacts ?? []), ...(e.contact_groups ?? []).map((g) => `@${g}`)].join(
                ', ',
              ) || '—' })
            ),
          },
        ]}
      />
    </div>
  </div>
);
