// SPDX-License-Identifier: AGPL-3.0-or-later

const OIDC_RETURN_TO_STORAGE_KEY = 'fushinban_oidc_return_to';

/**
 * Validates that a redirect URL (e.g. OIDC login URL) uses a safe same-origin
 * relative path (blocking protocol-relative `//` and backslash `/\`) or HTTPS.
 * Plain `http:` external URLs are rejected.
 */
export function isSafeRedirectUrl(raw: string): boolean {
  const trimmed = raw.trim();
  if (!trimmed) return false;
  if (trimmed.startsWith('/')) {
    return !trimmed.startsWith('//') && !trimmed.startsWith('/\\') && !trimmed.includes('\\');
  }
  try {
    const parsed = new URL(trimmed);
    return parsed.protocol === 'https:';
  } catch {
    return false;
  }
}

/**
 * Sanitizes an arbitrary return-to value into a safe relative application route.
 * Rejects external URLs, protocol-relative URLs, backslash bypasses, control chars,
 * `/login` loops, and `/api` routes (matching backend `sanitizeOIDCReturnTo`).
 */
export function sanitizeReturnToPath(raw: unknown): string {
  if (typeof raw !== 'string') return '/';
  const trimmed = raw.trim();
  if (
    !trimmed.startsWith('/') ||
    trimmed.startsWith('//') ||
    trimmed.startsWith('/\\') ||
    trimmed.includes('\\')
  ) {
    return '/';
  }
  for (let i = 0; i < trimmed.length; i++) {
    const code = trimmed.charCodeAt(i);
    if (code < 0x20 || code === 0x7f) {
      return '/';
    }
  }
  if (
    trimmed === '/login' ||
    trimmed.startsWith('/login?') ||
    trimmed.startsWith('/login/') ||
    trimmed === '/api' ||
    trimmed.startsWith('/api?') ||
    trimmed.startsWith('/api/')
  ) {
    return '/';
  }
  return trimmed;
}

/**
 * Sanitizes a React Router `location.state.from` return path to a safe relative route.
 * Rejects protocol-relative URLs, backslash bypasses, and `/login` redirect loops.
 */
export function sanitizeRedirectFrom(state: unknown): string {
  if (typeof state !== 'object' || state === null || !('from' in state)) return '/';
  return sanitizeReturnToPath(state.from);
}

/**
 * Appends a safe relative `returnTo` query parameter to an OIDC login URL when non-root.
 */
export function buildOidcLoginUrl(baseUrl: string, returnTo: string): string {
  const safeTarget = sanitizeReturnToPath(returnTo);
  if (safeTarget === '/') return baseUrl;
  const sep = baseUrl.includes('?') ? '&' : '?';
  return `${baseUrl}${sep}returnTo=${encodeURIComponent(safeTarget)}`;
}

/**
 * Persists a sanitized post-OIDC return path in same-origin sessionStorage so a
 * callback redirecting to `/` can restore the user's original deep link.
 */
export function saveOidcReturnTo(path: string): void {
  const safe = sanitizeReturnToPath(path);
  try {
    if (safe === '/') {
      window.sessionStorage.removeItem(OIDC_RETURN_TO_STORAGE_KEY);
    } else {
      window.sessionStorage.setItem(OIDC_RETURN_TO_STORAGE_KEY, safe);
    }
  } catch {
    // ignore restricted storage environments
  }
}

/**
 * Reads and clears any pending post-OIDC return path from sessionStorage.
 */
export function consumeOidcReturnTo(): string | null {
  try {
    const raw = window.sessionStorage.getItem(OIDC_RETURN_TO_STORAGE_KEY);
    if (!raw) return null;
    window.sessionStorage.removeItem(OIDC_RETURN_TO_STORAGE_KEY);
    const safe = sanitizeReturnToPath(raw);
    return safe === '/' ? null : safe;
  } catch {
    return null;
  }
}

export function clearOidcReturnTo(): void {
  try {
    window.sessionStorage.removeItem(OIDC_RETURN_TO_STORAGE_KEY);
  } catch {
    // ignore restricted storage environments
  }
}
