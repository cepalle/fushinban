// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"fmt"
	"math"
	"sort"
	"strconv"
)

func writePythonLiteral(lb *limitedBuffer, v any) error {
	switch x := v.(type) {
	case nil:
		_, err := lb.WriteString("None")
		return err
	case bool:
		if x {
			_, err := lb.WriteString("True")
			return err
		}
		_, err := lb.WriteString("False")
		return err
	case int:
		_, err := lb.WriteString(strconv.Itoa(x))
		return err
	case int64:
		_, err := lb.WriteString(strconv.FormatInt(x, 10))
		return err
	case uint64:
		_, err := lb.WriteString(strconv.FormatUint(x, 10))
		return err
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			_, err := lb.WriteString("None")
			return err
		}
		_, err := lb.WriteString(strconv.FormatFloat(x, 'g', -1, 64))
		return err
	case float32:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			_, err := lb.WriteString("None")
			return err
		}
		_, err := lb.WriteString(strconv.FormatFloat(f, 'g', -1, 32))
		return err
	case string:
		return writePythonString(lb, x)
	case []string:
		if err := lb.WriteByte('['); err != nil {
			return err
		}
		for i, item := range x {
			if i > 0 {
				if _, err := lb.WriteString(", "); err != nil {
					return err
				}
			}
			if err := writePythonString(lb, item); err != nil {
				return err
			}
		}
		return lb.WriteByte(']')
	case []int:
		if err := lb.WriteByte('['); err != nil {
			return err
		}
		for i, item := range x {
			if i > 0 {
				if _, err := lb.WriteString(", "); err != nil {
					return err
				}
			}
			if _, err := lb.WriteString(strconv.Itoa(item)); err != nil {
				return err
			}
		}
		return lb.WriteByte(']')
	case []any:
		if err := lb.WriteByte('['); err != nil {
			return err
		}
		for i, item := range x {
			if i > 0 {
				if _, err := lb.WriteString(", "); err != nil {
					return err
				}
			}
			if err := writePythonLiteral(lb, item); err != nil {
				return err
			}
		}
		return lb.WriteByte(']')
	case map[string]string:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if err := lb.WriteByte('{'); err != nil {
			return err
		}
		for i, k := range keys {
			if i > 0 {
				if _, err := lb.WriteString(", "); err != nil {
					return err
				}
			}
			if err := writePythonString(lb, k); err != nil {
				return err
			}
			if _, err := lb.WriteString(": "); err != nil {
				return err
			}
			if err := writePythonString(lb, x[k]); err != nil {
				return err
			}
		}
		return lb.WriteByte('}')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if err := lb.WriteByte('{'); err != nil {
			return err
		}
		for i, k := range keys {
			if i > 0 {
				if _, err := lb.WriteString(", "); err != nil {
					return err
				}
			}
			if err := writePythonString(lb, k); err != nil {
				return err
			}
			if _, err := lb.WriteString(": "); err != nil {
				return err
			}
			if err := writePythonLiteral(lb, x[k]); err != nil {
				return err
			}
		}
		return lb.WriteByte('}')
	default:
		return writePythonString(lb, fmt.Sprint(v))
	}
}

func writePythonString(lb *limitedBuffer, s string) error {
	if err := lb.WriteByte('\''); err != nil {
		return err
	}
	for _, r := range s {
		var err error
		switch r {
		case '\\':
			_, err = lb.WriteString(`\\`)
		case '\'':
			_, err = lb.WriteString(`\'`)
		case '\n':
			_, err = lb.WriteString(`\n`)
		case '\r':
			_, err = lb.WriteString(`\r`)
		case '\t':
			_, err = lb.WriteString(`\t`)
		default:
			if r >= 0 && r < 0x20 {
				_, err = fmt.Fprintf(lb, `\x%02x`, r)
			} else {
				_, err = lb.WriteString(string(r))
			}
		}
		if err != nil {
			return err
		}
	}
	return lb.WriteByte('\'')
}
