// SPDX-License-Identifier: AGPL-3.0-or-later

import React, { Suspense, lazy, useCallback, useEffect, useState } from 'react';
import { BrowserRouter, Navigate, Route, Routes, useLocation, useNavigate } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ApiError, api, clearSession, getSessionUser, setSession } from './api/client';
import { useLiveStream } from './api/sse';
import type { AuthUser } from './api/types';
import { Layout } from './components/Layout';
import { ErrorBoundary } from './components/ErrorBoundary';
import {
  clearOidcReturnTo,
  consumeOidcReturnTo,
  sanitizeRedirectFrom,
  sanitizeReturnToPath,
} from './utils/safeRedirect';

const LoginPage = lazy(() => import('./pages/LoginPage').then((m) => ({ default: m.LoginPage })));
const TacticalOverviewPage = lazy(() =>
  import('./pages/TacticalOverviewPage').then((m) => ({ default: m.TacticalOverviewPage })),
);
const ProblemsPage = lazy(() =>
  import('./pages/ProblemsPage').then((m) => ({ default: m.ProblemsPage })),
);
const HostsPage = lazy(() => import('./pages/HostsPage').then((m) => ({ default: m.HostsPage })));
const HostDetailPage = lazy(() =>
  import('./pages/HostDetailPage').then((m) => ({ default: m.HostDetailPage })),
);
const ServicesPage = lazy(() =>
  import('./pages/ServicesPage').then((m) => ({ default: m.ServicesPage })),
);
const ServiceDetailPage = lazy(() =>
  import('./pages/ServiceDetailPage').then((m) => ({ default: m.ServiceDetailPage })),
);
const TopologyPage = lazy(() =>
  import('./pages/TopologyPage').then((m) => ({ default: m.TopologyPage })),
);
const HistoryPage = lazy(() =>
  import('./pages/HistoryPage').then((m) => ({ default: m.HistoryPage })),
);
const ConfigPage = lazy(() =>
  import('./pages/ConfigPage').then((m) => ({ default: m.ConfigPage })),
);
const LivestatusPage = lazy(() =>
  import('./pages/LivestatusPage').then((m) => ({ default: m.LivestatusPage })),
);
const DiscoveryPage = lazy(() =>
  import('./pages/DiscoveryPage').then((m) => ({ default: m.DiscoveryPage })),
);
const PacksPage = lazy(() => import('./pages/PacksPage').then((m) => ({ default: m.PacksPage })));
const OperationsPage = lazy(() =>
  import('./pages/OperationsPage').then((m) => ({ default: m.OperationsPage })),
);
const ReportsPage = lazy(() =>
  import('./pages/ReportsPage').then((m) => ({ default: m.ReportsPage })),
);
const DowntimesPage = lazy(() =>
  import('./pages/DowntimesPage').then((m) => ({ default: m.DowntimesPage })),
);
const UsersPage = lazy(() => import('./pages/UsersPage').then((m) => ({ default: m.UsersPage })));
const PortalsPage = lazy(() =>
  import('./pages/PortalsPage').then((m) => ({ default: m.PortalsPage })),
);
const WeatherPage = lazy(() =>
  import('./pages/WeatherPage').then((m) => ({ default: m.WeatherPage })),
);
const EventConsolePage = lazy(() =>
  import('./pages/EventConsolePage').then((m) => ({ default: m.EventConsolePage })),
);
const BusinessIndicatorsPage = lazy(() =>
  import('./pages/BusinessIndicatorsPage').then((m) => ({ default: m.BusinessIndicatorsPage })),
);

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 2000,
      retry: (failureCount, err) =>
        !(err instanceof ApiError && err.status >= 400 && err.status < 500) && failureCount < 1,
    },
  },
});

const RouteLoadingFallback: React.FC = () => (
  <div className="py-16 text-center text-sm text-slate-400" role="status">
    Loading view…
  </div>
);

const RouteGuard: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  const location = useLocation();
  return (
    <ErrorBoundary resetKey={location.pathname}>
      <Suspense fallback={<RouteLoadingFallback />}>{children}</Suspense>
    </ErrorBoundary>
  );
};

const LoginRoute: React.FC<{ user: AuthUser | null; onLogin: (user: AuthUser) => void }> = ({
  user,
  onLogin,
}) => {
  const location = useLocation();
  if (user) {
    const stateTarget = sanitizeRedirectFrom(location.state);
    const searchParams = new URLSearchParams(location.search);
    const queryTarget = sanitizeReturnToPath(
      searchParams.get('returnTo') ?? searchParams.get('return_to'),
    );
    const target = stateTarget !== '/' ? stateTarget : queryTarget;
    return <Navigate to={target} replace />;
  }
  return <LoginPage onLogin={onLogin} />;
};

const RequireAuth: React.FC<{
  checkingSession: boolean;
  sessionError: string | null;
  user: AuthUser | null;
  signedOut: boolean;
  onRetrySession: () => void;
  onLogout: () => Promise<void>;
}> = ({ checkingSession, sessionError, user, signedOut, onRetrySession, onLogout }) => {
  const location = useLocation();
  if (sessionError && !user) {
    return (
      <div className="flex min-h-screen items-center justify-center bg-slate-950 p-4 text-slate-100">
        <div
          role="alert"
          data-testid="api-unavailable-banner"
          className="w-full max-w-md space-y-4 rounded-2xl border border-amber-500/40 bg-slate-900/90 p-6 shadow-2xl"
        >
          <div className="space-y-1.5">
            <h1 className="text-base font-semibold text-amber-300">
              API temporarily unavailable
            </h1>
            <p className="text-xs text-slate-300">
              Reconnecting to the Fushinban Broker. Your session will resume automatically as soon
              as the API responds.
            </p>
            <p className="rounded-lg border border-slate-800 bg-slate-950/70 px-3 py-2 font-mono text-[11px] text-amber-200/90">
              {sessionError}
            </p>
          </div>
          <button
            type="button"
            disabled={checkingSession}
            onClick={onRetrySession}
            className="inline-flex items-center justify-center rounded-lg bg-sky-600 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-50"
          >
            {checkingSession ? 'Reconnecting…' : 'Retry now'}
          </button>
        </div>
      </div>
    );
  }
  if (checkingSession) {
    return (
      <div className="flex min-h-screen items-center justify-center bg-slate-950 text-sm text-slate-400">
        Restoring session…
      </div>
    );
  }
  if (!user) {
    // An expired session comes back to the same page. After a sign-out, the next user starts at
    // the overview, not on the page the previous one left.
    const state = signedOut ? undefined : { from: location.pathname + location.search };
    return <Navigate to="/login" replace state={state} />;
  }
  return <AppShell user={user} onLogout={onLogout} />;
};

const AppShell: React.FC<{ user: AuthUser; onLogout: () => Promise<void> }> = ({
  user,
  onLogout,
}) => {
  const location = useLocation();
  const navigate = useNavigate();

  // Restore deep link saved across same-origin OIDC callback when IdP redirects to `/`.
  // When the backend already redirected straight to the deep link (via `?returnTo=...`),
  // clear the fallback storage key so a later navigation to `/` does not bounce back.
  useEffect(() => {
    if (location.pathname !== '/') {
      clearOidcReturnTo();
      return;
    }
    const pendingReturnTo = consumeOidcReturnTo();
    if (pendingReturnTo) {
      void navigate(pendingReturnTo, { replace: true });
    }
  }, [location.pathname, navigate]);

  // Starts external SSE store without holding React state here (zero full-tree re-renders).
  useLiveStream(true);

  return (
    <Routes>
      <Route element={<Layout user={user} onLogout={onLogout} />}>
        <Route
          index
          element={
            <RouteGuard>
              <TacticalOverviewPage />
            </RouteGuard>
          }
        />
        <Route
          path="portals"
          element={
            <RouteGuard>
              <PortalsPage user={user} />
            </RouteGuard>
          }
        />
        <Route
          path="weather"
          element={
            <RouteGuard>
              <WeatherPage />
            </RouteGuard>
          }
        />
        <Route
          path="events"
          element={
            <RouteGuard>
              <EventConsolePage user={user} />
            </RouteGuard>
          }
        />
        <Route
          path="business-indicators"
          element={
            <RouteGuard>
              <BusinessIndicatorsPage />
            </RouteGuard>
          }
        />
        <Route
          path="problems"
          element={
            <RouteGuard>
              <ProblemsPage user={user} />
            </RouteGuard>
          }
        />
        <Route
          path="hosts"
          element={
            <RouteGuard>
              <HostsPage user={user} />
            </RouteGuard>
          }
        />
        <Route
          path="hosts/:name"
          element={
            <RouteGuard>
              <HostDetailPage user={user} />
            </RouteGuard>
          }
        />
        <Route
          path="services"
          element={
            <RouteGuard>
              <ServicesPage user={user} />
            </RouteGuard>
          }
        />
        <Route
          path="services/:host/:service"
          element={
            <RouteGuard>
              <ServiceDetailPage user={user} />
            </RouteGuard>
          }
        />
        <Route
          path="topology"
          element={
            <RouteGuard>
              <TopologyPage />
            </RouteGuard>
          }
        />
        <Route
          path="history"
          element={
            <RouteGuard>
              <HistoryPage user={user} />
            </RouteGuard>
          }
        />
        <Route
          path="reports"
          element={
            <RouteGuard>
              <ReportsPage />
            </RouteGuard>
          }
        />
        <Route
          path="downtimes"
          element={
            <RouteGuard>
              <DowntimesPage user={user} />
            </RouteGuard>
          }
        />
        <Route
          path="config"
          element={
            <RouteGuard>
              <ConfigPage user={user} />
            </RouteGuard>
          }
        />
        <Route
          path="packs"
          element={
            <RouteGuard>
              <PacksPage user={user} />
            </RouteGuard>
          }
        />
        <Route
          path="operations"
          element={
            <RouteGuard>
              <OperationsPage user={user} />
            </RouteGuard>
          }
        />
        <Route
          path="discovery"
          element={
            <RouteGuard>
              <DiscoveryPage user={user} />
            </RouteGuard>
          }
        />
        <Route
          path="livestatus"
          element={
            <RouteGuard>
              <LivestatusPage />
            </RouteGuard>
          }
        />
        <Route
          path="users"
          element={
            <RouteGuard>
              <UsersPage user={user} />
            </RouteGuard>
          }
        />
        <Route path="*" element={<Navigate to="/" replace />} />
      </Route>
    </Routes>
  );
};

export const AppRoutes: React.FC = () => {
  const [user, setUser] = useState<AuthUser | null>(() => getSessionUser());
  const [checkingSession, setCheckingSession] = useState<boolean>(() => getSessionUser() === null);
  const [sessionError, setSessionError] = useState<string | null>(null);
  const [signedOut, setSignedOut] = useState(false);
  const [sessionCheckNonce, setSessionCheckNonce] = useState(0);

  const retrySessionCheck = useCallback(() => {
    setCheckingSession(true);
    setSessionCheckNonce((n) => n + 1);
  }, []);

  useEffect(() => {
    let cancelled = false;
    // Restore HttpOnly cookie session cleanly via GET /api/v1/auth/session on boot/reload
    // without triggering browser 401 console errors on unauthenticated /login visits.
    void api
      .session()
      .then((res) => {
        if (cancelled) return;
        setSessionError(null);
        if (res.authenticated && res.user) {
          setSession(res.user);
          setUser(res.user);
        } else {
          clearSession();
          setUser(null);
        }
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        if (err instanceof ApiError && err.status === 401) {
          setSessionError(null);
          clearSession();
          setUser(null);
          return;
        }
        // Distinguish transient 502/503/network errors from genuine 401 unauthenticated state.
        setSessionError(
          err instanceof Error && err.message ? err.message : 'Unable to reach Fushinban API',
        );
      })
      .finally(() => {
        if (!cancelled) {
          setCheckingSession(false);
        }
      });

    return () => {
      cancelled = true;
    };
  }, [sessionCheckNonce]);

  useEffect(() => {
    if (!sessionError || checkingSession || user !== null) return;
    const timer = window.setTimeout(() => {
      setCheckingSession(true);
      setSessionCheckNonce((n) => n + 1);
    }, 5000);
    return () => window.clearTimeout(timer);
  }, [sessionError, checkingSession, user]);

  useEffect(() => {
    const onUnauth = () => {
      clearSession();
      clearOidcReturnTo();
      queryClient.clear();
      setSessionError(null);
      setUser(null);
    };
    window.addEventListener('fushinban:unauthorized', onUnauth);
    return () => {
      window.removeEventListener('fushinban:unauthorized', onUnauth);
    };
  }, []);

  const handleLogin = useCallback((loggedInUser: AuthUser) => {
    clearOidcReturnTo();
    setUser(loggedInUser);
    setSignedOut(false);
    setSessionError(null);
    setCheckingSession(false);
  }, []);

  const handleLogout = useCallback(async () => {
    try {
      await api.logout();
    } catch {
      // Clear local session state even if network request fails.
    }
    clearSession();
    clearOidcReturnTo();
    queryClient.clear();
    setSessionError(null);
    setSignedOut(true);
    setUser(null);
  }, []);

  return (
    <Suspense fallback={<RouteLoadingFallback />}>
      <Routes>
        <Route path="/login" element={<LoginRoute user={user} onLogin={handleLogin} />} />
        <Route
          path="/*"
          element={
            <RequireAuth
              checkingSession={checkingSession}
              sessionError={sessionError}
              user={user}
              signedOut={signedOut}
              onRetrySession={retrySessionCheck}
              onLogout={handleLogout}
            />
          }
        />
      </Routes>
    </Suspense>
  );
};

export const App: React.FC = () => (
  <ErrorBoundary title="Fushinban Console Error">
    <QueryClientProvider client={queryClient}>
      <BrowserRouter>
        <AppRoutes />
      </BrowserRouter>
    </QueryClientProvider>
  </ErrorBoundary>
);
