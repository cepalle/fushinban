// SPDX-License-Identifier: AGPL-3.0-or-later

package sqlengine_test

import (
	"path/filepath"
	"testing"

	"github.com/cepalle/shinken-go/internal/store/docstore"
	"github.com/cepalle/shinken-go/internal/store/docstore/enginetest"
	"github.com/cepalle/shinken-go/internal/store/docstore/sqlengine"
)

func TestSQLite(t *testing.T) {
	enginetest.Run(t, func(t *testing.T) func() docstore.Engine {
		t.Helper()
		path := filepath.Join(t.TempDir(), "shinken.db")
		return func() docstore.Engine {
			eng, err := sqlengine.OpenSQLite("sqlite:" + path)
			if err != nil {
				t.Fatal(err)
			}
			return eng
		}
	})
}
