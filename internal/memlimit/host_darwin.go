// SPDX-License-Identifier: AGPL-3.0-or-later

package memlimit

import (
	"encoding/binary"
	"syscall"
)

func detectHostMemory() int64 {
	s, err := syscall.Sysctl("hw.memsize")
	if err != nil {
		return 0
	}
	// The value is a number of 8 bytes, whose last one is lost when it is null, as in a string.
	var raw [8]byte
	copy(raw[:], s)
	return int64(binary.LittleEndian.Uint64(raw[:]))
}
