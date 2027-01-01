// SPDX-License-Identifier: AGPL-3.0-or-later

import { type Message, msg } from '../i18n/i18n';

/** Orders the host and service lists of the API support, each in a single direction. */
export const LIST_SORTS = ['impact', 'state', 'name'] as const;

export type ListSort = (typeof LIST_SORTS)[number];

/** What each order puts first, as its column header tells it. */
export const LIST_SORT_HINTS: Readonly<Record<ListSort, Message>> = {
  impact: msg('highest business impact first'),
  state: msg('worst state first'),
  name: msg('A to Z'),
};

/** Value of `aria-sort` for the column the list is sorted by. */
export function ariaSortOf(sort: ListSort): 'ascending' | 'descending' {
  return sort === 'name' ? 'ascending' : 'descending';
}
