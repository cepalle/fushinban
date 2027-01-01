// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it } from 'vitest';
import {
  buildOidcLoginUrl,
  clearOidcReturnTo,
  consumeOidcReturnTo,
  isSafeRedirectUrl,
  sanitizeRedirectFrom,
  sanitizeReturnToPath,
  saveOidcReturnTo,
} from './safeRedirect';

afterEach(() => {
  clearOidcReturnTo();
});

describe('safeRedirect utilities', () => {
  it('allows relative paths and https URLs while rejecting plain http and unsafe schemes', () => {
    expect(isSafeRedirectUrl('/api/v1/auth/oidc/login')).toBe(true);
    expect(isSafeRedirectUrl('/hosts/web-01?tab=metrics')).toBe(true);
    expect(isSafeRedirectUrl('https://idp.example.com/oauth2/authorize')).toBe(true);

    // Reject plain http external URLs
    expect(isSafeRedirectUrl('http://idp.example.com/oauth2/authorize')).toBe(false);
    expect(isSafeRedirectUrl('http://localhost:8080/login')).toBe(false);

    // Reject protocol-relative, backslash, empty, and active-content schemes
    expect(isSafeRedirectUrl('')).toBe(false);
    expect(isSafeRedirectUrl('   ')).toBe(false);
    expect(isSafeRedirectUrl('//evil.example.com/phish')).toBe(false);
    expect(isSafeRedirectUrl('/\\evil.example.com')).toBe(false);
    expect(isSafeRedirectUrl('/hosts\\evil')).toBe(false);
    expect(isSafeRedirectUrl('javascript:alert(1)')).toBe(false);
    expect(isSafeRedirectUrl('data:text/html,<script>alert(1)</script>')).toBe(false);
  });

  it('sanitizes returnTo paths and location.state.from cleanly', () => {
    expect(sanitizeReturnToPath('/hosts/web-01?tab=metrics')).toBe('/hosts/web-01?tab=metrics');
    expect(sanitizeReturnToPath('https://evil.example.com')).toBe('/');
    expect(sanitizeReturnToPath('//evil.example.com')).toBe('/');
    expect(sanitizeReturnToPath('/login')).toBe('/');
    expect(sanitizeReturnToPath('/login?error=foo')).toBe('/');
    expect(sanitizeReturnToPath('/api')).toBe('/');
    expect(sanitizeReturnToPath('/api/v1/hosts')).toBe('/');
    expect(sanitizeReturnToPath('/hosts\n/evil')).toBe('/');
    expect(sanitizeReturnToPath(null)).toBe('/');

    expect(sanitizeRedirectFrom({ from: '/services/web-01/HTTP' })).toBe('/services/web-01/HTTP');
    expect(sanitizeRedirectFrom({ from: '//evil.example.com' })).toBe('/');
    expect(sanitizeRedirectFrom(undefined)).toBe('/');
  });

  it('appends sanitized returnTo query param to OIDC login URL only when non-root', () => {
    expect(buildOidcLoginUrl('/api/v1/auth/oidc/login', '/')).toBe('/api/v1/auth/oidc/login');
    expect(buildOidcLoginUrl('/api/v1/auth/oidc/login', '/hosts/web-01?tab=metrics')).toBe(
      '/api/v1/auth/oidc/login?returnTo=%2Fhosts%2Fweb-01%3Ftab%3Dmetrics',
    );
    expect(buildOidcLoginUrl('/api/v1/auth/oidc/login?prompt=login', '/problems')).toBe(
      '/api/v1/auth/oidc/login?prompt=login&returnTo=%2Fproblems',
    );
    expect(buildOidcLoginUrl('/api/v1/auth/oidc/login', '//evil.example.com')).toBe(
      '/api/v1/auth/oidc/login',
    );
  });

  it('persists and consumes sanitized post-OIDC returnTo via sessionStorage', () => {
    saveOidcReturnTo('/hosts/web-01?tab=metrics');
    expect(consumeOidcReturnTo()).toBe('/hosts/web-01?tab=metrics');
    // Second consume returns null
    expect(consumeOidcReturnTo()).toBeNull();

    saveOidcReturnTo('/');
    expect(consumeOidcReturnTo()).toBeNull();

    window.sessionStorage.setItem('fushinban_oidc_return_to', '//evil.example.com');
    expect(consumeOidcReturnTo()).toBeNull();
  });
});
