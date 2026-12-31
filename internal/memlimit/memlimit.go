// SPDX-License-Identifier: AGPL-3.0-or-later

// Package memlimit auto-detects Linux cgroup v2 and v1 container memory limits
// and configures Go's soft memory limit (runtime/debug.SetMemoryLimit) without
// external dependencies.
package memlimit

import (
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
)

const (
	// DefaultRatio is the default fraction of the detected cgroup memory limit
	// assigned to Go's GOMEMLIMIT.
	DefaultRatio = 0.85

	// MinRatio and MaxRatio bound the clamped memory limit ratio.
	MinRatio = 0.1
	MaxRatio = 0.98

	// minCgroupLimitBytes ignores nonsensical tiny limits (< 32 MiB).
	minCgroupLimitBytes int64 = 32 << 20

	// cgroupV1UnlimitedThreshold treats cgroup v1 limits >= 1<<62 as unlimited.
	cgroupV1UnlimitedThreshold int64 = 1 << 62

	SourceEnv      = "env"
	SourceCgroupV2 = "cgroup-v2"
	SourceCgroupV1 = "cgroup-v1"
	SourceMachine  = "machine"
	SourceDisabled = "disabled"
	SourceNone     = "none"
)

// Config controls automatic cgroup-aware GOMEMLIMIT configuration.
type Config struct {
	// Auto enables automatic debug.SetMemoryLimit configuration from container
	// cgroup limits when GOMEMLIMIT is not set in the environment.
	Auto bool
	// Ratio is the fraction of the detected cgroup limit to assign to Go's
	// memory limit. Non-positive or non-finite values default to DefaultRatio
	// (0.85); positive values are clamped to (0.1, 0.98]. Without a container,
	// a positive value applies to the memory of the machine.
	Ratio float64
	// Logger receives a single structured info log line when a limit is applied
	// or preserved from the environment. Nil disables logging.
	Logger *slog.Logger
}

// DefaultConfig returns the recommended default configuration.
func DefaultConfig() Config {
	return Config{
		Auto: true,
	}
}

// Result describes the outcome of Apply.
type Result struct {
	Applied          bool
	Source           string
	CgroupLimitBytes int64
	MemoryLimitBytes int64
	Ratio            float64
}

var detectedCgroupLimit atomic.Int64

// DetectedCgroupLimitBytes returns the last detected container cgroup memory
// limit in bytes (0 when none was detected or on non-Linux platforms).
// Safe for lock-free concurrent reads from metrics scrapers.
func DetectedCgroupLimitBytes() int64 {
	return detectedCgroupLimit.Load()
}

// Apply detects container cgroup memory limits (on Linux) and configures Go's
// runtime soft memory limit according to cfg and the GOMEMLIMIT environment
// variable.
//
// Precedence:
//  1. If GOMEMLIMIT is non-empty in the environment (including "off"), Apply
//     does not override it and returns Source="env" while still exposing any
//     detected cgroup limit via DetectedCgroupLimitBytes.
//  2. If !cfg.Auto, Apply returns Source="disabled" while still exposing any
//     detected cgroup limit.
//  3. On Linux, if a valid cgroup v2 or v1 memory limit (>= 32 MiB) is found,
//     Apply calls debug.SetMemoryLimit(int64(float64(cgroupBytes) * ratio)).
//  4. Otherwise, it does the same with the memory of the machine, only if cfg.Ratio is set.
func Apply(cfg Config) Result {
	return applyWith(cfg, detectCgroupLimit, hostMemory, os.Getenv, debug.SetMemoryLimit)
}

func applyWith(
	cfg Config,
	detect func() (int64, string),
	host func() int64,
	getenv func(string) string,
	setLimit func(int64) int64,
) Result {
	ratio := clampRatio(cfg.Ratio)
	cgroupBytes, cgroupSource := detect()
	if cgroupBytes < minCgroupLimitBytes {
		cgroupBytes = 0
		cgroupSource = ""
	}
	detectedCgroupLimit.Store(cgroupBytes)

	if envVal := getenv("GOMEMLIMIT"); envVal != "" {
		active := setLimit(-1)
		res := Result{
			Applied:          false,
			Source:           SourceEnv,
			CgroupLimitBytes: cgroupBytes,
			MemoryLimitBytes: active,
			Ratio:            ratio,
		}
		if cfg.Logger != nil {
			cfg.Logger.Info("preserving GOMEMLIMIT from environment",
				"source", res.Source,
				"gomemlimit_env", envVal,
				"gomemlimit_bytes", res.MemoryLimitBytes,
				"cgroup_limit_bytes", res.CgroupLimitBytes,
			)
		}
		return res
	}

	if !cfg.Auto {
		active := setLimit(-1)
		return Result{
			Applied:          false,
			Source:           SourceDisabled,
			CgroupLimitBytes: cgroupBytes,
			MemoryLimitBytes: active,
			Ratio:            ratio,
		}
	}

	total, source := cgroupBytes, cgroupSource
	if total <= 0 && cfg.Ratio > 0 {
		total, source = host(), SourceMachine
	}
	if total <= 0 || source == "" {
		active := setLimit(-1)
		return Result{
			Applied:          false,
			Source:           SourceNone,
			CgroupLimitBytes: 0,
			MemoryLimitBytes: active,
			Ratio:            ratio,
		}
	}

	limitBytes := int64(float64(total) * ratio)
	if limitBytes <= 0 || limitBytes == math.MaxInt64 {
		active := setLimit(-1)
		return Result{
			Applied:          false,
			Source:           SourceNone,
			CgroupLimitBytes: cgroupBytes,
			MemoryLimitBytes: active,
			Ratio:            ratio,
		}
	}

	setLimit(limitBytes)
	res := Result{
		Applied:          true,
		Source:           source,
		CgroupLimitBytes: cgroupBytes,
		MemoryLimitBytes: limitBytes,
		Ratio:            ratio,
	}
	if cfg.Logger != nil {
		cfg.Logger.Info("configured GOMEMLIMIT from the memory of the container or of the machine",
			"source", res.Source,
			"cgroup_limit_bytes", res.CgroupLimitBytes,
			"gomemlimit_bytes", res.MemoryLimitBytes,
			"ratio", res.Ratio,
		)
	}
	return res
}

func clampRatio(r float64) float64 {
	if r <= 0 || math.IsNaN(r) || math.IsInf(r, 0) {
		return DefaultRatio
	}
	if r < MinRatio {
		return MinRatio
	}
	if r > MaxRatio {
		return MaxRatio
	}
	return r
}

type mountEntry struct {
	root       string
	mountPoint string
	found      bool
}

// detectFromFS detects the effective container cgroup memory limit from a
// Linux-shaped filesystem root (such as os.DirFS("/") or an in-memory test FS).
func detectFromFS(fsys fs.FS) (int64, string) {
	if fsys == nil {
		return 0, ""
	}
	cgData, err := fs.ReadFile(fsys, "proc/self/cgroup")
	if err != nil {
		return 0, ""
	}
	v2Path, hasV2, v1MemPath, hasV1Mem := parseProcCgroup(string(cgData))
	if !hasV2 && !hasV1Mem {
		return 0, ""
	}

	var v2Mount, v1MemMount mountEntry
	if mountData, err := fs.ReadFile(fsys, "proc/self/mountinfo"); err == nil {
		v2Mount, v1MemMount = parseMountInfo(string(mountData))
	}

	if hasV2 {
		mountPoint := "/sys/fs/cgroup"
		mountRoot := "/"
		if v2Mount.found {
			mountPoint = v2Mount.mountPoint
			mountRoot = v2Mount.root
		}
		if limit, found := detectCgroupV2(fsys, mountPoint, mountRoot, v2Path); found {
			if limit < minCgroupLimitBytes {
				return 0, ""
			}
			return limit, SourceCgroupV2
		}
	}

	if hasV1Mem {
		mountPoint := "/sys/fs/cgroup/memory"
		mountRoot := "/"
		if v1MemMount.found {
			mountPoint = v1MemMount.mountPoint
			mountRoot = v1MemMount.root
		}
		var memTotal int64
		if memData, err := fs.ReadFile(fsys, "proc/meminfo"); err == nil {
			memTotal = parseMemTotal(string(memData))
		}
		if limit, found := detectCgroupV1(fsys, mountPoint, mountRoot, v1MemPath, memTotal); found {
			if limit < minCgroupLimitBytes {
				return 0, ""
			}
			return limit, SourceCgroupV1
		}
	}

	return 0, ""
}

func parseProcCgroup(content string) (v2Path string, hasV2 bool, v1MemPath string, hasV1Mem bool) {
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		hierarchy, controllers, cgPath := parts[0], parts[1], parts[2]
		if hierarchy == "0" && controllers == "" {
			v2Path = cgPath
			hasV2 = true
			continue
		}
		for _, ctrl := range strings.Split(controllers, ",") {
			if ctrl == "memory" {
				v1MemPath = cgPath
				hasV1Mem = true
				break
			}
		}
	}
	return v2Path, hasV2, v1MemPath, hasV1Mem
}

func parseMountInfo(content string) (v2Mount, v1MemMount mountEntry) {
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		left, right, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		lfields := strings.Fields(left)
		rfields := strings.Fields(right)
		if len(lfields) < 5 || len(rfields) < 3 {
			continue
		}
		root := unescapeMountField(lfields[3])
		mountPoint := unescapeMountField(lfields[4])
		fsType := rfields[0]
		superOpts := rfields[2]

		if fsType == "cgroup2" && !v2Mount.found {
			v2Mount = mountEntry{root: root, mountPoint: mountPoint, found: true}
			continue
		}
		if fsType == "cgroup" && !v1MemMount.found {
			for _, opt := range strings.Split(superOpts, ",") {
				if opt == "memory" {
					v1MemMount = mountEntry{root: root, mountPoint: mountPoint, found: true}
					break
				}
			}
		}
	}
	return v2Mount, v1MemMount
}

func unescapeMountField(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	r := strings.NewReplacer(
		`\040`, " ",
		`\011`, "\t",
		`\012`, "\n",
		`\134`, `\`,
	)
	return r.Replace(s)
}

func parseMemTotal(content string) int64 {
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(strings.TrimPrefix(line, "MemTotal:"))
		if len(fields) == 0 {
			return 0
		}
		n, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil || n <= 0 {
			return 0
		}
		if len(fields) == 1 {
			return n
		}
		switch strings.ToLower(fields[1]) {
		case "kb", "kib":
			if n > math.MaxInt64/1024 {
				return 0
			}
			return n * 1024
		case "mb", "mib":
			if n > math.MaxInt64/(1024*1024) {
				return 0
			}
			return n * 1024 * 1024
		case "gb", "gib":
			if n > math.MaxInt64/(1024*1024*1024) {
				return 0
			}
			return n * 1024 * 1024 * 1024
		case "b":
			return n
		default:
			return 0
		}
	}
	return 0
}

func relativeCgroupPath(cgPath, mountRoot string) string {
	cg := path.Clean("/" + strings.TrimSpace(cgPath))
	mr := path.Clean("/" + strings.TrimSpace(mountRoot))
	if mr == "/" {
		return cg
	}
	if cg == mr {
		return "/"
	}
	if strings.HasPrefix(cg, mr+"/") {
		return strings.TrimPrefix(cg, mr)
	}
	return cg
}

func joinFSPath(mountPoint, relDir, fileName string) string {
	full := path.Join(path.Clean("/"+mountPoint), relDir, fileName)
	return strings.TrimPrefix(full, "/")
}

func detectCgroupV2(fsys fs.FS, mountPoint, mountRoot, cgPath string) (int64, bool) {
	cur := relativeCgroupPath(cgPath, mountRoot)
	var minLimit int64
	found := false

	for {
		data, err := fs.ReadFile(fsys, joinFSPath(mountPoint, cur, "memory.max"))
		if err == nil {
			s := strings.TrimSpace(string(data))
			if s != "" && s != "max" {
				if val, parseErr := strconv.ParseInt(s, 10, 64); parseErr == nil && val > 0 {
					if !found || val < minLimit {
						minLimit = val
						found = true
					}
				}
			}
		}
		if cur == "/" {
			break
		}
		next := path.Dir(cur)
		if next == cur {
			break
		}
		cur = next
	}
	return minLimit, found
}

func detectCgroupV1(fsys fs.FS, mountPoint, mountRoot, cgPath string, memTotal int64) (int64, bool) {
	cur := relativeCgroupPath(cgPath, mountRoot)
	var minLimit int64
	found := false

	for {
		data, err := fs.ReadFile(fsys, joinFSPath(mountPoint, cur, "memory.limit_in_bytes"))
		if err == nil {
			s := strings.TrimSpace(string(data))
			if val, parseErr := strconv.ParseInt(s, 10, 64); parseErr == nil && val > 0 && val < cgroupV1UnlimitedThreshold {
				if memTotal <= 0 || val < memTotal {
					if !found || val < minLimit {
						minLimit = val
						found = true
					}
				}
			}
		}
		if cur == "/" {
			break
		}
		next := path.Dir(cur)
		if next == cur {
			break
		}
		cur = next
	}
	return minLimit, found
}
