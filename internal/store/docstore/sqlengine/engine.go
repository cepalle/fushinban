// SPDX-License-Identifier: AGPL-3.0-or-later

// Package sqlengine runs a docstore on SQL databases. What differs from one to the other is a
// dialect.
package sqlengine

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/docstore"
)

const (
	tablePrefix = "shinken_" // kept since the project changed its name

	maxKeysPerQuery   = 500
	maxDocsPerQuery   = 500
	maxBytesPerInsert = 4 << 20

	// exactCount is how many rows are counted one by one. Beyond, the estimate of the database is
	// good enough, and counting would read the whole table.
	exactCount = 200_000
)

// querier is what a transaction and a connection have in common.
type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type failure int

const (
	// failed is an error that a new attempt would meet again.
	failed failure = iota
	// lost means that the transaction was cancelled in favor of another one.
	lost
	// unavailable means that the database could not be reached, or could not answer.
	unavailable
)

type dialect struct {
	name   string
	shared bool
	create func(t docstore.Table) []string
	// limit ends a query that returns at most n rows.
	limit func(n int) string
	// numbered tells that the arguments of a query are written :1, :2 rather than ?.
	numbered bool
	// deaf tells that the driver may go on waiting for the database after the end of a context.
	deaf bool
	// split tells that large bodies are in a column of their own, called large.
	split bool
	// upsert writes n documents, given as key, group and body.
	upsert func(table string, n int) string
	// put writes documents when one upsert cannot. It may be nil.
	put func(ctx context.Context, t *sqlTx, table string, docs []docstore.Doc) error
	// deleteSome deletes at most limit documents that match a condition, in the given order.
	deleteSome func(table, where, order string, limit int) string
	lock       func(ctx context.Context, q querier, name string) error
	now        func(ctx context.Context, q querier) (time.Time, error)
	count      func(ctx context.Context, q querier, table string) (int64, error)
	// begin starts a transaction on a connection of its own.
	begin func(ctx context.Context, db *sql.DB) (transaction, error)
	// classify tells what an error of the driver means.
	classify func(err error) failure
}

type transaction interface {
	querier
	Commit() error
	Rollback() error
}

// Engine is a SQL database.
type Engine struct {
	reader
	write *sql.DB
	read  *sql.DB
}

var _ docstore.Engine = (*Engine)(nil)

func newEngine(d *dialect, write, read *sql.DB) *Engine {
	return &Engine{reader: reader{d: d, q: read}, write: write, read: read}
}

// Name implements docstore.Engine.
func (e *Engine) Name() string { return e.d.name }

// Shared implements docstore.Engine.
func (e *Engine) Shared() bool { return e.d.shared }

// MaxWrite implements docstore.Engine.
func (e *Engine) MaxWrite() int { return 0 }

// Close implements docstore.Engine.
func (e *Engine) Close() {
	_ = e.read.Close()
	if e.write != e.read {
		_ = e.write.Close()
	}
}

// Ping implements docstore.Engine.
func (e *Engine) Ping(ctx context.Context) error {
	return e.d.wrap(e.d.wait(ctx, func() error { return e.read.PingContext(ctx) }))
}

// Prepare implements docstore.Engine.
func (e *Engine) Prepare(ctx context.Context, tables []docstore.Table) error {
	for _, t := range tables {
		for _, statement := range e.d.create(t) {
			if _, err := e.write.ExecContext(ctx, statement); err != nil {
				return e.d.wrap(fmt.Errorf("create table %s: %w", tablePrefix+t.Name, err))
			}
		}
	}
	return nil
}

// Count implements docstore.Engine.
func (e *Engine) Count(ctx context.Context, t docstore.Table) (int64, error) {
	var n int64
	err := e.d.wait(ctx, func() (err error) {
		n, err = e.d.count(ctx, e.read, tablePrefix+t.Name)
		return err
	})
	if err != nil {
		return 0, e.d.wrap(err)
	}
	return n, nil
}

// Update implements docstore.Engine.
func (e *Engine) Update(ctx context.Context, fn func(docstore.Tx) error) error {
	return docstore.Retry(ctx, func() (bool, error) {
		tx, err := e.d.begin(ctx, e.write)
		if err == nil {
			if err = fn(&sqlTx{reader{d: e.d, q: tx}}); err == nil {
				err = docstore.Within(ctx, tx.Commit)
			} else {
				_ = docstore.Within(ctx, tx.Rollback) //nolint:errcheck // the error of fn is the one to report
			}
		}
		// A transaction is only lost when the database says that it cancelled it.
		return err != nil && e.d.classify(err) == lost, e.d.wrap(err)
	})
}

// wait runs a step that talks to the database, until it ends or ctx does. After an error, the step may
// still be running: what it was to return must not be read.
func (d *dialect) wait(ctx context.Context, step func() error) error {
	if d.deaf {
		return docstore.Within(ctx, step)
	}
	return step()
}

// wrap marks the errors that a new attempt may solve.
func (d *dialect) wrap(err error) error {
	if err == nil || errors.Is(err, store.ErrTransient) || d.classify(err) == failed {
		return err
	}
	return fmt.Errorf("%w: %s: %w", store.ErrTransient, d.name, err)
}

// connectionLost tells whether the database could not be reached, whatever it is.
func connectionLost(err error) bool {
	var netErr net.Error
	return errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) || errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &netErr)
}

type reader struct {
	d *dialect
	q querier
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func (d *dialect) selectFrom(t docstore.Table) string {
	if d.split {
		return "SELECT k, g, body, large FROM " + tablePrefix + t.Name
	}
	return "SELECT k, g, body FROM " + tablePrefix + t.Name
}

func limitClause(n int) string { return fmt.Sprintf(" LIMIT %d", n) }

// text writes the arguments of a query as the database expects them.
func (d *dialect) text(query string) string {
	if !d.numbered {
		return query
	}
	var b strings.Builder
	for i := 1; ; i++ {
		before, after, found := strings.Cut(query, "?")
		b.WriteString(before)
		if !found {
			return b.String()
		}
		b.WriteString(":" + strconv.Itoa(i))
		query = after
	}
}

// Get implements docstore.Reader.
func (r reader) Get(ctx context.Context, t docstore.Table, keys []string) (map[string][]byte, error) {
	out := make(map[string][]byte, len(keys))
	for len(keys) > 0 {
		n := min(len(keys), maxKeysPerQuery)
		args := make([]any, n)
		for i, k := range keys[:n] {
			args[i] = []byte(k)
		}
		keys = keys[n:]
		docs, err := r.query(ctx, r.d.selectFrom(t)+" WHERE k IN ("+placeholders(n)+")", args, n)
		if err != nil {
			return nil, err
		}
		for _, d := range docs {
			out[d.Key] = d.Body
		}
	}
	return out, nil
}

// condition writes a range as a condition and an order.
func condition(r docstore.Range) (where, order string, args []any) {
	var terms []string
	add := func(term, value string) {
		terms = append(terms, term)
		args = append(args, []byte(value))
	}
	if r.Group != "" {
		add("g = ?", r.Group)
	}
	if r.From != "" {
		if r.After {
			add("k > ?", r.From)
		} else {
			add("k >= ?", r.From)
		}
	}
	if r.To != "" {
		add("k < ?", r.To)
	}
	if len(terms) > 0 {
		where = " WHERE " + strings.Join(terms, " AND ")
	}
	order = " ORDER BY k"
	if r.Reverse {
		order += " DESC"
	}
	return where, order, args
}

// Scan implements docstore.Reader.
func (r reader) Scan(ctx context.Context, t docstore.Table, rng docstore.Range) ([]docstore.Doc, error) {
	where, order, args := condition(rng)
	return r.query(ctx, r.d.selectFrom(t)+where+order+r.d.limit(rng.Limit), args, 0)
}

func (r reader) query(ctx context.Context, query string, args []any, size int) ([]docstore.Doc, error) {
	var out []docstore.Doc
	err := r.d.wait(ctx, func() (err error) {
		out, err = r.read(ctx, query, args, size)
		return err
	})
	if err != nil {
		return nil, r.d.wrap(err)
	}
	return out, nil
}

func (r reader) read(ctx context.Context, query string, args []any, size int) ([]docstore.Doc, error) {
	rows, err := r.q.QueryContext(ctx, r.d.text(query), args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]docstore.Doc, 0, size)
	for rows.Next() {
		var key, group sql.RawBytes
		var d docstore.Doc
		var large []byte
		columns := []any{&key, &group, &d.Body, &large}
		if !r.d.split {
			columns = columns[:3]
		}
		if err := rows.Scan(columns...); err != nil {
			return nil, err
		}
		if large != nil {
			d.Body = large
		}
		d.Key, d.Group = string(key), string(group)
		out = append(out, d)
	}
	return out, rows.Err()
}

// FirstGroup implements docstore.Reader.
func (r reader) FirstGroup(ctx context.Context, t docstore.Table, from string) (string, error) {
	var group []byte
	// Oracle takes an empty value for a missing one, which nothing can be compared to.
	where, args := " WHERE g IS NOT NULL", []any(nil)
	if from != "" {
		where, args = " WHERE g >= ?", []any{[]byte(from)}
	}
	query := "SELECT g FROM " + tablePrefix + t.Name + where + " ORDER BY g" + r.d.limit(1)
	err := r.d.wait(ctx, func() error { return r.q.QueryRowContext(ctx, r.d.text(query), args...).Scan(&group) })
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", nil
	case err != nil:
		return "", r.d.wrap(err)
	}
	return string(group), nil
}

type sqlTx struct{ reader }

func (t *sqlTx) exec(ctx context.Context, query string, args []any) (int64, error) {
	var n int64
	err := t.d.wait(ctx, func() error {
		res, err := t.q.ExecContext(ctx, t.d.text(query), args...)
		if err == nil {
			n, err = res.RowsAffected()
		}
		return err
	})
	if err != nil {
		return 0, t.d.wrap(err)
	}
	return n, nil
}

// Lock implements docstore.Tx.
func (t *sqlTx) Lock(ctx context.Context, name string) error {
	return t.d.wrap(t.d.wait(ctx, func() error { return t.d.lock(ctx, t.q, name) }))
}

// Now implements docstore.Tx.
func (t *sqlTx) Now(ctx context.Context) (time.Time, error) {
	var now time.Time
	err := t.d.wait(ctx, func() (err error) {
		now, err = t.d.now(ctx, t.q)
		return err
	})
	if err != nil {
		return time.Time{}, t.d.wrap(err)
	}
	return now, nil
}

// Put implements docstore.Tx.
func (t *sqlTx) Put(ctx context.Context, table docstore.Table, docs []docstore.Doc) error {
	if t.d.put != nil {
		return t.d.put(ctx, t, tablePrefix+table.Name, docs)
	}
	for len(docs) > 0 {
		n, size := 0, 0
		for n < len(docs) && n < maxDocsPerQuery && (n == 0 || size+len(docs[n].Body) <= maxBytesPerInsert) {
			size += len(docs[n].Body)
			n++
		}
		args := make([]any, 0, n*3)
		for _, d := range docs[:n] {
			var group any
			if d.Group != "" {
				group = []byte(d.Group)
			}
			body := d.Body
			if body == nil {
				body = []byte{}
			}
			args = append(args, []byte(d.Key), group, body)
		}
		docs = docs[n:]
		if _, err := t.exec(ctx, t.d.upsert(tablePrefix+table.Name, n), args); err != nil {
			return err
		}
	}
	return nil
}

// Delete implements docstore.Tx.
func (t *sqlTx) Delete(ctx context.Context, table docstore.Table, keys []string) error {
	for len(keys) > 0 {
		n := min(len(keys), maxKeysPerQuery)
		args := make([]any, n)
		for i, k := range keys[:n] {
			args[i] = []byte(k)
		}
		keys = keys[n:]
		if _, err := t.exec(ctx, "DELETE FROM "+tablePrefix+table.Name+" WHERE k IN ("+placeholders(n)+")", args); err != nil {
			return err
		}
	}
	return nil
}

// DeleteRange implements docstore.Tx.
func (t *sqlTx) DeleteRange(ctx context.Context, table docstore.Table, r docstore.Range) (int64, error) {
	where, order, args := condition(r)
	return t.exec(ctx, t.d.deleteSome(tablePrefix+table.Name, where, order, r.Limit), args)
}
