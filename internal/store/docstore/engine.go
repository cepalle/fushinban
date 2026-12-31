// SPDX-License-Identifier: AGPL-3.0-or-later

// Package docstore implements store.Store on top of any database that can run a transaction on a
// few simple tables. All the rules live here, once. What a database has to provide is the small
// Engine interface, and each supported database is one implementation of it.
//
// PostgreSQL does not go through this package: it has a store of its own, made for the largest
// installations.
package docstore

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/cepalle/shinken-go/internal/store"
)

// Table is a set of documents. Each one has a unique key, may belong to a group, and has a body that
// the database does not look into.
type Table struct {
	Name string
	// Grouped tables are also read group by group, which takes an index on the group and the key.
	Grouped bool
	// Small tells that bodies hold a few dozen bytes: a database may keep them next to the key.
	Small bool
}

// Doc is one document of a table. Key and Group are bytes, not text, of 255 at most. An empty Group
// means that the document belongs to none.
type Doc struct {
	Key   string
	Group string
	Body  []byte
}

// Range selects documents by key, in the order of their bytes.
type Range struct {
	// Group restricts the range to one group.
	Group string
	// From is the first key, and To the one that ends the range, which is left out. Either may be
	// empty. The databases do not all order keys of different lengths alike, so unless both are
	// empty, From, To and the keys of the table all have the same length. The only exception is
	// From alone, to go on after a key that Scan returned.
	From, To string
	// After leaves out the document whose key is From.
	After   bool
	Reverse bool
	// Limit is the greatest number of documents, and is required.
	Limit int
}

// Reader reads committed documents.
type Reader interface {
	// Get returns the bodies of the documents that exist among keys.
	Get(ctx context.Context, t Table, keys []string) (map[string][]byte, error)
	Scan(ctx context.Context, t Table, r Range) ([]Doc, error)
	// FirstGroup returns the lowest group that is not below from, or "" when there is none. Unless
	// it is empty, from has the length of the groups that it looks for.
	FirstGroup(ctx context.Context, t Table, from string) (string, error)
}

// Tx is a transaction: its writes are all visible at once when it is committed, or never.
type Tx interface {
	Reader
	// Lock waits until no other transaction holds the lock of that name, and keeps it until the end
	// of the transaction. What the transaction reads afterwards includes everything that the
	// previous holders wrote.
	Lock(ctx context.Context, name string) error
	// Now returns the time of the database, which all its clients share.
	Now(ctx context.Context) (time.Time, error)
	// Put writes documents, in place of those that have the same keys. Keys are all different.
	Put(ctx context.Context, t Table, docs []Doc) error
	Delete(ctx context.Context, t Table, keys []string) error
	// DeleteRange deletes the documents that Scan would return, and tells how many.
	DeleteRange(ctx context.Context, t Table, r Range) (int64, error)
}

// Engine is a database. Errors that a new attempt may solve wrap store.ErrTransient.
type Engine interface {
	Reader
	// Update runs fn in a transaction, and returns nil only once it is committed and durable. fn may
	// run again, but only after an attempt that is known not to be committed. When the outcome of
	// the commit is unknown, Update returns an error and does not try again. When ctx ends, it returns
	// soon, even if the database went silent: an alert may be waiting for the answer.
	Update(ctx context.Context, fn func(Tx) error) error
	// Count returns the number of documents of a table. It may be an estimate when it is large.
	Count(ctx context.Context, t Table) (int64, error)
	// Prepare creates the tables that are missing.
	Prepare(ctx context.Context, tables []Table) error
	Ping(ctx context.Context) error
	Close()
	// Name is the name of the database, as shown to users.
	Name() string
	// MaxWrite is how many bytes a transaction should write at most, or 0 when it does not matter.
	MaxWrite() int
	// Shared tells whether processes on several machines can use the database together.
	Shared() bool
}

const (
	maxAttempts  = 12
	maxRetryWait = 500 * time.Millisecond
)

// Retry calls attempt until it succeeds, fails for good, or ctx ends. It is meant for engines:
// attempt tells whether the transaction lost against another one, and can run again.
func Retry(ctx context.Context, attempt func() (again bool, err error)) error {
	wait := 5 * time.Millisecond
	for i := 1; ; i++ {
		again, err := attempt()
		if err == nil || !again || i == maxAttempts {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait/2 + rand.N(wait)): //nolint:gosec // spreads the attempts, nothing secret
		}
		wait = min(wait*2, maxRetryWait)
	}
}

// Within runs a step that cannot be interrupted, and stops waiting for it when ctx ends. The outcome
// of the step is then unknown. It is meant for engines.
func Within(ctx context.Context, step func() error) error {
	done := make(chan error, 1)
	go func() { done <- step() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	select {
	case err := <-done:
		return err
	default:
		return fmt.Errorf("%w: no answer in time: %w", store.ErrTransient, ctx.Err())
	}
}
