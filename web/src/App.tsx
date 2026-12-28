// SPDX-License-Identifier: AGPL-3.0-or-later

import React, { useEffect, useState } from 'react';
import { BrowserRouter, Navigate, Route, Routes } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { getStoredToken, getStoredUser } from './api/client';
import { useLiveStream } from './api/sse';
import type { AuthUser } from './api/types';
import { Layout } from './components/Layout';
import { LoginPage } from './pages/LoginPage';
import { TacticalOverviewPage } from './pages/TacticalOverviewPage';
import { ProblemsPage } from './pages/ProblemsPage';
import { HostsPage } from './pages/HostsPage';
import { HostDetailPage } from './pages/HostDetailPage';
import { ServicesPage } from './pages/ServicesPage';
import { ServiceDetailPage } from './pages/ServiceDetailPage';
import { TopologyPage } from './pages/TopologyPage';
import { HistoryPage } from './pages/HistoryPage';
import { ConfigPage } from './pages/ConfigPage';
import { LivestatusPage } from './pages/LivestatusPage';
import { DiscoveryPage } from './pages/DiscoveryPage';
import { PacksPage } from './pages/PacksPage';
import { OperationsPage } from './pages/OperationsPage';
import { UsersPage } from './pages/UsersPage';

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 2000,
      retry: 1,
    },
  },
});

const AppShell: React.FC<{ user: AuthUser; onLogout: () => void }> = ({ user, onLogout }) => {
  const { status, events } = useLiveStream(true);
  return (
    <Routes>
      <Route element={<Layout user={user} streamStatus={status} events={events} onLogout={onLogout} />}>
        <Route index element={<TacticalOverviewPage events={events} />} />
        <Route path="problems" element={<ProblemsPage user={user} />} />
        <Route path="hosts" element={<HostsPage />} />
        <Route path="hosts/:name" element={<HostDetailPage user={user} />} />
        <Route path="services" element={<ServicesPage />} />
        <Route path="services/:host/:service" element={<ServiceDetailPage user={user} />} />
        <Route path="topology" element={<TopologyPage />} />
        <Route path="history" element={<HistoryPage />} />
        <Route path="config" element={<ConfigPage user={user} />} />
        <Route path="packs" element={<PacksPage user={user} />} />
        <Route path="operations" element={<OperationsPage user={user} />} />
        <Route path="discovery" element={<DiscoveryPage user={user} />} />
        <Route path="livestatus" element={<LivestatusPage />} />
        <Route path="users" element={<UsersPage user={user} />} />
        <Route path="*" element={<Navigate to="/" replace />} />
      </Route>
    </Routes>
  );
};

export const App: React.FC = () => {
  const [user, setUser] = useState<AuthUser | null>(() => (getStoredToken() ? getStoredUser() : null));

  useEffect(() => {
    const onUnauth = () => setUser(null);
    window.addEventListener('shinken:unauthorized', onUnauth);
    return () => window.removeEventListener('shinken:unauthorized', onUnauth);
  }, []);

  return (
    <QueryClientProvider client={queryClient}>
      <BrowserRouter>
        <Routes>
          <Route path="/login" element={<LoginPage onLogin={setUser} />} />
          <Route
            path="/*"
            element={user ? <AppShell user={user} onLogout={() => setUser(null)} /> : <Navigate to="/login" replace />}
          />
        </Routes>
      </BrowserRouter>
    </QueryClientProvider>
  );
};
