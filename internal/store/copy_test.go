// SPDX-License-Identifier: AGPL-3.0-or-later

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/database"
	"github.com/cepalle/shinken-go/internal/store/memory"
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
