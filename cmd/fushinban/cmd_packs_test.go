// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
)

func TestPacksSearchInfoUninstall(t *testing.T) {
	var out, errBuf bytes.Buffer
	if err := run([]string{"packs", "search", "redis"}, &out, &errBuf); err != nil {
		t.Fatalf("packs search: %v stderr=%s", err, errBuf.String())
	}
	if !strings.Contains(out.String(), "redis") {
		t.Fatalf("expected redis in search output: %s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if err := run([]string{"packs", "info", "linux"}, &out, &errBuf); err != nil {
		t.Fatalf("packs info: %v stderr=%s", err, errBuf.String())
	}
	if !strings.Contains(out.String(), "Name:") || !strings.Contains(out.String(), "linux") {
		t.Fatalf("unexpected packs info output: %s", out.String())
	}

	cfgDir := t.TempDir()
	// Minimal valid config so install/uninstall validation passes.
	if err := os.WriteFile(filepath.Join(cfgDir, "shinken.cfg"), []byte("cfg_dir=packs\n"), 0o600); err != nil {
		t.Fatalf("write shinken.cfg: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(cfgDir, "packs"), 0o750); err != nil {
		t.Fatalf("mkdir packs: %v", err)
	}

	out.Reset()
	errBuf.Reset()
	if err := run([]string{"packs", "install", "--config-dir", cfgDir, "redis"}, &out, &errBuf); err != nil {
		t.Fatalf("packs install: %v stderr=%s", err, errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	if err := run([]string{"packs", "uninstall", "--config-dir", cfgDir, "redis"}, &out, &errBuf); err != nil {
		t.Fatalf("packs uninstall: %v stderr=%s", err, errBuf.String())
	}
	if !strings.Contains(out.String(), "Uninstalled pack") {
		t.Fatalf("unexpected packs uninstall output: %s", out.String())
	}
}

func TestNewFlagsParse(t *testing.T) {
	fs := newFlagSet("ret", &bytes.Buffer{})
	rf := addRetentionFlags(fs)
	if err := fs.Parse([]string{"--retention-output-dict-days=14"}); err != nil {
		t.Fatalf("parse retention flags: %v", err)
	}
	if got := rf.Policy().OutputDictDays; got != 14 {
		t.Fatalf("OutputDictDays=%d want 14", got)
	}
	if got := rf.PolicyForStore(false).OutputDictDays; got != 14 {
		t.Fatalf("PolicyForStore(false).OutputDictDays=%d want 14", got)
	}

	lsFS := newFlagSet("ls", &bytes.Buffer{})
	lf := addLivestatusFlags(lsFS)
	if err := lsFS.Parse([]string{"--livestatus-socket=/tmp/live.sock"}); err != nil {
		t.Fatalf("parse livestatus flags: %v", err)
	}
	if lf.SocketPath != "/tmp/live.sock" {
		t.Fatalf("SocketPath=%q want /tmp/live.sock", lf.SocketPath)
	}

	nscaFS := newFlagSet("nsca", &bytes.Buffer{})
	nf := addNSCAFlags(nscaFS)
	if err := nscaFS.Parse([]string{"--nsca-legacy-static-xor-iv"}); err != nil {
		t.Fatalf("parse nsca flags: %v", err)
	}
	if !nf.LegacyStaticXORIV {
		t.Fatal("expected LegacyStaticXORIV=true")
	}
}

func TestPacksUninstallMissingReturnsNotFound(t *testing.T) {
	cfgDir := t.TempDir()
	var out, errBuf bytes.Buffer
	err := run([]string{"packs", "uninstall", "--config-dir", cfgDir, "redis"}, &out, &errBuf)
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected domain.ErrNotFound for missing pack, got %v", err)
	}
}

func TestSNMPTrapUsersFileBounded(t *testing.T) {
	oversized := filepath.Join(t.TempDir(), "snmptrapd.conf")
	if err := os.WriteFile(oversized, bytes.Repeat([]byte("#\n"), (maxSNMPTrapUsersFileBytes/2)+16), 0o600); err != nil {
		t.Fatalf("write oversized users file: %v", err)
	}
	cfg := &snmpTrapFlags{
		Addr:      "127.0.0.1:0",
		UsersFile: oversized,
	}
	_, err := cfg.prepare()
	if err == nil || !strings.Contains(err.Error(), "exceeds maximum size") {
		t.Fatalf("expected size-cap error for oversized --snmp-trap-users-file, got %v", err)
	}
}
