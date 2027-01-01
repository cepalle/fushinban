// SPDX-License-Identifier: AGPL-3.0-or-later

package satellite

import "slices"

// spoolFileMeta describes one on-disk spool batch file for pure eviction planning.
type spoolFileMeta struct {
	path string
	size int64
}

// selectSpoolEvictions returns the oldest spool files to evict before writing an incoming
// batch of incomingBytes so the spool stays within maxBytes and maxBatches. The file
// matching inFlight is never evicted. Input sorted (oldest-first) is never mutated.
func selectSpoolEvictions(sorted []spoolFileMeta, currentBytes, incomingBytes, maxBytes int64, maxBatches int, inFlight string) []spoolFileMeta {
	fileCount := len(sorted)
	diskBytes := currentBytes
	var evict []spoolFileMeta
	for _, f := range sorted {
		needBatchEvict := maxBatches > 0 && fileCount >= maxBatches
		needByteEvict := maxBytes > 0 && diskBytes+incomingBytes > maxBytes
		if !needBatchEvict && !needByteEvict {
			break
		}
		if inFlight != "" && f.path == inFlight {
			continue
		}
		evict = append(evict, f)
		fileCount--
		if f.size > 0 {
			diskBytes -= f.size
			if diskBytes < 0 {
				diskBytes = 0
			}
		}
	}
	return evict
}

// selectOldQuarantineFiles returns the lexicographically oldest quarantine file names to
// remove so that at most keep newest entries remain. It does not mutate names.
func selectOldQuarantineFiles(names []string, keep int) []string {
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
