// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Fragment } from 'react';
import { t, type Message } from './i18n';

/**
 * A message with elements in it, translated as one sentence: `<Trans message={msg('Nothing at
 * {path}.')} values={{ path: <code>{path}</code> }} />`.
 */
export const Trans: React.FC<{
  message: Message;
  values: Readonly<Record<string, React.ReactNode>>;
}> = ({ message, values }) =>
  t(message)
    .split(/\{(\w+)\}/)
    .map((part, i) => <Fragment key={i}>{i % 2 === 0 ? part : values[part]}</Fragment>);
