// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore_test

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/cryptobox"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/docstore"
	"github.com/cepalle/fushinban/internal/store/docstore/sqlengine"
)

func TestLot1c_DocstoreEncryptionRotationAndStartupGuard(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "encrypted.db")
	url := "sqlite:" + filepath.ToSlash(dbPath)

	key1 := "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	key2 := "ffeeddccbbaa99887766554433221100ffeeddccbbaa99887766554433221100"

	// 1. Open encrypted SQLite store, write secret canonical config & enc:v1: comment (D1, D4, D5).
	box1, err := cryptobox.New(key1)
	if err != nil {
		t.Fatal(err)
	}
	eng1, err := sqlengine.OpenSQLite(url)
	if err != nil {
		t.Fatal(err)
	}
	st1, err := docstore.Open(ctx, eng1, docstore.Options{Create: true, EncryptionBox: box1})
	if err != nil {
		t.Fatalf("open encrypted sqlite: %v", err)
	}
	if _, err := st1.PutCanonicalConfigFile(ctx, store.CanonicalConfigFile{
		Path: "secrets.cfg", Content: "$USER9$=ultra-secret-password",
	}, ""); err != nil {
		t.Fatal(err)
	}
	if err := st1.UpsertComment(ctx, domain.Comment{
		ID: "c1", ObjectType: domain.ObjectHost, HostName: "h1", Author: "op",
		Content: "enc:v1:hello-literal", CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	st1.Close()

	// 2. Verify raw underlying SQLite table does NOT contain the plaintext secret (D4/D5).
	rawEng, err := sqlengine.OpenSQLite(url)
	if err != nil {
		t.Fatal(err)
	}
	rawDocs, err := rawEng.Scan(ctx, docstore.Table{Name: "canonical_config"}, docstore.Range{Limit: 10})
	if err != nil || len(rawDocs) != 1 {
		t.Fatalf("raw scan canonical_config: len=%d err=%v", len(rawDocs), err)
	}
	if bytes.Contains(rawDocs[0].Body, []byte("ultra-secret-password")) {
		t.Fatal("D4/D5 failure: canonical_config stored plaintext secret on disk!")
	}
	rawEng.Close()

	// 3. Opening encrypted DB WITHOUT key MUST fail at startup (Lot 1c startup guard).
	engNoKey, err := sqlengine.OpenSQLite(url)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := docstore.Open(ctx, engNoKey, docstore.Options{Create: false}); err == nil || !strings.Contains(err.Error(), "encrypted data") {
		t.Fatalf("expected startup refusal without encryption key, got err=%v", err)
	}

	// 4. Key rotation: open with key2 + previous key1, run ReencryptAll, then open with key2 ONLY.
	boxRot, err := cryptobox.New(key2, key1)
	if err != nil {
		t.Fatal(err)
	}
	engRot, err := sqlengine.OpenSQLite(url)
	if err != nil {
		t.Fatal(err)
	}
	stRot, err := docstore.Open(ctx, engRot, docstore.Options{Create: false, EncryptionBox: boxRot})
	if err != nil {
		t.Fatalf("open rotated: %v", err)
	}
	// A service at work could lose what it writes: an alert that was sent would be sent again.
	if _, held, err := stRot.AcquireOrRenewLease(ctx, "scheduler", "s1", time.Minute); err != nil || !held {
		t.Fatalf("acquire lease: held=%v err=%v", held, err)
	}
	if _, err := stRot.ReencryptAll(ctx); err == nil || !strings.Contains(err.Error(), "stop all the services") {
		t.Fatalf("expected a refusal while a service is there, got %v", err)
	}
	if err := stRot.ReleaseLease(ctx, "scheduler", "s1"); err != nil {
		t.Fatal(err)
	}
	n, err := stRot.ReencryptAll(ctx)
	if err != nil || n == 0 {
		t.Fatalf("ReencryptAll: n=%d err=%v", n, err)
	}
	// A second ReencryptAll must skip every document already encrypted with the current key.
	n2, err := stRot.ReencryptAll(ctx)
	if err != nil || n2 != 0 {
		t.Fatalf("second ReencryptAll should skip already-current documents, got n=%d err=%v", n2, err)
	}
	stRot.Close()

	box2, err := cryptobox.New(key2)
	if err != nil {
		t.Fatal(err)
	}
	eng2, err := sqlengine.OpenSQLite(url)
	if err != nil {
		t.Fatal(err)
	}
	st2, err := docstore.Open(ctx, eng2, docstore.Options{Create: false, EncryptionBox: box2})
	if err != nil {
		t.Fatalf("open key2 only: %v", err)
	}
	defer st2.Close()

	f, err := st2.GetCanonicalConfigFile(ctx, "secrets.cfg")
	if err != nil || f.Content != "$USER9$=ultra-secret-password" {
		t.Fatalf("GetCanonicalConfigFile after rotation: got %+v err=%v", f, err)
	}
	comments, err := st2.ListComments(ctx, "", "")
	if err != nil || len(comments) != 1 || comments[0].Content != "enc:v1:hello-literal" {
		t.Fatalf("D1 literal comment after rotation: got %+v err=%v", comments, err)
	}
}
