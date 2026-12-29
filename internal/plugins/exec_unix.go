// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !windows

package plugins

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
)

// runCommandWithTreeCleanup isolates the child in its own process group so
// cancellation/timeout sends SIGKILL to the entire process group (-pgid),
// preventing orphaned grandchild processes from leaking or holding pipes open.
func runCommandWithTreeCleanup(_ context.Context, cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
	err := cmd.Run()
	if cmd.Process != nil {
		// Kill the entire process group even after normal exit for parity with Windows KILL_ON_JOB_CLOSE.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) //nolint:errcheck // best-effort SIGKILL on process group during timeout/cleanup
	}
	return err
}
