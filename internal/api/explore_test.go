// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

// countingStore counts how many times the whole state is read.
type countingStore struct {
	*memory.Store
	reads atomic.Int64
}

func (c *countingStore) ListHosts(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, error) {
	if f.StatesOnly {
		c.reads.Add(1)
	}
	return c.Store.ListHosts(ctx, f)
}

func TestExploreAPI_DrillDownDiagnoseAndRedact(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	st := &countingStore{Store: memory.New()}
	srv := NewServer(Options{
		Broker: &stubBroker{cfgObjs: map[string]any{}}, Store: st, JWTSecret: strings.Repeat("e", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
	})
	admin, operator, viewer := seedTestUsers(t, srv, st)
	h := srv.Handler()

	var hosts []domain.HostStatus
	var services []domain.ServiceStatus
	since := now.Add(-10 * time.Minute)
	for i := range 5 {
		name := fmt.Sprintf("web-%d", i)
		hosts = append(hosts, domain.HostStatus{Name: name, Realm: "Paris", HostGroups: []string{"web"}, State: domain.HostUp})
		services = append(services, domain.ServiceStatus{
			HostName: name, Description: "HTTP", Realm: "Paris", State: domain.ServiceCritical, StateType: domain.StateHard, IsProblem: true,
			ActiveChecksEnabled: true, Output: fmt.Sprintf("refused after %d ms password=hunter2", i), CheckCommand: "check_http!secret", ProblemStartedAt: &since,
		})
	}
	if err := st.SyncSchedulerState(ctx, "s1", hosts, services); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveConfigRevision(ctx, domain.ConfigRevision{
		Path: "web.cfg", Author: "admin-secret-author", Content: "secret_cfg_body", CreatedAt: since.Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertDowntime(ctx, domain.Downtime{
		ID: "dt-web-0", ObjectType: domain.ObjectHost, HostName: "web-0",
		Author: "ops", Comment: "maintenance window", StartTime: since.Add(-30 * time.Minute), EndTime: since.Add(-2 * time.Minute),
		Fixed: true, Active: false,
	}); err != nil {
		t.Fatal(err)
	}

	get := func(token, path string, dst any) string {
		t.Helper()
		rec := doAPIReq(h, http.MethodGet, path, token, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), dst); err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		return rec.Body.String()
	}

	var realms, members ExploreResponse
	get(viewer, "/api/v1/explore", &realms)
	if realms.Total != 1 || realms.Items[0].Key != "Paris" || realms.Items[0].Unhandled != 5 || realms.GeneratedAt.IsZero() {
		t.Errorf("realms: %+v", realms)
	}
	body := get(viewer, "/api/v1/explore?group_by=service&hostgroup=web&show=unhandled&limit=2", &members)
	if members.Total != 5 || len(members.Items) != 2 || members.Limit != 2 || strings.Contains(body, "hunter2") {
		t.Errorf("services of the group, as a viewer: %s", body)
	}
	if body := get(admin, "/api/v1/explore?group_by=service&hostgroup=web&show=unhandled&limit=2", &members); !strings.Contains(body, "hunter2") {
		t.Errorf("the administrator got what was prepared for the viewer: %s", body)
	}

	var summaryOnly ExploreResponse
	get(viewer, "/api/v1/explore?group_by=host&summary_only=true", &summaryOnly)
	if summaryOnly.Summary.HostsTotal != 5 || summaryOnly.Summary.Unhandled != 5 || len(summaryOnly.Items) != 0 || summaryOnly.Total != 0 {
		t.Errorf("summary_only explore: %+v", summaryOnly)
	}

	var groups ProblemGroupsResponse
	body = get(viewer, "/api/v1/problems/groups", &groups)
	if groups.Total != 1 || groups.Items[0].Total != 5 || strings.Contains(body, "hunter2") {
		t.Fatalf("groups: %s", body)
	}
	var problems []store.ProblemSummary
	if body := get(viewer, "/api/v1/problems?symptom="+groups.Items[0].Key+"&limit=3", &problems); len(problems) != 3 || strings.Contains(body, "hunter2") {
		t.Errorf("members of the group: %s", body)
	}
	// Repeat identical searchProblems query to exercise resultMemo caching.
	get(viewer, "/api/v1/problems?symptom="+groups.Items[0].Key+"&limit=3", &problems)
	if len(problems) != 3 {
		t.Errorf("memoized members of the group: %d", len(problems))
	}
	get(viewer, "/api/v1/problems?state=warning", &problems)
	if len(problems) != 0 {
		t.Errorf("no warning, got %d", len(problems))
	}

	var d Diagnosis
	body = get(viewer, "/api/v1/diagnosis?host=web-0&service=HTTP", &d)
	if d.Similar.Total != 4 || d.Since == nil || strings.Contains(body, "hunter2") || strings.Contains(body, "check_http") || strings.Contains(body, "web.cfg") {
		t.Errorf("diagnosis for a viewer: %s", body)
	}
	if d.finding(findDowntimeEnded) == nil {
		t.Errorf("expected downtime_ended finding for web-0/HTTP: %+v", d.Findings)
	}
	d = Diagnosis{}
	if body := get(operator, "/api/v1/diagnosis?host=web-0&service=HTTP", &d); d.finding(findConfigChanged) == nil ||
		d.finding(findConfigChanged).Name != "web.cfg" ||
		strings.Contains(body, "admin-secret-author") ||
		strings.Contains(body, "secret_cfg_body") {
		t.Errorf("operator should receive redacted config clue (path+created_at only, zero content/author): %s", body)
	}
	d = Diagnosis{}
	get(admin, "/api/v1/diagnosis?host=web-0&service=HTTP", &d)
	if d.finding(findConfigChanged) == nil || d.Target.CheckCommand != "check_http!secret" {
		t.Errorf("diagnosis for an administrator: %+v", d)
	}
	d = Diagnosis{}
	get(viewer, "/api/v1/diagnosis?host=web-0", &d)
	if !d.Healthy {
		t.Errorf("the host itself is well: %+v", d)
	}

	for path, want := range map[string]int{
		"/api/v1/explore?group_by=planet":          http.StatusBadRequest,
		"/api/v1/explore?limit=-1":                 http.StatusBadRequest,
		"/api/v1/problems/groups?group_by=service": http.StatusBadRequest,
		"/api/v1/diagnosis":                        http.StatusBadRequest,
		"/api/v1/diagnosis?host=gone":              http.StatusNotFound,
		"/api/v1/diagnosis?host=web-0&service=x":   http.StatusNotFound,
	} {
		if rec := doAPIReq(h, http.MethodGet, path, viewer, nil); rec.Code != want {
			t.Errorf("GET %s: %d, want %d", path, rec.Code, want)
		}
	}
	if n := st.reads.Load(); n != 1 {
		t.Errorf("the state was read %d times for all these screens", n)
	}
}

func TestStateSnapshotCache_ServesTheOldOneWhileTheNextLoads(t *testing.T) {
	ctx := context.Background()
	st := &countingStore{Store: memory.New()}
	cache := stateSnapshotCache{ttl: time.Minute}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	load := func(now time.Time) *liveStateSnapshot {
		t.Helper()
		snap, err := cache.load(ctx, st, now)
		if err != nil {
			t.Fatal(err)
		}
		return snap
	}
	first := load(now)
	if load(now.Add(59*time.Second)) != first || st.reads.Load() != 1 {
		t.Error("a fresh snapshot was read again")
	}
	if load(now.Add(61*time.Second)) != first {
		t.Error("the caller waited although the snapshot had only just expired")
	}
	for deadline := time.Now().Add(5 * time.Second); cache.refreshing.Load() && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	second := load(now.Add(62 * time.Second))
	if second == first || st.reads.Load() != 2 {
		t.Errorf("not read again in the background (%d reads)", st.reads.Load())
	}
	if late := load(now.Add(time.Hour)); late.fetchedAt.Before(now.Add(time.Hour)) || late == second || st.reads.Load() != 3 {
		t.Errorf("served a state of %v after an hour (reads=%d)", late.fetchedAt, st.reads.Load())
	}
}

// The effect of a command reaches the store a moment after its answer: a state read in between is
// not served for long, and never while the next one loads.
func TestStateSnapshotCache_DoesNotKeepAStateOlderThanACommand(t *testing.T) {
	ctx := context.Background()
	st := &countingStore{Store: memory.New()}
	cache := stateSnapshotCache{ttl: time.Minute}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	hosts := func(at time.Time) []domain.HostStatus {
		t.Helper()
		snap, err := cache.load(ctx, st, at)
		if err != nil {
			t.Fatal(err)
		}
		return snap.hosts
	}
	acknowledge := func(done bool) {
		t.Helper()
		if err := st.SyncSchedulerState(ctx, "s1", []domain.HostStatus{{Name: "web-1", State: domain.HostDown, IsProblem: true, Acknowledged: done}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	acknowledge(false)
	hosts(now)
	cache.forget(now)
	if hosts(now.Add(10 * time.Millisecond))[0].Acknowledged || st.reads.Load() != 2 {
		t.Fatalf("the state was not read again after the command (%d reads)", st.reads.Load())
	}
	acknowledge(true)
	if !hosts(now.Add(time.Second))[0].Acknowledged {
		t.Error("the state read before the command took effect is still served a second later")
	}
	settled := now.Add(commandSettles)
	hosts(settled)
	if reads := st.reads.Load(); len(hosts(settled.Add(59*time.Second))) != 1 || st.reads.Load() != reads {
		t.Error("the state is not kept as usual once the command has taken effect")
	}
}

func TestMemoized(t *testing.T) {
	var memo resultMemo
	calls := 0
	compute := func() int { calls++; return calls }
	a, b := memoKey{query: "a"}, memoKey{query: "b"}
	first := memoized(&memo, a, compute)
	second := memoized(&memo, a, compute)
	if first != 1 || second != 1 || memoized(&memo, b, compute) != 2 || calls != 2 {
		t.Errorf("computed %d times (got %d, %d)", calls, first, second)
	}
	for i := range maxMemoResults + 10 {
		memoized(&memo, memoKey{query: fmt.Sprint("x", i)}, compute)
	}
	if len(memo.entries) > maxMemoResults {
		t.Errorf("%d results kept", len(memo.entries))
	}
}

func TestExploreAPI_KeepsToTheContactScope(t *testing.T) {
	srv, _, _, tokens := setupContactScopeTestServer(t)
	for _, path := range []string{
		"/api/v1/explore?group_by=service", "/api/v1/explore?group_by=host", "/api/v1/problems/groups?group_by=host",
		"/api/v1/problems?check=DB", "/api/v1/diagnosis?host=host-a",
	} {
		all := doAuthedJSON(t, srv, http.MethodGet, path, tokens["admin"], nil)
		own := doAuthedJSON(t, srv, http.MethodGet, path, tokens["alice_op"], nil)
		if all.Code != http.StatusOK || own.Code != http.StatusOK {
			t.Fatalf("GET %s: %d and %d", path, all.Code, own.Code)
		}
		if strings.Contains(own.Body.String(), "host-b/DB") || strings.Contains(own.Body.String(), "crit-b") || strings.Contains(own.Body.String(), "down-b") {
			t.Errorf("GET %s shows alice what is not theirs: %s", path, own.Body.String())
		}
	}
	if rec := doAuthedJSON(t, srv, http.MethodGet, "/api/v1/diagnosis?host=host-b", tokens["alice_op"], nil); rec.Code != http.StatusForbidden {
		t.Errorf("diagnosis of a host out of reach: %d", rec.Code)
	}
}

func TestProblemCommand_AnswersAWholeGroupOnce(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	st := &countingStore{Store: memory.New()}
	stub := &stubBroker{cfgObjs: map[string]any{}}
	srv := NewServer(Options{
		Broker: stub, Store: st, JWTSecret: strings.Repeat("e", 32), LoginRateLimit: NewRateLimiter(100, time.Minute),
	})
	_, operator, viewer := seedTestUsers(t, srv, st)
	h := srv.Handler()

	const affected = 300
	var hosts []domain.HostStatus
	var services []domain.ServiceStatus
	for i := range affected {
		name := fmt.Sprintf("web-%03d", i)
		hosts = append(hosts, domain.HostStatus{Name: name, Realm: "Paris", State: domain.HostUp})
		services = append(services,
			domain.ServiceStatus{
				HostName: name, Description: "NTP", Realm: "Paris", State: domain.ServiceWarning, StateType: domain.StateHard,
				IsProblem: true, Output: "no time source", Acknowledged: i < 3,
			},
			domain.ServiceStatus{HostName: name, Description: "HTTP", Realm: "Paris", State: domain.ServiceCritical, IsProblem: true, Output: "refused"},
		)
	}
	if err := st.SyncSchedulerState(ctx, "s1", hosts, services); err != nil {
		t.Fatal(err)
	}
	var groups ProblemGroupsResponse
	if err := json.Unmarshal(doAPIReq(h, http.MethodGet, "/api/v1/problems/groups?check=NTP", operator, nil).Body.Bytes(), &groups); err != nil || groups.Total != 1 {
		t.Fatalf("groups: %+v, %v", groups, err)
	}

	send := func(token string, body map[string]any, want int) ProblemCommandResponse {
		t.Helper()
		rec := doAPIReq(h, http.MethodPost, "/api/v1/commands/problems", token, body)
		if rec.Code != want {
			t.Fatalf("%v: %d %s", body, rec.Code, rec.Body.String())
		}
		var res ProblemCommandResponse
		if want == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
				t.Fatal(err)
			}
		}
		return res
	}
	symptom := groups.Items[0].Key
	send(viewer, map[string]any{"action": "acknowledge", "symptom": symptom}, http.StatusForbidden)
	send(operator, map[string]any{"action": "acknowledge", "comment": "all of them"}, http.StatusBadRequest)
	send(operator, map[string]any{"action": "delete", "symptom": symptom}, http.StatusBadRequest)
	send(operator, map[string]any{"action": "downtime", "symptom": symptom, "start_time": now, "end_time": now.Add(-time.Hour)}, http.StatusBadRequest)
	if len(stub.sentCmds) != 0 {
		t.Fatalf("%d commands sent for refused requests", len(stub.sentCmds))
	}

	res := send(operator, map[string]any{"action": "acknowledge", "symptom": symptom, "comment": "NTP server is back soon", "sticky": true}, http.StatusOK)
	if res.Matched != affected || res.Succeeded != affected-3 || res.Skipped != 3 || res.Failed != 0 || len(stub.sentCmds) != affected-3 {
		t.Errorf("acknowledge: %+v, %d commands", res, len(stub.sentCmds))
	}
	seen := map[string]bool{}
	for _, cmd := range stub.sentCmds {
		seen[cmd.HostName] = true
		if cmd.Kind != domain.CmdAcknowledge || cmd.ServiceDesc != "NTP" || !cmd.Sticky || cmd.Author != "op1" || cmd.Comment == "" {
			t.Fatalf("command: %+v", cmd)
		}
	}
	if len(seen) != affected-3 {
		t.Errorf("%d hosts concerned", len(seen))
	}
	entries, err := st.ListAudit(ctx, store.HistoryFilter{Limit: 10})
	if err != nil || len(entries) == 0 || entries[0].Target != fmt.Sprintf("%d problems", affected-3) {
		t.Errorf("audit: %d entries, %v", len(entries), err)
	}

	stub.sentCmds = nil
	res = send(operator, map[string]any{"action": "downtime", "symptom": symptom, "start_time": now, "end_time": now.Add(time.Hour)}, http.StatusOK)
	if res.Succeeded != affected || stub.sentCmds[0].Kind != domain.CmdScheduleDowntime || !stub.sentCmds[0].EndTime.Equal(now.Add(time.Hour)) {
		t.Errorf("downtime: %+v, %+v", res, stub.sentCmds[0])
	}
}

// A cluster that does not answer is told as such, for each object it concerns: "command failed"
// would leave the operator with nothing to look at.
func TestProblemCommand_TellsAClusterThatDoesNotAnswer(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	srv := NewServer(Options{
		Broker: silentBroker{&stubBroker{cfgObjs: map[string]any{}}}, Store: st, JWTSecret: strings.Repeat("e", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
	})
	_, operator, _ := seedTestUsers(t, srv, st)
	h := srv.Handler()
	if err := st.SyncSchedulerState(ctx, "s1",
		[]domain.HostStatus{{Name: "web-1", Realm: "Paris", State: domain.HostUp}},
		[]domain.ServiceStatus{{HostName: "web-1", Description: "NTP", Realm: "Paris", State: domain.ServiceWarning, IsProblem: true, Output: "no time source"}},
	); err != nil {
		t.Fatal(err)
	}
	rec := doAPIReq(h, http.MethodPost, "/api/v1/commands/problems", operator, map[string]any{"action": "acknowledge", "check": "NTP", "comment": "on it"})
	var res ProblemCommandResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("%d %s, %v", rec.Code, rec.Body.String(), err)
	}
	if want := []string{"web-1/NTP: upstream cluster daemon unavailable"}; res.Failed != 1 || res.Succeeded != 0 || !slices.Equal(res.Errors, want) {
		t.Errorf("got %+v, want the errors %q", res, want)
	}
	if entries, err := st.ListAudit(ctx, store.HistoryFilter{Limit: 10}); err != nil || slices.ContainsFunc(entries, func(e domain.AuditEntry) bool { return strings.HasSuffix(e.Target, "problems") }) {
		t.Errorf("a command that changed nothing is in the audit: %+v, %v", entries, err)
	}
}

// silentBroker is a cluster none of whose schedulers answer.
type silentBroker struct{ *stubBroker }

func (silentBroker) SendCommand(context.Context, domain.ExternalCommand) error {
	return errors.New("dial tcp 10.0.0.7:7768: connection refused")
}

func TestProblemsAPI_HandledFilter(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	srv := NewServer(Options{
		Broker: &stubBroker{cfgObjs: map[string]any{}}, Store: st, JWTSecret: strings.Repeat("e", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
	})
	_, _, viewer := seedTestUsers(t, srv, st)
	h := srv.Handler()
	if err := st.SyncSchedulerState(ctx, "s1",
		[]domain.HostStatus{
			{Name: "h-ack", Realm: "Paris", State: domain.HostDown, IsProblem: true, Acknowledged: true, Output: "down acked"},
			{Name: "h-open", Realm: "Paris", State: domain.HostDown, IsProblem: true, Output: "down unhandled"},
		},
		[]domain.ServiceStatus{
			{HostName: "h-open", Description: "DT-Svc", Realm: "Paris", State: domain.ServiceCritical, IsProblem: true, InDowntime: true, Output: "in maintenance"},
		},
	); err != nil {
		t.Fatal(err)
	}

	rec := doAPIReq(h, http.MethodGet, "/api/v1/problems?handled=true", viewer, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/problems?handled=true: %d %s", rec.Code, rec.Body.String())
	}
	var problems []store.ProblemSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &problems); err != nil {
		t.Fatal(err)
	}
	if len(problems) != 2 {
		t.Fatalf("handled=true returned %d problems, want 2: %+v", len(problems), problems)
	}
	for _, p := range problems {
		if !p.Acknowledged && !p.InDowntime {
			t.Errorf("handled=true returned unhandled problem: %+v", p)
		}
	}

	recGrp := doAPIReq(h, http.MethodGet, "/api/v1/problems/groups?handled=true", viewer, nil)
	if recGrp.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/problems/groups?handled=true: %d %s", recGrp.Code, recGrp.Body.String())
	}
	var groups ProblemGroupsResponse
	if err := json.Unmarshal(recGrp.Body.Bytes(), &groups); err != nil {
		t.Fatal(err)
	}
	if groups.Problems != 2 || groups.Unhandled != 0 {
		t.Fatalf("handled=true groups: got problems=%d unhandled=%d, want problems=2 unhandled=0", groups.Problems, groups.Unhandled)
	}
}
