// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"slices"
	"strings"
	"testing"
)

func TestCompareProblems_ImpactThenSeverityThenName(t *testing.T) {
	in := []ProblemSummary{
		{HostName: "a", ServiceDesc: "warn", State: "WARNING", EffectiveBusinessImpact: 5},
		{HostName: "b", ServiceDesc: "unknown", State: "UNKNOWN", EffectiveBusinessImpact: 5},
		{HostName: "g", ServiceDesc: "crit", State: "CRITICAL", EffectiveBusinessImpact: 5},
		{HostName: "c", ServiceDesc: "crit", State: "CRITICAL", EffectiveBusinessImpact: 5},
		{HostName: "d", State: "DOWN", EffectiveBusinessImpact: 5},
		{HostName: "e", State: "UNREACHABLE", EffectiveBusinessImpact: 5},
		{HostName: "f", State: "DOWN", EffectiveBusinessImpact: 3},
	}
	slices.SortFunc(in, func(a, b ProblemSummary) int { return CompareProblems(&a, &b) })
	var got []string
	for _, p := range in {
		got = append(got, p.HostName)
	}
	if want := []string{"d", "c", "g", "e", "b", "a", "f"}; !slices.Equal(got, want) {
		t.Fatalf("ranked %v, want %v", got, want)
	}
}

func TestProblemFilter_MatchesText(t *testing.T) {
	hide := func(s string) string { return strings.ReplaceAll(s, "hunter2", "***") }
	for _, tc := range []struct {
		query  string
		redact func(string) string
		want   bool
	}{
		{"", hide, true},
		{"web", nil, true},
		{"http", nil, true},
		{"crit", nil, true},
		{"eu-west", nil, true},
		{"hunter2", nil, true},
		{"hunter2", hide, false},
		{"refused", hide, true},
		{"absent", nil, false},
	} {
		f := ProblemFilter{Redact: tc.redact}
		if got := f.MatchesText(tc.query, "Web-01", "HTTP", "CRITICAL", "eu-west", "password hunter2 refused"); got != tc.want {
			t.Errorf("query %q, redacted %t: %t", tc.query, tc.redact != nil, got)
		}
	}
}

func TestTopProblems_MatchesFullSort(t *testing.T) {
	all := []ProblemSummary{
		{HostName: "h5", State: "WARNING", EffectiveBusinessImpact: 1},
		{HostName: "h1", State: "DOWN", EffectiveBusinessImpact: 5},
		{HostName: "h3", ServiceDesc: "b", State: "CRITICAL", EffectiveBusinessImpact: 5},
		{HostName: "h2", State: "UNREACHABLE", EffectiveBusinessImpact: 5},
		{HostName: "h3", ServiceDesc: "a", State: "CRITICAL", EffectiveBusinessImpact: 5},
		{HostName: "h6", State: "UNKNOWN", EffectiveBusinessImpact: 2},
		{HostName: "h4", State: "DOWN", EffectiveBusinessImpact: 4},
		{HostName: "h7", State: "WARNING", EffectiveBusinessImpact: 5},
	}
	wantFull := slices.Clone(all)
	slices.SortFunc(wantFull, func(a, b ProblemSummary) int { return CompareProblems(&a, &b) })

	for _, k := range []int{0, 1, 3, 5, len(all), len(all) + 5} {
		tp := NewTopProblems(k)
		for _, p := range all {
			tp.Add(p)
		}
		got := tp.Sorted()
		want := wantFull[:min(k, len(wantFull))]
		if len(got) != len(want) {
			t.Fatalf("k=%d: got %d items, want %d", k, len(got), len(want))
		}
		for i := range want {
			if got[i].HostName != want[i].HostName || got[i].ServiceDesc != want[i].ServiceDesc {
				t.Errorf("k=%d pos %d: got %+v, want %+v", k, i, got[i], want[i])
			}
		}
	}
}

func TestProblemFilter_Normalized(t *testing.T) {
	for _, tc := range []struct{ limit, offset, wantLimit, wantOffset int }{
		{0, -1, MaxProblemPage, 0},
		{50, 10, 50, 10},
		{MaxProblemPage + 1, 0, MaxProblemPage, 0},
	} {
		got := ProblemFilter{Limit: tc.limit, Offset: tc.offset, Query: " x "}.Normalized()
		if got.Limit != tc.wantLimit || got.Offset != tc.wantOffset || got.Query != "x" {
			t.Errorf("%+v: got %+v", tc, got)
		}
	}
}
