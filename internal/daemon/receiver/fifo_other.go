//go:build !unix

// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import "os"

func openFIFOForRead(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY, 0)
}
