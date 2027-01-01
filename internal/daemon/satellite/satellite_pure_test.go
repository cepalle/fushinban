// SPDX-License-Identifier: AGPL-3.0-or-later

package satellite

import (
	"errors"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/rpc"
)

func TestEstimatePoolRoom(t *testing.T) {
	tests := []struct {
		name        string
		slots       int
		others      int
		busy        int
		waiting     int
		otherRun    int
		reserved    int
		recent      float64
		recentSlots float64
		want        int
	}{
		{
			name:        "all slot-taking jobs caps at JobsPerSlot*slots",
			slots:       4,
			others:      100,
			busy:        0,
			waiting:     0,
			otherRun:    0,
			reserved:    0,
			recent:      1,
			recentSlots: 1,
			want:        JobsPerSlot * 4,
		},
		{
			name:        "mostly non-slot jobs scales up by minSlotShare bounded by total capacity",
			slots:       4,
			others:      100,
			busy:        0,
			waiting:     0,
			otherRun:    0,
			reserved:    0,
			recent:      100,
			recentSlots: 0, // clamped to minSlotShare = 1/8 -> 12 * 8 = 96 < total 112
			want:        96,
		},
		{
			name:        "capped by total capacity when others limit is tight",
			slots:       4,
			others:      20,
			busy:        2,
			waiting:     1,
			otherRun:    15,
			reserved:    2,
			recent:      100,
			recentSlots: 0, // freeSlots=9, 9*8=72; total=12+20-2-1-15=14 -> min(14,72)-2=12
			want:        12,
		},
		{
			name:        "reserved leases reduce room cleanly and can go non-positive",
			slots:       4,
			others:      50,
			busy:        4,
			waiting:     6,
			otherRun:    0,
			reserved:    3,
			recent:      10,
			recentSlots: 10, // freeSlots=2, share=1.0 -> 2-3=-1
			want:        -1,
		},
		{
			name:        "half slot-taking share doubles free slot headroom",
			slots:       2,
			others:      50,
			busy:        1,
			waiting:     1,
			otherRun:    5,
			reserved:    1,
			recent:      20,
			recentSlots: 10, // freeSlots=4, share=0.5 -> 8; total=6+50-1-1-5=49 -> 8-1=7
			want:        7,
		},
		{
			name:        "zero recent defaults safely to share 1.0 without NaN",
			slots:       3,
			others:      50,
			busy:        2,
			waiting:     1,
			otherRun:    0,
			reserved:    0,
			recent:      0,
			recentSlots: 0,
			want:        JobsPerSlot*3 - 3,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := estimatePoolRoom(tc.slots, tc.others, tc.busy, tc.waiting, tc.otherRun, tc.reserved, tc.recent, tc.recentSlots)
			if got != tc.want {
				t.Fatalf("estimatePoolRoom = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestIsTransientSubmitError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil error", err: nil, want: false},
		{name: "transport/network error (status 0)", err: errors.New("connection reset"), want: true},
		{name: "408 request timeout", err: &rpc.HTTPError{StatusCode: http.StatusRequestTimeout}, want: true},
		{name: "429 too many requests", err: &rpc.HTTPError{StatusCode: http.StatusTooManyRequests}, want: true},
		{name: "500 internal server error", err: &rpc.HTTPError{StatusCode: http.StatusInternalServerError}, want: true},
		{name: "502 bad gateway", err: &rpc.HTTPError{StatusCode: http.StatusBadGateway}, want: true},
		{name: "503 service unavailable", err: &rpc.HTTPError{StatusCode: http.StatusServiceUnavailable}, want: true},
		{name: "400 bad request", err: &rpc.HTTPError{StatusCode: http.StatusBadRequest}, want: false},
		{name: "409 conflict", err: &rpc.HTTPError{StatusCode: http.StatusConflict}, want: false},
		{name: "413 entity too large", err: &rpc.HTTPError{StatusCode: http.StatusRequestEntityTooLarge}, want: false},
		{name: "422 unprocessable entity", err: &rpc.HTTPError{StatusCode: http.StatusUnprocessableEntity}, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsTransientSubmitError(tc.err); got != tc.want {
				t.Fatalf("IsTransientSubmitError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestDistributeSlots_Table(t *testing.T) {
	tests := []struct {
		name      string
		freeSlots int
		most      int
		n         int
		offset    uint64
		want      []int
	}{
		{name: "zero freeSlots returns nil", freeSlots: 0, most: 10, n: 3, offset: 0, want: nil},
		{name: "negative freeSlots returns nil", freeSlots: -1, most: 10, n: 3, offset: 0, want: nil},
		{name: "zero targets returns nil", freeSlots: 5, most: 10, n: 0, offset: 0, want: nil},
		{name: "even split", freeSlots: 6, most: 10, n: 3, offset: 0, want: []int{2, 2, 2}},
		{name: "remainder rotates with offset", freeSlots: 5, most: 10, n: 3, offset: 2, want: []int{2, 1, 2}},
		{name: "caps per target at most", freeSlots: 20, most: 4, n: 3, offset: 0, want: []int{4, 4, 4}},
		{name: "most <= 0 means uncapped", freeSlots: 10, most: 0, n: 2, offset: 0, want: []int{5, 5}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := DistributeSlots(tc.freeSlots, tc.most, tc.n, tc.offset)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("DistributeSlots = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestActivePollTargets_Table(t *testing.T) {
	scheds := []rpc.PeerEndpoint{
		{Name: "s-all", Realm: "All", Address: "10.0.0.1", Port: 7768, Active: true},
		{Name: "s-eu", Realm: "Europe", HostedRealms: []string{"France", "Lyon"}, Address: "10.0.0.2", Port: 7768, Scheme: "https", Active: true},
		{Name: "s-us-down", Realm: "US", Address: "10.0.0.3", Port: 7768, Active: false},
		{Name: "s-empty-realm", Realm: "", Address: "10.0.0.4", Port: 7768, Active: true},
	}

	tests := []struct {
		name   string
		active bool
		realm  string
		want   []string
	}{
		{name: "inactive satellite returns nil", active: false, realm: "All", want: nil},
		{name: "All matches every active scheduler", active: true, realm: "All", want: []string{"http://10.0.0.1:7768", "https://10.0.0.2:7768", "http://10.0.0.4:7768"}},
		{name: "empty satellite realm behaves as All", active: true, realm: "  ", want: []string{"http://10.0.0.1:7768", "https://10.0.0.2:7768", "http://10.0.0.4:7768"}},
		{name: "hosted sub-realm matches case-insensitively plus All/empty realm schedulers", active: true, realm: "lyon", want: []string{"http://10.0.0.1:7768", "https://10.0.0.2:7768", "http://10.0.0.4:7768"}},
		{name: "disjoint realm skips s-eu and inactive s-us-down", active: true, realm: "US", want: []string{"http://10.0.0.1:7768", "http://10.0.0.4:7768"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ActivePollTargets(tc.active, scheds, tc.realm)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("ActivePollTargets = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestEpochsForSchedulerURL(t *testing.T) {
	scheds := []rpc.PeerEndpoint{
		{Name: "s1", Address: "10.0.0.1", Port: 7768, LeaderEpoch: 4, SchedulerEpoch: 9},
		{Name: "s2", Address: "10.0.0.2", Port: 7768, Scheme: "https", LeaderEpoch: 12, SchedulerEpoch: 15},
	}

	tests := []struct {
		name         string
		leaderEpoch  int64
		schedURL     string
		wantLeaderEp int64
		wantSchedEp  int64
	}{
		{
			name:         "keeps higher caller leaderEpoch and returns peer schedEpoch",
			leaderEpoch:  8,
			schedURL:     "http://10.0.0.1:7768",
			wantLeaderEp: 8,
			wantSchedEp:  9,
		},
		{
			name:         "raises leaderEpoch when matched peer has higher LeaderEpoch",
			leaderEpoch:  8,
			schedURL:     "https://10.0.0.2:7768",
			wantLeaderEp: 12,
			wantSchedEp:  15,
		},
		{
			name:         "unknown URL preserves caller leaderEpoch and returns zero schedEpoch",
			leaderEpoch:  6,
			schedURL:     "http://10.0.0.99:7768",
			wantLeaderEp: 6,
			wantSchedEp:  0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			le, se := EpochsForSchedulerURL(tc.leaderEpoch, scheds, tc.schedURL)
			if le != tc.wantLeaderEp || se != tc.wantSchedEp {
				t.Fatalf("EpochsForSchedulerURL = (%d, %d), want (%d, %d)", le, se, tc.wantLeaderEp, tc.wantSchedEp)
			}
		})
	}
}

func TestExtractActiveSchedulerTargets_Table(t *testing.T) {
	tests := []struct {
		name      string
		req       rpc.PushConfigRequest
		wantEpoch int64
		wantURLs  map[string]bool
	}{
		{
			name: "standby satellite produces empty activeURLs while still tracking max epoch",
			req: rpc.PushConfigRequest{
				Active:         false,
				SchedulerEpoch: 5,
				Peers: rpc.PeerDirectory{
					Schedulers: []rpc.PeerEndpoint{
						{Name: "s1", Address: "10.0.0.1", Port: 7768, Active: true, SchedulerEpoch: 11},
					},
				},
			},
			wantEpoch: 11,
			wantURLs:  map[string]bool{},
		},
		{
			name: "active satellite includes only active schedulers and highest epoch",
			req: rpc.PushConfigRequest{
				Active:         true,
				SchedulerEpoch: 12,
				Peers: rpc.PeerDirectory{
					Schedulers: []rpc.PeerEndpoint{
						{Name: "s1", Address: "10.0.0.1", Port: 7768, Active: true, SchedulerEpoch: 7},
						{Name: "s2", Address: "10.0.0.2", Port: 7768, Active: false, SchedulerEpoch: 9},
						{Name: "s3", Address: "10.0.0.3", Port: 7768, Scheme: "https", Active: true, SchedulerEpoch: 8},
					},
				},
			},
			wantEpoch: 12,
			wantURLs: map[string]bool{
				"http://10.0.0.1:7768":  true,
				"https://10.0.0.3:7768": true,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotEpoch, gotURLs := ExtractActiveSchedulerTargets(tc.req)
			if gotEpoch != tc.wantEpoch {
				t.Fatalf("maxSchedEpoch = %d, want %d", gotEpoch, tc.wantEpoch)
			}
			if !maps.Equal(gotURLs, tc.wantURLs) {
				t.Fatalf("activeURLs = %v, want %v", gotURLs, tc.wantURLs)
			}
		})
	}
}

func TestAdaptivePollBackoff_DefaultsAndClamps(t *testing.T) {
	b := NewAdaptivePollBackoff(0, 0)
	if b.Current() != 200*time.Millisecond {
		t.Fatalf("default base = %v, want 200ms", b.Current())
	}

	bSmallMax := NewAdaptivePollBackoff(500*time.Millisecond, 100*time.Millisecond)
	for range 5 {
		if got := bSmallMax.RecordIdle(); got != 500*time.Millisecond {
			t.Fatalf("expected maxInterval clamped to base 500ms, got %v", got)
		}
	}

	bCustom := NewAdaptivePollBackoff(100*time.Millisecond, 350*time.Millisecond)
	want := []time.Duration{
		100 * time.Millisecond, // idle 1 (< threshold 3)
		100 * time.Millisecond, // idle 2
		200 * time.Millisecond, // idle 3 -> *2
		350 * time.Millisecond, // idle 4 -> capped at 350ms
		350 * time.Millisecond, // idle 5 -> stays capped
	}
	for i, w := range want {
		if got := bCustom.RecordIdle(); got != w {
			t.Fatalf("idle %d = %v, want %v", i+1, got, w)
		}
	}
	if got := bCustom.Reset(); got != 100*time.Millisecond {
		t.Fatalf("Reset = %v, want 100ms", got)
	}
}
