// SPDX-License-Identifier: AGPL-3.0-or-later

// Package nagfmt writes what the tools made for Nagios read: status.dat, retention.dat,
// objects.cache and the lines of nagios.log. It turns values into text and does nothing else.
package nagfmt

import (
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
)

// oneLine keeps a value on its line.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '\r', '\n', 0:
			return ' '
		}
		return r
	}, s)
}

// field keeps a value within its ";"-separated field.
func field(s string) string {
	return strings.ReplaceAll(oneLine(s), ";", ":")
}

var newlineEscaper = strings.NewReplacer("\x00", "", "\r\n", `\n`, "\r", `\n`, "\n", `\n`)

// escaped keeps a long output on its line, its line breaks written "\n" as Nagios does.
func escaped(s string) string { return newlineEscaper.Replace(s) }

func isService(objType domain.ObjectType, desc string) bool {
	return objType == domain.ObjectService || desc != ""
}
