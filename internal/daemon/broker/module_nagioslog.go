// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/nagfmt"
	"github.com/cepalle/fushinban/internal/timeperiod"
)

// logRotation is a value of log_rotation_method.
type logRotation struct {
	label  string
	period func(t time.Time) string // what stays the same as long as the file does
}

var logRotations = map[string]logRotation{
	"n": {},
	"h": {"HOURLY", func(t time.Time) string { return t.Format("2006-01-02 15 -07") }},
	"d": {"DAILY", func(t time.Time) string { return t.Format(time.DateOnly) }},
	"w": {"WEEKLY", func(t time.Time) string { // weeks start on Sunday
		return t.AddDate(0, 0, -int(t.Weekday())).Format(time.DateOnly)
	}},
	"m": {"MONTHLY", func(t time.Time) string { return t.Format("2006-01") }},
}

func parseLogRotation(raw string) (logRotation, error) {
	method := strings.ToLower(strings.TrimSpace(raw))
	switch method {
	case "", "none":
		method = "n"
	case "hourly", "daily", "weekly", "monthly":
		method = method[:1]
	}
	r, ok := logRotations[method]
	if !ok {
		return r, fmt.Errorf("invalid log_rotation_method %q (expected n, h, d, w, or m)", raw)
	}
	return r, nil
}

// nagiosLogModule writes nagios.log, as the log_* directives of the configuration ask.
type nagiosLogModule struct {
	name    string
	broker  *Daemon
	now     func() time.Time
	version string
	journal nagfmt.Journal
	out     *rotatingAppendFile
	// rotation is the one asked in the configuration of the module; without it, the module
	// follows log_rotation_method.
	rotation *logRotation
	// fileSince is when the current file was begun or, for one found at startup, last written.
	fileSince    time.Time
	statesLogged bool
}

func newNagiosLogModule(name string) BrokerModule {
	return &nagiosLogModule{name: name, now: time.Now}
}

func (m *nagiosLogModule) Name() string          { return m.name }
func (m *nagiosLogModule) NeedsLongOutput() bool { return false }

func (m *nagiosLogModule) setBroker(d *Daemon) { m.broker = d }

func (m *nagiosLogModule) Init(_ context.Context, cfg map[string]any) error {
	maxBytes, err := cfgInt64(cfg, defaultModuleMaxBytes, "max_bytes")
	if err != nil {
		return err
	}
	if maxBytes < 0 {
		return fmt.Errorf("%s module max_bytes must be >= 0", m.name)
	}
	if raw := cfgString(cfg, "log_rotation_method", "rotation_method"); raw != "" {
		r, err := parseLogRotation(raw)
		if err != nil {
			return err
		}
		m.rotation = &r
	}
	m.out, err = openRotatingAppendFile(cfg, m.name, maxBytes)
	if err != nil {
		return err
	}
	now := m.now()
	m.version = moduleVersion(cfg)
	m.fileSince = m.out.lastWrite
	if m.fileSince.IsZero() {
		m.fileSince = now
	}
	return m.out.writeLines([]string{
		nagfmt.Stamped(now, fmt.Sprintf("%s starting... (PID=%d)", m.version, os.Getpid())),
		nagfmt.Stamped(now, "LOG VERSION: 2.0"),
	})
}

func (m *nagiosLogModule) HandleBroks(ctx context.Context, broks []domain.Brok) error {
	if m.out == nil {
		return fmt.Errorf("%s module not initialized", m.name)
	}
	settings := m.broker.settings(ctx)
	rotateErr := m.rotateIfDue(ctx, &settings)

	var lines []string
	var statesErr error
	if !m.statesLogged {
		m.statesLogged = true
		if on := settings.LogInitialStates; on == nil || *on {
			lines, statesErr = m.states(ctx, "INITIAL", m.now())
		}
	}
	for i := range broks {
		for _, e := range m.journal.Entries(&broks[i]) {
			if e.Wanted(&settings) {
				lines = append(lines, e.String())
			}
		}
	}
	return errors.Join(rotateErr, statesErr, m.out.writeLines(lines))
}

// rotateIfDue begins a new file when the configured period is over. The new file starts with the
// state of everything, so that it can be read without the previous ones.
func (m *nagiosLogModule) rotateIfDue(ctx context.Context, settings *domain.GlobalSettings) error {
	rotation := m.rotation
	if rotation == nil {
		r, err := parseLogRotation(settings.LogRotationMethod)
		if err != nil {
			return err
		}
		rotation = &r
	}
	if rotation.period == nil {
		return nil
	}
	loc, err := timeperiod.ResolveTimezone(settings.UseTimezone)
	if err != nil {
		loc = time.UTC // as the Scheduler does, which reports it
	}
	now := m.now().In(loc)
	if rotation.period(m.fileSince.In(loc)) == rotation.period(now) {
		return nil
	}
	if err := m.out.archive("nagios-" + now.Format("01-02-2006-15")); err != nil {
		return fmt.Errorf("rotate the log: %w", err)
	}
	m.fileSince = now
	var lines []string
	if on := settings.LogCurrentStates; on == nil || *on {
		lines, err = m.states(ctx, "CURRENT", now)
	}
	return errors.Join(err, m.out.writeLines(append([]string{
		nagfmt.Stamped(now, "LOG ROTATION: "+rotation.label),
		nagfmt.Stamped(now, "LOG VERSION: 2.0"),
	}, lines...)))
}

// states describes the state of every host and service.
func (m *nagiosLogModule) states(ctx context.Context, when string, at time.Time) ([]string, error) {
	if m.broker == nil || m.broker.store == nil {
		return nil, nil
	}
	snapshot, err := m.broker.store.LoadRetention(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("read the state: %w", err)
	}
	lines := make([]string, 0, len(snapshot.Hosts)+len(snapshot.Services))
	for i := range snapshot.Hosts {
		lines = append(lines, nagfmt.Stamped(at, nagfmt.HostState(when, &snapshot.Hosts[i])))
	}
	for i := range snapshot.Services {
		lines = append(lines, nagfmt.Stamped(at, nagfmt.ServiceState(when, &snapshot.Services[i])))
	}
	return lines, nil
}

func (m *nagiosLogModule) Close() error {
	if m.out == nil {
		return nil
	}
	err := m.out.writeLines([]string{
		nagfmt.Stamped(m.now(), fmt.Sprintf("Successfully shutdown... (PID=%d)", os.Getpid())),
	})
	err = errors.Join(err, m.out.close())
	m.out = nil
	return err
}
