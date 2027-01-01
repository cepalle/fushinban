// SPDX-License-Identifier: AGPL-3.0-or-later

// Package database opens the store that a database URL names. To support another database, write a
// docstore.Engine for it and add it to the list below.
package database

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/docstore"
	"github.com/cepalle/shinken-go/internal/store/docstore/mongoengine"
	"github.com/cepalle/shinken-go/internal/store/docstore/sqlengine"
	"github.com/cepalle/shinken-go/internal/store/postgres"
)

// Options configures the connection. The options that only make sense for PostgreSQL are ignored by
// the other databases.
type Options = postgres.OpenOptions

// defaultMaxConns is for the databases that share the docstore. PostgreSQL has its own.
const defaultMaxConns = 16

// Database is a kind of database.
type Database struct {
	Name string
	// Shared databases can be used by daemons that run apart, on several machines.
	Shared bool

	schemes []string
	open    func(ctx context.Context, url string, opts Options) (store.Store, error)
}

var databases = []Database{
	{Name: "PostgreSQL", Shared: true, schemes: []string{"postgres", "postgresql"}, open: openPostgres},
	{Name: "MySQL", Shared: true, schemes: []string{"mysql"}, open: openMySQL},
	{Name: "MariaDB", Shared: true, schemes: []string{"mariadb"}, open: openMySQL},
	{Name: "Oracle", Shared: true, schemes: []string{"oracle"}, open: func(ctx context.Context, url string, opts Options) (store.Store, error) {
		eng, err := sqlengine.OpenOracle(url, maxConns(opts))
		return openDocstore(ctx, eng, err, opts)
	}},
	{Name: "MongoDB", Shared: true, schemes: []string{"mongodb", "mongodb+srv"}, open: func(ctx context.Context, url string, opts Options) (store.Store, error) {
		eng, err := mongoengine.Open(url, maxConns(opts))
		return openDocstore(ctx, eng, err, opts)
	}},
	{Name: "SQLite", schemes: []string{"sqlite"}, open: func(ctx context.Context, url string, opts Options) (store.Store, error) {
		eng, err := sqlengine.OpenSQLite(url)
		return openDocstore(ctx, eng, err, opts)
	}},
}

func openPostgres(ctx context.Context, url string, opts Options) (store.Store, error) {
	st, err := postgres.OpenWithOptions(ctx, url, opts)
	if err != nil {
		return nil, err
	}
	return st, nil
}

func openMySQL(ctx context.Context, url string, opts Options) (store.Store, error) {
	eng, err := sqlengine.OpenMySQL(url, maxConns(opts))
	return openDocstore(ctx, eng, err, opts)
}

func openDocstore(ctx context.Context, eng docstore.Engine, err error, opts Options) (store.Store, error) {
	if err != nil {
		return nil, err
	}
	st, err := docstore.Open(ctx, eng, docstore.Options{
		Create:             opts.AutoMigrate,
		DisableOutputCodec: opts.DisableOutputCodec,
		EncryptionBox:      opts.EncryptionBox,
	})
	if err != nil {
		return nil, err
	}
	return st, nil
}

func maxConns(opts Options) int {
	if opts.MaxConns > 0 {
		return int(opts.MaxConns)
	}
	return defaultMaxConns
}

// Of returns the kind of database that a URL names. Its errors never repeat the URL, which may hold
// a password.
func Of(url string) (Database, error) {
	scheme, _, found := strings.Cut(strings.TrimSpace(url), ":")
	if !found || strings.ContainsAny(scheme, "= /") {
		// PostgreSQL also has connection strings such as "host=db user=shinken".
		if strings.Contains(url, "=") {
			return databases[0], nil
		}
		return Database{}, fmt.Errorf("invalid database URL: it must start with the kind of database, such as %s", schemeList())
	}
	scheme = strings.ToLower(scheme)
	for _, d := range databases {
		for _, s := range d.schemes {
			if s == scheme {
				return d, nil
			}
		}
	}
	switch scheme {
	case "redis", "rediss", "memcache", "memcached", "couchdb":
		return Database{}, fmt.Errorf("%s cannot hold the state of Shinken: it has no transactions that cover several documents and "+
			"survive a crash, and without them an alert could be sent twice. Use one of %s", scheme, schemeList())
	default:
		return Database{}, fmt.Errorf("unsupported kind of database %q: use one of %s", scheme, schemeList())
	}
}

// SharedNames lists the databases that daemons which run apart can use.
func SharedNames() []string {
	var out []string
	for _, d := range databases {
		if d.Shared {
			out = append(out, d.Name)
		}
	}
	return out
}

func schemeList() string {
	var out []string
	for _, d := range databases {
		suffix := "://"
		if !d.Shared {
			suffix = ":"
		}
		out = append(out, d.schemes[0]+suffix)
	}
	return strings.Join(out, ", ")
}

// Open connects to a database.
func (d Database) Open(ctx context.Context, url string, opts Options) (store.Store, error) {
	if d.open == nil {
		return nil, errors.New("unknown kind of database")
	}
	return d.open(ctx, strings.TrimSpace(url), opts)
}
