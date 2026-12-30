// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !windows

package unixsocket

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestListenReplacesOnlyASocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "live")

	// A process that was killed leaves its socket behind.
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(t.TempDir(), "x"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	left := stale.Addr().String()
	_ = stale.Close()

	for _, p := range []string{path, left} {
		ln, err := Listen(t.Context(), p)
		if err != nil {
			t.Fatalf("listen on %s: %v", p, err)
		}
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != 0o660 {
			t.Fatalf("socket %s: %v, %v", p, info, err)
		}
		_ = ln.Close()
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("socket %s is still there: %v", p, err)
		}
	}

	if err := os.WriteFile(path, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ln, err := Listen(t.Context(), path); err == nil {
		_ = ln.Close()
		t.Fatal("a regular file was replaced")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "precious" {
		t.Fatalf("the file was damaged: %q, %v", got, err)
	}
}
