// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Fragment, useEffect, useId, useMemo, useReducer, useRef } from 'react';
import { useNavigate } from 'react-router-dom';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  Activity,
  AlertOctagon,
  AlertTriangle,
  ArrowRight,
  Compass,
  FolderKanban,
  Globe,
  History,
  LayoutGrid,
  PanelRightOpen,
  RefreshCw,
  Search,
  Server,
  Sparkles,
  X,
} from 'lucide-react';
import { api, getErrorMessage } from '../api/client';
import { enterpriseApi } from '../api/enterprise';
import { exploreApi } from '../api/explore';
import { invalidateAfterCommand, queryKeys } from '../api/queryKeys';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useWallMode } from '../hooks/useWallMode';
import { type Message, msg, setLocale, show, t, useLocale, useTranslate } from '../i18n/i18n';
import { assertNever } from '../utils/assertNever';
import { useInspector } from './inspector/useInspector';
import { ModalDialog } from './ModalDialog';
import { StateBadge } from './StateBadge';
import {
  PALETTE_KIND_LABELS,
  buildPaletteSections,
  createPaletteModel,
  flattenPaletteSections,
  highlightMatchSegments,
  parsePaletteQuery,
  parseRecentItems,
  recentItemFromEntry,
  recentStorageKey,
  recordRecentItem,
  resolveActivePaletteIndex,
  serializeRecentItems,
  updatePaletteModel,
  type PaletteActionId,
  type PaletteEntry,
  type PaletteFilterGroups,
  type PaletteMode,
  type RecentPaletteItem,
} from './commandPalette';

export interface SearchNavItem {
  to: string;
  label: Message;
}

export interface ShellPaletteActions {
  readonly isDark: boolean;
  readonly onToggleTheme: () => void;
  readonly sidebarCollapsed: boolean;
  readonly onToggleSidebar: () => void;
  readonly onOpenShortcuts: () => void;
}

interface Props {
  open: boolean;
  onClose: () => void;
  navItems: readonly SearchNavItem[];
  shellActions?: ShellPaletteActions;
  username?: string;
}

interface PrefixHint {
  readonly mode: Exclude<PaletteMode, 'all'>;
  readonly prefix: string;
  readonly label: Message;
}

const PREFIX_HINTS: readonly PrefixHint[] = [
  { mode: 'actions', prefix: '>', label: msg('Actions') },
  { mode: 'problems', prefix: '!', label: msg('Problems') },
  { mode: 'groups', prefix: 'g:', label: msg('Groups') },
  { mode: 'dashboards', prefix: 'd:', label: msg('Dashboards') },
];

const EMPTY_GROUPS: PaletteFilterGroups = {
  realms: [],
  hostGroups: [],
  serviceGroups: [],
};

function readRecentItems(username?: string): readonly RecentPaletteItem[] {
  try {
    return parseRecentItems(localStorage.getItem(recentStorageKey(username)));
  } catch {
    return [];
  }
}

function writeRecentItems(items: readonly RecentPaletteItem[], username?: string): void {
  try {
    localStorage.setItem(recentStorageKey(username), serializeRecentItems(items));
  } catch {
    // ignore storage failures
  }
}

const HighlightedText: React.FC<{ readonly text: string; readonly term: string }> = ({
  text,
  term,
}) => {
  const segments = highlightMatchSegments(text, term);
  const hasMatch = segments.some((seg) => seg.matched);
  if (!hasMatch) return <>{text}</>;
  return (
    <>
      <span className="sr-only">{text}</span>
      <span aria-hidden="true">
        {segments.map((seg, idx) =>
          seg.matched ? (
            <mark
              key={idx}
              className="rounded-xs bg-sky-500/20 px-0.5 text-sky-900 dark:bg-sky-400/25 dark:text-sky-200"
            >
              {seg.text}
            </mark>
          ) : (
            <Fragment key={idx}>{seg.text}</Fragment>
          ),
        )}
      </span>
    </>
  );
};

const EntryIcon: React.FC<{ readonly entry: PaletteEntry }> = ({ entry }) => {
  if (entry.section === 'recent') {
    return <History className="h-4 w-4 shrink-0 text-slate-400" aria-hidden="true" />;
  }
  switch (entry.kind) {
    case 'action':
      return <Sparkles className="h-4 w-4 shrink-0 text-indigo-500" aria-hidden="true" />;
    case 'problem':
      return <AlertTriangle className="h-4 w-4 shrink-0 text-rose-500" aria-hidden="true" />;
    case 'page':
      return <Compass className="h-4 w-4 shrink-0 text-slate-400" aria-hidden="true" />;
    case 'dashboard':
      return <LayoutGrid className="h-4 w-4 shrink-0 text-violet-500" aria-hidden="true" />;
    case 'realm':
      return <Globe className="h-4 w-4 shrink-0 text-cyan-500" aria-hidden="true" />;
    case 'hostgroup':
    case 'servicegroup':
      return <FolderKanban className="h-4 w-4 shrink-0 text-amber-500" aria-hidden="true" />;
    case 'host':
      return <Server className="h-4 w-4 shrink-0 text-sky-500" aria-hidden="true" />;
    case 'service':
      return <Activity className="h-4 w-4 shrink-0 text-emerald-500" aria-hidden="true" />;
    default:
      return assertNever(entry.kind, 'PaletteEntryKind');
  }
};

export const GlobalSearchModal: React.FC<Props> = ({
  open,
  onClose,
  navItems,
  shellActions,
  username,
}) => {
  const navigate = useNavigate();
  const { inspect } = useInspector();
  const qc = useQueryClient();
  const locale = useLocale();
  const translate = useTranslate();
  const { wallMode, toggleWallMode } = useWallMode();
  const inputRef = useRef<HTMLInputElement | null>(null);
  const listRef = useRef<HTMLDivElement | null>(null);
  const lastPointerRef = useRef<{ x: number; y: number } | null>(null);
  const listId = useId();

  const [model, dispatch] = useReducer(updatePaletteModel, undefined, () =>
    createPaletteModel(readRecentItems(username)),
  );

  const parsed = useMemo(() => parsePaletteQuery(model.query), [model.query]);
  const debouncedTerm = useDebouncedValue(parsed.term, 200);
  const termSettled = debouncedTerm === parsed.term;

  useEffect(() => {
    if (!open) return;
    lastPointerRef.current = null;
    dispatch({ type: 'open', recent: readRecentItems(username) });
    const timer = window.setTimeout(() => inputRef.current?.focus(), 0);
    return () => {
      window.clearTimeout(timer);
    };
  }, [open, username]);

  const hostsQuery = useQuery({
    queryKey: [...queryKeys.globalSearchHosts, debouncedTerm],
    queryFn: () => api.hostsPage({ q: debouncedTerm, limit: 8 }),
    enabled: open && parsed.mode === 'all' && debouncedTerm.length > 0,
    staleTime: 5_000,
  });

  const servicesQuery = useQuery({
    queryKey: [...queryKeys.globalSearchServices, debouncedTerm],
    queryFn: () => api.servicesPage({ q: debouncedTerm, limit: 8 }),
    enabled: open && parsed.mode === 'all' && debouncedTerm.length > 0,
    staleTime: 5_000,
  });

  const problemsQuery = useQuery({
    queryKey: [...queryKeys.problems, 'palette', debouncedTerm],
    queryFn: () =>
      exploreApi.problems({
        unhandled: true,
        q: debouncedTerm || undefined,
        limit: 12,
      }),
    enabled: open && parsed.mode === 'problems',
    staleTime: 5_000,
  });

  const filterValuesQuery = useQuery({
    queryKey: queryKeys.filterValues,
    queryFn: api.getFilterValues,
    enabled: open && (parsed.mode === 'groups' || (parsed.mode === 'all' && debouncedTerm.length > 0)),
    staleTime: 5 * 60_000,
  });

  const dashboardsQuery = useQuery({
    queryKey: queryKeys.savedViews,
    queryFn: () => enterpriseApi.listViews(),
    enabled:
      open && (parsed.mode === 'dashboards' || (parsed.mode === 'all' && debouncedTerm.length > 0)),
    staleTime: 60_000,
  });

  const paletteNavItems = useMemo(
    () =>
      navItems.map((item) => ({
        to: item.to,
        label: item.label,
        translatedLabel: translate(item.label),
      })),
    [navItems, translate],
  );

  const filterGroups = useMemo(
    () =>
      filterValuesQuery.data
        ? {
            realms: filterValuesQuery.data.realms,
            hostGroups: filterValuesQuery.data.host_groups,
            serviceGroups: filterValuesQuery.data.service_groups,
          }
        : EMPTY_GROUPS,
    [filterValuesQuery.data],
  );

  const sections = useMemo(
    () =>
      buildPaletteSections({
        query: model.query,
        navItems: paletteNavItems,
        actions: {
          isDark: shellActions?.isDark ?? true,
          wallMode,
          locale,
          sidebarCollapsed: shellActions?.sidebarCollapsed ?? false,
          hasThemeToggle: shellActions !== undefined,
          hasSidebarToggle: shellActions !== undefined,
          hasShortcutsToggle: shellActions !== undefined,
        },
        recent: model.recent,
        problems:
          parsed.mode === 'problems' && termSettled ? (problemsQuery.data?.items ?? []) : [],
        dashboards: dashboardsQuery.data ?? [],
        groups: filterGroups,
        hosts:
          parsed.mode === 'all' && termSettled && debouncedTerm.length > 0
            ? (hostsQuery.data?.items ?? [])
            : [],
        services:
          parsed.mode === 'all' && termSettled && debouncedTerm.length > 0
            ? (servicesQuery.data?.items ?? [])
            : [],
        translate: show,
      }),
    [
      model.query,
      model.recent,
      paletteNavItems,
      shellActions,
      wallMode,
      locale,
      parsed.mode,
      termSettled,
      problemsQuery.data,
      dashboardsQuery.data,
      filterGroups,
      debouncedTerm,
      hostsQuery.data,
      servicesQuery.data,
    ],
  );

  const flatResults = useMemo(() => flattenPaletteSections(sections), [sections]);
  const flatKeys = useMemo(() => flatResults.map((entry) => entry.key), [flatResults]);
  const activeIndex = resolveActivePaletteIndex(model, flatKeys);

  useEffect(() => {
    dispatch({ type: 'clamp_index', total: flatResults.length });
  }, [flatResults.length]);

  useEffect(() => {
    const activeEl = listRef.current?.querySelector('[role="option"][aria-selected="true"]');
    if (activeEl && typeof activeEl.scrollIntoView === 'function') {
      activeEl.scrollIntoView({ block: 'nearest' });
    }
  }, [activeIndex]);

  const isSearching =
    (parsed.mode === 'all' &&
      parsed.term.length > 0 &&
      (!termSettled || hostsQuery.isFetching || servicesQuery.isFetching)) ||
    (parsed.mode === 'problems' && (!termSettled || problemsQuery.isFetching)) ||
    (parsed.mode === 'groups' && filterValuesQuery.isFetching) ||
    (parsed.mode === 'dashboards' && dashboardsQuery.isFetching);

  const searchHasError =
    (parsed.mode === 'all' &&
      debouncedTerm.length > 0 &&
      (hostsQuery.isError || servicesQuery.isError)) ||
    (parsed.mode === 'problems' && problemsQuery.isError) ||
    (parsed.mode === 'groups' && filterValuesQuery.isError) ||
    (parsed.mode === 'dashboards' && dashboardsQuery.isError);

  const searchErrorMsg =
    parsed.mode === 'problems' && problemsQuery.isError
      ? getErrorMessage(problemsQuery.error, t('Problem search failed'))
      : parsed.mode === 'groups' && filterValuesQuery.isError
        ? getErrorMessage(filterValuesQuery.error, t('Group search failed'))
        : parsed.mode === 'dashboards' && dashboardsQuery.isError
          ? getErrorMessage(dashboardsQuery.error, t('Dashboard search failed'))
          : hostsQuery.isError
            ? getErrorMessage(hostsQuery.error, t('Host search failed'))
            : servicesQuery.isError
              ? getErrorMessage(servicesQuery.error, t('Service search failed'))
              : '';

  const persistRecent = (entry: PaletteEntry) => {
    const item = recentItemFromEntry(entry, show);
    if (!item) return;
    const next = recordRecentItem(model.recent, item);
    writeRecentItems(next, username);
    dispatch({ type: 'set_recent', recent: next });
  };

  const runAction = (actionId: PaletteActionId) => {
    onClose();
    switch (actionId) {
      case 'toggle_theme':
        shellActions?.onToggleTheme();
        break;
      case 'toggle_wall_mode':
        toggleWallMode();
        break;
      case 'switch_locale':
        void setLocale(locale === 'fr' ? 'en' : 'fr');
        break;
      case 'toggle_sidebar':
        shellActions?.onToggleSidebar();
        break;
      case 'show_shortcuts':
        shellActions?.onOpenShortcuts();
        break;
      case 'refresh_data':
        void invalidateAfterCommand(qc);
        break;
      default:
        assertNever(actionId, 'PaletteActionId');
    }
  };

  const activateEntry = (entry: PaletteEntry) => {
    if (entry.target.kind === 'action') {
      runAction(entry.target.actionId);
      return;
    }
    persistRecent(entry);
    onClose();
    void navigate(entry.target.to);
  };

  const inspectEntry = (entry: PaletteEntry) => {
    if (!entry.inspectTarget) {
      activateEntry(entry);
      return;
    }
    persistRecent(entry);
    onClose();
    inspect(entry.inspectTarget);
  };

  const handleKeyDown = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      dispatch({ type: 'move_next', keys: flatKeys });
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      dispatch({ type: 'move_prev', keys: flatKeys });
    } else if (e.key === 'Enter') {
      if (!termSettled && (parsed.mode === 'problems' || (parsed.mode === 'all' && parsed.term.length > 0))) {
        e.preventDefault();
        return;
      }
      const selected = activeIndex >= 0 ? flatResults[activeIndex] : undefined;
      if (!selected) return;
      e.preventDefault();
      if (e.shiftKey && selected.inspectTarget) {
        inspectEntry(selected);
      } else {
        activateEntry(selected);
      }
    }
  };

  const applyPrefix = (hint: PrefixHint) => {
    const next = parsed.mode === hint.mode ? parsed.term : `${hint.prefix}${parsed.term}`;
    dispatch({ type: 'set_query', query: next });
    inputRef.current?.focus();
  };

  const retryFailed = () => {
    if (parsed.mode === 'problems' && problemsQuery.isError) void problemsQuery.refetch();
    if (parsed.mode === 'groups' && filterValuesQuery.isError) void filterValuesQuery.refetch();
    if (parsed.mode === 'dashboards' && dashboardsQuery.isError) void dashboardsQuery.refetch();
    if (parsed.mode === 'all') {
      if (hostsQuery.isError) void hostsQuery.refetch();
      if (servicesQuery.isError) void servicesQuery.refetch();
    }
  };

  let runningIndex = 0;

  return (
    <ModalDialog
      open={open}
      onClose={onClose}
      ariaLabel={t('Global quick search')}
      maxWidthClass="max-w-xl"
      align="top"
      panelClassName="overflow-hidden p-0"
    >
      <div className="flex items-center gap-2.5 border-b border-slate-200 px-4 py-3 dark:border-slate-800">
        <Search className="h-4 w-4 shrink-0 text-slate-400" aria-hidden="true" />
        <input
          ref={inputRef}
          type="text"
          value={model.query}
          onChange={(e) => dispatch({ type: 'set_query', query: e.target.value })}
          onKeyDown={handleKeyDown}
          role="combobox"
          aria-expanded={flatResults.length > 0}
          aria-controls={listId}
          aria-autocomplete="list"
          aria-activedescendant={
            activeIndex >= 0 && flatResults[activeIndex] ? `${listId}-${activeIndex}` : undefined
          }
          aria-label={t('Search pages, hosts, and services')}
          placeholder={t('Jump to page, host, service, or type >, !, g:, d:…')}
          className="flex-1 bg-transparent text-sm text-slate-900 placeholder:text-slate-400 focus:outline-none dark:text-slate-100"
        />
        {isSearching && (
          <span className="font-mono text-[10px] text-sky-700 dark:text-sky-400">
            {t('Searching…')}
          </span>
        )}
        <button
          type="button"
          onClick={onClose}
          aria-label={t('Close global search')}
          className="rounded-lg p-1 text-slate-600 hover:bg-slate-100 dark:text-slate-400 dark:hover:bg-slate-800"
        >
          <X className="h-4 w-4" aria-hidden="true" />
        </button>
      </div>

      <div className="flex flex-wrap items-center gap-1.5 border-b border-slate-200/80 bg-slate-50/70 px-4 py-1.5 dark:border-slate-800/80 dark:bg-slate-950/40">
        {PREFIX_HINTS.map((hint) => {
          const active = parsed.mode === hint.mode;
          return (
            <button
              key={hint.mode}
              type="button"
              aria-pressed={active}
              onClick={() => applyPrefix(hint)}
              className={`inline-flex items-center gap-1 rounded-md border px-2 py-0.5 text-[11px] transition-colors ${
                active
                  ? 'border-sky-500/50 bg-sky-500/15 font-semibold text-sky-800 dark:text-sky-300'
                  : 'border-slate-200 bg-white text-slate-600 hover:bg-slate-100 dark:border-slate-800 dark:bg-slate-900 dark:text-slate-400 dark:hover:bg-slate-800'
              }`}
            >
              <kbd className="font-mono text-[10px] font-bold">{hint.prefix}</kbd>
              <span>{t(hint.label)}</span>
            </button>
          );
        })}
      </div>

      {searchHasError && (
        <div
          role="alert"
          className="flex items-center justify-between gap-2 border-b border-rose-500/35 bg-rose-500/10 px-4 py-2 text-xs text-rose-800 dark:text-rose-300"
        >
          <span className="inline-flex min-w-0 items-center gap-1.5 truncate">
            <AlertOctagon className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
            {t('Live object search failed: {error}', { error: searchErrorMsg })}
          </span>
          <button
            type="button"
            onClick={retryFailed}
            className="inline-flex shrink-0 items-center gap-1 rounded border border-rose-500/40 px-2 py-0.5 text-[11px] font-semibold hover:bg-rose-500/20"
          >
            <RefreshCw className="h-3 w-3" aria-hidden="true" />{' '}
            {t('Retry')}
          </button>
        </div>
      )}

      <div
        ref={listRef}
        id={listId}
        role="listbox"
        aria-label={t('Quick search results')}
        className="max-h-96 overflow-y-auto"
      >
        {flatResults.length === 0 ? (
          <div className="px-4 py-8 text-center text-xs text-slate-600 dark:text-slate-400">
            {isSearching
              ? t('Searching…')
              : parsed.mode === 'problems'
                ? t('No unhandled root problems match.')
                : parsed.term.length > 0
                  ? t('No pages, hosts, or services matching "{query}".', { query: parsed.term })
                  : t('Type to search pages, hosts, and services.')}
          </div>
        ) : (
          sections.map((section) => (
            <div key={section.id} role="group" aria-labelledby={`${listId}-sec-${section.id}`}>
              <div
                id={`${listId}-sec-${section.id}`}
                className="sticky top-0 z-10 border-y border-slate-100 bg-slate-50/95 px-4 py-1 text-[10px] font-semibold uppercase tracking-wider text-slate-500 backdrop-blur-xs dark:border-slate-800/80 dark:bg-slate-900/95 dark:text-slate-400"
              >
                {t(section.label)}
              </div>
              <div className="divide-y divide-slate-100 dark:divide-slate-800/70">
                {section.items.map((entry) => {
                  const flatIdx = runningIndex;
                  runningIndex += 1;
                  const selected = flatIdx === activeIndex;
                  const titleText = show(entry.title);
                  const subtitleText = entry.subtitle !== undefined ? show(entry.subtitle) : '';
                  return (
                    <div
                      key={entry.key}
                      id={`${listId}-${flatIdx}`}
                      role="option"
                      aria-selected={selected}
                      onMouseMove={(e) => {
                        const prev = lastPointerRef.current;
                        if (prev && prev.x === e.clientX && prev.y === e.clientY) return;
                        lastPointerRef.current = { x: e.clientX, y: e.clientY };
                        dispatch({
                          type: 'hover_index',
                          index: flatIdx,
                          keys: flatKeys,
                        });
                      }}
                      className={`flex items-center gap-1 pr-2 text-xs transition-colors ${
                        selected
                          ? 'bg-sky-500/15 text-sky-800 dark:text-sky-300'
                          : 'text-slate-700 hover:bg-slate-50 dark:text-slate-200 dark:hover:bg-slate-800/60'
                      }`}
                    >
                      <button
                        type="button"
                        tabIndex={-1}
                        onClick={() => activateEntry(entry)}
                        className="flex min-w-0 flex-1 items-center justify-between gap-3 py-2.5 pl-4 pr-2 text-left"
                      >
                        <div className="flex min-w-0 items-center gap-2.5">
                          <EntryIcon entry={entry} />
                          <div className="min-w-0">
                            <div className="truncate font-mono font-semibold">
                              <HighlightedText text={titleText} term={parsed.term} />
                            </div>
                            {subtitleText && (
                              <div className="truncate text-[11px] text-slate-600 dark:text-slate-400">
                                <HighlightedText text={subtitleText} term={parsed.term} />
                              </div>
                            )}
                          </div>
                        </div>

                        <div className="flex shrink-0 items-center gap-2">
                          {entry.state && <StateBadge state={entry.state} />}
                          <span className="rounded bg-slate-200/80 px-1.5 py-0.5 font-mono text-[10px] uppercase text-slate-600 dark:bg-slate-800 dark:text-slate-400">
                            {t(PALETTE_KIND_LABELS[entry.kind])}
                          </span>
                          <ArrowRight className="h-3.5 w-3.5 text-slate-400" aria-hidden="true" />
                        </div>
                      </button>

                      {entry.inspectTarget && (
                        <button
                          type="button"
                          tabIndex={-1}
                          onClick={(e) => {
                            e.stopPropagation();
                            inspectEntry(entry);
                          }}
                          aria-label={t('Inspect {name}', { name: titleText })}
                          title={t('Open in details panel (Shift+Enter)')}
                          className="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-md text-slate-500 hover:bg-sky-500/20 hover:text-sky-700 dark:text-slate-400 dark:hover:text-sky-300"
                        >
                          <PanelRightOpen className="h-3.5 w-3.5" aria-hidden="true" />
                        </button>
                      )}
                    </div>
                  );
                })}
              </div>
            </div>
          ))
        )}
      </div>

      <div className="flex flex-wrap items-center justify-between gap-2 border-t border-slate-200 bg-slate-50 px-4 py-2 text-[11px] text-slate-600 dark:border-slate-800 dark:bg-slate-950/60 dark:text-slate-400">
        <span>{t('↑↓ navigate · Enter open · Shift+Enter inspect · Esc close')}</span>
        <span className="font-mono">Ctrl+K / /</span>
      </div>
    </ModalDialog>
  );
};
