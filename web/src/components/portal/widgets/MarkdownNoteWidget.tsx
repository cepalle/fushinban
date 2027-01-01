// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';

export const MarkdownNoteWidget: React.FC<{ config: Record<string, unknown> }> = ({ config }) => {
  const text = typeof config.text === 'string' ? config.text : '';
  const lines = text.split(/\r?\n/);
  return (
    <div className="space-y-1 text-xs text-slate-600 dark:text-slate-300">
      {lines.map((line, i) => {
        const trimmed = line.trim();
        if (!trimmed) return <div key={i} className="h-1.5" />;
        if (trimmed.startsWith('- ') || trimmed.startsWith('* ')) {
          return (
            <div key={i} className="flex gap-1.5">
              <span className="text-sky-700 dark:text-sky-400">•</span>
              <span>{trimmed.slice(2)}</span>
            </div>
          );
        }
        return <p key={i}>{trimmed}</p>;
      })}
    </div>
  );
};
