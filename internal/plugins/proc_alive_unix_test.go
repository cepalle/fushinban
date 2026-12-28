// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !windows

package plugins

import "syscall"

func isProcessAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}
