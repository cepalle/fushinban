// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { ClipboardCopy } from 'lucide-react';
import type { Diagnosis } from '../../api/explore';
import { useClipboardCopy } from '../../hooks/useClipboardCopy';
import { phrase, t } from '../../i18n/i18n';
import { objectPath } from '../../utils/objectLink';
import { PANEL_BUTTON } from '../inspector/InspectorHeader';
import { diagnosisReport } from './findingText';

/** Takes the diagnosis elsewhere, as text. */
export const CopyDiagnosisButton: React.FC<{ diagnosis: Diagnosis }> = ({ diagnosis }) => {
  const { copied, copyError, copy } = useClipboardCopy(1500, phrase('Unable to copy the summary.'));
  const { host_name: host, service_desc: service } = diagnosis.target;
  const address = `${window.location.origin}${objectPath(host, service)}`;
  return (
    <>
      <button
        type="button"
        onClick={() => void copy(diagnosisReport(diagnosis, address, Date.now()))}
        title={t('Copies the state, the findings and the address as text, for a ticket or a chat')}
        className={PANEL_BUTTON}
      >
        <ClipboardCopy className="h-3.5 w-3.5" aria-hidden="true" />
        {copied ? t('Copied') : t('Copy the summary')}
      </button>
      {copyError && <p role="alert" className="basis-full text-xs text-rose-800 dark:text-rose-400">{copyError}</p>}
    </>
  );
};
