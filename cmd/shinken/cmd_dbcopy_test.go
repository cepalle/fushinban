// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/database"
)

func TestRunDBCopy_SQLiteToSQLite(t *testing.T) {
	dir := t.TempDir()
	srcURL := "sqlite:" + filepath.ToSlash(filepath.Join(dir, "src.db"))
	dstURL := "sqlite:" + filepath.ToSlash(filepath.Join(dir, "dst.db"))

	db, err := database.Of(srcURL)
	if err != nil {
		t.Fatalf("database.Of: %v", err)
	}
	src, err := db.Open(context.Background(), srcURL, database.Options{AutoMigrate: true})
	if err != nil {
		t.Fatalf("open src: %v", err)
	}
	if err := src.UpsertHostStatus(context.Background(), domain.HostStatus{Name: "srv-1", State: domain.HostUp, Output: "UP"}); err != nil {
		src.Close()
		t.Fatalf("seed host: %v", err)
	}
	src.Close()

	var stdout, stderr bytes.Buffer
	if err := run([]string{"db-copy", "--from", srcURL, "--to", dstURL, "--json"}, &stdout, &stderr); err != nil {
		t.Fatalf("db-copy failed: %v (stderr=%s)", err, stderr.String())
	}
	var rep store.CopyReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("decode JSON output %q: %v", stdout.String(), err)
	}
	if rep.Hosts != 1 {
		t.Fatalf("copied hosts = %d, want 1", rep.Hosts)
	}

	// Same URL must be rejected.
	if err := run([]string{"db-copy", "--from", srcURL, "--to", srcURL}, &stdout, &stderr); err == nil || !strings.Contains(err.Error(), "different databases") {
		t.Errorf("same URL err = %v, want different databases error", err)
	}
}
