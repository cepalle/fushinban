// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build windows

package scheduler

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

var (
	modKernel32      = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = modKernel32.NewProc("LockFileEx")
	procUnlockFileEx = modKernel32.NewProc("UnlockFileEx")
)

const (
	winLockfileFailImmediately = 0x00000001
	winLockfileExclusiveLock   = 0x00000002
)

func lockFileExclusiveNonBlocking(f *os.File) error {
	var ov syscall.Overlapped
	r1, _, err := procLockFileEx.Call(
		f.Fd(),
		uintptr(winLockfileExclusiveLock|winLockfileFailImmediately),
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&ov)), // #nosec G103 -- required by Windows LockFileEx Win32 API
	)
	if r1 == 0 {
		return fmt.Errorf("file locked by another scheduler process: %w", err)
	}
	return nil
}

func unlockFile(f *os.File) {
	if f == nil {
		return
	}
	var ov syscall.Overlapped
	_, _, _ = procUnlockFileEx.Call( //nolint:errcheck // best-effort unlock immediately prior to Close
		f.Fd(),
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&ov)), // #nosec G103 -- required by Windows UnlockFileEx Win32 API
	)
}
