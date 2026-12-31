// SPDX-License-Identifier: AGPL-3.0-or-later

package sqlengine_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/cepalle/shinken-go/internal/store/docstore"
	"github.com/cepalle/shinken-go/internal/store/docstore/enginetest"
	"github.com/cepalle/shinken-go/internal/store/docstore/sqlengine"
)

func testMySQL(t *testing.T, variable, scheme string) {
	t.Helper()
	server := os.Getenv(variable)
	if server == "" {
		t.Skip(variable + " not set")
	}
	u, err := url.Parse(server)
	if err != nil {
		t.Fatal(err)
	}
	u.Scheme = scheme
	password, _ := u.User.Password()
	admin, err := sql.Open("mysql", fmt.Sprintf("%s:%s@tcp(%s)/", u.User.Username(), password, u.Host))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	run := func(statement string) error {
		_, err := admin.ExecContext(context.Background(), statement)
		return err
	}
	pool := &enginetest.Pool{
		Create: func(name string) error { return run("CREATE DATABASE " + name) },
		Empty: func(name string) error {
			for _, table := range docstore.Tables() {
				if err := run("DELETE FROM " + name + ".shinken_" + table.Name); err != nil {
					return err
				}
			}
			return nil
		},
		Drop: func(name string) { _ = run("DROP DATABASE " + name) },
	}
	enginetest.Run(t, func(st *testing.T) func() docstore.Engine {
		st.Helper()
		db := *u
		db.Path = "/" + pool.Borrow(st, t)
		return func() docstore.Engine {
			eng, err := sqlengine.OpenMySQL(db.String(), 8)
			if err != nil {
				t.Fatal(err)
			}
			return eng
		}
	})
}

func TestMySQL(t *testing.T) {
	t.Parallel()
	testMySQL(t, "SHINKEN_TEST_MYSQL_URL", "mysql")
}

func TestMariaDB(t *testing.T) {
	t.Parallel()
	testMySQL(t, "SHINKEN_TEST_MARIADB_URL", "mariadb")
}

// The error of a bad URL is shown to the administrator, and logged: it must not hold the password.
func TestOpenMySQL_BadURL(t *testing.T) {
	for _, u := range []string{"mysql://root:s3cret@db:x/shinken", "mysql://root:s3cret@db/", "mysql://root:s3cret@db/shinken?tls=none-such"} {
		if _, err := sqlengine.OpenMySQL(u, 2); err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("OpenMySQL returned %v", err)
		}
	}
}
