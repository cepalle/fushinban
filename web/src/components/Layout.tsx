// SPDX-License-Identifier: AGPL-3.0-or-later

import React, { useEffect, useState } from 'react';
import { NavLink, Outlet, useNavigate } from 'react-router-dom';
import {
  Activity,
  AlertTriangle,
  Database,
  FileCode2,
  GitBranch,
  History,
  LayoutDashboard,
  LogOut,
  Moon,
  Network,
  Package,
  Radar,
  Server,
  Sun,
  Terminal,
  Users,
  Wrench,
} from 'lucide-react';
import type { AuthUser, StreamEvent } from '../api/types';
import { clearAuth } from '../api/client';
import type { StreamStatus } from '../api/sse';

interface Props {
  user: AuthUser;
  streamStatus: StreamStatus;
  events: StreamEvent[];
  onLogout: () => void;
}

const navItems = [
  { to: '/', label: 'Overview', icon: LayoutDashboard, end: true },
  { to: '/problems', label: 'Root Problems', icon: AlertTriangle },
  { to: '/hosts', label: 'Hosts', icon: Server },
  { to: '/services', label: 'Services', icon: Activity },
  { to: '/topology', label: 'Topology & Graph', icon: Network },
  { to: '/discovery', label: 'Discovery', icon: Radar },
  { to: '/history', label: 'History & Audit', icon: History },
  { to: '/config', label: 'Config & Validator', icon: FileCode2 },
  { to: '/packs', label: 'Monitoring Packs', icon: Package },
  { to: '/operations', label: 'Operations', icon: Wrench },
  { to: '/livestatus', label: 'Livestatus', icon: Terminal },
];

export const Layout: React.FC<Props> = ({ user, streamStatus, onLogout }) => {
  const navigate = useNavigate();
  const [dark, setDark] = useState(true);

  useEffect(() => {
    document.documentElement.classList.toggle('dark', dark);
  }, [dark]);

  const handleLogout = () => {
    clearAuth();
    onLogout();
    navigate('/login');
  };

  return (
    <div className="flex min-h-screen bg-slate-100 text-slate-900 dark:bg-slate-950 dark:text-slate-100">
      <aside className="sticky top-0 flex h-screen w-60 shrink-0 flex-col border-r border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/80">
        <div className="flex items-center gap-2.5 border-b border-slate-200 dark:border-slate-800 px-4 py-4">
          <div className="flex h-8 w-8 items-center justify-center rounded-lg bg-gradient-to-br from-sky-500 to-indigo-600 text-white shadow-sm">
            <GitBranch className="h-4 w-4" />
          </div>
          <div>
            <div className="text-sm font-bold tracking-tight">Shinken-Go</div>
            <div className="text-[10px] font-mono text-slate-500 dark:text-slate-400">6-Daemon Monitoring</div>
          </div>
        </div>

        <nav className="flex-1 space-y-1 p-3 overflow-y-auto">
          {[
            ...navItems,
            ...(user.role === 'admin' ? [{ to: '/users', label: 'Users & RBAC', icon: Users, end: false }] : []),
          ].map(({ to, label, icon: Icon, end }) => (
            <NavLink
              key={to}
              to={to}
              end={end}
              className={({ isActive }) =>
                `flex items-center gap-2.5 rounded-lg px-3 py-2 text-sm font-medium transition-colors ${
                  isActive
                    ? 'bg-sky-500/15 text-sky-600 dark:text-sky-400'
                    : 'text-slate-600 hover:bg-slate-100 dark:text-slate-400 dark:hover:bg-slate-800/70 dark:hover:text-slate-100'
                }`
              }
            >
              <Icon className="h-4 w-4 shrink-0" />
              {label}
            </NavLink>
          ))}
        </nav>

        <div className="border-t border-slate-200 dark:border-slate-800 p-3 text-xs text-slate-500 dark:text-slate-400">
          <div className="flex items-center gap-2 px-2 py-1">
            <Database className="h-3.5 w-3.5 text-emerald-500" />
            <span className="font-mono">PostgreSQL 16</span>
          </div>
        </div>
      </aside>

      <div className="flex min-w-0 flex-1 flex-col">
        <header className="sticky top-0 z-20 flex h-14 items-center justify-between border-b border-slate-200 dark:border-slate-800 bg-white/90 dark:bg-slate-950/85 px-6 backdrop-blur-sm">
          <div className="flex items-center gap-3">
            <span
              className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-[11px] font-mono font-semibold ${
                streamStatus === 'live'
                  ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-500'
                  : 'border-amber-500/30 bg-amber-500/10 text-amber-400'
              }`}
            >
              <span className={`h-1.5 w-1.5 rounded-full ${streamStatus === 'live' ? 'bg-emerald-500 animate-pulse' : 'bg-amber-400'}`} />
              {streamStatus === 'live' ? 'LIVE SSE' : streamStatus.toUpperCase()}
            </span>
          </div>

          <div className="flex items-center gap-3">
            <button
              onClick={() => setDark((d) => !d)}
              className="rounded-lg border border-slate-200 dark:border-slate-800 p-1.5 text-slate-500 hover:bg-slate-100 dark:hover:bg-slate-800"
              title="Toggle theme"
            >
              {dark ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
            </button>
            <div className="flex items-center gap-2 rounded-lg border border-slate-200 dark:border-slate-800 px-2.5 py-1 text-xs">
              <span className="font-semibold">{user.username}</span>
              <span className="rounded bg-sky-500/15 px-1.5 py-0.5 font-mono text-[10px] uppercase text-sky-400">{user.role}</span>
            </div>
            <button
              onClick={handleLogout}
              className="rounded-lg border border-slate-200 dark:border-slate-800 p-1.5 text-slate-500 hover:bg-rose-500/10 hover:text-rose-400"
              title="Sign out"
            >
              <LogOut className="h-4 w-4" />
            </button>
          </div>
        </header>

        <main className="mx-auto w-full max-w-[1440px] flex-1 p-6">
          <Outlet />
        </main>
      </div>
    </div>
  );
};
