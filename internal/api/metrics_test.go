// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

type noOverviewStore struct{ *memory.Store }

func (noOverviewStore) GetOverview(context.Context) (store.OverviewStats, error) {
	return store.OverviewStats{}, errors.New("database is down")
}

func TestMetrics_AnswersWithoutTheDatabase(t *testing.T) {
	for _, tc := range []struct {
		st            store.Store
		want, notWant string
	}{
		{memory.New(), "fushinban_database_up 1\n", "fushinban_database_up 0"},
		{noOverviewStore{memory.New()}, "fushinban_database_up 0\n", "fushinban_root_problems"},
	} {
		srv := NewServer(Options{Store: tc.st, JWTSecret: strings.Repeat("s", 32), OIDC: &OIDCConfig{}})
		rec := doAPIReq(srv.Handler(), http.MethodGet, "/metrics", "", nil)
		body := rec.Body.String()
		if rec.Code != http.StatusOK || !strings.Contains(body, tc.want) || strings.Contains(body, tc.notWant) ||
			!strings.Contains(body, "fushinban_sse_active_connections") {
			t.Errorf("got %d:\n%s", rec.Code, body)
		}
	}
}
