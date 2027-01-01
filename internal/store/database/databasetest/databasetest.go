// SPDX-License-Identifier: AGPL-3.0-or-later

// Package databasetest gives tests a database on each server that the environment names.
package databasetest

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/cepalle/fushinban/internal/store/docstore"
	"github.com/cepalle/fushinban/internal/store/docstore/enginetest"
	"github.com/cepalle/fushinban/internal/store/docstore/mongoengine"
	"github.com/cepalle/fushinban/internal/store/docstore/sqlengine"
)

const maxConns = 8

// Server is a database server. The variable holds the URL of an account that can create databases.
type Server struct {
	Name     string
	variable string
	open     func(url string, maxConns int) (*sqlengine.Engine, error)
	pool     func(t *testing.T, server *url.URL) *enginetest.Pool
	// locate changes the URL of the server into the one of a database.
	locate func(u *url.URL, name string)
}

func inPath(u *url.URL, name string) { u.Path = "/" + name }

// The servers that a docstore supports.
var (
	MySQL   = Server{Name: "MySQL", variable: "FUSHINBAN_TEST_MYSQL_URL", open: sqlengine.OpenMySQL, pool: mysqlPool, locate: inPath}
	MariaDB = Server{Name: "MariaDB", variable: "FUSHINBAN_TEST_MARIADB_URL", open: sqlengine.OpenMySQL, pool: mysqlPool, locate: inPath}
	MongoDB = Server{Name: "MongoDB", variable: "FUSHINBAN_TEST_MONGODB_URL", pool: mongoPool, locate: inPath}
	Oracle  = Server{Name: "Oracle", variable: "FUSHINBAN_TEST_ORACLE_URL", open: sqlengine.OpenOracle, pool: oraclePool, locate: func(u *url.URL, name string) {
		u.User = url.UserPassword(name, oraclePassword)
	}}
)

// Servers lists them.
func Servers() []Server { return []Server{MySQL, MariaDB, MongoDB, Oracle} }

// Database is an empty database.
type Database struct {
	URL    string
	server Server
}

// Open connects to the database.
func (d Database) Open(t *testing.T) docstore.Engine {
	t.Helper()
	var eng docstore.Engine
	var err error
	if d.server.open == nil {
		eng, err = mongoengine.Open(d.URL, maxConns)
	} else {
		eng, err = d.server.open(d.URL, maxConns)
	}
	if err != nil {
		t.Fatal(err)
	}
	return eng
}

// Databases returns a function that lends a database for the time of a test. It skips the test when
// the environment does not name the server.
func (s Server) Databases(t *testing.T) func(borrower *testing.T) Database {
	t.Helper()
	server := os.Getenv(s.variable)
	if server == "" {
		t.Skip(s.variable + " not set")
	}
	u, err := url.Parse(server)
	if err != nil {
		t.Fatal(err)
	}
	pool := s.pool(t, u)
	return func(borrower *testing.T) Database {
		borrower.Helper()
		db := *u
		s.locate(&db, pool.Borrow(borrower, t))
		return Database{URL: db.String(), server: s}
	}
}

// Run checks everything that a docstore expects from the server.
func (s Server) Run(t *testing.T) {
	t.Helper()
	databases := s.Databases(t)
	enginetest.Run(t, func(st *testing.T) func() docstore.Engine {
		st.Helper()
		db := databases(st)
		return func() docstore.Engine { return db.Open(t) }
	})
}

func sqlPool(t *testing.T, driver, dsn string, create, drop []string) *enginetest.Pool {
	t.Helper()
	admin, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	run := func(name string, statements []string) error {
		for _, s := range statements {
			if _, err := admin.ExecContext(context.Background(), fmt.Sprintf(s, name)); err != nil {
				return err
			}
		}
		return nil
	}
	var empty []string
	for _, table := range docstore.Tables() {
		empty = append(empty, "DELETE FROM %s.shinken_"+table.Name)
	}
	return &enginetest.Pool{
		Create: func(name string) error { return run(name, create) },
		Empty:  func(name string) error { return run(name, empty) },
		Drop:   func(name string) { _ = run(name, drop) },
	}
}

func mysqlPool(t *testing.T, server *url.URL) *enginetest.Pool {
	t.Helper()
	password, _ := server.User.Password()
	return sqlPool(t, "mysql", fmt.Sprintf("%s:%s@tcp(%s)/", server.User.Username(), password, server.Host),
		[]string{"CREATE DATABASE %s"}, []string{"DROP DATABASE %s"})
}

const oraclePassword = "fushinban"

func oraclePool(t *testing.T, server *url.URL) *enginetest.Pool {
	t.Helper()
	return sqlPool(t, "oracle", server.String(),
		[]string{`CREATE USER %s IDENTIFIED BY "` + oraclePassword + `" QUOTA UNLIMITED ON users`, "GRANT CREATE SESSION, CREATE TABLE TO %s"},
		[]string{"DROP USER %s CASCADE"})
}

func mongoPool(t *testing.T, server *url.URL) *enginetest.Pool {
	t.Helper()
	client, err := mongo.Connect(options.Client().ApplyURI(server.String()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Disconnect(context.Background()) })
	return &enginetest.Pool{
		Create: func(string) error { return nil }, // the first write creates it
		Empty: func(name string) error {
			for _, table := range docstore.Tables() {
				if _, err := client.Database(name).Collection("shinken_"+table.Name).DeleteMany(context.Background(), bson.D{}); err != nil {
					return err
				}
			}
			return nil
		},
		Drop: func(name string) { _ = client.Database(name).Drop(context.Background()) },
	}
}
