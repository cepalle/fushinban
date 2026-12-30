// SPDX-License-Identifier: AGPL-3.0-or-later

package nagfmt

import (
	"bytes"
	"strconv"
	"time"
)

// layout is what differs between the files made of "kind {" blocks.
type layout struct {
	indent, separator, end string
	// skipEmpty leaves out the fields that have no value.
	skipEmpty bool
}

var (
	statusLayout    = layout{indent: "\t", separator: "=", end: "\t}\n\n"}
	retentionLayout = layout{separator: "=", end: "}\n\n"}
	objectsLayout   = layout{indent: "\t", separator: "\t", end: "\t}\n\n", skipEmpty: true}
)

// blocks writes a file made of blocks.
type blocks struct {
	layout
	buf bytes.Buffer
}

func (b *blocks) open(kind string) { b.buf.WriteString(kind + " {\n") }
func (b *blocks) close()           { b.buf.WriteString(b.end) }

// raw writes a field whose value is known to hold on one line.
func (b *blocks) raw(key, v string) {
	if v == "" && b.skipEmpty {
		return
	}
	b.buf.WriteString(b.indent)
	b.buf.WriteString(key)
	b.buf.WriteString(b.separator)
	b.buf.WriteString(v)
	b.buf.WriteByte('\n')
}

func (b *blocks) text(key, v string) { b.raw(key, oneLine(v)) }

func (b *blocks) flag(key string, on bool) {
	if on {
		b.raw(key, "1")
	} else {
		b.raw(key, "0")
	}
}

func (b *blocks) decimal(key string, v float64, digits int) {
	b.raw(key, strconv.FormatFloat(v, 'f', digits, 64))
}

// at writes a time, 0 standing for never.
func (b *blocks) at(key string, t *time.Time) {
	if t == nil || t.IsZero() {
		b.raw(key, "0")
		return
	}
	num(b, key, t.Unix())
}

func num[T ~int | ~int64 | ~uint64](b *blocks, key string, v T) {
	if v < 0 {
		b.raw(key, strconv.FormatInt(int64(v), 10))
		return
	}
	b.raw(key, strconv.FormatUint(uint64(v), 10))
}
