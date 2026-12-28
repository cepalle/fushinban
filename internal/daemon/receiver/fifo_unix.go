//go:build unix

// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"os"
	"syscall"
)

// openFIFOForRead opens a POSIX FIFO non-blockingly so open(2) never hangs
// waiting for a writer and Go's runtime netpoller supports SetReadDeadline and
// Close cancellation on ctx.Done().
func openFIFOForRead(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
