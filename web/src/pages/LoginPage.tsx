// SPDX-License-Identifier: AGPL-3.0-or-later

import React, { useEffect, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { GitBranch, KeyRound, Lock } from 'lucide-react';
import { api, clearAuth, saveAuth, setStoredToken } from '../api/client';
import type { AuthUser, OIDCConfigResponse } from '../api/types';

function isSafeRedirectUrl(raw: string): boolean {
  const trimmed = raw.trim();
  if (!trimmed) return false;
  if (trimmed.startsWith('/') && !trimmed.startsWith('//')) return true;
  try {
    const parsed = new URL(trimmed);
    return parsed.protocol === 'http:' || parsed.protocol === 'https:';
  } catch {
    return false;
  }
}

export const LoginPage: React.FC<{ onLogin: (user: AuthUser) => void }> = ({ onLogin }) => {
  const navigate = useNavigate();
  const [username, setUsername] = useState('admin');
  const [password, setPassword] = useState('shinken-admin');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [ssoBusy, setSsoBusy] = useState(false);
  const [oidcConfig, setOidcConfig] = useState<OIDCConfigResponse | null>(null);

  useEffect(() => {
    let cancelled = false;

    const hash = window.location.hash.replace(/^#/, '');
    if (hash) {
      const params = new URLSearchParams(hash);
      const oidcToken = params.get('oidc_token')?.trim();
      if (oidcToken) {
        window.history.replaceState(null, '', window.location.pathname + window.location.search);
        setSsoBusy(true);
        setError('');
        setStoredToken(oidcToken);
        void api
          .me()
          .then((user) => {
            if (cancelled) return;
            saveAuth(oidcToken, user);
            onLogin(user);
            navigate('/', { replace: true });
          })
          .catch((err) => {
            if (cancelled) return;
            clearAuth();
            setError(err instanceof Error ? err.message : 'SSO sign-in failed');
            setSsoBusy(false);
          });
      }
    }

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
  }, [navigate, onLogin]);

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError('');
    try {
      const res = await api.login(username, password);
      saveAuth(res.token, res.user);
      onLogin(res.user);
      navigate('/');
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Sign-in failed');
    } finally {
      setBusy(false);
    }
  };

  const showOIDC = Boolean(oidcConfig?.enabled && oidcConfig.login_url && isSafeRedirectUrl(oidcConfig.login_url));

  return (
    <div className="flex min-h-screen items-center justify-center bg-slate-950 p-4 text-slate-100">
      <div className="w-full max-w-sm rounded-2xl border border-slate-800 bg-slate-900/90 p-7 shadow-2xl">
        <div className="mb-6 flex items-center gap-3">
          <div className="flex h-10 w-10 items-center justify-center rounded-xl bg-gradient-to-br from-sky-500 to-indigo-600 shadow-lg">
            <GitBranch className="h-5 w-5 text-white" />
          </div>
          <div>
            <h1 className="text-lg font-bold tracking-tight">Shinken-Go</h1>
            <p className="text-xs text-slate-400">Distributed Monitoring Console</p>
          </div>
        </div>

        <form onSubmit={submit} className="space-y-4">
          <div>
            <label htmlFor="login-username" className="mb-1 block text-xs font-medium text-slate-300">
              Username
            </label>
            <input
              id="login-username"
              value={username}
              onChange={(e) => setUsername(e.target.value)}
              className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm focus:border-sky-500 focus:outline-none"
              autoComplete="username"
              required
            />
          </div>
          <div>
            <label htmlFor="login-password" className="mb-1 block text-xs font-medium text-slate-300">
              Password
            </label>
            <input
              id="login-password"
              type="password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm focus:border-sky-500 focus:outline-none"
              autoComplete="current-password"
              required
            />
          </div>

          {error && <div className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-300">{error}</div>}

          <button
            type="submit"
            disabled={busy || ssoBusy}
            className="flex w-full items-center justify-center gap-2 rounded-lg bg-sky-600 px-4 py-2.5 text-sm font-semibold text-white hover:bg-sky-500 disabled:opacity-50"
          >
            <Lock className="h-4 w-4" />
            {ssoBusy ? 'Completing SSO sign-in…' : busy ? 'Signing in…' : 'Sign in'}
          </button>
        </form>

        {showOIDC && oidcConfig && (
          <div className="mt-4 space-y-3">
            <div className="relative flex items-center py-1">
              <div className="flex-grow border-t border-slate-800" />
              <span className="mx-3 shrink-0 text-[11px] uppercase tracking-wider text-slate-500">or</span>
              <div className="flex-grow border-t border-slate-800" />
            </div>
            <a
              href={oidcConfig.login_url}
              className="flex w-full items-center justify-center gap-2 rounded-lg border border-indigo-500/40 bg-indigo-500/15 px-4 py-2.5 text-sm font-semibold text-indigo-200 transition-colors hover:bg-indigo-500/25"
            >
              <KeyRound className="h-4 w-4" />
              Sign in with {oidcConfig.provider_name || 'SSO'}
            </a>
          </div>
        )}

        <div className="mt-5 rounded-lg border border-slate-800 bg-slate-950/70 px-3 py-2 text-[11px] font-mono text-slate-400">
          Default local dev login: <span className="text-slate-200">admin / shinken-admin</span>
        </div>
      </div>
    </div>
  );
};
