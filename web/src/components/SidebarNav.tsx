// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useId } from 'react';
import { NavLink, useLocation } from 'react-router-dom';
import { ChevronDown } from 'lucide-react';
import { isNavItemActive, navGroupsFor } from './navigation';
import { t } from '../i18n/i18n';

interface Props {
  isAdmin: boolean;
  closedGroups: readonly string[];
  onToggleGroup: (id: string) => void;
  /** What to show beside a menu entry, or beside its group while the entry is hidden. */
  badges: Readonly<Record<string, React.ReactNode>>;
  /** Compact badges rendered in collapsed desktop icon-rail mode. */
  railBadges?: Readonly<Record<string, React.ReactNode>>;
  collapsed?: boolean;
  onNavigate?: () => void;
}

/** The main menu. The page being read stays listed even when its group is closed. */
export const SidebarNav: React.FC<Props> = ({
  isAdmin,
  closedGroups,
  onToggleGroup,
  badges,
  railBadges,
  collapsed = false,
  onNavigate,
}) => {
  const { pathname } = useLocation();
  const baseId = useId();
  const groups = navGroupsFor(isAdmin);

  if (collapsed) {
    return (
      <nav aria-label={t('Primary navigation')} className="flex-1 space-y-2 overflow-y-auto px-2 py-3">
        {groups.map((group, groupIndex) => (
          <div
            key={group.id}
            className={groupIndex > 0 ? 'border-t border-slate-200 pt-2 dark:border-slate-800' : ''}
          >
            <ul className="space-y-1">
              {group.items.map(({ to, label, icon: Icon }) => {
                const text = t(label);
                return (
                  <li key={to}>
                    <NavLink
                      to={to}
                      end={to === '/'}
                      onClick={onNavigate}
                      title={text}
                      aria-label={text}
                      className={({ isActive }) =>
                        `relative mx-auto flex h-9 w-9 items-center justify-center rounded-lg transition-colors ${
                          isActive
                            ? 'bg-sky-500/15 text-sky-700 dark:text-sky-400'
                            : 'text-slate-600 hover:bg-slate-100 dark:text-slate-400 dark:hover:bg-slate-800/70 dark:hover:text-slate-100'
                        }`
                      }
                    >
                      <Icon className="h-4 w-4 shrink-0" aria-hidden="true" />
                      {railBadges?.[to]}
                    </NavLink>
                  </li>
                );
              })}
            </ul>
          </div>
        ))}
      </nav>
    );
  }

  return (
    <nav aria-label={t('Primary navigation')} className="flex-1 space-y-3 overflow-y-auto p-3">
      {groups.map((group) => {
        const open = !closedGroups.includes(group.id);
        const listId = `${baseId}-${group.id}`;
        const shown = open
          ? group.items
          : group.items.filter((item) => isNavItemActive(item.to, pathname));
        const hidden = group.items.filter((item) => !shown.includes(item));
        return (
          <div key={group.id}>
            <button
              type="button"
              aria-expanded={open}
              aria-controls={listId}
              onClick={() => onToggleGroup(group.id)}
              className="flex w-full items-center gap-2 rounded-lg px-3 py-1 text-[11px] font-semibold uppercase tracking-wider text-slate-600 hover:bg-slate-100 dark:text-slate-400 dark:hover:bg-slate-800/70"
            >
              {t(group.label)}
              {hidden.map((item) => (
                <span key={item.to} className="contents">
                  {badges[item.to]}
                </span>
              ))}
              <ChevronDown
                className={`h-3.5 w-3.5 shrink-0 transition-transform ${open ? '' : '-rotate-90'} ${
                  hidden.some((item) => badges[item.to] !== undefined) ? '' : 'ml-auto'
                }`}
                aria-hidden="true"
              />
            </button>
            <ul id={listId} className="mt-0.5 space-y-0.5">
              {shown.map(({ to, label, icon: Icon }) => (
                <li key={to}>
                  <NavLink
                    to={to}
                    end={to === '/'}
                    onClick={onNavigate}
                    className={({ isActive }) =>
                      `flex items-center gap-2.5 rounded-lg px-3 py-1.5 text-sm font-medium transition-colors ${
                        isActive
                          ? 'bg-sky-500/15 text-sky-700 dark:text-sky-400'
                          : 'text-slate-600 hover:bg-slate-100 dark:text-slate-400 dark:hover:bg-slate-800/70 dark:hover:text-slate-100'
                      }`
                    }
                  >
                    <Icon className="h-4 w-4 shrink-0" aria-hidden="true" />
                    {t(label)}
                    {badges[to]}
                  </NavLink>
                </li>
              ))}
            </ul>
          </div>
        );
      })}
    </nav>
  );
};
