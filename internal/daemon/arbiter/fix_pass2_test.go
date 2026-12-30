// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

func TestArbiter_GetConfigFileEnforcesExclusion(t *testing.T) {
	dir := writeMinimalCfgDir(t)
	if err := os.WriteFile(filepath.Join(dir, "secrets.cfg"), []byte("# secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	arb, err := New(Options{
		Name:      "arb-excl",
		ConfigDir: dir,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		ExcludeCanonicalFiles: []string{
			"secrets.cfg",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := arb.GetConfigFile("secrets.cfg"); !errors.Is(err, errInvalidConfigPath) {
		t.Fatalf("expected errInvalidConfigPath for excluded file in GetConfigFile, got %v", err)
	}
}

func TestArbiter_RejectExternalStagingIncludesRecursively(t *testing.T) {
	stageDir := t.TempDir()
	subDir := filepath.Join(stageDir, "sub")
	if err := os.MkdirAll(subDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stageDir, "shinken.cfg"), []byte("cfg_file=sub/inner.cfg\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "inner.cfg"), []byte("resource_file=../../outside.cfg\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := collectVirtualConfigFiles(stageDir, fileOverlay{}); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected recursive virtual include check to reject external path in sub-config with ErrValidation, got %v", err)
	}
}

func TestArbiter_DeleteConfigFileRejectsInvalidLeaderEpochQuery(t *testing.T) {
	dir := writeMinimalCfgDir(t)
	arb, err := New(Options{
		Name:      "arb-del-ep",
		ConfigDir: dir,
		Token:     "tok",
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodDelete, "/rpc/files?path=extra/a.cfg&leader_epoch=notanumber", nil)
	req.Header.Set(rpc.TokenHeader, "tok")
	req.Header.Set(rpc.RoleHeader, string(domain.RoleBroker))
	rec := httptest.NewRecorder()
	arb.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid leader_epoch query param, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestArbiter_ReloadSurfacesCanonicalSyncError(t *testing.T) {
	dir := writeMinimalCfgDir(t)
	st := newHAMemoryStore()
	st.setListCanonicalErr(store.ErrLeaseNotHeld)
	arb, err := New(Options{
		Name:      "arb-sync-err",
		ConfigDir: dir,
		Store:     st,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	arb.mu.Lock()
	arb.setActiveLocked(true)
	arb.mu.Unlock()
	origHash := arb.Topology().ConfigHash
	newHost := `
define host {
	host_name h-unsynced
	address 10.99.99.99
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`
	if err := os.WriteFile(filepath.Join(dir, "extra", "unsynced.cfg"), []byte(newHost), 0o600); err != nil {
		t.Fatal(err)
	}
	resp, reloadErr := arb.Reload(context.Background())
	if !errors.Is(reloadErr, store.ErrLeaseNotHeld) || resp.OK || !strings.Contains(resp.Message, "canonical") {
		t.Fatalf("expected Reload to surface ErrLeaseNotHeld, got resp=%+v err=%v", resp, reloadErr)
	}
	if arb.Topology().ConfigHash != origHash || arb.Topology().Counts["hosts"] != 1 {
		t.Fatalf("expected live config preserved when canonical sync fails on Reload, got hash=%s hosts=%d",
			arb.Topology().ConfigHash, arb.Topology().Counts["hosts"])
	}
}
