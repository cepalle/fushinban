// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { AlertOctagon, RefreshCw } from 'lucide-react';
import { ApiError, getErrorMessage } from '../api/client';
import { type Message, msg, t } from '../i18n/i18n';

interface Props {
  isLoading: boolean;
  isError: boolean;
  error: unknown;
  hasData?: boolean;
  compact?: boolean;
  loadingLabel?: string;
  title?: string;
  errorTestId?: string;
  onRetry?: () => void;
  children: React.ReactNode;
}

type FailureKind = 'not_found' | 'refused' | 'unavailable';

/**
 * Tells an answer of the API (nothing there, or a request it refuses) from an API that cannot
 * answer: only the latter says nothing about the health of the cluster.
 */
function classifyFailure(error: unknown): FailureKind {
  if (!(error instanceof ApiError)) return 'unavailable';
  if (error.status === 404) return 'not_found';
  return error.status >= 400 && error.status < 500 && error.status !== 429 ? 'refused' : 'unavailable';
}

const FAILURE_ADVICE: Record<FailureKind, Message> = {
  not_found: msg('It may have been renamed or removed from the configuration.'),
  refused: msg('The API answered but refused this request: correct it, then try again.'),
  unavailable: msg('Live cluster health cannot be confirmed until the Broker API recovers.'),
};

function describeError(error: unknown): { headline: string; detail: string; meta?: string } {
  if (error instanceof ApiError) {
    const parts: string[] = [];
    if (error.status) parts.push(`HTTP ${error.status}`);
    if (error.code) parts.push(error.code);
    if (error.requestId) parts.push(`req=${error.requestId}`);
    return {
      headline: t('API request failed ({status})', { status: error.status || t('error') }),
      detail: getErrorMessage(error, t('Upstream monitoring API returned an error.')),
      meta: parts.length > 0 ? parts.join(' · ') : undefined,
    };
  }
  if (error instanceof Error) {
    return {
      headline: t('Monitoring API unavailable'),
      detail: error.message,
    };
  }
  return {
    headline: t('Monitoring API unavailable'),
    detail: t('Unable to retrieve live cluster state from Broker API.'),
  };
}

/**
 * Prevents false-green NOC dashboards when API queries fail (e.g. HTTP 500/502/503):
 * - When `isError && !hasData`, blocks empty/green fallbacks with a prominent alert banner.
 * - When `isError && hasData`, displays a degraded-telemetry banner above the stale snapshot.
 */
export const QueryStateGuard: React.FC<Props> = ({
  isLoading,
  isError,
  error,
  hasData = false,
  compact = false,
  loadingLabel = t('Loading telemetry…'),
  title,
  errorTestId = 'query-error-banner',
  onRetry,
  children,
}) => {
  if (isError && !hasData) {
    const info = describeError(error);
    if (compact) {
      return (
        <div
          role="alert"
          data-testid={errorTestId}
          className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-rose-500/45 bg-rose-500/10 px-3 py-2.5 text-xs text-rose-800 dark:text-rose-200"
        >
          <div className="flex items-start gap-2 min-w-0">
            <AlertOctagon className="mt-0.5 h-4 w-4 shrink-0 text-rose-500" aria-hidden="true" />
            <div className="min-w-0">
              <div className="font-semibold text-rose-800 dark:text-rose-300">
                {title ?? info.headline}
              </div>
              <div className="font-mono text-[11px] break-words">{info.detail}</div>
            </div>
          </div>
          {onRetry && (
            <button
              type="button"
              onClick={onRetry}
              className="inline-flex shrink-0 items-center gap-1 rounded-md border border-rose-500/40 bg-rose-600 px-2.5 py-1 text-[11px] font-semibold text-white hover:bg-rose-500"
            >
              <RefreshCw className="h-3 w-3" aria-hidden="true" />{' '}{t('Retry')}
            </button>
          )}
        </div>
      );
    }

    return (
      <div
        role="alert"
        data-testid={errorTestId}
        className="rounded-2xl border border-rose-500/45 bg-rose-500/10 p-6 space-y-3"
      >
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="flex items-start gap-3">
            <AlertOctagon className="mt-0.5 h-5 w-5 shrink-0 text-rose-500" aria-hidden="true" />
            <div className="space-y-1">
              <h2 className="text-sm font-bold text-rose-800 dark:text-rose-300">
                {title ?? info.headline}
              </h2>
              <p className="font-mono text-xs text-rose-800 dark:text-rose-200">{info.detail}</p>
              {info.meta && (
                <p className="font-mono text-[11px] text-rose-600/80 dark:text-rose-300/80">
                  {info.meta}
                </p>
              )}
              <p className="text-xs text-slate-600 dark:text-slate-400">
                {t(FAILURE_ADVICE[classifyFailure(error)])}
              </p>
            </div>
          </div>
          {onRetry && (
            <button
              type="button"
              onClick={onRetry}
              className="inline-flex items-center gap-1.5 rounded-lg border border-rose-500/40 bg-rose-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-rose-500"
            >
              <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />{' '}{t('Retry')}
            </button>
          )}
        </div>
      </div>
    );
  }

  if (isLoading && !hasData) {
    return compact ? (
      <div className="py-4 text-xs text-slate-600 dark:text-slate-400">{loadingLabel}</div>
    ) : (
      <div className="py-12 text-center text-sm text-slate-600 dark:text-slate-400">{loadingLabel}</div>
    );
  }

  return (
    <div className={compact ? 'space-y-2.5' : 'space-y-4'}>
      {isError && (
        <div
          role="alert"
          data-testid="query-degraded-banner"
          className={`flex flex-wrap items-center justify-between gap-2 rounded-xl border border-amber-500/45 bg-amber-500/10 text-amber-800 dark:text-amber-200 ${
            compact ? 'px-3 py-2 text-[11px]' : 'px-4 py-3 text-xs'
          }`}
        >
          <div className="flex items-center gap-2 min-w-0">
            <AlertOctagon className="h-4 w-4 shrink-0 text-amber-500" aria-hidden="true" />
            <span className="truncate">
              <strong>{t('Degraded refresh:')}</strong>{' '}{t('{error} — showing last known snapshot.', { error: describeError(error).detail })}
            </span>
          </div>
          {onRetry && (
            <button
              type="button"
              onClick={onRetry}
              className="inline-flex shrink-0 items-center gap-1 rounded-md border border-amber-500/40 bg-amber-500/20 px-2.5 py-1 text-[11px] font-semibold hover:bg-amber-500/30"
            >
              <RefreshCw className="h-3 w-3" aria-hidden="true" />{' '}{t('Retry')}
            </button>
          )}
        </div>
      )}
      {children}
    </div>
  );
};
