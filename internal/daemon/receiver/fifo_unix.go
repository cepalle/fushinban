//go:build unix

// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"os"
	"syscall"
)

// makeFIFO creates the command file as Nagios does. Its owner and its group may write to it.
func makeFIFO(path string) error {
	const mode = 0o660
	if err := syscall.Mkfifo(path, mode); err != nil {
		return &os.PathError{Op: "mkfifo", Path: path, Err: err}
	}
	return os.Chmod(path, mode) //nolint:gosec // whatever the umask is, the group may send commands
}

// openFIFOForRead opens a POSIX FIFO with O_RDWR|O_NONBLOCK so open(2) never
// blocks waiting for a writer and EOF is not spuriously raised each time a
// short-lived writer closes its write end.
func openFIFOForRead(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0)
}
