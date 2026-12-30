// SPDX-License-Identifier: AGPL-3.0-or-later

package reactionner

import (
	"testing"
)

func TestWave5_AdaptiveWorkersBounds(t *testing.T) {
	d, err := New(Options{
		Name:              "rx-adapt",
		MinWorkers:        2,
		MaxWorkers:        5,
		ProcessesByWorker: 2,
	})
	if err != nil {
		t.Fatalf("reactionner.New: %v", err)
	}
	if got := d.CurrentWorkers(); got != 2 {
		t.Fatalf("initial CurrentWorkers = %d, want 2", got)
	}
	d.adjustWorkers(2, 2)
	if got := d.CurrentWorkers(); got != 4 {
		t.Fatalf("after full batch CurrentWorkers = %d, want 4", got)
	}
	d.adjustWorkers(4, 4)
	if got := d.CurrentWorkers(); got != 5 {
		t.Fatalf("expected capped at MaxWorkers=5, got %d", got)
	}
	for range 10 {
		d.adjustWorkers(0, 5)
	}
	if got := d.CurrentWorkers(); got != 2 {
		t.Fatalf("expected floored at MinWorkers=2, got %d", got)
	}
}
