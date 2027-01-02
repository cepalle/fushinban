// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useId, useRef, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import { Activity, AlertOctagon, ArrowRight, Compass, RefreshCw, Search, Server, X } from 'lucide-react';
import { api, getErrorMessage } from '../api/client';
import { queryKeys } from '../api/queryKeys';
import {
  hostStateName,
  serviceStateName,
  type HostStatus,
  type ServiceStatus,
} from '../api/types';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { ModalDialog } from './ModalDialog';
import { StateBadge } from './StateBadge';
import { type Message, msg, t } from '../i18n/i18n';

const SEARCH_KIND_LABELS: Readonly<Record<SearchResultEntry['kind'], Message>> = {
  page: msg('page'),
  host: msg('host'),
  service: msg('service'),
};

export interface SearchNavItem {
  to: string;
  label: Message;
}

interface SearchResultEntry {
  key: string;
  to: string;
  kind: 'page' | 'host' | 'service';
  title: string;
  subtitle?: string;
  state?: string;
}

interface Props {
  open: boolean;
  onClose: () => void;
  navItems: readonly SearchNavItem[];
}

function searchEntries(
  query: string,
  navItems: readonly SearchNavItem[],
  hosts: readonly HostStatus[],
  services: readonly ServiceStatus[],
): SearchResultEntry[] {
  const q = query.trim().toLowerCase();
  return [
    ...navItems
      .map((item) => ({
        key: `page:${item.to}`,
        to: item.to,
        kind: 'page' as const,
        title: t(item.label),
        subtitle: item.to,
      }))
      .filter(({ title, to }) => title.toLowerCase().includes(q) || to.toLowerCase().includes(q)),
    ...hosts.map((h) => ({
      key: `host:${h.name}`,
      to: `/hosts/${encodeURIComponent(h.name)}`,
      kind: 'host' as const,
      title: h.name,
      subtitle: h.address || h.realm,
      state: hostStateName(h.state),
    })),
    ...services.map((s) => ({
      key: `service:${s.host_name}/${s.description}`,
      to: `/services/${encodeURIComponent(s.host_name)}/${encodeURIComponent(s.description)}`,
      kind: 'service' as const,
      title: `${s.host_name} / ${s.description}`,
      subtitle: s.realm || s.output,
      state: serviceStateName(s.state),
    })),
  ];
}

export const GlobalSearchModal: React.FC<Props> = ({ open, onClose, navItems }) => {
  const navigate = useNavigate();
  const inputRef = useRef<HTMLInputElement | null>(null);
  const listRef = useRef<HTMLUListElement | null>(null);
  const lastPointerRef = useRef<{ x: number; y: number } | null>(null);
  const listId = useId();
  const [query, setQuery] = useState('');
  const [activeIndex, setActiveIndex] = useState(0);
  const debouncedQuery = useDebouncedValue(query.trim(), 200);

  useEffect(() => {
    if (!open) return;
    setQuery('');
    setActiveIndex(0);
    const timer = window.setTimeout(() => inputRef.current?.focus(), 0);
    return () => {
      window.clearTimeout(timer);
    };
  }, [open]);

  const hostsQuery = useQuery({
    queryKey: [...queryKeys.globalSearchHosts, debouncedQuery],
    queryFn: () => api.hostsPage({ q: debouncedQuery, limit: 8 }),
    enabled: open && debouncedQuery.length > 0,
    staleTime: 5_000,
  });

  const servicesQuery = useQuery({
    queryKey: [...queryKeys.globalSearchServices, debouncedQuery],
    queryFn: () => api.servicesPage({ q: debouncedQuery, limit: 8 }),
    enabled: open && debouncedQuery.length > 0,
    staleTime: 5_000,
  });

  const results = searchEntries(
    query,
    navItems,
    debouncedQuery.length > 0 ? (hostsQuery.data?.items ?? []) : [],
    debouncedQuery.length > 0 ? (servicesQuery.data?.items ?? []) : [],
  );

  useEffect(() => {
    setActiveIndex(0);
  }, [query, results.length]);

  useEffect(() => {
    listRef.current
      ?.querySelector('[role="option"][aria-selected="true"]')
      ?.scrollIntoView({ block: 'nearest' });
  }, [activeIndex]);

  const isSearching =
    debouncedQuery.length > 0 && (hostsQuery.isFetching || servicesQuery.isFetching);
  const searchHasError =
    debouncedQuery.length > 0 && (hostsQuery.isError || servicesQuery.isError);
  const searchErrorMsg = hostsQuery.isError
    ? getErrorMessage(hostsQuery.error, t('Host search failed'))
    : servicesQuery.isError
      ? getErrorMessage(servicesQuery.error, t('Service search failed'))
      : '';

  const goTo = (entry: SearchResultEntry) => {
    onClose();
    void navigate(entry.to);
  };

  const handleKeyDown = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      if (results.length > 0) {
        setActiveIndex((i) => (i + 1) % results.length);
      }
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      if (results.length > 0) {
        setActiveIndex((i) => (i - 1 + results.length) % results.length);
      }
    } else if (e.key === 'Enter') {
      const selected = results[activeIndex];
      if (selected) {
        e.preventDefault();
        goTo(selected);
      }
    }
  };

  return (
    <ModalDialog
      open={open}
      onClose={onClose}
      ariaLabel={t('Global quick search')}
      maxWidthClass="max-w-xl"
      align="top"
      panelClassName="overflow-hidden p-0"
    >
      <div className="flex items-center gap-2.5 border-b border-slate-200 dark:border-slate-800 px-4 py-3">
        <Search className="h-4 w-4 shrink-0 text-slate-400" aria-hidden="true" />
        <input
          ref={inputRef}
          type="text"
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          onKeyDown={handleKeyDown}
          role="combobox"
          aria-expanded={results.length > 0}
          aria-controls={listId}
          aria-autocomplete="list"
          aria-activedescendant={results[activeIndex] ? `${listId}-${activeIndex}` : undefined}
          aria-label={t('Search pages, hosts, and services')}
          placeholder={t('Jump to page, host, or service…')}
          className="flex-1 bg-transparent text-sm text-slate-900 dark:text-slate-100 placeholder:text-slate-400 focus:outline-none"
        />
        {isSearching && (
          <span className="font-mono text-[10px] text-sky-700 dark:text-sky-400">{t('Searching…')}</span>
        )}
        <button
          type="button"
          onClick={onClose}
          aria-label={t('Close global search')}
          className="rounded-lg p-1 text-slate-600 dark:text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800"
        >
          <X className="h-4 w-4" aria-hidden="true" />
        </button>
      </div>

      {searchHasError && (
        <div
          role="alert"
          className="flex items-center justify-between gap-2 border-b border-rose-500/35 bg-rose-500/10 px-4 py-2 text-xs text-rose-800 dark:text-rose-300"
        >
          <span className="inline-flex items-center gap-1.5 min-w-0 truncate">
            <AlertOctagon className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
            {t('Live object search failed: {error}', { error: searchErrorMsg })}
          </span>
          <button
            type="button"
            onClick={() => {
              if (hostsQuery.isError) void hostsQuery.refetch();
              if (servicesQuery.isError) void servicesQuery.refetch();
            }}
            className="inline-flex shrink-0 items-center gap-1 rounded border border-rose-500/40 px-2 py-0.5 text-[11px] font-semibold hover:bg-rose-500/20"
          >
            <RefreshCw className="h-3 w-3" aria-hidden="true" />{' '}{t('Retry')}
          </button>
        </div>
      )}

      <ul
        ref={listRef}
        id={listId}
        role="listbox"
        aria-label={t('Quick search results')}
        className="max-h-96 overflow-y-auto divide-y divide-slate-100 dark:divide-slate-800/70"
      >
        {results.length === 0 ? (
          <li className="px-4 py-8 text-center text-xs text-slate-600 dark:text-slate-400">
            {debouncedQuery.length > 0 && !isSearching
              ? t('No pages, hosts, or services matching "{query}".', { query: debouncedQuery })
              : t('Type to search pages, hosts, and services.')}
          </li>
        ) : (
          results.map((entry, idx) => {
            const selected = idx === activeIndex;
            return (
              <li
                key={entry.key}
                id={`${listId}-${idx}`}
                role="option"
                aria-selected={selected}
              >
                <button
                  type="button"
                  tabIndex={-1}
                  onMouseMove={(e) => {
                    const prev = lastPointerRef.current;
                    if (prev && prev.x === e.clientX && prev.y === e.clientY) return;
                    lastPointerRef.current = { x: e.clientX, y: e.clientY };
                    setActiveIndex(idx);
                  }}
                  onClick={() => goTo(entry)}
                  className={`flex w-full items-center justify-between gap-3 px-4 py-2.5 text-left text-xs transition-colors ${
                    selected
                      ? 'bg-sky-500/15 text-sky-700 dark:text-sky-300'
                      : 'text-slate-700 dark:text-slate-200 hover:bg-slate-50 dark:hover:bg-slate-800/60'
                  }`}
                >
                  <div className="flex items-center gap-2.5 min-w-0">
                    {entry.kind === 'page' && (
                      <Compass className="h-4 w-4 shrink-0 text-slate-400" aria-hidden="true" />
                    )}
                    {entry.kind === 'host' && (
                      <Server className="h-4 w-4 shrink-0 text-sky-500" aria-hidden="true" />
                    )}
                    {entry.kind === 'service' && (
                      <Activity className="h-4 w-4 shrink-0 text-emerald-500" aria-hidden="true" />
                    )}
                    <div className="min-w-0">
                      <div className="truncate font-mono font-semibold">{entry.title}</div>
                      {entry.subtitle && (
                        <div className="truncate text-[11px] text-slate-600 dark:text-slate-400">
                          {entry.subtitle}
                        </div>
                      )}
                    </div>
                  </div>

                  <div className="flex items-center gap-2 shrink-0">
                    {entry.state && <StateBadge state={entry.state} />}
                    <span className="rounded bg-slate-200/80 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px] uppercase text-slate-600 dark:text-slate-400">
                      {t(SEARCH_KIND_LABELS[entry.kind])}
                    </span>
                    <ArrowRight className="h-3.5 w-3.5 text-slate-400" aria-hidden="true" />
                  </div>
                </button>
              </li>
            );
          })
        )}
      </ul>

      <div className="flex items-center justify-between border-t border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/60 px-4 py-2 text-[11px] text-slate-600 dark:text-slate-400">
        <span>{t('↑↓ navigate · Enter open · Esc close')}</span>
        <span className="font-mono">Ctrl+K / /</span>
      </div>
    </ModalDialog>
  );
};
