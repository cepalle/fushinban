// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/csv"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cepalle/fushinban/internal/domain"
)

func TestNeutralizeCSVCell(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"plain_text", "OK - load average: 0.12", "OK - load average: 0.12"},
		{"leading_eq", `=CMD|' /C calc'!A0`, `'=CMD|' /C calc'!A0`},
		{"leading_plus", "+1+1", "'+1+1"},
		{"leading_minus", "-2+3", "'-2+3"},
		{"leading_at", "@SUM(1+1)", "'@SUM(1+1)"},
		{"leading_tab", "\t=1+1", "'\t=1+1"},
		{"leading_cr", "\r=1+1", "'\r=1+1"},
		{"leading_lf", "\n=1+1", "'\n=1+1"},
		{"spaces_before_eq", "   =1+1", "'   =1+1"},
		{"spaces_before_plus", "  +cmd", "'  +cmd"},
		{"spaces_before_minus", "  -10", "'  -10"},
		{"spaces_before_at", "  @SUM(A1)", "'  @SUM(A1)"},
		{"nbsp_before_eq", "\u00a0=HYPERLINK(\"http://evil\")", "'\u00a0=HYPERLINK(\"http://evil\")"},
		{"bom_before_eq", "\ufeff=1+1", "'\ufeff=1+1"},
		{"nul_before_eq", "\x00=1+1", "'\x00=1+1"},
		{"safe_leading_spaces", "  hello world", "  hello world"},
		{"safe_number", "42.5", "42.5"},
		{"safe_semicolon_groups", "linux;prod;eu-west", "linux;prod;eu-west"},
		{"semicolon_eq", "x;=cmd", "x;'=cmd"},
		{"semicolon_space_plus", "foo; +1+1", "foo;' +1+1"},
		{"semicolon_minus", "foo;-2+3", "foo;'-2+3"},
		{"semicolon_at", "foo;@SUM(A1)", "foo;'@SUM(A1)"},
		{"semicolon_tab_eq", "foo;\t=cmd", "foo;'\t=cmd"},
		{"semicolon_crlf_eq", "foo;\r\n=cmd", "foo;'\r\n=cmd"},
		{"both_start_and_semicolon", "=a;=b; +c;-d;@e;safe", "'=a;'=b;' +c;'-d;'@e;safe"},
		{"trailing_semicolon_safe", "a;b;", "a;b;"},
		{"empty_middle_semicolon_trigger", "x;;=cmd", "x;;'=cmd"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NeutralizeCSVCell(tc.in); got != tc.want {
				t.Fatalf("NeutralizeCSVCell(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestFormatCSVRecord_RFC4180(t *testing.T) {
	line, err := FormatCSVRecord([]string{"web-01", `quoted "val", with comma`, "=1+1", "line1\nline2"})
	if err != nil {
		t.Fatalf("FormatCSVRecord: %v", err)
	}
	if !strings.HasSuffix(line, "\r\n") {
		t.Fatalf("expected RFC 4180 CRLF terminator, got %q", line)
	}
	rows, err := csv.NewReader(strings.NewReader(line)).ReadAll()
	if err != nil || len(rows) != 1 || len(rows[0]) != 4 {
		t.Fatalf("parse RFC 4180 record failed: rows=%v err=%v", rows, err)
	}
	if rows[0][1] != `quoted "val", with comma` || rows[0][2] != "'=1+1" || rows[0][3] != "line1\nline2" {
		t.Fatalf("round-trip CSV fields mismatch: %#v", rows[0])
	}
}

func TestFormatHostAndServiceCSVRow_RedactionAndNeutralization(t *testing.T) {
	ts := time.Date(2026, 6, 1, 12, 30, 0, 0, time.UTC)
	h := domain.HostStatus{
		Name:                    "web-01",
		Alias:                   "  =HYPERLINK(\"http://evil\",\"click\")",
		Address:                 "10.0.0.1",
		Realm:                   "All",
		HostGroups:              []string{"linux", "prod"},
		State:                   domain.HostDown,
		StateType:               domain.StateHard,
		Attempt:                 3,
		MaxAttempts:             3,
		BusinessImpact:          domain.ImpactHigh,
		EffectiveBusinessImpact: domain.ImpactCritical,
		Acknowledged:            true,
		InDowntime:              false,
		Flapping:                true,
		ActiveChecksEnabled:     false,
		NotificationsEnabled:    true,
		IsProblem:               true,
		IsImpact:                false,
		LastCheck:               &ts,
		Output:                  "CRITICAL password=supersecretvalue token=ghp_1234567890abcdef",
	}

	viewerRow := FormatHostCSVRow(h, "viewer")
	if len(viewerRow) != len(HostCSVHeaders()) {
		t.Fatalf("host CSV column count=%d != headers=%d", len(viewerRow), len(HostCSVHeaders()))
	}
	if viewerRow[1] != `'  =HYPERLINK("http://evil","click")` {
		t.Fatalf("host alias formula not neutralized: %q", viewerRow[1])
	}
	hSemi := h
	hSemi.HostGroups = []string{"prod", "=CMD|' /C calc'!A0", " +1+1"}
	semiRow := FormatHostCSVRow(hSemi, "admin")
	if semiRow[4] != `prod;'=CMD|' /C calc'!A0;' +1+1` {
		t.Fatalf("semicolon-joined host_groups formula not neutralized: %q", semiRow[4])
	}
	lastOut := viewerRow[len(viewerRow)-1]
	if strings.Contains(lastOut, "supersecretvalue") || strings.Contains(lastOut, "ghp_1234567890abcdef") {
		t.Fatalf("viewer host CSV leaked secret output: %q", lastOut)
	}

	svc := domain.ServiceStatus{
		HostName:             "web-01",
		Description:          "@BAD_SVC",
		DisplayName:          "+Display",
		Realm:                "All",
		ServiceGroups:        []string{"web"},
		State:                domain.ServiceCritical,
		StateType:            domain.StateSoft,
		Attempt:              1,
		MaxAttempts:          3,
		ActiveChecksEnabled:  true,
		NotificationsEnabled: false,
		BPRule:               "web-01,HTTP",
		LastCheck:            &ts,
		Output:               "=1+1 password=secretpass",
	}
	svcViewerRow := FormatServiceCSVRow(svc, "viewer")
	if len(svcViewerRow) != len(ServiceCSVHeaders()) {
		t.Fatalf("service CSV column count=%d != headers=%d", len(svcViewerRow), len(ServiceCSVHeaders()))
	}
	if svcViewerRow[1] != "'@BAD_SVC" || svcViewerRow[2] != "'+Display" {
		t.Fatalf("service cells not neutralized: desc=%q display=%q", svcViewerRow[1], svcViewerRow[2])
	}
	svcOut := svcViewerRow[len(svcViewerRow)-1]
	if !strings.HasPrefix(svcOut, "'=") || strings.Contains(svcOut, "secretpass") {
		t.Fatalf("service viewer output must be both redacted and formula-neutralized, got %q", svcOut)
	}
}

func TestClassifyFirstCSVBatch(t *testing.T) {
	if got := classifyFirstCSVBatch(10, "", 50); got != csvNotTruncated {
		t.Fatalf("no nextCursor expected csvNotTruncated, got %v", got)
	}
	if got := classifyFirstCSVBatch(50, "cur", 50); got != csvTruncated {
		t.Fatalf("len>=maxRows with cursor expected csvTruncated, got %v", got)
	}
	if got := classifyFirstCSVBatch(10, "cur", 50); got != csvNeedTruncationProbe {
		t.Fatalf("len<maxRows with cursor expected csvNeedTruncationProbe, got %v", got)
	}
}

func FuzzNeutralizeCSVCell(f *testing.F) {
	for _, seed := range []string{"", "OK", "=1+1", " +cmd", "\t@SUM", "\r\n-1", "\ufeff=A1", "x;=cmd", "foo; +1+1", "=a;=b"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := NeutralizeCSVCell(s)
		if got == "" {
			return
		}
		for seg := range strings.SplitSeq(got, ";") {
			if seg == "" {
				continue
			}
			first, _ := utf8.DecodeRuneInString(seg)
			if isCSVFormulaTrigger(first) {
				t.Fatalf("NeutralizeCSVCell(%q) segment %q still starts with trigger rune %q: %q", s, seg, first, got)
			}
			trimmed := strings.TrimLeftFunc(seg, func(r rune) bool {
				return unicode.IsSpace(r) || unicode.IsControl(r) || r == '\ufeff'
			})
			if trimmed != "" {
				r, _ := utf8.DecodeRuneInString(trimmed)
				if isCSVFormulaTrigger(r) {
					t.Fatalf("NeutralizeCSVCell(%q) trimmed segment %q still starts with trigger rune %q: %q", s, seg, r, got)
				}
			}
		}
	})
}
