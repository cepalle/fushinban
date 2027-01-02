// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useState } from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import { GitBranch, KeyRound, Lock, Moon, Sun } from 'lucide-react';
import { api, getErrorMessage, setSession } from '../api/client';
import type { AuthUser, OIDCConfigResponse } from '../api/types';
import {
  buildOidcLoginUrl,
  clearOidcReturnTo,
  isSafeRedirectUrl,
  sanitizeRedirectFrom,
  sanitizeReturnToPath,
  saveOidcReturnTo,
} from '../utils/safeRedirect';
import { initTheme, useDarkTheme } from '../utils/theme';
import { LanguageSelect } from '../components/LanguageSelect';
import { msg, t } from '../i18n/i18n';
import { Trans } from '../i18n/Trans';

function getOidcErrorFromSearch(search: string): string {
  const params = new URLSearchParams(search);
  const desc = params.get('error_description')?.trim();
  const err = params.get('error')?.trim() || params.get('oidc_error')?.trim();
  if (desc && err) return t('SSO sign-in failed ({code}): {reason}', { code: err, reason: desc });
  if (desc) return t('SSO sign-in failed: {reason}', { reason: desc });
  if (err) return t('SSO sign-in failed: {reason}', { reason: err });
  return '';
}

export const LoginPage: React.FC<{ onLogin: (user: AuthUser) => void }> = ({ onLogin }) => {
  const navigate = useNavigate();
  const location = useLocation();
  const [dark, , toggleDark] = useDarkTheme();
  const stateReturnTo = sanitizeRedirectFrom(location.state);
  const searchParams = new URLSearchParams(location.search);
  const queryReturnTo = sanitizeReturnToPath(
    searchParams.get('returnTo') ?? searchParams.get('return_to'),
  );
  const returnTo = stateReturnTo !== '/' ? stateReturnTo : queryReturnTo;
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [error, setError] = useState(() => getOidcErrorFromSearch(location.search));
  const [busy, setBusy] = useState(false);
  const [oidcConfig, setOidcConfig] = useState<OIDCConfigResponse | null>(null);

  useEffect(() => {
    initTheme();
  }, []);

  useEffect(() => {
    const oidcErr = getOidcErrorFromSearch(location.search);
    if (oidcErr) {
      setError(oidcErr);
    }
  }, [location.search]);

  useEffect(() => {
    let cancelled = false;
    void api
      .oidcConfig()
      .then((cfg) => {
        if (!cancelled) {
          setOidcConfig(cfg);
        }
      })
      .catch(() => {
        // Silently ignore OIDC discovery failures so local login always works.
      });

    return () => {
      cancelled = true;
    };
  }, []);

  const submit = async (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    setBusy(true);
    setError('');
    try {
      const res = await api.login(username.trim(), password);
      // Session is held in HttpOnly cookie; keep only non-secret user profile + expires_at in memory.
      clearOidcReturnTo();
      setSession(res.user, res.expires_at ?? undefined);
      onLogin(res.user);
      void navigate(returnTo, { replace: true });
    } catch (err) {
      setError(getErrorMessage(err, t('Sign-in failed')));
    } finally {
      setBusy(false);
    }
  };

  const showOIDC = Boolean(
    oidcConfig?.enabled && oidcConfig.login_url && isSafeRedirectUrl(oidcConfig.login_url),
  );
  const oidcLoginHref =
    showOIDC && oidcConfig ? buildOidcLoginUrl(oidcConfig.login_url, returnTo) : '';

  return (
    <div className="flex min-h-screen items-center justify-center bg-slate-100 p-4 text-slate-900 dark:bg-slate-950 dark:text-slate-100">
      <div className="w-full max-w-sm rounded-2xl border border-slate-200 bg-white p-7 shadow-xl dark:border-slate-800 dark:bg-slate-900/90 dark:shadow-2xl">
        <div className="mb-6 flex items-center gap-3">
          <div className="flex h-10 w-10 items-center justify-center rounded-xl bg-gradient-to-br from-sky-500 to-indigo-600 shadow-lg">
            <GitBranch className="h-5 w-5 text-white" aria-hidden="true" />
          </div>
          <div>
            <h1 className="text-lg font-bold tracking-tight">Fushinban</h1>
            <p className="text-xs text-slate-600 dark:text-slate-400">
              {t('Distributed Monitoring Console')}
            </p>
          </div>
        </div>

        <form
          onSubmit={(e) => {
            void submit(e);
          }}
          className="space-y-4"
        >
          <div>
            <label
              htmlFor="login-username"
              className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300"
            >
              {t('Username')}
            </label>
            <input
              id="login-username"
              value={username}
              onChange={(e) => setUsername(e.target.value)}
              placeholder={t('Enter username')}
              className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900 focus:border-sky-500 focus:outline-none dark:border-slate-700 dark:bg-slate-950 dark:text-slate-100"
              autoComplete="username"
              required
            />
          </div>
          <div>
            <label
              htmlFor="login-password"
              className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300"
            >
              {t('Password')}
            </label>
            <input
              id="login-password"
              type="password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              placeholder={t('Enter password')}
              className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900 focus:border-sky-500 focus:outline-none dark:border-slate-700 dark:bg-slate-950 dark:text-slate-100"
              autoComplete="current-password"
              required
            />
          </div>

          {error && (
            <div
              role="alert"
              className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-800 dark:text-rose-300"
            >
              {error}
            </div>
          )}

          <button
            type="submit"
            disabled={busy}
            className="flex w-full items-center justify-center gap-2 rounded-lg bg-sky-700 px-4 py-2.5 text-sm font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
          >
            <Lock className="h-4 w-4" aria-hidden="true" />
            {busy ? t('Signing in…') : t('Sign in')}
          </button>
        </form>

        {showOIDC && oidcConfig && (
          <div className="mt-4 space-y-3">
            <div className="relative flex items-center py-1">
              <div className="flex-grow border-t border-slate-200 dark:border-slate-800" />
              <span className="mx-3 shrink-0 text-[11px] uppercase tracking-wider text-slate-500 dark:text-slate-400">
                {t('or')}
              </span>
              <div className="flex-grow border-t border-slate-200 dark:border-slate-800" />
            </div>
            <a
              href={oidcLoginHref}
              onClick={() => saveOidcReturnTo(returnTo)}
              className="flex w-full items-center justify-center gap-2 rounded-lg border border-indigo-500/40 bg-indigo-500/10 px-4 py-2.5 text-sm font-semibold text-indigo-800 transition-colors hover:bg-indigo-500/20 dark:bg-indigo-500/15 dark:text-indigo-200 dark:hover:bg-indigo-500/25"
            >
              <KeyRound className="h-4 w-4" aria-hidden="true" />
              {t('Sign in with {provider}', { provider: oidcConfig.provider_name || 'SSO' })}
            </a>
          </div>
        )}

        <div className="mt-5 flex items-center justify-between gap-2 text-xs text-slate-600 dark:text-slate-400">
          <LanguageSelect />
          <button
            type="button"
            onClick={toggleDark}
            aria-label={dark ? t('Switch to light theme') : t('Switch to dark theme')}
            title={t('Toggle theme')}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 px-2.5 py-1 text-xs font-medium text-slate-700 hover:bg-slate-100 dark:border-slate-700 dark:text-slate-300 dark:hover:bg-slate-800"
          >
            {dark ? (
              <Sun className="h-3.5 w-3.5" aria-hidden="true" />
            ) : (
              <Moon className="h-3.5 w-3.5" aria-hidden="true" />
            )}
            <span>{dark ? t('Light') : t('Dark')}</span>
          </button>
        </div>

        {import.meta.env.DEV && (
          <div className="mt-5 rounded-lg border border-slate-200 bg-slate-50 px-3 py-2 text-[11px] font-mono text-slate-600 dark:border-slate-800 dark:bg-slate-950/70 dark:text-slate-400">
            <Trans
              message={msg('Development mode: the first account comes from {user} and {password}.')}
              values={{
                user: <span className="text-slate-900 dark:text-slate-200">FUSHINBAN_ADMIN_USER</span>,
                password: (
                  <span className="text-slate-900 dark:text-slate-200">FUSHINBAN_ADMIN_PASSWORD</span>
                ),
              }}
            />
          </div>
        )}
      </div>
    </div>
  );
};
