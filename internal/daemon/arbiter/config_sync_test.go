// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

const (
	syncMain = "cfg_dir=hosts\ndefine command {\n  command_name chk\n  command_line builtin://check_dummy 0 OK\n}\n"
	syncHost = "define host {\n  host_name NAME\n  address 10.0.0.1\n  check_command chk\n}\n"
)

func hostCfg(name string) string { return strings.ReplaceAll(syncHost, "NAME", name) }

type syncBench struct {
	t  *testing.T
	st *haMemoryStore
}

func (b *syncBench) dir(files map[string]string) string {
	b.t.Helper()
	dir := b.t.TempDir()
	for name, content := range files {
		b.write(dir, name, content)
	}
	return dir
}

func (b *syncBench) write(dir, name, content string) {
	b.t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		b.t.Fatal(err)
	}
}

// run starts an Arbiter on dir, lets it lead for a while, and stops it.
func (b *syncBench) run(name, dir string, during func(*Daemon)) {
	b.t.Helper()
	arb, err := New(Options{Name: name, ConfigDir: dir, Store: b.st, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		b.t.Fatalf("start %s: %v", name, err)
	}
	arb.Reconcile(context.Background())
	if !arb.Active() {
		b.t.Fatalf("%s is not the leader", name)
	}
	if during != nil {
		during(arb)
	}
	arb.releaseLeaderLease(context.Background())
}

// want checks the content of files both on disk and in the database; "" means absent.
func (b *syncBench) want(dir string, files map[string]string) {
	b.t.Helper()
	for name, content := range files {
		raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			b.t.Fatal(err)
		}
		if string(raw) != content {
			b.t.Errorf("%s on disk = %q, want %q", name, raw, content)
		}
		recorded := ""
		f, err := b.st.GetCanonicalConfigFile(context.Background(), name)
		if err == nil {
			recorded = f.Content
		} else if !errors.Is(err, store.ErrNotFound) {
			b.t.Fatal(err)
		}
		if recorded != content {
			b.t.Errorf("%s in the database = %q, want %q", name, recorded, content)
		}
	}
}

func (b *syncBench) wantBackup(dir, name, content string) {
	b.t.Helper()
	found, err := filepath.Glob(filepath.Join(dir, StateDirName, "backup", "*", filepath.FromSlash(name)+".bak"))
	if err != nil || len(found) != 1 {
		b.t.Fatalf("copies of %s kept aside = %v (%v), want 1", name, found, err)
	}
	if raw, err := os.ReadFile(found[0]); err != nil || string(raw) != content {
		b.t.Fatalf("copy of %s = %q (%v), want %q", name, raw, err, content)
	}
}

func newSyncBench(t *testing.T) (*syncBench, string) {
	t.Helper()
	b := &syncBench{t: t, st: newHAMemoryStore()}
	dir := b.dir(map[string]string{"shinken.cfg": syncMain, "hosts/a.cfg": hostCfg("a"), "hosts/b.cfg": hostCfg("b"), "hosts/c.cfg": hostCfg("c")})
	b.run("arb-1", dir, nil)
	b.want(dir, map[string]string{"shinken.cfg": syncMain, "hosts/a.cfg": hostCfg("a")})
	return b, dir
}

func TestConfigSync_ChangesMadeWhileStoppedAreKept(t *testing.T) {
	b, dir := newSyncBench(t)
	b.write(dir, "hosts/a.cfg", hostCfg("a2"))
	b.write(dir, "hosts/new.cfg", hostCfg("new"))
	if err := os.Remove(filepath.Join(dir, "hosts", "b.cfg")); err != nil {
		t.Fatal(err)
	}
	b.run("arb-1", dir, func(arb *Daemon) {
		if got := len(arb.snapshot.Load().hosts); got != 3 {
			t.Errorf("%d hosts loaded, want a2, c and new", got)
		}
	})
	after := map[string]string{"hosts/a.cfg": hostCfg("a2"), "hosts/new.cfg": hostCfg("new"), "hosts/b.cfg": "", "hosts/c.cfg": hostCfg("c")}
	b.want(dir, after)
	b.run("arb-1", dir, nil)
	b.want(dir, after)
}

func TestConfigSync_OldCopyFollowsTheDatabase(t *testing.T) {
	b, dir := newSyncBench(t)
	other := b.dir(nil)
	b.run("arb-2", other, func(arb *Daemon) {
		for name, content := range map[string]string{"hosts/a.cfg": hostCfg("a2"), "hosts/new.cfg": hostCfg("new")} {
			if _, err := arb.SaveConfigFile(context.Background(), saveReq(name, content)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := arb.DeleteConfigFile(context.Background(), "hosts/b.cfg"); err != nil {
			t.Fatal(err)
		}
	})
	b.run("arb-1", dir, nil)
	b.want(dir, map[string]string{"hosts/a.cfg": hostCfg("a2"), "hosts/new.cfg": hostCfg("new"), "hosts/b.cfg": ""})
}

func TestConfigSync_BothSidesChanged(t *testing.T) {
	b, dir := newSyncBench(t)
	b.run("arb-2", b.dir(nil), func(arb *Daemon) {
		if _, err := arb.SaveConfigFile(context.Background(), saveReq("hosts/a.cfg", hostCfg("web-editor"))); err != nil {
			t.Fatal(err)
		}
	})
	b.write(dir, "hosts/a.cfg", hostCfg("mine"))
	b.run("arb-1", dir, nil)
	b.want(dir, map[string]string{"hosts/a.cfg": hostCfg("web-editor")})
	b.wantBackup(dir, "hosts/a.cfg", hostCfg("mine"))
}

func TestConfigSync_InvalidChangeDoesNotStopTheArbiter(t *testing.T) {
	b, dir := newSyncBench(t)
	b.write(dir, "hosts/a.cfg", "define host {\n  host_name")
	b.run("arb-1", dir, nil)
	b.want(dir, map[string]string{"hosts/a.cfg": hostCfg("a")})
	b.wantBackup(dir, "hosts/a.cfg", "define host {\n  host_name")
}

func TestConfigSync_DirectoryNeverSynchronized(t *testing.T) {
	b, _ := newSyncBench(t)
	dir := b.dir(map[string]string{"shinken.cfg": syncMain, "hosts/a.cfg": hostCfg("image"), "hosts/old.cfg": hostCfg("old")})
	b.run("arb-1", dir, nil)
	b.want(dir, map[string]string{"hosts/a.cfg": hostCfg("a"), "hosts/b.cfg": hostCfg("b"), "hosts/old.cfg": ""})
	b.wantBackup(dir, "hosts/a.cfg", hostCfg("image"))
	b.wantBackup(dir, "hosts/old.cfg", hostCfg("old"))
}

func TestConfigSync_MainFileIsNeverDeleted(t *testing.T) {
	b, dir := newSyncBench(t)
	if err := os.Remove(filepath.Join(dir, "shinken.cfg")); err != nil {
		t.Fatal(err)
	}
	b.run("arb-1", dir, nil)
	b.want(dir, map[string]string{"shinken.cfg": syncMain})
}

func TestConfigSync_EncodingAndLineEndingsAreNotChanges(t *testing.T) {
	b, dir := newSyncBench(t)
	crlf := strings.ReplaceAll(hostCfg("a"), "\n", "\r\n")
	b.write(dir, "hosts/a.cfg", crlf)
	b.run("arb-1", dir, nil)
	if raw, err := os.ReadFile(filepath.Join(dir, "hosts", "a.cfg")); err != nil || string(raw) != crlf {
		t.Fatalf("a.cfg = %q (%v), want it untouched", raw, err)
	}
}

func TestConfigSync_ReadOnlyDirectoryIsNotTouched(t *testing.T) {
	b, _ := newSyncBench(t)
	dir := b.dir(map[string]string{"shinken.cfg": syncMain, "hosts/git.cfg": hostCfg("git")})
	arb, err := New(Options{Name: "arb-1", ConfigDir: dir, Store: b.st, ReadOnlyConfig: true, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	arb.Reconcile(context.Background())
	if got := arb.snapshot.Load().hosts; len(got) != 1 || got[0].Name != "git" {
		t.Fatalf("hosts = %+v, want only those of the directory", got)
	}
	if _, err := os.Stat(filepath.Join(dir, StateDirName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("nothing may be written in a read-only directory: %v", err)
	}
}

func saveReq(path, content string) rpc.SaveConfigFileRequest {
	return rpc.SaveConfigFileRequest{Path: path, Content: content}
}
