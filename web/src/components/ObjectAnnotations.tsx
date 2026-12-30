// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import {
  Activity,
  Bell,
  BellOff,
  CheckCircle2,
  Clock,
  MessageSquare,
  PauseCircle,
  SlidersHorizontal,
  Trash2,
  XCircle,
  Zap,
} from 'lucide-react';
import { api } from '../api/client';
import type { Acknowledgement, Comment, Downtime, ObjectType } from '../api/types';
import { sanitizeCommandField } from '../utils/bulkActions';
import { formatNagiosDate, useDateFormat } from '../utils/dateFormat';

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

type RawToggleFeature = 'passive_checks' | 'event_handler' | 'flap_detection';

function buildRawToggleCommand(
  feature: RawToggleFeature,
  enabled: boolean,
  objectType: ObjectType,
  hostName: string,
  serviceDesc?: string,
): string {
  const ts = Math.floor(Date.now() / 1000);
  const host = sanitizeCommandField(hostName);
  const svc = sanitizeCommandField(serviceDesc ?? '');
  const verb = enabled ? 'ENABLE' : 'DISABLE';
  const isSvc = objectType === 'service' && svc.length > 0;
  switch (feature) {
    case 'passive_checks':
      return isSvc
        ? `[${ts}] ${verb}_PASSIVE_SVC_CHECKS;${host};${svc}`
        : `[${ts}] ${verb}_PASSIVE_HOST_CHECKS;${host}`;
    case 'event_handler':
      return isSvc
        ? `[${ts}] ${verb}_SVC_EVENT_HANDLER;${host};${svc}`
        : `[${ts}] ${verb}_HOST_EVENT_HANDLER;${host}`;
    case 'flap_detection':
      return isSvc
        ? `[${ts}] ${verb}_SVC_FLAP_DETECTION;${host};${svc}`
        : `[${ts}] ${verb}_HOST_FLAP_DETECTION;${host}`;
  }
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
      setError(err instanceof Error ? err.message : `Failed to toggle ${feature}`);
    } finally {
      setBusyFeature(null);
    }
  };

  const handleRawToggle = async (feature: RawToggleFeature, enabled: boolean) => {
    const busyKey = `${feature}:${enabled ? 'on' : 'off'}`;
    setBusyFeature(busyKey);
    setError('');
    try {
      const cmd = buildRawToggleCommand(feature, enabled, objectType, hostName, serviceDesc);
      await api.sendRawCommand(cmd);
      onRefresh();
    } catch (err) {
      setError(err instanceof Error ? err.message : `Failed to toggle ${feature}`);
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
                  ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300 hover:bg-emerald-500/20'
                  : 'border-rose-500/40 bg-rose-500/10 text-rose-700 dark:text-rose-300 hover:bg-rose-500/20'
              }`}
            >
              {activeChecksEnabled ? <Activity className="h-3.5 w-3.5" /> : <PauseCircle className="h-3.5 w-3.5" />}
              Checks {activeChecksEnabled ? 'Enabled' : 'Disabled'}
            </button>
            <button
              type="button"
              disabled={busyFeature !== null}
              aria-pressed={notificationsEnabled}
              onClick={() => void handleToggle('notifications', !notificationsEnabled)}
              className={`inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium transition-colors disabled:opacity-50 ${
                notificationsEnabled
                  ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300 hover:bg-emerald-500/20'
                  : 'border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-300 hover:bg-amber-500/20'
              }`}
            >
              {notificationsEnabled ? <Bell className="h-3.5 w-3.5" /> : <BellOff className="h-3.5 w-3.5" />}
              Notifications {notificationsEnabled ? 'Enabled' : 'Disabled'}
            </button>
            {passiveChecksEnabled !== undefined && (
              <button
                type="button"
                disabled={busyFeature !== null}
                aria-pressed={passiveChecksEnabled}
                onClick={() => void handleRawToggle('passive_checks', !passiveChecksEnabled)}
                className={`inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium transition-colors disabled:opacity-50 ${
                  passiveChecksEnabled
                    ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300 hover:bg-emerald-500/20'
                    : 'border-slate-400/40 bg-slate-500/10 text-slate-600 dark:text-slate-300 hover:bg-slate-500/20'
                }`}
              >
                Passive {passiveChecksEnabled ? 'Enabled' : 'Disabled'}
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
                    ? 'border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-300 hover:bg-amber-500/20'
                    : 'border-slate-400/40 bg-slate-500/10 text-slate-600 dark:text-slate-300 hover:bg-slate-500/20'
                }`}
              >
                <Zap className="h-3.5 w-3.5" aria-hidden="true" />
                Event Handler {eventHandlerEnabled ? 'Enabled' : 'Disabled'}
              </button>
            )}
            <div className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 px-2 py-1 text-[11px]">
              <span className="text-slate-500 dark:text-slate-400">Flap:</span>
              <button
                type="button"
                disabled={busyFeature !== null}
                onClick={() => void handleRawToggle('flap_detection', true)}
                className="rounded px-1.5 py-0.5 font-medium text-emerald-600 dark:text-emerald-400 hover:bg-emerald-500/15 disabled:opacity-50"
              >
                On
              </button>
              <button
                type="button"
                disabled={busyFeature !== null}
                onClick={() => void handleRawToggle('flap_detection', false)}
                className="rounded px-1.5 py-0.5 font-medium text-rose-600 dark:text-rose-400 hover:bg-rose-500/15 disabled:opacity-50"
              >
                Off
              </button>
            </div>
          </>
        ) : (
          <>
            <span
              className={`inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1 text-xs font-medium ${
                activeChecksEnabled
                  ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-600 dark:text-emerald-400'
                  : 'border-rose-500/30 bg-rose-500/10 text-rose-600 dark:text-rose-400'
              }`}
            >
              {activeChecksEnabled ? <Activity className="h-3.5 w-3.5" /> : <PauseCircle className="h-3.5 w-3.5" />}
              Checks {activeChecksEnabled ? 'Enabled' : 'Disabled'}
            </span>
            <span
              className={`inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1 text-xs font-medium ${
                notificationsEnabled
                  ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-600 dark:text-emerald-400'
                  : 'border-amber-500/30 bg-amber-500/10 text-amber-600 dark:text-amber-400'
              }`}
            >
              {notificationsEnabled ? <Bell className="h-3.5 w-3.5" /> : <BellOff className="h-3.5 w-3.5" />}
              Notifications {notificationsEnabled ? 'Enabled' : 'Disabled'}
            </span>
          </>
        )}
      </div>

      {hasAutomation && (
        <div className="flex flex-wrap items-center gap-3 rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/70 px-3.5 py-2.5 text-xs">
          {hasEventHandler && (
            <div className="flex items-center gap-2">
              <Zap className="h-3.5 w-3.5 text-amber-500 shrink-0" />
              <span className="text-[11px] font-semibold uppercase tracking-wider text-slate-500 dark:text-slate-400">
                Event Handler
              </span>
              <span className="rounded-md border border-amber-500/30 bg-amber-500/10 px-2 py-0.5 font-mono text-[11px] font-semibold text-amber-700 dark:text-amber-300">
                {eventHandler}
              </span>
              <span
                className={`rounded px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase ${
                  eventHandlerEnabled
                    ? 'bg-emerald-500/15 text-emerald-600 dark:text-emerald-400'
                    : 'bg-slate-500/15 text-slate-500 dark:text-slate-400'
                }`}
              >
                {eventHandlerEnabled ? 'active' : 'disabled'}
              </span>
            </div>
          )}

          {modulations.length > 0 && (
            <div className="flex flex-wrap items-center gap-1.5">
              <SlidersHorizontal className="h-3.5 w-3.5 text-indigo-500 dark:text-indigo-400 shrink-0" />
              <span className="text-[11px] font-semibold uppercase tracking-wider text-slate-500 dark:text-slate-400">
                Active Modulations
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
          className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-600 dark:text-rose-300"
        >
          {error}
        </div>
      )}
    </div>
  );
};

interface ObjectAnnotationsProps {
  objectType: ObjectType;
  hostName: string;
  serviceDesc?: string;
  canOperate: boolean;
  acknowledged: boolean;
  acknowledgements: Acknowledgement[];
  downtimes: Downtime[];
  comments: Comment[];
  onRefresh: () => void;
}

export const ObjectAnnotationsSection: React.FC<ObjectAnnotationsProps> = ({
  objectType,
  hostName,
  serviceDesc,
  canOperate,
  acknowledged,
  acknowledgements,
  downtimes,
  comments,
  onRefresh,
}) => {
  const [dateFormat] = useDateFormat();
  const [busyKey, setBusyKey] = useState<string | null>(null);
  const [error, setError] = useState('');

  const visibleDowntimes = downtimes.filter((d) => !d.cancelled);

  const runAction = async (key: string, fn: () => Promise<unknown>) => {
    setBusyKey(key);
    setError('');
    try {
      await fn();
      onRefresh();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Action failed');
    } finally {
      setBusyKey(null);
    }
  };

  return (
    <div className="space-y-3">
      {error && (
        <div className="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 text-xs text-rose-600 dark:text-rose-300">
          {error}
        </div>
      )}

      <div className="grid gap-6 lg:grid-cols-3">
        {/* Active Acknowledgements */}
        <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
          <div className="flex items-center justify-between gap-2">
            <h2 className="inline-flex items-center gap-2 text-sm font-semibold">
              <CheckCircle2 className="h-4 w-4 text-sky-500" />
              Active Acknowledgements ({acknowledgements.length})
            </h2>
            {canOperate && (acknowledgements.length > 0 || acknowledged) && (
              <button
                type="button"
                disabled={busyKey !== null}
                onClick={() => void runAction('remove-ack', () => api.removeAck(objectType, hostName, serviceDesc))}
                className="inline-flex items-center gap-1 rounded-lg border border-rose-500/40 bg-rose-500/10 px-2.5 py-1 text-[11px] font-medium text-rose-600 dark:text-rose-300 hover:bg-rose-500/20 disabled:opacity-50"
              >
                <XCircle className="h-3 w-3" /> Remove Ack
              </button>
            )}
          </div>

          {acknowledgements.length === 0 ? (
            <div className="text-xs text-slate-500">
              {acknowledged ? 'Acknowledged (no detailed entry recorded).' : 'No active acknowledgements.'}
            </div>
          ) : (
            <div className="space-y-2.5">
              {acknowledgements.map((ack) => (
                <div
                  key={ack.id}
                  className="rounded-xl border border-sky-500/20 bg-sky-500/5 p-3 text-xs space-y-1.5"
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <span className="font-mono font-semibold text-sky-700 dark:text-sky-300">{ack.author}</span>
                    <div className="flex items-center gap-1">
                      {ack.sticky && (
                        <span className="rounded bg-sky-500/20 px-1.5 py-0.5 text-[10px] font-semibold uppercase text-sky-700 dark:text-sky-300">
                          sticky
                        </span>
                      )}
                      {ack.persistent && (
                        <span className="rounded bg-indigo-500/20 px-1.5 py-0.5 text-[10px] font-semibold uppercase text-indigo-700 dark:text-indigo-300">
                          persistent
                        </span>
                      )}
                    </div>
                  </div>
                  <p className="text-slate-700 dark:text-slate-300">{ack.comment || 'Acknowledged'}</p>
                  <div className="font-mono text-[10px] text-slate-500 tabular-nums">
                    {formatNagiosDate(ack.created_at, dateFormat)}
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>

        {/* Active & Scheduled Downtimes */}
        <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
          <div className="flex items-center justify-between gap-2">
            <h2 className="inline-flex items-center gap-2 text-sm font-semibold">
              <Clock className="h-4 w-4 text-amber-500" />
              Downtimes ({visibleDowntimes.length})
            </h2>
          </div>

          {visibleDowntimes.length === 0 ? (
            <div className="text-xs text-slate-500">No active or scheduled downtimes.</div>
          ) : (
            <div className="space-y-2.5">
              {visibleDowntimes.map((dt) => {
                const isScheduled = !dt.active && new Date(dt.end_time).getTime() > Date.now();
                return (
                  <div
                    key={dt.id}
                    className="rounded-xl border border-amber-500/25 bg-amber-500/5 p-3 text-xs space-y-1.5"
                  >
                    <div className="flex items-center justify-between gap-2">
                      <div className="flex items-center gap-1.5">
                        <span
                          className={`rounded px-1.5 py-0.5 text-[10px] font-semibold uppercase ${
                            dt.active
                              ? 'bg-amber-500/20 text-amber-700 dark:text-amber-300'
                              : isScheduled
                                ? 'bg-sky-500/20 text-sky-700 dark:text-sky-300'
                                : 'bg-slate-500/20 text-slate-600 dark:text-slate-400'
                          }`}
                        >
                          {dt.active ? 'Active' : isScheduled ? 'Scheduled' : 'Ended'}
                        </span>
                        <span className="font-mono font-semibold text-slate-700 dark:text-slate-200">{dt.author}</span>
                      </div>
                      {canOperate && (
                        <button
                          type="button"
                          disabled={busyKey !== null}
                          onClick={() => void runAction(`dt-${dt.id}`, () => api.cancelDowntime(dt.id, hostName))}
                          className="inline-flex items-center gap-1 rounded-md border border-rose-500/40 bg-rose-500/10 px-2 py-0.5 text-[10px] font-medium text-rose-600 dark:text-rose-300 hover:bg-rose-500/20 disabled:opacity-50"
                        >
                          <XCircle className="h-3 w-3" /> Cancel Downtime
                        </button>
                      )}
                    </div>
                    <p className="text-slate-700 dark:text-slate-300">{dt.comment || 'Scheduled maintenance'}</p>
                    <div className="font-mono text-[10px] text-slate-500 tabular-nums">
                      {formatNagiosDate(dt.start_time, dateFormat)} → {formatNagiosDate(dt.end_time, dateFormat)}
                    </div>
                  </div>
                );
              })}
            </div>
          )}
        </div>

        {/* Comments */}
        <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
          <div className="flex items-center justify-between gap-2">
            <h2 className="inline-flex items-center gap-2 text-sm font-semibold">
              <MessageSquare className="h-4 w-4 text-slate-500 dark:text-slate-400" />
              Comments ({comments.length})
            </h2>
          </div>

          {comments.length === 0 ? (
            <div className="text-xs text-slate-500">No operator comments yet.</div>
          ) : (
            <div className="space-y-2.5">
              {comments.map((c) => (
                <div
                  key={c.id}
                  className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/60 p-3 text-xs space-y-1.5"
                >
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-1.5">
                      <span className="font-mono font-semibold text-slate-700 dark:text-slate-200">{c.author}</span>
                      {c.persistent && (
                        <span className="rounded bg-slate-500/20 px-1.5 py-0.5 text-[10px] font-semibold uppercase text-slate-600 dark:text-slate-300">
                          persistent
                        </span>
                      )}
                    </div>
                    {canOperate && (
                      <button
                        type="button"
                        disabled={busyKey !== null}
                        onClick={() => void runAction(`comment-${c.id}`, () => api.deleteComment(c.id, hostName))}
                        className="inline-flex items-center gap-1 rounded-md border border-rose-500/40 bg-rose-500/10 px-2 py-0.5 text-[10px] font-medium text-rose-600 dark:text-rose-300 hover:bg-rose-500/20 disabled:opacity-50"
                      >
                        <Trash2 className="h-3 w-3" /> Delete Comment
                      </button>
                    )}
                  </div>
                  <p className="text-slate-700 dark:text-slate-300">{c.content}</p>
                  <div className="font-mono text-[10px] text-slate-500 tabular-nums">
                    {formatNagiosDate(c.created_at, dateFormat)}
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      </div>
    </div>
  );
};
