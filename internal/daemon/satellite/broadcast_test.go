// SPDX-License-Identifier: AGPL-3.0-or-later

package satellite

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func TestBroadcastCommandOutcome(t *testing.T) {
	notFound := &rpc.HTTPError{StatusCode: http.StatusNotFound}
	down := &rpc.HTTPError{StatusCode: http.StatusServiceUnavailable}
	cases := []struct {
		name    string
		answers map[string]error
		status  int
	}{
		{"all took it", map[string]error{"a": nil, "b": nil}, 0},
		{"one holds no target", map[string]error{"a": notFound, "b": nil}, 0},
		{"nobody holds a target", map[string]error{"a": notFound, "b": notFound}, http.StatusNotFound},
		{"one did not take it", map[string]error{"a": nil, "b": down}, http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		var mu sync.Mutex
		sent := map[string]bool{}
		err := BroadcastCommand(context.Background(), []string{"a", "b"}, domain.ExternalCommand{Kind: domain.CmdDisableNotifications},
			func(_ context.Context, url string, _ domain.ExternalCommand) error {
				mu.Lock()
				defer mu.Unlock()
				sent[url] = true
				return tc.answers[url]
			})
		if len(sent) != 2 {
			t.Errorf("%s: only %d schedulers saw the command", tc.name, len(sent))
		}
		if (err == nil) != (tc.status == 0) || rpc.HTTPStatusCode(err) != tc.status {
			t.Errorf("%s: got %v, want status %d", tc.name, err, tc.status)
		}
	}
	if err := BroadcastCommand(context.Background(), nil, domain.ExternalCommand{}, nil); !errors.Is(err, ErrNoActiveScheduler) {
		t.Errorf("without scheduler: got %v", err)
	}
}

func TestBroadcastDowntimeKeepsItsIdentityWhenSentAgain(t *testing.T) {
	var ids []string
	send := func(_ context.Context, _ string, cmd domain.ExternalCommand) error {
		ids = append(ids, cmd.TargetID)
		return nil
	}
	cmd := domain.ExternalCommand{Kind: domain.CmdScheduleHostgroupDowntime, HostGroup: "web", Comment: "patching"}
	for range 2 {
		if err := BroadcastCommand(context.Background(), []string{"a"}, cmd, send); err != nil {
			t.Fatal(err)
		}
	}
	cmd.Comment = "another one"
	if err := BroadcastCommand(context.Background(), []string{"a"}, cmd, send); err != nil {
		t.Fatal(err)
	}
	if ids[0] == "" || ids[0] != ids[1] || ids[1] == ids[2] {
		t.Fatalf("identities: %q", ids)
	}
}
