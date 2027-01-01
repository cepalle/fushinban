// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/fsutil"
	"github.com/cepalle/fushinban/internal/nsca"
)

func TestFixPass2_NSCAEncryptionXORRequiresPassword(t *testing.T) {
	cfg := &nscaFlags{
		Addr:       "127.0.0.1:5667",
		Encryption: nsca.EncryptXOR,
		Password:   "",
	}
	if _, _, err := cfg.prepare(); err == nil || !strings.Contains(err.Error(), "nsca-encryption") {
		t.Fatalf("expected error for XOR encryption with empty password, got %v", err)
	}
	cfg.Password = "secret"
	if _, _, err := cfg.prepare(); err != nil {
		t.Fatalf("expected XOR encryption with non-empty password to succeed, got %v", err)
	}
}

func TestFixPass2_OIDCAllowFlagsParseAndOverrideEnv(t *testing.T) {
	t.Setenv("FUSHINBAN_OIDC_ALLOW_FORM_POST", "false")
	t.Setenv("FUSHINBAN_OIDC_ALLOW_HS256", "yes")

	fs := newFlagSet("test-oidc", &bytes.Buffer{})
	cfg := addAPIFlags(fs)
	if err := fs.Parse([]string{"--oidc-allow-form-post=true", "--oidc-allow-hs256=false"}); err != nil {
		t.Fatalf("parse flags: %v", err)
	}
	oidc := cfg.oidcConfig()
	if !oidc.AllowFormPost {
		t.Fatal("expected --oidc-allow-form-post=true to set AllowFormPost=true")
	}
	if oidc.AllowHS256 {
		t.Fatal("expected explicit --oidc-allow-hs256=false to override FUSHINBAN_OIDC_ALLOW_HS256=yes")
	}
}

func TestFixPass2_WriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "pack.cfg")
	if err := fsutil.WriteFileAtomic(target, []byte("first"), 0o600); err != nil {
		t.Fatalf("first WriteFileAtomic: %v", err)
	}
	if err := fsutil.WriteFileAtomic(target, []byte("second"), 0o600); err != nil {
		t.Fatalf("overwrite WriteFileAtomic: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "second" {
		t.Fatalf("expected 'second', got %q", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "pack.cfg" {
		t.Fatalf("expected no leftover temp files, got %+v", entries)
	}
}
