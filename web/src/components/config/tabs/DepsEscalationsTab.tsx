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
        colWidths={['w-[45%]', 'w-[55%]']}
        emptyText={t('None matching filter.')}
        estimateSize={36}
        maxHeightClass="max-h-60"
        headers={
          <tr>
            <th className="px-3 py-2">{t('Edge')}</th>
            <th className="px-3 py-2">{t('Criteria & Period')}</th>
          </tr>
        }
        renderRow={(d, i) => (
          <tr
            key={`${d.host_name}-${d.dependent_host_name}-${i}`}
            className="border-b border-slate-200 dark:border-slate-800/70 font-mono text-xs bg-slate-50/40 dark:bg-slate-950/40"
          >
            <td data-card="title" className="px-3 py-2 truncate">
              <span className="font-semibold text-sky-700 dark:text-sky-400">{d.host_name}</span> →{' '}
              <span className="font-semibold">{d.dependent_host_name}</span>
            </td>
            <td data-label={t('Criteria & Period')} className="px-3 py-2 truncate text-[11px] text-slate-600 dark:text-slate-400">
              {`exec=[${(d.execution_failure_criteria ?? []).join(',') || '—'}] · notif=[${(d.notification_failure_criteria ?? []).join(',') || '—'}] · period=${d.dependency_period || '24x7'}`}
            </td>
          </tr>
        )}
      />
    </div>

    <div className="p-4 space-y-2">
      <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
        {t('Service Dependencies ({count})', { count: serviceDeps.length })}
      </h3>
      <VirtualConfigTable
        items={serviceDeps}
        colWidths={['w-[48%]', 'w-[52%]']}
        emptyText={t('None matching filter.')}
        estimateSize={36}
        maxHeightClass="max-h-60"
        headers={
          <tr>
            <th className="px-3 py-2">{t('Edge')}</th>
            <th className="px-3 py-2">{t('Criteria & Period')}</th>
          </tr>
        }
        renderRow={(d, i) => (
          <tr
            key={`${d.host_name}/${d.service_description}-${d.dependent_host_name}/${d.dependent_service_description}-${i}`}
            className="border-b border-slate-200 dark:border-slate-800/70 font-mono text-xs bg-slate-50/40 dark:bg-slate-950/40"
          >
            <td data-card="title" className="px-3 py-2 truncate">
              <span className="font-semibold text-sky-700 dark:text-sky-400">
                {d.host_name}/{d.service_description}
              </span>{' '}
              →{' '}
              <span className="font-semibold">
                {d.dependent_host_name}/{d.dependent_service_description}
              </span>
            </td>
            <td data-label={t('Criteria & Period')} className="px-3 py-2 truncate text-[11px] text-slate-600 dark:text-slate-400">
              {`exec=[${(d.execution_failure_criteria ?? []).join(',') || '—'}] · notif=[${(d.notification_failure_criteria ?? []).join(',') || '—'}] · period=${d.dependency_period || '24x7'}`}
            </td>
          </tr>
        )}
      />
    </div>

    <div className="p-4 space-y-2">
      <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
        {t('Host Escalations ({count})', { count: hostEscs.length })}
      </h3>
      <VirtualConfigTable
        items={hostEscs}
        colWidths={['w-[45%]', 'w-[55%]']}
        emptyText={t('None matching filter.')}
        estimateSize={36}
        maxHeightClass="max-h-60"
        headers={
          <tr>
            <th className="px-3 py-2">{t('Host & Range')}</th>
            <th className="px-3 py-2">{t('Period & Contacts')}</th>
          </tr>
        }
        renderRow={(e, i) => (
          <tr
            key={`${e.host_name}-${e.first_notification}-${i}`}
            className="border-b border-slate-200 dark:border-slate-800/70 font-mono text-xs bg-slate-50/40 dark:bg-slate-950/40"
          >
            <td data-card="title" className="px-3 py-2 truncate font-semibold text-amber-800 dark:text-amber-300">
              {e.host_name} (#{e.first_notification}..
              {e.last_notification === 0 ? '∞' : `#${e.last_notification}`})
            </td>
            <td data-label={t('Period & Contacts')} className="px-3 py-2 truncate text-[11px] text-slate-600 dark:text-slate-400">
              {t('period={period} · contacts={contacts}', { period: e.escalation_period || '24x7', contacts: [...(e.contacts ?? []), ...(e.contact_groups ?? []).map((g) => `@${g}`)].join(
                ', ',
              ) || '—' })}
            </td>
          </tr>
        )}
      />
    </div>

    <div className="p-4 space-y-2">
      <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
        {t('Service Escalations ({count})', { count: serviceEscs.length })}
      </h3>
      <VirtualConfigTable
        items={serviceEscs}
        colWidths={['w-[45%]', 'w-[55%]']}
        emptyText={t('None matching filter.')}
        estimateSize={36}
        maxHeightClass="max-h-60"
        headers={
          <tr>
            <th className="px-3 py-2">{t('Service & Range')}</th>
            <th className="px-3 py-2">{t('Period & Contacts')}</th>
          </tr>
        }
        renderRow={(e, i) => (
          <tr
            key={`${e.host_name}/${e.service_description}-${e.first_notification}-${i}`}
            className="border-b border-slate-200 dark:border-slate-800/70 font-mono text-xs bg-slate-50/40 dark:bg-slate-950/40"
          >
            <td data-card="title" className="px-3 py-2 truncate font-semibold text-amber-800 dark:text-amber-300">
              {e.host_name}/{e.service_description} (#{e.first_notification}..
              {e.last_notification === 0 ? '∞' : `#${e.last_notification}`})
            </td>
            <td data-label={t('Period & Contacts')} className="px-3 py-2 truncate text-[11px] text-slate-600 dark:text-slate-400">
              {t('period={period} · contacts={contacts}', { period: e.escalation_period || '24x7', contacts: [...(e.contacts ?? []), ...(e.contact_groups ?? []).map((g) => `@${g}`)].join(
                ', ',
              ) || '—' })}
            </td>
          </tr>
        )}
      />
    </div>
  </div>
);
