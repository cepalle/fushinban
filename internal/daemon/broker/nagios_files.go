// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/fsutil"
)

// nagiosFilesRetry is how long to wait before trying again what failed.
const nagiosFilesRetry = 30 * time.Second

// nagiosFilePerm lets the programs that read the files of Nagios run as another user.
const nagiosFilePerm = "0644"

// nagiosFiles keeps the files that nagios.cfg names, when the Arbiter asks for them.
type nagiosFiles struct {
	mu      sync.Mutex
	wanted  *domain.FilesInUse
	modules []string // those started for these files
	retryAt time.Time
	failed  map[string]string // the last failure of each path, to tell it once

	lock       string
	socket     context.CancelFunc
	socketDone chan struct{}
}

// useNagiosFiles follows what the Arbiter asks for. It does nothing when that did not change.
func (d *Daemon) useNagiosFiles(files *domain.FilesInUse) {
	n := &d.nagiosFiles
	n.mu.Lock()
	defer n.mu.Unlock()
	if reflect.DeepEqual(files, n.wanted) {
		return
	}
	d.stopNagiosFilesLocked()
	n.wanted = files
	d.startNagiosFilesLocked()
}

// retryNagiosFiles starts what could not be, for example because a directory was not there.
func (d *Daemon) retryNagiosFiles() {
	n := &d.nagiosFiles
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.retryAt.IsZero() && !time.Now().Before(n.retryAt) {
		d.startNagiosFilesLocked()
	}
}

func (d *Daemon) startNagiosFilesLocked() {
	n := &d.nagiosFiles
	n.retryAt = time.Time{}
	if n.wanted == nil {
		return
	}
	files := n.wanted
	runner := newPerfdataRunner(d.opts.AllowExternalPlugins, d.opts.AllowedPluginDir, files.HostPerfdata.Path, files.ServicePerfdata.Path)
	perfdata := func(name string, objectType domain.ObjectType, file domain.PerfdataFile) BrokerModule {
		return &perfdataLinesModule{
			name: name, objectType: objectType, file: file,
			userMacros: files.UserMacros, runner: runner, now: time.Now,
		}
	}
	retentionPath := files.Retention
	if files.NoRetention {
		retentionPath = ""
	}
	for _, f := range []struct {
		path string
		mod  BrokerModule
		cfg  map[string]any
	}{
		{files.Status, newStatusDatModule(), map[string]any{"interval": cmp.Or(files.StatusInterval, defaultStateFileInterval)}},
		{retentionPath, newRetentionDatModule(), map[string]any{
			"interval": files.RetentionInterval, "only_at_the_end": files.RetentionInterval <= 0,
		}},
		{files.ObjectCache, newObjectsCacheModule(), map[string]any{}},
		{files.Log, newNagiosLogModule("nagios-log"), map[string]any{"max_bytes": 0, "archive_dir": files.LogArchiveDir}},
		{files.HostPerfdata.Path, perfdata("nagios-host-perfdata", domain.ObjectHost, files.HostPerfdata), nil},
		{files.ServicePerfdata.Path, perfdata("nagios-service-perfdata", domain.ObjectService, files.ServicePerfdata), nil},
	} {
		if f.path == "" {
			continue
		}
		if f.cfg != nil {
			f.cfg["path"], f.cfg["permissions"] = f.path, nagiosFilePerm
		}
		d.startNagiosFileLocked(f.path, f.mod, f.cfg)
	}
	if socket := localSyslogSocket(); files.Syslog && socket != "" {
		d.startNagiosFileLocked(socket, newLocalSyslog(socket), nil)
	}
	if err := d.writeLockFileLocked(files.Lock); err != nil {
		d.nagiosFileFailedLocked(files.Lock, err)
	}
	d.serveQuerySocketLocked(files.QuerySocket)
}

func (d *Daemon) startNagiosFileLocked(path string, mod BrokerModule, cfg map[string]any) {
	name := mod.Name()
	d.modMu.RLock()
	_, there := d.modules[name]
	d.modMu.RUnlock()
	if there { // started before a retry, or by the administrator, whose settings then apply
		return
	}
	if err := d.registerModule(mod, cfg); err != nil {
		d.nagiosFileFailedLocked(path, err)
		return
	}
	d.nagiosFiles.modules = append(d.nagiosFiles.modules, name)
	d.logger.Info("using a file of nagios.cfg", "path", path)
}

func (d *Daemon) nagiosFileFailedLocked(path string, err error) {
	n := &d.nagiosFiles
	n.retryAt = time.Now().Add(nagiosFilesRetry)
	if n.failed[path] == err.Error() {
		return
	}
	if n.failed == nil {
		n.failed = make(map[string]string)
	}
	n.failed[path] = err.Error()
	d.logger.Warn("cannot use a file of nagios.cfg, will try again", "path", path, "err", err)
}

// writeLockFileLocked writes the process id where the scripts that manage Nagios look for it.
func (d *Daemon) writeLockFileLocked(path string) error {
	if path == "" || d.nagiosFiles.lock == path {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(path, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644); err != nil {
		return err
	}
	d.nagiosFiles.lock = path
	return nil
}

func (d *Daemon) serveQuerySocketLocked(path string) {
	n := &d.nagiosFiles
	if path == "" || n.socket != nil || d.opts.QuerySocketServed {
		return
	}
	ctx, stop := context.WithCancel(d.modCtx)
	done := make(chan struct{})
	n.socket, n.socketDone = stop, done
	go func() {
		defer close(done)
		err := NewQueryHandler(d, d.opts.Workers).ListenAndServe(ctx, path)
		if err == nil || ctx.Err() != nil {
			return
		}
		// Whoever stops the socket holds the lock while waiting for this goroutine to end.
		go func() {
			n.mu.Lock()
			defer n.mu.Unlock()
			if n.socketDone == done {
				stop()
				n.socket, n.socketDone = nil, nil
				d.nagiosFileFailedLocked(path, err)
			}
		}()
	}()
}

func (d *Daemon) stopNagiosFilesLocked() {
	n := &d.nagiosFiles
	for _, name := range n.modules {
		d.removeModule(name)
	}
	n.modules, n.retryAt = nil, time.Time{}
	if n.socket != nil {
		n.socket()
		<-n.socketDone
		n.socket, n.socketDone = nil, nil
	}
	if n.lock != "" {
		if err := os.Remove(n.lock); err != nil && !errors.Is(err, os.ErrNotExist) {
			d.logger.Warn("cannot remove the lock file", "path", n.lock, "err", fmt.Errorf("remove: %w", err))
		}
		n.lock = ""
	}
}

// closeNagiosFiles is for the end of the program: CloseModules takes care of the modules.
func (d *Daemon) closeNagiosFiles() {
	d.nagiosFiles.mu.Lock()
	defer d.nagiosFiles.mu.Unlock()
	d.nagiosFiles.wanted, d.nagiosFiles.modules = nil, nil
	d.stopNagiosFilesLocked()
}
