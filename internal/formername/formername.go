// SPDX-License-Identifier: AGPL-3.0-or-later

// Package formername is what is left of the time when the project was called Shinken-Go. Nothing is
// read or sent under a former name any more, except where data is kept under it: the directory that
// StateDir finds, the shinken_ prefix of tables, and the shinken_broks channel of PostgreSQL.
package formername

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	envPrefix    = "FUSHINBAN_"
	oldEnvPrefix = "SHINKEN_"

	stateDir    = ".fushinban"
	oldStateDir = ".shinken"

	// OldDefaultAdminPassword is published, like the one that replaced it: neither protects anything.
	OldDefaultAdminPassword = "shinken-admin" // #nosec G101 -- refused, never used
)

// memoryVariables tell where the program finds what it remembers. Without them it would start as a
// new installation, and send again alerts that were sent already.
var memoryVariables = []string{"DATABASE_URL", "STATE_DIR", "CONFIG_DIR", "DB_ENCRYPTION_KEY"}

// CheckEnv tells which SHINKEN_* variables are left, since none is read: real Shinken has none of
// them. It is an error when the program would start without its memory. Only names are written:
// values may be passwords.
func CheckEnv(logger *slog.Logger) error {
	var left, needed []string
	for _, kv := range os.Environ() {
		old, _, _ := strings.Cut(kv, "=")
		rest, ok := strings.CutPrefix(old, oldEnvPrefix)
		if !ok || rest == "" {
			continue
		}
		if _, set := os.LookupEnv(envPrefix + rest); set {
			continue
		}
		if slices.Contains(memoryVariables, rest) {
			needed = append(needed, old)
		} else {
			left = append(left, old)
		}
	}
	slices.Sort(left)
	slices.Sort(needed)
	if len(left) > 0 {
		logger.Warn("SHINKEN_* variables are not read: those of Fushinban are called FUSHINBAN_*", "variables", left)
	}
	if len(needed) > 0 {
		return fmt.Errorf("not started, because alerts could be sent twice: %s must be renamed to FUSHINBAN_*", strings.Join(needed, ", "))
	}
	return nil
}

// IsPrivateEnv tells whether a variable, in capitals, holds a setting of the program: some are
// passwords, and the programs it starts must not get them. A former name may still hold one.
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
