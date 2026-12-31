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

	minPlugins     = 16
	pluginsPerCPU  = 16
	bytesPerPlugin = 64 << 20 // an external plugin is a program of its own

	minChecks     = 64
	checksPerCPU  = 512
	bytesPerCheck = 1 << 20 // the longest answer a built-in check keeps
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

// Plugins returns how many external plugins may run at the same time by default. Most of them wait
// for the network, so there are many per processor, as long as the memory allows as many programs.
func Plugins() int {
	return plugins(runtime.GOMAXPROCS(0), Budget())
}

func plugins(cpus int, budget int64) int {
	return share(cpus, budget, minPlugins, pluginsPerCPU, bytesPerPlugin)
}

// Checks returns how many built-in checks may run at the same time. They only cost a goroutine and
// a connection while they wait, but too many starting at once would delay each other.
func Checks() int {
	return checks(runtime.GOMAXPROCS(0), Budget())
}

func checks(cpus int, budget int64) int {
	return share(cpus, budget, minChecks, checksPerCPU, bytesPerCheck)
}

func share(cpus int, budget int64, least, perCPU int, bytesPer int64) int {
	return max(least, min(cpus*perCPU, int(min(budget/bytesPer, math.MaxInt32))))
}
