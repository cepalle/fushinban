// SPDX-License-Identifier: AGPL-3.0-or-later

import { useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { api, errorText } from '../api/client';
import { invalidateAfterCommand } from '../api/queryKeys';
import type {
  BulkCommandRequest,
  BulkCommandResponse,
  BulkCommandTarget,
  HostStatus,
  ServiceStatus,
} from '../api/types';
import type { BulkToggleAction } from '../components/BulkActionBar';
import type {
  BulkAckParams,
  BulkDowntimeParams,
  BulkModalKind,
} from '../components/BulkActionModal';
import type { CommandTarget, ObjectListDefinition } from '../components/objects/objectList';
import type { ToastNotice } from '../components/ToastBanner';
import { type Message, msg, phrase } from '../i18n/i18n';
import {
  formatBulkCommandChunkFailureNotice,
  formatBulkCommandNotice,
} from '../utils/bulkActions';
import { useBulkSelection } from './useBulkSelection';

export const MAX_BULK_TARGETS = 500;

export type BulkDisableAction = 'disable_notifications' | 'disable_checks';

export interface BulkCommandChunkOutcome {
  readonly response: BulkCommandResponse;
  readonly completedChunks: number;
  readonly abortedTargets: number;
  readonly chunkError?: unknown;
}

const TOGGLE_TITLES: Record<BulkToggleAction, Message> = {
  disable_notifications: msg('Bulk disable alerts'),
  enable_notifications: msg('Bulk enable alerts'),
  disable_checks: msg('Bulk disable checks'),
  enable_checks: msg('Bulk enable checks'),
};

function toBulkTarget<T extends HostStatus | ServiceStatus>(
  targetFn: (item: T) => CommandTarget,
  item: T,
): BulkCommandTarget {
  const { host_name, service_desc } = targetFn(item);
  return service_desc ? { host_name, service_desc } : { host_name };
}

/**
 * Executes a bulk command in chunks of up to 500 targets. If a later chunk throws,
 * earlier chunks' succeeded/failed/denied counts are preserved alongside the error
 * and remaining unprocessed target count instead of being discarded.
 */
export async function executeBulkCommandChunks(
  req: BulkCommandRequest,
  send: (chunkReq: BulkCommandRequest) => Promise<BulkCommandResponse> = api.bulkCommand,
): Promise<BulkCommandChunkOutcome> {
  if (req.targets.length <= MAX_BULK_TARGETS) {
    try {
      const res = await send(req);
      return { response: res, completedChunks: 1, abortedTargets: 0 };
    } catch (err) {
      return {
        response: {
          action: req.action,
          requested: 0,
          succeeded: 0,
          failed: 0,
          denied: 0,
          results: [],
        },
        completedChunks: 0,
        abortedTargets: req.targets.length,
        chunkError: err,
      };
    }
  }

  const aggregated: BulkCommandResponse = {
    action: req.action,
    requested: 0,
    succeeded: 0,
    failed: 0,
    denied: 0,
    results: [],
  };
  let completedChunks = 0;
  let processedTargets = 0;

  for (let i = 0; i < req.targets.length; i += MAX_BULK_TARGETS) {
    const chunk = req.targets.slice(i, i + MAX_BULK_TARGETS);
    try {
      const res = await send({ ...req, targets: chunk });
      aggregated.requested += res.requested;
      aggregated.succeeded += res.succeeded;
      aggregated.failed += res.failed;
      aggregated.denied += res.denied;
      aggregated.results.push(...res.results);
      completedChunks += 1;
      processedTargets += chunk.length;
    } catch (err) {
      return {
        response: aggregated,
        completedChunks,
        abortedTargets: req.targets.length - processedTargets,
        chunkError: err,
      };
    }
  }
  return { response: aggregated, completedChunks, abortedTargets: 0 };
}

/**
 * Selection of a list of hosts or services, and universal single-call bulk commands sent via
 * `POST /api/v1/commands/bulk`. A completed command empties the selection and closes its dialog.
 */
export function useBulkCommands<T extends HostStatus | ServiceStatus>(
  { getKey, target, isProblem, text }: ObjectListDefinition<T>,
  items: readonly T[],
  resetKey: string,
  onNotice: (notice: ToastNotice) => void,
) {
  const qc = useQueryClient();
  const selection = useBulkSelection(items, getKey, resetKey);
  const [modal, setModal] = useState<BulkModalKind>(null);
  const [confirmToggle, setConfirmToggle] = useState<BulkDisableAction | null>(null);
  const [busy, setBusy] = useState(false);

  const { selectedItems } = selection;
  // Only problems can be acknowledged.
  const problems = selectedItems.filter(isProblem);
  const unacknowledged = problems.filter((item) => !item.acknowledged);

  const runBulk = async (
    title: Message,
    targets: readonly T[],
    buildRequest: (bulkTargets: BulkCommandTarget[]) => BulkCommandRequest,
  ) => {
    if (targets.length === 0) return;
    setBusy(true);
    try {
      const bulkTargets = targets.map((item) => toBulkTarget(target, item));
      const outcome = await executeBulkCommandChunks(buildRequest(bulkTargets));
      if (outcome.chunkError !== undefined) {
        if (outcome.completedChunks === 0) {
          onNotice({
            kind: 'error',
            message: errorText(outcome.chunkError, phrase('Bulk command failed')),
          });
        } else {
          onNotice(
            formatBulkCommandChunkFailureNotice(
              phrase(title),
              outcome.response,
              outcome.abortedTargets,
              outcome.chunkError,
            ),
          );
          if (outcome.response.succeeded > 0) {
            void invalidateAfterCommand(qc);
          }
        }
        setModal(null);
        setConfirmToggle(null);
        return;
      }
      onNotice(formatBulkCommandNotice(phrase(title), phrase(text.counted), outcome.response));
      setModal(null);
      setConfirmToggle(null);
      selection.clear();
      void invalidateAfterCommand(qc);
    } catch (err) {
      onNotice({ kind: 'error', message: errorText(err, phrase('Bulk command failed')) });
      setModal(null);
      setConfirmToggle(null);
    } finally {
      setBusy(false);
    }
  };

  const toggle = (action: BulkToggleAction) =>
    runBulk(TOGGLE_TITLES[action], selectedItems, (targets) => ({ action, targets }));

  const requestToggle = (action: BulkToggleAction) => {
    if (action === 'disable_notifications' || action === 'disable_checks') {
      setConfirmToggle(action);
      return;
    }
    void toggle(action);
  };

  return {
    selection,
    problems,
    acknowledgedCount: problems.length - unacknowledged.length,
    modal,
    setModal,
    confirmToggle: selection.selectedCount > 0 ? confirmToggle : null,
    setConfirmToggle,
    busy,
    recheck: () =>
      runBulk(msg('Bulk recheck'), selectedItems, (targets) => ({
        action: 'force_check',
        targets,
      })),
    acknowledge: ({ includeAcknowledged, comment, sticky, persistent, notify }: BulkAckParams) =>
      runBulk(msg('Bulk acknowledge'), includeAcknowledged ? problems : unacknowledged, (targets) => ({
        action: 'acknowledge',
        targets,
        comment,
        sticky,
        persistent,
        notify,
      })),
    scheduleDowntime: ({ comment, startTime, endTime }: BulkDowntimeParams) =>
      runBulk(msg('Bulk downtime'), selectedItems, (targets) => ({
        action: 'downtime',
        targets,
        comment,
        start_time: startTime,
        end_time: endTime,
      })),
    toggle,
    requestToggle,
  };
}
