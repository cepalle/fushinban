// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/fsutil"
	"github.com/cepalle/fushinban/internal/memlimit"
	"github.com/cepalle/fushinban/internal/netguard"
)

const (
	defaultMetricsTimeout = 5 * time.Second
	maxModuleSecretBytes  = int64(64 << 10) // 64 KiB cap for token_file / password_file secrets
	// metricsMaxPending bounds what waits for a metrics server that does not answer, for a
	// Broker of 1 GiB. The oldest measurements go first.
	metricsMaxPending = int64(16 << 20)
	// metricsMaxPayload is how much is sent at once.
	metricsMaxPayload = 1 << 20
	metricsRetryDelay = 5 * time.Second
	metricsMaxDelay   = time.Minute
)

// metricsExporter sends the measurements to a time-series database, one line for each. Lines that
// did not arrive are kept and sent again: writing a measurement twice changes nothing there.
type metricsExporter struct {
	name   string
	send   func(ctx context.Context, lines []byte) error
	logger *slog.Logger
	now    func() time.Time

	pending    [][]byte // complete lines, in chunks of metricsMaxPayload at most
	size       int64
	maxPending int64
	retryAt    time.Time
	delay      time.Duration
	lost       int64 // bytes dropped since the last success
}

func newMetricsExporter(name string, send func(context.Context, []byte) error) *metricsExporter {
	return &metricsExporter{
		name: name, send: send, now: time.Now, maxPending: memlimit.Scale(metricsMaxPending),
		logger: slog.Default().With("broker_module", name),
	}
}

func (e *metricsExporter) add(lines []byte) {
	if len(lines) == 0 {
		return
	}
	if n := len(e.pending); n > 0 && len(e.pending[n-1])+len(lines) <= metricsMaxPayload {
		e.pending[n-1] = append(e.pending[n-1], lines...)
	} else {
		e.pending = append(e.pending, lines)
	}
	e.size += int64(len(lines))
	for e.size > e.maxPending && len(e.pending) > 1 {
		dropped := int64(len(e.pending[0]))
		e.pending[0] = nil
		e.pending = e.pending[1:]
		e.size -= dropped
		e.lost += dropped
	}
}

// flush sends what is pending. After a failure, it lets some time pass before trying again.
func (e *metricsExporter) flush(ctx context.Context) error {
	if e.now().Before(e.retryAt) {
		return nil
	}
	for len(e.pending) > 0 {
		if err := e.send(ctx, e.pending[0]); err != nil {
			if refused, ok := err.(*refusedMetricsError); ok { //nolint:errorlint // never wrapped
				// The same lines would be refused again.
				e.drop()
				return fmt.Errorf("%s: measurements refused: %w", e.name, refused)
			}
			e.delay = min(max(2*e.delay, metricsRetryDelay), metricsMaxDelay)
			e.retryAt = e.now().Add(e.delay)
			return fmt.Errorf("%s: trying again in %s: %w", e.name, e.delay, err)
		}
		e.drop()
		e.delay = 0
	}
	e.pending = nil
	if e.lost > 0 {
		e.logger.Warn("the metrics server answers again, but the oldest measurements were lost", "bytes", e.lost)
		e.lost = 0
	}
	return nil
}

func (e *metricsExporter) drop() {
	e.size -= int64(len(e.pending[0]))
	e.pending[0] = nil
	e.pending = e.pending[1:]
}

// refusedMetricsError tells that the server understood the request and does not want it.
type refusedMetricsError struct{ reason string }

func (e *refusedMetricsError) Error() string { return e.reason }

// eachPerfdataPoint calls fn with every measurement of the events.
func eachPerfdataPoint(broks []domain.Brok, fn func(p *domain.PerfdataPoint)) error {
	for i := range broks {
		if broks[i].Type != domain.BrokPerfdata {
			continue
		}
		var batch domain.PerfdataBatchPayload
		if err := json.Unmarshal(broks[i].Payload, &batch); err != nil {
			return fmt.Errorf("unreadable performance data: %w", err)
		}
		for j := range batch.Points {
			if batch.Points[j].Time.IsZero() {
				batch.Points[j].Time = broks[i].Timestamp
			}
			fn(&batch.Points[j])
		}
	}
	return nil
}

// moduleNetPolicy builds a netguard.Policy for outbound broker modules, defaulting to
// netguard.MonitoringPolicy() (RFC1918 allowed; loopback, link-local/IMDS, multicast, and
// unspecified ranges denied unless explicitly allowed via allow_loopback or allowed_cidrs).
func moduleNetPolicy(cfg map[string]any, timeout time.Duration, disableRedirects bool) (netguard.Policy, error) {
	p := netguard.MonitoringPolicy()
	if timeout > 0 {
		p.DialTimeout = timeout
	}
	if disableRedirects {
		p.DisableRedirects = true
		p.MaxRedirects = 0
	}
	allowLoopback, err := cfgBool(cfg, false, "allow_loopback")
	if err != nil {
		return netguard.Policy{}, err
	}
	p.AllowLoopback = allowLoopback
	if rawCIDRs := cfgString(cfg, "allowed_cidrs"); rawCIDRs != "" {
		cidrs, err := netguard.ParseCIDRs(rawCIDRs)
		if err != nil {
			return netguard.Policy{}, err
		}
		p.AllowedCIDRs = cidrs
	}
	return p, nil
}

// cfgSecret reads a secret from the setting key, or from the file that the setting key_file names,
// enforcing os.OpenRoot symlink confinement and a 64 KiB read cap.
func cfgSecret(cfg map[string]any, key string) (string, error) {
	if v := cfgString(cfg, key); v != "" {
		return v, nil
	}
	rawPath := cfgString(cfg, key+"_file")
	if rawPath == "" {
		return "", nil
	}
	if fsutil.IsUNCOrDevicePath(rawPath) {
		return "", fmt.Errorf("%s_file path %q rejected: UNC or device path", key, rawPath)
	}
	var rootDir, target string
	if credDir := cfgString(cfg, "secrets_dir", "credentials_dir"); credDir != "" {
		rootDir = credDir
		target = rawPath
	} else {
		absPath, err := filepath.Abs(rawPath)
		if err != nil {
			return "", fmt.Errorf("resolve %s_file: %w", key, err)
		}
		rootDir = filepath.Dir(absPath)
		target = filepath.Base(absPath)
	}
	raw, err := fsutil.ReadConfinedFile(rootDir, target, maxModuleSecretBytes, key+"_file")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

func cfgBool(cfg map[string]any, def bool, keys ...string) (bool, error) {
	switch v := strings.ToLower(cfgString(cfg, keys...)); v {
	case "":
		return def, nil
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("invalid value %q for %s (expected true or false)", v, keys[0])
	}
}
