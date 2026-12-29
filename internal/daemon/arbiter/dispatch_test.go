// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"bytes"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
)

func TestHostOwners_ComputedOncePerChange(t *testing.T) {
	cfg := &config.CompiledConfig{
		DefaultRealm: "All",
		Realms:       map[string]domain.Realm{"All": {Name: "All"}, "Lyon": {Name: "Lyon"}},
		Hosts: map[string]domain.Host{
			"gw":  {Name: "gw", Realm: "All"},
			"web": {Name: "web", Realm: "Lyon", Parents: []string{"gw"}},
		},
	}
	active := []domain.SatelliteConfig{
		{Name: "s1", Role: domain.RoleScheduler, Realm: "All"},
		{Name: "s2", Role: domain.RoleScheduler, Realm: "Lyon"},
	}
	var logs bytes.Buffer
	d := &Daemon{cfg: cfg, logger: slog.New(slog.NewTextHandler(&logs, nil))}
	same := func(a, b map[string]string) bool {
		return reflect.ValueOf(a).Pointer() == reflect.ValueOf(b).Pointer()
	}

	first := d.hostOwnersLocked(active)
	if first["gw"] != "s1" || first["web"] != "s2" {
		t.Fatalf("owners = %v", first)
	}
	if !same(first, d.hostOwnersLocked([]domain.SatelliteConfig{active[1], active[0]})) {
		t.Error("the owners were computed again although nothing changed")
	}
	if n := strings.Count(logs.String(), "host:web"); n != 1 {
		t.Errorf("the link between realms was logged %d times, want once:\n%s", n, logs.String())
	}
	if alone := d.hostOwnersLocked(active[:1]); alone["web"] != "s1" {
		t.Errorf("s1 is alone, owners = %v", alone)
	}
	reloaded := *cfg
	d.cfg = &reloaded
	if same(first, d.hostOwnersLocked(active)) {
		t.Error("the owners were not computed again for a new configuration")
	}
}
