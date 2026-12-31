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

// SHINKEN_TEST_ORACLE_URL names an account that can create others, such as SYSTEM.
func TestOracle(t *testing.T) {
	t.Parallel()
	server := os.Getenv("SHINKEN_TEST_ORACLE_URL")
	if server == "" {
		t.Skip("SHINKEN_TEST_ORACLE_URL not set")
	}
	u, err := url.Parse(server)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := sql.Open("oracle", server)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	run := func(statement string) error {
		_, err := admin.ExecContext(context.Background(), statement)
		return err
	}
	pool := &enginetest.Pool{
		Create: func(name string) error {
			if err := run(fmt.Sprintf(`CREATE USER %s IDENTIFIED BY "shinken" QUOTA UNLIMITED ON users`, name)); err != nil {
				return err
			}
			return run("GRANT CREATE SESSION, CREATE TABLE TO " + name)
		},
		Empty: func(name string) error {
			for _, table := range docstore.Tables() {
				if err := run("DELETE FROM " + name + ".shinken_" + table.Name); err != nil {
					return err
				}
			}
			return nil
		},
		Drop: func(name string) { _ = run("DROP USER " + name + " CASCADE") },
	}
	enginetest.Run(t, func(st *testing.T) func() docstore.Engine {
		st.Helper()
		db := *u
		db.User = url.UserPassword(pool.Borrow(st, t), "shinken")
		return func() docstore.Engine {
			eng, err := sqlengine.OpenOracle(db.String(), 4)
			if err != nil {
				t.Fatal(err)
			}
			return eng
		}
	})
}

func TestOpenOracle_BadURL(t *testing.T) {
	for _, u := range []string{"oracle://root:s3cret@db:x/shinken", "oracle://root:s3cret@db/", "oracle://root:s3cret@db/shinken?TIMEOUT=none-such"} {
		if _, err := sqlengine.OpenOracle(u, 2); err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("OpenOracle returned %v", err)
		}
	}
}
