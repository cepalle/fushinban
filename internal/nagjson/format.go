// SPDX-License-Identifier: AGPL-3.0-or-later

// Package nagjson renders hosts, services, the configuration and the history as statusjson.cgi,
// objectjson.cgi and archivejson.cgi of Nagios Core 4 do: the same names, codes and units. What
// Nagios tells and this program does not know is left out rather than invented.
package nagjson

import (
	"fmt"
	"strings"
	"time"
)

// Object is a JSON object.
type Object = map[string]any

// Format is what the formatoptions parameter asks for. By default states and options are numbers.
type Format struct {
	Enumerate bool // name the states instead
	Bitmask   bool // list the names of the options instead
	Duration  bool // write durations as "0d 0h 0m 0s" instead of seconds

	Whitespace bool // indent the answer
}

// ParseFormat reads the formatoptions parameter.
func ParseFormat(options string) (Format, error) {
	var f Format
	for option := range strings.FieldsSeq(options) {
		switch option {
		case "enumerate":
			f.Enumerate = true
		case "bitmask":
			f.Bitmask = true
		case "duration":
			f.Duration = true
		case "whitespace":
			f.Whitespace = true
		default:
			return Format{}, fmt.Errorf("the formatoptions option value '%s' is invalid", option)
		}
	}
	return f, nil
}

// names gives the values of an enumeration, or of the bits of a mask, their names.
type names []struct {
	name  string
	value int
}

func (n names) value(name string) (int, bool) {
	for _, entry := range n {
		if entry.name == name {
			return entry.value, true
		}
	}
	return 0, false
}

func (f Format) enum(value int, of names) any {
	if !f.Enumerate {
		return value
	}
	for _, entry := range of {
		if entry.value == value {
			return entry.name
		}
	}
	return fmt.Sprintf("Unknown value %d", value)
}

func (f Format) mask(bits int, of names) any {
	if !f.Bitmask {
		return bits
	}
	set := []string{}
	for _, entry := range of {
		if bits&entry.value != 0 {
			set = append(set, entry.name)
		}
	}
	return set
}

func (f Format) duration(seconds float64) any {
	s := int64(seconds)
	if !f.Duration {
		return s
	}
	return fmt.Sprintf("%dd %dh %dm %ds", s/86400, s%86400/3600, s%3600/60, s%60)
}

// Time returns a time as the CGIs write it: in milliseconds, 0 when there is none.
func Time(t *time.Time) int64 {
	if t == nil || t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

// list returns a JSON array even when there is nothing to put in it.
func list[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}
