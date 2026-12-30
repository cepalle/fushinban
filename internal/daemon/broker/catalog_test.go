// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"errors"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/livestatus"
)

func TestCatalogOutlivesTheArbiter(t *testing.T) {
	brk, _, arb := newModuleBroker(t, map[string]any{"hash": "one", "contacts": []domain.Contact{{Name: "alice"}}})
	first, err := brk.Catalog(t.Context())
	if err != nil || len(first.Contacts()) != 1 {
		t.Fatalf("contacts: %v, %v", first.Contacts(), err)
	}
	if again, err := brk.Catalog(t.Context()); err != nil || again != first {
		t.Fatalf("the same configuration was parsed twice (%v)", err)
	}
	arb.publish(brk, "v2", map[string]any{"hash": "two"})
	second, err := brk.Catalog(t.Context())
	if err != nil || second.Hash() != "two" || len(second.Contacts()) != 0 {
		t.Fatalf("after a change: %q, %v", second.Hash(), err)
	}

	arb.publish(brk, "v3", map[string]any{})
	arb.Close()
	for range 2 { // the second time, without trying again
		if c, err := brk.Catalog(t.Context()); err != nil || c != second {
			t.Fatalf("without an Arbiter: %v, %v", c.Hash(), err)
		}
	}
}

func TestCatalogUnknown(t *testing.T) {
	brk := mustNew(t, Options{Name: "broker-1", Realm: "All"})
	if c, err := brk.Catalog(t.Context()); err != nil || c != nil {
		t.Fatalf("without an Arbiter: %v, %v", c, err)
	}
	if gs := brk.settings(t.Context()); gs.LogNotifications != nil {
		t.Fatalf("settings: %+v", gs)
	}
	brk, _, arb := newModuleBroker(t, nil)
	arb.Close()
	for range 2 {
		if c, err := brk.Catalog(t.Context()); err == nil {
			t.Fatalf("an Arbiter that never answered gave %v", c)
		}
	}
}

func TestLivestatusStoreReadsTheCatalog(t *testing.T) {
	brk, _, _ := newModuleBroker(t, map[string]any{
		"contacts": []domain.Contact{{Name: "alice"}, {Name: "bob"}},
		"hosts":    []domain.Host{{Name: "web", Contacts: []string{"alice"}}},
	})
	for user, want := range map[string]int{"alice": 1, "bob": 0, "nobody": 0} {
		res, err := livestatus.Execute(t.Context(), brk.LivestatusStore(), "GET hosts\nColumns: name\nAuthUser: "+user+"\n")
		if err != nil || len(res.Rows) != want {
			t.Errorf("%s sees %v (%v), want %d host", user, res.Rows, err, want)
		}
	}

	err := brk.LivestatusCommandExecutor()(t.Context(), "[1700000000] DISABLE_HOST_NOTIFICATIONS;web", "viewer")
	var qe *livestatus.QueryError
	if !errors.As(err, &qe) || qe.Code != 403 {
		t.Fatalf("a viewer sent a command: %v", err)
	}
}
