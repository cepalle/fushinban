// SPDX-License-Identifier: AGPL-3.0-or-later

package memlimit

import (
	"syscall"
	"unsafe"
)

var globalMemoryStatusEx = syscall.NewLazyDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")

func detectHostMemory() int64 {
	var status struct { // MEMORYSTATUSEX
		length, load     uint32
		totalPhys, avail uint64
		others           [5]uint64
	}
	status.length = uint32(unsafe.Sizeof(status))
	if ok, _, _ := globalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&status))); ok == 0 { //nolint:errcheck,gosec // documented call: a null result is the failure
		return 0
	}
	return int64(status.totalPhys)
}
