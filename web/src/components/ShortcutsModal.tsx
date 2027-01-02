// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Fragment } from 'react';
import { Keyboard } from 'lucide-react';
import { type DisplayText, type Message, msg, phrase, show, t } from '../i18n/i18n';
import { ModalDialog } from './ModalDialog';

interface ShortcutEntry {
  readonly keys: readonly DisplayText[];
  readonly description: Message;
}

interface ShortcutGroup {
  readonly title: Message;
  readonly items: readonly ShortcutEntry[];
}

const SHORTCUT_GROUPS: readonly ShortcutGroup[] = [
  {
    title: msg('Global Navigation'),
    items: [
      { keys: ['Ctrl+K', '/'], description: msg('Open global quick search') },
      { keys: ['?'], description: msg('Show keyboard shortcuts') },
      { keys: [phrase('Esc')], description: msg('Close modal, details panel, or Wall Mode') },
    ],
  },
  {
    title: msg('Command Palette'),
    items: [
      { keys: ['>'], description: msg('Run quick actions (theme, wall mode, language, sidebar, refresh)') },
      { keys: ['!'], description: msg('Filter unhandled root problems') },
      { keys: ['g:'], description: msg('Jump to realms, host groups, or service groups') },
      { keys: ['d:'], description: msg('Jump to dashboards') },
      { keys: [phrase('Shift+Enter')], description: msg('Open matched object or group in details panel') },
    ],
  },
  {
    title: msg('Incident Triage'),
    items: [
      { keys: ['j', 'k'], description: msg('Move active highlight on Root Problems & Event Console') },
      { keys: [phrase('Enter')], description: msg('Open active item in details panel') },
      { keys: ['a'], description: msg('Acknowledge active item') },
      { keys: ['d'], description: msg('Schedule downtime for active item') },
      { keys: ['r'], description: msg('Force recheck on active item') },
    ],
  },
  {
    title: msg('Details Panel'),
    items: [
      { keys: ['←', '→'], description: msg('Resize docked details panel (when handle is focused)') },
      { keys: [phrase('Home')], description: msg('Reset details panel width to default') },
      { keys: [phrase('Back')], description: msg('Return to previous inspected item') },
    ],
  },
  {
    title: msg('Tabs & Views'),
    items: [
      { keys: ['←', '→'], description: msg('Move between tabs in a tab bar') },
      { keys: [phrase('Home'), phrase('End')], description: msg('Jump to first or last tab') },
      { keys: ['↑', '↓', phrase('Enter')], description: msg('Navigate and open search results') },
    ],
  },
  {
    title: msg('Dashboards (Edit Mode)'),
    items: [
      { keys: ['←', '→', '↑', '↓'], description: msg('Resize widget when its resize handle is focused') },
    ],
  },
];

interface Props {
  readonly open: boolean;
  readonly onClose: () => void;
}

export const ShortcutsModal: React.FC<Props> = ({ open, onClose }) => (
  <ModalDialog
    open={open}
    onClose={onClose}
    title={t('Keyboard Shortcuts')}
    subtitle={t('Navigate Fushinban without leaving the keyboard.')}
    closeLabel={t('Close keyboard shortcuts')}
    maxWidthClass="max-w-xl"
    panelClassName="p-6 space-y-5"
    icon={
      <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl bg-sky-500/15 text-sky-700 dark:text-sky-400">
        <Keyboard className="h-4 w-4" aria-hidden="true" />
      </div>
    }
  >
    <div className="max-h-[65vh] space-y-4 overflow-y-auto pr-1">
      {SHORTCUT_GROUPS.map((group) => (
        <section key={group.title} className="space-y-2">
          <h4 className="text-[11px] font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
            {t(group.title)}
          </h4>
          <ul className="divide-y divide-slate-100 rounded-xl border border-slate-200 bg-slate-50/70 dark:divide-slate-800/80 dark:border-slate-800 dark:bg-slate-950/60">
            {group.items.map((item) => (
              <li
                key={item.description}
                className="flex items-center justify-between gap-4 px-3 py-2 text-xs"
              >
                <span className="text-slate-700 dark:text-slate-300">{t(item.description)}</span>
                <span className="flex shrink-0 items-center gap-1">
                  {item.keys.map((keyLabel, idx) => (
                    <Fragment key={`${show(keyLabel)}-${idx}`}>
                      {idx > 0 && (
                        <span className="text-[10px] text-slate-400" aria-hidden="true">
                          /
                        </span>
                      )}
                      <kbd className="rounded border border-slate-300 bg-white px-1.5 py-0.5 font-mono text-[11px] font-semibold text-slate-700 shadow-2xs dark:border-slate-700 dark:bg-slate-900 dark:text-slate-200">
                        {show(keyLabel)}
                      </kbd>
                    </Fragment>
                  ))}
                </span>
              </li>
            ))}
          </ul>
        </section>
      ))}
    </div>

    <div className="flex justify-end pt-1">
      <button
        type="button"
        onClick={onClose}
        className="rounded-lg border border-slate-300 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:border-slate-700 dark:hover:bg-slate-800"
      >
        {t('Close')}
      </button>
    </div>
  </ModalDialog>
);
