// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"testing"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
)

func TestWave2_EvaluateFailover_SubRealmSpareInheritance(t *testing.T) {
	cfg := &config.CompiledConfig{
		DefaultRealm: "All",
		Realms: map[string]domain.Realm{
			"All":    {Name: "All", Default: true, RealmMembers: []string{"Europe"}},
			"Europe": {Name: "Europe"},
		},
	}

	sats := map[string]satState{
		"sched-all": {
			cfg:         domain.SatelliteConfig{Name: "sched-all", Role: domain.RoleScheduler, Realm: "All"},
			active:      true,
			healthy:     true,
			everHealthy: true,
		},
		"sched-eu": {
			cfg:         domain.SatelliteConfig{Name: "sched-eu", Role: domain.RoleScheduler, Realm: "Europe"},
			active:      true,
			healthy:     false,
			everHealthy: true,
			missed:      3,
		},
		"sched-spare-all-no": {
			cfg:     domain.SatelliteConfig{Name: "sched-spare-all-no", Role: domain.RoleScheduler, Realm: "All", Spare: true, ManageSubRealms: false},
			active:  false,
			healthy: true,
		},
		"sched-spare-all-yes": {
			cfg:     domain.SatelliteConfig{Name: "sched-spare-all-yes", Role: domain.RoleScheduler, Realm: "All", Spare: true, ManageSubRealms: true},
			active:  false,
			healthy: true,
		},
	}

	next, res, _ := evaluateFailover(sats, cfg, 3)
	if !next["sched-spare-all-yes"].active {
		t.Fatalf("expected ancestor spare with ManageSubRealms=true to be promoted, got %+v", next["sched-spare-all-yes"])
	}
	if next["sched-spare-all-no"].active {
		t.Fatalf("expected ancestor spare with ManageSubRealms=false to remain standby")
	}
	if next["sched-eu"].active {
		t.Fatalf("expected unhealthy primary sched-eu to be demoted once covered by ancestor spare")
	}
	if len(res.promotedScheds) != 1 || res.promotedScheds[0] != "sched-spare-all-yes" {
		t.Fatalf("unexpected promotedScheds: %+v", res.promotedScheds)
	}
}
