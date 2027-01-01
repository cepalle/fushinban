// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { UserRole } from '../../api/types';

const ROLE_BADGE_STYLES: Record<UserRole, string> = {
  admin: 'border-violet-500/35 bg-violet-500/15 text-violet-700 dark:text-violet-300',
  operator: 'border-sky-500/35 bg-sky-500/15 text-sky-700 dark:text-sky-300',
  viewer: 'border-slate-400/35 bg-slate-500/15 text-slate-700 dark:text-slate-300',
};

export const RoleBadge: React.FC<{ role: UserRole }> = ({ role }) => (
  <span
    className={`inline-flex items-center rounded-md border px-2 py-0.5 font-mono text-[11px] font-semibold uppercase tracking-wide ${ROLE_BADGE_STYLES[role]}`}
  >
    {role}
  </span>
);
