// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { memo, useCallback, useEffect, useRef, useState } from 'react';
import { NavLink, Outlet, useLocation } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import {
  Activity,
  AlertTriangle,
  BarChart3,
  Clock,
  CloudSun,
  Database,
  ExternalLink,
  FileCode2,
  GitBranch,
  History,
  Inbox,
  Info,
  Layers,
  LayoutDashboard,
  LayoutGrid,
  LogOut,
  Menu,
  Moon,
  Network,
  Package,
  Radar,
  Search,
  Server,
  Sun,
  Terminal,
  Users,
  Wrench,
  X,
} from 'lucide-react';
import type { AuthUser } from '../api/types';
import { api } from '../api/client';
import { queryKeys } from '../api/queryKeys';
import { useFallbackRefetchInterval, useStreamStatus, type StreamStatus } from '../api/sse';
import { useFocusTrap } from '../hooks/useFocusTrap';
import {
  NAGIOS_DATE_FORMATS,
  useDateFormat,
  type NagiosDateFormat,
} from '../utils/dateFormat';
import { GlobalSearchModal } from './GlobalSearchModal';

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
  { to: '/portals', label: 'Portals & Views', icon: LayoutGrid, end: false },
  { to: '/weather', label: 'Service Weather', icon: CloudSun, end: false },
  { to: '/events', label: 'Event Console', icon: Inbox, end: false },
  { to: '/problems', label: 'Root Problems', icon: AlertTriangle, end: false },
  { to: '/business-indicators', label: 'Business Indicators', icon: Layers, end: false },
  { to: '/hosts', label: 'Hosts', icon: Server, end: false },
  { to: '/services', label: 'Services', icon: Activity, end: false },
  { to: '/topology', label: 'Topology & Graph', icon: Network, end: false },
  { to: '/discovery', label: 'Discovery', icon: Radar, end: false },
  { to: '/history', label: 'History & Audit', icon: History, end: false },
  { to: '/reports', label: 'Reports & SLA', icon: BarChart3, end: false },
  { to: '/downtimes', label: 'Downtimes & Comments', icon: Clock, end: false },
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

const StorageBackendLabel: React.FC = memo(() => {
  const fallbackInterval = useFallbackRefetchInterval(15_000);
  const { data: overview, isError: overviewError } = useQuery({
    queryKey: queryKeys.overview,
    queryFn: api.overview,
    refetchInterval: fallbackInterval,
    staleTime: 10_000,
  });
  const storageBackend = overviewError
    ? 'API unreachable'
    : overview?.storage_backend || 'Storage Connected';

  return (
    <div
      className={`flex items-center gap-2 px-2 py-1 ${
        overviewError ? 'text-amber-600 dark:text-amber-400' : ''
      }`}
      data-testid="storage-backend-label"
      role={overviewError ? 'status' : undefined}
    >
      <Database
        className={`h-3.5 w-3.5 shrink-0 ${
          overviewError ? 'text-amber-500' : 'text-emerald-500'
        }`}
        aria-hidden="true"
      />
      <span className="truncate font-mono">{storageBackend}</span>
    </div>
  );
});

export const Layout: React.FC<Props> = ({ user, onLogout, streamStatus }) => {
  const location = useLocation();
  const [dark, setDark] = useState<boolean>(resolveInitialDarkTheme);
  const [dateFormat, setDateFormat] = useDateFormat();
  const [mobileNavOpen, setMobileNavOpen] = useState(false);
  const [aboutOpen, setAboutOpen] = useState(false);
  const [searchOpen, setSearchOpen] = useState(false);
  const [loggingOut, setLoggingOut] = useState(false);
  const prevPathRef = useRef(location.pathname);
  const mobileDrawerRef = useRef<HTMLDivElement | null>(null);
  const aboutModalRef = useRef<HTMLDivElement | null>(null);

  const closeMobileNav = useCallback(() => setMobileNavOpen(false), []);
  const closeAbout = useCallback(() => setAboutOpen(false), []);
  const closeSearch = useCallback(() => setSearchOpen(false), []);

  useFocusTrap(mobileDrawerRef, mobileNavOpen, closeMobileNav);
  useFocusTrap(aboutModalRef, aboutOpen, closeAbout);

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault();
        setSearchOpen((prev) => !prev);
        return;
      }
      if (e.key === '/' && !e.ctrlKey && !e.metaKey && !e.altKey) {
        const target = e.target;
        if (target instanceof HTMLElement) {
          const tag = target.tagName;
          if (
            tag === 'INPUT' ||
            tag === 'TEXTAREA' ||
            tag === 'SELECT' ||
            target.isContentEditable
          ) {
            return;
          }
        }
        e.preventDefault();
        setSearchOpen(true);
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, []);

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

  const handleLogout = async () => {
    setLoggingOut(true);
    try {
      await onLogout();
    } finally {
      setLoggingOut(false);
    }
  };

  const links = [
    ...navItems,
    ...(user.role === 'admin'
      ? [{ to: '/users', label: 'Users & RBAC', icon: Users, end: false }]
      : []),
  ];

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

      <div className="border-t border-slate-200 dark:border-slate-800 p-3 space-y-1.5 text-xs text-slate-500 dark:text-slate-400">
        <a
          href="/nagios/cgi-bin/tac.cgi"
          target="_blank"
          rel="noopener noreferrer"
          className="flex items-center justify-between gap-2 rounded-lg px-2 py-1.5 text-slate-600 hover:bg-slate-100 hover:text-slate-900 dark:text-slate-400 dark:hover:bg-slate-800/70 dark:hover:text-slate-100 transition-colors"
        >
          <span className="font-medium">Nagios Classic UI</span>
          <ExternalLink className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
        </a>
        <StorageBackendLabel />
      </div>
    </>
  );

  return (
    <div className="flex min-h-screen bg-slate-100 text-slate-900 dark:bg-slate-950 dark:text-slate-100">
      {/* Desktop persistent sidebar */}
      <aside className="shinken-app-sidebar sticky top-0 hidden lg:flex h-screen w-60 shrink-0 flex-col border-r border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/80">
        {renderSidebarBody()}
      </aside>

      {/* Responsive mobile drawer */}
      {mobileNavOpen && (
        <div
          id="mobile-nav-drawer"
          ref={mobileDrawerRef}
          className="fixed inset-0 z-40 flex lg:hidden"
          role="dialog"
          aria-modal="true"
          aria-label="Navigation menu"
        >
          <button
            type="button"
            aria-label="Close navigation backdrop"
            onClick={closeMobileNav}
            className="fixed inset-0 bg-black/60 backdrop-blur-xs"
          />
          <aside className="relative z-10 flex h-full w-64 flex-col border-r border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 shadow-2xl">
            {renderSidebarBody(closeMobileNav)}
          </aside>
        </div>
      )}

      <div className="flex min-w-0 flex-1 flex-col">
        <header className="shinken-app-header sticky top-0 z-20 flex h-14 items-center justify-between border-b border-slate-200 dark:border-slate-800 bg-white/90 dark:bg-slate-950/85 px-4 sm:px-6 backdrop-blur-sm">
          <div className="flex items-center gap-3">
            <button
              type="button"
              onClick={() => setMobileNavOpen((open) => !open)}
              aria-label="Open navigation menu"
              aria-expanded={mobileNavOpen}
              aria-controls="mobile-nav-drawer"
              className="rounded-lg border border-slate-200 dark:border-slate-800 p-1.5 text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 lg:hidden"
            >
              <Menu className="h-4 w-4" />
            </button>
            <StreamStatusPill override={streamStatus} />
          </div>

          <div className="flex items-center gap-2 sm:gap-3">
            <button
              type="button"
              onClick={() => setSearchOpen(true)}
              aria-label="Open global quick search"
              title="Quick search (Ctrl+K or /)"
              className="inline-flex items-center gap-2 rounded-lg border border-slate-200 dark:border-slate-800 px-2.5 py-1.5 text-xs text-slate-500 hover:bg-slate-100 dark:hover:bg-slate-800"
            >
              <Search className="h-3.5 w-3.5" aria-hidden="true" />
              <span className="hidden sm:inline">Search…</span>
              <kbd className="hidden sm:inline rounded border border-slate-300 dark:border-slate-700 px-1 py-0.5 font-mono text-[10px] leading-none">
                Ctrl+K
              </kbd>
            </button>
            <select
              aria-label="Date format"
              title="Nagios date_format"
              value={dateFormat}
              onChange={(e) => setDateFormat(e.target.value as NagiosDateFormat)}
              className="hidden md:block rounded-lg border border-slate-200 dark:border-slate-800 bg-transparent px-2 py-1 font-mono text-[11px] text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 focus:border-sky-500 focus:outline-none"
            >
              {NAGIOS_DATE_FORMATS.map((fmt) => (
                <option
                  key={fmt.value}
                  value={fmt.value}
                  className="bg-white text-slate-900 dark:bg-slate-900 dark:text-slate-100"
                >
                  {fmt.label}
                </option>
              ))}
            </select>
            <button
              type="button"
              onClick={() => setAboutOpen(true)}
              aria-label="About Shinken-Go"
              title="About Shinken-Go"
              className="rounded-lg border border-slate-200 dark:border-slate-800 p-1.5 text-slate-500 hover:bg-slate-100 dark:hover:bg-slate-800"
            >
              <Info className="h-4 w-4" aria-hidden="true" />
            </button>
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

      {/* Global Quick Search Modal (Ctrl+K / /) */}
      <GlobalSearchModal open={searchOpen} onClose={closeSearch} navItems={links} />

      {/* Accessible About & Compatibility Modal */}
      {aboutOpen && (
        <div
          role="dialog"
          aria-modal="true"
          aria-labelledby="about-modal-title"
          onClick={(e) => {
            if (e.target === e.currentTarget) closeAbout();
          }}
          className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 p-4 backdrop-blur-xs"
        >
          <div
            ref={aboutModalRef}
            className="w-full max-w-lg rounded-2xl border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 p-6 shadow-2xl space-y-4"
          >
            <div className="flex items-start justify-between gap-3">
              <div className="flex items-center gap-3">
                <div className="flex h-10 w-10 items-center justify-center rounded-xl bg-gradient-to-br from-sky-500 to-indigo-600 text-white shadow-sm">
                  <GitBranch className="h-5 w-5" aria-hidden="true" />
                </div>
                <div>
                  <h2 id="about-modal-title" className="text-base font-bold tracking-tight">
                    Shinken-Go
                  </h2>
                  <p className="font-mono text-xs text-slate-500 dark:text-slate-400">
                    {import.meta.env.VITE_APP_VERSION || 'dev'} · AGPL-3.0-or-later
                  </p>
                </div>
              </div>
              <button
                type="button"
                onClick={closeAbout}
                aria-label="Close about dialog"
                className="rounded-lg p-1 text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800"
              >
                <X className="h-4 w-4" aria-hidden="true" />
              </button>
            </div>

            <p className="text-xs leading-relaxed text-slate-600 dark:text-slate-300">
              Distributed 6-daemon monitoring platform written in Go with root-cause business impact
              analysis, live SSE telemetry, pure-Go checks, and drop-in legacy compatibility.
            </p>

            <div className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/60 p-4 space-y-2">
              <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-500 dark:text-slate-400">
                Nagios 3/4 &amp; Shinken 2.x Compatibility
              </h3>
              <ul className="list-disc pl-4 space-y-1 text-xs text-slate-700 dark:text-slate-300">
                <li>Direct <code className="font-mono">.cfg</code> drop-in loading with legacy auto-converter</li>
                <li>Nested host/service/contact groups, globs, wildcards, and timeperiods</li>
                <li>Standard &amp; on-demand macros plus Nagios range thresholds</li>
                <li>172 <code className="font-mono">nagios.cmd</code> external commands &amp; raw command pipe</li>
                <li>Nagios 4.6 HTML &amp; JSON CGIs under <code className="font-mono">/nagios/</code> with <code className="font-mono">cgi.cfg</code></li>
                <li>NSCA v3 passive intake, NRPE v2–v4 probes, SNMP traps, and Livestatus LQL queries</li>
              </ul>
            </div>

            <div className="flex flex-wrap items-center justify-between gap-3 pt-1 text-xs">
              <a
                href="https://github.com/cepalle/shinken-go"
                target="_blank"
                rel="noopener noreferrer"
                className="inline-flex items-center gap-1.5 font-medium text-sky-600 dark:text-sky-400 hover:underline"
              >
                github.com/cepalle/shinken-go
                <ExternalLink className="h-3.5 w-3.5" aria-hidden="true" />
              </a>
              <button
                type="button"
                onClick={closeAbout}
                className="rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
              >
                Close
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
};
