// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useId, useRef, useState } from 'react';
import { useMutation } from '@tanstack/react-query';
import { X } from 'lucide-react';
import type { ObjectType } from '../api/types';
import { api } from '../api/client';
import { useFocusTrap } from '../hooks/useFocusTrap';
import { assertNever } from '../utils/assertNever';
import { sanitizeCommandField } from '../utils/bulkActions';

export type ModalKind = 'ack' | 'downtime' | 'comment' | 'passive' | 'custom_notification' | null;

interface Props {
  kind: ModalKind;
  objectType: ObjectType;
  hostName: string;
  serviceDesc?: string;
  author?: string;
  onClose: () => void;
  onSuccess: () => void;
}

type DowntimePreset = '0.5' | '2' | '6' | '24' | 'custom';

function toLocalDateTimeInput(date: Date): string {
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(
    date.getHours(),
  )}:${pad(date.getMinutes())}`;
}

export const CommandModal: React.FC<Props> = ({
  kind,
  objectType,
  hostName,
  serviceDesc,
  author = 'console',
  onClose,
  onSuccess,
}) => {
  const titleId = useId();
  const dialogRef = useRef<HTMLDivElement | null>(null);
  const [comment, setComment] = useState('');
  const [sticky, setSticky] = useState(true);
  const [persistent, setPersistent] = useState(false);
  const [notify, setNotify] = useState(true);
  const [ackExpire, setAckExpire] = useState('');
  const [broadcast, setBroadcast] = useState(false);
  const [forced, setForced] = useState(false);
  const [durationPreset, setDurationPreset] = useState<DowntimePreset>('2');
  const [customStart, setCustomStart] = useState(() => toLocalDateTimeInput(new Date()));
  const [customEnd, setCustomEnd] = useState(() =>
    toLocalDateTimeInput(new Date(Date.now() + 2 * 3600 * 1000)),
  );
  const [validationError, setValidationError] = useState('');
  const [exitCode, setExitCode] = useState(0);
  const [output, setOutput] = useState('OK - manual passive result');
  const [perfRaw, setPerfRaw] = useState('');

  useFocusTrap(dialogRef, Boolean(kind), onClose);

  const mutation = useMutation({
    mutationFn: async () => {
      if (!kind) {
        throw new Error('CommandModal submitted without an active kind');
      }
      switch (kind) {
        case 'ack': {
          const note = comment || 'Acknowledged via NOC console';
          if (ackExpire.trim()) {
            const expireDate = new Date(ackExpire);
            if (Number.isNaN(expireDate.getTime()) || expireDate.getTime() <= Date.now()) {
              throw new Error('Expiration time must be in the future.');
            }
            const expUnix = Math.floor(expireDate.getTime() / 1000);
            const stickyCode = sticky ? 2 : 1;
            const notifyCode = notify ? 1 : 0;
            const persistCode = persistent ? 1 : 0;
            const safeAuthor = sanitizeCommandField(author) || 'console';
            const safeComment = sanitizeCommandField(note) || 'Acknowledged via NOC console';
            const safeHost = sanitizeCommandField(hostName);
            const safeSvc = sanitizeCommandField(serviceDesc ?? '');
            const line =
              objectType === 'service' && safeSvc
                ? `[${Math.floor(Date.now() / 1000)}] ACKNOWLEDGE_SVC_PROBLEM_EXPIRE;${safeHost};${safeSvc};${stickyCode};${notifyCode};${persistCode};${expUnix};${safeAuthor};${safeComment}`
                : `[${Math.floor(Date.now() / 1000)}] ACKNOWLEDGE_HOST_PROBLEM_EXPIRE;${safeHost};${stickyCode};${notifyCode};${persistCode};${expUnix};${safeAuthor};${safeComment}`;
            return api.sendRawCommand(line);
          }
          return api.acknowledge({
            object_type: objectType,
            host_name: hostName,
            service_desc: serviceDesc,
            comment: note,
            sticky,
            persistent,
            notify,
          });
        }
        case 'downtime': {
          let start: Date;
          let end: Date;
          if (durationPreset === 'custom') {
            start = new Date(customStart);
            end = new Date(customEnd);
            if (Number.isNaN(start.getTime()) || Number.isNaN(end.getTime()) || end <= start) {
              throw new Error('End time must be after start time.');
            }
          } else {
            start = new Date();
            end = new Date(start.getTime() + Number(durationPreset) * 3600 * 1000);
          }
          return api.scheduleDowntime({
            object_type: objectType,
            host_name: hostName,
            service_desc: serviceDesc,
            comment: comment || 'Scheduled maintenance',
            start_time: start.toISOString(),
            end_time: end.toISOString(),
          });
        }
        case 'comment':
          return api.addComment({
            object_type: objectType,
            host_name: hostName,
            service_desc: serviceDesc,
            content: comment,
            persistent,
          });
        case 'custom_notification': {
          const safeComment = sanitizeCommandField(comment);
          if (!safeComment) {
            throw new Error('Comment is required for custom notifications.');
          }
          const opts = (broadcast ? 1 : 0) | (forced ? 2 : 0);
          const safeAuthor = sanitizeCommandField(author) || 'console';
          const safeHost = sanitizeCommandField(hostName);
          const safeSvc = sanitizeCommandField(serviceDesc ?? '');
          const line =
            objectType === 'service' && safeSvc
              ? `[${Math.floor(Date.now() / 1000)}] SEND_CUSTOM_SVC_NOTIFICATION;${safeHost};${safeSvc};${opts};${safeAuthor};${safeComment}`
              : `[${Math.floor(Date.now() / 1000)}] SEND_CUSTOM_HOST_NOTIFICATION;${safeHost};${opts};${safeAuthor};${safeComment}`;
          return api.sendRawCommand(line);
        }
        case 'passive':
          return api.submitPassive({
            host_name: hostName,
            service_desc: serviceDesc,
            exit_code: exitCode,
            output,
            perfdata_raw: perfRaw || undefined,
          });
        default:
          return assertNever(kind, 'CommandModal kind');
      }
    },
    onSuccess: () => {
      onSuccess();
      onClose();
    },
  });

  if (!kind) return null;

  const target = serviceDesc ? `${hostName} / ${serviceDesc}` : hostName;

  const submit = (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    setValidationError('');
    if (kind === 'downtime' && durationPreset === 'custom') {
      const start = new Date(customStart);
      const end = new Date(customEnd);
      if (Number.isNaN(start.getTime()) || Number.isNaN(end.getTime()) || end <= start) {
        setValidationError('End time must be after start time.');
        return;
      }
    }
    if (kind === 'ack' && ackExpire.trim()) {
      const expireDate = new Date(ackExpire);
      if (Number.isNaN(expireDate.getTime()) || expireDate.getTime() <= Date.now()) {
        setValidationError('Expiration time must be in the future.');
        return;
      }
    }
    mutation.mutate();
  };

  const titles: Record<NonNullable<ModalKind>, string> = {
    ack: 'Acknowledge Problem',
    downtime: 'Schedule Downtime',
    comment: 'Add Operator Comment',
    custom_notification: 'Send Custom Notification',
    passive: 'Submit Passive Check Result',
  };

  const errMsg = validationError || (mutation.error ? mutation.error.message || 'Command failed' : '');

  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-labelledby={titleId}
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 p-4 backdrop-blur-xs"
    >
      <div
        ref={dialogRef}
        className="w-full max-w-md rounded-2xl border border-slate-700 bg-slate-900 p-5 shadow-2xl text-slate-100"
      >
        <div className="mb-4 flex items-center justify-between">
          <div>
            <h3 id={titleId} className="text-base font-semibold">
              {titles[kind]}
            </h3>
            <p className="text-xs font-mono text-slate-400">{target}</p>
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label="Close modal"
            className="rounded-lg p-1 text-slate-400 hover:bg-slate-800 hover:text-white"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        <form onSubmit={submit} className="space-y-4">
          {kind === 'downtime' && (
            <div className="space-y-2">
              <span className="block text-xs font-medium text-slate-300">Duration</span>
              <div className="flex flex-wrap gap-2" role="group" aria-label="Downtime duration">
                {(
                  [
                    { id: '0.5', label: '30m' },
                    { id: '2', label: '2h' },
                    { id: '6', label: '6h' },
                    { id: '24', label: '24h' },
                    { id: 'custom', label: 'Custom' },
                  ] as const
                ).map((p) => (
                  <button
                    key={p.id}
                    type="button"
                    aria-pressed={durationPreset === p.id}
                    onClick={() => setDurationPreset(p.id)}
                    className={`rounded-lg border px-3 py-1.5 text-xs font-medium ${
                      durationPreset === p.id
                        ? 'border-sky-500 bg-sky-500/20 text-sky-300'
                        : 'border-slate-700 bg-slate-800 text-slate-300'
                    }`}
                  >
                    {p.label}
                  </button>
                ))}
              </div>

              {durationPreset === 'custom' && (
                <div className="grid gap-3 sm:grid-cols-2 pt-1">
                  <div>
                    <label htmlFor="cmd-dt-start" className="mb-1 block text-[11px] text-slate-400">
                      Start Time
                    </label>
                    <input
                      id="cmd-dt-start"
                      type="datetime-local"
                      value={customStart}
                      onChange={(e) => setCustomStart(e.target.value)}
                      className="w-full rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 font-mono text-xs"
                    />
                  </div>
                  <div>
                    <label htmlFor="cmd-dt-end" className="mb-1 block text-[11px] text-slate-400">
                      End Time
                    </label>
                    <input
                      id="cmd-dt-end"
                      type="datetime-local"
                      value={customEnd}
                      onChange={(e) => setCustomEnd(e.target.value)}
                      className="w-full rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 font-mono text-xs"
                    />
                  </div>
                </div>
              )}
            </div>
          )}

          {kind === 'passive' ? (
            <>
              <div>
                <label htmlFor="cmd-exit-state" className="mb-1 block text-xs font-medium text-slate-300">
                  Exit State
                </label>
                <select
                  id="cmd-exit-state"
                  value={exitCode}
                  onChange={(e) => setExitCode(Number(e.target.value))}
                  className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm"
                >
                  <option value={0}>0 — {objectType === 'host' ? 'UP' : 'OK'}</option>
                  <option value={1}>1 — {objectType === 'host' ? 'DOWN' : 'WARNING'}</option>
                  <option value={2}>2 — {objectType === 'host' ? 'UNREACHABLE' : 'CRITICAL'}</option>
                  {objectType !== 'host' && <option value={3}>3 — UNKNOWN</option>}
                </select>
              </div>
              <div>
                <label htmlFor="cmd-passive-output" className="mb-1 block text-xs font-medium text-slate-300">
                  Output
                </label>
                <input
                  id="cmd-passive-output"
                  value={output}
                  onChange={(e) => setOutput(e.target.value)}
                  className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm"
                  required
                />
              </div>
              <div>
                <label htmlFor="cmd-passive-perf" className="mb-1 block text-xs font-medium text-slate-300">
                  Perfdata (optional)
                </label>
                <input
                  id="cmd-passive-perf"
                  value={perfRaw}
                  onChange={(e) => setPerfRaw(e.target.value)}
                  placeholder="latency=12.4ms;100;200;0"
                  className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm font-mono"
                />
              </div>
            </>
          ) : (
            <div>
              <label htmlFor="cmd-note" className="mb-1 block text-xs font-medium text-slate-300">
                {kind === 'comment' || kind === 'custom_notification' ? 'Comment' : 'Note'}
              </label>
              <textarea
                id="cmd-note"
                rows={3}
                value={comment}
                onChange={(e) => setComment(e.target.value)}
                required={kind === 'comment' || kind === 'custom_notification'}
                placeholder="Reason or ticket reference..."
                className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm"
              />
            </div>
          )}

          {kind === 'ack' && (
            <div className="space-y-3">
              <div className="flex flex-wrap gap-4 text-xs text-slate-300">
                <label className="flex items-center gap-1.5">
                  <input
                    type="checkbox"
                    checked={sticky}
                    onChange={(e) => setSticky(e.target.checked)}
                  />{' '}
                  Sticky
                </label>
                <label className="flex items-center gap-1.5">
                  <input
                    type="checkbox"
                    checked={persistent}
                    onChange={(e) => setPersistent(e.target.checked)}
                  />{' '}
                  Persistent
                </label>
                <label className="flex items-center gap-1.5">
                  <input
                    type="checkbox"
                    checked={notify}
                    onChange={(e) => setNotify(e.target.checked)}
                  />{' '}
                  Notify contacts
                </label>
              </div>
              <div>
                <label htmlFor="cmd-ack-expire" className="mb-1 block text-[11px] text-slate-400">
                  Expire at (optional, uses ACKNOWLEDGE_*_EXPIRE)
                </label>
                <input
                  id="cmd-ack-expire"
                  type="datetime-local"
                  value={ackExpire}
                  onChange={(e) => setAckExpire(e.target.value)}
                  className="w-full rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 font-mono text-xs"
                />
              </div>
            </div>
          )}

          {kind === 'custom_notification' && (
            <div className="flex flex-wrap gap-4 text-xs text-slate-300">
              <label className="flex items-center gap-1.5">
                <input
                  type="checkbox"
                  checked={broadcast}
                  onChange={(e) => setBroadcast(e.target.checked)}
                />{' '}
                Broadcast (all contacts)
              </label>
              <label className="flex items-center gap-1.5">
                <input
                  type="checkbox"
                  checked={forced}
                  onChange={(e) => setForced(e.target.checked)}
                />{' '}
                Forced (ignore downtime/period)
              </label>
            </div>
          )}

          {kind === 'comment' && (
            <label className="flex items-center gap-1.5 text-xs text-slate-300">
              <input
                type="checkbox"
                checked={persistent}
                onChange={(e) => setPersistent(e.target.checked)}
              />{' '}
              Persistent
            </label>
          )}

          {errMsg && (
            <div
              role="alert"
              className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-300"
            >
              {errMsg}
            </div>
          )}

          <div className="flex justify-end gap-2 pt-2">
            <button
              type="button"
              onClick={onClose}
              className="rounded-lg border border-slate-700 px-3 py-1.5 text-xs font-medium text-slate-300 hover:bg-slate-800"
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={mutation.isPending}
              className="rounded-lg bg-sky-600 px-4 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-50"
            >
              {mutation.isPending ? 'Sending…' : 'Submit'}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
};
