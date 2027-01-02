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

export interface HighlightSegment {
  readonly text: string;
  readonly match: boolean;
}

/**
 * Filters combobox options by case-insensitive substring match, ordering prefix matches before
 * inner substring matches while keeping relative order within each bucket.
 */
export function filterComboboxOptions(
  options: readonly string[],
  query: string,
): readonly string[] {
  const needle = query.trim().toLowerCase();
  if (needle === '') return options;
  const prefixes: string[] = [];
  const inners: string[] = [];
  for (const option of options) {
    const folded = option.toLowerCase();
    const idx = folded.indexOf(needle);
    if (idx === 0) {
      prefixes.push(option);
    } else if (idx > 0) {
      inners.push(option);
    }
  }
  return [...prefixes, ...inners];
}

/**
 * Splits `option` into safe text segments highlighting the first case-insensitive match of
 * `query`, without generating HTML strings.
 */
export function highlightMatchSegments(
  option: string,
  query: string,
): readonly HighlightSegment[] {
  const needle = query.trim();
  if (needle === '') return [{ text: option, match: false }];
  const idx = option.toLowerCase().indexOf(needle.toLowerCase());
  if (idx < 0) return [{ text: option, match: false }];
  const segments: HighlightSegment[] = [];
  if (idx > 0) {
    segments.push({ text: option.slice(0, idx), match: false });
  }
  segments.push({ text: option.slice(idx, idx + needle.length), match: true });
  const tail = option.slice(idx + needle.length);
  if (tail.length > 0) {
    segments.push({ text: tail, match: false });
  }
  return segments;
}
