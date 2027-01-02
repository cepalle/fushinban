// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useRef } from 'react';
import type { LucideIcon } from 'lucide-react';
import { nextTabIndex } from './tabBarLogic';

export interface TabItem<T extends string> {
  readonly id: T;
  readonly label: string;
  readonly icon?: LucideIcon;
  readonly badge?: React.ReactNode;
}

interface TabBarProps<T extends string> {
  readonly label: string;
  readonly idPrefix: string;
  readonly tabs: readonly TabItem<T>[];
  readonly activeId: T;
  readonly onChange: (id: T) => void;
  readonly className?: string;
}

/**
 * Shared accessible WAI-ARIA tablist supporting `ArrowLeft`, `ArrowRight`, `Home`, and `End`
 * roving keyboard focus with deterministic `aria-controls` / `tabpanel` linkage.
 */
export function TabBar<T extends string>({
  label,
  idPrefix,
  tabs,
  activeId,
  onChange,
  className = '',
}: TabBarProps<T>): React.ReactNode {
  const buttonRefs = useRef<Map<T, HTMLButtonElement | null>>(new Map());

  const handleKeyDown = (index: number, e: React.KeyboardEvent<HTMLButtonElement>) => {
    const nextIdx = nextTabIndex(index, tabs.length, e.key);
    if (nextIdx === null) return;
    const nextTab = tabs[nextIdx];
    if (!nextTab) return;
    e.preventDefault();
    onChange(nextTab.id);
    buttonRefs.current.get(nextTab.id)?.focus();
  };

  return (
    <div
      role="tablist"
      aria-label={label}
      className={`inline-flex flex-wrap items-center gap-0.5 rounded-lg border border-slate-300 bg-slate-50 p-0.5 text-xs dark:border-slate-700 dark:bg-slate-950 ${className}`}
    >
      {tabs.map((tab, index) => {
        const selected = tab.id === activeId;
        const Icon = tab.icon;
        return (
          <button
            key={tab.id}
            ref={(el) => {
              if (el) buttonRefs.current.set(tab.id, el);
              else buttonRefs.current.delete(tab.id);
            }}
            id={`${idPrefix}-tab-${tab.id}`}
            type="button"
            role="tab"
            aria-selected={selected}
            aria-controls={`${idPrefix}-panel-${tab.id}`}
            tabIndex={selected ? 0 : -1}
            onClick={() => onChange(tab.id)}
            onKeyDown={(e) => handleKeyDown(index, e)}
            className={`inline-flex h-7 items-center gap-1.5 rounded-md px-3 font-medium transition-colors ${
              selected
                ? 'bg-sky-700 text-white shadow-xs'
                : 'text-slate-600 hover:bg-slate-200/70 hover:text-slate-900 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-slate-100'
            }`}
          >
            {Icon && <Icon className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />}
            <span>{tab.label}</span>
            {tab.badge}
          </button>
        );
      })}
    </div>
  );
}
