// SPDX-License-Identifier: AGPL-3.0-or-later

/**
 * Computes the next tab index for WAI-ARIA horizontal tablist keyboard navigation.
 * Returns `null` when the key does not trigger tab movement or there are no tabs.
 */
export function nextTabIndex(
  currentIndex: number,
  count: number,
  key: string,
): number | null {
  if (count <= 0) return null;
  const safeCurrent = currentIndex >= 0 && currentIndex < count ? currentIndex : 0;
  switch (key) {
    case 'ArrowRight':
      return (safeCurrent + 1) % count;
    case 'ArrowLeft':
      return (safeCurrent - 1 + count) % count;
    case 'Home':
      return 0;
    case 'End':
      return count - 1;
    default:
      return null;
  }
}

/** Deterministic ARIA props for the tabpanel matching a `TabBar` entry. */
export function tabPanelProps(idPrefix: string, id: string) {
  return {
    role: 'tabpanel' as const,
    id: `${idPrefix}-panel-${id}`,
    'aria-labelledby': `${idPrefix}-tab-${id}`,
  };
}
