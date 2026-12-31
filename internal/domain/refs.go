// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import (
	"hash/fnv"
	"strconv"
	"strings"
)

// NumericRef returns the number that stands for an ID wherever Nagios only knows numbers: its
// files, and the commands that designate a comment or a downtime. Hashed references use 52 bits
// so they stay exact in IEEE-754 doubles (JavaScript JSON.parse) as well as 64-bit integers.
func NumericRef(id string) int64 {
	if n, err := strconv.ParseInt(id, 10, 64); err == nil && n > 0 {
		return n
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(id)) //nolint:errcheck // hash.Hash never fails
	return max(int64(h.Sum64()>>12), 1)
}

// Designates reports whether ref is the given ID or the number that stands for it.
func Designates(ref, id string, number int64) bool {
	ref = strings.TrimSpace(ref)
	return ref != "" && (ref == id || ref == strconv.FormatInt(number, 10))
}

// Number returns the number of the comment.
func (c *Comment) Number() int64 { return NumericRef(c.ID) }

// Number returns the number of the downtime.
func (d *Downtime) Number() int64 {
	if d.TriggerID > 0 {
		return d.TriggerID
	}
	return NumericRef(d.ID)
}

// Number returns the number of the downtime.
func (d *ContactDowntime) Number() int64 { return NumericRef(d.ID) }
