// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package memlimit

import "os"

func detectCgroupLimit() (int64, string) {
	return detectFromFS(os.DirFS("/"))
}
