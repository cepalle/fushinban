// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package memlimit

import "os"

func detectCgroupLimit() (int64, string) {
	return detectFromFS(os.DirFS("/"))
}

func detectHostMemory() int64 {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	return parseMemTotal(string(data))
}
