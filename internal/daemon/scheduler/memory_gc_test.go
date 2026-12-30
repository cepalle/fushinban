// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"container/heap"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestScheduler_DemoteFullStandbyClearsCatalogAnnotationsAndWarnings(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)
	s, err := New(Options{
		Name:   "sched-demote-clear",
		Clock:  clk,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	slice := &domain.RealmConfigSlice{
		Realm:       "All",
		UserMacros:  map[string]string{"$USER1$": "/usr/lib/nagios/plugins"},
		TimePeriods: []domain.TimePeriod{{Name: "24x7"}},
		Commands: []domain.Command{
			{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"},
			{Name: "notify", CommandLine: "builtin://notify_log"},
		},
		Contacts: []domain.Contact{{
			Name:                     "oncall",
			HostNotificationsEnabled: true,
			HostNotificationCommands: []string{"notify"},
		}},
		ContactGroups:    []domain.ContactGroup{{Name: "ops", Members: []string{"oncall"}}},
		NotificationWays: []domain.NotificationWay{{Name: "email", HostNotificationCommands: []string{"notify"}}},
		Triggers:         []domain.Trigger{{Name: "tr1", Condition: "exit_code == 0", Action: domain.TriggerActionAddMetric, Target: "m", Value: "1", Enabled: true}},
		Hosts: []domain.Host{
			{Name: "h1", Address: "10.0.0.1", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, Realm: "All"},
			{Name: "h2", Address: "10.0.0.2", Parents: []string{"h1"}, CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, Realm: "All"},
		},
		Services: []domain.Service{
			{HostName: "h1", Description: "HTTP", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, Realm: "All"},
			{HostName: "h1", Description: "BP", BPRule: "h1,HTTP", Realm: "All"},
		},
		HostDependencies:    []domain.HostDependency{{HostName: "h1", DependentHostName: "h2"}},
		ServiceDependencies: []domain.ServiceDependency{{HostName: "h1", ServiceDescription: "HTTP", DependentHostName: "h1", DependentServiceDescription: "BP"}},
		HostEscalations:     []domain.HostEscalation{{HostName: "h1", FirstNotification: 1, Contacts: []string{"oncall"}}},
		ServiceEscalations:  []domain.ServiceEscalation{{HostName: "h1", ServiceDescription: "HTTP", FirstNotification: 1, Contacts: []string{"oncall"}}},
		CheckModulations:    []domain.CheckModulation{{Name: "cm1", CheckCommand: "chk", CheckPeriod: "24x7"}},
		ResultModulations:   []domain.ResultModulation{{Name: "rm1", ModulationPeriod: "24x7"}},
		BIModulations:       []domain.BusinessImpactModulation{{Name: "bm1", BusinessImpact: domain.ImpactHigh, ModulationPeriod: "24x7"}},
		MacroModulations:    []domain.MacroModulation{{Name: "mm1", ModulationPeriod: "24x7", Macros: map[string]string{"_X": "1"}}},
	}

	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash:     "cfg-active",
		Active:         true,
		LeaderEpoch:    1,
		SchedulerEpoch: 1,
		Slice:          slice,
	}); err != nil {
		t.Fatalf("ApplyConfig active: %v", err)
	}

	// Populate annotations and dictSyncWarnAt before full standby demotion.
	end := now.Add(time.Hour)
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdScheduleDowntime, ObjectType: domain.ObjectHost, HostName: "h1",
		Author: "ops", Comment: "maint", StartTime: &now, EndTime: &end,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdScheduleContactDowntime, ContactName: "oncall",
		Author: "ops", Comment: "pto", StartTime: &now, EndTime: &end,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdAcknowledge, ObjectType: domain.ObjectHost, HostName: "h1",
		Author: "ops", Comment: "ack",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdAddComment, ObjectType: domain.ObjectHost, HostName: "h1",
		Author: "ops", Comment: "note",
	}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.dictSyncWarnAt["http://old-broker:7772"] = now
	s.mu.Unlock()

	// Transition to full standby (Active=false, Drain=false).
	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash:     "cfg-active",
		Active:         false,
		Drain:          false,
		LeaderEpoch:    1,
		SchedulerEpoch: 2,
	}); err != nil {
		t.Fatalf("ApplyConfig standby: %v", err)
	}

	s.mu.Lock()
	if s.configHash != "cfg-active" {
		s.mu.Unlock()
		t.Fatalf("expected configHash preserved on standby, got %q", s.configHash)
	}
	if s.depGraph != nil || s.periods != nil ||
		len(s.dirtyGraphHosts) != 0 || len(s.dirtyGraphSvcs) != 0 ||
		len(s.sortedHosts) != 0 || len(s.hostServices) != 0 ||
		len(s.bpASTs) != 0 || len(s.bpCompiled) != 0 || len(s.bpByDep) != 0 || len(s.bpOrder) != 0 ||
		len(s.hostDeps) != 0 || len(s.hostDepsByDep) != 0 || len(s.svcDeps) != 0 || len(s.svcDepsByDep) != 0 ||
		len(s.hostEscs) != 0 || len(s.svcEscs) != 0 ||
		len(s.commands) != 0 || len(s.compiledCmds) != 0 ||
		len(s.contacts) != 0 || len(s.contactGrps) != 0 || len(s.contactGrpPtrs) != 0 ||
		len(s.notificationWays) != 0 || len(s.triggers) != 0 || len(s.compiledTriggers) != 0 ||
		len(s.userMacros) != 0 ||
		len(s.checkMods) != 0 || len(s.resultMods) != 0 || len(s.biMods) != 0 || len(s.macroMods) != 0 {
		s.mu.Unlock()
		t.Fatal("expected configCatalog fully cleared on non-draining standby demotion")
	}
	if len(s.downtimes) != 0 || len(s.contactDowntimes) != 0 || len(s.contactDowntimesByContact) != 0 ||
		len(s.acks) != 0 || len(s.acksByObj) != 0 || len(s.comments) != 0 ||
		len(s.downtimeDepth) != 0 || len(s.waitingFlexible) != 0 || len(s.overrides) != 0 || len(s.counts.standings) != 0 {
		s.mu.Unlock()
		t.Fatal("expected checkEngine annotation maps cleared on standby demotion")
	}
	if len(s.dictSyncWarnAt) != 0 {
		s.mu.Unlock()
		t.Fatalf("expected dictSyncWarnAt cleared on standby demotion, got %v", s.dictSyncWarnAt)
	}
	s.mu.Unlock()

	// Reactivating after full standby demotion must work cleanly without nil-map panics.
	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash:     "cfg-active-2",
		Active:         true,
		LeaderEpoch:    1,
		SchedulerEpoch: 3,
		Slice:          slice,
	}); err != nil {
		t.Fatalf("ApplyConfig reactivate: %v", err)
	}
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdScheduleDowntime, ObjectType: domain.ObjectHost, HostName: "h1",
		Author: "ops", Comment: "after-reactivate", StartTime: &now, EndTime: &end,
	}); err != nil {
		t.Fatalf("ExecuteCommand after reactivate: %v", err)
	}
}

func TestScheduler_PruneCompactedOutputsPrunesOutMetaAndDictSyncWarnAt(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)
	s, err := New(Options{
		Name:   "sched-prune-meta",
		Clock:  clk,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Direct unit check on pruneCompactedOutputsLocked for hostOutMeta and svcOutMeta.
	svcKeep := domain.ServiceKey{HostName: "h1", Description: "HTTP"}
	svcDrop := domain.ServiceKey{HostName: "h2", Description: "SSH"}
	s.mu.Lock()
	s.outputMetaMu.Lock()
	s.hostOutMeta["h1"] = outputMeta{checkCommand: "chk", realm: "All", sha256: "aaa"}
	s.hostOutMeta["h2"] = outputMeta{checkCommand: "chk", realm: "All", sha256: "bbb"}
	s.svcOutMeta[svcKeep] = outputMeta{checkCommand: "chk", realm: "All", sha256: "ccc"}
	s.svcOutMeta[svcDrop] = outputMeta{checkCommand: "chk", realm: "All", sha256: "ddd"}
	s.outputMetaMu.Unlock()

	s.pruneCompactedOutputsLocked(
		map[string]domain.Host{"h1": {Name: "h1"}},
		map[domain.ServiceKey]domain.Service{svcKeep: {HostName: "h1", Description: "HTTP"}},
	)
	s.outputMetaMu.RLock()
	_, hasH1 := s.hostOutMeta["h1"]
	_, hasH2 := s.hostOutMeta["h2"]
	_, hasSvcKeep := s.svcOutMeta[svcKeep]
	_, hasSvcDrop := s.svcOutMeta[svcDrop]
	s.outputMetaMu.RUnlock()
	s.mu.Unlock()

	if !hasH1 || hasH2 || !hasSvcKeep || hasSvcDrop {
		t.Fatalf("unexpected meta retention: h1=%v h2=%v svcKeep=%v svcDrop=%v", hasH1, hasH2, hasSvcKeep, hasSvcDrop)
	}

	// Verify ApplyConfig prunes removed brokers from dictSyncWarnAt.
	s.mu.Lock()
	s.dictSyncWarnAt["http://127.0.0.1:17771"] = now
	s.dictSyncWarnAt["http://127.0.0.1:17772"] = now
	s.mu.Unlock()

	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash:     "c-brk",
		Active:         true,
		LeaderEpoch:    1,
		SchedulerEpoch: 1,
		Peers: rpc.PeerDirectory{
			BrokerURL: "http://127.0.0.1:17772",
		},
	}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}
	s.mu.Lock()
	_, hasOld := s.dictSyncWarnAt["http://127.0.0.1:17771"]
	_, hasCur := s.dictSyncWarnAt["http://127.0.0.1:17772"]
	s.mu.Unlock()
	if hasOld || !hasCur {
		t.Fatalf("expected removed broker pruned from dictSyncWarnAt: old=%v cur=%v", hasOld, hasCur)
	}
}

func TestScheduler_LazyGrowingBrokRingWraparoundAndFetch(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)
	s, err := New(Options{
		Name:         "sched-ring-grow",
		Clock:        clk,
		MaxBroks:     1000, // non-power-of-2 ceiling: 256 -> 512 -> 1000
		MaxBrokBytes: 64 << 20,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Lazy allocation: New() must not allocate brokRing upfront.
	s.brokMu.Lock()
	if s.brokRing != nil {
		s.brokMu.Unlock()
		t.Fatalf("expected lazy nil brokRing at New(), got len=%d", len(s.brokRing))
	}
	s.brokMu.Unlock()

	s.mu.Lock()
	s.active = true
	s.activeAtomic.Store(true)
	s.mu.Unlock()

	// First append allocates initialBrokRingCap (256).
	firstSeq := s.emitDirectBrok(domain.BrokHostStatus, now, map[string]int{"i": 0})
	s.brokMu.Lock()
	if len(s.brokRing) != initialBrokRingCap {
		got := len(s.brokRing)
		s.brokMu.Unlock()
		t.Fatalf("expected initial brokRing len=%d, got %d", initialBrokRingCap, got)
	}
	s.brokMu.Unlock()

	// Force wraparound BEFORE growth by temporarily tightening maxBrokBytes so brokHead > 0.
	s.brokMu.Lock()
	s.maxBrokBytes = 2000
	s.brokMu.Unlock()
	for i := 1; i <= 300; i++ {
		s.emitDirectBrok(domain.BrokHostStatus, now, map[string]int{"i": i})
	}
	s.brokMu.Lock()
	wrappedHead := s.brokHead
	if wrappedHead == 0 {
		s.brokMu.Unlock()
		t.Fatal("expected non-zero brokHead after byte-budget wraparound")
	}
	// Relax byte budget and push enough broks to trigger 256 -> 512 -> 1000 growth AND subsequent cap eviction.
	s.maxBrokBytes = 64 << 20
	s.brokMu.Unlock()

	var lastSeq uint64
	for i := 301; i <= 1500; i++ {
		lastSeq = s.emitDirectBrok(domain.BrokHostStatus, now, map[string]int{"i": i})
	}

	s.brokMu.Lock()
	ringLen := len(s.brokRing)
	ringCount := s.brokCount
	baseSeq := s.brokBaseSeq
	s.brokMu.Unlock()

	if ringLen != 1000 || ringCount != 1000 {
		t.Fatalf("expected grown capped brokRing len=1000 count=1000, got len=%d count=%d", ringLen, ringCount)
	}
	if baseSeq != lastSeq-1000 {
		t.Fatalf("expected brokBaseSeq=%d, got %d (firstSeq=%d lastSeq=%d)", lastSeq-1000, baseSeq, firstSeq, lastSeq)
	}

	// FetchBroks from brokBaseSeq must return all 1000 broks in strictly ascending sequence order.
	batch := s.FetchBroks(baseSeq, 2000)
	if batch.Reset || len(batch.Broks) != 1000 {
		t.Fatalf("expected 1000 incremental broks without reset, got reset=%v len=%d", batch.Reset, len(batch.Broks))
	}
	for i, b := range batch.Broks {
		wantSeq := baseSeq + uint64(i+1)
		if b.Seq != wantSeq {
			t.Fatalf("brok[%d].Seq = %d, want %d", i, b.Seq, wantSeq)
		}
		var body map[string]int
		if err := json.Unmarshal(b.Payload, &body); err != nil {
			t.Fatalf("unmarshal brok[%d]: %v", i, err)
		}
		wantIdx := 501 + i
		if body["i"] != wantIdx {
			t.Fatalf("brok[%d] payload i=%d, want %d", i, body["i"], wantIdx)
		}
	}

	// FetchBroks from mid-buffer returns exact tail.
	mid := s.FetchBroks(lastSeq-10, 50)
	if mid.Reset || len(mid.Broks) != 10 || mid.Broks[0].Seq != lastSeq-9 || mid.Broks[9].Seq != lastSeq {
		t.Fatalf("unexpected mid FetchBroks: reset=%v len=%d", mid.Reset, len(mid.Broks))
	}
}

func TestAlertRegister_CompactOpsClearsTailPointers(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC))
	reg := newAlertRegister(memory.New(), "sched/boot", clk, slog.New(slog.NewTextHandler(io.Discard, nil)))

	checkTailCleared := func(t *testing.T, name string, ops []registerOp, limit int, journalSafe bool) {
		t.Helper()
		reg.mu.Lock()
		reg.ops = append([]registerOp(nil), ops...)
		origCap := cap(reg.ops)
		reg.compactOpsLocked(limit, journalSafe)
		kept := len(reg.ops)
		full := reg.ops[:origCap]
		for i := kept; i < origCap; i++ {
			if full[i].entry != nil || full[i].id != "" {
				reg.mu.Unlock()
				t.Fatalf("%s: tail slot %d was not cleared: %+v", name, i, full[i])
			}
		}
		reg.mu.Unlock()
	}

	e := &domain.OutboxEntry{ID: "a"}

	// Pass 1: opEnqueue superseded by opDispatched.
	checkTailCleared(t, "pass1", []registerOp{
		{kind: opEnqueue, id: "a", entry: e},
		{kind: opDispatched, id: "a", entry: e},
		{kind: opRetry, id: "b", attempt: 1},
		{kind: opRetry, id: "b", attempt: 2},
	}, 2, false)

	// Pass 2: drop opEnqueue entries.
	checkTailCleared(t, "pass2", []registerOp{
		{kind: opEnqueue, id: "a", entry: e},
		{kind: opEnqueue, id: "b", entry: e},
		{kind: opDispatched, id: "c", entry: e},
	}, 2, false)

	// Pass 3: drop terminal ops when journalSafe=true.
	checkTailCleared(t, "pass3", []registerOp{
		{kind: opDelivered, id: "a", attempt: 1, entry: e},
		{kind: opUnconfirmed, id: "b", attempt: 1, entry: e},
		{kind: opDispatched, id: "c", entry: e},
	}, 2, true)
}

func TestAlertJournal_LinearCompactionExactSelectionAndOrdering(t *testing.T) {
	dir := t.TempDir()
	j, left, err := openAlertJournal(dir, "sched-linear")
	if err != nil || len(left) != 0 {
		t.Fatalf("openAlertJournal: err=%v left=%d", err, len(left))
	}
	defer j.close()

	// Pre-populate 300 terminal records and 2 in-flight non-terminal records in one file,
	// then compact under a tight maxBytes budget.
	records := make([]journalRecord, 0, 602)
	for i := range 300 {
		id := fmt.Sprintf("term-%04d", i)
		records = append(records,
			journalRecord{Dispatch: &domain.OutboxEntry{ID: id, Attempts: 1, Request: domain.NotificationRequest{ID: id, HostName: "h1"}}},
			journalRecord{ID: id, Status: domain.OutboxDelivered, Attempt: 1},
		)
	}
	for i := range 2 {
		id := fmt.Sprintf("inflight-%d", i)
		records = append(records, journalRecord{
			Dispatch: &domain.OutboxEntry{ID: id, Attempts: 1, Request: domain.NotificationRequest{ID: id, HostName: "h1"}},
		})
	}
	j.maxBytes = 10 << 20
	if err := j.append(false, records...); err != nil {
		t.Fatalf("initial append: %v", err)
	}

	// Compute exact byte budget for the 2 in-flight records plus the 3 newest terminal records.
	var wantBudget int64
	for i := 297; i < 300; i++ {
		id := fmt.Sprintf("term-%04d", i)
		b, encErr := encodeFoldedJournalRecord(journalRecord{
			Dispatch: &domain.OutboxEntry{ID: id, Attempts: 1, Request: domain.NotificationRequest{ID: id, HostName: "h1"}},
			Status:   domain.OutboxDelivered,
			Attempt:  1,
		})
		if encErr != nil {
			t.Fatal(encErr)
		}
		wantBudget += int64(len(b))
	}
	for i := range 2 {
		id := fmt.Sprintf("inflight-%d", i)
		b, encErr := encodeFoldedJournalRecord(journalRecord{
			Dispatch: &domain.OutboxEntry{ID: id, Attempts: 1, Request: domain.NotificationRequest{ID: id, HostName: "h1"}},
			Status:   domain.OutboxDispatched,
			Attempt:  1,
		})
		if encErr != nil {
			t.Fatal(encErr)
		}
		wantBudget += int64(len(b))
	}

	j.mu.Lock()
	j.maxBytes = wantBudget
	err = j.compactLocked(nil)
	j.mu.Unlock()
	if err != nil {
		t.Fatalf("compactLocked: %v", err)
	}

	info, err := os.Stat(j.path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != wantBudget {
		t.Fatalf("expected compacted size == %d, got %d", wantBudget, info.Size())
	}

	j.close()
	j2, recovered, err := openAlertJournal(dir, "sched-linear")
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer j2.close()

	// Must preserve the 3 newest terminal records followed by both in-flight records in exact order.
	if len(recovered) != 5 {
		t.Fatalf("expected exactly 5 recovered records (3 newest terminal + 2 in-flight), got %d", len(recovered))
	}
	wantIDs := []string{"term-0297", "term-0298", "term-0299", "inflight-0", "inflight-1"}
	for i, wantID := range wantIDs {
		if recovered[i].Dispatch.ID != wantID {
			t.Fatalf("recovered[%d].ID = %q, want %q", i, recovered[i].Dispatch.ID, wantID)
		}
	}

	// Hard-bound case: when non-terminal records alone exceed maxBytes, retain newest tail (at least 1).
	j2.mu.Lock()
	j2.maxBytes = 100
	err = j2.compactLocked([]journalRecord{{
		Dispatch: &domain.OutboxEntry{ID: "inflight-newest", Attempts: 1, Request: domain.NotificationRequest{ID: "inflight-newest", HostName: strings.Repeat("h", 40)}},
	}})
	j2.mu.Unlock()
	if err != nil {
		t.Fatalf("hard-bound compactLocked: %v", err)
	}
	j2.close()
	j3, hardRec, err := openAlertJournal(dir, "sched-linear")
	if err != nil {
		t.Fatalf("reopen hard-bound: %v", err)
	}
	defer j3.close()
	if len(hardRec) != 1 || hardRec[0].Dispatch.ID != "inflight-newest" {
		t.Fatalf("expected only newest non-terminal record retained under tiny maxBytes, got %+v", hardRec)
	}
}

func TestScheduler_HeapNilPopShrinkAndHandOverClearsStatus(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	// 1. checkHeap.Pop and leaseHeap.Pop clear backing array tail slots and shrink when oversized.
	var ch checkHeap
	for i := range shrinkThreshold + 200 {
		heap.Push(&ch, &scheduledItem{key: hostCheckKey(fmt.Sprintf("h-%d", i)), dueAt: now.Add(time.Duration(i) * time.Second)})
	}
	origCheckCap := cap(ch)
	for len(ch) > 10 {
		_ = heap.Pop(&ch)
	}
	// Tail slot just popped must be nil.
	if ch[:cap(ch)][len(ch)] != nil {
		t.Fatal("expected checkHeap.Pop to nil out popped slot")
	}
	ch.shrink()
	if cap(ch) >= origCheckCap {
		t.Fatalf("expected checkHeap.shrink to reduce cap from %d, got %d", origCheckCap, cap(ch))
	}

	var lh leaseHeap
	for i := range shrinkThreshold + 200 {
		heap.Push(&lh, &inflightLease{req: domain.CheckRequest{ID: fmt.Sprintf("chk-%d", i)}, deadline: now.Add(time.Duration(i) * time.Second)})
	}
	origLeaseCap := cap(lh)
	for len(lh) > 10 {
		_ = heap.Pop(&lh)
	}
	if lh[:cap(lh)][len(lh)] != nil {
		t.Fatal("expected leaseHeap.Pop to nil out popped slot")
	}
	lh.shrink()
	if cap(lh) >= origLeaseCap {
		t.Fatalf("expected leaseHeap.shrink to reduce cap from %d, got %d", origLeaseCap, cap(lh))
	}

	// 2. handOverLocked clears HostStatus/ServiceStatus on the in-flight alert without losing DB state.
	clk := clock.NewFake(now)
	reg := newFlakyRegister()
	d := newAlertScheduler(t, "sched-handover", reg, clk, "")
	activate(t, d, 1, false, "h1")
	report(d, clk, "h1", 2, "DOWN")
	leased := wantAlerts(t, ask(d, "r1"), 1, "initial lease")

	d.mu.Lock()
	handed := d.alerts.handed[leased[0].ID]
	if handed == nil {
		d.mu.Unlock()
		t.Fatal("expected alert in d.alerts.handed")
	}
	if handed.entry.HostStatus != nil || handed.entry.ServiceStatus != nil {
		d.mu.Unlock()
		t.Fatal("expected handOverLocked to clear entry.HostStatus and entry.ServiceStatus after claim")
	}
	d.mu.Unlock()

	// Retry on NotSent still succeeds cleanly.
	d.SubmitActionResults([]domain.NotificationResult{{
		RequestID: leased[0].ID, Attempt: leased[0].Attempt, HostName: "h1", NotSent: true, Error: "temp",
	}})
	clk.Advance(5 * time.Second)
	retried := wantAlerts(t, ask(d, "r1"), 1, "retry after NotSent")
	d.SubmitActionResults([]domain.NotificationResult{{
		RequestID: retried[0].ID, Attempt: retried[0].Attempt, HostName: "h1", Success: true,
	}})
	if got := reg.statuses("h1"); got[domain.OutboxDelivered] != 1 {
		t.Fatalf("expected delivered in register after retry, got %v", got)
	}
}
