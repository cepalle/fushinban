// SPDX-License-Identifier: AGPL-3.0-or-later

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { assertNever } from '../utils/assertNever';

export interface StringFilterField {
  readonly kind: 'string';
  readonly defaultValue?: string;
  readonly param?: string;
  /** Optional fallback query param keys checked when primary `param` is absent. */
  readonly aliases?: readonly string[];
  /** Trim leading/trailing whitespace when serializing to the URL (defaults to true). */
  readonly trim?: boolean;
}

export interface BooleanFilterField {
  readonly kind: 'boolean';
  readonly defaultValue?: boolean;
  readonly param?: string;
}

export interface EnumFilterField<T extends string = string> {
  readonly kind: 'enum';
  readonly values: readonly T[];
  readonly defaultValue: T;
  readonly param?: string;
}

export interface NumberFilterField {
  readonly kind: 'number';
  readonly defaultValue: number;
  readonly param?: string;
  readonly min?: number;
  readonly max?: number;
}

export type UrlFilterField =
  | StringFilterField
  | BooleanFilterField
  | EnumFilterField
  | NumberFilterField;

export type UrlFilterSchema = Readonly<Record<string, UrlFilterField>>;

export type UrlFilterValues<S extends UrlFilterSchema> = {
  [K in keyof S]: S[K] extends StringFilterField
    ? string
    : S[K] extends BooleanFilterField
      ? boolean
      : S[K] extends EnumFilterField<infer T>
        ? T
        : S[K] extends NumberFilterField
          ? number
          : never;
};

/**
 * Pure URL decoder: parses typed filter values from URLSearchParams according to `schema`.
 */
export function parseUrlFilters<S extends UrlFilterSchema>(
  searchParams: URLSearchParams,
  schema: S,
): UrlFilterValues<S> {
  const result: Record<string, string | boolean | number> = {};

  for (const [key, field] of Object.entries(schema)) {
    const paramName = field.param ?? key;
    switch (field.kind) {
      case 'string': {
        let raw = searchParams.get(paramName);
        if (raw === null && field.aliases !== undefined) {
          for (const alias of field.aliases) {
            const candidate = searchParams.get(alias);
            if (candidate !== null) {
              raw = candidate;
              break;
            }
          }
        }
        result[key] = raw ?? field.defaultValue ?? '';
        break;
      }

      case 'boolean': {
        const raw = searchParams.get(paramName);
        if (raw === 'true' || raw === '1') {
          result[key] = true;
        } else if (raw === 'false' || raw === '0') {
          result[key] = false;
        } else {
          result[key] = field.defaultValue ?? false;
        }
        break;
      }

      case 'enum': {
        const raw = searchParams.get(paramName);
        result[key] = raw !== null && field.values.includes(raw) ? raw : field.defaultValue;
        break;
      }

      case 'number': {
        const raw = searchParams.get(paramName);
        const parsed = raw !== null && raw.trim() !== '' ? Number(raw) : Number.NaN;
        if (!Number.isFinite(parsed)) {
          result[key] = field.defaultValue;
        } else {
          let clamped = parsed;
          if (field.min !== undefined && clamped < field.min) clamped = field.min;
          if (field.max !== undefined && clamped > field.max) clamped = field.max;
          result[key] = clamped;
        }
        break;
      }

      default:
        assertNever(field, 'parseUrlFilters');
    }
  }

  return result as UrlFilterValues<S>;
}

/**
 * Pure URL encoder: writes non-default filter values to URLSearchParams while optionally
 * preserving query parameters not declared in `schema`.
 */
export function serializeUrlFilters<S extends UrlFilterSchema>(
  values: UrlFilterValues<S>,
  schema: S,
  baseParams?: URLSearchParams,
): URLSearchParams {
  const next = new URLSearchParams(baseParams);
  const record = values as Record<string, unknown>;

  for (const [key, field] of Object.entries(schema)) {
    const paramName = field.param ?? key;
    next.delete(paramName);
    if (field.kind === 'string' && field.aliases !== undefined) {
      for (const alias of field.aliases) {
        next.delete(alias);
      }
    }

    const rawValue = record[key];
    switch (field.kind) {
      case 'string': {
        const def = field.defaultValue ?? '';
        const str = typeof rawValue === 'string' ? rawValue : def;
        const normalized = field.trim === false ? str : str.trim();
        if (normalized !== def) {
          next.set(paramName, normalized);
        }
        break;
      }

      case 'boolean': {
        const def = field.defaultValue ?? false;
        const bool = typeof rawValue === 'boolean' ? rawValue : def;
        if (bool !== def) {
          next.set(paramName, bool ? 'true' : 'false');
        }
        break;
      }

      case 'enum': {
        const str = typeof rawValue === 'string' ? rawValue : field.defaultValue;
        if (str !== field.defaultValue && field.values.includes(str)) {
          next.set(paramName, str);
        }
        break;
      }

      case 'number': {
        const num = typeof rawValue === 'number' ? rawValue : field.defaultValue;
        if (Number.isFinite(num)) {
          let clamped = num;
          if (field.min !== undefined && clamped < field.min) clamped = field.min;
          if (field.max !== undefined && clamped > field.max) clamped = field.max;
          if (clamped !== field.defaultValue) {
            next.set(paramName, String(clamped));
          }
        }
        break;
      }

      default:
        assertNever(field, 'serializeUrlFilters');
    }
  }

  return next;
}

export function getDefaultUrlFilters<S extends UrlFilterSchema>(schema: S): UrlFilterValues<S> {
  return parseUrlFilters(new URLSearchParams(), schema);
}

export interface UseUrlSyncedFiltersOptions {
  /** Whether URL updates replace the current history entry (default: true). */
  readonly replace?: boolean;
  /** Preserve query params not declared in `schema` when updating the URL (default: true). */
  readonly preserveUnmanagedParams?: boolean;
}

export interface UseUrlSyncedFiltersResult<S extends UrlFilterSchema> {
  readonly filters: UrlFilterValues<S>;
  readonly setFilter: <K extends keyof S>(
    key: K,
    value: UrlFilterValues<S>[K],
    opts?: { readonly replace?: boolean },
  ) => void;
  readonly setFilters: (
    patch:
      | Partial<UrlFilterValues<S>>
      | ((prev: UrlFilterValues<S>) => UrlFilterValues<S>),
    opts?: { readonly replace?: boolean },
  ) => void;
  readonly resetFilters: (opts?: { readonly replace?: boolean }) => void;
}

interface SyncedFilterState<S extends UrlFilterSchema> {
  /** The URL query string this local state corresponds to. */
  readonly syncedSearch: string;
  /**
   * The committed router search string before an in-flight `setSearchParams` call finishes;
   * cleared to `syncedSearch` as soon as the router commits the target URL.
   */
  readonly fromSearch: string;
  readonly values: UrlFilterValues<S>;
}

/**
 * Two-way URL-synchronized filter hook backed by pure `parseUrlFilters` / `serializeUrlFilters`.
 * - External URL changes (browser Back/Forward or `<Link>`) update returned `filters` immediately
 *   without ever writing back to the URL.
 * - `searchParams` is ONLY updated when a caller explicitly invokes `setFilter`, `setFilters`, or
 *   `resetFilters` (never on mount or navigation).
 */
export function useUrlSyncedFilters<S extends UrlFilterSchema>(
  schema: S,
  options?: UseUrlSyncedFiltersOptions,
): UseUrlSyncedFiltersResult<S> {
  const defaultReplace = options?.replace ?? true;
  const preserveUnmanaged = options?.preserveUnmanagedParams ?? true;
  const [searchParams, setSearchParams] = useSearchParams();
  const searchKey = searchParams.toString();

  const parsedFromUrl = useMemo(
    () => parseUrlFilters(new URLSearchParams(searchKey), schema),
    [searchKey, schema],
  );

  const [localState, setLocalState] = useState<SyncedFilterState<S>>(() => ({
    syncedSearch: searchKey,
    fromSearch: searchKey,
    values: parsedFromUrl,
  }));

  const isLocalCurrent =
    localState.syncedSearch === searchKey || localState.fromSearch === searchKey;

  // Derive active values synchronously when URL changes externally (zero stale frame, zero render-time setState).
  const filters = isLocalCurrent ? localState.values : parsedFromUrl;

  const committedSearchRef = useRef<string>(searchKey);
  const latestStateRef = useRef<SyncedFilterState<S>>({
    syncedSearch: searchKey,
    fromSearch: searchKey,
    values: filters,
  });
  const latestSearchParamsRef = useRef<URLSearchParams>(new URLSearchParams(searchKey));

  // Keep local state & refs aligned with external URL changes (never calls setSearchParams).
  useEffect(() => {
    committedSearchRef.current = searchKey;
    if (localState.syncedSearch === searchKey) {
      latestSearchParamsRef.current = new URLSearchParams(searchKey);
      if (localState.fromSearch !== searchKey) {
        const settled: SyncedFilterState<S> = {
          syncedSearch: searchKey,
          fromSearch: searchKey,
          values: localState.values,
        };
        latestStateRef.current = settled;
        setLocalState(settled);
      } else {
        latestStateRef.current = localState;
      }
      return;
    }

    if (localState.fromSearch === searchKey) {
      // Our own setSearchParams navigation is still in flight; preserve local draft state.
      return;
    }

    // External URL change (browser Back/Forward or <Link>): adopt parsed URL values cleanly.
    latestSearchParamsRef.current = new URLSearchParams(searchKey);
    const synced: SyncedFilterState<S> = {
      syncedSearch: searchKey,
      fromSearch: searchKey,
      values: parsedFromUrl,
    };
    latestStateRef.current = synced;
    setLocalState(synced);
  }, [searchKey, localState, parsedFromUrl]);

  const applyUpdate = useCallback(
    (
      computeNext: (prev: UrlFilterValues<S>) => UrlFilterValues<S>,
      opts?: { readonly replace?: boolean },
    ) => {
      const baseParams = latestSearchParamsRef.current;
      const baseSearch = baseParams.toString();
      const baseValues =
        latestStateRef.current.syncedSearch === baseSearch
          ? latestStateRef.current.values
          : parseUrlFilters(baseParams, schema);

      const nextValues = computeNext(baseValues);
      const nextParams = serializeUrlFilters(
        nextValues,
        schema,
        preserveUnmanaged ? baseParams : undefined,
      );
      const nextSearch = nextParams.toString();

      latestSearchParamsRef.current = nextParams;
      const nextState: SyncedFilterState<S> = {
        syncedSearch: nextSearch,
        fromSearch: committedSearchRef.current,
        values: nextValues,
      };
      latestStateRef.current = nextState;
      setLocalState(nextState);

      if (nextSearch !== baseSearch) {
        setSearchParams(nextParams, { replace: opts?.replace ?? defaultReplace });
      }
    },
    [defaultReplace, preserveUnmanaged, schema, setSearchParams],
  );

  const setFilters = useCallback<UseUrlSyncedFiltersResult<S>['setFilters']>(
    (patch, opts) => {
      applyUpdate(
        (prev) => (typeof patch === 'function' ? patch(prev) : { ...prev, ...patch }),
        opts,
      );
    },
    [applyUpdate],
  );

  const setFilter = useCallback<UseUrlSyncedFiltersResult<S>['setFilter']>(
    (key, value, opts) => {
      applyUpdate((prev) => ({ ...prev, [key]: value }), opts);
    },
    [applyUpdate],
  );

  const resetFilters = useCallback<UseUrlSyncedFiltersResult<S>['resetFilters']>(
    (opts) => {
      applyUpdate(() => getDefaultUrlFilters(schema), opts);
    },
    [applyUpdate, schema],
  );

  return { filters, setFilter, setFilters, resetFilters };
}
