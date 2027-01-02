// SPDX-License-Identifier: AGPL-3.0-or-later

import React, {
  Suspense,
  lazy,
  useCallback,
  useEffect,
  useLayoutEffect,
  useReducer,
  useRef,
} from 'react';
import { BrowserRouter, Navigate, Route, Routes, useLocation, useNavigate } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ApiError, api, clearSession, getSessionUser, setSession } from './api/client';
import { shouldRetryRead } from './api/retryPolicy';
import { useLiveStream } from './api/sse';
import type { AuthUser } from './api/types';
import { Layout } from './components/Layout';
import { ErrorBoundary } from './components/ErrorBoundary';
import {
  createInitialAuthState,
  updateAuthModel,
  type AuthEffect,
  type AuthModel,
  type AuthMsg,
} from './state/authMachine';
import { NotFoundPage } from './pages/NotFoundPage';
import { assertNever } from './utils/assertNever';
import { documentTitle } from './utils/pageTitle';
import {
  clearOidcReturnTo,
  consumeOidcReturnTo,
  sanitizeRedirectFrom,
  sanitizeReturnToPath,
} from './utils/safeRedirect';
import { t, useLocale } from './i18n/i18n';
import { initTheme } from './utils/theme';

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
const ExplorerPage = lazy(() =>
  import('./pages/ExplorerPage').then((m) => ({ default: m.ExplorerPage })),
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
      retry: shouldRetryRead,
    },
  },
});

const RouteLoadingFallback: React.FC = () => (
  <div className="py-16 text-center text-sm text-slate-400" role="status">
    {t('Loading view…')}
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
  const locale = useLocale();
  useEffect(() => {
    if (!user) document.title = documentTitle('/login');
  }, [user, locale]);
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
  model: AuthModel;
  onRetrySession: () => void;
  onLogout: () => Promise<void>;
}> = ({ model, onRetrySession, onLogout }) => {
  const location = useLocation();
  switch (model.tag) {
    case 'api_unavailable':
      return (
        <div className="flex min-h-screen items-center justify-center bg-slate-100 p-4 text-slate-900 dark:bg-slate-950 dark:text-slate-100">
          <div
            role="alert"
            data-testid="api-unavailable-banner"
            className="w-full max-w-md space-y-4 rounded-2xl border border-amber-500/40 bg-white p-6 shadow-xl dark:bg-slate-900/90 dark:shadow-2xl"
          >
            <div className="space-y-1.5">
              <h1 className="text-base font-semibold text-amber-800 dark:text-amber-300">
                {t('API temporarily unavailable')}
              </h1>
              <p className="text-xs text-slate-600 dark:text-slate-300">
                {t('Reconnecting to the Fushinban Broker. Your session will resume automatically as soon as the API responds.')}
              </p>
              <p className="rounded-lg border border-slate-200 bg-slate-50 px-3 py-2 font-mono text-[11px] text-amber-900 dark:border-slate-800 dark:bg-slate-950/70 dark:text-amber-200/90">
                {model.error}
              </p>
            </div>
            <button
              type="button"
              disabled={model.retrying}
              onClick={onRetrySession}
              className="inline-flex items-center justify-center rounded-lg bg-sky-700 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
            >
              {model.retrying ? t('Reconnecting…') : t('Retry now')}
            </button>
          </div>
        </div>
      );

    case 'checking':
      return (
        <div className="flex min-h-screen items-center justify-center bg-slate-100 dark:bg-slate-950 text-sm text-slate-600 dark:text-slate-400">
          {t('Restoring session…')}
        </div>
      );

    case 'unauthenticated': {
      // An expired session comes back to the same page. After a sign-out, the next user starts at
      // the overview, not on the page the previous one left.
      const state = model.signedOut ? undefined : { from: location.pathname + location.search };
      return <Navigate to="/login" replace state={state} />;
    }

    case 'authenticated':
      return <AppShell user={model.user} onLogout={onLogout} />;

    default:
      return assertNever(model, 'RequireAuth');
  }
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
          path="explore"
          element={
            <RouteGuard>
              <ExplorerPage user={user} />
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
              <BusinessIndicatorsPage user={user} />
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
              <TopologyPage user={user} />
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
        <Route path="*" element={<NotFoundPage />} />
      </Route>
    </Routes>
  );
};

interface AuthRuntimeState {
  readonly model: AuthModel;
  readonly pendingEffects: readonly AuthEffect[];
  readonly effectBatchId: number;
}

function initAuthRuntimeState(initialUser: AuthUser | null): AuthRuntimeState {
  const initial = createInitialAuthState(initialUser);
  return {
    model: initial.model,
    pendingEffects: initial.effects,
    effectBatchId: 0,
  };
}

function authRuntimeReducer(state: AuthRuntimeState, msg: AuthMsg): AuthRuntimeState {
  const next = updateAuthModel(state.model, msg);
  if (next.model === state.model && next.effects.length === 0) {
    return state;
  }
  return {
    model: next.model,
    pendingEffects: next.effects,
    effectBatchId: state.effectBatchId + 1,
  };
}

export const AppRoutes: React.FC = () => {
  const [authState, dispatch] = useReducer(authRuntimeReducer, undefined, () =>
    initAuthRuntimeState(getSessionUser()),
  );
  const retryTimerRef = useRef<number | null>(null);

  // Run auth effects in useLayoutEffect so synchronous session/cache transitions
  // (persist_session, clear_session, clear_query_cache) commit before child passive effects
  // or DOM observers read session state.
  useLayoutEffect(() => {
    let cancelled = false;

    const cancelRetryTimer = () => {
      if (retryTimerRef.current !== null) {
        window.clearTimeout(retryTimerRef.current);
        retryTimerRef.current = null;
      }
    };

    for (const effect of authState.pendingEffects) {
      switch (effect.type) {
        case 'check_session': {
          const { nonce } = effect;
          // Restore HttpOnly cookie session cleanly via GET /api/v1/auth/session on boot/reload
          // without triggering browser 401 console errors on unauthenticated /login visits.
          void api
            .session()
            .then((res) => {
              if (cancelled) return;
              dispatch({
                type: 'session_check_succeeded',
                nonce,
                user: res.authenticated && res.user ? res.user : null,
              });
            })
            .catch((err: unknown) => {
              if (cancelled) return;
              dispatch({
                type: 'session_check_failed',
                nonce,
                status: err instanceof ApiError ? err.status : undefined,
                message: err instanceof Error ? err.message : undefined,
              });
            });
          break;
        }
        case 'schedule_retry':
          cancelRetryTimer();
          retryTimerRef.current = window.setTimeout(() => {
            retryTimerRef.current = null;
            dispatch({ type: 'retry_timer_fired' });
          }, effect.delayMs);
          break;
        case 'cancel_retry':
          cancelRetryTimer();
          break;
        case 'persist_session':
          setSession(effect.user);
          break;
        case 'clear_session':
          clearSession();
          break;
        case 'clear_oidc_return_to':
          clearOidcReturnTo();
          break;
        case 'clear_query_cache':
          queryClient.clear();
          break;
        default:
          assertNever(effect, 'AppRoutes auth effect');
      }
    }

    return () => {
      cancelled = true;
      cancelRetryTimer();
    };
  }, [authState.effectBatchId, authState.pendingEffects]);

  useEffect(() => {
    const onUnauth = () => {
      dispatch({ type: 'unauthorized_event' });
    };
    window.addEventListener('fushinban:unauthorized', onUnauth);
    return () => {
      window.removeEventListener('fushinban:unauthorized', onUnauth);
    };
  }, []);

  const retrySessionCheck = useCallback(() => {
    dispatch({ type: 'retry_requested' });
  }, []);

  const handleLogin = useCallback((loggedInUser: AuthUser) => {
    dispatch({ type: 'logged_in', user: loggedInUser });
  }, []);

  const handleLogout = useCallback(async () => {
    try {
      await api.logout();
    } catch {
      // Clear local session state even if network request fails.
    }
    dispatch({ type: 'logged_out' });
  }, []);

  const user = authState.model.tag === 'authenticated' ? authState.model.user : null;

  return (
    <Suspense fallback={<RouteLoadingFallback />}>
      <Routes>
        <Route path="/login" element={<LoginRoute user={user} onLogin={handleLogin} />} />
        <Route
          path="/*"
          element={
            <RequireAuth
              model={authState.model}
              onRetrySession={retrySessionCheck}
              onLogout={handleLogout}
            />
          }
        />
      </Routes>
    </Suspense>
  );
};

export const App: React.FC = () => {
  // Every element below is created again when the language changes, so that `t` is called again.
  useLocale();
  useEffect(() => {
    initTheme();
  }, []);
  return (
    <ErrorBoundary title={t('Fushinban Console Error')}>
      <QueryClientProvider client={queryClient}>
        <BrowserRouter>
          <AppRoutes />
        </BrowserRouter>
      </QueryClientProvider>
    </ErrorBoundary>
  );
};
