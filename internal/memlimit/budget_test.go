// SPDX-License-Identifier: AGPL-3.0-or-later

package memlimit

import (
	"math"
	"testing"
)

const gib = 1 << 30

func TestBudget(t *testing.T) {
	for name, tc := range map[string]struct{ limit, cgroup, host, want int64 }{
		"GOMEMLIMIT":                        {8 * gib, 0, 512 * gib, 8 * gib},
		"GOMEMLIMIT above the machine":      {1024 * gib, 0, 512 * gib, 512 * gib},
		"container without automatic limit": {math.MaxInt64, 10 * gib, 512 * gib, 9126805504},
		"machine":                           {math.MaxInt64, 0, 512 * gib, 128 * gib},
		"unknown machine":                   {math.MaxInt64, 0, 0, gib},
	} {
		if got := budget(tc.limit, tc.cgroup, tc.host); got != tc.want {
			t.Errorf("%s: got %d, want %d", name, got, tc.want)
		}
	}
}

func TestScale(t *testing.T) {
	for budget, want := range map[int64]int{
		gib / 4:       100_000,
		gib:           100_000,
		8 * gib:       800_000,
		128 * gib:     12_800_000,
		math.MaxInt64: 858_993_459_200_000,
	} {
		if got := scale(100_000, budget); got != want {
			t.Errorf("budget of %d: got %d, want %d", budget, got, want)
		}
	}
	if got := scale(int64(math.MaxInt64/2), 8*gib); got != math.MaxInt64 {
		t.Errorf("a huge limit overflows: %d", got)
	}
}

func TestPluginsAndChecks(t *testing.T) {
	for _, tc := range []struct {
		cpus            int
		budget          int64
		plugins, checks int
	}{
		{1, gib / 32, 16, 64},
		{1, gib / 2, 16, 512},
		{2, gib, 16, 1024},
		{20, 8 * gib, 128, 8192},
		{8, 128 * gib, 128, 4096},
		{128, 128 * gib, 2048, 65536},
	} {
		if got := plugins(tc.cpus, tc.budget); got != tc.plugins {
			t.Errorf("%d processors and %d bytes: %d plugins, want %d", tc.cpus, tc.budget, got, tc.plugins)
		}
		if got := checks(tc.cpus, tc.budget); got != tc.checks {
			t.Errorf("%d processors and %d bytes: %d checks, want %d", tc.cpus, tc.budget, got, tc.checks)
		}
	}
}

func TestHostMemoryIsKnownHere(t *testing.T) {
	if got := detectHostMemory(); got < 256<<20 || got > 1<<50 {
		t.Errorf("this machine has %d bytes of memory", got)
	}
}
