// SPDX-License-Identifier: AGPL-3.0-or-later

package sqlengine_test

import (
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/store/database/databasetest"
	"github.com/cepalle/fushinban/internal/store/docstore/sqlengine"
)

func TestOracle(t *testing.T) {
	t.Parallel()
	databasetest.Oracle.Run(t)
}

func TestOpenOracle_BadURL(t *testing.T) {
	for _, u := range []string{"oracle://root:s3cret@db:x/fushinban", "oracle://root:s3cret@db/", "oracle://root:s3cret@db/fushinban?TIMEOUT=none-such"} {
		if _, err := sqlengine.OpenOracle(u, 2); err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("OpenOracle returned %v", err)
		}
	}
}
