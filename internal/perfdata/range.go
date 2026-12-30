// SPDX-License-Identifier: AGPL-3.0-or-later

package perfdata

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
)

// Range represents a Nagios Plugin Development Guidelines threshold range
// of the form [@][start:][end], where "~" denotes negative infinity and an
// omitted end after ":" denotes positive infinity.
type Range struct {
	Raw          string
	Start        float64
	End          float64
	StartStr     string
	EndStr       string
	StartInf     bool // true for "~:" (negative infinity)
	EndInf       bool // true for "10:" (positive infinity)
	Inside       bool // true when prefixed with "@"
	IsSimple     bool // true when plain numeric scalar (no "@", no ":", no "~")
	SimpleVal    float64
	startRat     *big.Rat
	endRat       *big.Rat
	startUint    uint64
	endUint      uint64
	startNeg     bool
	endNeg       bool
	hasStartUint bool
	hasEndUint   bool
}

func (r *Range) precomputeBounds() {
	if !r.StartInf && r.StartStr != "" {
		if u, err := strconv.ParseUint(r.StartStr, 10, 64); err == nil {
			r.startUint = u
			r.hasStartUint = true
		} else if strings.HasPrefix(r.StartStr, "-") {
			r.startNeg = true
		} else if rat, ok := new(big.Rat).SetString(r.StartStr); ok {
			r.startRat = rat
		}
	}
	if !r.EndInf && r.EndStr != "" {
		if u, err := strconv.ParseUint(r.EndStr, 10, 64); err == nil {
			r.endUint = u
			r.hasEndUint = true
		} else if strings.HasPrefix(r.EndStr, "-") {
			r.endNeg = true
		} else if rat, ok := new(big.Rat).SetString(r.EndStr); ok {
			r.endRat = rat
		}
	}
}

// ParseRange parses a strict Nagios threshold specification (rejecting decimal
// commas, hex/underscore float literals, and empty ":" bounds):
//   - "10"     -> scalar 10 (Nagios range 0:10; IsSimple=true so plugins can preserve legacy >= behavior)
//   - "10:"    -> alert if < 10
//   - "~:10"   -> alert if > 10
//   - "10:20"  -> alert if < 10 or > 20
//   - "@10:20" -> alert if >= 10 and <= 20
//   - floats and negative bounds (e.g. "-20:-10", "@-1.5:2.5", "~:-5")
func ParseRange(raw string) (Range, error) {
	return parseRange(raw, false)
}

func parseRange(raw string, allowComma bool) (Range, error) {
	orig := strings.TrimSpace(raw)
	if orig == "" {
		return Range{}, fmt.Errorf("empty threshold range")
	}

	s := orig
	r := Range{Raw: orig}
	if strings.HasPrefix(s, "@") {
		r.Inside = true
		s = strings.TrimSpace(s[1:])
		if s == "" {
			return Range{}, fmt.Errorf("invalid threshold range %q", orig)
		}
	}

	if !strings.Contains(s, ":") {
		if s == "~" {
			return Range{}, fmt.Errorf("invalid threshold range %q", orig)
		}
		v, err := parseRangeFloat(s, allowComma)
		if err != nil {
			return Range{}, fmt.Errorf("invalid threshold range %q: %w", orig, err)
		}
		if v < 0 {
			return Range{}, fmt.Errorf("invalid threshold range %q: start (0) > end (%g)", orig, v)
		}
		r.IsSimple = !r.Inside
		r.SimpleVal = v
		r.Start = 0
		r.StartStr = "0"
		r.End = v
		r.EndStr = s
		r.precomputeBounds()
		return r, nil
	}

	startStr, endStr, _ := strings.Cut(s, ":")
	if strings.Contains(endStr, ":") {
		return Range{}, fmt.Errorf("invalid threshold range %q: multiple colons", orig)
	}
	startStr = strings.TrimSpace(startStr)
	endStr = strings.TrimSpace(endStr)
	if startStr == "" && endStr == "" {
		return Range{}, fmt.Errorf("invalid threshold range %q: empty bounds", orig)
	}

	switch startStr {
	case "":
		r.Start = 0
		r.StartStr = "0"
	case "~":
		r.StartInf = true
		r.Start = math.Inf(-1)
	default:
		v, err := parseRangeFloat(startStr, allowComma)
		if err != nil {
			return Range{}, fmt.Errorf("invalid range start %q in %q: %w", startStr, orig, err)
		}
		r.Start = v
		r.StartStr = startStr
	}

	switch endStr {
	case "":
		r.EndInf = true
		r.End = math.Inf(1)
	default:
		v, err := parseRangeFloat(endStr, allowComma)
		if err != nil {
			return Range{}, fmt.Errorf("invalid range end %q in %q: %w", endStr, orig, err)
		}
		r.End = v
		r.EndStr = endStr
	}

	if !r.StartInf && !r.EndInf && r.Start > r.End {
		return Range{}, fmt.Errorf("invalid threshold range %q: start (%g) > end (%g)", orig, r.Start, r.End)
	}
	r.precomputeBounds()
	return r, nil
}

func parseRangeFloat(s string, allowComma bool) (float64, error) {
	if strings.ContainsAny(s, "xX_") {
		return 0, fmt.Errorf("invalid numeric value %q", s)
	}
	if allowComma {
		return parseLocaleFloat(s)
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("invalid numeric value %q", s)
	}
	return v, nil
}

// Alerts reports whether v violates the Nagios range threshold.
func (r Range) Alerts(v float64) bool {
	if math.IsNaN(v) {
		return true
	}
	outside := (!r.StartInf && v < r.Start) || (!r.EndInf && v > r.End)
	if r.Inside {
		return !outside
	}
	return outside
}

// AlertsScalarOrRange preserves legacy plain-numeric plugin behavior (v >= threshold,
// with zeroDisabled disabling plain thresholds <= 0) while applying full Nagios range
// semantics whenever "@", ":", or "~" syntax is used.
func (r Range) AlertsScalarOrRange(v float64, zeroDisabled bool) bool {
	if r.IsSimple {
		if zeroDisabled && r.SimpleVal <= 0 {
			return false
		}
		return v >= r.SimpleVal
	}
	return r.Alerts(v)
}

// AlertsUint reports whether an unsigned 64-bit integer violates the Nagios range
// without IEEE 754 float64 precision loss for values above 2^53.
func (r Range) AlertsUint(u uint64) bool {
	outside := false
	var valRat *big.Rat
	if !r.StartInf {
		if r.hasStartUint {
			if u < r.startUint {
				outside = true
			}
		} else if r.startNeg {
			// u >= 0 > negative start
		} else if r.startRat != nil {
			valRat = new(big.Rat).SetInt(new(big.Int).SetUint64(u))
			if valRat.Cmp(r.startRat) < 0 {
				outside = true
			}
		} else if float64(u) < r.Start {
			outside = true
		}
	}
	if !outside && !r.EndInf {
		if r.hasEndUint {
			if u > r.endUint {
				outside = true
			}
		} else if r.endNeg {
			// u >= 0 > negative end
			outside = true
		} else if r.endRat != nil {
			if valRat == nil {
				valRat = new(big.Rat).SetInt(new(big.Int).SetUint64(u))
			}
			if valRat.Cmp(r.endRat) > 0 {
				outside = true
			}
		} else if float64(u) > r.End {
			outside = true
		}
	}
	if r.Inside {
		return !outside
	}
	return outside
}

// FormatRangePerf renders r for plugin perfdata output, converting its bounds to the unit of the
// performance data (a scale of 1000 turns seconds into milliseconds).
func FormatRangePerf(r Range, scale float64) string {
	format := func(v float64) string {
		if scale != 1 {
			v = math.Round(v*scale*1e6) / 1e6
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	if r.IsSimple {
		return format(r.SimpleVal)
	}
	if scale == 1 {
		return r.Raw
	}
	var b strings.Builder
	if r.Inside {
		b.WriteByte('@')
	}
	if r.StartInf {
		b.WriteByte('~')
	} else {
		b.WriteString(format(r.Start))
	}
	b.WriteByte(':')
	if !r.EndInf {
		b.WriteString(format(r.End))
	}
	return b.String()
}
