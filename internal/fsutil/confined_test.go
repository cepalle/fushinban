// SPDX-License-Identifier: AGPL-3.0-or-later

package fsutil

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsUNCOrDevicePath(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want bool
	}{
		{`\\server\share\file`, true},
		{`\\?\C:\secret`, true},
		{`\\.\pipe\foo`, true},
		{`//server/share/file`, true},
		{`/etc/passwd`, false},
		{`relative/path.cfg`, false},
		{``, false},
		{`/`, false},
	} {
		if got := IsUNCOrDevicePath(tc.raw); got != tc.want {
			t.Errorf("IsUNCOrDevicePath(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestReadConfinedFile(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(sub, 0o750); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(sub, "secret.txt")
	if err := os.WriteFile(p, []byte("hello-world"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := ReadConfinedFile(dir, "sub/secret.txt", 1024, "secret")
	if err != nil || string(got) != "hello-world" {
		t.Fatalf("relative read failed: got=%q err=%v", string(got), err)
	}
	got, err = ReadConfinedFile(dir, p, 1024, "secret")
	if err != nil || string(got) != "hello-world" {
		t.Fatalf("absolute in-root read failed: got=%q err=%v", string(got), err)
	}
	if _, err := ReadConfinedFile("", "sub/secret.txt", 1024, "secret"); err == nil {
		t.Fatal("expected fail-closed error on empty root")
	}
	if _, err := ReadConfinedFile(dir, "../escape.txt", 1024, "secret"); err == nil {
		t.Fatal("expected traversal rejection")
	}
	if _, err := ReadConfinedFile(dir, `\\server\share\a`, 1024, "secret"); err == nil {
		t.Fatal("expected UNC rejection")
	}
	if _, err := ReadConfinedFile(dir, "sub/secret.txt", 5, "secret"); err == nil || !strings.Contains(err.Error(), "exceeds maximum size") {
		t.Fatalf("expected size limit error, got %v", err)
	}
	if _, err := ReadConfinedFile(dir, "sub", 1024, "secret"); err == nil {
		t.Fatal("expected directory rejection")
	}
}
