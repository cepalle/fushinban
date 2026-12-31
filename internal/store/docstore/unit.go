// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// unit gathers the writes of a transaction, to send them together at its end. It reads its own
// writes.
type unit struct {
	Tx
	tables map[Table]map[string]*cell
}

type cell struct {
	doc     Doc
	exists  bool
	changed bool
}

func newUnit(tx Tx) *unit { return &unit{Tx: tx, tables: make(map[Table]map[string]*cell)} }

// fork returns a unit that has the writes of u, but not what it read, for another transaction.
func (u *unit) fork(tx Tx) *unit {
	out := newUnit(tx)
	for t, cells := range u.tables {
		for key, c := range cells {
			if c.changed {
				out.cells(t)[key] = c
			}
		}
	}
	return out
}

func (u *unit) cells(t Table) map[string]*cell {
	cells := u.tables[t]
	if cells == nil {
		cells = make(map[string]*cell)
		u.tables[t] = cells
	}
	return cells
}

// load reads several documents at once, for the calls to get that follow.
func (u *unit) load(ctx context.Context, t Table, keys ...string) error {
	cells := u.cells(t)
	var missing []string
	for _, k := range keys {
		if cells[k] == nil {
			cells[k] = &cell{doc: Doc{Key: k}}
			missing = append(missing, k)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	found, err := u.Get(ctx, t, missing)
	if err != nil {
		return err
	}
	for k, body := range found {
		cells[k].doc.Body, cells[k].exists = body, true
	}
	return nil
}

func (u *unit) body(ctx context.Context, t Table, key string) ([]byte, bool, error) {
	if err := u.load(ctx, t, key); err != nil {
		return nil, false, err
	}
	c := u.cells(t)[key]
	return c.doc.Body, c.exists, nil
}

func (u *unit) put(t Table, d Doc) { u.cells(t)[d.Key] = &cell{doc: d, exists: true, changed: true} }

func (u *unit) remove(t Table, key string) {
	u.cells(t)[key] = &cell{doc: Doc{Key: key}, changed: true}
}

func (u *unit) flush(ctx context.Context) error {
	tables := make([]Table, 0, len(u.tables))
	for t := range u.tables {
		tables = append(tables, t)
	}
	// Always in the same order, so that two transactions never wait for each other.
	slices.SortFunc(tables, func(a, b Table) int { return strings.Compare(a.Name, b.Name) })
	for _, t := range tables {
		var puts []Doc
		var deletes []string
		for key, c := range u.tables[t] {
			switch {
			case !c.changed:
			case c.exists:
				puts = append(puts, c.doc)
			default:
				deletes = append(deletes, key)
			}
		}
		slices.SortFunc(puts, func(a, b Doc) int { return strings.Compare(a.Key, b.Key) })
		slices.Sort(deletes)
		if len(puts) > 0 {
			if err := u.Put(ctx, t, puts); err != nil {
				return err
			}
		}
		if len(deletes) > 0 {
			if err := u.Delete(ctx, t, deletes); err != nil {
				return err
			}
		}
	}
	return nil
}

func decode[T any](t Table, raw []byte) (v T, err error) {
	if err = json.Unmarshal(raw, &v); err != nil {
		err = fmt.Errorf("read a document of %s: %w", t.Name, err)
	}
	return v, err
}

func getJSON[T any](ctx context.Context, u *unit, t Table, key string) (v T, exists bool, err error) {
	raw, exists, err := u.body(ctx, t, key)
	if err != nil || !exists {
		return v, false, err
	}
	v, err = decode[T](t, raw)
	return v, err == nil, err
}

func putJSON(u *unit, t Table, key, group string, v any) error {
	raw, err := json.Marshal(v)
	if err == nil {
		u.put(t, Doc{Key: key, Group: group, Body: raw})
	}
	return err
}

// readJSON reads one document out of any transaction.
func readJSON[T any](ctx context.Context, r Reader, t Table, key string) (v T, exists bool, err error) {
	found, err := r.Get(ctx, t, []string{key})
	if err != nil {
		return v, false, err
	}
	raw, exists := found[key]
	if !exists {
		return v, false, nil
	}
	v, err = decode[T](t, raw)
	return v, err == nil, err
}

const (
	firstPage = 200
	largePage = 2000
)

// each calls fn with every document of a range, page by page, until it returns false. The limit of
// the range is ignored.
func each(ctx context.Context, r Reader, t Table, rng Range, fn func(Doc) (bool, error)) error {
	rng.Limit = firstPage
	for {
		docs, err := r.Scan(ctx, t, rng)
		if err != nil {
			return err
		}
		for _, d := range docs {
			if more, err := fn(d); err != nil || !more {
				return err
			}
		}
		if len(docs) < rng.Limit {
			return nil
		}
		if last := docs[len(docs)-1].Key; rng.Reverse {
			rng.To = last
		} else {
			rng.From, rng.After = last, true
		}
		rng.Limit = largePage
	}
}

// readAll returns every document of a range.
func readAll[T any](ctx context.Context, r Reader, t Table, rng Range) ([]T, error) {
	var out []T
	err := each(ctx, r, t, rng, func(d Doc) (bool, error) {
		v, err := decode[T](t, d.Body)
		out = append(out, v)
		return true, err
	})
	return out, err
}
