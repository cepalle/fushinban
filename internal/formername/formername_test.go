// SPDX-License-Identifier: AGPL-3.0-or-later

package formername

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckEnv(t *testing.T) {
	var log bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&log, nil))
	t.Setenv("SHINKEN_RPC_TOKEN", "secret-old")
	t.Setenv("SHINKEN_JWT_SECRET", "secret-old")
	t.Setenv("FUSHINBAN_JWT_SECRET", "new")
	if err := CheckEnv(logger); err != nil {
		t.Errorf("a variable that is not about memory must not stop the program: %v", err)
	}
	if s := log.String(); !strings.Contains(s, "SHINKEN_RPC_TOKEN") || strings.Contains(s, "SHINKEN_JWT_SECRET") || strings.Contains(s, "secret-old") {
		t.Errorf("the warning must name the variables left, and not their values:\n%s", s)
	}
	t.Setenv("SHINKEN_DATABASE_URL", "postgres://secret-old")
	err := CheckEnv(logger)
	if err == nil || !strings.Contains(err.Error(), "SHINKEN_DATABASE_URL") || strings.Contains(err.Error(), "secret-old") {
		t.Errorf("starting without the database could send alerts twice, got %v", err)
	}
	t.Setenv("FUSHINBAN_DATABASE_URL", "")
	if err := CheckEnv(logger); err != nil {
		t.Errorf("the new name is set: %v", err)
	}
}

func TestStateDir(t *testing.T) {
	dir := t.TempDir()
	if got := StateDir(dir); got != ".fushinban" {
		t.Errorf("new installation: %q", got)
	}
	if err := os.Mkdir(filepath.Join(dir, ".shinken"), 0o750); err != nil {
		t.Fatal(err)
	}
	if got := StateDir(dir); got != ".shinken" {
		t.Errorf("an existing state must be kept, got %q", got)
	}
	if !IsStateDir(".shinken") || !IsStateDir(".FUSHINBAN") || IsStateDir("shinken") {
		t.Error("both names of the state directory are out of the configuration")
	}
}
