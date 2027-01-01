// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/database"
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

func TestRunDBCopy_TextSummaryAndWarnings(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	srcURL := "sqlite:" + filepath.ToSlash(filepath.Join(dir, "src-text.db"))
	dstURL := "sqlite:" + filepath.ToSlash(filepath.Join(dir, "dst-text.db"))

	db, err := database.Of(srcURL)
	if err != nil {
		t.Fatalf("database.Of: %v", err)
	}
	src, err := db.Open(ctx, srcURL, database.Options{AutoMigrate: true})
	if err != nil {
		t.Fatalf("open src: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	if err := src.UpsertHostStatus(ctx, domain.HostStatus{Name: "srv-1", State: domain.HostUp, Output: "UP"}); err != nil {
		t.Fatal(err)
	}
	if _, err := src.SaveSavedView(ctx, store.SavedView{ID: "sv-1", Name: "Ops", Kind: "portal", Owner: "alice"}); err != nil {
		t.Fatal(err)
	}
	if err := src.UpsertSLADailyRollups(ctx, []store.SLADailyRollup{{
		Day: now.Truncate(24 * time.Hour), ObjectType: domain.ObjectHost, HostName: "srv-1", TotalSeconds: 86400, AvailableSeconds: 86400,
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := src.SaveConfigDraft(ctx, store.ConfigDraft{
		ID: "dr-1", Title: "Add host", Author: "alice", Status: "draft",
		Changes: []store.ConfigDraftChange{{Path: "hosts/new.cfg", Action: "upsert", Content: "define host {}"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := src.SaveCollectorRun(ctx, store.CollectorRun{
		ID: "cr-1", SourceName: "cmdb", SourceType: "http", Status: "ok", StartedAt: now, CompletedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	oldHour := now.Truncate(time.Hour).Add(-48 * time.Hour)
	if err := src.InsertPerfdata(ctx, []domain.PerfdataPoint{
		{HostName: "srv-1", Metric: "rta", Value: 5, UOM: "ms", Time: oldHour.Add(5 * time.Minute)},
	}); err != nil {
		t.Fatal(err)
	}
	pol := store.DefaultRetentionPolicy()
	pol.PerfdataDays = 30
	pol.BackfillRollups = true
	if _, err := src.RunRetentionMaintenance(ctx, pol); err != nil {
		t.Fatal(err)
	}
	// Hold an active lease on source so --force triggers a WARNING line on stderr.
	if _, _, err := src.AcquireOrRenewLease(ctx, "arbiter:leader", "running-arbiter", time.Minute); err != nil {
		t.Fatal(err)
	}
	src.Close()

	var stdout, stderr bytes.Buffer
	if err := run([]string{"db-copy", "--from", srcURL, "--to", dstURL, "--force"}, &stdout, &stderr); err != nil {
		t.Fatalf("db-copy text mode failed: %v (stderr=%s)", err, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{
		"hourly_rollups=1",
		"saved_views=1",
		"sla_daily_rollups=1",
		"config_drafts=1",
		"collector_runs=1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("text summary missing %q: %s", want, out)
		}
	}
	if !strings.Contains(stderr.String(), "WARNING:") || !strings.Contains(stderr.String(), "arbiter:leader") {
		t.Errorf("expected active lease warning on stderr, got %q", stderr.String())
	}
}
