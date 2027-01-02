// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { memo, useCallback, useEffect, useRef, useState } from 'react';
import { NavigationType, Outlet, useLocation, useNavigationType } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import {
  BookOpen,
  Database,
  ExternalLink,
  GitBranch,
  Info,
  Keyboard,
  LogOut,
  Menu,
  Moon,
  PanelLeftClose,
  PanelLeftOpen,
  Search,
  Sun,
  X,
} from 'lucide-react';
import type { AuthUser } from '../api/types';
import { api } from '../api/client';
import { queryKeys } from '../api/queryKeys';
import { useFallbackRefetchInterval, type StreamStatus } from '../api/sse';
import { isTypingTarget } from '../utils/keyboard';
import { isModalOpen, useFocusTrap } from '../hooks/useFocusTrap';
import { docsUrl } from '../utils/docsUrl';
import { documentTitle } from '../utils/pageTitle';
import { useDarkTheme } from '../utils/theme';
import { PALETTE_RECENT_STORAGE_KEY, recentStorageKey } from './commandPalette';
import { GlobalSearchModal } from './GlobalSearchModal';
import { InspectorPanel } from './inspector/InspectorPanel';
import { ModalDialog } from './ModalDialog';
import { PreferencesPopover } from './PreferencesPopover';
import { ShortcutsModal } from './ShortcutsModal';
import { SidebarNav } from './SidebarNav';
import { StreamStatusPill } from './StreamStatusPill';
import { WallModeHud } from './WallModeHud';
import {
  SIDEBAR_COLLAPSED_STORAGE_KEY,
  navGroupsFor,
  parseClosedGroups,
  parseSidebarCollapsed,
  toggleClosedGroup,
} from './navigation';
import { Trans } from '../i18n/Trans';
import { msg, t, useLocale } from '../i18n/i18n';

const CLOSED_GROUPS_STORAGE_KEY = 'fushinban_closed_nav_groups';

function readClosedGroups(): readonly string[] {
  try {
    return parseClosedGroups(localStorage.getItem(CLOSED_GROUPS_STORAGE_KEY));
  } catch {
    return [];
  }
}

function readSidebarCollapsed(): boolean {
  try {
    return parseSidebarCollapsed(localStorage.getItem(SIDEBAR_COLLAPSED_STORAGE_KEY));
  } catch {
    return false;
  }
}

interface Props {
  user: AuthUser;
  onLogout: () => Promise<void> | void;
  /** Optional override for tests; live status is subscribed externally via useStreamStatus(). */
  streamStatus?: StreamStatus;
}

function useShellOverview() {
  const fallbackInterval = useFallbackRefetchInterval(15_000);
  return useQuery({
    queryKey: queryKeys.overview,
    queryFn: api.overview,
    refetchInterval: fallbackInterval,
    staleTime: 10_000,
  });
}

/** Title of the browser tab, kept apart so that a new count does not render the whole shell. */
const DocumentTitle: React.FC = () => {
  const locale = useLocale();
  const { pathname } = useLocation();
  const { data: overview, isError } = useShellOverview();
  // An outdated count is no count.
  const unhandled = isError ? 0 : (overview?.unhandled_problems ?? 0);
  useEffect(() => {
    document.title = documentTitle(pathname, unhandled);
  }, [pathname, unhandled, locale]);
  return null;
};

const UnhandledProblemsBadge: React.FC = () => {
  // NAV_BADGES holds this element for good: nothing else renders it again in another language.
  useLocale();
  const { data: overview, isError } = useShellOverview();
  const unhandled = isError ? 0 : (overview?.unhandled_problems ?? 0);
  if (unhandled === 0) return null;
  return (
    <span
      data-testid="unhandled-problems-badge"
      title={t('{count} unhandled', { count: unhandled })}
      className="ml-auto rounded-full bg-rose-700 px-1.5 py-0.5 font-mono text-[10px] font-semibold leading-none text-white tabular-nums"
    >
      {unhandled > 999 ? '999+' : unhandled}
    </span>
  );
};

const UnhandledProblemsRailBadge: React.FC = () => {
  useLocale();
  const { data: overview, isError } = useShellOverview();
  const unhandled = isError ? 0 : (overview?.unhandled_problems ?? 0);
  if (unhandled === 0) return null;
  return (
    <span
      aria-hidden="true"
      className="absolute right-0.5 top-0.5 rounded-full bg-rose-700 px-1 py-0.5 font-mono text-[9px] font-bold leading-none text-white tabular-nums"
    >
      {unhandled > 99 ? '99+' : unhandled}
    </span>
  );
};

const NAV_BADGES: Readonly<Record<string, React.ReactNode>> = {
  '/problems': <UnhandledProblemsBadge />,
};

const RAIL_NAV_BADGES: Readonly<Record<string, React.ReactNode>> = {
  '/problems': <UnhandledProblemsRailBadge />,
};

const StorageBackendLabel: React.FC<{ readonly collapsed?: boolean }> = memo(({ collapsed = false }) => {
  useLocale();
  const { data: overview, isError: overviewError } = useShellOverview();
  const storageBackend = overviewError
    ? t('API unreachable')
    : overview?.storage_backend || t('Storage Connected');

  return (
    <div
      className={`flex items-center gap-2 ${collapsed ? 'justify-center px-1 py-1.5' : 'px-2 py-1'} ${
        overviewError ? 'text-amber-800 dark:text-amber-400' : ''
      }`}
      title={collapsed ? storageBackend : undefined}
      data-testid="storage-backend-label"
      role={overviewError ? 'status' : undefined}
    >
      <Database
        className={`h-3.5 w-3.5 shrink-0 ${
          overviewError ? 'text-amber-800 dark:text-amber-400' : 'text-emerald-800 dark:text-emerald-400'
        }`}
        aria-hidden="true"
      />
      {!collapsed && <span className="truncate font-mono">{storageBackend}</span>}
    </div>
  );
});

export const Layout: React.FC<Props> = ({ user, onLogout, streamStatus }) => {
  const location = useLocation();
  const navigationType = useNavigationType();
  const locale = useLocale();
  const [dark, , toggleDark] = useDarkTheme();
  const [mobileNavOpen, setMobileNavOpen] = useState(false);
  const [sidebarCollapsed, setSidebarCollapsed] = useState<boolean>(readSidebarCollapsed);
  const [closedGroups, setClosedGroups] = useState<readonly string[]>(readClosedGroups);
  const [aboutOpen, setAboutOpen] = useState(false);
  const [shortcutsOpen, setShortcutsOpen] = useState(false);
  const [searchOpen, setSearchOpen] = useState(false);
  const [loggingOut, setLoggingOut] = useState(false);
  const prevPathRef = useRef(location.pathname);
  const mobileDrawerRef = useRef<HTMLDivElement | null>(null);

  const closeMobileNav = useCallback(() => setMobileNavOpen(false), []);
  const closeAbout = useCallback(() => setAboutOpen(false), []);
  const closeShortcuts = useCallback(() => setShortcutsOpen(false), []);
  const closeSearch = useCallback(() => setSearchOpen(false), []);

  useFocusTrap(mobileDrawerRef, mobileNavOpen, closeMobileNav);

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault();
        // Opens over no other dialog: Escape would close both and lose the form underneath.
        setSearchOpen((prev) => !prev && !isModalOpen());
        return;
      }
      if (e.ctrlKey || e.metaKey || e.altKey || isModalOpen() || isTypingTarget(e.target)) {
        return;
      }
      if (e.key === '/') {
        e.preventDefault();
        setSearchOpen(true);
      } else if (e.key === '?') {
        e.preventDefault();
        setShortcutsOpen(true);
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, []);

  useEffect(() => {
    if (prevPathRef.current !== location.pathname) {
      prevPathRef.current = location.pathname;
      setMobileNavOpen(false);
      // Back and Forward return to where the reader was; the browser sees to that.
      if (navigationType !== NavigationType.Pop) window.scrollTo(0, 0);
    }
  }, [location.pathname, navigationType]);

  const handleToggleGroup = (id: string) => {
    const next = toggleClosedGroup(closedGroups, id);
    setClosedGroups(next);
    try {
      localStorage.setItem(CLOSED_GROUPS_STORAGE_KEY, next.join(','));
    } catch {
      // ignore storage failures
    }
  };

  const handleToggleSidebarCollapsed = () => {
    setSidebarCollapsed((prev) => {
      const next = !prev;
      try {
        localStorage.setItem(SIDEBAR_COLLAPSED_STORAGE_KEY, next ? '1' : '0');
      } catch {
        // ignore storage failures
      }
      return next;
    });
  };

  const handleLogout = async () => {
    setLoggingOut(true);
    try {
      try {
        localStorage.removeItem(recentStorageKey(user.username));
        localStorage.removeItem(PALETTE_RECENT_STORAGE_KEY);
      } catch {
        // ignore storage failures
      }
      await onLogout();
    } finally {
      setLoggingOut(false);
    }
  };

  const searchLinks = navGroupsFor(user.role === 'admin').flatMap((group) => group.items);
  const docsHref = docsUrl(locale);

  const renderSidebarBody = (options: { onNavigate?: () => void; collapsed?: boolean } = {}) => {
    const { onNavigate, collapsed = false } = options;
    return (
      <>
        <div
          className={`flex items-center border-b border-slate-200 dark:border-slate-800 ${
            collapsed ? 'flex-col gap-2 px-2 py-3' : 'justify-between gap-2.5 px-4 py-4'
          }`}
        >
          <div className="flex items-center gap-2.5 min-w-0">
            <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-gradient-to-br from-sky-500 to-indigo-600 text-white shadow-sm">
              <GitBranch className="h-4 w-4" aria-hidden="true" />
            </div>
            {!collapsed && (
              <div className="min-w-0">
                <div className="truncate text-sm font-bold tracking-tight">Fushinban</div>
                <div className="truncate text-[10px] font-mono text-slate-600 dark:text-slate-400">
                  {t('6-Daemon Monitoring')}
                </div>
              </div>
            )}
          </div>
          {onNavigate ? (
            <button
              type="button"
              onClick={onNavigate}
              aria-label={t('Close navigation menu')}
              className="rounded-lg p-1.5 text-slate-600 dark:text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 lg:hidden"
            >
              <X className="h-4 w-4" />
            </button>
          ) : (
            <button
              type="button"
              onClick={handleToggleSidebarCollapsed}
              aria-label={collapsed ? t('Expand sidebar') : t('Collapse sidebar')}
              aria-expanded={!collapsed}
              title={collapsed ? t('Expand sidebar') : t('Collapse sidebar')}
              data-testid="sidebar-collapse-toggle"
              className="hidden rounded-lg p-1.5 text-slate-600 hover:bg-slate-100 dark:text-slate-400 dark:hover:bg-slate-800 lg:inline-flex"
            >
              {collapsed ? (
                <PanelLeftOpen className="h-4 w-4" aria-hidden="true" />
              ) : (
                <PanelLeftClose className="h-4 w-4" aria-hidden="true" />
              )}
            </button>
          )}
        </div>

        <SidebarNav
          isAdmin={user.role === 'admin'}
          closedGroups={closedGroups}
          onToggleGroup={handleToggleGroup}
          badges={NAV_BADGES}
          railBadges={RAIL_NAV_BADGES}
          collapsed={collapsed}
          onNavigate={onNavigate}
        />

        <div
          className={`border-t border-slate-200 dark:border-slate-800 text-xs text-slate-600 dark:text-slate-400 ${
            collapsed ? 'space-y-1 p-2' : 'space-y-1.5 p-3'
          }`}
        >
          <a
            href={docsHref}
            target="_blank"
            rel="noopener noreferrer"
            title={collapsed ? t('Documentation') : undefined}
            aria-label={collapsed ? t('Documentation') : undefined}
            className={`flex items-center rounded-lg text-slate-600 transition-colors hover:bg-slate-100 hover:text-slate-900 dark:text-slate-400 dark:hover:bg-slate-800/70 dark:hover:text-slate-100 ${
              collapsed ? 'mx-auto h-9 w-9 justify-center' : 'justify-between gap-2 px-2 py-1.5'
            }`}
          >
            {collapsed ? (
              <BookOpen className="h-4 w-4 shrink-0" aria-hidden="true" />
            ) : (
              <>
                <span className="inline-flex items-center gap-2 font-medium">
                  <BookOpen className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
                  {t('Documentation')}
                </span>
                <ExternalLink className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
              </>
            )}
          </a>
          <a
            href="/nagios/cgi-bin/tac.cgi"
            target="_blank"
            rel="noopener noreferrer"
            title={collapsed ? t('Nagios Classic UI') : undefined}
            aria-label={collapsed ? t('Nagios Classic UI') : undefined}
            className={`flex items-center rounded-lg text-slate-600 transition-colors hover:bg-slate-100 hover:text-slate-900 dark:text-slate-400 dark:hover:bg-slate-800/70 dark:hover:text-slate-100 ${
              collapsed ? 'mx-auto h-9 w-9 justify-center' : 'justify-between gap-2 px-2 py-1.5'
            }`}
          >
            {collapsed ? (
              <ExternalLink className="h-4 w-4 shrink-0" aria-hidden="true" />
            ) : (
              <>
                <span className="font-medium">{t('Nagios Classic UI')}</span>
                <ExternalLink className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
              </>
            )}
          </a>
          <StorageBackendLabel collapsed={collapsed} />
        </div>
      </>
    );
  };

  return (
    <div className="flex min-h-screen bg-slate-100 text-slate-900 dark:bg-slate-950 dark:text-slate-100">
      <DocumentTitle />
      <a
        href="#main-content"
        className="sr-only focus:not-sr-only focus:fixed focus:left-3 focus:top-3 focus:z-50 focus:rounded-lg focus:bg-sky-700 focus:px-3 focus:py-2 focus:text-xs focus:font-semibold focus:text-white"
      >
        {t('Skip to content')}
      </a>

      {/* Desktop persistent sidebar (expandable / icon rail) */}
      <aside
        aria-label={t('Sidebar')}
        data-collapsed={sidebarCollapsed ? 'true' : 'false'}
        className={`fushinban-app-sidebar sticky top-0 hidden lg:flex h-screen shrink-0 flex-col border-r border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/80 transition-[width] duration-200 ${
          sidebarCollapsed ? 'w-16' : 'w-60'
        }`}
      >
        {renderSidebarBody({ collapsed: sidebarCollapsed })}
      </aside>

      {/* Responsive mobile drawer */}
      {mobileNavOpen && (
        <div
          id="mobile-nav-drawer"
          ref={mobileDrawerRef}
          className="fixed inset-0 z-40 flex lg:hidden"
          role="dialog"
          aria-modal="true"
          aria-label={t('Navigation menu')}
        >
          <button
            type="button"
            aria-label={t('Close navigation backdrop')}
            onClick={closeMobileNav}
            className="fixed inset-0 bg-black/60 backdrop-blur-xs"
          />
          <aside className="relative z-10 flex h-full w-64 flex-col border-r border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 shadow-2xl">
            {renderSidebarBody({ onNavigate: closeMobileNav })}
          </aside>
        </div>
      )}

      <div className="flex min-w-0 flex-1 flex-col">
        <header className="fushinban-app-header sticky top-0 z-20 flex h-14 items-center justify-between border-b border-slate-200 dark:border-slate-800 bg-white/90 dark:bg-slate-950/85 px-3 sm:px-6 backdrop-blur-sm">
          <div className="flex items-center gap-2.5 sm:gap-3">
            <button
              type="button"
              onClick={() => setMobileNavOpen((open) => !open)}
              aria-label={t('Open navigation menu')}
              aria-expanded={mobileNavOpen}
              aria-controls="mobile-nav-drawer"
              className="rounded-lg border border-slate-200 dark:border-slate-800 p-1.5 text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 lg:hidden"
            >
              <Menu className="h-4 w-4" />
            </button>
            <StreamStatusPill override={streamStatus} />
          </div>

          <div className="flex items-center gap-1.5 sm:gap-2.5">
            <button
              type="button"
              onClick={() => setSearchOpen(true)}
              aria-label={t('Search… Ctrl+K (open global quick search)')}
              title={t('Quick search (Ctrl+K or /)')}
              className="inline-flex items-center gap-2 rounded-lg border border-slate-200 dark:border-slate-800 px-2 py-1.5 sm:px-2.5 text-xs text-slate-600 dark:text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800"
            >
              <Search className="h-3.5 w-3.5" aria-hidden="true" />
              <span aria-hidden="true" className="hidden sm:inline">
                {t('Search…')}
              </span>
              <kbd
                aria-hidden="true"
                className="hidden sm:inline rounded border border-slate-300 dark:border-slate-700 px-1 py-0.5 font-mono text-[10px] leading-none"
              >
                Ctrl+K
              </kbd>
            </button>
            <button
              type="button"
              onClick={() => setShortcutsOpen(true)}
              aria-label={t('Keyboard Shortcuts')}
              title={t('Keyboard Shortcuts (?)')}
              className="hidden rounded-lg border border-slate-200 dark:border-slate-800 p-1.5 text-slate-600 dark:text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 md:inline-flex"
            >
              <Keyboard className="h-4 w-4" aria-hidden="true" />
            </button>
            <button
              type="button"
              onClick={() => setAboutOpen(true)}
              aria-label={t('About Fushinban')}
              title={t('About Fushinban')}
              className="hidden rounded-lg border border-slate-200 dark:border-slate-800 p-1.5 text-slate-600 dark:text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 sm:inline-flex"
            >
              <Info className="h-4 w-4" aria-hidden="true" />
            </button>
            <button
              type="button"
              onClick={toggleDark}
              aria-label={dark ? t('Switch to light theme') : t('Switch to dark theme')}
              className="hidden rounded-lg border border-slate-200 dark:border-slate-800 p-1.5 text-slate-600 dark:text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 sm:inline-flex"
              title={t('Toggle theme')}
            >
              {dark ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
            </button>
            <PreferencesPopover
              user={user}
              onOpenShortcuts={() => setShortcutsOpen(true)}
              onOpenAbout={() => setAboutOpen(true)}
            />
            <button
              type="button"
              disabled={loggingOut}
              onClick={() => void handleLogout()}
              aria-label={t('Sign out')}
              className="rounded-lg border border-slate-200 dark:border-slate-800 p-1.5 text-slate-600 dark:text-slate-400 hover:bg-rose-500/10 hover:text-rose-500 disabled:opacity-50"
              title={t('Sign out')}
            >
              <LogOut className="h-4 w-4" />
            </button>
          </div>
        </header>

        <div className="flex min-w-0 flex-1 items-start">
          <main
            id="main-content"
            tabIndex={-1}
            className="focus:outline-none mx-auto w-full min-w-0 max-w-[1440px] flex-1 p-4 sm:p-6"
          >
            <Outlet />
          </main>
          <InspectorPanel user={user} />
        </div>
      </div>

      {/* Live status & exit bar visible whenever Wall Mode hides header chrome */}
      <WallModeHud streamStatus={streamStatus} />

      {/* Global Quick Search Modal (Ctrl+K / /) */}
      <GlobalSearchModal
        open={searchOpen}
        onClose={closeSearch}
        navItems={searchLinks}
        username={user.username}
        shellActions={{
          isDark: dark,
          onToggleTheme: toggleDark,
          sidebarCollapsed,
          onToggleSidebar: handleToggleSidebarCollapsed,
          onOpenShortcuts: () => setShortcutsOpen(true),
        }}
      />

      {/* Keyboard Shortcuts Cheat-Sheet Modal (?) */}
      <ShortcutsModal open={shortcutsOpen} onClose={closeShortcuts} />

      {/* Accessible About & Compatibility Modal */}
      <ModalDialog
        open={aboutOpen}
        onClose={closeAbout}
        title="Fushinban"
        subtitle={`${import.meta.env.VITE_APP_VERSION || 'dev'} · AGPL-3.0-or-later`}
        titleClassName="font-bold tracking-tight"
        closeLabel={t('Close about dialog')}
        maxWidthClass="max-w-lg"
        panelClassName="p-6 space-y-4"
        icon={
          <div className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl bg-gradient-to-br from-sky-500 to-indigo-600 text-white shadow-sm">
            <GitBranch className="h-5 w-5" aria-hidden="true" />
          </div>
        }
      >
        <p className="text-xs leading-relaxed text-slate-600 dark:text-slate-300">
          {t('Distributed 6-daemon monitoring platform written in Go with root-cause business impact analysis, live SSE telemetry, pure-Go checks, and drop-in legacy compatibility.')}
        </p>

        <div className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/60 p-4 space-y-2">
          <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
            {t('Nagios 3/4 & Shinken 2.x Compatibility')}
          </h3>
          <ul className="list-disc pl-4 space-y-1 text-xs text-slate-700 dark:text-slate-300">
            <li>
              <Trans
                message={msg('Direct {extension} drop-in loading with legacy auto-converter')}
                values={{
                  extension: <code className="font-mono">.cfg</code>,
                }}
              />
            </li>
            <li>{t('Nested host/service/contact groups, globs, wildcards, and timeperiods')}</li>
            <li>{t('Standard & on-demand macros plus Nagios range thresholds')}</li>
            <li>
              <Trans
                message={msg('{count} {pipe} external commands & raw command pipe')}
                values={{
                  count: 172,
                  pipe: <code className="font-mono">nagios.cmd</code>,
                }}
              />
            </li>
            <li>
              <Trans
                message={msg('Nagios 4.6 HTML & JSON CGIs under {path} with {file}')}
                values={{
                  path: <code className="font-mono">/nagios/</code>,
                  file: <code className="font-mono">cgi.cfg</code>,
                }}
              />
            </li>
            <li>{t('NSCA v3 passive intake, NRPE v2–v4 probes, SNMP traps, and Livestatus LQL queries')}</li>
          </ul>
        </div>

        <div className="flex flex-wrap items-center justify-between gap-3 pt-1 text-xs">
          <div className="flex flex-wrap items-center gap-4">
            <a
              href={docsHref}
              target="_blank"
              rel="noopener noreferrer"
              className="inline-flex items-center gap-1.5 font-medium text-sky-700 dark:text-sky-400 hover:underline"
            >
              <BookOpen className="h-3.5 w-3.5" aria-hidden="true" />
              {t('Documentation')}
              <ExternalLink className="h-3 w-3" aria-hidden="true" />
            </a>
            <a
              href="https://github.com/cepalle/fushinban"
              target="_blank"
              rel="noopener noreferrer"
              className="inline-flex items-center gap-1.5 font-medium text-sky-700 dark:text-sky-400 hover:underline"
            >
              github.com/cepalle/fushinban
              <ExternalLink className="h-3.5 w-3.5" aria-hidden="true" />
            </a>
          </div>
          <button
            type="button"
            onClick={closeAbout}
            className="rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            {t('Close')}
          </button>
        </div>
      </ModalDialog>
    </div>
  );
};
