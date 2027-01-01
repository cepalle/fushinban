// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

func TestStripComment_EscapedBackslashRuns(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{`alias foo ; bar`, `alias foo `},
		{`alias foo \; kept`, `alias foo ; kept`},
		{`alias foo \\; comment`, `alias foo \`},
		{`alias foo \\\; kept`, `alias foo \; kept`},
		{`command C:\plugins\check.exe`, `command C:\plugins\check.exe`},
		{`alias a\;b ; comment`, `alias a;b `},
	}
	for _, tc := range cases {
		if got := stripComment(tc.in); got != tc.want {
			t.Errorf("stripComment(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParser_LimitsFileSizeAndBlockCount(t *testing.T) {
	bytesLimit, blocksLimit := maxConfigFileBytes, maxConfigBlocks
	t.Cleanup(func() { maxConfigFileBytes, maxConfigBlocks = bytesLimit, blocksLimit })
	maxConfigFileBytes = func() int { return 1 << 20 }
	maxConfigBlocks = func() int { return 1000 }

	oversized := strings.Repeat("a", 1<<20+1)
	if _, err := ParseText("big.cfg", oversized); err == nil {
		t.Fatal("expected ParseText to reject oversized content")
	}
	if _, err := ParseBytes("big.cfg", []byte(oversized)); err == nil {
		t.Fatal("expected ParseBytes to reject oversized data")
	}

	var sb strings.Builder
	for range 1001 {
		sb.WriteString("define host { }\n")
	}
	if _, err := ParseText("blocks.cfg", sb.String()[:1000*len("define host { }\n")]); err != nil {
		t.Fatalf("1000 blocks are allowed: %v", err)
	}
	if _, err := ParseText("blocks.cfg", sb.String()); err == nil {
		t.Fatal("expected ParseText to reject block count exceeding maxConfigBlocks")
	}
}

func TestTimePeriod_RepeatedOrderedDirectivesPreserved(t *testing.T) {
	src := `
define timeperiod {
	name            holiday_tpl
	register        0
	january 1       00:00-08:00
	january 1       16:00-24:00
}
define timeperiod {
	timeperiod_name holidays
	use             holiday_tpl
	alias           Holidays
	exclude         a
	exclude         b
}
define timeperiod {
	timeperiod_name a
	monday 00:00-01:00
}
define timeperiod {
	timeperiod_name b
	monday 01:00-02:00
}
`
	raw, err := ParseText("tp.cfg", src)
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	cfg, res, err := Compile(raw)
	if err != nil || !res.Valid {
		t.Fatalf("Compile failed: err=%v errors=%+v", err, res.Errors)
	}
	tp := cfg.TimePeriod["holidays"]
	if len(tp.Exceptions) != 2 {
		t.Fatalf("expected 2 repeated january 1 exceptions preserved through inheritance, got %+v", tp.Exceptions)
	}
	if len(tp.Exclude) != 2 || tp.Exclude[0] != "a" || tp.Exclude[1] != "b" {
		t.Fatalf("expected exclude [a b], got %v", tp.Exclude)
	}
}

func TestParseEmptyRangeDateException_ValidatesRealCalendarDates(t *testing.T) {
	for _, bad := range []string{"february 30", "february 31", "april 31", "june 31", "september 31", "november 31"} {
		if _, ok := parseEmptyRangeDateException(bad); ok {
			t.Errorf("expected parseEmptyRangeDateException(%q) to return false", bad)
		}
	}
	for _, good := range []string{"february 29", "april 30", "january 31", "2026-12-25"} {
		if _, ok := parseEmptyRangeDateException(good); !ok {
			t.Errorf("expected parseEmptyRangeDateException(%q) to return true", good)
		}
	}
}

func TestParseDurationDirAny_GuardsOverflow(t *testing.T) {
	blk := &RawBlock{
		Type: "host",
		Directives: map[string]Directive{
			"check_interval": {Key: "check_interval", Value: "1e308"},
		},
	}
	var errMsg string
	got := parseDurationDirAny(blk, []string{"check_interval"}, 30*time.Second, time.Second, func(msg string) {
		errMsg = msg
	})
	if got != 30*time.Second || errMsg == "" {
		t.Fatalf("expected overflow fallback 30s + error, got (%s, %q)", got, errMsg)
	}
}

func TestValidator_RejectsNegativeDurationsAndUnknownDiscoveryHostGroups(t *testing.T) {
	cfg := &CompiledConfig{
		Commands: map[string]domain.Command{
			"ok": {Name: "ok", CommandLine: "builtin://check_dummy 0 OK"},
		},
		Realms: map[string]domain.Realm{
			"All": {Name: "All", Default: true},
		},
		Hosts: map[string]domain.Host{
			"h1": {
				Name:                 "h1",
				CheckCommand:         "ok",
				CheckInterval:        30 * time.Second,
				RetryInterval:        -1 * time.Second,
				CheckTimeout:         -1 * time.Second,
				NotificationInterval: -1 * time.Second,
				FirstNotifDelay:      -1 * time.Second,
				FreshnessThreshold:   -1 * time.Second,
				MaxCheckAttempts:     1,
				ActiveChecksEnabled:  true,
				Realm:                "All",
			},
		},
		Services: map[domain.ServiceKey]domain.Service{
			{HostName: "h1", Description: "s1"}: {
				HostName:             "h1",
				Description:          "s1",
				CheckCommand:         "ok",
				CheckInterval:        30 * time.Second,
				RetryInterval:        -1 * time.Second,
				CheckTimeout:         -1 * time.Second,
				NotificationInterval: -1 * time.Second,
				FirstNotifDelay:      -1 * time.Second,
				FreshnessThreshold:   -1 * time.Second,
				MaxCheckAttempts:     1,
				ActiveChecksEnabled:  true,
				Realm:                "All",
			},
		},
		DiscoveryRules: []domain.DiscoveryRule{
			{Name: "dr1", AddHostGroups: []string{"missing-group"}},
		},
	}

	errs, _ := Validate(cfg)
	joined := make([]string, 0, len(errs))
	for _, e := range errs {
		joined = append(joined, fmt.Sprintf("%s: %s", e.Object, e.Message))
	}
	all := strings.Join(joined, "\n")
	for _, want := range []string{
		"host:h1: retry_interval must be >= 0",
		"host:h1: fushinban_check_timeout must be >= 0",
		"host:h1: notification_interval must be >= 0",
		"host:h1: first_notification_delay must be >= 0",
		"host:h1: freshness_threshold must be >= 0",
		"service:h1/s1: retry_interval must be >= 0",
		"service:h1/s1: fushinban_check_timeout must be >= 0",
		"service:h1/s1: notification_interval must be >= 0",
		"service:h1/s1: first_notification_delay must be >= 0",
		"service:h1/s1: freshness_threshold must be >= 0",
		`discoveryrule:dr1: unknown hostgroup "missing-group" in add_hostgroups`,
	} {
		if !strings.Contains(all, want) {
			t.Errorf("expected validation error %q in:\n%s", want, all)
		}
	}
}
