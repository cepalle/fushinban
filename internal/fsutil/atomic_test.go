// SPDX-License-Identifier: AGPL-3.0-or-later

package fsutil

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "sample.txt")

	if err := WriteFileAtomic(target, []byte("first"), 0o600); err != nil {
		t.Fatalf("WriteFileAtomic first: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "first" {
		t.Fatalf("ReadFile first: got=%q err=%v", got, err)
	}

	if err := WriteFileAtomic(target, []byte("second"), 0o640); err != nil {
		t.Fatalf("WriteFileAtomic second: %v", err)
	}
	got, err = os.ReadFile(target)
	if err != nil || string(got) != "second" {
		t.Fatalf("ReadFile second: got=%q err=%v", got, err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "sample.txt" {
		t.Fatalf("expected only target file left behind, got %+v", entries)
	}
}

func TestWriteFileAtomicInRoot(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	if err := WriteFileAtomicInRoot(root, "sub/nested.cfg", []byte("define host {}\n"), 0o600); err != nil {
		t.Fatalf("WriteFileAtomicInRoot: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "sub", "nested.cfg"))
	if err != nil || string(got) != "define host {}\n" {
		t.Fatalf("ReadFile nested: got=%q err=%v", got, err)
	}
	if err := WriteFileAtomicInRoot(nil, "a.cfg", []byte("x"), 0o600); err == nil {
		t.Fatal("expected error for nil root")
	}
}
