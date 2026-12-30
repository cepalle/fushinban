// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useId, useRef, useState } from 'react';
import { X } from 'lucide-react';
import { useFocusTrap } from '../hooks/useFocusTrap';

export type BulkModalKind = 'ack' | 'downtime' | null;

export interface BulkAckParams {
  comment: string;
  sticky: boolean;
  persistent: boolean;
  notify: boolean;
}

export interface BulkDowntimeParams {
  comment: string;
  startTime: string;
  endTime: string;
}

interface Props {
  kind: BulkModalKind;
  count: number;
  objectLabel: string;
  busy: boolean;
  onClose: () => void;
  onSubmitAck: (params: BulkAckParams) => void;
  onSubmitDowntime: (params: BulkDowntimeParams) => void;
}

function toLocalDateTimeInput(date: Date): string {
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(
    date.getHours(),
  )}:${pad(date.getMinutes())}`;
}

export const BulkActionModal: React.FC<Props> = ({
  kind,
  count,
  objectLabel,
  busy,
  onClose,
  onSubmitAck,
  onSubmitDowntime,
}) => {
  const titleId = useId();
  const dialogRef = useRef<HTMLDivElement | null>(null);
  const [comment, setComment] = useState('');
  const [sticky, setSticky] = useState(true);
  const [persistent, setPersistent] = useState(false);
  const [notify, setNotify] = useState(true);
  const [durationPreset, setDurationPreset] = useState<'0.5' | '2' | '6' | '24' | 'custom'>('2');
  const [customStart, setCustomStart] = useState(() => toLocalDateTimeInput(new Date()));
  const [customEnd, setCustomEnd] = useState(() =>
    toLocalDateTimeInput(new Date(Date.now() + 2 * 3600 * 1000)),
  );
  const [formError, setFormError] = useState('');

  useFocusTrap(dialogRef, Boolean(kind), onClose);

  if (!kind) return null;

  const handleSubmit = (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    setFormError('');
    if (kind === 'ack') {
      onSubmitAck({
        comment: comment.trim() || 'Bulk acknowledged via NOC console',
        sticky,
        persistent,
        notify,
      });
      return;
    }

    let start: Date;
    let end: Date;
    if (durationPreset === 'custom') {
      start = new Date(customStart);
      end = new Date(customEnd);
      if (Number.isNaN(start.getTime()) || Number.isNaN(end.getTime()) || end <= start) {
        setFormError('End time must be after start time.');
        return;
      }
    } else {
      start = new Date();
      end = new Date(start.getTime() + Number(durationPreset) * 3600 * 1000);
    }

    onSubmitDowntime({
      comment: comment.trim() || 'Bulk scheduled maintenance',
      startTime: start.toISOString(),
      endTime: end.toISOString(),
    });
  };

  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-labelledby={titleId}
      onClick={(e) => {
        if (e.target === e.currentTarget && !busy) onClose();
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
              {kind === 'ack' ? 'Bulk Acknowledge' : 'Bulk Schedule Downtime'}
            </h3>
            <p className="font-mono text-xs text-slate-400">
              {count} selected {objectLabel}
            </p>
          </div>
          <button
            type="button"
            disabled={busy}
            onClick={onClose}
            aria-label="Close modal"
            className="rounded-lg p-1 text-slate-400 hover:bg-slate-800 hover:text-white disabled:opacity-50"
          >
            <X className="h-4 w-4" aria-hidden="true" />
          </button>
        </div>

        <form onSubmit={handleSubmit} className="space-y-4">
          {kind === 'downtime' && (
            <div className="space-y-2">
              <span className="block text-xs font-medium text-slate-300">Duration</span>
              <div className="flex flex-wrap gap-2" role="group" aria-label="Bulk downtime duration">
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
                    <label htmlFor="bulk-dt-start" className="mb-1 block text-[11px] text-slate-400">
                      Start Time
                    </label>
                    <input
                      id="bulk-dt-start"
                      type="datetime-local"
                      value={customStart}
                      onChange={(e) => setCustomStart(e.target.value)}
                      className="w-full rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 font-mono text-xs"
                    />
                  </div>
                  <div>
                    <label htmlFor="bulk-dt-end" className="mb-1 block text-[11px] text-slate-400">
                      End Time
                    </label>
                    <input
                      id="bulk-dt-end"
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

          <div>
            <label htmlFor="bulk-note" className="mb-1 block text-xs font-medium text-slate-300">
              Note
            </label>
            <textarea
              id="bulk-note"
              rows={3}
              value={comment}
              onChange={(e) => setComment(e.target.value)}
              placeholder="Reason or ticket reference..."
              className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm"
            />
          </div>

          {kind === 'ack' && (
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
          )}

          {formError && (
            <div
              role="alert"
              className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-300"
            >
              {formError}
            </div>
          )}

          <div className="flex justify-end gap-2 pt-2">
            <button
              type="button"
              disabled={busy}
              onClick={onClose}
              className="rounded-lg border border-slate-700 px-3 py-1.5 text-xs font-medium text-slate-300 hover:bg-slate-800 disabled:opacity-50"
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={busy}
              className="rounded-lg bg-sky-600 px-4 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-50"
            >
              {busy ? 'Applying…' : `Apply to ${count}`}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
};
