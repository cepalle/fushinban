// SPDX-License-Identifier: AGPL-3.0-or-later

/** Finds the configured name that `text` stands for, whatever its letter case. */
export function matchFilterValue(text: string, known: readonly string[]): string | undefined {
  const wanted = text.trim();
  const folded = wanted.toLowerCase();
  return known.find((name) => name === wanted) ?? known.find((name) => name.toLowerCase() === folded);
}

/**
 * The filter to apply while `text` is being typed, or undefined to wait for more: the API compares
 * whole names, so "Eur" would empty the list on the way to "Europe". Without any known name, the
 * text is taken as it is.
 */
export function filterWhileTyping(text: string, known: readonly string[]): string | undefined {
  if (text.trim() === '') return '';
  return known.length === 0 ? text : matchFilterValue(text, known);
}

/** The filter to apply once the typing is over. */
export function filterWhenDone(text: string, known: readonly string[]): string {
  return matchFilterValue(text, known) ?? text.trim();
}
