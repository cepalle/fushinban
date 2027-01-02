// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { LucideIcon } from 'lucide-react';

export interface Segment<T extends string> {
  readonly value: T;
  readonly label: string;
  readonly icon?: LucideIcon;
}

/** One choice among a few, all of them in sight. */
export function SegmentedControl<T extends string>({
  label,
  value,
  segments,
  onChange,
  iconsOnly = false,
}: {
  readonly label: string;
  readonly value: T;
  readonly segments: readonly Segment<T>[];
  readonly onChange: (value: T) => void;
  readonly iconsOnly?: boolean;
}): React.ReactNode {
  return (
    <div
      role="group"
      aria-label={label}
      className="inline-flex flex-wrap gap-0.5 rounded-lg border border-slate-300 bg-slate-50 p-0.5 dark:border-slate-700 dark:bg-slate-950"
    >
      {segments.map(({ value: own, label: text, icon: Icon }) => (
        <button
          key={own}
          type="button"
          aria-pressed={own === value}
          aria-label={iconsOnly ? text : undefined}
          title={iconsOnly ? text : undefined}
          onClick={() => onChange(own)}
          className={`inline-flex items-center gap-1.5 rounded-md px-2.5 py-1 text-xs font-medium ${
            own === value
              ? 'bg-sky-700 text-white'
              : 'text-slate-700 hover:bg-slate-200 dark:text-slate-300 dark:hover:bg-slate-800'
          }`}
        >
          {Icon && <Icon className="h-3.5 w-3.5" aria-hidden="true" />}
          {!iconsOnly && text}
        </button>
      ))}
    </div>
  );
}
