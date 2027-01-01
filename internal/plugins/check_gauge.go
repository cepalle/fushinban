// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"cmp"
	"fmt"
	"strings"
)

// gauge is one measured value, compared with its thresholds.
type gauge struct {
	name    string // of the performance data
	unit    string
	value   float64
	text    string // what the person on call reads
	max     string // of the performance data
	comment string // added after the threshold
}

// gaugeReport builds the answer of a check that measures one or several values: the worst decides,
// and only the values over a threshold are named.
type gaugeReport struct {
	check, label string
	warn, crit   string
	code         int
	perf         []string
	bad          []string
	worst        []string
	fine         []string
	err          error
}

func (r *gaugeReport) add(g gauge) {
	code, wp, cp, wl, cl, err := evalNumericRanges(g.value, r.warn, r.crit)
	if err != nil {
		r.err = err
		return
	}
	limits := fmt.Sprintf(";%s;%s;0;%s", wp, cp, g.max)
	r.perf = append(r.perf, fmt.Sprintf("%s=%s%s%s", sanitizeMetricLabel(g.name), formatNumber(g.value), g.unit, strings.TrimRight(limits, ";")))
	r.note(code, g.text+thresholdNote(code, wl, cl)+g.comment)
}

// note adds an observation that no threshold applies to.
func (r *gaugeReport) note(code int, text string) {
	switch code {
	case 0:
		r.fine = append(r.fine, text)
	case 2:
		r.worst = append(r.worst, text)
	default:
		r.bad = append(r.bad, text)
	}
	if severityRank(code) > severityRank(r.code) {
		r.code = code
	}
}

func severityRank(code int) int {
	switch code {
	case 2:
		return 3
	case 1:
		return 2
	case 3:
		return 1
	default:
		return 0
	}
}

func worseSeverity(cur, next int) int {
	if severityRank(next) > severityRank(cur) {
		return next
	}
	return cur
}

func (r *gaugeReport) result() (int, string) {
	if r.err != nil {
		return probeResultf(3, "", "UNKNOWN - %s %v", r.check, r.err)
	}
	texts := append(r.worst, r.bad...)
	if len(texts) == 0 {
		texts = r.fine
	}
	return probeResultf(r.code, strings.Join(r.perf, " "), "%s %s - %s", r.label, severityWord(r.code), joinFirst(texts, 10))
}

// orDefault gives the threshold of a mode when the command sets none.
func orDefault(raw, fallback string) string {
	return cmp.Or(strings.TrimSpace(raw), fallback)
}

func percent(part, total float64) float64 {
	if total <= 0 {
		return 0
	}
	return float64(int64(part*10000/total+0.5)) / 100
}
