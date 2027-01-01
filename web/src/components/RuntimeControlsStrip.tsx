// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import {
  Activity,
  Bell,
  BellOff,
  PauseCircle,
  SlidersHorizontal,
  Zap,
} from 'lucide-react';
import { api, getErrorMessage } from '../api/client';
import type { ObjectType } from '../api/types';
import {
  buildRawToggleCommand,
  type RawToggleFeature,
} from '../utils/commandBuilder';
import { t } from '../i18n/i18n';

interface RuntimeControlsProps {
  objectType: ObjectType;
  hostName: string;
  serviceDesc?: string;
  canOperate: boolean;
  activeChecksEnabled: boolean;
  passiveChecksEnabled?: boolean;
  notificationsEnabled: boolean;
  eventHandler?: string;
  eventHandlerEnabled?: boolean;
  activeModulations?: string[];
  onRefresh: () => void;
}

export const RuntimeControlsStrip: React.FC<RuntimeControlsProps> = ({
  objectType,
  hostName,
  serviceDesc,
  canOperate,
  activeChecksEnabled,
  passiveChecksEnabled,
  notificationsEnabled,
  eventHandler,
  eventHandlerEnabled,
  activeModulations,
  onRefresh,
}) => {
  const [busyFeature, setBusyFeature] = useState<string | null>(null);
  const [error, setError] = useState('');

  const handleToggle = async (feature: 'checks' | 'notifications', enabled: boolean) => {
    setBusyFeature(feature);
    setError('');
    try {
      await api.toggleFeature({
        object_type: objectType,
        host_name: hostName,
        service_desc: serviceDesc,
        feature,
        enabled,
      });
      onRefresh();
    } catch (err) {
      setError(getErrorMessage(err, t('Failed to toggle {feature}', { feature })));
    } finally {
      setBusyFeature(null);
    }
  };

  const handleRawToggle = async (feature: RawToggleFeature, enabled: boolean) => {
    const busyKey = `${feature}:${enabled ? 'on' : 'off'}`;
    setBusyFeature(busyKey);
    setError('');
    try {
      const cmd = buildRawToggleCommand(
        { feature, enabled, objectType, hostName, serviceDesc },
        Date.now(),
      );
      await api.sendRawCommand(cmd);
      onRefresh();
    } catch (err) {
      setError(getErrorMessage(err, t('Failed to toggle {feature}', { feature })));
    } finally {
      setBusyFeature(null);
    }
  };

  const hasEventHandler = Boolean(eventHandler);
  const modulations = activeModulations ?? [];
  const hasAutomation = hasEventHandler || modulations.length > 0;

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center gap-2">
        {canOperate ? (
          <>
            <button
              type="button"
              disabled={busyFeature !== null}
              aria-pressed={activeChecksEnabled}
              onClick={() => void handleToggle('checks', !activeChecksEnabled)}
              className={`inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium transition-colors disabled:opacity-50 ${
                activeChecksEnabled
                  ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300 hover:bg-emerald-500/20'
                  : 'border-rose-500/40 bg-rose-500/10 text-rose-800 dark:text-rose-300 hover:bg-rose-500/20'
              }`}
            >
              {activeChecksEnabled ? (
                <Activity className="h-3.5 w-3.5" aria-hidden="true" />
              ) : (
                <PauseCircle className="h-3.5 w-3.5" aria-hidden="true" />
              )}
              {t(activeChecksEnabled ? 'Checks Enabled' : 'Checks Disabled')}
            </button>
            <button
              type="button"
              disabled={busyFeature !== null}
              aria-pressed={notificationsEnabled}
              onClick={() => void handleToggle('notifications', !notificationsEnabled)}
              className={`inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium transition-colors disabled:opacity-50 ${
                notificationsEnabled
                  ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300 hover:bg-emerald-500/20'
                  : 'border-amber-500/40 bg-amber-500/10 text-amber-800 dark:text-amber-300 hover:bg-amber-500/20'
              }`}
            >
              {notificationsEnabled ? (
                <Bell className="h-3.5 w-3.5" aria-hidden="true" />
              ) : (
                <BellOff className="h-3.5 w-3.5" aria-hidden="true" />
              )}
              {t(notificationsEnabled ? 'Notifications Enabled' : 'Notifications Disabled')}
            </button>
            {passiveChecksEnabled !== undefined && (
              <button
                type="button"
                disabled={busyFeature !== null}
                aria-pressed={passiveChecksEnabled}
                onClick={() => void handleRawToggle('passive_checks', !passiveChecksEnabled)}
                className={`inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium transition-colors disabled:opacity-50 ${
                  passiveChecksEnabled
                    ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300 hover:bg-emerald-500/20'
                    : 'border-slate-400/40 bg-slate-500/10 text-slate-600 dark:text-slate-300 hover:bg-slate-500/20'
                }`}
              >
                {t(passiveChecksEnabled ? 'Passive Enabled' : 'Passive Disabled')}
              </button>
            )}
            {eventHandlerEnabled !== undefined && (
              <button
                type="button"
                disabled={busyFeature !== null}
                aria-pressed={eventHandlerEnabled}
                onClick={() => void handleRawToggle('event_handler', !eventHandlerEnabled)}
                className={`inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium transition-colors disabled:opacity-50 ${
                  eventHandlerEnabled
                    ? 'border-amber-500/40 bg-amber-500/10 text-amber-800 dark:text-amber-300 hover:bg-amber-500/20'
                    : 'border-slate-400/40 bg-slate-500/10 text-slate-600 dark:text-slate-300 hover:bg-slate-500/20'
                }`}
              >
                <Zap className="h-3.5 w-3.5" aria-hidden="true" />
                {t(eventHandlerEnabled ? 'Event Handler Enabled' : 'Event Handler Disabled')}
              </button>
            )}
            <div className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2 py-1 text-[11px]">
              <span className="text-slate-600 dark:text-slate-400">{t('Flap:')}</span>
              <button
                type="button"
                disabled={busyFeature !== null}
                onClick={() => void handleRawToggle('flap_detection', true)}
                className="rounded px-1.5 py-0.5 font-medium text-emerald-800 dark:text-emerald-400 hover:bg-emerald-500/15 disabled:opacity-50"
              >
                {t('On')}
              </button>
              <button
                type="button"
                disabled={busyFeature !== null}
                onClick={() => void handleRawToggle('flap_detection', false)}
                className="rounded px-1.5 py-0.5 font-medium text-rose-800 dark:text-rose-400 hover:bg-rose-500/15 disabled:opacity-50"
              >
                {t('Off')}
              </button>
            </div>
          </>
        ) : (
          <>
            <span
              className={`inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1 text-xs font-medium ${
                activeChecksEnabled
                  ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-800 dark:text-emerald-400'
                  : 'border-rose-500/30 bg-rose-500/10 text-rose-800 dark:text-rose-400'
              }`}
            >
              {activeChecksEnabled ? (
                <Activity className="h-3.5 w-3.5" aria-hidden="true" />
              ) : (
                <PauseCircle className="h-3.5 w-3.5" aria-hidden="true" />
              )}
              {t(activeChecksEnabled ? 'Checks Enabled' : 'Checks Disabled')}
            </span>
            <span
              className={`inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1 text-xs font-medium ${
                notificationsEnabled
                  ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-800 dark:text-emerald-400'
                  : 'border-amber-500/30 bg-amber-500/10 text-amber-800 dark:text-amber-400'
              }`}
            >
              {notificationsEnabled ? (
                <Bell className="h-3.5 w-3.5" aria-hidden="true" />
              ) : (
                <BellOff className="h-3.5 w-3.5" aria-hidden="true" />
              )}
              {t(notificationsEnabled ? 'Notifications Enabled' : 'Notifications Disabled')}
            </span>
          </>
        )}
      </div>

      {hasAutomation && (
        <div className="flex flex-wrap items-center gap-3 rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/70 px-3.5 py-2.5 text-xs">
          {hasEventHandler && (
            <div className="flex items-center gap-2">
              <Zap className="h-3.5 w-3.5 text-amber-500 shrink-0" aria-hidden="true" />
              <span className="text-[11px] font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
                {t('Event Handler')}
              </span>
              <span className="rounded-md border border-amber-500/30 bg-amber-500/10 px-2 py-0.5 font-mono text-[11px] font-semibold text-amber-800 dark:text-amber-300">
                {eventHandler}
              </span>
              <span
                className={`rounded px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase ${
                  eventHandlerEnabled
                    ? 'bg-emerald-500/15 text-emerald-800 dark:text-emerald-400'
                    : 'bg-slate-500/15 text-slate-600 dark:text-slate-400'
                }`}
              >
                {eventHandlerEnabled ? t('active') : t('disabled')}
              </span>
            </div>
          )}

          {modulations.length > 0 && (
            <div className="flex flex-wrap items-center gap-1.5">
              <SlidersHorizontal
                className="h-3.5 w-3.5 text-indigo-500 dark:text-indigo-400 shrink-0"
                aria-hidden="true"
              />
              <span className="text-[11px] font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
                {t('Active Modulations')}
              </span>
              {modulations.map((mod) => (
                <span
                  key={mod}
                  className="rounded-md border border-indigo-500/30 bg-indigo-500/10 px-2 py-0.5 font-mono text-[11px] font-semibold text-indigo-700 dark:text-indigo-300"
                >
                  {mod}
                </span>
              ))}
            </div>
          )}
        </div>
      )}

      {error && (
        <div
          role="alert"
          className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-800 dark:text-rose-300"
        >
          {error}
        </div>
      )}
    </div>
  );
};
