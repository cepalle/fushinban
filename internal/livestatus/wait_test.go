// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestWaitCondition(t *testing.T) {
	const web02 = "GET hosts\nColumns: state\nFilter: name = web-02\nWaitObject: web-02\n"
	for _, tc := range []struct {
		name, headers string
		waited        time.Duration
		state         int
	}{
		{"already true", "WaitTrigger: state\nWaitCondition: state = 1\nWaitTimeout: 10000\n", 0, 1},
		{"becomes true", "WaitTrigger: all\nWaitCondition: state = 0\nWaitTimeout: 10000\n", 3 * time.Second, 0},
		{"never true", "WaitCondition: state = 2\nWaitTimeout: 1500\n", 1500 * time.Millisecond, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newConfiguredStore(t)
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				time.AfterFunc(3*time.Second-time.Millisecond, func() {
					_ = st.UpsertHostStatus(context.Background(), domain.HostStatus{Name: "web-02", State: domain.HostUp})
				})
				rows := query(t, st, web02+tc.headers)
				if waited := time.Since(start); waited != tc.waited || len(rows) != 1 || rows[0][0] != tc.state {
					t.Errorf("got %v after %v, want the state %d after %v", rows, waited, tc.state, tc.waited)
				}
				time.Sleep(5 * time.Second)
			})
		})
	}
	if _, err := Execute(t.Context(), newConfiguredStore(t), "GET hosts\nWaitTrigger: bogus\n"); StatusCode(err) != 400 {
		t.Errorf("an unknown WaitTrigger: %v", err)
	}
}
