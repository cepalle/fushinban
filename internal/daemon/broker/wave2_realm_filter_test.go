// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"testing"

	"github.com/cepalle/shinken-go/internal/rpc"
)

func TestWave2_FilterSchedulersByRealm(t *testing.T) {
	scheds := []rpc.PeerEndpoint{
		{Name: "s-eu", Realm: "Europe", Active: true},
		{Name: "s-us", Realm: "US", Active: true},
		{Name: "s-mix", Realm: "All", HostedRealms: []string{"Europe", "Asia"}, Active: true},
	}

	// Default disabled -> returns all.
	if got := filterSchedulersByRealm("Europe", false, scheds); len(got) != 3 {
		t.Fatalf("disabled filter got %d want 3", len(got))
	}
	// All realm -> returns all even when enabled.
	if got := filterSchedulersByRealm("All", true, scheds); len(got) != 3 {
		t.Fatalf("All realm filter got %d want 3", len(got))
	}
	// Enabled + specific realm -> matches Realm or HostedRealms.
	got := filterSchedulersByRealm("Europe", true, scheds)
	if len(got) != 2 || got[0].Name != "s-eu" || got[1].Name != "s-mix" {
		t.Fatalf("Europe filter got %+v want [s-eu, s-mix]", got)
	}
}
