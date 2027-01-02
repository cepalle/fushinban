// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { RefreshCw } from 'lucide-react';
import { queryKeys } from '../api/queryKeys';
import type { AuthUser } from '../api/types';
import { CheckDiagnosticsSection } from '../components/operations/CheckDiagnosticsSection';
import { ContactDowntimesSection } from '../components/operations/ContactDowntimesSection';
import { RawCommandPipeSection } from '../components/operations/RawCommandPipeSection';
import { NotificationDiagnosticsSection } from '../components/operations/NotificationDiagnosticsSection';
import { RetentionMaintenanceSection } from '../components/operations/RetentionMaintenanceSection';
import { t } from '../i18n/i18n';

export const OperationsPage: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">{t('Operations & Maintenance')}</h1>
          <p className="text-sm text-slate-600 dark:text-slate-400">
            {t('Contact alert silences, Nagios/Shinken external command pipe, and database retention maintenance.')}
          </p>
        </div>
        <button
          type="button"
          onClick={() => {
            void qc.invalidateQueries({ queryKey: queryKeys.contactDowntimes });
            void qc.invalidateQueries({ queryKey: queryKeys.maintenanceStats });
          }}
          className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
        >
          <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Refresh All')}
        </button>
      </div>

      <ContactDowntimesSection user={user} />
      <RawCommandPipeSection user={user} />
      <RetentionMaintenanceSection user={user} />
      <NotificationDiagnosticsSection user={user} />
      <CheckDiagnosticsSection user={user} />
    </div>
  );
};
