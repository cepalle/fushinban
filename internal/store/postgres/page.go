// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cepalle/shinken-go/internal/outputcodec"
)

type rowQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// scanRows scans every row and closes rows. It returns nil when there is none.
func scanRows[T any](rows pgx.Rows, scan func(pgx.Row) (T, error)) ([]T, error) {
	return pgx.AppendRows([]T(nil), rows, func(row pgx.CollectableRow) (T, error) { return scan(row) })
}

func queryRows[T any](ctx context.Context, q rowQuerier, scan func(pgx.Row) (T, error), sql string, args ...any) ([]T, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return scanRows(rows, scan)
}

// appendLimit adds LIMIT and OFFSET to a query, unless they are zero.
func appendLimit(sql string, args []any, limit, offset int) (string, []any) {
	if limit > 0 {
		args = append(args, limit)
		sql += fmt.Sprintf(" LIMIT $%d", len(args))
	}
	if offset > 0 {
		args = append(args, offset)
		sql += fmt.Sprintf(" OFFSET $%d", len(args))
	}
	return sql, args
}

// pageQuery is a page of hosts or services to read.
type pageQuery struct {
	countSQL  string // counts all the rows that match; empty when the total is not wanted
	countArgs []any
	offset    int // a page that starts after the last row is not read
	sql       string
	args      []any
	codec     *outputcodec.Codec // nil when the page has no long output
}

// readPage reads a page and how many rows match in total, or -1 when q does not count them.
// hydrate turns the rows into hosts or services.
func readPage[R, T any](ctx context.Context, s *Store, q pageQuery, scan func(pgx.Row) (R, error),
	hydrate func(context.Context, rowQuerier, *outputcodec.Codec, []R) ([]T, error),
) (page []T, total int, err error) {
	var rows []R
	if q.countSQL == "" {
		total = -1
		rows, err = queryRows(ctx, s.pool, scan, q.sql, q.args...)
	} else {
		rows, total, err = countAndRead(ctx, s, q, scan)
	}
	if err == nil {
		page, err = hydrate(ctx, s.pool, q.codec, rows)
	}
	if err != nil {
		return nil, 0, mapPGError(err)
	}
	return page, total, nil
}

// countAndRead counts and reads in the same read-only snapshot, so that the page and the total
// always agree. It gives its connection back before returning: hydrate may need one.
func countAndRead[R any](ctx context.Context, s *Store, q pageQuery, scan func(pgx.Row) (R, error)) (rows []R, total int, err error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tx.QueryRow(ctx, q.countSQL, q.countArgs...).Scan(&total); err != nil || q.offset >= total {
		return nil, total, err
	}
	rows, err = queryRows(ctx, tx, scan, q.sql, q.args...)
	return rows, total, err
}
