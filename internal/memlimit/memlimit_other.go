// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux

package memlimit

func detectCgroupLimit() (int64, string) {
	return 0, ""
}
