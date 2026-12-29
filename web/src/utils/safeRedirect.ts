// SPDX-License-Identifier: AGPL-3.0-or-later

/**
 * Validates that a redirect URL (e.g. OIDC login URL) uses a safe same-origin
 * relative path (blocking protocol-relative `//` and backslash `/\`) or http(s).
 */
export function isSafeRedirectUrl(raw: string): boolean {
  const trimmed = raw.trim();
  if (!trimmed) return false;
  if (trimmed.startsWith('/')) {
    return !trimmed.startsWith('//') && !trimmed.startsWith('/\\') && !trimmed.includes('\\');
  }
  try {
    const parsed = new URL(trimmed);
    return parsed.protocol === 'http:' || parsed.protocol === 'https:';
  } catch {
    return false;
  }
}

/**
 * Sanitizes a React Router `location.state.from` return path to a safe relative route.
 * Rejects protocol-relative URLs, backslash bypasses, and `/login` redirect loops.
 */
export function sanitizeRedirectFrom(state: unknown): string {
  if (typeof state !== 'object' || state === null || !('from' in state)) return '/';
  const raw = (state as { from?: unknown }).from;
  if (typeof raw !== 'string') return '/';
  if (!raw.startsWith('/') || raw.startsWith('//') || raw.startsWith('/\\') || raw.includes('\\')) {
    return '/';
  }
  if (raw === '/login' || raw.startsWith('/login?') || raw.startsWith('/login/')) return '/';
  return raw;
}
