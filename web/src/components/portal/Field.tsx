// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';

/** A setting with its name above it. `group` is for a setting made of several controls. */
export const Field: React.FC<{
  label: string;
  hint?: string;
  group?: boolean;
  children: React.ReactNode;
}> = ({ label, hint, group = false, children }) => {
  const Tag = group ? 'div' : 'label';
  return (
    <Tag className="block space-y-1.5" role={group ? 'group' : undefined} aria-label={group ? label : undefined}>
      <span className="block text-[11px] font-semibold text-slate-700 dark:text-slate-300">{label}</span>
      {children}
      {hint && <span className="block text-[11px] text-slate-600 dark:text-slate-400">{hint}</span>}
    </Tag>
  );
};
