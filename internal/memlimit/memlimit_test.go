// SPDX-License-Identifier: AGPL-3.0-or-later

package memlimit

import (
	"bytes"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestDetectFromFS_CgroupV2NestedPathsAndMax(t *testing.T) {
	const (
		podLimit       int64 = 512 << 20 // 512 MiB
		sliceLimit     int64 = 2 << 30   // 2 GiB
		containerLimit int64 = 256 << 20 // 256 MiB
	)

	t.Run("nested_minimum_chosen_with_leaf_max", func(t *testing.T) {
		fsys := fstest.MapFS{
			"proc/self/cgroup": &fstest.MapFile{
				Data: []byte("0::/kubepods.slice/kubepods-burstable.slice/pod123/cri-containerd-abc.scope\n"),
			},
			"proc/self/mountinfo": &fstest.MapFile{
				Data: []byte("28 21 0:25 / /sys/fs/cgroup rw,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw,nsdelegate\n"),
			},
			"sys/fs/cgroup/memory.max":                                                                         &fstest.MapFile{Data: []byte("max\n")},
			"sys/fs/cgroup/kubepods.slice/memory.max":                                                          &fstest.MapFile{Data: []byte("2147483648\n")}, // 2 GiB
			"sys/fs/cgroup/kubepods.slice/kubepods-burstable.slice/pod123/memory.max":                          &fstest.MapFile{Data: []byte("536870912\n")},  // 512 MiB
			"sys/fs/cgroup/kubepods.slice/kubepods-burstable.slice/pod123/cri-containerd-abc.scope/memory.max": &fstest.MapFile{Data: []byte("max\n")},
		}
		got, src := detectFromFS(fsys)
		if src != SourceCgroupV2 || got != podLimit {
			t.Fatalf("detectFromFS = (%d, %q), want (%d, %q)", got, src, podLimit, SourceCgroupV2)
		}
	})

	t.Run("leaf_smaller_than_ancestors", func(t *testing.T) {
		fsys := fstest.MapFS{
			"proc/self/cgroup": &fstest.MapFile{
				Data: []byte("0::/kubepods.slice/pod123/app\n"),
			},
			"proc/self/mountinfo": &fstest.MapFile{
				Data: []byte("28 21 0:25 / /sys/fs/cgroup rw - cgroup2 cgroup2 rw\n"),
			},
			"sys/fs/cgroup/kubepods.slice/memory.max":            &fstest.MapFile{Data: []byte("2147483648\n")},
			"sys/fs/cgroup/kubepods.slice/pod123/memory.max":     &fstest.MapFile{Data: []byte("536870912\n")},
			"sys/fs/cgroup/kubepods.slice/pod123/app/memory.max": &fstest.MapFile{Data: []byte("268435456\n")},
		}
		got, src := detectFromFS(fsys)
		if src != SourceCgroupV2 || got != containerLimit {
			t.Fatalf("detectFromFS = (%d, %q), want (%d, %q)", got, src, containerLimit, SourceCgroupV2)
		}
		_ = sliceLimit
	})

	t.Run("all_max_returns_none", func(t *testing.T) {
		fsys := fstest.MapFS{
			"proc/self/cgroup": &fstest.MapFile{
				Data: []byte("0::/user.slice/session-1.scope\n"),
			},
			"proc/self/mountinfo": &fstest.MapFile{
				Data: []byte("28 21 0:25 / /sys/fs/cgroup rw - cgroup2 cgroup2 rw\n"),
			},
			"sys/fs/cgroup/memory.max":                            &fstest.MapFile{Data: []byte("max\n")},
			"sys/fs/cgroup/user.slice/memory.max":                 &fstest.MapFile{Data: []byte("max\n")},
			"sys/fs/cgroup/user.slice/session-1.scope/memory.max": &fstest.MapFile{Data: []byte("max\n")},
		}
		got, src := detectFromFS(fsys)
		if got != 0 || src != "" {
			t.Fatalf("detectFromFS = (%d, %q), want (0, \"\")", got, src)
		}
	})

	t.Run("cgroup_namespace_root_stripping_and_custom_mountpoint", func(t *testing.T) {
		fsys := fstest.MapFS{
			"proc/self/cgroup": &fstest.MapFile{
				Data: []byte("0::/docker/container123/sub\n"),
			},
			"proc/self/mountinfo": &fstest.MapFile{
				Data: []byte("45 30 0:25 /docker/container123 /custom/cgroup2 rw - cgroup2 cgroup2 rw\n"),
			},
			"custom/cgroup2/memory.max":     &fstest.MapFile{Data: []byte("536870912\n")},
			"custom/cgroup2/sub/memory.max": &fstest.MapFile{Data: []byte("max\n")},
		}
		got, src := detectFromFS(fsys)
		if src != SourceCgroupV2 || got != podLimit {
			t.Fatalf("detectFromFS = (%d, %q), want (%d, %q)", got, src, podLimit, SourceCgroupV2)
		}
	})

	t.Run("tiny_limit_below_32MiB_ignored", func(t *testing.T) {
		fsys := fstest.MapFS{
			"proc/self/cgroup": &fstest.MapFile{
				Data: []byte("0::/tiny\n"),
			},
			"sys/fs/cgroup/memory.max":      &fstest.MapFile{Data: []byte("536870912\n")},
			"sys/fs/cgroup/tiny/memory.max": &fstest.MapFile{Data: []byte("16777216\n")}, // 16 MiB
		}
		got, src := detectFromFS(fsys)
		if got != 0 || src != "" {
			t.Fatalf("expected tiny limit (<32MiB) ignored, got (%d, %q)", got, src)
		}
	})
}

func TestDetectFromFS_CgroupV1FallbackAndMemTotalCap(t *testing.T) {
	const limit512MiB int64 = 512 << 20

	t.Run("hybrid_v2_without_memory_falls_back_to_v1", func(t *testing.T) {
		fsys := fstest.MapFS{
			"proc/self/cgroup": &fstest.MapFile{
				Data: []byte("5:cpu,memory:/kubepods/burstable/pod1/c1\n0::/kubepods/burstable/pod1/c1\n"),
			},
			"proc/self/mountinfo": &fstest.MapFile{
				Data: []byte(strings.Join([]string{
					"28 21 0:25 / /sys/fs/cgroup/unified rw - cgroup2 cgroup2 rw",
					"35 28 0:31 / /sys/fs/cgroup/memory rw,nosuid,nodev,noexec - cgroup cgroup rw,memory",
				}, "\n") + "\n"),
			},
			"proc/meminfo": &fstest.MapFile{
				Data: []byte("MemTotal:       16777216 kB\nMemFree:         4194304 kB\n"), // 16 GiB
			},
			"sys/fs/cgroup/memory/memory.limit_in_bytes":                            &fstest.MapFile{Data: []byte("9223372036854771712\n")}, // unlimited
			"sys/fs/cgroup/memory/kubepods/memory.limit_in_bytes":                   &fstest.MapFile{Data: []byte("17179869184\n")},         // == MemTotal (ignored)
			"sys/fs/cgroup/memory/kubepods/burstable/pod1/memory.limit_in_bytes":    &fstest.MapFile{Data: []byte("536870912\n")},           // 512 MiB
			"sys/fs/cgroup/memory/kubepods/burstable/pod1/c1/memory.limit_in_bytes": &fstest.MapFile{Data: []byte("9223372036854771712\n")}, // unlimited
		}
		got, src := detectFromFS(fsys)
		if src != SourceCgroupV1 || got != limit512MiB {
			t.Fatalf("detectFromFS = (%d, %q), want (%d, %q)", got, src, limit512MiB, SourceCgroupV1)
		}
	})

	t.Run("v1_fallback_default_mountpoint_without_mountinfo", func(t *testing.T) {
		fsys := fstest.MapFS{
			"proc/self/cgroup": &fstest.MapFile{
				Data: []byte("4:memory:/docker/abc\n"),
			},
			"proc/meminfo": &fstest.MapFile{
				Data: []byte("MemTotal:        8388608 kB\n"), // 8 GiB
			},
			"sys/fs/cgroup/memory/docker/abc/memory.limit_in_bytes": &fstest.MapFile{Data: []byte("536870912\n")},
		}
		got, src := detectFromFS(fsys)
		if src != SourceCgroupV1 || got != limit512MiB {
			t.Fatalf("detectFromFS = (%d, %q), want (%d, %q)", got, src, limit512MiB, SourceCgroupV1)
		}
	})

	t.Run("v1_limit_equal_or_above_MemTotal_or_unlimited_ignored", func(t *testing.T) {
		fsys := fstest.MapFS{
			"proc/self/cgroup": &fstest.MapFile{
				Data: []byte("4:memory:/app\n"),
			},
			"proc/meminfo": &fstest.MapFile{
				Data: []byte("MemTotal:        1048576 kB\n"), // 1 GiB
			},
			"sys/fs/cgroup/memory/memory.limit_in_bytes":     &fstest.MapFile{Data: []byte("9223372036854771712\n")},
			"sys/fs/cgroup/memory/app/memory.limit_in_bytes": &fstest.MapFile{Data: []byte("1073741824\n")}, // == 1 GiB MemTotal
		}
		got, src := detectFromFS(fsys)
		if got != 0 || src != "" {
			t.Fatalf("expected v1 limit >= MemTotal ignored, got (%d, %q)", got, src)
		}
	})

	t.Run("v1_tiny_limit_below_32MiB_ignored", func(t *testing.T) {
		fsys := fstest.MapFS{
			"proc/self/cgroup": &fstest.MapFile{
				Data: []byte("4:memory:/tiny\n"),
			},
			"proc/meminfo": &fstest.MapFile{
				Data: []byte("MemTotal:        8388608 kB\n"),
			},
			"sys/fs/cgroup/memory/tiny/memory.limit_in_bytes": &fstest.MapFile{Data: []byte("8388608\n")}, // 8 MiB
		}
		got, src := detectFromFS(fsys)
		if got != 0 || src != "" {
			t.Fatalf("expected tiny v1 limit ignored, got (%d, %q)", got, src)
		}
	})
}

func TestDetectFromFS_RealDirFS(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"proc/self/cgroup":             "0::/pod\n",
		"proc/self/mountinfo":          "28 21 0:25 / /sys/fs/cgroup rw - cgroup2 cgroup2 rw\n",
		"sys/fs/cgroup/pod/memory.max": "1073741824\n",
	}
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, src := detectFromFS(os.DirFS(root))
	if src != SourceCgroupV2 || got != 1<<30 {
		t.Fatalf("detectFromFS(os.DirFS) = (%d, %q), want (%d, %q)", got, src, int64(1<<30), SourceCgroupV2)
	}
}

func TestApply_PrecedenceAndClamping(t *testing.T) {
	const cgroup1GiB int64 = 1 << 30
	host := func() int64 { return 512 << 30 }

	t.Run("env_precedence_including_off_still_exposes_cgroup", func(t *testing.T) {
		var setCalls []int64
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, nil))

		res := applyWith(
			Config{Auto: true, Ratio: 0.85, Logger: logger},
			func() (int64, string) { return cgroup1GiB, SourceCgroupV2 },
			host,
			func(k string) string {
				if k == "GOMEMLIMIT" {
					return "off"
				}
				return ""
			},
			func(n int64) int64 {
				setCalls = append(setCalls, n)
				return math.MaxInt64
			},
		)
		if res.Applied || res.Source != SourceEnv {
			t.Fatalf("got Applied=%v Source=%q, want false, %q", res.Applied, res.Source, SourceEnv)
		}
		if res.CgroupLimitBytes != cgroup1GiB || DetectedCgroupLimitBytes() != cgroup1GiB {
			t.Fatalf("expected cgroup limit %d exposed, got res=%d atomic=%d", cgroup1GiB, res.CgroupLimitBytes, DetectedCgroupLimitBytes())
		}
		if res.MemoryLimitBytes != math.MaxInt64 {
			t.Fatalf("expected active MemoryLimitBytes=MaxInt64 for GOMEMLIMIT=off, got %d", res.MemoryLimitBytes)
		}
		if len(setCalls) != 1 || setCalls[0] != -1 {
			t.Fatalf("expected only read-only setLimit(-1), got calls=%v", setCalls)
		}
		if !strings.Contains(logBuf.String(), "GOMEMLIMIT") {
			t.Fatalf("expected info log on env precedence, got %q", logBuf.String())
		}
	})

	t.Run("disabled_mode_does_not_apply_but_exposes_cgroup", func(t *testing.T) {
		var setCalls []int64
		res := applyWith(
			Config{Auto: false, Ratio: 0.85},
			func() (int64, string) { return cgroup1GiB, SourceCgroupV2 },
			host,
			func(string) string { return "" },
			func(n int64) int64 {
				setCalls = append(setCalls, n)
				return math.MaxInt64
			},
		)
		if res.Applied || res.Source != SourceDisabled {
			t.Fatalf("got Applied=%v Source=%q, want false, %q", res.Applied, res.Source, SourceDisabled)
		}
		if res.CgroupLimitBytes != cgroup1GiB || DetectedCgroupLimitBytes() != cgroup1GiB {
			t.Fatalf("expected cgroup limit exposed in disabled mode, got %d / %d", res.CgroupLimitBytes, DetectedCgroupLimitBytes())
		}
		if len(setCalls) != 1 || setCalls[0] != -1 {
			t.Fatalf("expected only read-only setLimit(-1), got calls=%v", setCalls)
		}
	})

	t.Run("cgroup_v2_applied_and_logged", func(t *testing.T) {
		var setCalls []int64
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, nil))

		res := applyWith(
			DefaultConfigWithLogger(logger),
			func() (int64, string) { return cgroup1GiB, SourceCgroupV2 },
			host,
			func(string) string { return "" },
			func(n int64) int64 {
				setCalls = append(setCalls, n)
				return n
			},
		)
		ratio := DefaultRatio
		wantLimit := int64(float64(cgroup1GiB) * ratio)
		if !res.Applied || res.Source != SourceCgroupV2 || res.MemoryLimitBytes != wantLimit || res.CgroupLimitBytes != cgroup1GiB || res.Ratio != DefaultRatio {
			t.Fatalf("unexpected Result: %+v (want limit=%d)", res, wantLimit)
		}
		if len(setCalls) != 1 || setCalls[0] != wantLimit {
			t.Fatalf("expected setLimit(%d), got %v", wantLimit, setCalls)
		}
		if !strings.Contains(logBuf.String(), "cgroup-v2") {
			t.Fatalf("expected slog.Info line with source=cgroup-v2, got %q", logBuf.String())
		}
	})

	t.Run("no_cgroup_limit_returns_none", func(t *testing.T) {
		res := applyWith(
			DefaultConfig(),
			func() (int64, string) { return 0, "" },
			host,
			func(string) string { return "" },
			func(n int64) int64 { return math.MaxInt64 },
		)
		if res.Applied || res.Source != SourceNone || res.CgroupLimitBytes != 0 || DetectedCgroupLimitBytes() != 0 {
			t.Fatalf("unexpected Result for none: %+v (atomic=%d)", res, DetectedCgroupLimitBytes())
		}
	})

	t.Run("a chosen ratio applies to the machine", func(t *testing.T) {
		for name, tc := range map[string]struct {
			cgroup int64
			source string
			total  int64
			want   string
		}{
			"machine":   {0, "", 512 << 30, SourceMachine},
			"container": {cgroup1GiB, SourceCgroupV2, cgroup1GiB, SourceCgroupV2},
		} {
			res := applyWith(
				Config{Auto: true, Ratio: 0.5},
				func() (int64, string) { return tc.cgroup, tc.source },
				host,
				func(string) string { return "" },
				func(n int64) int64 { return n },
			)
			if !res.Applied || res.Source != tc.want || res.MemoryLimitBytes != tc.total/2 {
				t.Errorf("%s: unexpected result %+v", name, res)
			}
		}
	})

	t.Run("ratio_clamping", func(t *testing.T) {
		cases := []struct {
			in   float64
			want float64
		}{
			{0, DefaultRatio},
			{-0.5, DefaultRatio},
			{math.NaN(), DefaultRatio},
			{math.Inf(1), DefaultRatio},
			{math.Inf(-1), DefaultRatio},
			{0.01, MinRatio},
			{0.1, MinRatio},
			{0.5, 0.5},
			{0.85, 0.85},
			{0.98, 0.98},
			{0.99, MaxRatio},
			{1.5, MaxRatio},
		}
		for _, tc := range cases {
			got := clampRatio(tc.in)
			if got != tc.want {
				t.Errorf("clampRatio(%v) = %v, want %v", tc.in, got, tc.want)
			}
		}
	})
}

func DefaultConfigWithLogger(logger *slog.Logger) Config {
	cfg := DefaultConfig()
	cfg.Logger = logger
	return cfg
}
