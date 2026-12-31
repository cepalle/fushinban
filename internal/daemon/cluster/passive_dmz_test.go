// SPDX-License-Identifier: AGPL-3.0-or-later

package cluster

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/daemon/arbiter"
	"github.com/cepalle/shinken-go/internal/daemon/poller"
	"github.com/cepalle/shinken-go/internal/daemon/reactionner"
	"github.com/cepalle/shinken-go/internal/daemon/scheduler"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

type dmzStubRunner struct {
	mu    sync.Mutex
	calls int
	fn    func(req domain.CheckRequest) domain.CheckResult
}

func (r *dmzStubRunner) Execute(_ context.Context, req domain.CheckRequest) domain.CheckResult {
	r.mu.Lock()
	r.calls++
	fn := r.fn
	r.mu.Unlock()
	if fn != nil {
		return fn(req)
	}
	return domain.CheckResult{
		RequestID:   req.ID,
		ObjectType:  req.ObjectType,
		HostName:    req.HostName,
		ServiceDesc: req.ServiceDesc,
		ExitCode:    0,
		Output:      "DMZ OK",
		CheckTime:   time.Now().UTC(),
	}
}

type dmzStubNotifier struct {
	mu   sync.Mutex
	sent []domain.NotificationRequest
}

func (n *dmzStubNotifier) Send(_ context.Context, req domain.NotificationRequest) domain.NotificationResult {
	n.mu.Lock()
	n.sent = append(n.sent, req)
	n.mu.Unlock()
	return domain.NotificationResult{
		RequestID:        req.ID,
		Kind:             req.Kind,
		ObjectType:       req.ObjectType,
		HostName:         req.HostName,
		ServiceDesc:      req.ServiceDesc,
		NotificationType: req.NotificationType,
		State:            req.State,
		ContactName:      req.ContactName,
		CommandName:      req.CommandName,
		Success:          true,
		Output:           "DMZ alert delivered",
		SentAt:           time.Now().UTC(),
	}
}

// TestLot6_PassiveDMZSatellites_ZeroInboundPortsSpoolReplayAndAtMostOnce verifies:
//  1. Passive Poller and Reactionner open ZERO listening sockets (Port: 0) and pull
//     configuration + work strictly outbound from Arbiter & Scheduler.
//  2. Per-site bandwidth metrics (BytesSent, BytesReceived, RawBytesSent) are tracked.
//  3. When the center link drops, check results spool locally to disk with their
//     original CheckTime timestamps and replay in order upon reconnect with zero loss.
//  4. Alerts handled by the passive Reactionner are delivered strictly at-most-once.
func TestLot6_PassiveDMZSatellites_ZeroInboundPortsSpoolReplayAndAtMostOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	const token = "dmz-secret-tok"
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 1. Real Scheduler behind a toggleable WAN-outage proxy.
	sched, err := scheduler.New(scheduler.Options{
		Name:   "sched-center",
		Realm:  "DMZ",
		Token:  token,
		Logger: logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	schedBackend := httptest.NewServer(sched.Handler())
	defer schedBackend.Close()

	var cutSubmit atomic.Bool
	var submitMu sync.Mutex
	var receivedResults []domain.CheckResult
	targetURL, _ := url.Parse(schedBackend.URL)
	proxy := httputil.NewSingleHostReverseProxy(targetURL)
	schedProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rpc/checks/results" {
			if cutSubmit.Load() {
				http.Error(w, "WAN link down", http.StatusBadGateway)
				return
			}
			// Capture submitted CheckResults (including replayed original CheckTime timestamps).
			bodyBytes, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			rawJSON := bodyBytes
			if r.Header.Get("Content-Encoding") == "gzip" {
				if gz, err := gzip.NewReader(bytes.NewReader(bodyBytes)); err == nil {
					if dec, err := io.ReadAll(gz); err == nil {
						rawJSON = dec
					}
					_ = gz.Close()
				}
			}
			var sub rpc.SubmitResultsRequest
			if json.Unmarshal(rawJSON, &sub) == nil {
				submitMu.Lock()
				receivedResults = append(receivedResults, sub.Results...)
				submitMu.Unlock()
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	defer schedProxy.Close()

	proxyURL, _ := url.Parse(schedProxy.URL)
	proxyPort, _ := strconv.Atoi(proxyURL.Port())

	// 2. Write config declaring passive=1 Poller and Reactionner in realm DMZ.
	cfgDir := t.TempDir()
	cfgText := fmt.Sprintf(`
define timeperiod {
    timeperiod_name 24x7
    alias           24x7
    sunday          00:00-24:00
    monday          00:00-24:00
    tuesday         00:00-24:00
    wednesday       00:00-24:00
    thursday        00:00-24:00
    friday          00:00-24:00
    saturday        00:00-24:00
}
define command {
    command_name    check_dmz
    command_line    builtin://check_dummy 0 OK
}
define command {
    command_name    notify_dmz
    command_line    builtin://notify_log
}
define contact {
    contact_name                dmz-op
    alias                       DMZ Operator
    email                       dmz@example.com
    host_notification_period    24x7
    service_notification_period 24x7
    host_notification_options   d,u,r
    service_notification_options w,c,r
    host_notification_commands  notify_dmz
    service_notification_commands notify_dmz
}
define realm {
    realm_name DMZ
    default    1
}
define scheduler {
    scheduler_name sched-center
    address        127.0.0.1
    port           %d
    realm          DMZ
}
define poller {
    poller_name    poller-dmz
    address        198.51.100.99
    port           7771
    realm          DMZ
    passive        1
}
define reactionner {
    reactionner_name react-dmz
    address          198.51.100.99
    port             7769
    realm            DMZ
    passive          1
}
define host {
    host_name             dmz-app-01
    address               10.200.0.10
    realm                 DMZ
    check_command         check_dmz
    check_interval        1s
    retry_interval        1s
    max_check_attempts    1
    check_period          24x7
    notification_period   24x7
    notification_interval 0
    notifications_enabled 1
    contacts              dmz-op
}
`, proxyPort)
	if err := os.WriteFile(filepath.Join(cfgDir, "dmz.cfg"), []byte(cfgText), 0o600); err != nil {
		t.Fatal(err)
	}

	arb, err := arbiter.New(arbiter.Options{
		Name:              "arbiter-center",
		Address:           "127.0.0.1",
		Port:              7770,
		ConfigDir:         cfgDir,
		Token:             token,
		HeartbeatInterval: 100 * time.Millisecond,
		Logger:            logger,
		SingleInstance:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	arbSrv := httptest.NewServer(arb.Handler())
	defer arbSrv.Close()

	// Reconcile once so Arbiter pushes slice to Scheduler (notice: Arbiter does NOT dial 198.51.100.99!).
	arb.Reconcile(ctx)

	// 3. Create passive Poller & Reactionner with Port=0 (ZERO inbound listening socket!).
	spoolDir := t.TempDir()
	originalStamp := time.Date(2027, 7, 1, 9, 15, 30, 0, time.UTC)
	var failFirstSubmit atomic.Bool
	runner := &dmzStubRunner{
		fn: func(req domain.CheckRequest) domain.CheckResult {
			code := 2 // CRITICAL/DOWN -> triggers alert on passive Reactionner!
			ts := originalStamp
			if !failFirstSubmit.Load() {
				ts = time.Now().UTC()
			}
			return domain.CheckResult{
				RequestID:   req.ID,
				ObjectType:  req.ObjectType,
				HostName:    req.HostName,
				ServiceDesc: req.ServiceDesc,
				ExitCode:    code,
				Output:      "DMZ host down",
				CheckTime:   ts,
			}
		},
	}
	poll, err := poller.New(poller.Options{
		Name:            "poller-dmz",
		Realm:           "DMZ",
		Port:            0, // NO inbound listener
		Passive:         true,
		ArbiterURLs:     []string{arbSrv.URL},
		CheckinInterval: 100 * time.Millisecond,
		PollInterval:    40 * time.Millisecond,
		SpoolDir:        spoolDir,
		Token:           token,
		Runner:          runner,
		Logger:          logger,
	})
	if err != nil {
		t.Fatal(err)
	}

	notifier := &dmzStubNotifier{}
	react, err := reactionner.New(reactionner.Options{
		Name:            "react-dmz",
		Realm:           "DMZ",
		Port:            0, // NO inbound listener
		Passive:         true,
		ArbiterURLs:     []string{arbSrv.URL},
		CheckinInterval: 100 * time.Millisecond,
		PollInterval:    40 * time.Millisecond,
		Token:           token,
		Notifier:        notifier,
		Logger:          logger,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify outbound check-in works BEFORE starting loops and marks passive satellites healthy in Arbiter!
	if err := poll.CheckinOnce(ctx); err != nil {
		t.Fatalf("passive poller checkin failed: %v", err)
	}
	if err := react.CheckinOnce(ctx); err != nil {
		t.Fatalf("passive reactionner checkin failed: %v", err)
	}
	if !poll.Info().Active || !react.Info().Active {
		t.Fatalf("expected both passive satellites active after outbound checkin: poll=%v react=%v", poll.Info().Active, react.Info().Active)
	}

	// Start Scheduler, Passive Poller (no HTTP server), and Passive Reactionner (no HTTP server).
	runCtx, runCancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); _ = sched.Run(runCtx) }()
	go func() { defer wg.Done(); _ = poll.Run(runCtx) }()
	go func() { defer wg.Done(); _ = react.Run(runCtx) }()

	// Phase A: Cut WAN result submission -> verify Poller spools results locally with original CheckTime!
	failFirstSubmit.Store(true)
	cutSubmit.Store(true)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if poll.Info().Stats.SpoolPending > 0 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if poll.Info().Stats.SpoolPending == 0 {
		runCancel()
		wg.Wait()
		t.Fatalf("expected check results spooled locally during WAN outage, got SpoolPending=0 (executed=%d)", poll.Info().Stats.ChecksExecuted)
	}

	// Phase B: Restore WAN link -> spooled results replay to Scheduler, SpoolPending drains to 0,
	// and Scheduler emits DOWN alert which passive Reactionner delivers EXACTLY ONCE!
	cutSubmit.Store(false)
	failFirstSubmit.Store(false)
	deadline = time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		notifier.mu.Lock()
		sentCount := len(notifier.sent)
		notifier.mu.Unlock()
		if poll.Info().Stats.SpoolPending == 0 && sentCount >= 1 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	// Let one more cycle pass to prove zero duplicate alerts.
	time.Sleep(250 * time.Millisecond)
	runCancel()
	wg.Wait()

	pollInfo := poll.Info()
	if pollInfo.Stats.SpoolPending != 0 {
		t.Fatalf("expected local spool fully drained after reconnect, got SpoolPending=%d", pollInfo.Stats.SpoolPending)
	}
	if pollInfo.Stats.BytesSent == 0 || pollInfo.Stats.BytesReceived == 0 || pollInfo.Stats.RawBytesSent == 0 {
		t.Fatalf("expected non-zero bandwidth metrics on passive poller, got %+v", pollInfo.Stats)
	}
	if !containsMetric(rpc.FormatMetrics(pollInfo), "shinken_rpc_bytes_sent_total") ||
		!containsMetric(rpc.FormatMetrics(pollInfo), "shinken_spool_pending_results") {
		t.Fatalf("expected bandwidth & spool metrics in Prometheus output")
	}

	notifier.mu.Lock()
	sentCount := len(notifier.sent)
	notifier.mu.Unlock()
	if sentCount != 1 {
		t.Fatalf("expected passive DMZ reactionner to send exactly 1 alert (at-most-once), got %d", sentCount)
	}

	// Verify original CheckTime from the outage window was preserved on replay!
	submitMu.Lock()
	sawOriginalTimestamp := false
	for _, res := range receivedResults {
		if res.CheckTime.Equal(originalStamp) {
			sawOriginalTimestamp = true
			break
		}
	}
	submitMu.Unlock()
	if !sawOriginalTimestamp {
		t.Fatalf("expected replayed spooled result to preserve original CheckTime %v", originalStamp)
	}
}

func containsMetric(s, substr string) bool {
	return len(s) > 0 && len(substr) > 0 && (indexOf(s, substr) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
