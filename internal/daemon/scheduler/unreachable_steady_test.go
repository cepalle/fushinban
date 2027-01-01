// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/clock"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
)

// A host behind a dead parent is UNREACHABLE. The checks that go on finding it down tell nothing
// new: they must neither log a change of state, nor end its acknowledgement, nor move the date
// since when it has the problem, nor run its event handler again.
func TestScheduler_UnreachableHostStaysQuietWhileItsParentIsDown(t *testing.T) {
	for _, passive := range []bool{false, true} {
		name, firstLog := "active", []string{"child=UNREACHABLE"}
		if passive {
			// translate_passive_host_checks is off: the result is taken as it is, then the
			// dependency graph corrects it.
			name, firstLog = "passive", []string{"child=DOWN", "child=UNREACHABLE"}
		}
		t.Run(name, func(t *testing.T) {
			clk := clock.NewFake(time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC))
			s, err := New(Options{
				Name:                 "sched-unreachable",
				Clock:                clk,
				SuppressImpactAlerts: true,
				Logger:               slog.New(slog.NewTextHandler(io.Discard, nil)),
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if err := s.ApplyConfig(rpc.PushConfigRequest{
				ConfigHash: "cfg-unreachable",
				Active:     true,
				Slice: &domain.RealmConfigSlice{
					Realm:    "All",
					Commands: []domain.Command{{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"}},
					Hosts: []domain.Host{
						{Name: "parent", Address: "10.0.0.1", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true, Realm: "All"},
						{Name: "child", Address: "10.0.0.2", Parents: []string{"parent"}, CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true, EventHandler: "chk", EventHandlerEnabled: true, Realm: "All"},
					},
				},
			}); err != nil {
				t.Fatalf("ApplyConfig: %v", err)
			}
			submit := func(host string, code int) (*effects, int) {
				t.Helper()
				s.mu.Lock()
				defer s.mu.Unlock()
				fx := &effects{now: clk.Now()}
				if !s.applyCheckResultLocked(domain.CheckResult{
					ObjectType: domain.ObjectHost, HostName: host, ExitCode: code, Output: "result", CheckTime: clk.Now(), Passive: passive,
				}, nil, nil, fx) {
					t.Fatalf("unknown host %s", host)
				}
				handlers := 0
				for _, o := range fx.outcomes {
					if o.outcome.EventHandlerDue {
						handlers++
					}
				}
				s.settleLocked(fx)
				return fx, handlers
			}
			logged := func(fx *effects) []string {
				var states []string
				for _, b := range fx.pending {
					if b.typ == domain.BrokStateHistory {
						e, ok := b.payload.(domain.StateHistoryEntry)
						if !ok {
							t.Fatalf("unexpected payload %T", b.payload)
						}
						states = append(states, e.HostName+"="+e.State)
					}
				}
				return states
			}

			submit("child", 0)
			submit("parent", 2)
			clk.Advance(time.Minute)
			fx, _ := submit("child", 2)
			if got := logged(fx); !slices.Equal(got, firstLog) {
				t.Fatalf("logged %v when the child stopped answering", got)
			}
			child := s.hosts["child"]
			if child.State != domain.HostUnreachable {
				t.Fatalf("child is %s, want UNREACHABLE", child.State)
			}
			since := *child.LastStateChange
			hardSince := *child.LastHardStateChange
			child.Acknowledged = true

			for range 3 {
				clk.Advance(time.Minute)
				fx, handlers := submit("child", 2)
				if got := logged(fx); len(got) != 0 {
					t.Fatalf("a check that changed nothing logged %v", got)
				}
				if handlers != 0 {
					t.Fatal("a check that changed nothing ran the event handler")
				}
				child = s.hosts["child"]
				if child.State != domain.HostUnreachable || !child.Acknowledged {
					t.Fatalf("state=%s acknowledged=%v, want UNREACHABLE and true", child.State, child.Acknowledged)
				}
				if !child.LastStateChange.Equal(since) || !child.LastHardStateChange.Equal(hardSince) {
					t.Fatalf("the problem is said to begin at %v / %v, want %v / %v", child.LastStateChange, child.LastHardStateChange, since, hardSince)
				}
			}

			// The parent is back: what remains is a problem of the child itself.
			clk.Advance(time.Minute)
			fx, _ = submit("parent", 0)
			if got := logged(fx); !slices.Equal(got, []string{"parent=UP", "child=DOWN"}) {
				t.Fatalf("logged %v when the parent came back", got)
			}
			fx, _ = submit("child", 2)
			if got := logged(fx); len(got) != 0 {
				t.Fatalf("logged %v for a child that is still down", got)
			}
			if got := s.hosts["child"].State; got != domain.HostDown {
				t.Fatalf("child is %s once its parent is back, want DOWN", got)
			}
		})
	}
}
