// SPDX-License-Identifier: AGPL-3.0-or-later

import { useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { errorText } from '../api/client';
import { invalidateAfterCommand } from '../api/queryKeys';
import type {
  BulkCommandRequest,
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
  MAX_BULK_COMMAND_TARGETS,
  executeBulkCommand,
  formatBulkCommandChunkFailureNotice,
  formatBulkCommandNotice,
  type BulkCommandChunkOutcome,
} from '../utils/bulkActions';
import { useBulkSelection } from './useBulkSelection';

export const MAX_BULK_TARGETS = MAX_BULK_COMMAND_TARGETS;
export type { BulkCommandChunkOutcome };
export const executeBulkCommandChunks = executeBulkCommand;

export type BulkDisableAction = 'disable_notifications' | 'disable_checks';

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
