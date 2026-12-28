// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useRef, useState } from 'react';
import { NavLink, Outlet, useLocation, useNavigate } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import {
  Activity,
  AlertTriangle,
  Database,
  FileCode2,
  GitBranch,
  History,
  LayoutDashboard,
  LogOut,
  Menu,
  Moon,
  Network,
  Package,
  Radar,
  Server,
  Sun,
  Terminal,
  Users,
  Wrench,
  X,
} from 'lucide-react';
import type { AuthUser } from '../api/types';
import { api } from '../api/client';
import { useFallbackRefetchInterval, useStreamStatus, type StreamStatus } from '../api/sse';

const THEME_STORAGE_KEY = 'shinken_theme';

function resolveInitialDarkTheme(): boolean {
  try {
    const saved = localStorage.getItem(THEME_STORAGE_KEY);
    if (saved === 'dark') return true;
    if (saved === 'light') return false;
  } catch {
    // ignore storage failures
  }
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    return window.matchMedia('(prefers-color-scheme: dark)').matches;
  }
  return true;
}

interface Props {
  user: AuthUser;
  onLogout: () => Promise<void> | void;
  /** Optional override for tests; live status is subscribed externally via useStreamStatus(). */
  streamStatus?: StreamStatus;
}

const navItems = [
  { to: '/', label: 'Overview', icon: LayoutDashboard, end: true },
  { to: '/problems', label: 'Root Problems', icon: AlertTriangle, end: false },
  { to: '/hosts', label: 'Hosts', icon: Server, end: false },
  { to: '/services', label: 'Services', icon: Activity, end: false },
  { to: '/topology', label: 'Topology & Graph', icon: Network, end: false },
  { to: '/discovery', label: 'Discovery', icon: Radar, end: false },
  { to: '/history', label: 'History & Audit', icon: History, end: false },
  { to: '/config', label: 'Config & Validator', icon: FileCode2, end: false },
  { to: '/packs', label: 'Monitoring Packs', icon: Package, end: false },
  { to: '/operations', label: 'Operations', icon: Wrench, end: false },
  { to: '/livestatus', label: 'Livestatus', icon: Terminal, end: false },
];

const StreamStatusPill: React.FC<{ override?: StreamStatus }> = ({ override }) => {
  const liveStatus = useStreamStatus();
  const status = override ?? liveStatus;
  const isLive = status === 'live';

  return (
    <span
      data-testid="stream-status-pill"
      className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-[11px] font-mono font-semibold ${
        isLive
          ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-600 dark:text-emerald-400'
          : 'border-amber-500/30 bg-amber-500/10 text-amber-600 dark:text-amber-400'
      }`}
    >
      <span
        aria-hidden="true"
        className={`h-1.5 w-1.5 rounded-full ${isLive ? 'bg-emerald-500 animate-pulse' : 'bg-amber-400'}`}
      />
      {isLive ? 'LIVE SSE' : status.toUpperCase()}
    </span>
  );
};

export const Layout: React.FC<Props> = ({ user, onLogout, streamStatus }) => {
  const navigate = useNavigate();
  const location = useLocation();
  const [dark, setDark] = useState<boolean>(resolveInitialDarkTheme);
  const [mobileNavOpen, setMobileNavOpen] = useState(false);
  const [loggingOut, setLoggingOut] = useState(false);
  const fallbackInterval = useFallbackRefetchInterval(15_000);
  const prevPathRef = useRef(location.pathname);

  const { data: overview } = useQuery({
    queryKey: ['overview'],
    queryFn: api.overview,
    refetchInterval: fallbackInterval,
    staleTime: 10_000,
  });

  useEffect(() => {
    document.documentElement.classList.toggle('dark', dark);
    try {
      localStorage.setItem(THEME_STORAGE_KEY, dark ? 'dark' : 'light');
    } catch {
      // ignore storage failures
    }
  }, [dark]);

  useEffect(() => {
    if (prevPathRef.current !== location.pathname) {
      prevPathRef.current = location.pathname;
      setMobileNavOpen(false);
    }
  }, [location.pathname]);

  useEffect(() => {
    if (!mobileNavOpen) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        setMobileNavOpen(false);
      }
    };
    document.addEventListener('keydown', onKeyDown);
    return () => document.removeEventListener('keydown', onKeyDown);
  }, [mobileNavOpen]);

  const handleLogout = async () => {
    setLoggingOut(true);
    try {
      await onLogout();
    } finally {
      setLoggingOut(false);
      navigate('/login');
    }
  };

  const links = [
    ...navItems,
    ...(user.role === 'admin'
      ? [{ to: '/users', label: 'Users & RBAC', icon: Users, end: false }]
      : []),
  ];

  const storageBackend = overview?.storage_backend || 'Storage Connected';

  const renderSidebarBody = (onNavigate?: () => void) => (
    <>
      <div className="flex items-center justify-between gap-2.5 border-b border-slate-200 dark:border-slate-800 px-4 py-4">
        <div className="flex items-center gap-2.5">
          <div className="flex h-8 w-8 items-center justify-center rounded-lg bg-gradient-to-br from-sky-500 to-indigo-600 text-white shadow-sm">
            <GitBranch className="h-4 w-4" aria-hidden="true" />
          </div>
          <div>
            <div className="text-sm font-bold tracking-tight">Shinken-Go</div>
            <div className="text-[10px] font-mono text-slate-500 dark:text-slate-400">
              6-Daemon Monitoring
            </div>
          </div>
        </div>
        {onNavigate && (
          <button
            type="button"
            onClick={onNavigate}
            aria-label="Close navigation menu"
            className="rounded-lg p-1.5 text-slate-500 hover:bg-slate-100 dark:hover:bg-slate-800 lg:hidden"
          >
            <X className="h-4 w-4" />
          </button>
        )}
      </div>

      <nav aria-label="Primary navigation" className="flex-1 space-y-1 p-3 overflow-y-auto">
        {links.map(({ to, label, icon: Icon, end }) => (
          <NavLink
            key={to}
            to={to}
            end={end}
            onClick={onNavigate}
            className={({ isActive }) =>
              `flex items-center gap-2.5 rounded-lg px-3 py-2 text-sm font-medium transition-colors ${
                isActive
                  ? 'bg-sky-500/15 text-sky-600 dark:text-sky-400'
                  : 'text-slate-600 hover:bg-slate-100 dark:text-slate-400 dark:hover:bg-slate-800/70 dark:hover:text-slate-100'
              }`
            }
          >
            <Icon className="h-4 w-4 shrink-0" aria-hidden="true" />
            {label}
          </NavLink>
        ))}
      </nav>

      <div className="border-t border-slate-200 dark:border-slate-800 p-3 text-xs text-slate-500 dark:text-slate-400">
        <div className="flex items-center gap-2 px-2 py-1" data-testid="storage-backend-label">
          <Database className="h-3.5 w-3.5 text-emerald-500 shrink-0" aria-hidden="true" />
          <span className="truncate font-mono">{storageBackend}</span>
        </div>
      </div>
    </>
  );

  return (
    <div className="flex min-h-screen bg-slate-100 text-slate-900 dark:bg-slate-950 dark:text-slate-100">
      {/* Desktop persistent sidebar */}
      <aside className="sticky top-0 hidden lg:flex h-screen w-60 shrink-0 flex-col border-r border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/80">
        {renderSidebarBody()}
      </aside>

      {/* Responsive mobile drawer */}
      {mobileNavOpen && (
        <div className="fixed inset-0 z-40 flex lg:hidden" role="dialog" aria-modal="true" aria-label="Navigation menu">
          <button
            type="button"
            aria-label="Close navigation backdrop"
            onClick={() => setMobileNavOpen(false)}
            className="fixed inset-0 bg-black/60 backdrop-blur-xs"
          />
          <aside className="relative z-10 flex h-full w-64 flex-col border-r border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 shadow-2xl">
            {renderSidebarBody(() => setMobileNavOpen(false))}
          </aside>
        </div>
      )}

      <div className="flex min-w-0 flex-1 flex-col">
        <header className="sticky top-0 z-20 flex h-14 items-center justify-between border-b border-slate-200 dark:border-slate-800 bg-white/90 dark:bg-slate-950/85 px-4 sm:px-6 backdrop-blur-sm">
          <div className="flex items-center gap-3">
            <button
              type="button"
              onClick={() => setMobileNavOpen((open) => !open)}
              aria-label="Open navigation menu"
              aria-expanded={mobileNavOpen}
              className="rounded-lg border border-slate-200 dark:border-slate-800 p-1.5 text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 lg:hidden"
            >
              <Menu className="h-4 w-4" />
            </button>
            <StreamStatusPill override={streamStatus} />
          </div>

          <div className="flex items-center gap-2 sm:gap-3">
            <button
              type="button"
              onClick={() => setDark((d) => !d)}
              aria-label={dark ? 'Switch to light theme' : 'Switch to dark theme'}
              className="rounded-lg border border-slate-200 dark:border-slate-800 p-1.5 text-slate-500 hover:bg-slate-100 dark:hover:bg-slate-800"
              title="Toggle theme"
            >
              {dark ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
            </button>
            <div className="flex items-center gap-2 rounded-lg border border-slate-200 dark:border-slate-800 px-2.5 py-1 text-xs">
              <span className="font-semibold">{user.username}</span>
              <span className="rounded bg-sky-500/15 px-1.5 py-0.5 font-mono text-[10px] uppercase text-sky-600 dark:text-sky-400">
                {user.role}
              </span>
            </div>
            <button
              type="button"
              disabled={loggingOut}
              onClick={() => void handleLogout()}
              aria-label="Sign out"
              className="rounded-lg border border-slate-200 dark:border-slate-800 p-1.5 text-slate-500 hover:bg-rose-500/10 hover:text-rose-500 disabled:opacity-50"
              title="Sign out"
            >
              <LogOut className="h-4 w-4" />
            </button>
          </div>
        </header>

        <main className="mx-auto w-full max-w-[1440px] flex-1 p-4 sm:p-6">
          <Outlet />
        </main>
      </div>
    </div>
  );
};
