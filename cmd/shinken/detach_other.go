// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !unix

package main

import (
	"errors"
	"os"
)

func startDetached([]string, *os.File) (int, error) {
	return 0, errors.New("--daemon is not available on this system: run the program as a service")
}
