// SPDX-License-Identifier: AGPL-3.0-or-later

package cluster

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/daemon/arbiter"
	"github.com/cepalle/shinken-go/internal/daemon/broker"
	"github.com/cepalle/shinken-go/internal/daemon/reactionner"
	"github.com/cepalle/shinken-go/internal/daemon/scheduler"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/netguard"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/database"
	"github.com/cepalle/shinken-go/internal/store/database/databasetest"
	"github.com/cepalle/shinken-go/internal/store/docstore"
	"github.com/cepalle/shinken-go/internal/store/docstore/enginetest"
)

// These tests break one part of a running cluster at a time. They check that alerts leave, and
// each of them once, and that the state of the hosts reaches the database soon afterwards.

const (
	soon  = 12 * time.Second
	quiet = 1500 * time.Millisecond // how long to wait for something that must not happen
)

// databaseLink is a TCP relay in front of the database that can be cut.
type databaseLink struct {
	ln     net.Listener
	target string
	mu     sync.Mutex
	down   bool
	// frozen, when set, is closed once the link carries data again.
	frozen chan struct{}
	conns  map[net.Conn]bool
}

func newDatabaseLink(t *testing.T, dsn string) (*databaseLink, string) {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil || u.Host == "" {
		t.Skip("this test needs the address of the database as a URL")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := &databaseLink{ln: ln, target: u.Host, conns: make(map[net.Conn]bool)}
	t.Cleanup(func() { _ = ln.Close(); l.cut() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go l.relay(c)
		}
	}()
	u.Host = ln.Addr().String()
	return l, u.String()
}

func (l *databaseLink) relay(c net.Conn) {
	db, err := net.Dial("tcp", l.target)
	if err != nil {
		_ = c.Close()
		return
	}
	l.mu.Lock()
	if l.down {
		_, _ = c.Close(), db.Close()
		l.mu.Unlock()
		return
	}
	l.conns[c], l.conns[db] = true, true
	l.mu.Unlock()
	var wg sync.WaitGroup
	for _, pair := range [][2]net.Conn{{c, db}, {db, c}} {
		wg.Go(func() {
			_, _ = io.Copy(&gate{pair[0], l}, pair[1])
			_, _ = c.Close(), db.Close()
		})
	}
	wg.Wait()
	l.mu.Lock()
	delete(l.conns, c)
	delete(l.conns, db)
	l.mu.Unlock()
}

func (l *databaseLink) cut() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.down = true
	for c := range l.conns {
		_ = c.Close()
	}
}

func (l *databaseLink) restore() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.down = false
}

// freeze stops the data without closing anything, like a cable that is unplugged.
func (l *databaseLink) freeze() (thaw func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.frozen = make(chan struct{})
	return sync.OnceFunc(func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		close(l.frozen)
		l.frozen = nil
	})
}

type gate struct {
	net.Conn
	link *databaseLink
}

func (g *gate) Write(p []byte) (int, error) {
	g.link.mu.Lock()
	frozen := g.link.frozen
	g.link.mu.Unlock()
	if frozen != nil {
		<-frozen
	}
	return g.Conn.Write(p)
}

// alertSink counts the alerts that really left, by type and host.
type alertSink struct {
	mu   sync.Mutex
	sent map[string]int
}

func newAlertSink() *alertSink { return &alertSink{sent: make(map[string]int)} }

func (a *alertSink) add(kind domain.NotificationType, host string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sent[kind+" "+host]++
}

func (a *alertSink) snapshot() map[string]int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return maps.Clone(a.sent)
}

func (a *alertSink) Send(_ context.Context, req domain.NotificationRequest) domain.NotificationResult {
	a.add(req.NotificationType, req.HostName)
	return domain.NotificationResult{RequestID: req.ID, Kind: req.Kind, HostName: req.HostName, Success: true}
}

func (a *alertSink) ServeHTTP(_ http.ResponseWriter, r *http.Request) {
	var p struct {
		HostName         string                  `json:"host_name"`
		NotificationType domain.NotificationType `json:"notification_type"`
	}
	if err := json.NewDecoder(r.Body).Decode(&p); err == nil {
		a.add(p.NotificationType, p.HostName)
	}
}

// expect waits for these alerts, and fails if any other left or if one left twice.
func (a *alertSink) expect(t *testing.T, step string, want ...string) {
	t.Helper()
	wanted := make(map[string]int)
	for _, w := range want {
		wanted[w] = 1
	}
	waitUntil(t, step+": alerts", func() (bool, string) {
		got := a.snapshot()
		return len(got) >= len(wanted), fmt.Sprintf("got %v, want %v", got, wanted)
	})
	if got := a.snapshot(); !maps.Equal(got, wanted) {
		t.Fatalf("%s: alerts sent = %v, want %v", step, got, wanted)
	}
}

func waitUntil(t *testing.T, what string, ok func() (bool, string)) {
	t.Helper()
	var state string
	for deadline := time.Now().Add(soon); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		var done bool
		if done, state = ok(); done {
			return
		}
	}
	t.Fatalf("%s: not after %s: %s", what, soon, state)
}

func setHost(t *testing.T, s *scheduler.Daemon, host string, exitCode int) {
	t.Helper()
	waitUntil(t, "send a result for "+host, func() (bool, string) {
		err := s.ExecuteCommand(domain.ExternalCommand{
			Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost,
			HostName: host, ExitCode: exitCode, Output: fmt.Sprintf("exit %d", exitCode),
		})
		return err == nil && s.Active(), fmt.Sprintf("active=%v err=%v", s.Active(), err)
	})
}

func expectStored(t *testing.T, st store.Store, host string, want domain.HostState) {
	t.Helper()
	waitUntil(t, "store the state of "+host, func() (bool, string) {
		h, err := st.GetHost(t.Context(), host)
		if err != nil {
			return false, err.Error()
		}
		return h.State == want, fmt.Sprintf("stored state %v, want %v", h.State, want)
	})
}

// expectRegister checks that the register ends up knowing that every alert was delivered.
func (db *outageDatabase) expectRegister(t *testing.T, delivered int) {
	t.Helper()
	waitUntil(t, "record the alerts", func() (bool, string) {
		register, err := db.register(t.Context())
		sent := len(register[domain.OutboxDelivered])
		return err == nil && sent == delivered && len(register) == 1, fmt.Sprintf("%v, want %d delivered, err=%v", register, delivered, err)
	})
}

func writeOutageConfig(t *testing.T, command string, hosts ...string) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("define timeperiod {\n timeperiod_name 24x7\n")
	for _, day := range []string{"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"} {
		b.WriteString(" " + day + " 00:00-24:00\n")
	}
	b.WriteString("}\ndefine command {\n command_name ok\n command_line builtin://check_dummy 0 OK\n}\n")
	b.WriteString("define command {\n command_name alert\n command_line " + command + "\n}\n")
	b.WriteString(`define contact {
 contact_name oncall
 host_notification_period 24x7
 service_notification_period 24x7
 host_notification_options d,u,r
 host_notification_commands alert
 service_notification_commands alert
}
`)
	for _, h := range hosts {
		b.WriteString("define host {\n host_name " + h + `
 address 10.0.0.1
 check_command ok
 active_checks_enabled 0
 max_check_attempts 1
 check_period 24x7
 notification_period 24x7
 notification_interval 0
 contacts oncall
}
`)
	}
	dir := t.TempDir()
	for name, content := range map[string]string{"shinken.cfg": "cfg_file=base.cfg\n", "base.cfg": b.String()} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// outageDatabase is a database seen through a link that can be cut, and directly.
type outageDatabase struct {
	link *databaseLink
	// direct never goes through the link, and open returns another store that does.
	direct store.Store
	open   func() store.Store
	// register returns the hosts of the recorded alerts, by status.
	register func(ctx context.Context) (map[string][]string, error)
}

// onEveryDatabase runs a test on each kind of database that the environment gives.
func onEveryDatabase(t *testing.T, schema string, test func(t *testing.T, db *outageDatabase)) {
	t.Helper()
	through := func(t *testing.T, dsn string, db *outageDatabase) {
		t.Helper()
		kind, err := database.Of(dsn)
		if err != nil {
			t.Fatal(err)
		}
		link, linkedDSN := newDatabaseLink(t, dsn)
		db.link = link
		db.open = func() store.Store {
			st, err := kind.Open(t.Context(), linkedDSN, database.Options{AutoMigrate: true})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(st.Close)
			return st
		}
		test(t, db)
	}
	t.Run("PostgreSQL", func(t *testing.T) {
		t.Parallel()
		st, dsn := openPostgresSchema(t, schema)
		through(t, dsn, &outageDatabase{direct: st, register: func(ctx context.Context) (map[string][]string, error) {
			rows, err := st.Pool().Query(ctx, "SELECT status, request_json->>'host_name' FROM notification_outbox")
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			out := make(map[string][]string)
			for rows.Next() {
				var status, host string
				if err := rows.Scan(&status, &host); err != nil {
					return nil, err
				}
				out[status] = append(out[status], host)
			}
			return out, rows.Err()
		}})
	})
	for _, server := range databasetest.Servers() {
		t.Run(server.Name, func(t *testing.T) {
			t.Parallel()
			target := server.Databases(t)(t)
			st := enginetest.Open(t, target.Open(t))
			eng := target.Open(t)
			t.Cleanup(eng.Close)
			through(t, target.URL, &outageDatabase{direct: st, register: func(ctx context.Context) (map[string][]string, error) {
				docs, err := eng.Scan(ctx, docstore.Table{Name: "alert_outbox"}, docstore.Range{Limit: 1000})
				out := make(map[string][]string)
				for _, d := range docs {
					var alert struct{ Entry store.OutboxEntry }
					if err := json.Unmarshal(d.Body, &alert); err != nil {
						return nil, err
					}
					out[alert.Entry.Status] = append(out[alert.Entry.Status], alert.Entry.Request.HostName)
				}
				return out, err
			}})
		})
	}
}

// A single server loses its database, then gets it back, then restarts.
func TestOutage_AllInOneWithoutDatabaseThenRestarted(t *testing.T) {
	t.Parallel()
	onEveryDatabase(t, "shinken_outage_single", testOutageAllInOne)
}

func testOutageAllInOne(t *testing.T, db *outageDatabase) {
	linked := db.open()
	sink := newAlertSink()
	hook := httptest.NewServer(sink)
	defer hook.Close()
	dir := writeOutageConfig(t, "builtin://notify_webhook "+hook.URL, "h1", "h2", "h3")

	start := func() (*AllInOne, func()) {
		aio, err := NewAllInOne(AllInOneOptions{
			ConfigDir: dir, Token: "outage-token", Store: linked, Logger: quietLogger(),
			NotifierNetPolicy: &netguard.Policy{AllowLoopback: true},
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); _ = aio.Run(ctx) }()
		return aio, func() { cancel(); <-done }
	}
	aio, stop := start()
	defer func() { stop() }()

	setHost(t, aio.Scheduler, "h1", 1)
	sink.expect(t, "everything works", "PROBLEM h1")
	expectStored(t, db.direct, "h1", domain.HostDown)

	db.link.cut()
	setHost(t, aio.Scheduler, "h2", 1)
	setHost(t, aio.Scheduler, "h1", 0)
	sink.expect(t, "database down", "PROBLEM h1", "PROBLEM h2", "RECOVERY h1")
	time.Sleep(quiet)
	if lag := aio.Broker.IngestLag(); lag < quiet/2 {
		t.Errorf("the ingestion lag is %s during an outage", lag)
	}
	if held := aio.Scheduler.Info().Stats.AlertsHeld; held != 0 {
		t.Errorf("%d alerts held on a single server", held)
	}

	db.link.restore()
	expectStored(t, db.direct, "h2", domain.HostDown)
	expectStored(t, db.direct, "h1", domain.HostUp)
	db.expectRegister(t, 3)

	stop()
	aio, stop = start()
	setHost(t, aio.Scheduler, "h3", 1)
	expectStored(t, db.direct, "h3", domain.HostDown)
	setHost(t, aio.Scheduler, "h2", 0)
	expectStored(t, db.direct, "h2", domain.HostUp)
	sink.expect(t, "after a restart", "PROBLEM h1", "PROBLEM h2", "RECOVERY h1", "PROBLEM h3", "RECOVERY h2")
	time.Sleep(quiet)
	sink.expect(t, "nothing is sent again", "PROBLEM h1", "PROBLEM h2", "RECOVERY h1", "PROBLEM h3", "RECOVERY h2")
	db.expectRegister(t, 5)
}

type runningDaemon struct {
	srv    *httptest.Server
	cancel context.CancelFunc
	done   chan struct{}
}

// kill stops a daemon without letting it say goodbye to the others.
func (r *runningDaemon) kill() {
	r.srv.Listener.Close()
	r.srv.CloseClientConnections()
	r.cancel()
	<-r.done
}

type daemon interface {
	Handler() http.Handler
	Run(ctx context.Context) error
}

// startDaemon builds a daemon that knows the address it listens on, and runs it.
func startDaemon[D daemon](t *testing.T, build func(port int) (D, error)) (D, *runningDaemon, int) {
	t.Helper()
	srv := httptest.NewUnstartedServer(nil)
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	d, err := build(port)
	if err != nil {
		t.Fatal(err)
	}
	srv.Config.Handler = d.Handler()
	srv.Start()
	ctx, cancel := context.WithCancel(context.Background())
	r := &runningDaemon{srv: srv, cancel: cancel, done: make(chan struct{})}
	go func() { defer close(r.done); _ = d.Run(ctx) }()
	t.Cleanup(func() { r.kill(); srv.Close() })
	return d, r, port
}

// Separate daemons lose their Arbiter, then a Scheduler, then the database.
func TestOutage_ClusterLosesEachPart(t *testing.T) {
	t.Parallel()
	onEveryDatabase(t, "shinken_outage_cluster", testOutageCluster)
}

func testOutageCluster(t *testing.T, db *outageDatabase) {
	const token, loopback = "outage-token", "127.0.0.1"
	sink, log := newAlertSink(), quietLogger()
	dir := writeOutageConfig(t, "builtin://notify_log", "h1", "h2", "h3", "h4", "h5")

	newScheduler := func(name string) (*scheduler.Daemon, *runningDaemon, int) {
		return startDaemon(t, func(port int) (*scheduler.Daemon, error) {
			return scheduler.New(scheduler.Options{Name: name, Realm: "All", Address: loopback, Port: port, Token: token, Outbox: db.open(), Logger: log})
		})
	}
	s1, s1Run, s1Port := newScheduler("s1")
	s2, _, s2Port := newScheduler("s2")
	_, _, reactPort := startDaemon(t, func(port int) (*reactionner.Daemon, error) {
		return reactionner.New(reactionner.Options{Name: "r1", Realm: "All", Address: loopback, Port: port, Token: token, Notifier: sink, Logger: log})
	})
	_, _, brokerPort := startDaemon(t, func(port int) (*broker.Daemon, error) {
		return broker.New(broker.Options{Name: "b1", Realm: "All", Address: loopback, Port: port, Token: token, Store: db.open(), Logger: log})
	})
	startArbiter := func() (*arbiter.Daemon, *runningDaemon) {
		a, run, _ := startDaemon(t, func(port int) (*arbiter.Daemon, error) {
			return arbiter.New(arbiter.Options{
				Name: "a1", ConfigDir: dir, Address: loopback, Port: port, Token: token, Store: db.open(), Logger: log,
				HeartbeatInterval: 200 * time.Millisecond, MaxMissed: 3, LeaseTTL: 2 * time.Second,
				Satellites: []domain.SatelliteConfig{
					{Name: "s1", Role: domain.RoleScheduler, Realm: "All", Address: loopback, Port: s1Port},
					{Name: "s2", Role: domain.RoleScheduler, Realm: "All", Address: loopback, Port: s2Port, Spare: true},
					{Name: "r1", Role: domain.RoleReactionner, Realm: "All", Address: loopback, Port: reactPort},
					{Name: "b1", Role: domain.RoleBroker, Realm: "All", Address: loopback, Port: brokerPort},
				},
			})
		})
		return a, run
	}
	_, arbiterRun := startArbiter()

	setHost(t, s1, "h1", 1)
	sink.expect(t, "everything works", "PROBLEM h1")
	expectStored(t, db.direct, "h1", domain.HostDown)

	arbiterRun.kill()
	time.Sleep(16 * time.Second) // more than what a Scheduler waits before it notices
	if !s1.Active() {
		t.Fatal("the scheduler stopped because the arbiter is silent")
	}
	setHost(t, s1, "h2", 1)
	sink.expect(t, "arbiter down", "PROBLEM h1", "PROBLEM h2")
	expectStored(t, db.direct, "h2", domain.HostDown)

	arb, _ := startArbiter()
	waitUntil(t, "arbiter back in charge", func() (bool, string) { return arb.Active(), "standby" })
	setHost(t, s1, "h3", 1)
	expectStored(t, db.direct, "h3", domain.HostDown)
	sink.expect(t, "arbiter back", "PROBLEM h1", "PROBLEM h2", "PROBLEM h3")
	// Killed before it notes that an alert left, a Scheduler leaves it unconfirmed.
	db.expectRegister(t, 3)

	s1Run.kill()
	setHost(t, s2, "h4", 1)
	expectStored(t, db.direct, "h4", domain.HostDown)
	time.Sleep(quiet)
	sink.expect(t, "the spare took over", "PROBLEM h1", "PROBLEM h2", "PROBLEM h3", "PROBLEM h4")

	db.link.cut()
	setHost(t, s2, "h5", 1)
	waitUntil(t, "hold the alert", func() (bool, string) {
		held := s2.Info().Stats.AlertsHeld
		return held == 1, fmt.Sprintf("%d alerts held", held)
	})
	time.Sleep(quiet)
	sink.expect(t, "database down", "PROBLEM h1", "PROBLEM h2", "PROBLEM h3", "PROBLEM h4")

	db.link.restore()
	all := []string{"PROBLEM h1", "PROBLEM h2", "PROBLEM h3", "PROBLEM h4", "PROBLEM h5"}
	sink.expect(t, "database back", all...)
	expectStored(t, db.direct, "h5", domain.HostDown)
	time.Sleep(quiet)
	sink.expect(t, "nothing is sent again", all...)
	db.expectRegister(t, 5)
}

// A database that goes silent, without closing its connections, does not hold back the Schedulers
// that ask whether they may send an alert.
func TestOutage_SilentDatabase(t *testing.T) {
	t.Parallel()
	onEveryDatabase(t, "shinken_outage_silent", func(t *testing.T, db *outageDatabase) {
		const patience, grace = time.Second, 2 * time.Second
		st := db.open()
		if _, err := st.TakeOverAlerts(t.Context(), domain.AlertOwner{ID: "o", LeaderEpoch: 1, SchedulerEpoch: 1}, map[string]int64{"h": 0}); err != nil {
			t.Fatal(err)
		}
		var claims atomic.Int64
		claim := func() error {
			id := fmt.Sprint("alert-", claims.Add(1))
			ctx, cancel := context.WithTimeout(t.Context(), patience)
			defer cancel()
			start := time.Now()
			_, err := st.ClaimOutboxDispatch(ctx, "o", []store.OutboxEntry{{
				ID: id, IdempotencyKey: id, SchedulerName: "s", Attempts: 1, HostTerm: 1, Request: domain.NotificationRequest{HostName: "h"},
			}})
			if took := time.Since(start); took > patience+grace {
				t.Errorf("the answer took %s: %v", took, err)
			}
			return err
		}
		// Each round freezes the link at another moment of the transactions.
		for range 4 {
			stop := make(chan struct{})
			var wg sync.WaitGroup
			for range 3 {
				wg.Go(func() {
					for {
						select {
						case <-stop:
							return
						default:
							_ = claim()
						}
					}
				})
			}
			time.Sleep(150 * time.Millisecond)
			thaw := db.link.freeze()
			time.Sleep(patience + patience/2)
			close(stop)
			wg.Wait()
			thaw()
			waitUntil(t, "claim again", func() (bool, string) {
				err := claim()
				return err == nil, fmt.Sprint(err)
			})
		}
	})
}
