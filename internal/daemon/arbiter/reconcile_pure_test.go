// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"errors"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
)

func TestApplyArbiterPingOutcome(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	baseCfg := domain.SatelliteConfig{
		Name: "arb-2", Role: domain.RoleArbiter, Realm: "All", Address: "10.0.0.2", Port: 7770, Spare: true,
	}

	tests := []struct {
		name            string
		prev            satState
		oc              pingOutcome
		maxMissed       int
		wantHealthy     bool
		wantEverHealthy bool
		wantActive      bool
		wantMissed      int
		wantStreak      int
		wantLeaderEpoch int64
		wantSchedEpoch  int64
		wantSeenLeader  int64
		wantSeenSched   int64
	}{
		{
			name: "error below maxMissed keeps healthy and active",
			prev: satState{
				cfg: baseCfg, healthy: true, everHealthy: true, active: true, healthyStreak: 4, missed: 0,
				info: domain.DaemonInfo{Healthy: true, Active: true},
			},
			oc:              pingOutcome{name: "arb-2", isArbiter: true, err: errors.New("timeout")},
			maxMissed:       2,
			wantHealthy:     true,
			wantEverHealthy: true,
			wantActive:      true,
			wantMissed:      1,
			wantStreak:      0,
		},
		{
			name: "error reaching maxMissed marks unhealthy and inactive",
			prev: satState{
				cfg: baseCfg, healthy: true, everHealthy: true, active: true, healthyStreak: 2, missed: 1,
				info: domain.DaemonInfo{Healthy: true, Active: true},
			},
			oc:              pingOutcome{name: "arb-2", isArbiter: true, err: errors.New("refused")},
			maxMissed:       2,
			wantHealthy:     false,
			wantEverHealthy: true,
			wantActive:      false,
			wantMissed:      2,
			wantStreak:      0,
		},
		{
			name: "healthy ping resets missed and updates epochs and info",
			prev: satState{
				cfg: baseCfg, healthy: false, everHealthy: false, active: false, healthyStreak: 0, missed: 3,
			},
			oc: pingOutcome{
				name:      "arb-2",
				isArbiter: true,
				resp: rpc.PingResponse{
					Info:           domain.DaemonInfo{Active: true, Version: "1.2.3"},
					ConfigHash:     "cfg-hash-1",
					LeaderEpoch:    7,
					SchedulerEpoch: 11,
					Stats:          domain.DaemonStats{HostCount: 42},
				},
			},
			maxMissed:       2,
			wantHealthy:     true,
			wantEverHealthy: true,
			wantActive:      true,
			wantMissed:      0,
			wantStreak:      1,
			wantLeaderEpoch: 7,
			wantSchedEpoch:  11,
			wantSeenLeader:  7,
			wantSeenSched:   11,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			orig := tc.prev
			res := applyArbiterPingOutcome(tc.prev, tc.oc, tc.maxMissed, now)

			// Verify input state was not mutated.
			if !reflect.DeepEqual(tc.prev, orig) {
				t.Fatalf("input satState mutated: got %+v, want %+v", tc.prev, orig)
			}
			got := res.state
			if got.healthy != tc.wantHealthy || got.everHealthy != tc.wantEverHealthy ||
				got.active != tc.wantActive || got.missed != tc.wantMissed ||
				got.healthyStreak != tc.wantStreak || got.leaderEpoch != tc.wantLeaderEpoch ||
				got.schedEpoch != tc.wantSchedEpoch || res.seenLeaderEpoch != tc.wantSeenLeader ||
				res.seenSchedEpoch != tc.wantSeenSched {
				t.Fatalf("unexpected result: got=%+v (seen=%d/%d)", got, res.seenLeaderEpoch, res.seenSchedEpoch)
			}
			if tc.oc.err == nil {
				if got.info.Name != baseCfg.Name || got.info.Role != domain.RoleArbiter ||
					got.info.LastHeartbeat != now || got.info.Stats.HostCount != 42 ||
					got.info.Stats.MissedHeartbeats != 0 {
					t.Fatalf("unexpected info after healthy ping: %+v", got.info)
				}
			} else if got.missed >= tc.maxMissed {
				if got.info.Healthy || got.info.Active || got.info.Stats.MissedHeartbeats != tc.wantMissed {
					t.Fatalf("unexpected info after maxMissed errors: %+v", got.info)
				}
			}
		})
	}
}

func TestApplySatellitePingOutcome(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 5, 0, 0, time.UTC)
	satCfg := domain.SatelliteConfig{
		Name: "sched-1", Role: domain.RoleScheduler, Realm: "Lyon", Address: "10.0.1.1", Port: 7768,
	}
	prevPushed := &pushedConfig{hash: "h-1", peersHash: "p-1", active: true, leaderEpoch: 2, schedEpoch: 5}

	tests := []struct {
		name          string
		prev          satState
		oc            pingOutcome
		maxMissed     int
		wantHealthy   bool
		wantMissed    int
		wantStreak    int
		wantEpoch     int64
		wantBootID    string
		wantPushedNil bool
		wantNeedsCfg  bool
		wantEventKind satPingEventKind
		wantEventBoot string
		wantEventMiss int
	}{
		{
			name: "error below maxMissed emits no event",
			prev: satState{
				cfg: satCfg, healthy: true, everHealthy: true, healthyStreak: 3, missed: 0,
				epoch: 5, bootID: "b1", pushed: prevPushed,
			},
			oc:            pingOutcome{name: "sched-1", err: errors.New("eof")},
			maxMissed:     2,
			wantHealthy:   true,
			wantMissed:    1,
			wantStreak:    0,
			wantEpoch:     5,
			wantBootID:    "b1",
			wantPushedNil: false,
			wantEventKind: satPingEventNone,
		},
		{
			name: "error hitting maxMissed transitions healthy to unreachable and emits event",
			prev: satState{
				cfg: satCfg, healthy: true, everHealthy: true, healthyStreak: 1, missed: 1,
				epoch: 5, bootID: "b1", pushed: prevPushed,
			},
			oc:            pingOutcome{name: "sched-1", err: errors.New("timeout")},
			maxMissed:     2,
			wantHealthy:   false,
			wantMissed:    2,
			wantStreak:    0,
			wantEpoch:     5,
			wantBootID:    "b1",
			wantPushedNil: false,
			wantEventKind: satPingEventUnreachable,
			wantEventMiss: 2,
		},
		{
			name: "subsequent error while already unhealthy emits no duplicate unreachable event",
			prev: satState{
				cfg: satCfg, healthy: false, everHealthy: true, missed: 2,
				epoch: 5, bootID: "b1", pushed: prevPushed,
			},
			oc:            pingOutcome{name: "sched-1", err: errors.New("timeout")},
			maxMissed:     2,
			wantHealthy:   false,
			wantMissed:    3,
			wantStreak:    0,
			wantEpoch:     5,
			wantBootID:    "b1",
			wantPushedNil: false,
			wantEventKind: satPingEventNone,
		},
		{
			name: "recovery from unhealthy clears pushed without resetting epoch",
			prev: satState{
				cfg: satCfg, healthy: false, everHealthy: true, missed: 3,
				epoch: 5, bootID: "b1", pushed: prevPushed,
			},
			oc: pingOutcome{
				name: "sched-1",
				resp: rpc.PingResponse{BootID: "b1", ConfigHash: "h-1", LeaderEpoch: 2, SchedulerEpoch: 5},
			},
			maxMissed:     2,
			wantHealthy:   true,
			wantMissed:    0,
			wantStreak:    1,
			wantEpoch:     5,
			wantBootID:    "b1",
			wantPushedNil: true,
			wantEventKind: satPingEventNone,
		},
		{
			name: "restart detected via changed bootID resets epoch and clears pushed",
			prev: satState{
				cfg: satCfg, healthy: true, everHealthy: true, healthyStreak: 4,
				epoch: 5, bootID: "b1", configHash: "h-1", pushed: prevPushed,
			},
			oc: pingOutcome{
				name: "sched-1",
				resp: rpc.PingResponse{BootID: "b2", ConfigHash: "h-1", LeaderEpoch: 2, SchedulerEpoch: 5},
			},
			maxMissed:     2,
			wantHealthy:   true,
			wantMissed:    0,
			wantStreak:    5,
			wantEpoch:     0,
			wantBootID:    "b2",
			wantPushedNil: true,
			wantEventKind: satPingEventRestarted,
			wantEventBoot: "b2",
		},
		{
			name: "restart detected via empty configHash when previously pushed",
			prev: satState{
				cfg: satCfg, healthy: true, everHealthy: true, healthyStreak: 4,
				epoch: 5, bootID: "b1", configHash: "h-1", pushed: prevPushed,
			},
			oc: pingOutcome{
				name: "sched-1",
				resp: rpc.PingResponse{BootID: "", ConfigHash: "", LeaderEpoch: 0, SchedulerEpoch: 0},
			},
			maxMissed:     2,
			wantHealthy:   true,
			wantMissed:    0,
			wantStreak:    5,
			wantEpoch:     0,
			wantBootID:    "b1",
			wantPushedNil: true,
			wantEventKind: satPingEventRestarted,
			wantEventBoot: "",
		},
		{
			name: "steady-state healthy ping preserves pushed and epoch and updates needsConfig",
			prev: satState{
				cfg: satCfg, healthy: true, everHealthy: true, healthyStreak: 2,
				epoch: 5, bootID: "b1", configHash: "h-1", pushed: prevPushed,
			},
			oc: pingOutcome{
				name: "sched-1",
				resp: rpc.PingResponse{BootID: "b1", ConfigHash: "h-1", LeaderEpoch: 2, SchedulerEpoch: 5, NeedsConfig: true},
			},
			maxMissed:     2,
			wantHealthy:   true,
			wantMissed:    0,
			wantStreak:    3,
			wantEpoch:     5,
			wantBootID:    "b1",
			wantPushedNil: false,
			wantNeedsCfg:  true,
			wantEventKind: satPingEventNone,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := applySatellitePingOutcome(tc.prev, tc.oc, tc.maxMissed, now)
			got := res.state
			if got.healthy != tc.wantHealthy || got.missed != tc.wantMissed ||
				got.healthyStreak != tc.wantStreak || got.epoch != tc.wantEpoch ||
				got.bootID != tc.wantBootID || (got.pushed == nil) != tc.wantPushedNil ||
				got.needsConfig != tc.wantNeedsCfg {
				t.Fatalf("unexpected state: got=%+v", got)
			}
			if res.event.kind != tc.wantEventKind || res.event.bootID != tc.wantEventBoot || res.event.missed != tc.wantEventMiss {
				t.Fatalf("unexpected event: got=%+v", res.event)
			}
		})
	}
}

func TestRealmAncestorsAndHasServingScheduler(t *testing.T) {
	hierCfg := &config.CompiledConfig{
		DefaultRealm: "Europe",
		Realms: map[string]domain.Realm{
			"All":    {Name: "All", RealmMembers: []string{"Europe", "US"}},
			"Europe": {Name: "Europe", RealmMembers: []string{"France"}},
			"France": {Name: "France", RealmMembers: []string{"Paris"}},
			"Paris":  {Name: "Paris"},
			"US":     {Name: "US"},
		},
	}
	cyclicCfg := &config.CompiledConfig{
		DefaultRealm: "All",
		Realms: map[string]domain.Realm{
			"A": {Name: "A", RealmMembers: []string{"B"}},
			"B": {Name: "B", RealmMembers: []string{"A"}},
		},
	}

	t.Run("realmAncestors", func(t *testing.T) {
		tests := []struct {
			name   string
			cfg    *config.CompiledConfig
			realm  string
			wantIn []string
			wantNo []string
		}{
			{
				name:   "nil config defaults to All",
				cfg:    nil,
				realm:  "",
				wantIn: []string{"All"},
				wantNo: []string{"Europe"},
			},
			{
				name:   "empty realm uses cfg.DefaultRealm",
				cfg:    hierCfg,
				realm:  "",
				wantIn: []string{"Europe", "All"},
				wantNo: []string{"France", "US"},
			},
			{
				name:   "multi-level descendant includes full ancestor chain",
				cfg:    hierCfg,
				realm:  "Paris",
				wantIn: []string{"Paris", "France", "Europe", "All"},
				wantNo: []string{"US"},
			},
			{
				name:   "sibling realm excludes disjoint sibling and its children",
				cfg:    hierCfg,
				realm:  "US",
				wantIn: []string{"US", "All"},
				wantNo: []string{"Europe", "France", "Paris"},
			},
			{
				name:   "cyclic realm graph terminates cleanly",
				cfg:    cyclicCfg,
				realm:  "A",
				wantIn: []string{"A", "B", "All"},
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				got := realmAncestors(tc.cfg, tc.realm)
				for _, r := range tc.wantIn {
					if !got[r] {
						t.Fatalf("expected ancestor %q in %v", r, got)
					}
				}
				for _, r := range tc.wantNo {
					if got[r] {
						t.Fatalf("did not expect %q in ancestors %v", r, got)
					}
				}
			})
		}
	})

	t.Run("hasServingScheduler", func(t *testing.T) {
		sats := map[string]satState{
			"sched-eu": {cfg: domain.SatelliteConfig{Name: "sched-eu", Role: domain.RoleScheduler, Realm: "Europe"}, healthy: true, active: true},
			"sched-us": {cfg: domain.SatelliteConfig{Name: "sched-us", Role: domain.RoleScheduler, Realm: "US"}, healthy: false, active: true},
			"pol-fr":   {cfg: domain.SatelliteConfig{Name: "pol-fr", Role: domain.RolePoller, Realm: "France"}, healthy: true, active: true},
		}
		isHealthyActive := func(s satState) bool { return s.healthy && s.active }

		if !hasServingScheduler(sats, hierCfg, "Paris", isHealthyActive) {
			t.Fatal("expected Europe scheduler to serve descendant realm Paris")
		}
		if hasServingScheduler(sats, hierCfg, "US", isHealthyActive) {
			t.Fatal("expected no healthy serving scheduler for US (Europe is disjoint, sched-us is unhealthy)")
		}
		if hasServingScheduler(sats, hierCfg, "All", isHealthyActive) {
			t.Fatal("expected child realm Europe not to serve parent realm All")
		}
	})
}

func TestEvaluateFailover(t *testing.T) {
	hierCfg := &config.CompiledConfig{
		DefaultRealm: "Europe",
		Realms: map[string]domain.Realm{
			"Europe": {Name: "Europe", RealmMembers: []string{"France"}},
			"France": {Name: "France"},
			"US":     {Name: "US"},
		},
	}
	pushedMarker := &pushedConfig{hash: "h1"}

	tests := []struct {
		name           string
		cfg            *config.CompiledConfig
		sats           map[string]satState
		maxMissed      int
		wantActive     map[string]bool
		wantDemoted    []string
		wantPromoted   []string
		wantReachDem   []string
		wantEventCount int
	}{
		{
			name: "boot tick below maxMissed avoids premature failover",
			sats: map[string]satState{
				"s1": {cfg: domain.SatelliteConfig{Name: "s1", Role: domain.RoleScheduler, Realm: "All"}, active: true, healthy: false, everHealthy: false, missed: 1},
				"sp": {cfg: domain.SatelliteConfig{Name: "sp", Role: domain.RoleScheduler, Realm: "All", Spare: true}, active: false, healthy: true, everHealthy: true},
			},
			maxMissed:      2,
			wantActive:     map[string]bool{"s1": true, "sp": false},
			wantEventCount: 0,
		},
		{
			name: "primary reaches maxMissed promotes spare and demotes primary",
			sats: map[string]satState{
				"s1": {cfg: domain.SatelliteConfig{Name: "s1", Role: domain.RoleScheduler, Realm: "All"}, active: true, healthy: false, everHealthy: false, missed: 2, pushed: pushedMarker},
				"sp": {cfg: domain.SatelliteConfig{Name: "sp", Role: domain.RoleScheduler, Realm: "All", Spare: true}, active: false, healthy: true, everHealthy: true, pushed: pushedMarker},
			},
			maxMissed:      2,
			wantActive:     map[string]bool{"s1": false, "sp": true},
			wantDemoted:    []string{"s1"},
			wantPromoted:   []string{"sp"},
			wantReachDem:   nil,
			wantEventCount: 2,
		},
		{
			name: "failback hysteresis tick 1 holds spare active",
			sats: map[string]satState{
				"s1": {cfg: domain.SatelliteConfig{Name: "s1", Role: domain.RoleScheduler, Realm: "All"}, active: false, healthy: true, everHealthy: true, healthyStreak: 1},
				"sp": {cfg: domain.SatelliteConfig{Name: "sp", Role: domain.RoleScheduler, Realm: "All", Spare: true}, active: true, healthy: true, everHealthy: true},
			},
			maxMissed:      2,
			wantActive:     map[string]bool{"s1": false, "sp": true},
			wantEventCount: 0,
		},
		{
			name: "failback hysteresis tick 2 promotes primary and marks reachable spare for Phase 1 drain",
			sats: map[string]satState{
				"s1": {cfg: domain.SatelliteConfig{Name: "s1", Role: domain.RoleScheduler, Realm: "All"}, active: false, healthy: true, everHealthy: true, healthyStreak: primaryFailbackHysteresis},
				"sp": {cfg: domain.SatelliteConfig{Name: "sp", Role: domain.RoleScheduler, Realm: "All", Spare: true}, active: true, healthy: true, everHealthy: true},
			},
			maxMissed:      2,
			wantActive:     map[string]bool{"s1": true, "sp": false},
			wantDemoted:    []string{"sp"},
			wantPromoted:   []string{"s1"},
			wantReachDem:   []string{"sp"},
			wantEventCount: 2,
		},
		{
			name: "spare promotion hysteresis prefers already-active spare over alphabetically earlier inactive spare",
			sats: map[string]satState{
				"p1":  {cfg: domain.SatelliteConfig{Name: "p1", Role: domain.RoleScheduler, Realm: "All"}, active: true, healthy: false, everHealthy: true, missed: 2},
				"p2":  {cfg: domain.SatelliteConfig{Name: "p2", Role: domain.RoleScheduler, Realm: "All"}, active: true, healthy: true, everHealthy: true, healthyStreak: 3},
				"sp1": {cfg: domain.SatelliteConfig{Name: "sp1", Role: domain.RoleScheduler, Realm: "All", Spare: true}, active: false, healthy: true, everHealthy: true},
				"sp2": {cfg: domain.SatelliteConfig{Name: "sp2", Role: domain.RoleScheduler, Realm: "All", Spare: true}, active: true, healthy: true, everHealthy: true},
			},
			maxMissed:      2,
			wantActive:     map[string]bool{"p1": false, "p2": true, "sp1": false, "sp2": true},
			wantDemoted:    []string{"p1"},
			wantEventCount: 1,
		},
		{
			name: "all-spare pool promotes exactly one healthy spare",
			sats: map[string]satState{
				"sp1": {cfg: domain.SatelliteConfig{Name: "sp1", Role: domain.RoleScheduler, Realm: "All", Spare: true}, active: false, healthy: true},
				"sp2": {cfg: domain.SatelliteConfig{Name: "sp2", Role: domain.RoleScheduler, Realm: "All", Spare: true}, active: false, healthy: true},
			},
			maxMissed:      2,
			wantActive:     map[string]bool{"sp1": true, "sp2": false},
			wantPromoted:   []string{"sp1"},
			wantEventCount: 1,
		},
		{
			name: "sole scheduler in disjoint sibling realm is NOT demoted when sibling is healthy",
			cfg:  hierCfg,
			sats: map[string]satState{
				"sched-eu": {cfg: domain.SatelliteConfig{Name: "sched-eu", Role: domain.RoleScheduler, Realm: "Europe"}, active: true, healthy: false, everHealthy: true, missed: 4},
				"sched-us": {cfg: domain.SatelliteConfig{Name: "sched-us", Role: domain.RoleScheduler, Realm: "US"}, active: true, healthy: true, everHealthy: true},
			},
			maxMissed:      2,
			wantActive:     map[string]bool{"sched-eu": true, "sched-us": true},
			wantEventCount: 0,
		},
		{
			name: "parent realm scheduler is NOT demoted when only child realm scheduler is healthy",
			cfg:  hierCfg,
			sats: map[string]satState{
				"sched-eu": {cfg: domain.SatelliteConfig{Name: "sched-eu", Role: domain.RoleScheduler, Realm: "Europe"}, active: true, healthy: false, everHealthy: true, missed: 4},
				"sched-fr": {cfg: domain.SatelliteConfig{Name: "sched-fr", Role: domain.RoleScheduler, Realm: "France"}, active: true, healthy: true, everHealthy: true},
			},
			maxMissed:      2,
			wantActive:     map[string]bool{"sched-eu": true, "sched-fr": true},
			wantEventCount: 0,
		},
		{
			name: "child realm scheduler IS demoted when parent realm scheduler is healthy",
			cfg:  hierCfg,
			sats: map[string]satState{
				"sched-eu": {cfg: domain.SatelliteConfig{Name: "sched-eu", Role: domain.RoleScheduler, Realm: "Europe"}, active: true, healthy: true, everHealthy: true},
				"sched-fr": {cfg: domain.SatelliteConfig{Name: "sched-fr", Role: domain.RoleScheduler, Realm: "France"}, active: true, healthy: false, everHealthy: true, missed: 3},
			},
			maxMissed:      2,
			wantActive:     map[string]bool{"sched-eu": true, "sched-fr": false},
			wantDemoted:    []string{"sched-fr"},
			wantEventCount: 1,
		},
		{
			name: "non-scheduler sole poller IS demoted when unhealthy",
			sats: map[string]satState{
				"pol-1": {cfg: domain.SatelliteConfig{Name: "pol-1", Role: domain.RolePoller, Realm: "All"}, active: true, healthy: false, everHealthy: true, missed: 3},
			},
			maxMissed:      2,
			wantActive:     map[string]bool{"pol-1": false},
			wantEventCount: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			next, tr, events := evaluateFailover(tc.sats, tc.cfg, tc.maxMissed)
			for name, wantAct := range tc.wantActive {
				if next[name].active != wantAct {
					t.Errorf("%s active = %v, want %v", name, next[name].active, wantAct)
				}
				if tc.sats[name].active != wantAct && next[name].pushed != nil {
					t.Errorf("%s changed active state but pushed marker was not cleared", name)
				}
			}
			if !slices.Equal(tr.demotedScheds, tc.wantDemoted) {
				t.Errorf("demotedScheds = %v, want %v", tr.demotedScheds, tc.wantDemoted)
			}
			if !slices.Equal(tr.promotedScheds, tc.wantPromoted) {
				t.Errorf("promotedScheds = %v, want %v", tr.promotedScheds, tc.wantPromoted)
			}
			if !slices.Equal(tr.reachableDemotedScheds, tc.wantReachDem) {
				t.Errorf("reachableDemotedScheds = %v, want %v", tr.reachableDemotedScheds, tc.wantReachDem)
			}
			if len(events) != tc.wantEventCount {
				t.Errorf("len(events) = %d, want %d (%+v)", len(events), tc.wantEventCount, events)
			}
		})
	}
}

func TestAssignSchedulerEpochs(t *testing.T) {
	tests := []struct {
		name         string
		currentEpoch int64
		failover     failoverTransition
		sats         map[string]satState
		wantEpoch    int64
		wantSchedEp  map[string]int64
		wantUpdated  map[string]int64
	}{
		{
			name:         "steady state leaves epoch unchanged",
			currentEpoch: 5,
			sats: map[string]satState{
				"s1":   {cfg: domain.SatelliteConfig{Name: "s1", Role: domain.RoleScheduler}, healthy: true, epoch: 5, schedEpoch: 5},
				"pol1": {cfg: domain.SatelliteConfig{Name: "pol1", Role: domain.RolePoller}, healthy: true, epoch: 0, needsConfig: true},
			},
			wantEpoch:   5,
			wantSchedEp: map[string]int64{"s1": 5, "pol1": 0},
			wantUpdated: nil,
		},
		{
			name:         "failover bumps only involved schedulers including unhealthy demoted",
			currentEpoch: 3,
			failover:     failoverTransition{demotedScheds: []string{"s-lyon"}, promotedScheds: []string{"s-spare"}},
			sats: map[string]satState{
				"s-lyon":  {cfg: domain.SatelliteConfig{Name: "s-lyon", Role: domain.RoleScheduler}, healthy: false, epoch: 3},
				"s-spare": {cfg: domain.SatelliteConfig{Name: "s-spare", Role: domain.RoleScheduler}, healthy: true, epoch: 3},
				"s-paris": {cfg: domain.SatelliteConfig{Name: "s-paris", Role: domain.RoleScheduler}, healthy: true, epoch: 1},
			},
			wantEpoch:   4,
			wantSchedEp: map[string]int64{"s-lyon": 4, "s-spare": 4, "s-paris": 1},
			wantUpdated: map[string]int64{"s-lyon": 4, "s-spare": 4},
		},
		{
			name:         "out-of-step triggers epoch=0, needsConfig, and schedEpoch>epoch",
			currentEpoch: 10,
			sats: map[string]satState{
				"s-new":   {cfg: domain.SatelliteConfig{Name: "s-new", Role: domain.RoleScheduler}, healthy: true, epoch: 0},
				"s-needs": {cfg: domain.SatelliteConfig{Name: "s-needs", Role: domain.RoleScheduler}, healthy: true, epoch: 9, needsConfig: true},
				"s-ahead": {cfg: domain.SatelliteConfig{Name: "s-ahead", Role: domain.RoleScheduler}, healthy: true, epoch: 9, schedEpoch: 10},
				"s-down":  {cfg: domain.SatelliteConfig{Name: "s-down", Role: domain.RoleScheduler}, healthy: false, epoch: 0, needsConfig: true},
				"s-ok":    {cfg: domain.SatelliteConfig{Name: "s-ok", Role: domain.RoleScheduler}, healthy: true, epoch: 8, schedEpoch: 8},
			},
			wantEpoch:   11,
			wantSchedEp: map[string]int64{"s-new": 11, "s-needs": 11, "s-ahead": 11, "s-down": 0, "s-ok": 8},
			wantUpdated: map[string]int64{"s-new": 11, "s-needs": 11, "s-ahead": 11},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := assignSchedulerEpochs(tc.sats, tc.currentEpoch, tc.failover)
			if res.schedulerEpoch != tc.wantEpoch {
				t.Fatalf("schedulerEpoch = %d, want %d", res.schedulerEpoch, tc.wantEpoch)
			}
			for name, wantEp := range tc.wantSchedEp {
				if got := res.satellites[name].epoch; got != wantEp {
					t.Errorf("%s epoch = %d, want %d", name, got, wantEp)
				}
			}
			if res.satellites["s-needs"].needsConfig {
				t.Errorf("expected s-needs.needsConfig cleared after epoch assignment")
			}
			if len(res.updated) != len(tc.wantUpdated) {
				t.Fatalf("updated = %v, want %v", res.updated, tc.wantUpdated)
			}
			for k, v := range tc.wantUpdated {
				if res.updated[k] != v {
					t.Errorf("updated[%s] = %d, want %d", k, res.updated[k], v)
				}
			}
		})
	}
}

func TestActiveSatellitesByRole(t *testing.T) {
	hierCfg := &config.CompiledConfig{
		DefaultRealm: "Europe",
		Realms: map[string]domain.Realm{
			"Europe": {Name: "Europe", RealmMembers: []string{"France"}},
			"France": {Name: "France"},
			"US":     {Name: "US"},
		},
	}

	tests := []struct {
		name      string
		role      domain.DaemonRole
		sats      map[string]satState
		wantNames []string
	}{
		{
			name: "retains unreachable sole scheduler in disjoint realm while dropping one covered by ancestor",
			role: domain.RoleScheduler,
			sats: map[string]satState{
				"sched-eu": {cfg: domain.SatelliteConfig{Name: "sched-eu", Role: domain.RoleScheduler, Realm: "Europe"}, active: true, healthy: true},
				"sched-fr": {cfg: domain.SatelliteConfig{Name: "sched-fr", Role: domain.RoleScheduler, Realm: "France"}, active: true, healthy: false},
				"sched-us": {cfg: domain.SatelliteConfig{Name: "sched-us", Role: domain.RoleScheduler, Realm: "US"}, active: true, healthy: false},
			},
			wantNames: []string{"sched-eu", "sched-us"},
		},
		{
			name: "non-scheduler returns only healthy active when at least one is healthy",
			role: domain.RolePoller,
			sats: map[string]satState{
				"pol-1": {cfg: domain.SatelliteConfig{Name: "pol-1", Role: domain.RolePoller, Realm: "All"}, active: true, healthy: true},
				"pol-2": {cfg: domain.SatelliteConfig{Name: "pol-2", Role: domain.RolePoller, Realm: "All"}, active: true, healthy: false},
			},
			wantNames: []string{"pol-1"},
		},
		{
			name: "non-scheduler falls back to active unhealthy when none is healthy",
			role: domain.RolePoller,
			sats: map[string]satState{
				"pol-b": {cfg: domain.SatelliteConfig{Name: "pol-b", Role: domain.RolePoller, Realm: "All"}, active: true, healthy: false},
				"pol-a": {cfg: domain.SatelliteConfig{Name: "pol-a", Role: domain.RolePoller, Realm: "All"}, active: true, healthy: false},
				"pol-c": {cfg: domain.SatelliteConfig{Name: "pol-c", Role: domain.RolePoller, Realm: "All"}, active: false, healthy: false},
			},
			wantNames: []string{"pol-a", "pol-b"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := activeSatellitesByRole(tc.sats, hierCfg, tc.role)
			names := make([]string, len(got))
			for i, sc := range got {
				names[i] = sc.Name
			}
			if !slices.Equal(names, tc.wantNames) {
				t.Fatalf("got %v, want %v", names, tc.wantNames)
			}
		})
	}
}

func TestPeerURLConfigAndSplitPeerAddress(t *testing.T) {
	tests := []struct {
		name               string
		cfg                peerURLConfig
		peerName           string
		address            string
		port               int
		wantBaseURL        string
		wantEndpointScheme string
	}{
		{
			name:               "plain http default",
			cfg:                peerURLConfig{tlsEnabled: false},
			peerName:           "sched-1",
			address:            "10.0.0.1",
			port:               7768,
			wantBaseURL:        "http://10.0.0.1:7768",
			wantEndpointScheme: "",
		},
		{
			name:               "tls enabled default",
			cfg:                peerURLConfig{tlsEnabled: true},
			peerName:           "sched-1",
			address:            "10.0.0.1",
			port:               7768,
			wantBaseURL:        "https://10.0.0.1:7768",
			wantEndpointScheme: "https",
		},
		{
			name:               "per-peer override beats tls default",
			cfg:                peerURLConfig{tlsEnabled: true, peerSchemes: map[string]string{"sched-1": "http"}},
			peerName:           "sched-1",
			address:            "10.0.0.1",
			port:               7768,
			wantBaseURL:        "http://10.0.0.1:7768",
			wantEndpointScheme: "http",
		},
		{
			name:               "explicit address scheme preserves separate port",
			cfg:                peerURLConfig{tlsEnabled: true},
			peerName:           "broker-1",
			address:            "http://10.0.0.5",
			port:               7772,
			wantBaseURL:        "http://10.0.0.5:7772",
			wantEndpointScheme: "http",
		},
		{
			name:               "explicit address scheme with embedded port overrides port",
			cfg:                peerURLConfig{tlsEnabled: false},
			peerName:           "broker-1",
			address:            "https://broker.local:8443",
			port:               7772,
			wantBaseURL:        "https://broker.local:8443",
			wantEndpointScheme: "https",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.baseURL(tc.peerName, tc.address, tc.port); got != tc.wantBaseURL {
				t.Errorf("baseURL = %q, want %q", got, tc.wantBaseURL)
			}
			if got := tc.cfg.endpointSchemeFor(tc.peerName, tc.address); got != tc.wantEndpointScheme {
				t.Errorf("endpointSchemeFor = %q, want %q", got, tc.wantEndpointScheme)
			}
		})
	}
}

func TestBuildPeerDirectoryAndPhase1DemoteJobs(t *testing.T) {
	urls := peerURLConfig{tlsEnabled: false}
	hostRoutes := map[string]string{"h1": "http://10.0.0.10:7768"}
	hostedRealms := map[string][]string{"sched-1": {"Europe", "France"}}
	sats := map[string]satState{
		"sched-1": {
			cfg: domain.SatelliteConfig{Name: "sched-1", Role: domain.RoleScheduler, Realm: "Europe", Address: "10.0.0.10", Port: 7768, Modules: []string{"m1"}},
			// Unreachable but everHealthy sole scheduler remains Active in PeerDirectory.
			active: true, healthy: false, everHealthy: true, epoch: 4,
		},
		"sched-2": {
			cfg:    domain.SatelliteConfig{Name: "sched-2", Role: domain.RoleScheduler, Realm: "US", Address: "10.0.0.11", Port: 7768},
			active: false, healthy: true, everHealthy: true, epoch: 3, schedEpoch: 5,
		},
		"brk-b": {
			cfg:    domain.SatelliteConfig{Name: "brk-b", Role: domain.RoleBroker, Realm: "All", Address: "10.0.0.21", Port: 7772},
			active: true, healthy: true,
		},
		"brk-a": {
			cfg:    domain.SatelliteConfig{Name: "brk-a", Role: domain.RoleBroker, Realm: "All", Address: "10.0.0.20", Port: 7772},
			active: true, healthy: true,
		},
		"pol-1": {
			cfg:    domain.SatelliteConfig{Name: "pol-1", Role: domain.RolePoller, Realm: "All", Address: "10.0.0.30", Port: 7771},
			active: true, healthy: true,
		},
	}
	arbs := map[string]satState{
		"arb-2": {
			cfg:    domain.SatelliteConfig{Name: "arb-2", Role: domain.RoleArbiter, Realm: "All", Address: "10.0.0.2", Port: 7770, Spare: true},
			active: false, healthy: true, leaderEpoch: 2, schedEpoch: 4,
		},
	}

	dir := buildPeerDirectory(peerDirInput{
		selfName:       "arb-1",
		selfAddress:    "10.0.0.1",
		selfPort:       7770,
		selfActive:     true,
		urls:           urls,
		arbiters:       arbs,
		satellites:     sats,
		hostRoutes:     hostRoutes,
		hostedRealms:   hostedRealms,
		leaderEpoch:    7,
		schedulerEpoch: 9,
	})

	if dir.ArbiterURL != "http://10.0.0.1:7770" {
		t.Fatalf("ArbiterURL = %q", dir.ArbiterURL)
	}
	if dir.BrokerURL != "http://10.0.0.20:7772" {
		t.Fatalf("expected alphabetically first active healthy broker brk-a, got %q", dir.BrokerURL)
	}
	if len(dir.Arbiters) != 2 || dir.Arbiters[0].Name != "arb-1" || dir.Arbiters[1].Name != "arb-2" {
		t.Fatalf("unexpected sorted arbiters: %+v", dir.Arbiters)
	}
	if len(dir.Schedulers) != 2 || !dir.Schedulers[0].Active || dir.Schedulers[0].SchedulerEpoch != 4 ||
		!slices.Equal(dir.Schedulers[0].HostedRealms, []string{"Europe", "France"}) {
		t.Fatalf("unexpected schedulers: %+v", dir.Schedulers)
	}

	// Mutating returned HostRoutes must not mutate input map.
	dir.HostRoutes["h1"] = "mutated"
	if hostRoutes["h1"] != "http://10.0.0.10:7768" {
		t.Fatal("buildPeerDirectory did not clone HostRoutes")
	}

	// schedulerPeers strips HostRoutes and zeroes Broker epochs without mutating original dir.
	sp := schedulerPeers(dir)
	if len(sp.HostRoutes) != 0 || sp.BrokerURL != dir.BrokerURL || len(sp.Brokers) != 2 {
		t.Fatalf("unexpected schedulerPeers: %+v", sp)
	}
	for _, b := range sp.Brokers {
		if b.LeaderEpoch != 0 || b.SchedulerEpoch != 0 {
			t.Fatalf("expected schedulerPeers broker epochs zeroed, got %+v", b)
		}
	}
	if dir.Brokers[0].LeaderEpoch != 7 || dir.Brokers[0].SchedulerEpoch != 9 {
		t.Fatalf("schedulerPeers mutated original PeerDirectory brokers: %+v", dir.Brokers)
	}

	// Phase 1 demote jobs only include healthy schedulers and use max(epoch, schedEpoch, 1).
	demoteJobs := buildPhase1DemoteJobs([]string{"sched-1", "sched-2", "missing"}, sats, "cfg-h", dir, 15*time.Second, 7, urls)
	if len(demoteJobs) != 1 || demoteJobs[0].name != "sched-2" ||
		demoteJobs[0].req.Active || !demoteJobs[0].req.Drain ||
		demoteJobs[0].req.SchedulerEpoch != 5 || demoteJobs[0].req.LeaderEpoch != 7 {
		t.Fatalf("unexpected Phase 1 demoteJobs: %+v", demoteJobs)
	}
}

func TestComputeHostOwnershipDiff(t *testing.T) {
	tests := []struct {
		name       string
		prev       map[string]string
		next       map[string]string
		wantGained map[string]bool
		wantLost   map[string]bool
		wantLostTo map[string]map[string]bool
	}{
		{
			name:       "unchanged returns nil maps",
			prev:       map[string]string{"h1": "s1", "h2": "s2"},
			next:       map[string]string{"h1": "s1", "h2": "s2"},
			wantGained: nil,
			wantLost:   nil,
			wantLostTo: nil,
		},
		{
			name:       "initial assignment marks only gainers",
			prev:       nil,
			next:       map[string]string{"h1": "s1", "h2": "s2"},
			wantGained: map[string]bool{"s1": true, "s2": true},
		},
		{
			name:       "migration records gainer, loser, and lostTo edge",
			prev:       map[string]string{"h1": "s1", "h2": "s1", "h3": "s3"},
			next:       map[string]string{"h1": "s1", "h2": "s2", "h3": "s3"},
			wantGained: map[string]bool{"s2": true},
			wantLost:   map[string]bool{"s1": true},
			wantLostTo: map[string]map[string]bool{"s1": {"s2": true}},
		},
		{
			name:     "deleted host records loser without lostTo",
			prev:     map[string]string{"h1": "s1", "h2": "s2"},
			next:     map[string]string{"h1": "s1"},
			wantLost: map[string]bool{"s2": true},
		},
		{
			name:       "bidirectional swap records both gainers, losers, and lostTo",
			prev:       map[string]string{"h1": "s1", "h2": "s2"},
			next:       map[string]string{"h1": "s2", "h2": "s1"},
			wantGained: map[string]bool{"s1": true, "s2": true},
			wantLost:   map[string]bool{"s1": true, "s2": true},
			wantLostTo: map[string]map[string]bool{"s1": {"s2": true}, "s2": {"s1": true}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			diff := computeHostOwnershipDiff(tc.prev, tc.next)
			if len(diff.gainedScheds) != len(tc.wantGained) {
				t.Fatalf("gained = %v, want %v", diff.gainedScheds, tc.wantGained)
			}
			for k, v := range tc.wantGained {
				if diff.gainedScheds[k] != v {
					t.Errorf("gained[%s] = %v, want %v", k, diff.gainedScheds[k], v)
				}
			}
			if len(diff.lostScheds) != len(tc.wantLost) {
				t.Fatalf("lost = %v, want %v", diff.lostScheds, tc.wantLost)
			}
			for k, v := range tc.wantLost {
				if diff.lostScheds[k] != v {
					t.Errorf("lost[%s] = %v, want %v", k, diff.lostScheds[k], v)
				}
			}
			if len(diff.lostTo) != len(tc.wantLostTo) {
				t.Fatalf("lostTo = %v, want %v", diff.lostTo, tc.wantLostTo)
			}
			for loser, targets := range tc.wantLostTo {
				for gainer, v := range targets {
					if diff.lostTo[loser][gainer] != v {
						t.Errorf("lostTo[%s][%s] = %v, want %v", loser, gainer, diff.lostTo[loser][gainer], v)
					}
				}
			}
		})
	}
}

func TestPlanPhase2Jobs(t *testing.T) {
	cfg := &config.CompiledConfig{Hash: "cfg-v2"}
	urls := peerURLConfig{tlsEnabled: false}
	satPeers := rpc.PeerDirectory{ArbiterURL: "http://127.0.0.1:7770", BrokerURL: "http://127.0.0.1:7772"}
	fullPeers := satPeers
	fullPeers.HostRoutes = map[string]string{"h1": "http://10.0.0.1:7768", "h2": "http://10.0.0.2:7768"}
	bundle := peerDirBundle{
		hostRoutes:         fullPeers.HostRoutes,
		fullPeers:          fullPeers,
		satellitePeers:     satPeers,
		fullPeersHash:      "hash-full",
		satellitePeersHash: "hash-sat",
		schedulerPeersHash: "hash-sched",
	}

	t.Run("classifies phase2a, phase2b, and phase2c with role-scoped peers", func(t *testing.T) {
		sliceCalls := 0
		sats := map[string]satState{
			"sched-gain": {
				cfg:    domain.SatelliteConfig{Name: "sched-gain", Role: domain.RoleScheduler, Address: "10.0.0.1", Port: 7768},
				active: true, healthy: true, epoch: 4,
			},
			"sched-lose": {
				cfg:    domain.SatelliteConfig{Name: "sched-lose", Role: domain.RoleScheduler, Address: "10.0.0.2", Port: 7768},
				active: true, healthy: true, epoch: 4,
				// Already has matching pushedConfig, but rebalance MUST force a push.
				configHash: "cfg-v2",
				pushed:     &pushedConfig{hash: "cfg-v2", peersHash: "hash-sched", active: true, leaderEpoch: 3, schedEpoch: 4},
			},
			"sched-both": {
				cfg:    domain.SatelliteConfig{Name: "sched-both", Role: domain.RoleScheduler, Address: "10.0.0.3", Port: 7768},
				active: true, healthy: true, epoch: 4,
			},
			"sched-demoted": {
				cfg:    domain.SatelliteConfig{Name: "sched-demoted", Role: domain.RoleScheduler, Address: "10.0.0.4", Port: 7768},
				active: false, healthy: true, epoch: 4,
			},
			"pol-1": {
				cfg:    domain.SatelliteConfig{Name: "pol-1", Role: domain.RolePoller, Address: "10.0.0.5", Port: 7771},
				active: true, healthy: true,
			},
			"recv-1": {
				cfg:    domain.SatelliteConfig{Name: "recv-1", Role: domain.RoleReceiver, Address: "10.0.0.6", Port: 7773},
				active: true, healthy: true,
			},
			"brk-1": {
				cfg:    domain.SatelliteConfig{Name: "brk-1", Role: domain.RoleBroker, Address: "10.0.0.7", Port: 7772},
				active: true, healthy: true,
			},
		}

		plan := planPhase2Jobs(phase2PlanInput{
			cfg:            cfg,
			satellites:     sats,
			prevHostOwners: map[string]string{"h1": "sched-lose", "h2": "sched-both", "h3": "sched-lose"},
			newHostOwners:  map[string]string{"h1": "sched-gain", "h2": "sched-gain", "h3": "sched-both"},
			peers:          bundle,
			hbLeaseTTL:     15 * time.Second,
			leaderEpoch:    3,
			schedEpoch:     4,
			singleInstance: true,
			urls:           urls,
			buildSlices: func() map[string]domain.RealmConfigSlice {
				sliceCalls++
				return map[string]domain.RealmConfigSlice{
					"sched-gain": {SchedulerName: "sched-gain", Hosts: []domain.Host{{Name: "h1"}, {Name: "h2"}}},
					"sched-lose": {SchedulerName: "sched-lose"},
					"sched-both": {SchedulerName: "sched-both", Hosts: []domain.Host{{Name: "h3"}}},
				}
			},
		})

		if sliceCalls != 1 {
			t.Fatalf("expected buildSlices called once lazily, got %d", sliceCalls)
		}
		if len(plan.phase2a) != 1 || plan.phase2a[0].name != "sched-gain" || plan.phase2a[0].req.Slice == nil {
			t.Fatalf("expected only sched-gain in phase2a with slice, got %+v", plan.phase2a)
		}
		if len(plan.phase2a[0].req.Peers.HostRoutes) != 0 || plan.phase2a[0].want.peersHash != "hash-sched" {
			t.Fatalf("expected scheduler to get stripped peers & schedulerPeersHash, got %+v", plan.phase2a[0])
		}
		if plan.phase2a[0].req.SoleScheduler {
			t.Fatalf("expected SoleScheduler=false when multiple schedulers exist")
		}

		got2b := make(map[string]pushJob, len(plan.phase2b))
		for _, j := range plan.phase2b {
			got2b[j.name] = j
		}
		for _, wantName := range []string{"sched-lose", "sched-both", "sched-demoted", "pol-1", "recv-1"} {
			if _, ok := got2b[wantName]; !ok {
				t.Errorf("expected %s in phase2b, got keys %v", wantName, got2b)
			}
		}
		if got2b["sched-demoted"].req.Slice != nil || got2b["sched-demoted"].req.Active || got2b["sched-demoted"].req.Drain {
			t.Fatalf("expected demoted scheduler Active=false Drain=false Slice=nil, got %+v", got2b["sched-demoted"].req)
		}
		if len(got2b["pol-1"].req.Peers.HostRoutes) != 0 || got2b["pol-1"].want.peersHash != "hash-sat" {
			t.Fatalf("expected pol-1 stripped peers & satellitePeersHash, got %+v", got2b["pol-1"])
		}
		if len(got2b["recv-1"].req.Peers.HostRoutes) != 2 || got2b["recv-1"].want.peersHash != "hash-full" {
			t.Fatalf("expected recv-1 full HostRoutes & fullPeersHash, got %+v", got2b["recv-1"])
		}

		if len(plan.brokerPushes) != 1 || plan.brokerPushes[0].name != "brk-1" ||
			len(plan.brokerPushes[0].req.Peers.HostRoutes) != 2 || plan.brokerPushes[0].want.peersHash != "hash-full" {
			t.Fatalf("expected brk-1 in brokerPushes with full HostRoutes, got %+v", plan.brokerPushes)
		}
	})

	t.Run("steady-state skips all pushes and avoids calling buildSlices", func(t *testing.T) {
		sliceCalls := 0
		owners := map[string]string{"h1": "sched-only"}
		sats := map[string]satState{
			"sched-only": {
				cfg:        domain.SatelliteConfig{Name: "sched-only", Role: domain.RoleScheduler, Address: "10.0.0.1", Port: 7768},
				active:     true,
				healthy:    true,
				epoch:      2,
				configHash: "cfg-v2",
				pushed: &pushedConfig{
					hash:        "cfg-v2",
					peersHash:   "hash-sched",
					hostsHash:   computeSchedulerHostHashes(owners)["sched-only"],
					active:      true,
					sole:        true,
					leaderEpoch: 1,
					schedEpoch:  2,
				},
			},
		}
		plan := planPhase2Jobs(phase2PlanInput{
			cfg:            cfg,
			satellites:     sats,
			prevHostOwners: owners,
			newHostOwners:  owners,
			peers:          bundle,
			leaderEpoch:    1,
			schedEpoch:     2,
			singleInstance: true,
			urls:           urls,
			buildSlices: func() map[string]domain.RealmConfigSlice {
				sliceCalls++
				return nil
			},
		})
		if sliceCalls != 0 || len(plan.phase2a)+len(plan.phase2b)+len(plan.brokerPushes) != 0 {
			t.Fatalf("expected zero pushes and zero buildSlices calls, got sliceCalls=%d plan=%+v", sliceCalls, plan)
		}
	})

	t.Run("losing scheduler with stale pushed hostsHash is retried even after prevHostOwners updated", func(t *testing.T) {
		// Reproduces HIGH #5: Phase 2a pushed h1 to sched-gain and updated pushedHostOwners,
		// then Phase 2b failed on sched-lose so sched-lose still has pushed.hostsHash for {h1, h2}.
		// On the next reconcile, prevHostOwners == newHostOwners, yet needsPush MUST still schedule sched-lose!
		oldOwners := map[string]string{"h1": "sched-lose", "h2": "sched-lose"}
		newOwners := map[string]string{"h1": "sched-gain", "h2": "sched-lose"}
		oldHashes := computeSchedulerHostHashes(oldOwners)
		newHashes := computeSchedulerHostHashes(newOwners)

		sats := map[string]satState{
			"sched-gain": {
				cfg:        domain.SatelliteConfig{Name: "sched-gain", Role: domain.RoleScheduler, Address: "10.0.0.1", Port: 7768},
				active:     true,
				healthy:    true,
				epoch:      2,
				configHash: "cfg-v2",
				pushed: &pushedConfig{
					hash:        "cfg-v2",
					peersHash:   "hash-sched",
					hostsHash:   newHashes["sched-gain"],
					active:      true,
					leaderEpoch: 1,
					schedEpoch:  2,
				},
			},
			"sched-lose": {
				cfg:        domain.SatelliteConfig{Name: "sched-lose", Role: domain.RoleScheduler, Address: "10.0.0.2", Port: 7768},
				active:     true,
				healthy:    true,
				epoch:      2,
				configHash: "cfg-v2",
				pushed: &pushedConfig{
					hash:        "cfg-v2",
					peersHash:   "hash-sched",
					hostsHash:   oldHashes["sched-lose"], // stale: still includes h1!
					active:      true,
					leaderEpoch: 1,
					schedEpoch:  2,
				},
			},
		}
		plan := planPhase2Jobs(phase2PlanInput{
			cfg:            cfg,
			satellites:     sats,
			prevHostOwners: newOwners, // Phase 2a already overwrote pushedHostOwners["h1"] = "sched-gain"
			newHostOwners:  newOwners,
			newHostHashes:  newHashes,
			peers:          bundle,
			leaderEpoch:    1,
			schedEpoch:     2,
			urls:           urls,
			buildSlices: func() map[string]domain.RealmConfigSlice {
				return map[string]domain.RealmConfigSlice{
					"sched-lose": {SchedulerName: "sched-lose", Hosts: []domain.Host{{Name: "h2"}}},
				}
			},
		})
		if len(plan.phase2a) != 0 {
			t.Fatalf("expected no phase2a jobs, got %+v", plan.phase2a)
		}
		if len(plan.phase2b) != 1 || plan.phase2b[0].name != "sched-lose" {
			t.Fatalf("expected sched-lose scheduled in phase2b for retry, got %+v", plan.phase2b)
		}
		if plan.phase2b[0].want.hostsHash != newHashes["sched-lose"] {
			t.Fatalf("want.hostsHash = %q, want %q", plan.phase2b[0].want.hostsHash, newHashes["sched-lose"])
		}
	})

	t.Run("a new leader serves the schedulers that have no host yet first", func(t *testing.T) {
		scheduler := func(name string, working bool) satState {
			return satState{
				cfg:    domain.SatelliteConfig{Name: name, Role: domain.RoleScheduler, Address: "10.0.0.1", Port: 7768},
				info:   domain.DaemonInfo{Active: true},
				active: true, healthy: true, epoch: 1, working: working,
			}
		}
		plan := planPhase2Jobs(phase2PlanInput{
			cfg:           cfg,
			satellites:    map[string]satState{"sched-old": scheduler("sched-old", true), "sched-new": scheduler("sched-new", false)},
			newHostOwners: map[string]string{"h1": "sched-old", "h2": "sched-new"},
			peers:         bundle,
			urls:          urls,
			buildSlices:   func() map[string]domain.RealmConfigSlice { return nil },
		})
		if len(plan.phase2a) != 1 || plan.phase2a[0].name != "sched-new" || len(plan.phase2b) != 1 || plan.phase2b[0].name != "sched-old" {
			t.Fatalf("expected sched-new, then sched-old, got %+v then %+v", plan.phase2a, plan.phase2b)
		}
		if runnable, deferred := filterRunnablePhase2b(plan.phase2b, plan.lostTo, map[string]bool{"sched-new": true}); len(runnable) != 0 || len(deferred) != 1 {
			t.Fatalf("sched-old must keep its hosts while sched-new cannot take them, got %+v", runnable)
		}
	})

	t.Run("sole scheduler flag set when singleInstance and exactly one scheduler", func(t *testing.T) {
		sats := map[string]satState{
			"sched-only": {
				cfg:    domain.SatelliteConfig{Name: "sched-only", Role: domain.RoleScheduler, Address: "10.0.0.1", Port: 7768},
				active: true, healthy: true, epoch: 1,
			},
		}
		plan := planPhase2Jobs(phase2PlanInput{
			cfg:            cfg,
			satellites:     sats,
			newHostOwners:  map[string]string{"h1": "sched-only"},
			peers:          bundle,
			leaderEpoch:    1,
			schedEpoch:     1,
			singleInstance: true,
			urls:           urls,
			buildSlices:    func() map[string]domain.RealmConfigSlice { return map[string]domain.RealmConfigSlice{} },
		})
		if len(plan.phase2a) != 1 || !plan.phase2a[0].req.SoleScheduler || !plan.phase2a[0].want.sole {
			t.Fatalf("expected SoleScheduler=true for single scheduler in singleInstance mode, got %+v", plan.phase2a)
		}
	})
}

func TestFilterRunnablePhase2b(t *testing.T) {
	jobs := []pushJob{
		{name: "sched-loser-blocked", role: domain.RoleScheduler},
		{name: "sched-loser-ok", role: domain.RoleScheduler},
		{name: "pol-1", role: domain.RolePoller},
	}
	lostTo := map[string]map[string]bool{
		"sched-loser-blocked": {"sched-gainer-b": true, "sched-gainer-a": true},
		"sched-loser-ok":      {"sched-gainer-ok": true},
	}

	runnable, deferred := filterRunnablePhase2b(jobs, lostTo, map[string]bool{"sched-gainer-b": true, "sched-gainer-a": true})
	if len(runnable) != 2 || runnable[0].name != "sched-loser-ok" || runnable[1].name != "pol-1" {
		t.Fatalf("unexpected runnable jobs: %+v", runnable)
	}
	if len(deferred) != 1 || deferred[0].scheduler != "sched-loser-blocked" || deferred[0].gainer != "sched-gainer-a" {
		t.Fatalf("expected deterministic deferred gainer sched-gainer-a, got %+v", deferred)
	}
}

func TestPeerDirCacheMatches(t *testing.T) {
	cfg1 := &config.CompiledConfig{Hash: "h1"}
	cfg2 := &config.CompiledConfig{Hash: "h1"}
	satPeers := rpc.PeerDirectory{ArbiterURL: "http://127.0.0.1:7770", BrokerURL: "http://127.0.0.1:7772"}
	otherPeers := rpc.PeerDirectory{ArbiterURL: "http://127.0.0.1:7770", BrokerURL: "http://127.0.0.1:9999"}
	scheds := []string{"s1\x00All"}

	validCache := peerDirCache{
		valid:          true,
		cfg:            cfg1,
		cfgHash:        "h1",
		leaderEpoch:    2,
		schedEpoch:     3,
		arbiterActive:  true,
		activeScheds:   scheds,
		satellitePeers: satPeers,
	}

	tests := []struct {
		name      string
		cache     peerDirCache
		cfg       *config.CompiledConfig
		leaderEp  int64
		schedEp   int64
		arbActive bool
		scheds    []string
		peers     rpc.PeerDirectory
		want      bool
	}{
		{"exact match", validCache, cfg1, 2, 3, true, scheds, satPeers, true},
		{"invalid cache", peerDirCache{}, cfg1, 2, 3, true, scheds, satPeers, false},
		{"different cfg pointer", validCache, cfg2, 2, 3, true, scheds, satPeers, false},
		{"different leaderEpoch", validCache, cfg1, 9, 3, true, scheds, satPeers, false},
		{"different schedEpoch", validCache, cfg1, 2, 9, true, scheds, satPeers, false},
		{"different arbiterActive", validCache, cfg1, 2, 3, false, scheds, satPeers, false},
		{"different activeScheds", validCache, cfg1, 2, 3, true, []string{"s2\x00All"}, satPeers, false},
		{"different satellitePeers", validCache, cfg1, 2, 3, true, scheds, otherPeers, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := peerDirCacheMatches(tc.cache, tc.cfg, tc.leaderEp, tc.schedEp, tc.arbActive, tc.scheds, tc.peers)
			if got != tc.want {
				t.Fatalf("peerDirCacheMatches = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestComputeHostPlacement(t *testing.T) {
	cfg := &config.CompiledConfig{
		DefaultRealm: "All",
		Realms:       map[string]domain.Realm{"All": {Name: "All"}, "Lyon": {Name: "Lyon"}},
		Hosts: map[string]domain.Host{
			"gw":  {Name: "gw", Realm: "All"},
			"web": {Name: "web", Realm: "Lyon", Parents: []string{"gw"}},
		},
	}
	s1 := domain.SatelliteConfig{Name: "s1", Role: domain.RoleScheduler, Realm: "All"}
	s2 := domain.SatelliteConfig{Name: "s2", Role: domain.RoleScheduler, Realm: "Lyon"}

	p1, warns1, hit1 := computeHostPlacement(cfg, hostPlacement{}, []domain.SatelliteConfig{s1, s2})
	if hit1 {
		t.Fatal("expected cache miss on empty previous placement")
	}
	if p1.owners["gw"] != "s1" || p1.owners["web"] != "s2" {
		t.Fatalf("unexpected owners: %v", p1.owners)
	}
	if !slices.Equal(p1.hostedRealms["s1"], []string{"All"}) || !slices.Equal(p1.hostedRealms["s2"], []string{"Lyon"}) {
		t.Fatalf("unexpected hostedRealms: %v", p1.hostedRealms)
	}
	if len(warns1) == 0 {
		t.Fatal("expected dispatch warning for cross-realm parent link")
	}

	// Reordered active slice with same cfg pointer must hit cache with zero warnings.
	p2, warns2, hit2 := computeHostPlacement(cfg, p1, []domain.SatelliteConfig{s2, s1})
	if !hit2 || len(warns2) != 0 || !slices.Equal(p2.schedulers, p1.schedulers) {
		t.Fatalf("expected cache hit on reordered active slice, got hit=%v warns=%v", hit2, warns2)
	}

	// Swapped CompiledConfig pointer must miss cache.
	cfgCopy := *cfg
	_, _, hit3 := computeHostPlacement(&cfgCopy, p1, []domain.SatelliteConfig{s1, s2})
	if hit3 {
		t.Fatal("expected cache miss when CompiledConfig pointer changes")
	}
}

func TestCommitPhase2Caches_ReloadAndStepDown(t *testing.T) {
	cfg1 := &config.CompiledConfig{Hash: "h1"}
	cfg2 := &config.CompiledConfig{Hash: "h2"}
	placement := hostPlacement{cfg: cfg1, schedulers: []string{"s1\x00All"}, owners: map[string]string{"h1": "s1"}}
	bundle := peerDirBundle{
		hostRoutes:         map[string]string{"h1": "http://10.0.0.1:7768"},
		fullPeersHash:      "fh",
		satellitePeersHash: "sh",
		schedulerPeersHash: "sch",
	}

	t.Run("retries on concurrent cfg reload without bumping hashComputations", func(t *testing.T) {
		d := &Daemon{active: true, cfg: cfg2, peerCache: peerDirCache{hashComputations: 3}}
		d.leaderEpoch.Store(2)

		committed, retry := d.commitPhase2Caches(cfg1, 2, 1, true, false, placement, false, placement.schedulers, bundle)
		if committed || !retry {
			t.Fatalf("expected (committed=false, retry=true), got (%v, %v)", committed, retry)
		}
		if d.peerCache.valid || d.peerCache.hashComputations != 3 || d.placement.cfg != nil {
			t.Fatalf("expected caches untouched on retry, got peerCache=%+v placement=%+v", d.peerCache, d.placement)
		}
	})

	t.Run("aborts cleanly on step-down or leader epoch change", func(t *testing.T) {
		d := &Daemon{active: false, cfg: cfg1, peerCache: peerDirCache{hashComputations: 4}}
		d.leaderEpoch.Store(2)

		committed, retry := d.commitPhase2Caches(cfg1, 2, 1, true, false, placement, false, placement.schedulers, bundle)
		if committed || retry || d.peerCache.valid || d.peerCache.hashComputations != 4 || d.placement.cfg != nil {
			t.Fatalf("expected abort without cache write on step-down, got committed=%v retry=%v", committed, retry)
		}

		d.active = true
		d.leaderEpoch.Store(5) // leader epoch changed
		committed, retry = d.commitPhase2Caches(cfg1, 2, 1, true, false, placement, false, placement.schedulers, bundle)
		if committed || retry || d.peerCache.valid || d.peerCache.hashComputations != 4 {
			t.Fatalf("expected abort without cache write on epoch change, got committed=%v retry=%v", committed, retry)
		}
	})

	t.Run("commits placement and peerCache and increments hashComputations once", func(t *testing.T) {
		d := &Daemon{active: true, cfg: cfg1, peerCache: peerDirCache{hashComputations: 2}}
		d.leaderEpoch.Store(2)

		committed, retry := d.commitPhase2Caches(cfg1, 2, 7, true, false, placement, false, placement.schedulers, bundle)
		if !committed || retry {
			t.Fatalf("expected (committed=true, retry=false), got (%v, %v)", committed, retry)
		}
		if d.placement.cfg != cfg1 || !d.peerCache.valid || d.peerCache.hashComputations != 3 || d.peerCache.schedEpoch != 7 {
			t.Fatalf("unexpected committed caches: placement=%+v peerCache=%+v", d.placement, d.peerCache)
		}
	})
}

func TestApplySatelliteCheckin(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	boot1 := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	boot2 := time.Date(2027, 1, 1, 11, 55, 0, 0, time.UTC)
	prevPushed := &pushedConfig{hash: "h-1", peersHash: "p-1", active: true}

	passivePollerCfg := domain.SatelliteConfig{
		Name: "poller-dmz", Role: domain.RolePoller, Realm: "DMZ", Address: "10.9.0.1", Port: 7771, Passive: true, Spare: false,
	}
	passiveSpareCfg := domain.SatelliteConfig{
		Name: "poller-dmz-spare", Role: domain.RolePoller, Realm: "DMZ", Address: "10.9.0.2", Port: 7771, Passive: true, Spare: true,
	}
	passiveReactCfg := domain.SatelliteConfig{
		Name: "react-dmz", Role: domain.RoleReactionner, Realm: "DMZ", Address: "10.9.0.3", Port: 7769, Passive: true, Spare: false,
	}

	tests := []struct {
		name           string
		prev           satState
		req            rpc.SatelliteCheckinRequest
		wantStatus     int
		wantErr        bool
		wantActive     bool
		wantHealthy    bool
		wantStreak     int
		wantMissed     int
		wantPushedNil  bool
		wantEventKind  satPingEventKind
		wantBootID     string
		wantConfigHash string
	}{
		{
			name: "rejects non-passive poller with 403",
			prev: satState{
				cfg: domain.SatelliteConfig{Name: "p1", Role: domain.RolePoller, Passive: false},
			},
			req:        rpc.SatelliteCheckinRequest{Info: domain.DaemonInfo{Name: "p1", Role: domain.RolePoller}},
			wantStatus: http.StatusForbidden,
			wantErr:    true,
		},
		{
			name: "rejects passive scheduler with 403",
			prev: satState{
				cfg: domain.SatelliteConfig{Name: "s1", Role: domain.RoleScheduler, Passive: true},
			},
			req:        rpc.SatelliteCheckinRequest{Info: domain.DaemonInfo{Name: "s1", Role: domain.RoleScheduler}},
			wantStatus: http.StatusForbidden,
			wantErr:    true,
		},
		{
			name:       "rejects empty role with 400",
			prev:       satState{cfg: passivePollerCfg},
			req:        rpc.SatelliteCheckinRequest{Info: domain.DaemonInfo{Name: "poller-dmz", Role: ""}},
			wantStatus: http.StatusBadRequest,
			wantErr:    true,
		},
		{
			name:       "rejects mismatched role with 400",
			prev:       satState{cfg: passivePollerCfg},
			req:        rpc.SatelliteCheckinRequest{Info: domain.DaemonInfo{Name: "poller-dmz", Role: domain.RoleReactionner}},
			wantStatus: http.StatusBadRequest,
			wantErr:    true,
		},
		{
			name: "recovering inactive primary holds active=false on 1st checkin and preserves authoritative cfg",
			prev: satState{
				cfg: passivePollerCfg, healthy: false, everHealthy: true, active: false, healthyStreak: 0, missed: 3, pushed: prevPushed,
			},
			req: rpc.SatelliteCheckinRequest{
				Info: domain.DaemonInfo{
					Name: "poller-dmz", Role: domain.RolePoller, Realm: "SPOOF", Address: "192.0.2.99", Port: 9999, Spare: true,
					StartedAt: boot1, Active: false, Stats: domain.DaemonStats{ChecksExecuted: 7, MissedHeartbeats: 5},
				},
				ConfigHash: "h-1",
			},
			wantStatus:     http.StatusOK,
			wantActive:     false,
			wantHealthy:    true,
			wantStreak:     1,
			wantMissed:     0,
			wantPushedNil:  true,
			wantEventKind:  satPingEventNone,
			wantBootID:     boot1.UTC().Format(time.RFC3339Nano),
			wantConfigHash: "h-1",
		},
		{
			name: "recovering inactive primary activates on 2nd checkin reaching primaryFailbackHysteresis",
			prev: satState{
				cfg: passivePollerCfg, healthy: true, everHealthy: true, active: false, healthyStreak: 1,
				bootID: boot1.UTC().Format(time.RFC3339Nano), configHash: "h-1",
				info: domain.DaemonInfo{StartedAt: boot1},
			},
			req: rpc.SatelliteCheckinRequest{
				Info:       domain.DaemonInfo{Name: "poller-dmz", Role: domain.RolePoller, StartedAt: boot1},
				ConfigHash: "h-1",
			},
			wantStatus:     http.StatusOK,
			wantActive:     true,
			wantHealthy:    true,
			wantStreak:     2,
			wantMissed:     0,
			wantPushedNil:  true,
			wantEventKind:  satPingEventNone,
			wantBootID:     boot1.UTC().Format(time.RFC3339Nano),
			wantConfigHash: "h-1",
		},
		{
			name: "passive spare does not self-activate on checkin even past hysteresis",
			prev: satState{
				cfg: passiveSpareCfg, healthy: true, everHealthy: true, active: false, healthyStreak: 5,
				bootID: boot1.UTC().Format(time.RFC3339Nano), configHash: "h-1", pushed: prevPushed,
				info: domain.DaemonInfo{StartedAt: boot1},
			},
			req: rpc.SatelliteCheckinRequest{
				Info:       domain.DaemonInfo{Name: "poller-dmz-spare", Role: domain.RolePoller, StartedAt: boot1},
				ConfigHash: "h-1",
			},
			wantStatus:     http.StatusOK,
			wantActive:     false,
			wantHealthy:    true,
			wantStreak:     6,
			wantMissed:     0,
			wantPushedNil:  false,
			wantEventKind:  satPingEventNone,
			wantBootID:     boot1.UTC().Format(time.RFC3339Nano),
			wantConfigHash: "h-1",
		},
		{
			name: "passive reactionner restart detected via changed StartedAt emits restarted event and clears pushed",
			prev: satState{
				cfg: passiveReactCfg, healthy: true, everHealthy: true, active: true, healthyStreak: 4,
				bootID: boot1.UTC().Format(time.RFC3339Nano), configHash: "h-1", pushed: prevPushed,
				info: domain.DaemonInfo{StartedAt: boot1},
			},
			req: rpc.SatelliteCheckinRequest{
				Info:       domain.DaemonInfo{Name: "react-dmz", Role: domain.RoleReactionner, StartedAt: boot2, Active: true},
				ConfigHash: "h-1",
			},
			wantStatus:     http.StatusOK,
			wantActive:     true,
			wantHealthy:    true,
			wantStreak:     5,
			wantMissed:     0,
			wantPushedNil:  true,
			wantEventKind:  satPingEventRestarted,
			wantBootID:     boot2.UTC().Format(time.RFC3339Nano),
			wantConfigHash: "h-1",
		},
		{
			name: "restart detected via empty ConfigHash when previously configured",
			prev: satState{
				cfg: passivePollerCfg, healthy: true, everHealthy: true, active: true, healthyStreak: 3,
				configHash: "h-1", pushed: prevPushed,
			},
			req: rpc.SatelliteCheckinRequest{
				Info:       domain.DaemonInfo{Name: "poller-dmz", Role: domain.RolePoller},
				ConfigHash: "",
			},
			wantStatus:     http.StatusOK,
			wantActive:     true,
			wantHealthy:    true,
			wantStreak:     4,
			wantMissed:     0,
			wantPushedNil:  true,
			wantEventKind:  satPingEventRestarted,
			wantConfigHash: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			orig := tc.prev
			dec := applySatelliteCheckin(tc.prev, tc.req, now)
			if !reflect.DeepEqual(tc.prev, orig) {
				t.Fatalf("input satState mutated: got %+v, want %+v", tc.prev, orig)
			}
			if dec.httpStatus != tc.wantStatus {
				t.Fatalf("httpStatus = %d, want %d (errMsg=%q)", dec.httpStatus, tc.wantStatus, dec.errMsg)
			}
			if (dec.errMsg != "") != tc.wantErr {
				t.Fatalf("errMsg = %q, wantErr=%v", dec.errMsg, tc.wantErr)
			}
			if tc.wantErr {
				if !reflect.DeepEqual(dec.state, orig) {
					t.Fatalf("rejected checkin altered state: got %+v, want %+v", dec.state, orig)
				}
				return
			}
			got := dec.state
			if got.active != tc.wantActive || got.healthy != tc.wantHealthy || !got.everHealthy ||
				got.healthyStreak != tc.wantStreak || got.missed != tc.wantMissed ||
				(got.pushed == nil) != tc.wantPushedNil || got.bootID != tc.wantBootID ||
				got.configHash != tc.wantConfigHash {
				t.Fatalf("unexpected state: got=%+v", got)
			}
			if dec.event.kind != tc.wantEventKind {
				t.Fatalf("event = %+v, want kind=%v", dec.event, tc.wantEventKind)
			}
			if got.info.Name != tc.prev.cfg.Name || got.info.Role != tc.prev.cfg.Role ||
				got.info.Realm != tc.prev.cfg.Realm || got.info.Address != tc.prev.cfg.Address ||
				got.info.Port != tc.prev.cfg.Port || got.info.Spare != tc.prev.cfg.Spare ||
				got.info.Active != tc.wantActive || !got.info.Healthy ||
				!got.info.LastHeartbeat.Equal(now) || got.info.Stats.MissedHeartbeats != 0 {
				t.Fatalf("authoritative info fields not enforced: %+v", got.info)
			}
		})
	}
}

func TestExpirePassiveSatellites(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name       string
		sats       map[string]satState
		maxMissed  int
		hbInterval time.Duration
		wantDown   map[string]bool
		wantEvents []satPingEvent
	}{
		{
			name:       "empty map returns nil events",
			sats:       nil,
			maxMissed:  3,
			hbInterval: 5 * time.Second,
			wantDown:   map[string]bool{},
		},
		{
			name: "expires only stale healthy passive satellites and updates info + emits sorted events",
			sats: map[string]satState{
				"active-poller": {
					cfg:     domain.SatelliteConfig{Name: "active-poller", Role: domain.RolePoller, Passive: false},
					healthy: true, healthyStreak: 5,
					info: domain.DaemonInfo{Healthy: true, LastHeartbeat: now.Add(-time.Hour)},
				},
				"passive-fresh": {
					cfg:     domain.SatelliteConfig{Name: "passive-fresh", Role: domain.RolePoller, Passive: true},
					healthy: true, healthyStreak: 4,
					info: domain.DaemonInfo{Healthy: true, LastHeartbeat: now.Add(-15 * time.Second)}, // exact boundary -> still healthy
				},
				"passive-zero-hb": {
					cfg:     domain.SatelliteConfig{Name: "passive-zero-hb", Role: domain.RolePoller, Passive: true},
					healthy: true, healthyStreak: 1,
					info: domain.DaemonInfo{Healthy: true},
				},
				"passive-already-down": {
					cfg:     domain.SatelliteConfig{Name: "passive-already-down", Role: domain.RolePoller, Passive: true},
					healthy: false, missed: 3,
					info: domain.DaemonInfo{Healthy: false, LastHeartbeat: now.Add(-time.Minute), Stats: domain.DaemonStats{MissedHeartbeats: 3}},
				},
				"passive-custom-timeout-ok": {
					cfg:     domain.SatelliteConfig{Name: "passive-custom-timeout-ok", Role: domain.RolePoller, Passive: true, DataTimeout: 45 * time.Second},
					healthy: true, healthyStreak: 2,
					info: domain.DaemonInfo{Healthy: true, LastHeartbeat: now.Add(-30 * time.Second)},
				},
				"passive-z-stale": {
					cfg:     domain.SatelliteConfig{Name: "passive-z-stale", Role: domain.RoleReactionner, Passive: true},
					healthy: true, healthyStreak: 7,
					info: domain.DaemonInfo{Healthy: true, LastHeartbeat: now.Add(-15*time.Second - time.Nanosecond)},
				},
				"passive-a-stale": {
					cfg:     domain.SatelliteConfig{Name: "passive-a-stale", Role: domain.RolePoller, Passive: true, DataTimeout: 20 * time.Second},
					healthy: true, healthyStreak: 3,
					info: domain.DaemonInfo{Healthy: true, LastHeartbeat: now.Add(-25 * time.Second)},
				},
			},
			maxMissed:  3,
			hbInterval: 2 * time.Second, // 3*2s=6s -> floored to 15s
			wantDown: map[string]bool{
				"active-poller":             false,
				"passive-fresh":             false,
				"passive-zero-hb":           false,
				"passive-already-down":      true,
				"passive-custom-timeout-ok": false,
				"passive-z-stale":           true,
				"passive-a-stale":           true,
			},
			wantEvents: []satPingEvent{
				{kind: satPingEventUnreachable, satellite: "passive-a-stale", role: domain.RolePoller, missed: 3},
				{kind: satPingEventUnreachable, satellite: "passive-z-stale", role: domain.RoleReactionner, missed: 3},
			},
		},
		{
			name: "hbInterval*maxMissed above 15s governs expiry window",
			sats: map[string]satState{
				"p-within": {
					cfg:     domain.SatelliteConfig{Name: "p-within", Role: domain.RolePoller, Passive: true},
					healthy: true, healthyStreak: 2,
					info: domain.DaemonInfo{Healthy: true, LastHeartbeat: now.Add(-25 * time.Second)},
				},
				"p-expired": {
					cfg:     domain.SatelliteConfig{Name: "p-expired", Role: domain.RolePoller, Passive: true},
					healthy: true, healthyStreak: 2,
					info: domain.DaemonInfo{Healthy: true, LastHeartbeat: now.Add(-31 * time.Second)},
				},
			},
			maxMissed:  3,
			hbInterval: 10 * time.Second, // 30s > 15s
			wantDown: map[string]bool{
				"p-within":  false,
				"p-expired": true,
			},
			wantEvents: []satPingEvent{
				{kind: satPingEventUnreachable, satellite: "p-expired", role: domain.RolePoller, missed: 3},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			orig := maps.Clone(tc.sats)
			next, events := expirePassiveSatellites(tc.sats, tc.maxMissed, tc.hbInterval, now)
			if !reflect.DeepEqual(tc.sats, orig) {
				t.Fatalf("input sats map mutated")
			}
			if !slices.Equal(events, tc.wantEvents) {
				t.Fatalf("events = %+v, want %+v", events, tc.wantEvents)
			}
			for name, wantDown := range tc.wantDown {
				got := next[name]
				if got.healthy == wantDown {
					t.Errorf("%s healthy = %v, want %v", name, got.healthy, !wantDown)
				}
				if got.info.Healthy == wantDown {
					t.Errorf("%s info.Healthy = %v, want %v", name, got.info.Healthy, !wantDown)
				}
				if wantDown {
					if got.healthyStreak != 0 || got.missed != tc.maxMissed || got.info.Stats.MissedHeartbeats != tc.maxMissed {
						t.Errorf("%s expired fields inconsistent: streak=%d missed=%d infoMissed=%d",
							name, got.healthyStreak, got.missed, got.info.Stats.MissedHeartbeats)
					}
				}
			}
		})
	}
}

func TestResetSatelliteAssignmentAndApplyPushSucceeded(t *testing.T) {
	pushed := &pushedConfig{hash: "h1", active: true, leaderEpoch: 2, schedEpoch: 7}
	prev := satState{
		cfg:        domain.SatelliteConfig{Name: "sched-1", Role: domain.RoleScheduler},
		epoch:      7,
		pushed:     pushed,
		configHash: "h1",
		info:       domain.DaemonInfo{Name: "sched-1", Active: true, ConfigHash: "h1"},
	}

	reset := resetSatelliteAssignment(prev)
	if reset.pushed != nil || reset.epoch != 0 {
		t.Fatalf("resetSatelliteAssignment = (pushed=%v, epoch=%d), want (nil, 0)", reset.pushed, reset.epoch)
	}
	if prev.pushed == nil || prev.epoch != 7 {
		t.Fatalf("resetSatelliteAssignment mutated input: %+v", prev)
	}

	want := pushedConfig{hash: "h2", peersHash: "p2", active: false, leaderEpoch: 3, schedEpoch: 9}
	req := rpc.PushConfigRequest{ConfigHash: "h2", Active: false}
	applied := applyPushSucceeded(reset, want, req)
	if applied.pushed == nil || *applied.pushed != want {
		t.Fatalf("applyPushSucceeded pushed = %+v, want %+v", applied.pushed, want)
	}
	if applied.configHash != "h2" || applied.info.ConfigHash != "h2" || applied.info.Active {
		t.Fatalf("applyPushSucceeded state mismatch: %+v", applied)
	}
	if reset.pushed != nil {
		t.Fatalf("applyPushSucceeded mutated input: %+v", reset)
	}
}
