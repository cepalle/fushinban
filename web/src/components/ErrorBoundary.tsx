// SPDX-License-Identifier: AGPL-3.0-or-later

import React from 'react';
import { AlertTriangle, RefreshCw, RotateCcw } from 'lucide-react';
import { t } from '../i18n/i18n';

interface Props {
  children: React.ReactNode;
  title?: string;
  resetKey?: string;
}

interface State {
  hasError: boolean;
  error: Error | null;
}

export class ErrorBoundary extends React.Component<Props, State> {
  override state: State = { hasError: false, error: null };

  static getDerivedStateFromError(error: Error): State {
    return { hasError: true, error };
  }

  override componentDidUpdate(prevProps: Props): void {
    if (this.state.hasError && prevProps.resetKey !== this.props.resetKey) {
      this.setState({ hasError: false, error: null });
    }
  }

  override componentDidCatch(error: Error, info: React.ErrorInfo): void {
    if (import.meta.env.DEV) {
      console.error('ErrorBoundary caught render error:', error, info.componentStack);
    }
  }

  private handleReset = (): void => {
    this.setState({ hasError: false, error: null });
  };

  override render(): React.ReactNode {
    if (!this.state.hasError) {
      return this.props.children;
    }

    return (
      <div
        role="alert"
        className="mx-auto my-8 max-w-xl rounded-2xl border border-rose-500/40 bg-rose-500/10 p-6 text-slate-900 dark:text-slate-100 space-y-4"
      >
        <div className="flex items-start gap-3">
          <div className="rounded-xl bg-rose-500/20 p-2 text-rose-600 dark:text-rose-400">
            <AlertTriangle className="h-5 w-5" />
          </div>
          <div className="space-y-1 min-w-0">
            <h2 className="text-base font-bold text-rose-700 dark:text-rose-300">
              {this.props.title ?? t('Something went wrong in this view')}
            </h2>
            <p className="text-xs text-slate-700 dark:text-slate-300">
              {t('An unexpected rendering error occurred. You can retry rendering this view or reload the console.')}
            </p>
            {this.state.error?.message && (
              <pre className="mt-2 overflow-x-auto rounded-lg border border-rose-500/30 bg-slate-950/90 px-3 py-2 font-mono text-[11px] text-rose-300">
                {this.state.error.message}
              </pre>
            )}
          </div>
        </div>
        <div className="flex flex-wrap gap-2">
          <button
            type="button"
            onClick={this.handleReset}
            className="inline-flex items-center gap-1.5 rounded-lg bg-sky-700 px-3.5 py-2 text-xs font-semibold text-white hover:bg-sky-800"
          >
            <RotateCcw className="h-3.5 w-3.5" />{' '}{t('Try Again')}
          </button>
          <button
            type="button"
            onClick={() => window.location.reload()}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3.5 py-2 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            <RefreshCw className="h-3.5 w-3.5" />{' '}{t('Reload Console')}
          </button>
        </div>
      </div>
    );
  }
}
