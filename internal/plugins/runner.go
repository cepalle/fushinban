// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/macro"
	"github.com/cepalle/shinken-go/internal/perfdata"
	"github.com/cepalle/shinken-go/internal/textenc"
)

const maxExternalPluginOutputBytes = 256 << 10 // 256 KiB cap prevents OOM from runaway plugins

// limitedBuffer caps captured stdout/stderr bytes while silently discarding excess
// so runaway external scripts never OOM a Poller or block on full OS pipes.
type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	rem := l.max - l.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = l.buf.Write(p[:rem])
		} else {
			_, _ = l.buf.Write(p)
		}
	}
	return len(p), nil
}

func (l *limitedBuffer) Bytes() []byte { return l.buf.Bytes() }
func (l *limitedBuffer) Len() int      { return l.buf.Len() }

// Runner executes check requests and produces Nagios/Shinken CheckResults.
type Runner interface {
	Execute(ctx context.Context, req domain.CheckRequest) domain.CheckResult
}

// BuiltinFunc executes an in-process check plugin.
type BuiltinFunc func(ctx context.Context, args []string) (exitCode int, stdout string)

// HybridRunner executes built-in Go plugins natively and external binaries safely
// via exec.CommandContext (no shell invocation).
type HybridRunner struct {
	builtins       map[string]BuiltinFunc
	allowedDir     string
	allowExternal  bool
	defaultTimeout time.Duration
	pathCache      sync.Map // map[string]string (cmdName -> confined path)
}

// Option configures a HybridRunner.
type Option func(*HybridRunner)

// WithAllowedPluginDir restricts external plugin execution to binaries inside dir.
func WithAllowedPluginDir(dir string) Option {
	return func(r *HybridRunner) {
		r.allowedDir = dir
		r.allowExternal = dir != ""
	}
}

// WithAllowExternal enables or disables running external OS binaries.
func WithAllowExternal(allow bool) Option {
	return func(r *HybridRunner) {
		r.allowExternal = allow
	}
}

// NewHybridRunner creates a runner preloaded with all built-in Go plugins.
func NewHybridRunner(opts ...Option) *HybridRunner {
	r := &HybridRunner{
		builtins:       make(map[string]BuiltinFunc),
		allowExternal:  false,
		defaultTimeout: 10 * time.Second,
	}
	registerBuiltins(r)
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// Register adds or overrides a built-in plugin.
func (r *HybridRunner) Register(name string, fn BuiltinFunc) {
	r.builtins[strings.ToLower(strings.TrimSpace(name))] = fn
}

func (r *HybridRunner) Execute(ctx context.Context, req domain.CheckRequest) domain.CheckResult {
	start := time.Now().UTC()
	latencyMs := 0.0
	if !req.ScheduledAt.IsZero() && start.After(req.ScheduledAt) {
		latencyMs = float64(start.Sub(req.ScheduledAt).Microseconds()) / 1000.0
	}

	timeout := req.Timeout
	if timeout <= 0 {
		timeout = r.defaultTimeout
	}
	checkCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	res := domain.CheckResult{
		RequestID:   req.ID,
		ObjectType:  req.ObjectType,
		HostName:    req.HostName,
		ServiceDesc: req.ServiceDesc,
		CheckTime:   start,
		LatencyMs:   latencyMs,
	}

	tokens, err := macro.SplitCommandLine(req.CommandLine)
	if err != nil || len(tokens) == 0 {
		res.ExitCode = 3
		res.Output = fmt.Sprintf("UNKNOWN - invalid command line: %v", err)
		res.Error = res.Output
		return res
	}

	cmdName := tokens[0]
	args := tokens[1:]

	lookup := strings.ToLower(cmdName)
	if strings.HasPrefix(lookup, "builtin://") {
		lookup = strings.TrimPrefix(lookup, "builtin://")
	} else {
		lookup = strings.ToLower(filepath.Base(cmdName))
	}

	if fn, ok := r.builtins[lookup]; ok {
		code, stdout := fn(checkCtx, args)
		res.ExitCode = code
		out, longOut, perfRaw, metrics := perfdata.SplitOutput(textenc.SanitizeUTF8(stdout))
		res.Output = out
		res.LongOutput = longOut
		res.PerfdataRaw = perfRaw
		res.Perfdata = metrics
		res.ExecutionTimeMs = float64(time.Since(start).Microseconds()) / 1000.0
		return res
	}

	if !r.allowExternal {
		res.ExitCode = 3
		res.Output = fmt.Sprintf("UNKNOWN - external plugin %q disabled (no built-in match)", cmdName)
		res.Error = res.Output
		return res
	}

	execPath := cmdName
	if r.allowedDir != "" {
		if cached, ok := r.pathCache.Load(cmdName); ok {
			execPath = cached.(string)
		} else {
			confined, errConfine := confineToDir(r.allowedDir, cmdName)
			if errConfine != nil {
				res.ExitCode = 3
				res.Output = fmt.Sprintf("UNKNOWN - %v", errConfine)
				res.Error = res.Output
				return res
			}
			r.pathCache.Store(cmdName, confined)
			execPath = confined
		}
	}

	cmd := buildExternalCommand(checkCtx, execPath, args)
	// WaitDelay prevents orphaned grandchildren holding stdout/stderr FDs from wedging workers past timeout.
	cmd.WaitDelay = 2 * time.Second
	stdout := &limitedBuffer{max: maxExternalPluginOutputBytes}
	stderr := &limitedBuffer{max: maxExternalPluginOutputBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	runErr := cmd.Run()
	res.ExecutionTimeMs = float64(time.Since(start).Microseconds()) / 1000.0

	if checkCtx.Err() == context.DeadlineExceeded {
		res.ExitCode = 2
		res.Output = fmt.Sprintf("CRITICAL - plugin timed out after %s", timeout)
		res.Error = "timeout"
		return res
	}

	exitCode := 0
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			res.ExitCode = 3
			res.Output = fmt.Sprintf("UNKNOWN - plugin execution error: %v", runErr)
			res.Error = runErr.Error()
			return res
		}
	}

	rawOut := textenc.DecodeBytes(stdout.Bytes())
	if strings.TrimSpace(rawOut) == "" && stderr.Len() > 0 {
		rawOut = textenc.DecodeBytes(stderr.Bytes())
	}
	res.ExitCode = exitCode
	out, longOut, perfRaw, metrics := perfdata.SplitOutput(rawOut)
	res.Output = out
	res.LongOutput = longOut
	res.PerfdataRaw = perfRaw
	res.Perfdata = metrics
	return res
}

// buildExternalCommand constructs an OS-appropriate exec.Cmd without invoking a shell.
// On Windows, .ps1 scripts are executed directly via powershell.exe -File so PowerShell
// monitoring probes work seamlessly alongside .exe/.bat/.cmd binaries.
func buildExternalCommand(ctx context.Context, execPath string, args []string) *exec.Cmd {
	if runtime.GOOS == "windows" && strings.EqualFold(filepath.Ext(execPath), ".ps1") {
		psArgs := make([]string, 0, len(args)+5)
		psArgs = append(psArgs, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", execPath)
		psArgs = append(psArgs, args...)
		return exec.CommandContext(ctx, "powershell.exe", psArgs...)
	}
	return exec.CommandContext(ctx, execPath, args...)
}
