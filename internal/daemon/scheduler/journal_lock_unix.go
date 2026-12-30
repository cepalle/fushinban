// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !windows

package scheduler

import (
	"fmt"
	"os"
	"syscall"
)

func lockFileExclusiveNonBlocking(f *os.File) error {
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("file locked by another scheduler process: %w", err)
	}
	return nil
}

func unlockFile(f *os.File) {
	if f != nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) //nolint:errcheck // best-effort unlock immediately prior to Close
	}
}
