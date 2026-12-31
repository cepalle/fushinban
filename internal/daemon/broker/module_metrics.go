// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/memlimit"
)

const (
	defaultMetricsTimeout = 5 * time.Second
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

// cfgSecret reads a secret from the setting key, or from the file that the setting key_file names.
func cfgSecret(cfg map[string]any, key string) (string, error) {
	if v := cfgString(cfg, key); v != "" {
		return v, nil
	}
	path := cfgString(cfg, key+"_file")
	if path == "" {
		return "", nil
	}
	raw, err := os.ReadFile(path) //nolint:gosec // the administrator names the file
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
