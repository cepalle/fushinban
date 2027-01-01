// SPDX-License-Identifier: AGPL-3.0-or-later

// Package formername lets an installation made when the project was called Shinken-Go keep working
// under its new name. What it accepts from before the change is all here, or uses it.
//
// Some names were kept for good, because data is stored or exchanged under them: the shinken_ prefix
// of tables, the shinken_broks channel of PostgreSQL, and the X-Shinken-* headers between daemons.
package formername

import (
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	envPrefix    = "FUSHINBAN_"
	oldEnvPrefix = "SHINKEN_"

	metricPrefix    = "fushinban_"
	oldMetricPrefix = "shinken_"

	stateDir    = ".fushinban"
	oldStateDir = ".shinken"

	// OldDefaultAdminPassword is published, like the one that replaced it: neither protects anything.
	OldDefaultAdminPassword = "shinken-admin" // #nosec G101 -- refused, never used
)

// ImportEnv gives the SHINKEN_* variables their new name, unless the new one is set too. It has to
// run before anything reads a variable.
func ImportEnv(logger *slog.Logger) {
	var used, ignored []string
	for _, kv := range os.Environ() {
		old, value, _ := strings.Cut(kv, "=")
		rest, ok := strings.CutPrefix(old, oldEnvPrefix)
		if !ok || rest == "" {
			continue
		}
		if current, set := os.LookupEnv(envPrefix + rest); set {
			if current != value {
				ignored = append(ignored, old)
			}
			continue
		}
		if err := os.Setenv(envPrefix+rest, value); err != nil {
			logger.Error("cannot read a variable under its former name", "variable", old, "err", err)
			continue
		}
		used = append(used, old)
	}
	slices.Sort(used)
	slices.Sort(ignored)
	if len(used) > 0 {
		logger.Warn("SHINKEN_* variables still work, but are now called FUSHINBAN_*: rename them", "variables", used)
	}
	if len(ignored) > 0 {
		logger.Warn("these SHINKEN_* variables are ignored, because the FUSHINBAN_* one has another value", "variables", ignored)
	}
}

// IsPrivateEnv tells whether a variable, in capitals, holds a setting of the program: some are
// passwords, and the programs it starts must not get them.
func IsPrivateEnv(name string) bool {
	return strings.HasPrefix(name, envPrefix) || strings.HasPrefix(name, oldEnvPrefix)
}

// StateDir returns the directory, inside that of the configuration, for what daemons must remember
// across restarts. An installation that has one under the former name keeps it: it tells which alerts
// were sent, and starting from an empty one could send them twice.
func StateDir(configDir string) string {
	for _, name := range []string{stateDir, oldStateDir} {
		if info, err := os.Stat(filepath.Join(configDir, name)); err == nil && info.IsDir() {
			return name
		}
	}
	return stateDir
}

// IsStateDir tells whether a directory has the name of StateDir. Nothing in it is configuration.
func IsStateDir(name string) bool {
	return strings.EqualFold(name, stateDir) || strings.EqualFold(name, oldStateDir)
}

// TrimPrefix removes the name of the project from that of a daemon, as in the certificate of
// fushinban-scheduler-1.
func TrimPrefix(name string) string {
	if rest, ok := strings.CutPrefix(name, "fushinban-"); ok {
		return rest
	}
	return strings.TrimPrefix(name, "shinken-")
}

// Metrics adds to metrics, in the format of Prometheus, a copy of those of the program under their
// former name, so that alerts set on them still work.
func Metrics(text string) string {
	var out strings.Builder
	out.WriteString(text)
	for line := range strings.Lines(text) {
		name := strings.TrimPrefix(strings.TrimPrefix(line, "# HELP "), "# TYPE ")
		if rest, ok := strings.CutPrefix(name, metricPrefix); ok {
			out.WriteString(strings.TrimSuffix(line, name))
			out.WriteString(oldMetricPrefix)
			out.WriteString(rest)
		}
	}
	return out.String()
}
