// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package runtimemetrics

import "os"

func readProcessRSSBytes() (int64, bool) {
	data, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0, false
	}
	return parseStatmRSS(data, os.Getpagesize())
}
