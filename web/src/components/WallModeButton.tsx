// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Maximize2, Minimize2 } from 'lucide-react';
import { useWallMode } from '../hooks/useWallMode';
import { t } from '../i18n/i18n';

export const WallModeButton: React.FC<{ className?: string }> = ({ className = '' }) => {
  const { wallMode, toggleWallMode } = useWallMode();
  return (
    <button
      type="button"
      aria-pressed={wallMode}
      onClick={toggleWallMode}
      className={`inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium transition-colors ${
        wallMode
          ? 'border-sky-500 bg-sky-500/15 text-sky-700 dark:text-sky-300'
          : 'border-slate-300 dark:border-slate-700 hover:bg-slate-100 dark:hover:bg-slate-800'
      } ${className}`}
    >
      {wallMode ? (
        <Minimize2 className="h-3.5 w-3.5" aria-hidden="true" />
      ) : (
        <Maximize2 className="h-3.5 w-3.5" aria-hidden="true" />
      )}
      {wallMode ? t('Exit Wall Mode') : t('Wall Mode')}
    </button>
  );
};
