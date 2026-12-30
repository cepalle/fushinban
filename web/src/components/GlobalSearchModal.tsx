// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useMemo, useRef, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import { Activity, ArrowRight, Compass, Search, Server, X } from 'lucide-react';
import { api } from '../api/client';
import { hostStateName, serviceStateName } from '../api/types';
import { useDebouncedValue } from '../hooks/useDebouncedValue';
import { useFocusTrap } from '../hooks/useFocusTrap';
import { StateBadge } from './StateBadge';

export interface SearchNavItem {
  to: string;
  label: string;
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

export const GlobalSearchModal: React.FC<Props> = ({ open, onClose, navItems }) => {
  const navigate = useNavigate();
  const dialogRef = useRef<HTMLDivElement | null>(null);
  const inputRef = useRef<HTMLInputElement | null>(null);
  const [query, setQuery] = useState('');
  const [activeIndex, setActiveIndex] = useState(0);
  const debouncedQuery = useDebouncedValue(query.trim(), 200);

  useFocusTrap(dialogRef, open, onClose);

  useEffect(() => {
    if (open) {
      setQuery('');
      setActiveIndex(0);
      window.setTimeout(() => inputRef.current?.focus(), 0);
    }
  }, [open]);

  const hostsQuery = useQuery({
    queryKey: ['global-search-hosts', debouncedQuery],
    queryFn: () => api.hostsPage({ q: debouncedQuery, limit: 8 }),
    enabled: open && debouncedQuery.length > 0,
    staleTime: 5_000,
  });

  const servicesQuery = useQuery({
    queryKey: ['global-search-services', debouncedQuery],
    queryFn: () => api.servicesPage({ q: debouncedQuery, limit: 8 }),
    enabled: open && debouncedQuery.length > 0,
    staleTime: 5_000,
  });

  const results = useMemo<SearchResultEntry[]>(() => {
    const q = query.trim().toLowerCase();
    const out: SearchResultEntry[] = [];

    for (const item of navItems) {
      if (!q || item.label.toLowerCase().includes(q) || item.to.toLowerCase().includes(q)) {
        out.push({
          key: `page:${item.to}`,
          to: item.to,
          kind: 'page',
          title: item.label,
          subtitle: item.to,
        });
      }
    }

    if (debouncedQuery.length > 0) {
      for (const h of hostsQuery.data?.items ?? []) {
        out.push({
          key: `host:${h.name}`,
          to: `/hosts/${encodeURIComponent(h.name)}`,
          kind: 'host',
          title: h.name,
          subtitle: h.address || h.realm,
          state: hostStateName(h.state),
        });
      }
      for (const s of servicesQuery.data?.items ?? []) {
        out.push({
          key: `service:${s.host_name}/${s.description}`,
          to: `/services/${encodeURIComponent(s.host_name)}/${encodeURIComponent(s.description)}`,
          kind: 'service',
          title: `${s.host_name} / ${s.description}`,
          subtitle: s.realm || s.output,
          state: serviceStateName(s.state),
        });
      }
    }

    return out;
  }, [query, navItems, debouncedQuery, hostsQuery.data?.items, servicesQuery.data?.items]);

  useEffect(() => {
    setActiveIndex(0);
  }, [query, results.length]);

  if (!open) return null;

  const isSearching =
    debouncedQuery.length > 0 && (hostsQuery.isFetching || servicesQuery.isFetching);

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
    <div
      role="dialog"
      aria-modal="true"
      aria-label="Global quick search"
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
      className="fixed inset-0 z-50 flex items-start justify-center bg-black/60 p-4 pt-16 sm:pt-24 backdrop-blur-xs"
    >
      <div
        ref={dialogRef}
        className="w-full max-w-xl overflow-hidden rounded-2xl border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 shadow-2xl"
      >
        <div className="flex items-center gap-2.5 border-b border-slate-200 dark:border-slate-800 px-4 py-3">
          <Search className="h-4 w-4 shrink-0 text-slate-400" aria-hidden="true" />
          <input
            ref={inputRef}
            type="text"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={handleKeyDown}
            aria-label="Search pages, hosts, and services"
            placeholder="Jump to page, host, or service…"
            className="flex-1 bg-transparent text-sm text-slate-900 dark:text-slate-100 placeholder:text-slate-400 focus:outline-none"
          />
          {isSearching && (
            <span className="font-mono text-[10px] text-sky-500">Searching…</span>
          )}
          <button
            type="button"
            onClick={onClose}
            aria-label="Close global search"
            className="rounded-lg p-1 text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            <X className="h-4 w-4" aria-hidden="true" />
          </button>
        </div>

        <ul
          role="listbox"
          aria-label="Quick search results"
          className="max-h-96 overflow-y-auto divide-y divide-slate-100 dark:divide-slate-800/70"
        >
          {results.length === 0 ? (
            <li className="px-4 py-8 text-center text-xs text-slate-500">
              {debouncedQuery.length > 0 && !isSearching
                ? `No pages, hosts, or services matching "${debouncedQuery}".`
                : 'Type to search pages, hosts, and services.'}
            </li>
          ) : (
            results.map((entry, idx) => {
              const selected = idx === activeIndex;
              return (
                <li key={entry.key} role="option" aria-selected={selected}>
                  <button
                    type="button"
                    onMouseEnter={() => setActiveIndex(idx)}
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
                          <div className="truncate text-[11px] text-slate-500 dark:text-slate-400">
                            {entry.subtitle}
                          </div>
                        )}
                      </div>
                    </div>

                    <div className="flex items-center gap-2 shrink-0">
                      {entry.state && <StateBadge state={entry.state} />}
                      <span className="rounded bg-slate-200/80 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px] uppercase text-slate-500 dark:text-slate-400">
                        {entry.kind}
                      </span>
                      <ArrowRight className="h-3.5 w-3.5 text-slate-400" aria-hidden="true" />
                    </div>
                  </button>
                </li>
              );
            })
          )}
        </ul>

        <div className="flex items-center justify-between border-t border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/60 px-4 py-2 text-[11px] text-slate-500">
          <span>↑↓ navigate · Enter open · Esc close</span>
          <span className="font-mono">Ctrl+K / /</span>
        </div>
      </div>
    </div>
  );
};
