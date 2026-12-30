// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import "context"

// Latest returns the latest rows that a filter selects, latest first, up to limit. The stores
// only return a few hundred at once: list, one of the methods of HistoryKeysetStore, is called
// until there are enough. more tells that others were left out.
func Latest[T any](ctx context.Context, f HistoryFilter, limit int, list func(context.Context, HistoryFilter) ([]T, string, error)) (rows []T, more bool, err error) {
	f.Offset, f.Cursor = 0, ""
	for {
		f.Limit = limit - len(rows)
		if f.Limit <= 0 {
			return rows, true, nil
		}
		page, next, err := list(ctx, f)
		if err != nil {
			return nil, false, err
		}
		rows = append(rows, page...)
		if next == "" || len(page) == 0 {
			return rows, false, nil
		}
		f.Cursor = next
	}
}
