// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/macro"
	"github.com/cepalle/shinken-go/internal/netguard"
	"github.com/cepalle/shinken-go/internal/perfdata"
	"github.com/cepalle/shinken-go/internal/textenc"
)

// PluginEnv holds per-runner network, TLS, clock, credentials, and cache
// dependencies injected into built-in plugins (eliminating package-global state).
type PluginEnv struct {
	HTTPClient              *http.Client
	InsecureHTTPClient      *http.Client
	CloudHTTPClient         *http.Client
	InsecureCloudHTTPClient *http.Client
	Dialer                  *netguard.SafeDialer
	TLSSessionCache         tls.ClientSessionCache
	Policy                  netguard.Policy
	Clock                   clock.Clock
	CredentialsDir          string
	TimeoutExitCode         *int
	cloudCache              *cloudPluginCache
}

func newPluginEnv(policy netguard.Policy, clk clock.Clock) PluginEnv {
	return newPluginEnvWithState(policy, clk, "", nil)
}

func newPluginEnvWithState(policy netguard.Policy, clk clock.Clock, credsDir string, cloudCache *cloudPluginCache) PluginEnv {
	if clk == nil {
		clk = clock.RealClock{}
	}
	if cloudCache == nil {
		cloudCache = newCloudPluginCache()
	}
	dialer := netguard.NewSafeDialer(policy)
	cache := tls.NewLRUClientSessionCache(4096)
	return PluginEnv{
		HTTPClient:              buildPluginHTTPClient(policy, dialer, cache, false),
		InsecureHTTPClient:      buildPluginHTTPClient(policy, dialer, cache, true),
		CloudHTTPClient:         buildCloudHTTPClient(policy, dialer, cache, false),
		InsecureCloudHTTPClient: buildCloudHTTPClient(policy, dialer, cache, true),
		Dialer:                  dialer,
		TLSSessionCache:         cache,
		Policy:                  policy,
		Clock:                   clk,
		CredentialsDir:          strings.TrimSpace(credsDir),
		cloudCache:              cloudCache,
	}
}

func buildPluginHTTPClient(policy netguard.Policy, dialer *netguard.SafeDialer, cache tls.ClientSessionCache, insecureSkipVerify bool) *http.Client {
	tr := netguard.NewTransport(policy, insecureSkipVerify)
	tr.DialContext = dialer.DialContext
	tr.ForceAttemptHTTP2 = true
	if tr.TLSClientConfig != nil {
		tr.TLSClientConfig.ClientSessionCache = cache
	}
	client := netguard.NewHTTPClientWithTransport(policy, tr, 0)
	// Per-request context timeout governs check duration rather than a fixed client timeout.
	client.Timeout = 0
	return client
}

func buildCloudHTTPClient(policy netguard.Policy, dialer *netguard.SafeDialer, cache tls.ClientSessionCache, insecureSkipVerify bool) *http.Client {
	httpsPolicy := policy
	httpsPolicy.DisableRedirects = true
	httpsPolicy.RequireHTTPS = true

	httpsTr := netguard.NewTransport(httpsPolicy, insecureSkipVerify)
	httpsTr.DialContext = dialer.DialContext
	httpsTr.ForceAttemptHTTP2 = true
	if httpsTr.TLSClientConfig != nil {
		httpsTr.TLSClientConfig.ClientSessionCache = cache
	}

	if !policy.AllowLoopback {
		client := netguard.NewHTTPClientWithTransport(httpsPolicy, httpsTr, 0)
		client.Timeout = 0
		return client
	}

	// When loopback is explicitly enabled (tests / local emulators), still require HTTPS
	// for every non-loopback destination and isolate plain HTTP to a loopback-only dialer.
	loopbackHTTPPolicy := netguard.Policy{
		AllowLoopback:    true,
		DisableRedirects: true,
		DialTimeout:      policy.DialTimeout,
		KeepAlive:        policy.KeepAlive,
	}
	loopbackHTTPTr := netguard.NewTransport(loopbackHTTPPolicy, insecureSkipVerify)
	loopbackSD := netguard.NewSafeDialer(loopbackHTTPPolicy)
	if dialer != nil && dialer.Resolver != nil {
		loopbackSD.Resolver = dialer.Resolver
	}
	loopbackHTTPTr.DialContext = newLoopbackOnlyDialContext(loopbackSD)

	rt := &cloudLoopbackSchemeTransport{
		httpsPolicy:    httpsPolicy,
		httpsTr:        httpsTr,
		loopbackHTTPTr: loopbackHTTPTr,
	}
	clientPolicy := policy
	clientPolicy.DisableRedirects = true
	clientPolicy.RequireHTTPS = false
	client := netguard.NewHTTPClientWithTransport(clientPolicy, rt, 0)
	client.Timeout = 0
	return client
}

func (e PluginEnv) clockOrReal() clock.Clock {
	if e.Clock != nil {
		return e.Clock
	}
	return clock.RealClock{}
}

func (e PluginEnv) dialerOrDefault() *netguard.SafeDialer {
	if e.Dialer != nil {
		return e.Dialer
	}
	return netguard.NewSafeDialer(e.Policy)
}

func (e PluginEnv) cloudCacheOrInit() *cloudPluginCache {
	if e.cloudCache != nil {
		return e.cloudCache
	}
	return newCloudPluginCache()
}

// Runner executes check requests and produces Nagios/Shinken CheckResults.
type Runner interface {
	Execute(ctx context.Context, req domain.CheckRequest) domain.CheckResult
}

// BuiltinFunc executes an in-process check plugin without explicit PluginEnv.
type BuiltinFunc func(ctx context.Context, args []string) (exitCode int, stdout string)

// BuiltinEnvFunc executes an in-process check plugin with injected PluginEnv.
type BuiltinEnvFunc func(ctx context.Context, env PluginEnv, args []string) (exitCode int, stdout string)

// RunnerOptions configures a HybridRunner via a single struct.
type RunnerOptions struct {
	AllowExternal           bool
	AllowUnconfinedExternal bool
	AllowedPluginDir        string
	CredentialsDir          string
	DefaultTimeout          time.Duration
	TimeoutExitCode         *int
	NetPolicy               *netguard.Policy
	Clock                   clock.Clock
	AllowPowerShellBypass   bool
	ExtraEnv                []string
}

// HybridRunner executes built-in Go plugins natively and external binaries safely
// via the unified process-tree-isolated executor (no shell invocation).
type HybridRunner struct {
	mu                      sync.RWMutex
	builtins                map[string]BuiltinEnvFunc
	env                     PluginEnv
	allowedDir              string
	allowExternal           bool
	allowExternalSet        bool
	allowUnconfinedExternal bool
	allowPowerShellBypass   bool
	extraEnv                []string
	cachedEnv               []string
	defaultTimeout          time.Duration
}

func (r *HybridRunner) rebuildCachedEnvLocked() {
	r.cachedEnv = sanitizedEnv(r.extraEnv...)
}

// Option configures a HybridRunner.
type Option func(*HybridRunner)

// WithRunnerOptions applies a RunnerOptions struct to a HybridRunner.
func WithRunnerOptions(opts RunnerOptions) Option {
	return func(r *HybridRunner) {
		if !r.allowExternalSet {
			r.allowExternal = opts.AllowExternal
		}
		r.allowUnconfinedExternal = opts.AllowUnconfinedExternal
		if opts.AllowedPluginDir != "" {
			r.allowedDir = opts.AllowedPluginDir
			if !r.allowExternalSet {
				r.allowExternal = true
			}
		}
		if opts.CredentialsDir != "" {
			r.env.CredentialsDir = strings.TrimSpace(opts.CredentialsDir)
		}
		if opts.DefaultTimeout > 0 {
			r.defaultTimeout = opts.DefaultTimeout
		}
		if opts.TimeoutExitCode != nil && *opts.TimeoutExitCode >= 0 && *opts.TimeoutExitCode <= 3 {
			v := *opts.TimeoutExitCode
			r.env.TimeoutExitCode = &v
		}
		if opts.AllowPowerShellBypass {
			r.allowPowerShellBypass = true
		}
		if len(opts.ExtraEnv) > 0 {
			r.extraEnv = append([]string(nil), opts.ExtraEnv...)
			r.rebuildCachedEnvLocked()
		}
		policy := r.env.Policy
		if opts.NetPolicy != nil {
			policy = *opts.NetPolicy
		}
		clk := r.env.Clock
		if opts.Clock != nil {
			clk = opts.Clock
		}
		if opts.NetPolicy != nil || opts.Clock != nil {
			prevTimeoutCode := r.env.TimeoutExitCode
			r.closeIdleLocked()
			r.env = newPluginEnvWithState(policy, clk, r.env.CredentialsDir, r.env.cloudCache)
			r.env.TimeoutExitCode = prevTimeoutCode
		}
	}
}

// WithAllowedPluginDir restricts external plugin execution to binaries inside dir.
func WithAllowedPluginDir(dir string) Option {
	return func(r *HybridRunner) {
		r.allowedDir = dir
		if !r.allowExternalSet {
			r.allowExternal = dir != ""
		}
	}
}

// WithAllowExternal enables or disables running external OS binaries.
func WithAllowExternal(allow bool) Option {
	return func(r *HybridRunner) {
		r.allowExternal = allow
		r.allowExternalSet = true
	}
}

// WithAllowUnconfinedExternal explicitly permits running external OS binaries when
// AllowedPluginDir is empty. By default external execution fails closed without AllowedPluginDir.
func WithAllowUnconfinedExternal(allow bool) Option {
	return func(r *HybridRunner) {
		r.allowUnconfinedExternal = allow
	}
}

// WithCredentialsDir confines file-based plugin credentials (e.g. GCP service account JSON)
// to dir using kernel-enforced os.OpenRoot confinement.
func WithCredentialsDir(dir string) Option {
	return func(r *HybridRunner) {
		r.env.CredentialsDir = strings.TrimSpace(dir)
	}
}

// WithNetPolicy configures the netguard.Policy used by built-in network plugins.
func WithNetPolicy(policy netguard.Policy) Option {
	return func(r *HybridRunner) {
		r.closeIdleLocked()
		r.env = newPluginEnvWithState(policy, r.env.Clock, r.env.CredentialsDir, r.env.cloudCache)
	}
}

// WithClock configures the clock.Clock injected into built-in plugins and execution timing.
func WithClock(clk clock.Clock) Option {
	return func(r *HybridRunner) {
		if clk == nil {
			clk = clock.RealClock{}
		}
		r.env.Clock = clk
	}
}

// WithDefaultTimeout configures the default check execution timeout.
func WithDefaultTimeout(d time.Duration) Option {
	return func(r *HybridRunner) {
		if d > 0 {
			r.defaultTimeout = d
		}
	}
}

// ParseTimeoutState maps Nagios service_check_timeout_state ("o","w","c","u" or full names)
// to exit codes 0..3.
func ParseTimeoutState(raw string) (int, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "o", "ok", "0":
		return 0, nil
	case "w", "warning", "1":
		return 1, nil
	case "c", "critical", "2":
		return 2, nil
	case "u", "unknown", "3":
		return 3, nil
	default:
		return 2, fmt.Errorf("invalid timeout state %q (expected o, w, c, or u)", raw)
	}
}

// WithTimeoutExitCode sets the exit code (0..3) returned when an external plugin times out
// (default 2 = CRITICAL).
func WithTimeoutExitCode(code int) Option {
	return func(r *HybridRunner) {
		if code >= 0 && code <= 3 {
			v := code
			r.env.TimeoutExitCode = &v
		}
	}
}

// WithAllowPowerShellBypass opts in to passing -ExecutionPolicy Bypass when executing
// Windows .ps1 scripts. Defaults to false (honors host ExecutionPolicy).
func WithAllowPowerShellBypass(allow bool) Option {
	return func(r *HybridRunner) {
		r.allowPowerShellBypass = allow
	}
}

// WithExtraEnv adds safe NAGIOS_* environment entries passed to external plugin processes.
func WithExtraEnv(env []string) Option {
	return func(r *HybridRunner) {
		r.extraEnv = append([]string(nil), env...)
		r.rebuildCachedEnvLocked()
	}
}

// NewHybridRunner creates a runner preloaded with all built-in Go plugins.
// By default it enforces netguard.MonitoringPolicy() (blocking IMDS, link-local,
// loopback, multicast, and unspecified destinations) and disables external binaries.
func NewHybridRunner(opts ...Option) *HybridRunner {
	r := &HybridRunner{
		builtins:       make(map[string]BuiltinEnvFunc),
		env:            newPluginEnv(netguard.MonitoringPolicy(), clock.RealClock{}),
		allowExternal:  false,
		defaultTimeout: 10 * time.Second,
	}
	registerBuiltins(r)
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	if r.cachedEnv == nil {
		r.rebuildCachedEnvLocked()
	}
	return r
}

// SetNetPolicy updates the runner's netguard.Policy and rebuilds its PluginEnv HTTP clients and dialer.
func (r *HybridRunner) SetNetPolicy(policy netguard.Policy) *HybridRunner {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeIdleLocked()
	r.env = newPluginEnvWithState(policy, r.env.Clock, r.env.CredentialsDir, r.env.cloudCache)
	return r
}

// SetCredentialsDir updates the runner's confined credentials root directory.
func (r *HybridRunner) SetCredentialsDir(dir string) *HybridRunner {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.env.CredentialsDir = strings.TrimSpace(dir)
	return r
}

// SetClock updates the runner's injected clock.Clock.
func (r *HybridRunner) SetClock(clk clock.Clock) *HybridRunner {
	r.mu.Lock()
	defer r.mu.Unlock()
	if clk == nil {
		clk = clock.RealClock{}
	}
	r.env.Clock = clk
	return r
}

// Env returns a snapshot of the runner's current PluginEnv.
func (r *HybridRunner) Env() PluginEnv {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.env
}

// Close releases idle HTTP keep-alive connections owned by this runner.
func (r *HybridRunner) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeIdleLocked()
}

func (r *HybridRunner) closeIdleLocked() {
	if r.env.HTTPClient != nil {
		r.env.HTTPClient.CloseIdleConnections()
	}
	if r.env.InsecureHTTPClient != nil {
		r.env.InsecureHTTPClient.CloseIdleConnections()
	}
	if r.env.CloudHTTPClient != nil {
		r.env.CloudHTTPClient.CloseIdleConnections()
	}
	if r.env.InsecureCloudHTTPClient != nil {
		r.env.InsecureCloudHTTPClient.CloseIdleConnections()
	}
}

// Register adds or overrides a built-in plugin.
func (r *HybridRunner) Register(name string, fn BuiltinFunc) {
	r.RegisterWithEnv(name, func(ctx context.Context, _ PluginEnv, args []string) (int, string) {
		return fn(ctx, args)
	})
}

// RegisterWithEnv adds or overrides a built-in plugin that receives PluginEnv.
func (r *HybridRunner) RegisterWithEnv(name string, fn BuiltinEnvFunc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.builtins[strings.ToLower(strings.TrimSpace(name))] = fn
}

// Execute runs req.CommandArgs directly when provided, otherwise tokenizes
// req.CommandLine and runs the resolved built-in or external plugin.
func (r *HybridRunner) Execute(ctx context.Context, req domain.CheckRequest) domain.CheckResult {
	return r.ExecuteWithEnv(ctx, req, nil)
}

// ExecuteWithEnv executes req like Execute while additionally injecting safe
// per-execution NAGIOS_* / SHINKEN_MACRO_* environment variables for external plugins.
func (r *HybridRunner) ExecuteWithEnv(ctx context.Context, req domain.CheckRequest, dynamicEnv []string) domain.CheckResult {
	if len(req.CommandArgs) > 0 {
		return r.executeTokens(ctx, req, req.CommandArgs, dynamicEnv)
	}
	tokens, err := macro.SplitCommandLine(req.CommandLine)
	if err != nil || len(tokens) == 0 {
		start := r.Env().clockOrReal().Now()
		res := r.initResult(req, start)
		res.ExitCode = 3
		res.Output = fmt.Sprintf("UNKNOWN - invalid command line: %v", err)
		res.Error = res.Output
		return res
	}
	return r.executeTokens(ctx, req, tokens, dynamicEnv)
}

// ExecuteArgs executes a pre-tokenized command argv directly without string re-splitting.
func (r *HybridRunner) ExecuteArgs(ctx context.Context, argv []string, timeout time.Duration) domain.CheckResult {
	return r.ExecuteArgsWithEnv(ctx, argv, timeout, nil)
}

// ExecuteArgsWithEnv executes a pre-tokenized command argv with safe per-call
// NAGIOS_* / SHINKEN_MACRO_* environment variables injected into external plugins.
func (r *HybridRunner) ExecuteArgsWithEnv(ctx context.Context, argv []string, timeout time.Duration, dynamicEnv []string) domain.CheckResult {
	req := domain.CheckRequest{Timeout: timeout}
	if len(argv) == 0 {
		start := r.Env().clockOrReal().Now()
		res := r.initResult(req, start)
		res.ExitCode = 3
		res.Output = "UNKNOWN - empty command arguments"
		res.Error = res.Output
		return res
	}
	return r.executeTokens(ctx, req, argv, dynamicEnv)
}

func (r *HybridRunner) initResult(req domain.CheckRequest, start time.Time) domain.CheckResult {
	latencyMs := 0.0
	if !req.ScheduledAt.IsZero() && start.After(req.ScheduledAt) {
		latencyMs = float64(start.Sub(req.ScheduledAt).Microseconds()) / 1000.0
	}
	return domain.CheckResult{
		RequestID:   req.ID,
		ObjectType:  req.ObjectType,
		HostName:    req.HostName,
		ServiceDesc: req.ServiceDesc,
		CheckTime:   start,
		LatencyMs:   latencyMs,
	}
}

func (r *HybridRunner) executeTokens(ctx context.Context, req domain.CheckRequest, tokens []string, dynamicEnv []string) domain.CheckResult {
	r.mu.RLock()
	env := r.env
	defaultTimeout := r.defaultTimeout
	allowExternal := r.allowExternal
	allowUnconfined := r.allowUnconfinedExternal
	allowedDir := r.allowedDir
	allowPSBypass := r.allowPowerShellBypass
	cachedEnv := r.cachedEnv
	cmdName := tokens[0]
	args := tokens[1:]
	lookup := strings.ToLower(cmdName)
	var (
		builtinFn      BuiltinEnvFunc
		isBuiltin      bool
		checkDirBypass bool
	)
	if strings.HasPrefix(lookup, "builtin://") {
		lookup = strings.TrimPrefix(lookup, "builtin://")
		builtinFn, isBuiltin = r.builtins[lookup]
	} else if strings.ContainsAny(cmdName, `/\`) || filepath.IsAbs(cmdName) {
		base := strings.ToLower(filepath.Base(cmdName))
		if fn, ok := r.builtins[base]; ok {
			builtinFn, isBuiltin = fn, true
			checkDirBypass = allowExternal && allowedDir != ""
		}
	} else {
		builtinFn, isBuiltin = r.builtins[lookup]
	}
	r.mu.RUnlock()

	if checkDirBypass {
		if _, err := confineToDir(allowedDir, cmdName); err == nil {
			// Explicit path inside AllowedDir overrides a built-in sharing the same basename.
			builtinFn, isBuiltin = nil, false
		}
	}

	clk := env.clockOrReal()
	start := clk.Now()
	res := r.initResult(req, start)

	timeout := req.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	checkCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	elapsedMs := func() float64 {
		d := clk.Now().Sub(start)
		if d < 0 {
			return 0
		}
		return float64(d.Microseconds()) / 1000.0
	}

	if isBuiltin {
		code, stdout := builtinFn(checkCtx, env, args)
		if errors.Is(checkCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil && env.TimeoutExitCode != nil && *env.TimeoutExitCode >= 0 && *env.TimeoutExitCode <= 3 {
			code = *env.TimeoutExitCode
			stdout = fmt.Sprintf("%s - plugin timed out after %s", severityWord(code), timeout)
			res.Error = "timeout"
		}
		res.ExitCode = code
		out, longOut, perfRaw, metrics := perfdata.SplitOutput(stdout)
		res.Output = out
		res.LongOutput = longOut
		res.PerfdataRaw = perfRaw
		res.Perfdata = metrics
		res.ExecutionTimeMs = elapsedMs()
		return res
	}

	if !allowExternal {
		res.ExitCode = 3
		res.Output = fmt.Sprintf("UNKNOWN - external plugin %q disabled (no built-in match)", cmdName)
		res.Error = res.Output
		return res
	}

	execCfg := externalExecConfig{
		AllowExternal:           allowExternal,
		AllowUnconfinedExternal: allowUnconfined,
		AllowedDir:              allowedDir,
		AllowPowerShellBypass:   allowPSBypass,
		DynamicEnv:              dynamicEnv,
		CachedEnv:               cachedEnv,
	}
	execRes := executeExternal(checkCtx, execCfg, cmdName, args)
	res.ExecutionTimeMs = elapsedMs()

	if execRes.TimedOut {
		code := 2
		if env.TimeoutExitCode != nil && *env.TimeoutExitCode >= 0 && *env.TimeoutExitCode <= 3 {
			code = *env.TimeoutExitCode
		}
		word := "CRITICAL"
		switch code {
		case 0:
			word = "OK"
		case 1:
			word = "WARNING"
		case 3:
			word = "UNKNOWN"
		}
		res.ExitCode = code
		res.Output = fmt.Sprintf("%s - plugin timed out after %s", word, timeout)
		res.Error = "timeout"
		return res
	}

	exitCode := execRes.ExitCode
	if execRes.Err != nil {
		var exitErr *exec.ExitError
		if !errors.As(execRes.Err, &exitErr) {
			res.ExitCode = 3
			res.Output = fmt.Sprintf("UNKNOWN - %v", execRes.Err)
			res.Error = execRes.Err.Error()
			return res
		}
	}

	rawOut := textenc.DecodeBytes(execRes.Stdout)
	if strings.TrimSpace(rawOut) == "" && len(execRes.Stderr) > 0 {
		rawOut = textenc.DecodeBytes(execRes.Stderr)
	}
	res.ExitCode = exitCode
	out, longOut, perfRaw, metrics := perfdata.SplitOutput(rawOut)
	res.Output = out
	res.LongOutput = longOut
	res.PerfdataRaw = perfRaw
	res.Perfdata = metrics
	return res
}
