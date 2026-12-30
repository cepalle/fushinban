// SPDX-License-Identifier: AGPL-3.0-or-later

package poller

import (
	"testing"
)

func TestWave5_AdaptiveWorkersBounds(t *testing.T) {
	d, err := New(Options{
		Name:              "p-adapt",
		MinWorkers:        2,
		MaxWorkers:        6,
		ProcessesByWorker: 2,
	})
	if err != nil {
		t.Fatalf("poller.New: %v", err)
	}
	if got := d.CurrentWorkers(); got != 2 {
		t.Fatalf("initial CurrentWorkers = %d, want 2", got)
	}
	d.adjustWorkers(2, 2)
	if got := d.CurrentWorkers(); got != 4 {
		t.Fatalf("after full batch CurrentWorkers = %d, want 4", got)
	}
	d.adjustWorkers(4, 4)
	d.adjustWorkers(6, 6)
	if got := d.CurrentWorkers(); got != 6 {
		t.Fatalf("expected capped at MaxWorkers=6, got %d", got)
	}
	for range 10 {
		d.adjustWorkers(0, 6)
	}
	if got := d.CurrentWorkers(); got != 2 {
		t.Fatalf("expected floored at MinWorkers=2, got %d", got)
	}
}
