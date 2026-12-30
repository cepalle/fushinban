// SPDX-License-Identifier: AGPL-3.0-or-later

package runtimemetrics

import (
	"math"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestWritePrometheus_StandardRuntimeMetrics(t *testing.T) {
	origCgroup := cgroupLimitBytes
	origRSS := processRSSBytes
	defer func() {
		cgroupLimitBytes = origCgroup
		processRSSBytes = origRSS
	}()
	cgroupLimitBytes = func() int64 { return 0 }
	processRSSBytes = func() (int64, bool) { return 0, false }

	var b strings.Builder
	WritePrometheus(&b)
	out := b.String()

	required := []struct {
		name string
		kind string
	}{
		{"go_goroutines", "gauge"},
		{"go_sched_gomaxprocs_threads", "gauge"},
		{"go_memstats_alloc_bytes", "gauge"},
		{"go_memstats_heap_inuse_bytes", "gauge"},
		{"go_memstats_heap_idle_bytes", "gauge"},
		{"go_memstats_heap_released_bytes", "gauge"},
		{"go_memstats_stack_inuse_bytes", "gauge"},
		{"go_memstats_sys_bytes", "gauge"},
		{"go_gc_heap_live_bytes", "gauge"},
		{"go_gc_heap_goal_bytes", "gauge"},
		{"go_gc_heap_objects", "gauge"},
		{"go_gc_cycles_total", "counter"},
		{"go_gc_gogc_percent", "gauge"},
		{"go_gc_limiter_last_enabled_gc_cycle", "gauge"},
		{"go_cpu_classes_gc_total_cpu_seconds_total", "counter"},
	}

	for _, m := range required {
		if !strings.Contains(out, "# HELP "+m.name+" ") {
			t.Errorf("missing # HELP for %s", m.name)
		}
		if !strings.Contains(out, "# TYPE "+m.name+" "+m.kind+"\n") {
			t.Errorf("missing # TYPE %s for %s", m.kind, m.name)
		}
		val, found := extractMetricValue(out, m.name)
		if !found {
			t.Errorf("missing sample line for %s", m.name)
			continue
		}
		if _, err := strconv.ParseFloat(val, 64); err != nil {
			t.Errorf("metric %s has non-numeric value %q: %v", m.name, val, err)
		}
	}

	if strings.Contains(out, "shinken_cgroup_memory_limit_bytes") {
		t.Error("expected shinken_cgroup_memory_limit_bytes omitted when cgroup limit is 0")
	}
	if strings.Contains(out, "process_resident_memory_bytes") {
		t.Error("expected process_resident_memory_bytes omitted when unavailable")
	}
}

func TestWritePrometheus_GoMemLimitOffVsFinite(t *testing.T) {
	prev := debug.SetMemoryLimit(-1)
	defer debug.SetMemoryLimit(prev)

	// When GOMEMLIMIT is off (math.MaxInt64), omit go_gc_gomemlimit_bytes.
	debug.SetMemoryLimit(math.MaxInt64)
	var bOff strings.Builder
	WritePrometheus(&bOff)
	if strings.Contains(bOff.String(), "go_gc_gomemlimit_bytes") {
		t.Fatalf("expected go_gc_gomemlimit_bytes omitted when SetMemoryLimit(MaxInt64), got:\n%s", bOff.String())
	}

	// When GOMEMLIMIT is finite, emit exact byte value.
	const finiteLimit int64 = 512 << 20
	debug.SetMemoryLimit(finiteLimit)
	var bOn strings.Builder
	WritePrometheus(&bOn)
	want := "go_gc_gomemlimit_bytes 536870912\n"
	if !strings.Contains(bOn.String(), want) {
		t.Fatalf("expected %q in output, got:\n%s", want, bOn.String())
	}
}

func TestWritePrometheus_CgroupAndProcessRSS(t *testing.T) {
	origCgroup := cgroupLimitBytes
	origRSS := processRSSBytes
	defer func() {
		cgroupLimitBytes = origCgroup
		processRSSBytes = origRSS
	}()
	cgroupLimitBytes = func() int64 { return 1 << 30 }
	processRSSBytes = func() (int64, bool) { return 64 << 20, true }

	var b strings.Builder
	WritePrometheus(&b)
	out := b.String()

	if !strings.Contains(out, "# TYPE shinken_cgroup_memory_limit_bytes gauge\nshinken_cgroup_memory_limit_bytes 1073741824\n") {
		t.Fatalf("missing shinken_cgroup_memory_limit_bytes in:\n%s", out)
	}
	if !strings.Contains(out, "# TYPE process_resident_memory_bytes gauge\nprocess_resident_memory_bytes 67108864\n") {
		t.Fatalf("missing process_resident_memory_bytes in:\n%s", out)
	}
}

func TestParseStatmRSS(t *testing.T) {
	got, ok := parseStatmRSS([]byte("12345 2048 512 100 0 1500 0\n"), 4096)
	if !ok || got != 2048*4096 {
		t.Fatalf("parseStatmRSS valid = (%d, %v), want (%d, true)", got, ok, 2048*4096)
	}
	for _, bad := range []struct {
		raw      string
		pageSize int
	}{
		{"", 4096},
		{"12345", 4096},
		{"12345 notanumber", 4096},
		{"12345 0", 4096},
		{"12345 -5", 4096},
		{"12345 2048", 0},
		{"12345 9223372036854775807", 4096},
	} {
		if got, ok := parseStatmRSS([]byte(bad.raw), bad.pageSize); ok || got != 0 {
			t.Errorf("parseStatmRSS(%q, %d) = (%d, %v), want (0, false)", bad.raw, bad.pageSize, got, ok)
		}
	}
}

func TestWritePrometheus_ConcurrentLockFreeAndNilSafe(t *testing.T) {
	WritePrometheus(nil) // must not panic

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 25 {
				var b strings.Builder
				WritePrometheus(&b)
				if !strings.Contains(b.String(), "go_goroutines ") {
					t.Errorf("missing go_goroutines in concurrent scrape")
				}
			}
		}()
	}
	wg.Wait()
}

func extractMetricValue(body, name string) (string, bool) {
	prefix := name + " "
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(line, prefix)), true
		}
	}
	return "", false
}
