// SPDX-License-Identifier: AGPL-3.0-or-later

import React, { Suspense, lazy, useCallback, useEffect, useState } from 'react';
import { BrowserRouter, Navigate, Route, Routes, useLocation } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api, clearSession, getSessionUser, setSession } from './api/client';
import { useLiveStream } from './api/sse';
import type { AuthUser } from './api/types';
import { Layout } from './components/Layout';
import { ErrorBoundary } from './components/ErrorBoundary';
import { sanitizeRedirectFrom } from './utils/safeRedirect';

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
const UsersPage = lazy(() => import('./pages/UsersPage').then((m) => ({ default: m.UsersPage })));

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 2000,
      retry: 1,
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
    return <Navigate to={sanitizeRedirectFrom(location.state)} replace />;
  }
  return <LoginPage onLogin={onLogin} />;
};

const RequireAuth: React.FC<{
  checkingSession: boolean;
  user: AuthUser | null;
  signedOut: boolean;
  onLogout: () => Promise<void>;
}> = ({ checkingSession, user, signedOut, onLogout }) => {
  const location = useLocation();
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
              <HostsPage />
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
              <ServicesPage />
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

export const App: React.FC = () => {
  const [user, setUser] = useState<AuthUser | null>(() => getSessionUser());
  const [checkingSession, setCheckingSession] = useState<boolean>(() => getSessionUser() === null);
  const [signedOut, setSignedOut] = useState(false);

  useEffect(() => {
    let cancelled = false;
    // Restore HttpOnly cookie session cleanly via GET /api/v1/auth/session on boot/reload
    // without triggering browser 401 console errors on unauthenticated /login visits.
    void api
      .session()
      .then((res) => {
        if (cancelled) return;
        if (res.authenticated && res.user) {
          setSession(res.user);
          setUser(res.user);
        } else {
          clearSession();
          setUser(null);
        }
      })
      .catch(() => {
        if (cancelled) return;
        clearSession();
        setUser(null);
      })
      .finally(() => {
        if (!cancelled) {
          setCheckingSession(false);
        }
      });

    const onUnauth = () => {
      clearSession();
      queryClient.clear();
      setUser(null);
    };
    window.addEventListener('shinken:unauthorized', onUnauth);
    return () => {
      cancelled = true;
      window.removeEventListener('shinken:unauthorized', onUnauth);
    };
  }, []);

  const handleLogin = useCallback((loggedInUser: AuthUser) => {
    setUser(loggedInUser);
    setSignedOut(false);
    setCheckingSession(false);
  }, []);

  const handleLogout = useCallback(async () => {
    try {
      await api.logout();
    } catch {
      // Clear local session state even if network request fails.
    }
    clearSession();
    queryClient.clear();
    setSignedOut(true);
    setUser(null);
  }, []);

  return (
    <ErrorBoundary title="Shinken-Go Console Error">
      <QueryClientProvider client={queryClient}>
        <BrowserRouter>
          <Suspense fallback={<RouteLoadingFallback />}>
            <Routes>
              <Route path="/login" element={<LoginRoute user={user} onLogin={handleLogin} />} />
              <Route
                path="/*"
                element={
                  <RequireAuth
                    checkingSession={checkingSession}
                    user={user}
                    signedOut={signedOut}
                    onLogout={handleLogout}
                  />
                }
              />
            </Routes>
          </Suspense>
        </BrowserRouter>
      </QueryClientProvider>
    </ErrorBoundary>
  );
};
