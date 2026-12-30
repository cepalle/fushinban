// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

func TestWave2_UserContactScopeAndVisibilityFilters(t *testing.T) {
	ctx := context.Background()
	st := New()
	defer st.Close()

	u, err := st.CreateUser(ctx, store.User{
		Username:     "tenant-alice",
		PasswordHash: "hash",
		Role:         "viewer",
		DisplayName:  "Alice",
		ContactName:  "alice",
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if u.ContactName != "alice" {
		t.Fatalf("got contact_name=%q want alice", u.ContactName)
	}

	u2, err := st.SetUserContactName(ctx, u.ID, "team-web")
	if err != nil {
		t.Fatalf("SetUserContactName: %v", err)
	}
	if u2.ContactName != "team-web" {
		t.Fatalf("got updated contact_name=%q want team-web", u2.ContactName)
	}

	_ = st.UpsertHostStatus(ctx, domain.HostStatus{Name: "web-1", State: domain.HostUp})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{Name: "db-1", State: domain.HostUp})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: "web-1", Description: "HTTP", State: domain.ServiceOK})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: "db-1", Description: "PG", State: domain.ServiceOK})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: "db-1", Description: "Disk", State: domain.ServiceOK})

	// nil = unrestricted
	allHosts, _ := st.ListHosts(ctx, store.HostFilter{})
	if len(allHosts) != 2 {
		t.Fatalf("unrestricted ListHosts got %d want 2", len(allHosts))
	}
	// non-nil empty = restricted to nothing
	noneHosts, _ := st.ListHosts(ctx, store.HostFilter{AllowedHosts: []string{}})
	if len(noneHosts) != 0 {
		t.Fatalf("empty AllowedHosts got %d want 0", len(noneHosts))
	}
	// specific host
	onlyWeb, _ := st.ListHosts(ctx, store.HostFilter{AllowedHosts: []string{"web-1"}})
	if len(onlyWeb) != 1 || onlyWeb[0].Name != "web-1" {
		t.Fatalf("filtered ListHosts got %+v", onlyWeb)
	}
	// services OR semantics: all services on web-1 + specific db-1/PG
	svcs, _ := st.ListServices(ctx, store.ServiceFilter{
		AllowedHosts:    []string{"web-1"},
		AllowedServices: []domain.ServiceKey{{HostName: "db-1", Description: "PG"}},
	})
	if len(svcs) != 2 {
		t.Fatalf("filtered ListServices got %d want 2: %+v", len(svcs), svcs)
	}
	// empty non-nil service scope
	noneSvcs, _ := st.ListServices(ctx, store.ServiceFilter{AllowedHosts: []string{}, AllowedServices: []domain.ServiceKey{}})
	if len(noneSvcs) != 0 {
		t.Fatalf("empty service scope got %d want 0", len(noneSvcs))
	}
}
