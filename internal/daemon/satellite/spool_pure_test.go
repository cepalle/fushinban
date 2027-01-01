// SPDX-License-Identifier: AGPL-3.0-or-later

package satellite

import (
	"slices"
	"testing"
)

func TestSelectSpoolEvictions(t *testing.T) {
	files := []spoolFileMeta{
		{path: "001.spool.json", size: 100},
		{path: "002.spool.json", size: 150},
		{path: "003.spool.json", size: 200},
	}

	tests := []struct {
		name          string
		sorted        []spoolFileMeta
		currentBytes  int64
		incomingBytes int64
		maxBytes      int64
		maxBatches    int
		inFlight      string
		want          []spoolFileMeta
	}{
		{
			name:          "empty spool evicts nothing",
			sorted:        nil,
			currentBytes:  0,
			incomingBytes: 500,
			maxBytes:      400,
			maxBatches:    2,
			want:          nil,
		},
		{
			name:          "within byte and batch budgets evicts nothing",
			sorted:        files,
			currentBytes:  450,
			incomingBytes: 50,
			maxBytes:      500,
			maxBatches:    4,
			want:          nil,
		},
		{
			name:          "batch cap triggers oldest eviction",
			sorted:        files,
			currentBytes:  450,
			incomingBytes: 50,
			maxBytes:      10000,
			maxBatches:    3,
			want:          []spoolFileMeta{files[0]},
		},
		{
			name:          "byte cap evicts multiple oldest files until incoming fits",
			sorted:        files,
			currentBytes:  450,
			incomingBytes: 250,
			maxBytes:      450,
			maxBatches:    100,
			want:          []spoolFileMeta{files[0], files[1]},
		},
		{
			name:          "inFlight oldest file is skipped and subsequent oldest files evicted instead",
			sorted:        files,
			currentBytes:  450,
			incomingBytes: 200,
			maxBytes:      450,
			maxBatches:    100,
			inFlight:      "001.spool.json",
			want:          []spoolFileMeta{files[1], files[2]},
		},
		{
			name:          "single inFlight file is never evicted even when over budget",
			sorted:        []spoolFileMeta{files[0]},
			currentBytes:  100,
			incomingBytes: 200,
			maxBytes:      150,
			maxBatches:    1,
			inFlight:      "001.spool.json",
			want:          nil,
		},
		{
			name:          "diskBytes clamps at zero without underflow when file sizes exceed currentBytes",
			sorted:        files,
			currentBytes:  50,
			incomingBytes: 100,
			maxBytes:      120,
			maxBatches:    10,
			want:          []spoolFileMeta{files[0]},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			orig := slices.Clone(tc.sorted)
			got := selectSpoolEvictions(tc.sorted, tc.currentBytes, tc.incomingBytes, tc.maxBytes, tc.maxBatches, tc.inFlight)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("selectSpoolEvictions = %+v, want %+v", got, tc.want)
			}
			if !slices.Equal(tc.sorted, orig) {
				t.Fatalf("input sorted slice mutated")
			}
		})
	}
}

func TestSelectOldQuarantineFiles(t *testing.T) {
	tests := []struct {
		name  string
		names []string
		keep  int
		want  []string
	}{
		{
			name:  "nil returns nil",
			names: nil,
			keep:  64,
			want:  nil,
		},
		{
			name:  "below keep returns nil",
			names: []string{"b.quarantine", "a.quarantine"},
			keep:  3,
			want:  nil,
		},
		{
			name:  "equal to keep returns nil",
			names: []string{"b.quarantine", "a.quarantine"},
			keep:  2,
			want:  nil,
		},
		{
			name:  "unsorted names select oldest excess without mutating input",
			names: []string{"004.q", "001.q", "003.q", "002.q", "005.q"},
			keep:  2,
			want:  []string{"001.q", "002.q", "003.q"},
		},
		{
			name:  "zero or negative keep selects all sorted",
			names: []string{"z.q", "a.q"},
			keep:  -1,
			want:  []string{"a.q", "z.q"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			orig := slices.Clone(tc.names)
			got := selectOldQuarantineFiles(tc.names, tc.keep)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("selectOldQuarantineFiles = %v, want %v", got, tc.want)
			}
			if !slices.Equal(tc.names, orig) {
				t.Fatalf("input names mutated: got %v, want %v", tc.names, orig)
			}
		})
	}
}
