// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"cmp"
	"context"
	"sync"

	"github.com/cepalle/shinken-go/internal/domain"
)

// watchedFiles are where other programs leave commands and results of checks, "" for none.
type watchedFiles struct {
	command      string
	checkResults string
}

// setFilesLocked takes the paths of nagios.cfg, those of the options coming first.
func (d *Daemon) setFilesLocked(files *domain.FilesInUse) {
	next := watchedFiles{command: d.opts.CommandFile, checkResults: d.opts.CheckResultPath}
	if files != nil {
		next.command = cmp.Or(next.command, files.Command)
		next.checkResults = cmp.Or(next.checkResults, files.CheckResultDir)
	}
	if next == d.files {
		return
	}
	d.files = next
	select {
	case d.filesChanged <- struct{}{}:
	default:
	}
}

func (d *Daemon) watched() watchedFiles {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.files
}

func (d *Daemon) commandFile() string { return d.watched().command }

// watchFiles reads the files, and starts again each time the configuration names others.
func (d *Daemon) watchFiles(ctx context.Context) {
	for ctx.Err() == nil {
		runCtx, stop := context.WithCancel(ctx)
		var wg sync.WaitGroup
		files := d.watched()
		if files.command != "" {
			wg.Go(func() { d.watchCommandFile(runCtx, files.command) })
		}
		if files.checkResults != "" {
			wg.Go(func() { d.watchCheckResultPath(runCtx, files.checkResults) })
		}
		select {
		case <-ctx.Done():
		case <-d.filesChanged:
		}
		stop()
		wg.Wait()
	}
}
