// SPDX-License-Identifier: AGPL-3.0-or-later

import type { Locale } from '../i18n/i18n';

export const DOCS_BASE_URL = 'https://cepalle.github.io/fushinban';

export interface LocalizedAnchor {
  readonly en: string;
  readonly fr: string;
}

/**
 * Builds a locale-aware documentation URL on the published Fushinban docs site.
 * English lives at `/docs/...`, French at `/fr/docs/...`.
 */
export function docsUrl(
  locale: Locale,
  page?: string,
  anchor?: LocalizedAnchor,
): string {
  const prefix = locale === 'fr' ? `${DOCS_BASE_URL}/fr/docs/` : `${DOCS_BASE_URL}/docs/`;
  const cleanPage = page ? `${page.replace(/^\/+|\/+$/g, '')}/` : '';
  const rawHash = anchor ? anchor[locale] : '';
  const hash = rawHash ? `#${rawHash.replace(/^#/, '')}` : '';
  return `${prefix}${cleanPage}${hash}`;
}
