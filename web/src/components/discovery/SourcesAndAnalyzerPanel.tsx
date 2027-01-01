// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { ToastBanner, type ToastNotice } from '../ToastBanner';
import { HostAnalyzerPanel } from './HostAnalyzerPanel';
import { ScheduledSourcesPanel } from './ScheduledSourcesPanel';

export const SourcesAndAnalyzerPanel: React.FC = () => {
  const [notice, setNotice] = useState<ToastNotice | null>(null);

  return (
    <div className="space-y-6">
      <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />
      <ScheduledSourcesPanel onNotice={setNotice} />
      <HostAnalyzerPanel onNotice={setNotice} />
    </div>
  );
};
