// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/fsutil"
	"github.com/cepalle/fushinban/internal/macro"
	"github.com/cepalle/fushinban/internal/plugins"
)

const (
	defaultPerfdataCommandTimeout = 5 * time.Second
	// pipePatience is how long to wait for the reader of a full named pipe.
	pipePatience = time.Second
)

// perfdataLinesModule keeps the file of host_perfdata_file, or of service_perfdata_file, and runs
// from time to time the command that takes care of it.
type perfdataLinesModule struct {
	name       string
	objectType domain.ObjectType
	file       domain.PerfdataFile
	userMacros map[string]string
	runner     *plugins.HybridRunner

	broker *Daemon
	now    func() time.Time

	mu      sync.Mutex // guards out; held while the command runs, the file being closed
	out     *os.File
	stop    context.CancelFunc
	stopped chan struct{}
}

func (m *perfdataLinesModule) Name() string          { return m.name }
func (m *perfdataLinesModule) NeedsLongOutput() bool { return false }

func (m *perfdataLinesModule) setBroker(d *Daemon) { m.broker = d }

func (m *perfdataLinesModule) Init(ctx context.Context, _ map[string]any) error {
	if err := os.MkdirAll(filepath.Dir(m.file.Path), 0o750); err != nil {
		return err
	}
	if err := m.openLocked(); err != nil {
		return err
	}
	if m.file.CommandLine == "" {
		return nil
	}
	m.stopped = make(chan struct{})
	var loopCtx context.Context
	loopCtx, m.stop = context.WithCancel(ctx)
	go m.loop(loopCtx)
	return nil
}

func (m *perfdataLinesModule) openLocked() error {
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	switch m.file.Mode {
	case "w":
		flags = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	case "p":
		// Open for reading too, a pipe does not wait for its reader.
		flags = os.O_CREATE | os.O_RDWR
	}
	f, err := os.OpenFile(m.file.Path, flags, 0o644) //nolint:gosec // the administrator chose the path, and other programs read the file
	if err != nil {
		return err
	}
	m.out = f
	return nil
}

func (m *perfdataLinesModule) closeLocked() error {
	if m.out == nil {
		return nil
	}
	err := m.out.Close()
	m.out = nil
	return err
}

func (m *perfdataLinesModule) HandleBroks(_ context.Context, broks []domain.Brok) error {
	var text strings.Builder
	for i := range broks {
		if broks[i].Type != domain.BrokPerfdataLine {
			continue
		}
		var line domain.PerfdataLine
		if err := json.Unmarshal(broks[i].Payload, &line); err != nil || line.ObjectType != m.objectType {
			continue
		}
		text.WriteString(line.Line)
		text.WriteByte('\n')
	}
	if text.Len() == 0 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.out == nil {
		if err := m.openLocked(); err != nil {
			return err
		}
	}
	if m.file.Mode == "p" {
		_ = m.out.SetWriteDeadline(time.Now().Add(pipePatience)) //nolint:errcheck // files that have no deadline are never full
	}
	_, err := m.out.WriteString(text.String())
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return fmt.Errorf("nothing reads %s, performance data is lost", m.file.Path)
	}
	return err
}

func (m *perfdataLinesModule) loop(ctx context.Context) {
	defer close(m.stopped)
	t := time.NewTicker(m.file.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := m.process(ctx); err != nil && ctx.Err() == nil {
			m.broker.errors.Add(1)
			m.broker.logger.Warn("the command that processes the performance data file failed", "file", m.file.Path, "err", err)
		}
	}
}

// process runs the command while the file is closed: the command may move it.
func (m *perfdataLinesModule) process(ctx context.Context) error {
	args, err := macro.ResolveArgs(m.file.CommandLine, macro.Context{Args: m.file.Args, UserMacros: m.userMacros, Now: m.now()})
	if err != nil {
		return err
	}
	timeout := m.file.Timeout
	if timeout <= 0 {
		timeout = defaultPerfdataCommandTimeout
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	err = m.closeLocked()
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res := m.runner.ExecuteArgs(runCtx, args, timeout)
	if res.ExitCode != 0 {
		err = errors.Join(err, fmt.Errorf("exit code %d: %s", res.ExitCode, res.Output))
	}
	return errors.Join(err, m.openLocked())
}

func (m *perfdataLinesModule) Close() error {
	if m.stop != nil {
		m.stop()
		<-m.stopped
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closeLocked()
}

// newPerfdataRunner returns what runs the processing commands. Most of them only move the file
// away for another program: that needs no external program.
func newPerfdataRunner(allowExternal bool, pluginDir string, files ...string) *plugins.HybridRunner {
	opts := []plugins.Option{plugins.WithAllowExternal(allowExternal)}
	if pluginDir != "" {
		opts = append(opts, plugins.WithAllowedPluginDir(pluginDir))
	}
	r := plugins.NewHybridRunner(opts...)
	r.Register("mv", func(_ context.Context, args []string) (int, string) {
		if len(args) > 0 && args[0] == "-f" {
			args = args[1:]
		}
		if len(args) != 2 {
			return 3, "mv: expected a file and its new name"
		}
		for _, file := range files {
			if file == "" || !sameFile(args[0], file) {
				continue
			}
			if err := fsutil.MoveFile(args[0], args[1]); err != nil {
				return 2, "mv: " + err.Error()
			}
			return 0, "moved"
		}
		return 3, "mv: " + args[0] + " is not a performance data file"
	})
	return r
}

// sameFile reports whether two paths lead to the same file, that a link or a short name of Windows
// may give two names to.
func sameFile(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}
