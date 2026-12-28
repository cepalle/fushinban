// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build windows

package plugins

import (
	"syscall"
	"testing"
	"unsafe"
)

const (
	processQueryLimitedInformation = 0x1000
	stillActive                    = 259
)

func isProcessAlive(pid int) bool {
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return false
	}
	defer func() { _ = syscall.CloseHandle(h) }()
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == stillActive
}

func TestWindowsJobObject_StructSizeAndCreation(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) == 8 {
		if sz := unsafe.Sizeof(winJobObjectExtendedLimitInformation{}); sz != 144 {
			t.Fatalf("64-bit JOBOBJECT_EXTENDED_LIMIT_INFORMATION size = %d, want 144", sz)
		}
	}
	job, err := createKillOnCloseJob()
	if err != nil {
		t.Fatalf("createKillOnCloseJob failed: %v", err)
	}
	if err := syscall.CloseHandle(job); err != nil {
		t.Fatalf("CloseHandle(job) failed: %v", err)
	}
}
