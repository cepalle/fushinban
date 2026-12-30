// SPDX-License-Identifier: AGPL-3.0-or-later

package perfdata

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/textenc"
)

var errUndetermined = errors.New("undetermined perfdata value")

// UndefinedMetric records a Nagios perfdata entry whose value was explicitly
// reported as undetermined ("U"), preserving its label and optional thresholds.
type UndefinedMetric struct {
	Label   string   `json:"label"`
	Warn    *float64 `json:"warn,omitempty"`
	Crit    *float64 `json:"crit,omitempty"`
	Min     *float64 `json:"min,omitempty"`
	Max     *float64 `json:"max,omitempty"`
	WarnRaw string   `json:"warn_raw,omitempty"`
	CritRaw string   `json:"crit_raw,omitempty"`
}

// ParseResult captures concrete parsed metrics alongside explicitly undetermined
// ("U") perfdata entries without altering domain.PerfMetric.
type ParseResult struct {
	Metrics   []domain.PerfMetric `json:"metrics,omitempty"`
	Undefined []UndefinedMetric   `json:"undefined,omitempty"`
}

// SplitOutput splits Nagios/Shinken plugin stdout into single-line output,
// long multiline output, raw perfdata string, and parsed metrics.
func SplitOutput(stdout string) (output, longOutput, perfRaw string, metrics []domain.PerfMetric) {
	stdout = textenc.SanitizeUTF8(stdout)
	if stdout == "" {
		return "", "", "", nil
	}

	// Fast path for single-line plugin output (vast majority of checks: 0 intermediate slices).
	trimmedEnd := strings.TrimRight(stdout, "\r\n")
	if strings.IndexByte(trimmedEnd, '\n') < 0 {
		if idx := strings.IndexByte(trimmedEnd, '|'); idx >= 0 {
			output = strings.TrimSpace(trimmedEnd[:idx])
			perfRaw = strings.TrimSpace(trimmedEnd[idx+1:])
			if len(stdout) > 1024 {
				if output != "" && len(stdout) > len(output)+64 {
					output = strings.Clone(output)
				}
				if perfRaw != "" && len(stdout) > len(perfRaw)+64 {
					perfRaw = strings.Clone(perfRaw)
				}
			}
			if perfRaw != "" {
				if parsed, err := Parse(perfRaw); err == nil || len(parsed) > 0 {
					metrics = parsed
				}
			}
			return output, "", perfRaw, metrics
		}
		output = strings.TrimSpace(trimmedEnd)
		if len(stdout) > 1024 && output != "" && len(stdout) > len(output)+64 {
			output = strings.Clone(output)
		}
		return output, "", "", nil
	}

	first, rest, _ := strings.Cut(trimmedEnd, "\n")
	var perfParts []string
	if idx := strings.IndexByte(first, '|'); idx >= 0 {
		output = strings.TrimSpace(first[:idx])
		if p := strings.TrimSpace(first[idx+1:]); p != "" {
			perfParts = append(perfParts, p)
		}
	} else {
		output = strings.TrimSpace(first)
	}

	var longLines []string
	inPerf := false
	for rest != "" {
		var line string
		line, rest, _ = strings.Cut(rest, "\n")
		if inPerf {
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				perfParts = append(perfParts, trimmed)
			}
			continue
		}
		if idx := strings.IndexByte(line, '|'); idx >= 0 {
			if before := strings.TrimSpace(line[:idx]); before != "" {
				longLines = append(longLines, before)
			}
			if p := strings.TrimSpace(line[idx+1:]); p != "" {
				perfParts = append(perfParts, p)
			}
			inPerf = true
			continue
		}
		longLines = append(longLines, line)
	}

	// Detach substrings from large multiline stdout buffers so short outputs,
	// single-line longOutput, and parsed PerfMetric fields cannot pin up to 1 MiB.
	detach := len(stdout) > len(output)+64
	if detach && output != "" {
		output = strings.Clone(output)
	}
	if len(longLines) == 1 {
		longOutput = strings.TrimSpace(longLines[0])
		if longOutput != "" && (detach || len(stdout) > len(longOutput)+64) {
			longOutput = strings.Clone(longOutput)
		}
	} else if len(longLines) > 1 {
		longOutput = strings.TrimSpace(strings.Join(longLines, "\n"))
	}
	if len(perfParts) == 1 {
		perfRaw = perfParts[0]
		if perfRaw != "" && (detach || len(stdout) > len(perfRaw)+64) {
			perfRaw = strings.Clone(perfRaw)
		}
	} else if len(perfParts) > 1 {
		perfRaw = strings.TrimSpace(strings.Join(perfParts, " "))
	}
	if perfRaw != "" {
		if parsed, err := Parse(perfRaw); err == nil || len(parsed) > 0 {
			metrics = parsed
		}
	}
	return output, longOutput, perfRaw, metrics
}

// Parse parses a Nagios Plugin Development Guidelines perfdata string.
// Example: "'load 1m'=0.42;2.0;5.0;0; time=14.2ms;500;1000;0;"
// Entries with undetermined value "U" are omitted from the returned slice; use
// ParseAll when callers need to inspect them explicitly.
func Parse(raw string) ([]domain.PerfMetric, error) {
	metrics, err := parse(raw, nil)
	return metrics, err
}

// ParseAll parses a Nagios Plugin Development Guidelines perfdata string while
// preserving explicitly undetermined ("U") entries in ParseResult.Undefined.
func ParseAll(raw string) (ParseResult, error) {
	var undef []UndefinedMetric
	metrics, err := parse(raw, &undef)
	return ParseResult{
		Metrics:   metrics,
		Undefined: undef,
	}, err
}

func parse(raw string, undefOut *[]UndefinedMetric) ([]domain.PerfMetric, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}

	estMetrics := min(strings.Count(raw, "="), 64)
	if estMetrics <= 0 {
		estMetrics = 1
	}
	out := make([]domain.PerfMetric, 0, estMetrics)
	// Lazily allocate contiguous float64 arena only when thresholds/bounds are present.
	var floatArena []float64
	if strings.IndexByte(raw, ';') >= 0 {
		floatArena = make([]float64, 0, estMetrics*4)
	}

	i := 0
	n := len(raw)
	var firstErr error
	recordErr := func(err error) {
		if firstErr == nil {
			firstErr = err
		}
	}

	for i < n {
		for i < n && (raw[i] == ' ' || raw[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}

		// Parse label (optionally single- or double-quoted for spaces/Windows paths).
		var label string
		if raw[i] == '\'' || raw[i] == '"' {
			quote := raw[i]
			i++
			start := i
			hasEscaped := false
			closed := false
			for i < n {
				if raw[i] == quote {
					if i+1 < n && raw[i+1] == quote {
						hasEscaped = true
						i += 2
						continue
					}
					closed = true
					i++
					break
				}
				i++
			}
			if !closed {
				recordErr(fmt.Errorf("unterminated quote in perfdata label at offset %d", start))
				break
			}
			inner := raw[start : i-1]
			if !hasEscaped {
				label = inner
			} else {
				var b strings.Builder
				b.Grow(len(inner))
				for j := 0; j < len(inner); j++ {
					b.WriteByte(inner[j])
					if inner[j] == quote && j+1 < len(inner) && inner[j+1] == quote {
						j++
					}
				}
				label = b.String()
			}
		} else {
			start := i
			for i < n && raw[i] != '=' && raw[i] != ' ' && raw[i] != '\t' {
				i++
			}
			label = raw[start:i]
		}

		if i >= n || raw[i] != '=' {
			recordErr(fmt.Errorf("expected '=' after label %q", label))
			for i < n && raw[i] != ' ' && raw[i] != '\t' {
				i++
			}
			continue
		}
		i++ // skip '='

		startVal := i
		for i < n && raw[i] != ' ' && raw[i] != '\t' {
			i++
		}
		body := raw[startVal:i]
		metric, undef, err := parseMetricBody(label, body, &floatArena, undefOut != nil)
		if err != nil {
			if errors.Is(err, errUndetermined) {
				if undefOut != nil {
					*undefOut = append(*undefOut, undef)
				}
			} else {
				recordErr(err)
			}
			continue
		}
		out = append(out, metric)
	}
	return out, firstErr
}

func parseMetricBody(label, body string, floatArena *[]float64, wantUndef bool) (domain.PerfMetric, UndefinedMetric, error) {
	allocFloat := func(v float64) *float64 {
		*floatArena = append(*floatArena, v)
		return &(*floatArena)[len(*floatArena)-1]
	}
	// Cut the 5 fixed semicolon-delimited Nagios perfdata fields without allocating a []string.
	p0, rem, has1 := strings.Cut(body, ";")
	valStr, uom := splitValueAndUOM(p0)
	if valStr == "" {
		if uom == "U" {
			var um UndefinedMetric
			if wantUndef {
				um = parseUndefinedMetric(label, rem, has1, allocFloat)
			}
			return domain.PerfMetric{}, um, errUndetermined
		}
		return domain.PerfMetric{}, UndefinedMetric{}, fmt.Errorf("empty value for metric %q", label)
	}
	val, err := parseLocaleFloat(valStr)
	if err != nil {
		return domain.PerfMetric{}, UndefinedMetric{}, fmt.Errorf("invalid value %q for metric %q: %w", valStr, label, err)
	}
	m := domain.PerfMetric{
		Label: label,
		Value: val,
		UOM:   uom,
	}
	if !has1 {
		return m, UndefinedMetric{}, nil
	}
	p1, rem, has2 := strings.Cut(rem, ";")
	if p1 != "" {
		m.WarnRaw = p1
		if v, ok := parseThresholdValue(p1); ok {
			m.Warn = allocFloat(v)
		}
	}
	if !has2 {
		return m, UndefinedMetric{}, nil
	}
	p2, rem, has3 := strings.Cut(rem, ";")
	if p2 != "" {
		m.CritRaw = p2
		if v, ok := parseThresholdValue(p2); ok {
			m.Crit = allocFloat(v)
		}
	}
	if !has3 {
		return m, UndefinedMetric{}, nil
	}
	p3, rem, has4 := strings.Cut(rem, ";")
	if p3 != "" {
		if v, err := parseLocaleFloat(p3); err == nil {
			m.Min = allocFloat(v)
		}
	}
	if !has4 {
		return m, UndefinedMetric{}, nil
	}
	p4, _, _ := strings.Cut(rem, ";")
	if p4 != "" {
		if v, err := parseLocaleFloat(p4); err == nil {
			m.Max = allocFloat(v)
		}
	}
	return m, UndefinedMetric{}, nil
}

func parseUndefinedMetric(label, rem string, has1 bool, allocFloat func(float64) *float64) UndefinedMetric {
	um := UndefinedMetric{Label: label}
	if !has1 {
		return um
	}
	p1, rem, has2 := strings.Cut(rem, ";")
	if p1 != "" {
		um.WarnRaw = p1
		if v, ok := parseThresholdValue(p1); ok {
			um.Warn = allocFloat(v)
		}
	}
	if !has2 {
		return um
	}
	p2, rem, has3 := strings.Cut(rem, ";")
	if p2 != "" {
		um.CritRaw = p2
		if v, ok := parseThresholdValue(p2); ok {
			um.Crit = allocFloat(v)
		}
	}
	if !has3 {
		return um
	}
	p3, rem, has4 := strings.Cut(rem, ";")
	if p3 != "" {
		if v, err := parseLocaleFloat(p3); err == nil {
			um.Min = allocFloat(v)
		}
	}
	if !has4 {
		return um
	}
	p4, _, _ := strings.Cut(rem, ";")
	if p4 != "" {
		if v, err := parseLocaleFloat(p4); err == nil {
			um.Max = allocFloat(v)
		}
	}
	return um
}

func parseLocaleFloat(s string) (float64, error) {
	s = strings.TrimSpace(s)
	var (
		v   float64
		err error
	)
	if idx := strings.IndexByte(s, ','); idx >= 0 && strings.IndexByte(s, '.') < 0 && strings.IndexByte(s[idx+1:], ',') < 0 {
		if len(s) <= 32 {
			var buf [32]byte
			copy(buf[:], s)
			buf[idx] = '.'
			v, err = strconv.ParseFloat(string(buf[:len(s)]), 64)
		} else {
			v, err = strconv.ParseFloat(strings.Replace(s, ",", ".", 1), 64)
		}
	} else {
		v, err = strconv.ParseFloat(s, 64)
	}
	if err != nil {
		return 0, err
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("non-finite float %q", s)
	}
	return v, nil
}

func splitValueAndUOM(s string) (val, uom string) {
	s = strings.TrimSpace(s)
	idx := 0
	for idx < len(s) {
		ch := s[idx]
		if (ch >= '0' && ch <= '9') || ch == '.' || ch == '-' || ch == '+' || ch == 'e' || ch == 'E' {
			// Guard against trailing 'e' not part of exponent.
			if (ch == 'e' || ch == 'E') && (idx+1 >= len(s) || (s[idx+1] != '+' && s[idx+1] != '-' && (s[idx+1] < '0' || s[idx+1] > '9'))) {
				break
			}
			idx++
			continue
		}
		// Support French/European decimal comma between digits (e.g. "42,5ms").
		if ch == ',' && idx > 0 && idx+1 < len(s) && s[idx-1] >= '0' && s[idx-1] <= '9' && s[idx+1] >= '0' && s[idx+1] <= '9' {
			idx++
			continue
		}
		break
	}
	return s[:idx], s[idx:]
}

// parseThresholdValue extracts the representative numeric bound from a Nagios
// threshold expression such as "80", "10:20", "~:10", or "@10:20" with zero allocs.
func parseThresholdValue(raw string) (float64, bool) {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "@")
	if lo, hi, hasColon := strings.Cut(s, ":"); hasColon {
		if hi != "" {
			if v, err := parseLocaleFloat(hi); err == nil {
				return v, true
			}
		}
		if lo != "" && lo != "~" {
			if v, err := parseLocaleFloat(lo); err == nil {
				return v, true
			}
		}
		return 0, false
	}
	if v, err := parseLocaleFloat(s); err == nil {
		return v, true
	}
	return 0, false
}

// CheckRange evaluates value against a Nagios Plugin Development Guidelines
// threshold range specification:
//   - "10"     -> alert if value < 0 or value > 10
//   - "10:"    -> alert if value < 10
//   - "~:10"   -> alert if value > 10
//   - "10:20"  -> alert if value < 10 or value > 20
//   - "@10:20" -> alert if value >= 10 and value <= 20
func CheckRange(spec string, value float64) (alert bool, err error) {
	if math.IsNaN(value) {
		return false, fmt.Errorf("non-finite value %v", value)
	}
	r, err := parseRange(spec, true)
	if err != nil {
		return false, err
	}
	return r.Alerts(value), nil
}
