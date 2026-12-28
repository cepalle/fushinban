// SPDX-License-Identifier: AGPL-3.0-or-later

package perfdata

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/textenc"
)

// SplitOutput splits Nagios/Shinken plugin stdout into single-line output,
// long multiline output, raw perfdata string, and parsed metrics.
func SplitOutput(stdout string) (output, longOutput, perfRaw string, metrics []domain.PerfMetric) {
	stdout = textenc.SanitizeUTF8(stdout)
	stdout = strings.ReplaceAll(stdout, "\r\n", "\n")
	stdout = strings.ReplaceAll(stdout, "\r", "\n")
	lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	if len(lines) == 0 {
		return "", "", "", nil
	}

	var perfParts []string
	first := lines[0]
	if idx := strings.IndexByte(first, '|'); idx >= 0 {
		output = strings.TrimSpace(first[:idx])
		if rest := strings.TrimSpace(first[idx+1:]); rest != "" {
			perfParts = append(perfParts, rest)
		}
	} else {
		output = strings.TrimSpace(first)
	}

	var longLines []string
	inPerf := false
	for _, line := range lines[1:] {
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
			if rest := strings.TrimSpace(line[idx+1:]); rest != "" {
				perfParts = append(perfParts, rest)
			}
			inPerf = true
			continue
		}
		longLines = append(longLines, line)
	}

	longOutput = strings.TrimSpace(strings.Join(longLines, "\n"))
	perfRaw = strings.TrimSpace(strings.Join(perfParts, " "))
	if perfRaw != "" {
		metrics, _ = Parse(perfRaw)
	}
	return output, longOutput, perfRaw, metrics
}

// Parse parses a Nagios Plugin Development Guidelines perfdata string.
// Example: "'load 1m'=0.42;2.0;5.0;0; time=14.2ms;500;1000;0;"
func Parse(raw string) ([]domain.PerfMetric, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}

	var out []domain.PerfMetric
	i := 0
	n := len(raw)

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
			var b strings.Builder
			closed := false
			for i < n {
				if raw[i] == quote {
					if i+1 < n && raw[i+1] == quote {
						b.WriteByte(quote)
						i += 2
						continue
					}
					closed = true
					i++
					break
				}
				b.WriteByte(raw[i])
				i++
			}
			if !closed {
				return out, fmt.Errorf("unterminated quote in perfdata label at offset %d", start)
			}
			label = b.String()
		} else {
			start := i
			for i < n && raw[i] != '=' && raw[i] != ' ' && raw[i] != '\t' {
				i++
			}
			label = raw[start:i]
		}

		if i >= n || raw[i] != '=' {
			return out, fmt.Errorf("expected '=' after label %q", label)
		}
		i++ // skip '='

		startVal := i
		for i < n && raw[i] != ' ' && raw[i] != '\t' {
			i++
		}
		body := raw[startVal:i]
		metric, err := parseMetricBody(label, body)
		if err != nil {
			return out, err
		}
		out = append(out, metric)
	}
	return out, nil
}

func parseMetricBody(label, body string) (domain.PerfMetric, error) {
	parts := strings.Split(body, ";")
	valStr, uom := splitValueAndUOM(parts[0])
	if valStr == "" {
		return domain.PerfMetric{}, fmt.Errorf("empty value for metric %q", label)
	}
	val, err := parseLocaleFloat(valStr)
	if err != nil {
		return domain.PerfMetric{}, fmt.Errorf("invalid value %q for metric %q: %w", valStr, label, err)
	}
	m := domain.PerfMetric{
		Label: label,
		Value: val,
		UOM:   uom,
	}
	if len(parts) > 1 && parts[1] != "" {
		m.WarnRaw = parts[1]
		m.Warn = parseThresholdNumber(parts[1])
	}
	if len(parts) > 2 && parts[2] != "" {
		m.CritRaw = parts[2]
		m.Crit = parseThresholdNumber(parts[2])
	}
	if len(parts) > 3 && parts[3] != "" {
		if v, err := parseLocaleFloat(parts[3]); err == nil {
			m.Min = &v
		}
	}
	if len(parts) > 4 && parts[4] != "" {
		if v, err := parseLocaleFloat(parts[4]); err == nil {
			m.Max = &v
		}
	}
	return m, nil
}

func parseLocaleFloat(s string) (float64, error) {
	s = strings.TrimSpace(s)
	if v, err := strconv.ParseFloat(s, 64); err == nil {
		return v, nil
	}
	if strings.Count(s, ",") == 1 && !strings.Contains(s, ".") {
		return strconv.ParseFloat(strings.Replace(s, ",", ".", 1), 64)
	}
	return strconv.ParseFloat(s, 64)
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

// parseThresholdNumber extracts the representative numeric bound from a Nagios
// threshold expression such as "80", "10:20", "~:10", or "@10:20".
func parseThresholdNumber(raw string) *float64 {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "@")
	if v, err := parseLocaleFloat(s); err == nil {
		return &v
	}
	if strings.Contains(s, ":") {
		halves := strings.SplitN(s, ":", 2)
		if halves[1] != "" {
			if v, err := parseLocaleFloat(halves[1]); err == nil {
				return &v
			}
		}
		if halves[0] != "" && halves[0] != "~" {
			if v, err := parseLocaleFloat(halves[0]); err == nil {
				return &v
			}
		}
	}
	return nil
}
