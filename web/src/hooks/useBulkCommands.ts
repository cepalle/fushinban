// SPDX-License-Identifier: AGPL-3.0-or-later

import { useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { api } from '../api/client';
import { invalidateAfterCommand } from '../api/queryKeys';
import type { HostStatus, ServiceStatus } from '../api/types';
import type {
  BulkAckParams,
  BulkDowntimeParams,
  BulkModalKind,
} from '../components/BulkActionModal';
import type { ObjectListDefinition } from '../components/objects/objectList';
import type { ToastNotice } from '../components/ToastBanner';
import { type Message, msg, phrase } from '../i18n/i18n';
import { formatBulkNotice, runBounded } from '../utils/bulkActions';
import { useBulkSelection } from './useBulkSelection';

const CONCURRENT_COMMANDS = 5;

/**
 * Selection of a list of hosts or services, and the commands sent for all that is selected. A
 * command that ran empties the selection and closes its dialog.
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
  const [busy, setBusy] = useState(false);

  const { selectedItems } = selection;
  // Only problems can be acknowledged.
  const problems = selectedItems.filter(isProblem);
  const unacknowledged = problems.filter((item) => !item.acknowledged);

  const run = async (
    title: Message,
    targets: readonly T[],
    command: (item: T) => Promise<unknown>,
  ) => {
    if (targets.length === 0) return;
    setBusy(true);
    try {
      const result = await runBounded(targets, CONCURRENT_COMMANDS, command, getKey);
      onNotice(formatBulkNotice(phrase(title), phrase(text.counted), result));
      setModal(null);
      selection.clear();
      void invalidateAfterCommand(qc);
    } finally {
      setBusy(false);
    }
  };

  return {
    selection,
    problems,
    acknowledgedCount: problems.length - unacknowledged.length,
    modal,
    setModal,
    busy,
    recheck: () =>
      run(msg('Bulk recheck'), selectedItems, (item) => {
        const { object_type, host_name, service_desc } = target(item);
        return api.forceCheck(object_type, host_name, service_desc);
      }),
    acknowledge: ({ includeAcknowledged, ...options }: BulkAckParams) =>
      run(msg('Bulk acknowledge'), includeAcknowledged ? problems : unacknowledged, (item) =>
        api.acknowledge({ ...target(item), ...options }),
      ),
    scheduleDowntime: ({ comment, startTime, endTime }: BulkDowntimeParams) =>
      run(msg('Bulk downtime'), selectedItems, (item) =>
        api.scheduleDowntime({
          ...target(item),
          comment,
          start_time: startTime,
          end_time: endTime,
        }),
      ),
  };
}
