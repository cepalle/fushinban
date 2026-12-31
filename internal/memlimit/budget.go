// SPDX-License-Identifier: AGPL-3.0-or-later

package memlimit

import (
	"math"
	"runtime"
	"runtime/debug"
	"sync"
)

const (
	// referenceBytes is the memory the fixed limits of the program were chosen for.
	referenceBytes = 1 << 30

	// hostShare is the part of the machine a daemon counts on when nothing limits it: the other
	// daemons and the database often run beside it.
	hostShare = 4

	minWorkers     = 16
	workersPerCPU  = 16
	bytesPerWorker = 64 << 20 // an external plugin is a program of its own
)

var (
	hostMemory   = sync.OnceValue(detectHostMemory)
	cgroupMemory = sync.OnceValue(func() int64 { n, _ := detectCgroupLimit(); return n })
)

// Budget returns how much memory this process may count on: GOMEMLIMIT or the limit of its
// container, otherwise a quarter of the machine.
func Budget() int64 {
	return budget(debug.SetMemoryLimit(-1), cgroupMemory(), hostMemory())
}

func budget(limit, cgroup, host int64) int64 {
	if limit <= 0 || limit == math.MaxInt64 {
		switch {
		case cgroup >= minCgroupLimitBytes:
			limit = int64(float64(cgroup) * DefaultRatio)
		case host > 0:
			return host / hostShare
		default:
			return referenceBytes
		}
	}
	if host > 0 {
		limit = min(limit, host)
	}
	return limit
}

// Scale turns a limit that suits a process of 1 GiB into the one that suits this process. It
// grows in proportion to the memory, and never goes below the given value.
func Scale[T int | int64](limit T) T {
	return scale(limit, Budget())
}

func scale[T int | int64](limit T, budget int64) T {
	scaled := float64(limit) * float64(budget) / referenceBytes
	if scaled >= math.MaxInt {
		return math.MaxInt
	}
	return max(limit, T(scaled))
}

// Workers returns how many checks may run at the same time by default. Most of them wait for the
// network, so there are many per processor, as long as the memory allows as many plugins.
func Workers() int {
	return workers(runtime.GOMAXPROCS(0), Budget())
}

func workers(cpus int, budget int64) int {
	return max(minWorkers, min(cpus*workersPerCPU, int(min(budget/bytesPerWorker, math.MaxInt32))))
}
