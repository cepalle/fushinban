// SPDX-License-Identifier: AGPL-3.0-or-later

import { useMutation, useQueryClient } from '@tanstack/react-query';
import { errorText } from '../../api/client';
import { exploreApi, type ProblemCommand, type ProblemSearch } from '../../api/explore';
import { invalidateAfterCommand } from '../../api/queryKeys';
import { msg, phrase } from '../../i18n/i18n';
import { formatBulkNotice } from '../../utils/bulkActions';
import type { ToastNotice } from '../ToastBanner';

const TITLES = {
  acknowledge: msg('Bulk acknowledge'),
  downtime: msg('Bulk downtime'),
  force_check: msg('Bulk recheck'),
} as const;

/** Sends one command about every problem of a search: one cause, one answer. */
export function useProblemCommand(search: ProblemSearch, onDone: (notice: ToastNotice) => void) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (command: ProblemCommand) => exploreApi.command(search, command),
    onSuccess: ({ succeeded, failed, errors }, { action }) => {
      onDone(formatBulkNotice(phrase(TITLES[action]), phrase('problem(s)'), { succeeded, failed, errors }));
      void invalidateAfterCommand(qc);
    },
    onError: (err) => onDone({ kind: 'error', message: errorText(err, phrase('The command was not sent.')) }),
  });
}
