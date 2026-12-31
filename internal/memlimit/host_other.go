// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux && !windows && !darwin

package memlimit

func detectHostMemory() int64 {
	return 0
}
