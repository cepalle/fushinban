// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { t } from '../../i18n/i18n';
import { InspectLink } from './InspectLink';

/** Opens every problem with the same symptom. */
export const SymptomLink: React.FC<{ symptom: string }> = ({ symptom }) => (
  <InspectLink
    target={{ kind: 'symptom', symptom }}
    className="text-[11px] font-semibold text-sky-700 hover:underline dark:text-sky-400"
  >
    {t('See them all')}
  </InspectLink>
);
