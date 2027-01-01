// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/formername"
)

const (
	// maxExternalPluginOutputBytes caps captured stdout/stderr bytes per stream
	// so runaway external plugins or notifications never OOM a daemon or hang pipes.
	maxExternalPluginOutputBytes = 256 << 10 // 256 KiB

	// externalWaitDelay bounds how long exec waits for orphaned I/O pipes after kill.
	externalWaitDelay = 2 * time.Second
)

// limitedBuffer caps captured stdout/stderr bytes while silently discarding excess
// so runaway external scripts never OOM a Poller/Reactionner or block on full OS pipes.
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

// allowedBaseEnvKeys lists the minimal, non-secret OS environment variables
// permitted to pass into child plugin/notification processes.
var allowedBaseEnvKeys = map[string]struct{}{
	"PATH":         {},
	"HOME":         {},
	"USER":         {},
	"TMPDIR":       {},
	"TEMP":         {},
	"TMP":          {},
	"LANG":         {},
	"LC_ALL":       {},
	"SYSTEMROOT":   {},
	"SYSTEMDRIVE":  {},
	"PROGRAMDATA":  {},
	"LOCALAPPDATA": {},
	"APPDATA":      {},
	"COMSPEC":      {},
	"PATHEXT":      {},
	"PSMODULEPATH": {},
	"WINDIR":       {},
	"USERPROFILE":  {},
}

// sanitizedEnv builds a strict allowlisted environment for external child processes.
// It NEVER returns nil (preventing accidental inheritance of the parent process environment)
// and explicitly strips all FUSHINBAN_* secrets (e.g. FUSHINBAN_RPC_TOKEN, FUSHINBAN_SMTP_PASSWORD,
// FUSHINBAN_DATABASE_URL, FUSHINBAN_JWT_SECRET, FUSHINBAN_NSCA_PASSWORD).
// Safe NAGIOS_* variables from the host environment or caller-provided extraEnv are preserved.
func sanitizedEnv(extraEnv ...string) []string {
	out := make([]string, 0, len(allowedBaseEnvKeys)+len(extraEnv))
	seen := make(map[string]int, len(allowedBaseEnvKeys)+len(extraEnv))

	addEntry := func(kv string, allowNonNagiosBase bool) {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return
		}
		upper := strings.ToUpper(k)
		// Explicit defense-in-depth: never pass any setting of the program to child plugins.
		if formername.IsPrivateEnv(upper) {
			return
		}
		permitted := false
		if allowNonNagiosBase {
			if _, ok := allowedBaseEnvKeys[upper]; ok {
				permitted = true
			}
		}
		if !permitted && isSafeNagiosEnvKey(upper) {
			permitted = true
		}
		if !permitted {
			return
		}
		if idx, exists := seen[upper]; exists {
			out[idx] = kv
			return
		}
		seen[upper] = len(out)
		out = append(out, kv)
	}

	for _, kv := range os.Environ() {
		addEntry(kv, true)
	}
	for _, kv := range extraEnv {
		addEntry(kv, false)
	}
	return out
}

func isSafeNagiosEnvKey(upperKey string) bool {
	if !strings.HasPrefix(upperKey, "NAGIOS_") || len(upperKey) <= len("NAGIOS_") {
		return false
	}
	return isUpperIdent(upperKey)
}

func isUpperIdent(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// isSafeDynamicEnvKey validates caller-supplied per-execution macro env keys.
// It permits NAGIOS_* and non-secret FUSHINBAN_MACRO_* keys while rejecting any
// credential/secret/auth/token/password/URL/DSN key (never used on os.Environ()).
func isSafeDynamicEnvKey(upperKey string) bool {
	if !isUpperIdent(upperKey) {
		return false
	}
	if strings.HasPrefix(upperKey, "FUSHINBAN_") {
		if !strings.HasPrefix(upperKey, "FUSHINBAN_MACRO_") || len(upperKey) <= len("FUSHINBAN_MACRO_") {
			return false
		}
		for _, tok := range []string{"SECRET", "PASSWORD", "PASSWD", "TOKEN", "AUTH", "CRED", "DATABASE_URL", "DSN", "PRIVATE_KEY", "API_KEY"} {
			if strings.Contains(upperKey, tok) {
				return false
			}
		}
		return true
	}
	return isSafeNagiosEnvKey(upperKey)
}

// mergeDynamicEnv returns a child environment based on base with safe per-call
// NAGIOS_* / FUSHINBAN_MACRO_* overrides appended without mutating base.
func mergeDynamicEnv(base []string, dynamic map[string]string) []string {
	if len(dynamic) == 0 {
		return base
	}
	out := make([]string, len(base), len(base)+len(dynamic))
	copy(out, base)
	seen := make(map[string]int, len(out))
	for i, kv := range out {
		if k, _, ok := strings.Cut(kv, "="); ok && k != "" {
			seen[strings.ToUpper(k)] = i
		}
	}
	for k, v := range dynamic {
		upper := strings.ToUpper(k)
		if !isSafeDynamicEnvKey(upper) || strings.ContainsRune(v, 0) {
			continue
		}
		kv := k + "=" + v
		if idx, exists := seen[upper]; exists {
			out[idx] = kv
			continue
		}
		seen[upper] = len(out)
		out = append(out, kv)
	}
	return out
}

// externalExecConfig holds validated parameters for unified safe external execution.
type externalExecConfig struct {
	AllowExternal           bool
	AllowUnconfinedExternal bool
	AllowedDir              string
	AllowPowerShellBypass   bool
	ExtraEnv                []string
	DynamicEnv              map[string]string // macros of this very execution
	CachedEnv               []string
}

type externalExecResult struct {
	ExecPath string
	ExitCode int
	Stdout   []byte
	Stderr   []byte
	TimedOut bool
	// Started tells whether the process ran at all, successfully or not.
	Started bool
	Err     error
}

// executeExternal runs an external plugin or notification binary safely using
// fail-closed directory confinement, sanitized allowlisted env, 256 KiB bounded
// stdout/stderr buffers, Windows script argument hardening, and OS process-tree cleanup.
func executeExternal(ctx context.Context, cfg externalExecConfig, cmdName string, args []string) externalExecResult {
	if !cfg.AllowExternal {
		return externalExecResult{
			Err: fmt.Errorf("external command %q disabled (allowExternal=false)", cmdName),
		}
	}

	execPath := cmdName
	if cfg.AllowedDir != "" {
		confined, err := confineToDir(cfg.AllowedDir, cmdName)
		if err != nil {
			return externalExecResult{Err: err}
		}
		execPath = confined
	} else if !cfg.AllowUnconfinedExternal {
		return externalExecResult{
			Err: fmt.Errorf("external command %q rejected: AllowedDir is required unless AllowUnconfinedExternal is enabled", cmdName),
		}
	}

	if err := validateExternalArgs(execPath, args); err != nil {
		return externalExecResult{ExecPath: execPath, Err: err}
	}

	cmd := buildExternalCommand(ctx, execPath, args, cfg.AllowPowerShellBypass)
	if cfg.CachedEnv != nil {
		cmd.Env = mergeDynamicEnv(cfg.CachedEnv, cfg.DynamicEnv)
	} else {
		cmd.Env = mergeDynamicEnv(sanitizedEnv(cfg.ExtraEnv...), cfg.DynamicEnv)
	}
	cmd.WaitDelay = externalWaitDelay

	stdout := &limitedBuffer{max: maxExternalPluginOutputBytes}
	stderr := &limitedBuffer{max: maxExternalPluginOutputBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	runErr := runCommandWithTreeCleanup(ctx, cmd)

	res := externalExecResult{
		ExecPath: execPath,
		Stdout:   stdout.Bytes(),
		Stderr:   stderr.Bytes(),
		Started:  cmd.Process != nil,
	}

	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		res.TimedOut = true
		res.Err = context.DeadlineExceeded
		return res
	}

	if runErr != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](runErr); ok {
			res.ExitCode = exitErr.ExitCode()
			res.Err = runErr
			return res
		}
		res.Err = runErr
		return res
	}
	return res
}

// validateExternalArgs rejects NUL bytes in all arguments and enforces strict
// shell-metacharacter rejection for Windows batch scripts (.bat/.cmd) and
// control-character rejection for PowerShell scripts (.ps1).
func validateExternalArgs(execPath string, args []string) error {
	return validateExternalArgsForOS(runtime.GOOS, execPath, args)
}

func validateExternalArgsForOS(goos, execPath string, args []string) error {
	if strings.TrimSpace(execPath) == "" || strings.ContainsRune(execPath, 0) {
		return fmt.Errorf("invalid external executable path")
	}
	ext := strings.ToLower(filepath.Ext(execPath))
	isWinBatch := goos == "windows" && (ext == ".bat" || ext == ".cmd")
	isWinPS1 := goos == "windows" && ext == ".ps1"

	for i, arg := range args {
		if strings.ContainsRune(arg, 0) {
			return fmt.Errorf("argument %d contains NUL byte", i)
		}
		if isWinBatch {
			// cmd.exe interprets these characters as command separators, redirection,
			// variable expansion, escapes, or quote breaks even when passed via CreateProcess.
			if strings.ContainsAny(arg, "&|<>^%!();\"`") || hasControlChar(arg) {
				return fmt.Errorf("batch script argument %d contains forbidden cmd.exe shell metacharacter", i)
			}
		}
		if isWinPS1 {
			if strings.ContainsRune(arg, '"') || hasControlChar(arg) {
				return fmt.Errorf("PowerShell script argument %d contains forbidden quote or control character", i)
			}
		}
	}
	return nil
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// windowsPowerShellPath returns the canonical system path to Windows PowerShell
// so script execution never searches the current working directory or untrusted PATH.
func windowsPowerShellPath() string {
	for _, envKey := range []string{"SystemRoot", "WINDIR"} {
		if root := strings.TrimSpace(os.Getenv(envKey)); root != "" {
			return filepath.Join(root, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
		}
	}
	return `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`
}

// buildExternalCommand constructs an OS-appropriate exec.Cmd without invoking a shell.
// On Windows, .ps1 scripts are executed directly via %SystemRoot%\System32\WindowsPowerShell\v1.0\powershell.exe
// -NoProfile -NonInteractive -File respecting the host's ExecutionPolicy by default (never blindly adding
// -ExecutionPolicy Bypass unless allowPowerShellBypass is explicitly opted in).
func buildExternalCommand(ctx context.Context, execPath string, args []string, allowPowerShellBypass bool) *exec.Cmd {
	if runtime.GOOS == "windows" && strings.EqualFold(filepath.Ext(execPath), ".ps1") {
		psArgs := make([]string, 0, len(args)+7)
		psArgs = append(psArgs, "-NoProfile", "-NonInteractive", "-InputFormat", "None")
		if allowPowerShellBypass {
			psArgs = append(psArgs, "-ExecutionPolicy", "Bypass")
		}
		psArgs = append(psArgs, "-File", execPath)
		psArgs = append(psArgs, args...)
		return exec.CommandContext(ctx, windowsPowerShellPath(), psArgs...) // #nosec G204 G702 -- execPath is confined via confineToDir and executable is fixed SystemRoot WindowsPowerShell path without a shell
	}
	return exec.CommandContext(ctx, execPath, args...) // #nosec G204 G702 -- execPath is confined via confineToDir and no shell reads the arguments
}

// confineToDir resolves cmdName inside allowedDir and fails CLOSED if any path
// component is missing, escapes allowedDir lexically or via symlink, fails
// symlink resolution, or is not a regular file verified through os.OpenRoot.
func confineToDir(allowedDir, cmdName string) (string, error) {
	if strings.TrimSpace(allowedDir) == "" {
		return "", fmt.Errorf("invalid allowed plugin dir: empty")
	}
	if strings.TrimSpace(cmdName) == "" || strings.ContainsRune(cmdName, 0) {
		return "", fmt.Errorf("invalid command path %q", cmdName)
	}

	absDir, err := filepath.Abs(allowedDir)
	if err != nil {
		return "", fmt.Errorf("invalid allowed plugin dir: %w", err)
	}
	evalDir, err := filepath.EvalSymlinks(absDir)
	if err != nil {
		return "", fmt.Errorf("invalid allowed plugin dir %q: %w", allowedDir, err)
	}

	candidate := cmdName
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(absDir, candidate)
	}
	absCand, err := filepath.Abs(candidate)
	if err != nil {
		return "", fmt.Errorf("invalid command path %q: %w", cmdName, err)
	}
	if !isWithinDir(absDir, absCand) && !isWithinDir(evalDir, absCand) {
		return "", fmt.Errorf("command path %q escapes allowed directory", cmdName)
	}

	// Fail closed: EvalSymlinks MUST succeed; never fall back to returning absCand.
	evalCand, err := filepath.EvalSymlinks(absCand)
	if err != nil {
		return "", fmt.Errorf("command path %q cannot be resolved inside allowed directory: %w", cmdName, err)
	}
	if !isWithinDir(evalDir, evalCand) {
		return "", fmt.Errorf("command path %q escapes allowed directory via symlink", cmdName)
	}

	// Kernel-level root confinement check via Go 1.24+ os.OpenRoot.
	rel, err := filepath.Rel(evalDir, evalCand)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("command path %q escapes allowed directory", cmdName)
	}
	root, err := os.OpenRoot(evalDir)
	if err != nil {
		return "", fmt.Errorf("open allowed plugin root %q: %w", allowedDir, err)
	}
	defer func() { _ = root.Close() }()

	info, err := root.Stat(rel)
	if err != nil {
		return "", fmt.Errorf("command path %q inaccessible inside allowed directory: %w", cmdName, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("command path %q is not a regular file", cmdName)
	}

	return evalCand, nil
}

func isWithinDir(baseDir, targetPath string) bool {
	b := filepath.Clean(baseDir)
	t := filepath.Clean(targetPath)
	if runtime.GOOS == "windows" {
		b = strings.ToLower(b)
		t = strings.ToLower(t)
	}
	rel, err := filepath.Rel(b, t)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || filepath.IsAbs(rel) {
		return false
	}
	if strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}
