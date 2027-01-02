// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"math"
	"strings"
)

type statsAggSpec struct {
	fn     string // "" (count filter), "sum", "min", "max", "avg"
	column string
	filter filterNode
}

type statsGroupAcc struct {
	counts []int
	sums   []float64
	mins   []float64
	maxs   []float64
	nvals  []int
}

func newStatsGroupAcc(n int) *statsGroupAcc {
	mins := make([]float64, n)
	maxs := make([]float64, n)
	for i := range n {
		mins[i] = math.Inf(1)
		maxs[i] = math.Inf(-1)
	}
	return &statsGroupAcc{
		counts: make([]int, n),
		sums:   make([]float64, n),
		mins:   mins,
		maxs:   maxs,
		nvals:  make([]int, n),
	}
}

func (a *statsGroupAcc) observe(specs []statsAggSpec, rec map[string]any) {
	a.observeReader(specs, mapRow(rec))
}

func (a *statsGroupAcc) observeReader(specs []statsAggSpec, r fieldReader) {
	for i, sp := range specs {
		if sp.fn == "" {
			if sp.filter != nil && sp.filter.matchReader(r) {
				a.counts[i]++
			}
			continue
		}
		v, ok := numericValue(r.field(sp.column))
		if !ok {
			continue
		}
		a.nvals[i]++
		a.sums[i] += v
		if v < a.mins[i] {
			a.mins[i] = v
		}
		if v > a.maxs[i] {
			a.maxs[i] = v
		}
	}
}

func (a *statsGroupAcc) rowValues(specs []statsAggSpec) []any {
	out := make([]any, len(specs))
	for i, sp := range specs {
		switch sp.fn {
		case "":
			out[i] = a.counts[i]
		case "sum":
			out[i] = a.sums[i]
		case "min":
			if a.nvals[i] == 0 {
				out[i] = 0.0
			} else {
				out[i] = a.mins[i]
			}
		case "max":
			if a.nvals[i] == 0 {
				out[i] = 0.0
			} else {
				out[i] = a.maxs[i]
			}
		case "avg":
			if a.nvals[i] == 0 {
				out[i] = 0.0
			} else {
				out[i] = a.sums[i] / float64(a.nvals[i])
			}
		}
	}
	return out
}

func numericValue(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint64:
		return float64(x), true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return x, true
	case float32:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

func statsLabel(sp statsAggSpec) string {
	if sp.fn == "" {
		return "stats(" + sp.filter.label() + ")"
	}
	return sp.fn + "(" + sp.column + ")"
}

func parseStatsSpec(raw string) (statsAggSpec, error) {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 2 {
		fn := strings.ToLower(fields[0])
		switch fn {
		case "sum", "min", "max", "avg":
			return statsAggSpec{fn: fn, column: strings.ToLower(fields[1])}, nil
		}
	}
	node, err := parseLeafFilter(raw)
	if err != nil {
		return statsAggSpec{}, err
	}
	return statsAggSpec{filter: node}, nil
}
