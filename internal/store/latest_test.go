// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"strconv"
	"testing"
)

func TestLatest(t *testing.T) {
	const page, total = 10, 25
	list := func(_ context.Context, f HistoryFilter) ([]int, string, error) {
		first := 0
		if f.Cursor != "" {
			var err error
			if first, err = strconv.Atoi(f.Cursor); err != nil {
				return nil, "", err
			}
		}
		var rows []int
		for i := first; i < min(first+min(f.Limit, page), total); i++ {
			rows = append(rows, i)
		}
		if last := first + len(rows); last < total {
			return rows, strconv.Itoa(last), nil
		}
		return rows, "", nil
	}
	for _, c := range []struct {
		limit, rows int
		more        bool
	}{{5, 5, true}, {10, 10, true}, {24, 24, true}, {25, 25, false}, {1000, 25, false}} {
		rows, more, err := Latest(t.Context(), HistoryFilter{Cursor: "stale", Offset: 3}, c.limit, list)
		if err != nil || len(rows) != c.rows || more != c.more || rows[len(rows)-1] != c.rows-1 {
			t.Errorf("limit %d: %d rows, more %v, %v; want %d, %v", c.limit, len(rows), more, err, c.rows, c.more)
		}
	}
	failure := errors.New("down")
	if _, _, err := Latest(t.Context(), HistoryFilter{}, 5, func(context.Context, HistoryFilter) ([]int, string, error) {
		return nil, "", failure
	}); !errors.Is(err, failure) {
		t.Errorf("err = %v", err)
	}
}
