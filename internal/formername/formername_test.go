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

func TestImportEnv(t *testing.T) {
	// Setenv first, so that the test cleans what ImportEnv sets.
	t.Setenv("NEZUBAN_FORMER_ONE", "")
	if err := os.Unsetenv("NEZUBAN_FORMER_ONE"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHINKEN_FORMER_ONE", "old=1")
	t.Setenv("SHINKEN_FORMER_TWO", "secret-old")
	t.Setenv("NEZUBAN_FORMER_TWO", "new")
	t.Setenv("SHINKEN_FORMER_OFF", "set")
	t.Setenv("NEZUBAN_FORMER_OFF", "")
	var log bytes.Buffer
	ImportEnv(slog.New(slog.NewTextHandler(&log, nil)))
	for name, want := range map[string]string{"NEZUBAN_FORMER_ONE": "old=1", "NEZUBAN_FORMER_TWO": "new", "NEZUBAN_FORMER_OFF": ""} {
		if got := os.Getenv(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if s := log.String(); !strings.Contains(s, "SHINKEN_FORMER_ONE") || !strings.Contains(s, "ignored") || strings.Contains(s, "secret-old") {
		t.Errorf("the warnings must name the variables, and not their values:\n%s", s)
	}
}

func TestStateDir(t *testing.T) {
	dir := t.TempDir()
	if got := StateDir(dir); got != ".nezuban" {
		t.Errorf("new installation: %q", got)
	}
	if err := os.Mkdir(filepath.Join(dir, ".shinken"), 0o750); err != nil {
		t.Fatal(err)
	}
	if got := StateDir(dir); got != ".shinken" {
		t.Errorf("an existing state must be kept, got %q", got)
	}
	if !IsStateDir(".shinken") || !IsStateDir(".NEZUBAN") || IsStateDir("shinken") {
		t.Error("both names of the state directory are out of the configuration")
	}
}

func TestTrimPrefix(t *testing.T) {
	for name, want := range map[string]string{
		"nezuban-scheduler-1": "scheduler-1", "shinken-scheduler-1": "scheduler-1", "scheduler-1": "scheduler-1", "other-scheduler-1": "other-scheduler-1",
	} {
		if got := TrimPrefix(name); got != want {
			t.Errorf("TrimPrefix(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestMetrics(t *testing.T) {
	const text = "# HELP nezuban_up Is nezuban_up.\n# TYPE nezuban_up gauge\nnezuban_up{a=\"nezuban_x\"} 1\ngo_goroutines 3\n"
	const old = "# HELP shinken_up Is nezuban_up.\n# TYPE shinken_up gauge\nshinken_up{a=\"nezuban_x\"} 1\n"
	if got := Metrics(text); got != text+old {
		t.Errorf("got:\n%s", got)
	}
}
