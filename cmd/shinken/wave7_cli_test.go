// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWave7_CLIVerifyAliasAndSchedulingSummary(t *testing.T) {
	cfgDir := filepath.Join("..", "..", "configs", "demo")

	var outV, errV bytes.Buffer
	if err := run([]string{"-v", "-s", "--config-dir", cfgDir}, &outV, &errV); err != nil {
		t.Fatalf("shinken -v -s failed: %v (stderr=%s)", err, errV.String())
	}
	got := outV.String()
	for _, want := range []string{
		"Configuration OK — zero errors.",
		"Scheduling Info Summary:",
		"Total hosts:",
		"Total services:",
		"Estimated checks/minute:",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("expected %q in output:\n%s", want, got)
		}
	}

	var outLong, errLong bytes.Buffer
	if err := run([]string{"--verify-config", "--config-dir", cfgDir}, &outLong, &errLong); err != nil {
		t.Fatalf("shinken --verify-config failed: %v (stderr=%s)", err, errLong.String())
	}
	if !strings.Contains(outLong.String(), "Configuration OK — zero errors.") {
		t.Fatalf("unexpected --verify-config output:\n%s", outLong.String())
	}
}

func TestWave7_CLIObjectsCacheAndStatusDatHelp(t *testing.T) {
	cfgDir := filepath.Join("..", "..", "configs", "demo")
	outPath := filepath.Join(t.TempDir(), "objects.cache")

	var out, errBuf bytes.Buffer
	if err := run([]string{"objects-cache", "--config-dir", cfgDir, "--output", outPath}, &out, &errBuf); err != nil {
		t.Fatalf("shinken objects-cache failed: %v (stderr=%s)", err, errBuf.String())
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read objects.cache: %v", err)
	}
	text := string(raw)
	for _, want := range []string{"define host {", "define service {", "define command {"} {
		if !strings.Contains(text, want) {
			t.Errorf("objects.cache missing %q", want)
		}
	}

	var sdOut, sdErr bytes.Buffer
	if err := run([]string{"status-dat"}, &sdOut, &sdErr); err != nil {
		t.Fatalf("shinken status-dat failed: %v", err)
	}
	if !strings.Contains(sdOut.String(), "status-dat.path") {
		t.Fatalf("unexpected status-dat output:\n%s", sdOut.String())
	}
}
