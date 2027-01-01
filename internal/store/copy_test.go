// SPDX-License-Identifier: AGPL-3.0-or-later

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/database"
	"github.com/cepalle/fushinban/internal/store/memory"
)

func seedSourceStore(t *testing.T, ctx context.Context, src store.Store) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)

	u, err := src.CreateUser(ctx, store.User{
		Username:     "alice",
		PasswordHash: "$2a$10$examplehashvalue123456789012345678901234567890123456",
		Role:         "admin",
		DisplayName:  "Alice Admin",
		AuthSource:   "local",
	})
	if err != nil {
		t.Fatalf("CreateUser local: %v", err)
	}
	if _, err := src.SetUserContactName(ctx, u.ID, "alice-contact"); err != nil {
		t.Fatalf("SetUserContactName: %v", err)
	}
	if _, err := src.CreateOIDCUser(ctx, store.User{
		Username:    "bob",
		Role:        "operator",
		DisplayName: "Bob OIDC",
		AuthSource:  "oidc",
	}, "https://idp.example.com", "sub-bob-1"); err != nil {
		t.Fatalf("CreateOIDCUser: %v", err)
	}

	if err := src.SaveConfigSnapshot(ctx, domain.ConfigSnapshot{
		Hash:     "cfg-hash-1",
		LoadedAt: now,
	}); err != nil {
		t.Fatalf("SaveConfigSnapshot: %v", err)
	}
	if _, err := src.PutCanonicalConfigFile(ctx, store.CanonicalConfigFile{
		Path:      "hosts.cfg",
		Content:   "define host { host_name web-01 }\n",
		SHA256:    "abc123",
		UpdatedBy: "alice",
		UpdatedAt: now,
	}, ""); err != nil {
		t.Fatalf("PutCanonicalConfigFile: %v", err)
	}
	if _, err := src.SaveConfigRevision(ctx, domain.ConfigRevision{
		Path:      "hosts.cfg",
		Author:    "alice",
		Message:   "initial",
		Content:   "define host { host_name web-01 }\n",
		SHA256:    "abc123",
		CreatedAt: now,
	}); err != nil {
		t.Fatalf("SaveConfigRevision: %v", err)
	}

	if err := src.UpsertHostStatus(ctx, domain.HostStatus{
		Name:   "web-01",
		State:  domain.HostUp,
		Output: "PING OK",
	}); err != nil {
		t.Fatalf("UpsertHostStatus: %v", err)
	}
	if err := src.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName:    "web-01",
		Description: "HTTP",
		State:       domain.ServiceOK,
		Output:      "HTTP 200 OK",
	}); err != nil {
		t.Fatalf("UpsertServiceStatus: %v", err)
	}
	if err := src.UpsertComment(ctx, domain.Comment{
		ID:         "cmt-1",
		ObjectType: domain.ObjectHost,
		HostName:   "web-01",
		Author:     "alice",
		Content:    "migrated comment",
		Persistent: true,
		CreatedAt:  now,
	}); err != nil {
		t.Fatalf("UpsertComment: %v", err)
	}
	if err := src.UpsertDowntime(ctx, domain.Downtime{
		ID:         "dt-1",
		ObjectType: domain.ObjectHost,
		HostName:   "web-01",
		Author:     "alice",
		Comment:    "planned upgrade",
		StartTime:  now,
		EndTime:    now.Add(time.Hour),
		Fixed:      true,
		Active:     true,
	}); err != nil {
		t.Fatalf("UpsertDowntime: %v", err)
	}
	if err := src.UpsertAcknowledgement(ctx, domain.Acknowledgement{
		ID:          "ack-1",
		ObjectType:  domain.ObjectService,
		HostName:    "web-01",
		ServiceDesc: "HTTP",
		Author:      "alice",
		Comment:     "looking",
		Sticky:      true,
		Active:      true,
		CreatedAt:   now,
	}); err != nil {
		t.Fatalf("UpsertAcknowledgement: %v", err)
	}
	if err := src.UpsertRuntimeOverride(ctx, domain.RuntimeOverride{
		Scope:     domain.ScopeProgram,
		Attribute: domain.AttrNotifications,
		Value:     "1",
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("UpsertRuntimeOverride: %v", err)
	}
	if err := src.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType:  domain.ObjectService,
		HostName:    "web-01",
		ServiceDesc: "HTTP",
		State:       "CRITICAL",
		StateType:   domain.StateHard,
		Output:      "500",
		OccurredAt:  now.Add(-2 * time.Minute),
	}); err != nil {
		t.Fatalf("AppendStateHistory: %v", err)
	}
	if err := src.AppendNotification(ctx, store.NotificationLogEntry{
		ObjectType:  domain.ObjectService,
		HostName:    "web-01",
		ServiceDesc: "HTTP",
		ContactName: "alice-contact",
		State:       "CRITICAL",
		Output:      "500",
		OccurredAt:  now.Add(-time.Minute),
	}); err != nil {
		t.Fatalf("AppendNotification: %v", err)
	}
	if err := src.AppendAudit(ctx, "alice", "COMMENT", "web-01", json.RawMessage(`{"ok":true}`)); err != nil {
		t.Fatalf("AppendAudit: %v", err)
	}
	if err := src.InsertPerfdata(ctx, []domain.PerfdataPoint{
		{HostName: "web-01", ServiceDesc: "HTTP", Metric: "latency", Value: 12.5, UOM: "ms", Time: now.Add(-time.Minute)},
		{HostName: "web-01", ServiceDesc: "HTTP", Metric: "latency", Value: 14.0, UOM: "ms", Time: now},
	}); err != nil {
		t.Fatalf("InsertPerfdata: %v", err)
	}
}

func TestCopy_RoundTripSQLiteToSQLite(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	srcURL := "sqlite:" + filepath.ToSlash(filepath.Join(dir, "src.db"))
	dstURL := "sqlite:" + filepath.ToSlash(filepath.Join(dir, "dst.db"))

	openDB := func(rawURL string) store.Store {
		t.Helper()
		db, err := database.Of(rawURL)
		if err != nil {
			t.Fatalf("database.Of(%q): %v", rawURL, err)
		}
		st, err := db.Open(ctx, rawURL, database.Options{AutoMigrate: true})
		if err != nil {
			t.Fatalf("open %q: %v", rawURL, err)
		}
		return st
	}

	src := openDB(srcURL)
	defer src.Close()
	seedSourceStore(t, ctx, src)

	dst := openDB(dstURL)
	defer dst.Close()

	rep, err := store.Copy(ctx, src, dst, store.CopyOptions{})
	if err != nil {
		t.Fatalf("store.Copy: %v", err)
	}
	if rep.Users != 2 || rep.Hosts != 1 || rep.Services != 1 || rep.Comments != 1 ||
		rep.Downtimes != 1 || rep.Acknowledgements != 1 || rep.Overrides != 1 ||
		rep.ConfigFiles != 1 || rep.ConfigRevisions != 1 ||
		rep.StateHistory != 1 || rep.Notifications != 1 || rep.AuditEntries != 1 ||
		rep.PerfdataPoints != 2 {
		t.Fatalf("unexpected copy report: %+v", rep)
	}

	// Verify local password hash + contact binding + OIDC identity survived.
	alice, err := dst.GetUserByUsername(ctx, "alice")
	if err != nil {
		t.Fatalf("dst GetUserByUsername(alice): %v", err)
	}
	if alice.PasswordHash == "" || alice.ContactName != "alice-contact" {
		t.Errorf("alice not preserved: hash=%q contact=%q", alice.PasswordHash, alice.ContactName)
	}
	bob, err := dst.GetUserByOIDC(ctx, "https://idp.example.com", "sub-bob-1")
	if err != nil || bob.Username != "bob" {
		t.Errorf("bob OIDC not preserved: user=%+v err=%v", bob, err)
	}

	// Verify non-empty guard refuses a second copy without --force, and succeeds with --force.
	if _, err := store.Copy(ctx, src, dst, store.CopyOptions{}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("second copy without Force: err = %v, want ErrConflict", err)
	}
	rep2, err := store.Copy(ctx, src, dst, store.CopyOptions{Force: true, SkipHistory: true, SkipPerfdata: true})
	if err != nil {
		t.Fatalf("second copy with Force: %v", err)
	}
	if rep2.UsersSkipped != 2 || rep2.StateHistory != 0 || rep2.PerfdataPoints != 0 {
		t.Errorf("unexpected force copy report: %+v", rep2)
	}
}

func TestCopy_MemoryToMemorySkipOptions(t *testing.T) {
	ctx := context.Background()
	src, dst := memory.New(), memory.New()
	seedSourceStore(t, ctx, src)

	rep, err := store.Copy(ctx, src, dst, store.CopyOptions{SkipHistory: true, SkipPerfdata: true})
	if err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if rep.Hosts != 1 || rep.Services != 1 || rep.StateHistory != 0 || rep.PerfdataPoints != 0 {
		t.Fatalf("unexpected report: %+v", rep)
	}
}

func TestCopy_PreservesAuditTimestampTokenVersionFencingEpochsAndHourlyRollups(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	srcURL := "sqlite:" + filepath.ToSlash(filepath.Join(dir, "src2.db"))
	dstURL := "sqlite:" + filepath.ToSlash(filepath.Join(dir, "dst2.db"))

	openDB := func(rawURL string) store.Store {
		t.Helper()
		db, err := database.Of(rawURL)
		if err != nil {
			t.Fatalf("database.Of(%q): %v", rawURL, err)
		}
		st, err := db.Open(ctx, rawURL, database.Options{AutoMigrate: true})
		if err != nil {
			t.Fatalf("open %q: %v", rawURL, err)
		}
		return st
	}

	src := openDB(srcURL)
	defer src.Close()
	seedSourceStore(t, ctx, src)

	// 1. Bump alice's TokenVersion to 3 so we prove revoked tokens cannot resurrect after copy.
	aliceSrc, err := src.GetUserByUsername(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := src.BumpUserTokenVersion(ctx, aliceSrc.ID); err != nil {
			t.Fatal(err)
		}
	}

	// 2. Write a historical audit entry 10 days ago via AuditEntryWriter.
	oldAuditTime := time.Now().UTC().Truncate(time.Second).Add(-10 * 24 * time.Hour)
	aw, ok := src.(store.AuditEntryWriter)
	if !ok {
		t.Fatal("src store does not implement store.AuditEntryWriter")
	}
	if err := aw.PutAuditEntry(ctx, domain.AuditEntry{
		Actor:      "hist-admin",
		Action:     "HISTORICAL_ACTION",
		Target:     "web-01",
		Details:    json.RawMessage(`{"age":"10d"}`),
		OccurredAt: oldAuditTime,
	}); err != nil {
		t.Fatalf("PutAuditEntry: %v", err)
	}

	// 3. Advance leader and scheduler fencing epochs on src (and release lease so src is quiescent).
	if _, _, err := src.AcquireOrRenewLease(ctx, "arbiter:leader", "arb-1", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := src.ReleaseLease(ctx, "arbiter:leader", "arb-1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := src.AcquireOrRenewLease(ctx, "arbiter:leader", "arb-2", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := src.ReleaseLease(ctx, "arbiter:leader", "arb-2"); err != nil {
		t.Fatal(err)
	}
	if err := src.UpsertDaemon(ctx, domain.DaemonInfo{
		Name: "sched-copy", Role: domain.RoleScheduler, Active: true, Healthy: true, LastHeartbeat: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := src.SaveBrokCursor(ctx, store.BrokCursor{
		SchedulerName:  "sched-copy",
		SchedulerEpoch: 9,
		LastSeq:        42,
		UpdatedAt:      time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	srcLeader, srcSched, err := src.MaxFencingEpochs(ctx)
	if err != nil || srcLeader < 2 || srcSched < 9 {
		t.Fatalf("unexpected src MaxFencingEpochs: leader=%d sched=%d err=%v", srcLeader, srcSched, err)
	}

	// 4. Seed >24h raw perfdata and roll up into hourly buckets so both raw and hourly copy cleanly.
	oldHour := time.Now().UTC().Truncate(time.Hour).Add(-48 * time.Hour)
	if err := src.InsertPerfdata(ctx, []domain.PerfdataPoint{
		{HostName: "web-01", ServiceDesc: "HTTP", Metric: "latency", Value: 100, UOM: "ms", Time: oldHour.Add(10 * time.Minute)},
		{HostName: "web-01", ServiceDesc: "HTTP", Metric: "latency", Value: 200, UOM: "ms", Time: oldHour.Add(20 * time.Minute)},
	}); err != nil {
		t.Fatal(err)
	}
	pol := store.DefaultRetentionPolicy()
	pol.PerfdataDays = 30
	pol.HourlyRollupDays = 90
	pol.BackfillRollups = true
	if _, err := src.RunRetentionMaintenance(ctx, pol); err != nil {
		t.Fatal(err)
	}

	dst := openDB(dstURL)
	defer dst.Close()

	rep, err := store.Copy(ctx, src, dst, store.CopyOptions{})
	if err != nil {
		t.Fatalf("store.Copy: %v", err)
	}
	if rep.PerfdataPoints != 4 {
		t.Fatalf("expected 4 raw perfdata points copied (2 recent + 2 from 48h ago), got %d", rep.PerfdataPoints)
	}
	if rep.HourlyRollups < 1 {
		t.Fatalf("expected >= 1 hourly rollup copied, got %d", rep.HourlyRollups)
	}

	// Verify TokenVersion preserved.
	aliceDst, err := dst.GetUserByUsername(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	verDst, err := dst.GetUserTokenVersion(ctx, aliceDst.ID)
	if err != nil || verDst != 3 {
		t.Fatalf("expected destination alice TokenVersion=3, got %d err=%v", verDst, err)
	}

	// Verify historical audit OccurredAt preserved (NOT overwritten with NOW()).
	audits, err := dst.ListAudit(ctx, store.HistoryFilter{Query: "HISTORICAL_ACTION", Limit: 10})
	if err != nil || len(audits) != 1 {
		t.Fatalf("dst ListAudit HISTORICAL_ACTION: len=%d err=%v", len(audits), err)
	}
	if diff := audits[0].OccurredAt.Sub(oldAuditTime).Abs(); diff > time.Second {
		t.Fatalf("audit OccurredAt was not preserved: got %v want %v (diff=%v)", audits[0].OccurredAt, oldAuditTime, diff)
	}

	// Verify HA fencing epochs and brok cursor preserved/advanced on dst.
	dstLeader, dstSched, err := dst.MaxFencingEpochs(ctx)
	if err != nil || dstLeader < srcLeader || dstSched < srcSched {
		t.Fatalf("dst MaxFencingEpochs=(%d,%d) < src=(%d,%d) err=%v", dstLeader, dstSched, srcLeader, srcSched, err)
	}
	cur, err := dst.GetBrokCursor(ctx, "sched-copy")
	if err != nil || cur.SchedulerEpoch != 9 || cur.LastSeq != 42 {
		t.Fatalf("dst brok cursor mismatch: %+v err=%v", cur, err)
	}

	// Verify both raw points (48h ago) AND hourly rollup survived without distortion.
	raw48h, err := dst.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: "web-01", ServiceDesc: "HTTP", Metric: "latency",
		From: oldHour, To: oldHour.Add(time.Hour),
	})
	if err != nil || len(raw48h) != 2 || raw48h[0].Value != 100 || raw48h[1].Value != 200 {
		t.Fatalf("dst raw 48h perfdata distorted: %+v err=%v", raw48h, err)
	}
	hourly48h, err := dst.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: "web-01", ServiceDesc: "HTTP", Metric: "latency",
		From: oldHour.Add(-time.Hour), To: oldHour.Add(26 * time.Hour),
	})
	if err != nil || len(hourly48h) != 1 || hourly48h[0].Value != 150 {
		t.Fatalf("dst hourly 48h rollup mismatch (want avg=150): %+v err=%v", hourly48h, err)
	}
}

func TestCopy_ActiveLeaseGuardAndMultiPageStreaming(t *testing.T) {
	ctx := context.Background()
	src, dst := memory.New(), memory.New()
	defer src.Close()
	defer dst.Close()

	// Seed 520 notifications and 520 audit entries (> copyPageSize=500) to exercise multi-page streaming.
	base := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Hour)
	aw := store.AuditEntryWriter(src)
	for i := range 520 {
		ts := base.Add(time.Duration(i) * time.Second)
		if err := src.AppendNotification(ctx, store.NotificationLogEntry{
			ObjectType: domain.ObjectHost, HostName: "h-stream", ContactName: "ops",
			State: "DOWN", Output: "msg", OccurredAt: ts,
		}); err != nil {
			t.Fatal(err)
		}
		if err := aw.PutAuditEntry(ctx, domain.AuditEntry{
			Actor: "ops", Action: "STREAM", Target: "h-stream",
			Details: json.RawMessage(`{}`), OccurredAt: ts,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Active lease on source must refuse without Force.
	if _, held, err := src.AcquireOrRenewLease(ctx, "arbiter:leader", "live-arbiter", time.Minute); err != nil || !held {
		t.Fatalf("AcquireOrRenewLease: held=%v err=%v", held, err)
	}
	if _, err := store.Copy(ctx, src, dst, store.CopyOptions{}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("Copy with active lease without Force expected ErrConflict, got %v", err)
	}

	// With Force: true, copy succeeds, records a warning, and streams all 520 rows per table.
	rep, err := store.Copy(ctx, src, dst, store.CopyOptions{Force: true})
	if err != nil {
		t.Fatalf("Copy with Force: %v", err)
	}
	if rep.Notifications != 520 || rep.AuditEntries != 520 {
		t.Fatalf("expected 520 notifications and 520 audit entries streamed, got %+v", rep)
	}
	if len(rep.Warnings) == 0 {
		t.Fatalf("expected active-lease warning in CopyReport.Warnings, got none")
	}
}
