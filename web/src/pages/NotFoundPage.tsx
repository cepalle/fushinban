// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Link, useLocation } from 'react-router-dom';
import { Trans } from '../i18n/Trans';
import { msg, t } from '../i18n/i18n';

export const NotFoundPage: React.FC = () => {
  const { pathname } = useLocation();
  return (
    <div className="py-16 text-center space-y-3">
      <h1 className="text-2xl font-bold tracking-tight">{t('Page not found')}</h1>
      <p className="text-sm text-slate-600 dark:text-slate-400">
        <Trans
          message={msg('Nothing at {path}. The link may be outdated or mistyped.')}
          values={{
            path: <code className="break-all font-mono">{pathname}</code>,
          }}
        />
      </p>
      <Link
        to="/"
        className="inline-flex rounded-lg bg-sky-700 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-800"
      >
        {t('Go to the overview')}
      </Link>
    </div>
  );
};
