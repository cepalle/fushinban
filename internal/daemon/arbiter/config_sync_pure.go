// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/textenc"
)

// contentHash ignores the encoding and the line endings, which the database does not keep.
func contentHash(content string) string {
	return sha256Hex([]byte(textenc.DecodeBytes([]byte(content))))
}

// configSyncPlan partitions every local and canonical path into the actions pull must take.
type configSyncPlan struct {
	stale        []string
	conflicts    []string
	edits        []string
	unknownLocal []string
}

// mainFileNames are the names of the main file, the first one found being used.
var mainFileNames = []string{"shinken.cfg", "nagios.cfg"}

// isMainConfigFile reports whether relPath matches a protected main config file name
// (shinken.cfg or nagios.cfg), case-insensitively.
func isMainConfigFile(relPath string) bool {
	for _, name := range mainFileNames {
		if strings.EqualFold(relPath, name) {
			return true
		}
	}
	return false
}

// isChangedOnDiskOnly reports whether the database still has the version both sides agreed on,
// or still ignores the file, so that the difference comes from the disk.
func isChangedOnDiskOnly(file, inDB string, isLocal, isCanonical bool, agreed map[string]string) bool {
	if agreed == nil || (!isLocal && isMainConfigFile(file)) {
		return false
	}
	last, synced := agreed[file]
	if !isCanonical {
		return !synced
	}
	return synced && contentHash(inDB) == last
}

// classifyConfigSyncPull performs a pure 3-way reconciliation between local disk contents,
// canonical database contents, and the last agreed content hashes.
// Any never-synchronized file present only on disk is returned in unknownLocal so the caller
// can evaluate loadsAlone(canonical) lazily and call resolveUnknownLocals.
func classifyConfigSyncPull(local, canonical, agreed map[string]string) configSyncPlan {
	all := make(map[string]struct{}, len(canonical)+len(local))
	for k := range canonical {
		all[k] = struct{}{}
	}
	for k := range local {
		all[k] = struct{}{}
	}

	var plan configSyncPlan
	for _, file := range slices.Sorted(maps.Keys(all)) {
		onDisk, isLocal := local[file]
		inDB, isCanonical := canonical[file]
		last, synced := agreed[file]
		switch {
		case isLocal && isCanonical && contentHash(onDisk) == contentHash(inDB):
		case isLocal && synced && contentHash(onDisk) == last:
			plan.stale = append(plan.stale, file)
		case isChangedOnDiskOnly(file, inDB, isLocal, isCanonical, agreed):
			plan.edits = append(plan.edits, file)
		case !isLocal:
			plan.stale = append(plan.stale, file)
		case isCanonical || synced:
			plan.conflicts = append(plan.conflicts, file)
		default:
			// Never synchronized, and unknown to the database: a leftover, unless the
			// configuration of the database does not work without it.
			plan.unknownLocal = append(plan.unknownLocal, file)
		}
	}
	return plan
}

// resolveUnknownLocals folds unknownLocal paths into conflicts (keeping sorted order) when
// the canonical configuration loads cleanly on its own; otherwise leaves them untouched on disk.
func resolveUnknownLocals(plan configSyncPlan, canonicalLoadsAlone bool) configSyncPlan {
	out := configSyncPlan{
		stale:     slices.Clone(plan.stale),
		conflicts: slices.Clone(plan.conflicts),
		edits:     slices.Clone(plan.edits),
	}
	if canonicalLoadsAlone && len(plan.unknownLocal) > 0 {
		out.conflicts = append(out.conflicts, plan.unknownLocal...)
		slices.Sort(out.conflicts)
	}
	return out
}

// nextAgreedMap computes the next agreed hash table after pull applies stale/conflict
// overwrites and keeps any valid disk-only edits pending upload to the database.
func nextAgreedMap(agreed, canonical map[string]string, keptEdits []string) (next map[string]string, changed bool) {
	var kept map[string]struct{}
	if len(keptEdits) > 0 {
		kept = make(map[string]struct{}, len(keptEdits))
		for _, f := range keptEdits {
			kept[f] = struct{}{}
		}
	}

	next = maps.Clone(agreed)
	for file := range next {
		if _, ok := canonical[file]; !ok {
			if _, isKept := kept[file]; !isKept {
				delete(next, file)
			}
		}
	}
	for file, content := range canonical {
		if _, isKept := kept[file]; !isKept {
			if next == nil {
				next = make(map[string]string, len(canonical))
			}
			next[file] = contentHash(content)
		}
	}
	return next, !maps.Equal(agreed, next)
}

// selectOldBackupDirs returns the oldest backup directory names to remove so at most keep
// lexicographically newest entries remain. It does not mutate names.
func selectOldBackupDirs(names []string, keep int) []string {
	if keep < 0 {
		keep = 0
	}
	if len(names) <= keep {
		return nil
	}
	sorted := slices.Clone(names)
	slices.Sort(sorted)
	return sorted[:len(sorted)-keep]
}

// validateBatchFileChanges checks pure batch preconditions on already-confined config file
// paths: non-empty batch, canonical exclusion rules, forbidden deletion of shinken.cfg, and
// duplicate target paths (case-insensitive when caseInsensitive is true).
func validateBatchFileChanges(changes []rpc.ConfigFileChange, excluded canonicalExclusions, caseInsensitive bool) error {
	if len(changes) == 0 {
		return fmt.Errorf("%w: no file to change", errInvalidConfigPath)
	}
	seen := make(map[string]struct{}, len(changes))
	for _, ch := range changes {
		if strings.TrimSpace(ch.Path) == "" {
			return fmt.Errorf("%w: path is required", errInvalidConfigPath)
		}
		if isExcludedCanonicalPath(ch.Path, excluded) {
			return fmt.Errorf("%w: %s is excluded from canonical config management", errInvalidConfigPath, ch.Path)
		}
		if ch.Delete && isMainConfigFile(ch.Path) {
			return fmt.Errorf("%w: cannot delete %s", errInvalidConfigPath, ch.Path)
		}
		key := ch.Path
		if caseInsensitive {
			key = strings.ToLower(key)
		}
		if _, dup := seen[key]; dup {
			return fmt.Errorf("%w: %s is changed twice", errInvalidConfigPath, ch.Path)
		}
		seen[key] = struct{}{}
	}
	return nil
}

// checkExpectedSHA validates optimistic concurrency preconditions against the current on-disk
// file existence and SHA-256 digest. Empty or "*" skips the check, rpc.NoFileSHA256 requires
// the file not to exist yet, and any other digest requires the file to exist with a matching
// (case-insensitive) SHA-256 hex digest.
func checkExpectedSHA(expected string, existed bool, actualSHA string, path string) error {
	switch expected = strings.TrimSpace(expected); {
	case expected == "" || expected == "*":
		return nil
	case expected == rpc.NoFileSHA256:
		if existed {
			return fmt.Errorf("%w: %s was created in the meantime", ErrConflict, path)
		}
		return nil
	case !existed || !strings.EqualFold(actualSHA, expected):
		return fmt.Errorf("%w: %s: expected sha256 %s, current %s", ErrConflict, path, expected, actualSHA)
	default:
		return nil
	}
}
