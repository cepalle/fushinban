// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { t } from '../../i18n/i18n';
import { TONE_STYLES, type Tone } from './tone';

/** A tone as a small square with its sign: it can be told without its colour. */
export const ToneMark: React.FC<{ tone: Tone; className?: string }> = ({ tone, className = '' }) => {
  const { fill, sign, label } = TONE_STYLES[tone];
  return (
    <span
      role="img"
      aria-label={t(label)}
      title={t(label)}
      className={`inline-flex h-4 w-4 shrink-0 items-center justify-center rounded text-[10px] font-bold leading-none ${fill} ${className}`}
    >
      {sign}
    </span>
  );
};
