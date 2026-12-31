//go:build !unix

// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"errors"
	"os"
)

// makeFIFO fails: programs write the commands to a regular file.
func makeFIFO(string) error { return errors.ErrUnsupported }

func openFIFOForRead(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY, 0)
}
