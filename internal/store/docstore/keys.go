// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore

import (
	"crypto/sha256"
	"encoding/binary"
	"math"
	"strings"
	"time"
)

const (
	hashSize = 16
	// maxPlainKey leaves room below the 255 bytes that a key may have.
	maxPlainKey = 200
)

// be64 writes a number so that keys sort like numbers.
func be64(v uint64) string {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], v)
	return string(b[:])
}

func readBE64(s string) uint64 { return binary.BigEndian.Uint64([]byte(s)) }

var (
	minKeyTime = time.Unix(0, math.MinInt64)
	maxKeyTime = time.Unix(0, math.MaxInt64)
)

// timeKey writes a time so that keys sort in order of time.
func timeKey(t time.Time) string {
	nanos := t.UnixNano()
	if t.Before(minKeyTime) {
		nanos = math.MinInt64
	} else if t.After(maxKeyTime) {
		nanos = math.MaxInt64
	}
	return be64(uint64(nanos) ^ 1<<63) //nolint:gosec // moves the negative numbers before the others
}

func readTimeKey(s string) time.Time {
	return time.Unix(0, int64(readBE64(s)^1<<63)).UTC() //nolint:gosec // the reverse of timeKey
}

// hourKey is the group of what happened during one hour.
func hourKey(t time.Time) string { return timeKey(t.UTC().Truncate(time.Hour)) }

// hashKey sums up names of any length in hashSize bytes.
func hashKey(parts ...string) string {
	h := sha256.New()
	var size [8]byte
	for _, p := range parts {
		binary.BigEndian.PutUint64(size[:], uint64(len(p)))
		h.Write(size[:])
		h.Write([]byte(p))
	}
	return string(h.Sum(nil)[:hashSize])
}

// nameKey is the key of the document of an object. Names that are too long are cut, and a hash tells
// them apart.
func nameKey(parts ...string) string {
	key := strings.Join(parts, "\x00")
	if len(key) <= maxPlainKey {
		return key
	}
	return key[:maxPlainKey] + "\x00" + hashKey(key)
}
