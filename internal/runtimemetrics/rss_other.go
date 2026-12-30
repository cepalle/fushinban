// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux

package runtimemetrics

func readProcessRSSBytes() (int64, bool) {
	return 0, false
}
