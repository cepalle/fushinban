// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
)

// includedSuffix marks the commands brought in by PROCESS_FILE.
const includedSuffix = ".included"

var errNestedProcessFile = errors.New("PROCESS_FILE is not allowed in a file it brought in")

// includeCommandFile carries out PROCESS_FILE by adding the commands of the named file to those
// waiting to be processed, where they get the same retries as any other. Only regular files next
// to the command file are read: whoever writes there can already send any command.
func (d *Daemon) includeCommandFile(cmd domain.ExternalCommand) error {
	commandFile, err := filepath.Abs(d.opts.CommandFile)
	if err != nil {
		return err
	}
	dir := filepath.Dir(commandFile)
	name := filepath.FromSlash(cmd.FilePath)
	if filepath.IsAbs(name) {
		if name, err = filepath.Rel(dir, name); err != nil {
			return fmt.Errorf("PROCESS_FILE: %s is not in %s", cmd.FilePath, dir)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("PROCESS_FILE: %w", err)
	}
	defer func() { _ = root.Close() }()

	info, err := root.Stat(name)
	if err != nil {
		return fmt.Errorf("PROCESS_FILE: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("PROCESS_FILE: %s is not a regular file", cmd.FilePath)
	}
	if info.Size() > maxRawCommandBytes {
		return fmt.Errorf("PROCESS_FILE: %s exceeds %d bytes", cmd.FilePath, maxRawCommandBytes)
	}
	f, err := root.Open(name)
	if err != nil {
		return fmt.Errorf("PROCESS_FILE: %w", err)
	}
	content, err := io.ReadAll(io.LimitReader(f, maxRawCommandBytes))
	if err = errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("PROCESS_FILE: %w", err)
	}
	target := d.queuedProcessingPath(commandFile) + includedSuffix
	if err := atomicWriteFile(target, content, 0o600); err != nil {
		return fmt.Errorf("PROCESS_FILE: %w", err)
	}
	if cmd.Forced {
		if err := root.Remove(name); err != nil {
			return errors.Join(fmt.Errorf("PROCESS_FILE: %w", err), os.Remove(target))
		}
	}
	return nil
}

func bringsInOtherFiles(procPath string) bool { return !strings.HasSuffix(procPath, includedSuffix) }
