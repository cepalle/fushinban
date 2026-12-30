// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

var errNoDatabase = errors.New("connection refused")

// flakyRegister is a real register that can be cut off. outcomeLost makes an operation succeed
// and still report a failure, as when the connection breaks after the commit.
type flakyRegister struct {
	*memory.Store
	mu   sync.Mutex
	fail func(op string) (refuse, outcomeLost bool)
	// tooLate has the alerts written after another Scheduler took their host over.
	tooLate []domain.OutboxEntry
}

func newFlakyRegister() *flakyRegister { return &flakyRegister{Store: memory.New()} }

func (f *flakyRegister) set(fail func(op string) (bool, bool)) {
	f.mu.Lock()
	f.fail = fail
	f.mu.Unlock()
}

func (f *flakyRegister) down() { f.set(func(string) (bool, bool) { return true, false }) }
func (f *flakyRegister) up()   { f.set(nil) }

func (f *flakyRegister) do(op string, run func() error) error {
	f.mu.Lock()
	var refuse, lost bool
	if f.fail != nil {
		refuse, lost = f.fail(op)
	}
	f.mu.Unlock()
	if refuse {
		return errNoDatabase
	}
	if err := run(); err != nil {
		return err
	}
	if lost {
		return errNoDatabase
	}
	return nil
}

func (f *flakyRegister) TakeOverAlerts(ctx context.Context, o domain.AlertOwner, known map[string]int64) (out domain.AlertTakeover, err error) {
	err = f.do("takeover", func() (e error) { out, e = f.Store.TakeOverAlerts(ctx, o, known); return e })
	if err != nil {
		return domain.AlertTakeover{}, err
	}
	return out, nil
}

func (f *flakyRegister) EnqueueOutbox(ctx context.Context, owner string, e domain.OutboxEntry) error {
	err := f.do("enqueue", func() error { return f.Store.EnqueueOutbox(ctx, owner, e) })
	if errors.Is(err, store.ErrNotOwner) {
		f.mu.Lock()
		f.tooLate = append(f.tooLate, e)
		f.mu.Unlock()
	}
	return err
}

func (f *flakyRegister) ClaimOutboxDispatch(ctx context.Context, owner string, es []domain.OutboxEntry) (claims domain.OutboxClaims, err error) {
	err = f.do("claim", func() (e error) { claims, e = f.Store.ClaimOutboxDispatch(ctx, owner, es); return e })
	if err != nil {
		return domain.OutboxClaims{}, err
	}
	return claims, nil
}

func (f *flakyRegister) MarkOutboxDelivered(ctx context.Context, id string) error {
	return f.do("mark", func() error { return f.Store.MarkOutboxDelivered(ctx, id) })
}

func (f *flakyRegister) MarkOutboxRetry(ctx context.Context, id string, attempt int, lastErr string, next time.Time, dead bool) error {
	return f.do("mark", func() error { return f.Store.MarkOutboxRetry(ctx, id, attempt, lastErr, next, dead) })
}

func (f *flakyRegister) MarkOutboxUnconfirmed(ctx context.Context, id, reason string) error {
	return f.do("mark", func() error { return f.Store.MarkOutboxUnconfirmed(ctx, id, reason) })
}

func (f *flakyRegister) LoadPendingOutboxForHosts(ctx context.Context, hosts []string, limit int) (out []domain.OutboxEntry, err error) {
	err = f.do("load", func() (e error) { out, e = f.Store.LoadPendingOutboxForHosts(ctx, hosts, limit); return e })
	return out, err
}

// statuses counts the recorded alerts of hosts by status.
func (f *flakyRegister) statuses(hosts ...string) map[string]int {
	wanted, out := stringSet(hosts), make(map[string]int)
	for _, e := range f.OutboxEntries() {
		if wanted[e.Request.HostName] {
			out[e.Status]++
		}
	}
	return out
}

func alertSlice(hosts ...string) *domain.RealmConfigSlice {
	slice := &domain.RealmConfigSlice{
		Realm: "All",
		Commands: []domain.Command{
			{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"},
			{Name: "notify", CommandLine: "builtin://notify_log"},
		},
		Contacts: []domain.Contact{{Name: "oncall", HostNotificationsEnabled: true, HostNotificationCommands: []string{"notify"}}},
	}
	for _, h := range hosts {
		slice.Hosts = append(slice.Hosts, domain.Host{
			Name: h, Address: "10.0.0.1", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1,
			ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true,
			NotificationInterval: 5 * time.Minute, Contacts: []string{"oncall"}, Realm: "All",
		})
	}
	return slice
}

func newAlertScheduler(t *testing.T, name string, reg store.NotificationOutboxStore, clk clock.Clock, stateDir string) *Daemon {
	t.Helper()
	d, err := New(Options{Name: name, Clock: clk, Outbox: reg, StateDir: stateDir, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	if d.register != nil && d.register.journal != nil {
		t.Cleanup(d.register.journal.close)
	}
	return d
}

func activate(t *testing.T, d *Daemon, epoch int64, sole bool, hosts ...string) {
	t.Helper()
	if err := d.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "c", Active: true, Slice: alertSlice(hosts...), LeaderEpoch: 1, SchedulerEpoch: epoch, SoleScheduler: sole,
	}); err != nil {
		t.Fatalf("activate %s: %v", d.opts.Name, err)
	}
}

func report(d *Daemon, clk clock.Clock, host string, exit int, output string) {
	d.SubmitResults([]domain.CheckResult{{ObjectType: domain.ObjectHost, HostName: host, ExitCode: exit, Output: output, CheckTime: clk.Now(), Passive: true}})
}

func ask(d *Daemon, instance string) []domain.NotificationRequest {
	return d.leaseActions(context.Background(), rpc.LeaseActionsRequest{ReactionnerName: "r", InstanceID: instance, Max: 10})
}

func wantAlerts(t *testing.T, got []domain.NotificationRequest, n int, why string) []domain.NotificationRequest {
	t.Helper()
	if len(got) != n {
		t.Fatalf("%s: got %d alerts, want %d: %+v", why, len(got), n, got)
	}
	return got
}

func TestAlerts_ReplacementNeverRepeatsNorForgets(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC))
	reg := newFlakyRegister()
	a := newAlertScheduler(t, "sched-a", reg, clk, "")
	b := newAlertScheduler(t, "sched-b", reg, clk, "")
	activate(t, a, 1, false, "sent", "waiting")

	report(a, clk, "sent", 2, "DOWN")
	first := wantAlerts(t, ask(a, "r1"), 1, "first alert")
	report(a, clk, "waiting", 2, "DOWN")

	// b replaces a, which is cut off from the Arbiter and does not know. The saved state of the
	// hosts never reached the database, only the register did.
	clk.Advance(10 * time.Second)
	activate(t, b, 2, false, "sent", "waiting")
	report(b, clk, "sent", 2, "DOWN")
	report(b, clk, "waiting", 2, "DOWN")
	if got := wantAlerts(t, ask(b, "r1"), 1, "after the replacement"); got[0].HostName != "waiting" {
		t.Fatalf("expected only the alert that had not left, got %+v", got)
	}
	wantAlerts(t, ask(a, "r2"), 0, "the replaced scheduler")
	report(a, clk, "sent", 0, "UP")
	wantAlerts(t, ask(a, "r2"), 0, "the replaced scheduler after a recovery")

	// The report of the alert a handed over still counts, even once a is told to stop.
	if err := a.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "c", LeaderEpoch: 1, SchedulerEpoch: 3}); err != nil {
		t.Fatal(err)
	}
	a.SubmitActionResults([]domain.NotificationResult{{RequestID: first[0].ID, Attempt: 1, HostName: "sent", Success: true}})
	if got := reg.statuses("sent"); got[domain.OutboxDelivered] != 1 {
		t.Fatalf("register says %v, want delivered", got)
	}

	// The incident goes on normally for the new owner.
	report(b, clk, "sent", 0, "UP")
	recovery := wantAlerts(t, ask(b, "r1"), 1, "recovery")
	if recovery[0].NotificationType != domain.NotificationRecovery {
		t.Fatalf("expected the recovery, got %+v", recovery)
	}
	b.SubmitActionResults([]domain.NotificationResult{{RequestID: recovery[0].ID, Attempt: 1, HostName: "sent", Success: true}})
	report(b, clk, "sent", 2, "DOWN again")
	wantAlerts(t, ask(b, "r1"), 1, "second incident of the same host")
}

func TestAlerts_LostAnswerIsOfferedToTheSameProcessOnly(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC))
	reg := newFlakyRegister()
	d := newAlertScheduler(t, "sched", reg, clk, "")
	activate(t, d, 1, false, "h")
	report(d, clk, "h", 2, "DOWN")
	first := wantAlerts(t, ask(d, "r1"), 1, "first")

	clk.Advance(29 * time.Second)
	d.tick()
	wantAlerts(t, ask(d, "r1"), 0, "before the deadline")
	clk.Advance(2 * time.Second)
	d.tick()
	wantAlerts(t, ask(d, "r2"), 0, "another process")
	if again := wantAlerts(t, ask(d, "r1"), 1, "same process after the deadline"); again[0].ID != first[0].ID || again[0].Attempt != 1 {
		t.Fatalf("expected the same attempt of the same alert, got %+v", again)
	}

	// r1 never comes back: the alert is reported, and nobody gets it.
	clk.Advance(2 * time.Minute)
	d.tick()
	wantAlerts(t, ask(d, "r2"), 0, "after r1 is gone")
	wantAlerts(t, ask(d, "r1"), 0, "once closed")
	if d.UnconfirmedActions() != 1 || reg.statuses("h")[domain.OutboxUnconfirmed] != 1 {
		t.Fatalf("expected one unconfirmed alert, got %d and %v", d.UnconfirmedActions(), reg.statuses("h"))
	}
	// A very late report settles it.
	d.SubmitActionResults([]domain.NotificationResult{{RequestID: first[0].ID, Attempt: 1, Success: true}})
	if got := reg.statuses("h"); got[domain.OutboxDelivered] != 1 {
		t.Fatalf("register says %v, want delivered", got)
	}
}

func TestAlerts_OnlyProvenFailuresAreRetried(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC))
	reg := newFlakyRegister()
	d := newAlertScheduler(t, "sched", reg, clk, "")
	activate(t, d, 1, false, "h")
	report(d, clk, "h", 2, "DOWN")

	first := wantAlerts(t, ask(d, "r1"), 1, "first")
	d.SubmitActionResults([]domain.NotificationResult{{RequestID: first[0].ID, Attempt: 1, NotSent: true, Error: "connection refused"}})
	clk.Advance(3 * time.Second)
	second := wantAlerts(t, ask(d, "r1"), 1, "retry")
	// The first report arrives twice: it says nothing about the second attempt.
	d.SubmitActionResults([]domain.NotificationResult{{RequestID: first[0].ID, Attempt: 1, NotSent: true, Error: "connection refused"}})
	clk.Advance(10 * time.Second)
	wantAlerts(t, ask(d, "r1"), 0, "after a repeated report")

	d.SubmitActionResults([]domain.NotificationResult{{RequestID: second[0].ID, Attempt: 2, Error: "502 bad gateway"}})
	clk.Advance(time.Minute)
	d.tick()
	wantAlerts(t, ask(d, "r1"), 0, "after an ambiguous failure")
	if got := reg.statuses("h"); got[domain.OutboxUnconfirmed] != 1 {
		t.Fatalf("register says %v, want unconfirmed", got)
	}
}

func TestAlerts_DatabaseOutage_AlertsWaitAndChecksGoOn(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC))
	reg := newFlakyRegister()
	d := newAlertScheduler(t, "sched", reg, clk, t.TempDir()) // a journal alone is not enough
	activate(t, d, 1, false, "h")

	reg.down()
	report(d, clk, "h", 2, "DOWN")
	for range 7 { // half an hour, with a reminder due every 5 minutes
		wantAlerts(t, ask(d, "r1"), 0, "during the outage")
		clk.Advance(5 * time.Minute)
		d.tick()
		if len(d.LeaseChecks("p", 10)) != 1 {
			t.Fatal("checks must go on during the outage")
		}
		report(d, clk, "h", 2, "still DOWN")
	}

	reg.up()
	clk.Advance(registerRetryDelay)
	d.tick()
	got := wantAlerts(t, ask(d, "r1"), 1, "when the database is back: one alert, not one per reminder")
	d.SubmitActionResults([]domain.NotificationResult{{RequestID: got[0].ID, Attempt: got[0].Attempt, Success: true}})
	clk.Advance(6 * time.Second)
	d.tick()
	wantAlerts(t, ask(d, "r1"), 0, "after the outage")
	if pending, _ := reg.Store.LoadPendingOutboxForHosts(context.Background(), []string{"h"}, 100); len(pending) != 0 {
		t.Fatalf("replaced reminders are still pending: %+v", pending)
	}
}

func TestAlerts_DatabaseOutage_AloneUsesTheJournal(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC))
	reg := newFlakyRegister()
	dir := t.TempDir()
	d := newAlertScheduler(t, "sched", reg, clk, dir)
	activate(t, d, 1, true, "confirmed", "unknown", "refused")

	reg.down()
	report(d, clk, "confirmed", 2, "DOWN")
	got := wantAlerts(t, ask(d, "r1"), 1, "alone, alerts leave during the outage")
	d.SubmitActionResults([]domain.NotificationResult{{RequestID: got[0].ID, Attempt: got[0].Attempt, Success: true}})
	report(d, clk, "unknown", 2, "DOWN")
	wantAlerts(t, ask(d, "r1"), 1, "second alert")
	report(d, clk, "refused", 2, "DOWN")
	got = wantAlerts(t, ask(d, "r1"), 1, "third alert")
	d.SubmitActionResults([]domain.NotificationResult{{RequestID: got[0].ID, Attempt: got[0].Attempt, NotSent: true, Error: "refused"}})

	// The process dies before the database is back, in the middle of a write.
	d.register.journal.close()
	path := journalPath(dir, "sched")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"dispatch":{"id":"torn"`)
	_ = f.Close()

	reg.up()
	clk.Advance(time.Minute)
	next := newAlertScheduler(t, "sched", reg, clk, dir)
	activate(t, next, 2, true, "confirmed", "unknown", "refused")
	for _, h := range []string{"confirmed", "unknown", "refused"} {
		report(next, clk, h, 2, "DOWN")
	}
	if got := wantAlerts(t, ask(next, "r1"), 1, "after the restart"); got[0].HostName != "refused" {
		t.Fatalf("only the alert that did not leave may be sent, got %+v", got)
	}
	want := map[string]int{domain.OutboxDelivered: 1, domain.OutboxUnconfirmed: 1, domain.OutboxDispatched: 1}
	if got := reg.statuses("confirmed", "unknown", "refused"); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("register says %v, want %v", got, want)
	}
	if next.UnconfirmedActions() != 1 {
		t.Fatalf("expected the unknown outcome to be reported once, got %d", next.UnconfirmedActions())
	}
	if raw, err := os.ReadFile(path); err != nil || strings.TrimSpace(string(raw)) != "" {
		t.Fatalf("journal must be empty once copied, got %q err=%v", raw, err)
	}
}

func TestAlerts_FailedTakeover(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC))
	reg := newFlakyRegister()
	a := newAlertScheduler(t, "sched-a", reg, clk, "")
	b := newAlertScheduler(t, "sched-b", reg, clk, "")
	activate(t, a, 1, false, "stays", "moves")
	take := func(epoch int64) error {
		return b.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "c", Active: true, Slice: alertSlice("moves"), LeaderEpoch: 1, SchedulerEpoch: epoch})
	}

	// Without an answer from the register, b activates in degraded check-only / alerts-held mode (H5):
	// active checks keep running while alerts stay strictly held, and a continues owning the host.
	reg.down()
	if err := take(2); err != nil || !b.Active() || !b.needsConfig.Load() {
		t.Fatalf("expected degraded check-only activation on unreachable register, got err=%v active=%v needsConfig=%v", err, b.Active(), b.needsConfig.Load())
	}
	report(b, clk, "moves", 2, "DOWN")
	if got := ask(b, "r1"); len(got) != 0 {
		t.Fatalf("expected degraded b to hold alerts while outbox ownership is stale, got %+v", got)
	}
	reg.up()
	clk.Advance(registerRetryDelay)
	// Even after reg recovers, b still holds alerts until Arbiter re-pushes and TakeOverAlerts succeeds.
	if got := ask(b, "r1"); len(got) != 0 {
		t.Fatalf("expected degraded b to keep holding alerts until ownership takeover succeeds, got %+v", got)
	}
	report(a, clk, "moves", 2, "DOWN")
	first := wantAlerts(t, ask(a, "r1"), 1, "after a takeover that did not happen")
	a.SubmitActionResults([]domain.NotificationResult{{RequestID: first[0].ID, Attempt: 1, HostName: "moves", Success: true}})

	// This time the takeover happens in DB but b does not hear about it: b stays degraded with
	// alerts held (no duplicate alerts!) and requests config reconciliation from Arbiter.
	reg.set(func(op string) (bool, bool) { return false, op == "takeover" })
	if err := take(3); err != nil || !b.Active() || !b.needsConfig.Load() {
		t.Fatalf("expected degraded activation when takeover reply fails, got err=%v active=%v needsConfig=%v", err, b.Active(), b.needsConfig.Load())
	}
	reg.up()
	if got := ask(b, "r1"); len(got) != 0 {
		t.Fatalf("expected b to hold alerts after failed takeover reply, got %+v", got)
	}
	report(a, clk, "moves", 0, "UP")
	report(a, clk, "stays", 2, "DOWN")
	if got := wantAlerts(t, ask(a, "r1"), 1, "after losing a host"); got[0].HostName != "stays" {
		t.Fatalf("expected only the host a still owns, got %+v", got)
	}
	if !a.needsConfig.Load() {
		t.Fatal("a must ask the arbiter to sort out who owns the host")
	}

	// The Arbiter assigns everything to a again.
	activate(t, a, 4, false, "stays", "moves")
	if a.needsConfig.Load() {
		t.Fatal("a owns its hosts again")
	}
	report(a, clk, "moves", 0, "UP")
	if got := wantAlerts(t, ask(a, "r1"), 1, "after getting the host back"); got[0].HostName != "moves" || got[0].NotificationType != domain.NotificationRecovery {
		t.Fatalf("expected the recovery, got %+v", got)
	}

	// Older epochs are refused by the register too, which tells b where the numbering is.
	if err := take(3); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("expected ErrStaleEpoch, got %v", err)
	}
	if b.recordedSchedulerEpoch.Load() != 4 {
		t.Fatalf("expected b to report the recorded epoch 4, got %d", b.recordedSchedulerEpoch.Load())
	}
}

func TestAlerts_SameCommandThroughTwoWaysIsSentOnce(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC))
	d := newAlertScheduler(t, "sched", newFlakyRegister(), clk, "")
	slice := alertSlice("h")
	slice.Commands = append(slice.Commands, domain.Command{Name: "sms", CommandLine: "builtin://notify_log"})
	slice.NotificationWays = []domain.NotificationWay{
		{Name: "day", HostNotificationCommands: []string{"notify"}},
		{Name: "always", HostNotificationCommands: []string{"notify", "sms", "sms"}},
	}
	slice.Contacts[0].NotificationWays = []string{"day", "always"}
	if err := d.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "c", Active: true, Slice: slice}); err != nil {
		t.Fatal(err)
	}
	report(d, clk, "h", 2, "DOWN")
	wantAlerts(t, ask(d, "r1"), 2, "one per distinct command")
}

func TestAlertQueue_OrderAndReplacement(t *testing.T) {
	now := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	mk := func(id string, typ domain.NotificationType) *queuedAlert {
		return &queuedAlert{entry: domain.OutboxEntry{ID: id, Request: domain.NotificationRequest{ID: id, HostName: "h", NotificationType: typ}}}
	}
	ids := func(as []*queuedAlert) string {
		var out []string
		for _, a := range as {
			out = append(out, a.id())
		}
		return strings.Join(out, " ")
	}
	q := newAlertQueue(3)
	q.push(mk("p1", domain.NotificationProblem))
	if old, _ := q.push(mk("p2", domain.NotificationProblem)); old == nil || old.id() != "p1" {
		t.Fatalf("a reminder must replace the previous one, got %v", old)
	}
	q.push(mk("r2", domain.NotificationRecovery))
	if old, _ := q.push(mk("p3", domain.NotificationProblem)); old != nil {
		t.Fatalf("a new incident must not hide the previous one, got %v", old.id())
	}
	if _, ok := q.push(mk("r3", domain.NotificationRecovery)); ok {
		t.Fatal("the queue holds 3 alerts at most")
	}

	batch := q.pop("", 1, now)
	if ids(batch) != "p2" {
		t.Fatalf("first out = %q, want p2", ids(batch))
	}
	batch[0].notBefore = now.Add(time.Minute)
	if old := q.putBack(batch...); len(old) != 0 {
		t.Fatalf("p2 must come back before its recovery, dropped %q", ids(old))
	}
	if got := ids(q.pop("", 10, now)); got != "" {
		t.Fatalf("%q overtook an earlier alert of the same contact", got)
	}
	for _, want := range []string{"p2", "r2", "p3"} {
		batch := q.pop("", 10, now.Add(time.Minute))
		if ids(batch) != want {
			t.Fatalf("got %q, want %q", ids(batch), want)
		}
		q.handed[want] = &inflightAlert{queuedAlert: batch[0]}
		if got := ids(q.pop("", 10, now.Add(time.Minute))); got != "" {
			t.Fatalf("%q left before the outcome of %s was known", got, want)
		}
		delete(q.handed, want)
	}

	late := mk("p4", domain.NotificationProblem)
	q.push(mk("p5", domain.NotificationProblem))
	if old := q.putBack(late); ids(old) != "p4" || q.waitingCount() != 1 {
		t.Fatalf("an alert replaced while it was being sent must be dropped, got %q", ids(old))
	}
}

// chaosReactionner sends what it is given once per ID, like the ledger of the real one.
type chaosReactionner struct {
	instance string
	done     map[string]domain.NotificationResult
}

// TestAlerts_Chaos runs an unreliable installation: two Schedulers replacing each other and
// restarting, a Reactionner that dies, a database that fails before or after the commit, lost
// answers, lost reports and late saved state. No alert may ever be sent twice, and once
// everything works again, the current state of every host must have been announced.
func TestAlerts_Chaos(t *testing.T) {
	for seed := range chaosSeeds() {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			t.Parallel()
			runAlertChaos(t, seed)
		})
	}
}

// chaosSeeds covers 150 scenarios, or as many as SHINKEN_CHAOS_SEEDS asks for.
func chaosSeeds() uint64 {
	if n, err := strconv.ParseUint(os.Getenv("SHINKEN_CHAOS_SEEDS"), 10, 64); err == nil {
		return n
	}
	return 150
}

func runAlertChaos(t *testing.T, seed uint64) {
	var (
		rng    = rand.New(rand.NewPCG(seed, 7))
		chance = func(percent int) bool { return rng.IntN(100) < percent }
		clk    = clock.NewFake(time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC))
		reg    = newFlakyRegister()
		hosts  = []string{"h0", "h1", "h2"}
		epoch  = int64(1)
		trace  []string
	)
	note := func(format string, args ...any) { trace = append(trace, fmt.Sprintf(format, args...)) }
	// neverRecorded has the alerts whose Scheduler died before the database accepted them.
	var neverRecorded []domain.OutboxEntry
	calm := false
	reg.set(func(op string) (bool, bool) {
		if calm {
			return false, false
		}
		return chance(8), chance(8)
	})

	// The state Brokers saved, always late.
	saved := make(map[string]domain.HostStatus)
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var snap domain.RetentionSnapshot
		for _, h := range hosts {
			if st, ok := saved[h]; ok {
				snap.Hosts = append(snap.Hosts, st)
			}
		}
		rpc.WriteJSON(w, http.StatusOK, snap)
	}))
	defer broker.Close()

	start := func(name string) *Daemon { return newAlertScheduler(t, name, reg, clk, "") }
	scheds := []*Daemon{start("s0"), start("s1")}
	owner := 0
	push := func(i int) bool {
		epoch++
		slice := alertSlice(hosts...)
		for j := range slice.Hosts {
			slice.Hosts[j].NotificationInterval = 0 // no reminders: each incident is announced once
		}
		err := scheds[i].ApplyConfig(rpc.PushConfigRequest{
			ConfigHash: "c", Active: true, Slice: slice, LeaderEpoch: 1, SchedulerEpoch: epoch,
			Peers: rpc.PeerDirectory{BrokerURL: broker.URL},
		})
		note("push s%d epoch %d: %v", i, epoch, err)
		return err == nil
	}
	for !push(owner) {
	}

	incident := make(map[string]int)
	isDown := make(map[string]bool)
	sent := make(map[string]int)   // host|type|incident -> times really sent
	sentBy := make(map[string]int) // the same -> which Scheduler had it sent
	react := &chaosReactionner{instance: "r0", done: make(map[string]domain.NotificationResult)}
	reactGen := 0

	step := func() {
		clk.Advance(time.Duration(1+rng.IntN(8)) * time.Second)
		for _, h := range hosts {
			if !calm && chance(10) {
				isDown[h] = !isDown[h]
				if isDown[h] {
					incident[h]++
				}
				note("%s down=%v #%d", h, isDown[h], incident[h])
			}
			exit := 0
			if isDown[h] {
				exit = 2
			}
			for i, d := range scheds {
				if d.Active() && chance(60) {
					report(d, clk, h, exit, fmt.Sprintf("#%d", incident[h]))
					if i == owner && chance(40) {
						d.mu.Lock()
						saved[h] = *d.hosts[h].Clone()
						d.mu.Unlock()
					}
				}
			}
		}
		if !calm {
			switch {
			case chance(4): // the Arbiter prefers the other Scheduler and may not reach the old one
				next := 1 - owner
				if push(next) {
					if chance(50) {
						err := scheds[owner].ApplyConfig(rpc.PushConfigRequest{ConfigHash: "c", LeaderEpoch: 1, SchedulerEpoch: epoch})
						note("stop s%d: %v", owner, err)
					}
					owner = next
				}
			case chance(4):
				note("restart s%d", owner)
				for _, op := range scheds[owner].register.ops {
					if op.kind == opEnqueue {
						neverRecorded = append(neverRecorded, *op.entry)
					}
				}
				scheds[owner] = start(fmt.Sprintf("s%d", owner))
			case chance(3):
				reactGen++
				note("restart reactionner")
				react = &chaosReactionner{instance: fmt.Sprintf("r%d", reactGen), done: make(map[string]domain.NotificationResult)}
			}
		}
		if d := scheds[owner]; !d.Active() || d.needsConfig.Load() {
			push(owner)
		}
		for i, d := range scheds {
			d.tick()
			got := ask(d, react.instance)
			if !calm && chance(10) {
				note("answer of s%d lost (%d alerts)", i, len(got))
				continue
			}
			var results []domain.NotificationResult
			for _, a := range got {
				res, known := react.done[a.ID]
				if !known {
					res = domain.NotificationResult{RequestID: a.ID, HostName: a.HostName, NotificationType: a.NotificationType}
					switch {
					case !calm && chance(10):
						res.NotSent = true
						res.Error = "refused"
						note("s%d %s %s %s attempt %d refused", i, a.HostName, a.NotificationType, a.Output, a.Attempt)
					default:
						key := a.HostName + "|" + a.NotificationType + "|" + a.Output
						sent[key]++
						note("s%d SENT %s id=%s attempt %d", i, key, a.ID[:8], a.Attempt)
						if sent[key] > 1 {
							t.Fatalf("%s was sent twice\n%s", key, strings.Join(trace, "\n"))
						}
						sentBy[key] = i
						recovery := a.HostName + "|" + domain.NotificationRecovery + "|" + a.Output
						if a.NotificationType == domain.NotificationProblem && sent[recovery] > 0 && sentBy[recovery] == i {
							t.Fatalf("%s was sent after its recovery\n%s", key, strings.Join(trace, "\n"))
						}
						res.Success = calm || chance(80)
					}
					if !res.NotSent {
						react.done[a.ID] = res
					}
				}
				res.Attempt = a.Attempt
				results = append(results, res)
			}
			if !calm && chance(10) {
				note("report to s%d lost", i)
				continue
			}
			d.SubmitActionResults(results)
			if !calm && chance(10) {
				d.SubmitActionResults(results)
			}
		}
	}
	for range 120 {
		step()
	}
	calm = true
	for range 40 {
		step()
	}
	// Nothing may be lost silently either: the last alert about each host tells its current
	// state, and it was sent or is reported as failed or unconfirmed. The exception is an alert
	// that its Scheduler could not record before it died or lost the host.
	last := make(map[string]domain.OutboxEntry)
	for _, e := range reg.OutboxEntries() {
		if h := e.Request.HostName; !last[h].CreatedAt.After(e.CreatedAt) {
			last[h] = e
		}
	}
	neverRecorded = append(neverRecorded, reg.tooLate...)
	for _, h := range hosts {
		e, announced := last[h]
		if slices.ContainsFunc(neverRecorded, func(l domain.OutboxEntry) bool {
			return l.Request.HostName == h && !l.CreatedAt.Before(e.CreatedAt)
		}) {
			continue
		}
		want := domain.NotificationRecovery
		if isDown[h] {
			want = domain.NotificationProblem
		}
		if (announced || isDown[h]) && (e.Request.NotificationType != want || e.Status == domain.OutboxPending) {
			t.Errorf("%s down=%v #%d, but its last alert is %q %s (%s)\n%s",
				h, isDown[h], incident[h], e.Request.NotificationType, e.Request.Output, e.Status, strings.Join(trace, "\n"))
		}
	}
}
