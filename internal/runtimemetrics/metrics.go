// SPDX-License-Identifier: AGPL-3.0-or-later

// Package runtimemetrics formats Go runtime, GC, cgroup memory limit, and
// process RSS metrics in Prometheus text exposition format using lock-free
// runtime/metrics.Read (never STW runtime.ReadMemStats).
package runtimemetrics

import (
	"fmt"
	"math"
	"runtime/metrics"
	"strconv"
	"strings"

	"github.com/cepalle/fushinban/internal/memlimit"
)

const (
	idxGoroutines = iota
	idxGoMaxProcs
	idxHeapObjects
	idxHeapUnused
	idxHeapFree
	idxHeapReleased
	idxHeapStacks
	idxOSStacks
	idxTotalBytes
	idxGCHeapLive
	idxGCHeapGoal
	idxGCHeapObjects
	idxGCCyclesTotal
	idxGoGCPercent
	idxGoMemLimit
	idxGCLimiterLastEnabled
	idxCPUGCTotal
	numRuntimeSamples
)

var sampleNames = [numRuntimeSamples]string{
	idxGoroutines:           "/sched/goroutines:goroutines",
	idxGoMaxProcs:           "/sched/gomaxprocs:threads",
	idxHeapObjects:          "/memory/classes/heap/objects:bytes",
	idxHeapUnused:           "/memory/classes/heap/unused:bytes",
	idxHeapFree:             "/memory/classes/heap/free:bytes",
	idxHeapReleased:         "/memory/classes/heap/released:bytes",
	idxHeapStacks:           "/memory/classes/heap/stacks:bytes",
	idxOSStacks:             "/memory/classes/os-stacks:bytes",
	idxTotalBytes:           "/memory/classes/total:bytes",
	idxGCHeapLive:           "/gc/heap/live:bytes",
	idxGCHeapGoal:           "/gc/heap/goal:bytes",
	idxGCHeapObjects:        "/gc/heap/objects:objects",
	idxGCCyclesTotal:        "/gc/cycles/total:gc-cycles",
	idxGoGCPercent:          "/gc/gogc:percent",
	idxGoMemLimit:           "/gc/gomemlimit:bytes",
	idxGCLimiterLastEnabled: "/gc/limiter/last-enabled:gc-cycle",
	idxCPUGCTotal:           "/cpu/classes/gc/total:cpu-seconds",
}

// Injectable readers for deterministic unit testing across platforms.
var (
	cgroupLimitBytes = memlimit.DetectedCgroupLimitBytes
	processRSSBytes  = readProcessRSSBytes
)

// WritePrometheus appends lock-free Go runtime, GC, cgroup memory limit, and
// (on Linux) process RSS metrics to b in Prometheus text exposition format.
func WritePrometheus(b *strings.Builder) {
	if b == nil {
		return
	}

	var samples [numRuntimeSamples]metrics.Sample
	for i, name := range sampleNames {
		samples[i].Name = name
	}
	metrics.Read(samples[:])

	if v, ok := sampleUint64(samples[idxGoroutines]); ok {
		writeUint64Metric(b, "go_goroutines", "gauge", "Number of goroutines that currently exist.", v)
	}
	if v, ok := sampleUint64(samples[idxGoMaxProcs]); ok {
		writeUint64Metric(b, "go_sched_gomaxprocs_threads", "gauge", "The current runtime.GOMAXPROCS setting.", v)
	}

	heapObjects, okHeapObjects := sampleUint64(samples[idxHeapObjects])
	if okHeapObjects {
		writeUint64Metric(b, "go_memstats_alloc_bytes", "gauge", "Number of bytes allocated in heap objects.", heapObjects)
	}
	if heapUnused, ok := sampleUint64(samples[idxHeapUnused]); ok && okHeapObjects {
		writeUint64Metric(b, "go_memstats_heap_inuse_bytes", "gauge", "Number of heap bytes that are in use.", heapObjects+heapUnused)
	}
	heapReleased, okHeapReleased := sampleUint64(samples[idxHeapReleased])
	if heapFree, ok := sampleUint64(samples[idxHeapFree]); ok && okHeapReleased {
		writeUint64Metric(b, "go_memstats_heap_idle_bytes", "gauge", "Number of heap bytes waiting to be used.", heapFree+heapReleased)
	}
	if okHeapReleased {
		writeUint64Metric(b, "go_memstats_heap_released_bytes", "gauge", "Number of heap bytes released to the OS.", heapReleased)
	}
	if heapStacks, ok := sampleUint64(samples[idxHeapStacks]); ok {
		osStacks, _ := sampleUint64(samples[idxOSStacks])
		writeUint64Metric(b, "go_memstats_stack_inuse_bytes", "gauge", "Number of bytes in use by the stack allocator.", heapStacks+osStacks)
	}
	if v, ok := sampleUint64(samples[idxTotalBytes]); ok {
		writeUint64Metric(b, "go_memstats_sys_bytes", "gauge", "Number of bytes obtained from system by the Go runtime.", v)
	}

	if v, ok := sampleUint64(samples[idxGCHeapLive]); ok {
		writeUint64Metric(b, "go_gc_heap_live_bytes", "gauge", "Heap memory occupied by live objects marked by the previous GC.", v)
	}
	if v, ok := sampleUint64(samples[idxGCHeapGoal]); ok {
		writeUint64Metric(b, "go_gc_heap_goal_bytes", "gauge", "Heap size target for the end of the GC cycle.", v)
	}
	if v, ok := sampleUint64(samples[idxGCHeapObjects]); ok {
		writeUint64Metric(b, "go_gc_heap_objects", "gauge", "Number of objects occupying heap memory.", v)
	}
	if v, ok := sampleUint64(samples[idxGCCyclesTotal]); ok {
		writeUint64Metric(b, "go_gc_cycles_total", "counter", "Count of all completed GC cycles.", v)
	}
	if v, ok := sampleUint64(samples[idxGoGCPercent]); ok {
		writeUint64Metric(b, "go_gc_gogc_percent", "gauge", "Heap size target percentage configured via GOGC or SetGCPercent.", v)
	}
	if v, ok := sampleUint64(samples[idxGoMemLimit]); ok && v < math.MaxInt64 {
		writeUint64Metric(b, "go_gc_gomemlimit_bytes", "gauge", "Go runtime soft memory limit configured via GOMEMLIMIT or SetMemoryLimit.", v)
	}
	if v, ok := sampleUint64(samples[idxGCLimiterLastEnabled]); ok {
		writeUint64Metric(b, "go_gc_limiter_last_enabled_gc_cycle", "gauge", "GC cycle when the GC CPU limiter was last enabled (0 if never).", v)
	}
	if v, ok := sampleFloat64(samples[idxCPUGCTotal]); ok {
		writeFloat64Metric(b, "go_cpu_classes_gc_total_cpu_seconds_total", "counter", "Estimated total CPU time spent performing GC tasks.", v)
	}

	if cgroupBytes := cgroupLimitBytes(); cgroupBytes > 0 {
		writeUint64Metric(b, "fushinban_cgroup_memory_limit_bytes", "gauge", "Detected container cgroup memory limit in bytes.", uint64(cgroupBytes))
	}
	if rssBytes, ok := processRSSBytes(); ok && rssBytes > 0 {
		writeUint64Metric(b, "process_resident_memory_bytes", "gauge", "Resident memory size in bytes.", uint64(rssBytes))
	}
}

func sampleUint64(s metrics.Sample) (uint64, bool) {
	if s.Value.Kind() != metrics.KindUint64 {
		return 0, false
	}
	return s.Value.Uint64(), true
}

func sampleFloat64(s metrics.Sample) (float64, bool) {
	if s.Value.Kind() != metrics.KindFloat64 {
		return 0, false
	}
	v := s.Value.Float64()
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

func writeUint64Metric(b *strings.Builder, name, kind, help string, value uint64) {
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s %s\n%s %d\n", name, help, name, kind, name, value)
}

func writeFloat64Metric(b *strings.Builder, name, kind, help string, value float64) {
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s %s\n%s %s\n", name, help, name, kind, name, strconv.FormatFloat(value, 'f', -1, 64))
}

func parseStatmRSS(data []byte, pageSize int) (int64, bool) {
	if pageSize <= 0 {
		return 0, false
	}
	fields := strings.Fields(string(data))
	if len(fields) < 2 {
		return 0, false
	}
	pages, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || pages <= 0 {
		return 0, false
	}
	ps := int64(pageSize)
	if pages > math.MaxInt64/ps {
		return 0, false
	}
	return pages * ps, true
}
