// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Link, useLocation } from 'react-router-dom';

export const NotFoundPage: React.FC = () => {
  const { pathname } = useLocation();
  return (
    <div className="py-16 text-center space-y-3">
      <h1 className="text-2xl font-bold tracking-tight">Page not found</h1>
      <p className="text-sm text-slate-600 dark:text-slate-400">
        Nothing at <code className="break-all font-mono">{pathname}</code>. The link may be outdated
        or mistyped.
      </p>
      <Link
        to="/"
        className="inline-flex rounded-lg bg-sky-700 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-800"
      >
        Go to the overview
      </Link>
    </div>
  );
};
