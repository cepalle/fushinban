// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/cryptobox"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

// A rotation must reach every encrypted value, or the ones it forgets are lost with the old key.
func TestPostgresStore_KeyRotation(t *testing.T) {
	ctx := context.Background()
	dsn, _ := openIsolatedTestSchema(t, ctx, "shinken_rotation")
	oldKey, newKey := strings.Repeat("11", 32), strings.Repeat("22", 32)
	open := func(keys ...string) *Store {
		t.Helper()
		box, err := cryptobox.New(keys[0], keys[1:]...)
		if err != nil {
			t.Fatal(err)
		}
		st, err := OpenWithOptions(ctx, dsn, OpenOptions{AutoMigrate: true, EncryptionBox: box, EncryptOutputs: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(st.Close)
		return st
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().UTC()
	st := open(oldKey)
	_, err := st.PutCanonicalConfigFile(ctx, store.CanonicalConfigFile{Path: "a.cfg", Content: "secret"}, "")
	must(err)
	must(st.UpsertComment(ctx, domain.Comment{ID: "c1", ObjectType: domain.ObjectHost, HostName: "h", Content: "secret", CreatedAt: now}))
	must(st.UpsertDowntime(ctx, domain.Downtime{ID: "d1", ObjectType: domain.ObjectHost, HostName: "h", Comment: "secret", StartTime: now, EndTime: now.Add(time.Hour), CreatedAt: now}))
	must(st.AppendAudit(ctx, "op", "ACT", "x", json.RawMessage(`{"v":"secret"}`)))
	must(st.SaveConfigSnapshot(ctx, domain.ConfigSnapshot{Hash: "abc", RawSummary: json.RawMessage(`{"v":"secret"}`)}))
	must(st.SaveDiscoveryRun(ctx, domain.DiscoveryRun{ID: "r1", GeneratedCfg: "secret"}))
	must(st.SaveCollectorRun(ctx, store.CollectorRun{ID: "k1", SourceName: "s", SourceType: "ldap", Status: "ok", Details: json.RawMessage(`{"v":"secret"}`)}))
	_, err = st.SaveConfigDraft(ctx, store.ConfigDraft{ID: "w1", Title: "t", Author: "op", Status: "draft", Changes: []store.ConfigDraftChange{{Path: "a.cfg", Action: "upsert", Content: "secret"}}})
	must(err)
	must(st.AppendStateHistory(ctx, domain.StateHistoryEntry{ObjectType: domain.ObjectHost, HostName: "h", State: "DOWN", Output: "secret", OccurredAt: now}))
	// More revisions than any list returns.
	const revisions = 1203
	enc, err := st.encryptText("secret")
	must(err)
	_, err = st.pool.Exec(ctx, "INSERT INTO config_revisions (path, content, previous_content) SELECT 'a.cfg', $1, '' FROM generate_series(1, $2)", enc, revisions)
	must(err)

	for _, c := range encryptedColumns {
		var total, sealed int
		must(st.pool.QueryRow(ctx, fmt.Sprintf("SELECT COUNT(*), COUNT(*) FILTER (WHERE %s) FROM %s", c.isEncrypted(), c.table)).Scan(&total, &sealed))
		if c.table != "acknowledgements" && c.table != "contact_downtimes" && c.column != "previous_content" && sealed == 0 {
			t.Errorf("%s.%s: nothing encrypted among %d rows, so the test proves nothing", c.table, c.column, total)
		}
	}

	// Without the old key nothing can be read: every value must survive the attempt.
	blind := open(newKey)
	n, err := blind.ReencryptAll(ctx)
	if err == nil || !strings.Contains(err.Error(), "left as they were") || n != 0 {
		t.Fatalf("a rotation without the old key must change nothing and say so, got n=%d err=%v", n, err)
	}

	rotating := open(newKey, oldKey)
	n, err = rotating.ReencryptAll(ctx)
	must(err)
	if n < revisions {
		t.Errorf("only %d values re-encrypted", n)
	}
	n, err = rotating.ReencryptAll(ctx)
	must(err)
	if n != 0 {
		t.Errorf("a second run had nothing to do, but changed %d values", n)
	}

	// The old key is gone: everything must still be there.
	after := open(newKey)
	for _, c := range encryptedColumns {
		n, bad, err := after.reencryptColumn(ctx, c)
		if err != nil || n != 0 || len(bad) != 0 {
			t.Errorf("%s.%s is not entirely under the new key: %d to encrypt, unreadable %v, err %v", c.table, c.column, n, bad, err)
		}
	}
	drafts, err := after.ListConfigDrafts(ctx, "", "")
	must(err)
	if len(drafts) != 1 || drafts[0].Changes[0].Content != "secret" {
		t.Errorf("draft lost: %+v", drafts)
	}
	comments, err := after.ListComments(ctx, "", "")
	must(err)
	if len(comments) != 1 || comments[0].Content != "secret" {
		t.Errorf("comment lost: %+v", comments)
	}
	history, err := after.ListStateHistory(ctx, store.HistoryFilter{HostName: "h", Limit: 5})
	must(err)
	if len(history) != 1 || history[0].Output != "secret" {
		t.Errorf("history lost: %+v", history)
	}

	// A value written by someone else in the meantime wins.
	row := encryptedRow{key: "a.cfg", value: "what was read before"}
	if _, err := after.reencryptRow(ctx, encryptedColumns[0], "text", row); err == nil {
		t.Error("a value that changed was overwritten")
	}

	if _, err := OpenWithOptions(ctx, dsn, OpenOptions{AutoMigrate: false}); err == nil || !strings.Contains(err.Error(), "encrypted values") {
		t.Errorf("opening without a key must be refused, got %v", err)
	}
}
