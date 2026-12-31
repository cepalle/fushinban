// SPDX-License-Identifier: AGPL-3.0-or-later

package sqlengine_test

import (
	"strings"
	"testing"

	"github.com/cepalle/shinken-go/internal/store/database/databasetest"
	"github.com/cepalle/shinken-go/internal/store/docstore/sqlengine"
)

func TestMySQL(t *testing.T) {
	t.Parallel()
	databasetest.MySQL.Run(t)
}

func TestMariaDB(t *testing.T) {
	t.Parallel()
	databasetest.MariaDB.Run(t)
}

// The error of a bad URL is shown to the administrator, and logged: it must not hold the password.
func TestOpenMySQL_BadURL(t *testing.T) {
	for _, u := range []string{"mysql://root:s3cret@db:x/shinken", "mysql://root:s3cret@db/", "mysql://root:s3cret@db/shinken?tls=none-such"} {
		if _, err := sqlengine.OpenMySQL(u, 2); err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("OpenMySQL returned %v", err)
		}
	}
}
