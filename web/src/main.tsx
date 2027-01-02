// SPDX-License-Identifier: AGPL-3.0-or-later

import React from 'react';
import ReactDOM from 'react-dom/client';
import { App } from './App';
import { initLocale } from './i18n/i18n';
import { initTheme } from './utils/theme';
import './index.css';

initTheme();

const rootEl = document.getElementById('root');
if (!rootEl) {
  throw new Error('Root element #root not found');
}

const root = ReactDOM.createRoot(rootEl);

/** Past that, the page shows in English, and changes if the catalog comes after all. */
const LOCALE_WAIT_MS = 3_000;
const localeWait = new Promise<void>((resolve) => setTimeout(resolve, LOCALE_WAIT_MS));

void Promise.race([initLocale(), localeWait]).then(() =>
  root.render(
    <React.StrictMode>
      <App />
    </React.StrictMode>,
  ),
);
