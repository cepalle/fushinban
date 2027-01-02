// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

func TestBuildOperationalQueries_PushContactScopeBeforeLimit(t *testing.T) {
	svcs := []domain.ServiceKey{{HostName: "db-01", Description: "PG"}}

	dtSQL, dtArgs, dtEmpty := buildDowntimesQuery(store.DowntimeFilter{
		ActiveOnly:      true,
		AllowedHosts:    []string{"web-01"},
		AllowedServices: svcs,
		Limit:           25,
	})
	if dtEmpty {
		t.Fatal("expected non-empty downtimes query")
	}
	if !strings.Contains(dtSQL, "host_name = ANY(") || !strings.Contains(dtSQL, "unnest(") {
		t.Errorf("expected visibility predicate pushed into downtimes SQL: %s", dtSQL)
	}
	if !strings.Contains(dtSQL, "ORDER BY start_time ASC, id ASC LIMIT $4") {
		t.Errorf("expected soonest-first ASC ordering with LIMIT applied after visibility WHERE: %s", dtSQL)
	}
	if got := dtArgs[len(dtArgs)-1]; got != 25 {
		t.Errorf("expected limit arg 25, got %v", got)
	}

	allDTSQL, allDTArgs, allDTEmpty := buildDowntimesQuery(store.DowntimeFilter{
		ActiveOnly: false,
		Limit:      50,
	})
	if allDTEmpty {
		t.Fatal("expected non-empty all-downtimes query")
	}
	if !strings.Contains(allDTSQL, "CASE WHEN "+downtimePendingSQL+" THEN 0 ELSE 1 END ASC") ||
		!strings.Contains(allDTSQL, "CASE WHEN "+downtimePendingSQL+" THEN start_time END ASC, start_time DESC, id ASC LIMIT $1") {
		t.Errorf("expected pending-first soonest ASC then historical DESC ordering: %s", allDTSQL)
	}
	if got := allDTArgs[len(allDTArgs)-1]; got != 50 {
		t.Errorf("expected limit arg 50, got %v", got)
	}

	ackSQL, ackArgs, ackEmpty := buildAcknowledgementsQuery(store.AckFilter{
		ActiveOnly:      true,
		AllowedHosts:    []string{},
		AllowedServices: svcs,
		Limit:           10,
	})
	if ackEmpty {
		t.Fatal("expected non-empty acks query")
	}
	if !strings.Contains(ackSQL, "(host_name, service_desc) IN (SELECT * FROM unnest(") {
		t.Errorf("expected service visibility predicate pushed into acks SQL: %s", ackSQL)
	}
	if got := ackArgs[len(ackArgs)-1]; got != 10 {
		t.Errorf("expected limit arg 10, got %v", got)
	}

	cmtSQL, cmtArgs, cmtEmpty := buildCommentsQuery(store.CommentFilter{
		HostName:     "web-01",
		AllowedHosts: []string{"web-01"},
	})
	if cmtEmpty {
		t.Fatal("expected non-empty comments query")
	}
	if !strings.Contains(cmtSQL, "host_name = $1") || !strings.Contains(cmtSQL, "host_name = ANY($2::text[])") {
		t.Errorf("expected host + visibility predicates in comments SQL: %s", cmtSQL)
	}
	if got := cmtArgs[len(cmtArgs)-1]; got != store.DefaultMaxOperationalListRows {
		t.Errorf("expected default limit %d, got %v", store.DefaultMaxOperationalListRows, got)
	}

	// Empty restricted scope short-circuits all three queries.
	if _, _, empty := buildDowntimesQuery(store.DowntimeFilter{AllowedHosts: []string{}}); !empty {
		t.Error("expected empty=true for empty downtimes scope")
	}
	if _, _, empty := buildAcknowledgementsQuery(store.AckFilter{AllowedHosts: []string{}}); !empty {
		t.Error("expected empty=true for empty acks scope")
	}
	if _, _, empty := buildCommentsQuery(store.CommentFilter{AllowedHosts: []string{}}); !empty {
		t.Error("expected empty=true for empty comments scope")
	}
}
