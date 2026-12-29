// SPDX-License-Identifier: AGPL-3.0-or-later

package fsm

import "testing"

// A host checked only a few times must not be called unstable because it went down once: its
// alerts would be suppressed.
func TestFlapping_CountsTheWholeWindowFromTheFirstCheck(t *testing.T) {
	const up, down = 0, 1
	run := func(states ...int) (percent float64, started int) {
		var history []int
		var flapping bool
		for _, s := range states {
			if updateFlapState(&history, s, &flapping, &percent, 0, 0) != "" {
				started++
			}
		}
		return percent, started
	}
	for _, states := range [][]int{{up, down}, {up, up, down}, {down, up}, {up, down, down, up}} {
		if percent, started := run(states...); started != 0 || percent > 15 {
			t.Errorf("states %v: %.0f%% of change, flapping=%v", states, percent, started > 0)
		}
	}
	if percent, started := run(up, down, up, down, up, down); started != 1 {
		t.Errorf("a host that changes at each check must be flapping, got %.0f%%", percent)
	}
	// Once the window is full, the result does not depend on when monitoring started.
	full := make([]int, maxFlapSamples)
	full[maxFlapSamples-1] = down
	a, _ := run(full...)
	b, _ := run(up, down)
	if a != b || a != 100*1.25/float64(maxFlapSamples-1) {
		t.Errorf("one change is worth %.2f%% with a full window and %.2f%% with a short one", a, b)
	}
}
