// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"container/heap"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/fsm"
	"github.com/cepalle/shinken-go/internal/graph"
	"github.com/cepalle/shinken-go/internal/macro"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/timeperiod"
)

const (
	defaultMaxBroks      = 10000
	defaultLeaseTimeout  = 30 * time.Second
	defaultStartupSpread = 3 * time.Second
)

// Options configures a Scheduler daemon.
type Options struct {
	Name                 string
	Realm                string
	Address              string
	Port                 int
	Token                string
	Version              string
	Clock                clock.Clock
	Logger               *slog.Logger
	SuppressImpactAlerts bool
	MaxBroks             int
}

type scheduledItem struct {
	key        string
	objectType domain.ObjectType
	hostName   string
	svcDesc    string
	dueAt      time.Time
	forced     bool
	index      int
}

type checkHeap []*scheduledItem

func (h checkHeap) Len() int           { return len(h) }
func (h checkHeap) Less(i, j int) bool { return h[i].dueAt.Before(h[j].dueAt) }
func (h checkHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index = i
	h[j].index = j
}
func (h *checkHeap) Push(x any) {
	it := x.(*scheduledItem)
	it.index = len(*h)
	*h = append(*h, it)
}
func (h *checkHeap) Pop() any {
	old := *h
	n := len(old)
	it := old[n-1]
	it.index = -1
	*h = old[:n-1]
	return it
}

type inflightLease struct {
	req      domain.CheckRequest
	leasedAt time.Time
	poller   string
}

type inflightAction struct {
	req         domain.NotificationRequest
	leasedAt    time.Time
	reactionner string
}

// Daemon implements the Shinken Scheduler role: owns scheduling queues, FSM,
// bp_rule evaluation, root-cause/impact graph, external commands, and brok stream.
type Daemon struct {
	opts      Options
	clk       clock.Clock
	logger    *slog.Logger
	startedAt time.Time

	mu          sync.Mutex
	active      bool
	configHash  string
	userMacros  map[string]string
	commands    map[string]domain.Command
	contacts    map[string]domain.Contact
	contactGrps map[string]domain.ContactGroup
	periods     *timeperiod.Evaluator
	hostDeps    []domain.HostDependency
	svcDeps     []domain.ServiceDependency
	hostEscs    map[string][]domain.HostEscalation
	svcEscs     map[domain.ServiceKey][]domain.ServiceEscalation

	hostCfg  map[string]domain.Host
	svcCfg   map[domain.ServiceKey]domain.Service
	hosts    map[string]*domain.HostStatus
	svcs     map[domain.ServiceKey]*domain.ServiceStatus
	bpASTs   map[domain.ServiceKey]bprule.Node
	depGraph *graph.DependencyGraph

	downtimes map[string]domain.Downtime
	acks      map[string]domain.Acknowledgement
	comments  map[string]domain.Comment

	heap        checkHeap
	queuedKeys  map[string]*scheduledItem
	inflight    map[string]inflightLease
	actionQueue []domain.NotificationRequest
	inflightAct map[string]inflightAction

	brokSeq     uint64
	broks       []domain.Brok
	brokBaseSeq uint64
	stats       domain.DaemonStats
}

// New creates a Scheduler daemon instance.
func New(opts Options) *Daemon {
	if opts.Clock == nil {
		opts.Clock = clock.RealClock{}
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Realm == "" {
		opts.Realm = "All"
	}
	if opts.Version == "" {
		opts.Version = "1.0.0"
	}
	if opts.MaxBroks <= 0 {
		opts.MaxBroks = defaultMaxBroks
	}
	return &Daemon{
		opts:        opts,
		clk:         opts.Clock,
		logger:      opts.Logger.With("daemon", opts.Name, "role", "scheduler"),
		startedAt:   opts.Clock.Now(),
		commands:    make(map[string]domain.Command),
		contacts:    make(map[string]domain.Contact),
		contactGrps: make(map[string]domain.ContactGroup),
		hostEscs:    make(map[string][]domain.HostEscalation),
		svcEscs:     make(map[domain.ServiceKey][]domain.ServiceEscalation),
		hostCfg:     make(map[string]domain.Host),
		svcCfg:      make(map[domain.ServiceKey]domain.Service),
		hosts:       make(map[string]*domain.HostStatus),
		svcs:        make(map[domain.ServiceKey]*domain.ServiceStatus),
		bpASTs:      make(map[domain.ServiceKey]bprule.Node),
		downtimes:   make(map[string]domain.Downtime),
		acks:        make(map[string]domain.Acknowledgement),
		comments:    make(map[string]domain.Comment),
		queuedKeys:  make(map[string]*scheduledItem),
		inflight:    make(map[string]inflightLease),
		inflightAct: make(map[string]inflightAction),
	}
}

// Handler returns the authenticated HTTP RPC handler for this Scheduler.
func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /rpc/ping", d.handlePing)
	mux.HandleFunc("POST /rpc/config", d.handlePushConfig)
	mux.HandleFunc("POST /rpc/checks/lease", d.handleLeaseChecks)
	mux.HandleFunc("POST /rpc/checks/results", d.handleSubmitResults)
	mux.HandleFunc("POST /rpc/actions/lease", d.handleLeaseActions)
	mux.HandleFunc("POST /rpc/actions/results", d.handleSubmitActionResults)
	mux.HandleFunc("GET /rpc/broks", d.handleFetchBroks)
	mux.HandleFunc("POST /rpc/command", d.handleCommand)
	mux.HandleFunc("POST /rpc/passive", d.handlePassive)
	return rpc.AuthMiddleware(d.opts.Token, mux)
}

// Run ticks maintenance (expired leases, downtimes, bp_rule periodic refresh) until ctx is cancelled.
func (d *Daemon) Run(ctx context.Context) error {
	ticker := d.clk.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C():
			d.tick()
		}
	}
}

func (d *Daemon) tick() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.active {
		return
	}
	now := d.clk.Now()
	d.requeueExpiredLeasesLocked(now)
	d.refreshDowntimesLocked(now)
}

// ApplyConfig loads a RealmConfigSlice while preserving existing runtime state across reloads.
func (d *Daemon) ApplyConfig(req rpc.PushConfigRequest) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.active = req.Active
	if req.Slice == nil {
		return
	}
	slice := req.Slice
	now := d.clk.Now()

	d.configHash = req.ConfigHash
	d.userMacros = slice.UserMacros
	d.commands = make(map[string]domain.Command, len(slice.Commands))
	for _, c := range slice.Commands {
		d.commands[c.Name] = c
	}
	d.contacts = make(map[string]domain.Contact, len(slice.Contacts))
	for _, c := range slice.Contacts {
		d.contacts[c.Name] = c
	}
	d.contactGrps = make(map[string]domain.ContactGroup, len(slice.ContactGroups))
	for _, cg := range slice.ContactGroups {
		d.contactGrps[cg.Name] = cg
	}
	d.periods = timeperiod.NewEvaluator(slice.TimePeriods)
	d.hostDeps = slice.HostDependencies
	d.svcDeps = slice.ServiceDependencies

	d.hostEscs = make(map[string][]domain.HostEscalation)
	for _, he := range slice.HostEscalations {
		d.hostEscs[he.HostName] = append(d.hostEscs[he.HostName], he)
	}
	d.svcEscs = make(map[domain.ServiceKey][]domain.ServiceEscalation)
	for _, se := range slice.ServiceEscalations {
		k := domain.ServiceKey{HostName: se.HostName, Description: se.ServiceDescription}
		d.svcEscs[k] = append(d.svcEscs[k], se)
	}

	newHostCfg := make(map[string]domain.Host, len(slice.Hosts))
	newHosts := make(map[string]*domain.HostStatus, len(slice.Hosts))
	for _, h := range slice.Hosts {
		newHostCfg[h.Name] = h
		if existing, ok := d.hosts[h.Name]; ok {
			existing.Alias = h.Alias
			existing.Address = h.Address
			existing.Realm = h.Realm
			existing.HostGroups = h.HostGroups
			existing.Parents = h.Parents
			existing.MaxAttempts = h.MaxCheckAttempts
			existing.BusinessImpact = h.BusinessImpact
			existing.CheckCommand = h.CheckCommand
			existing.CustomVars = h.CustomVars
			existing.SchedulerName = d.opts.Name
			existing.UpdatedAt = now
			newHosts[h.Name] = existing
		} else {
			newHosts[h.Name] = &domain.HostStatus{
				Name:                    h.Name,
				Alias:                   h.Alias,
				Address:                 h.Address,
				Realm:                   h.Realm,
				HostGroups:              h.HostGroups,
				Parents:                 h.Parents,
				State:                   domain.HostPending,
				StateType:               domain.StateSoft,
				LastHardState:           domain.HostPending,
				MaxAttempts:             h.MaxCheckAttempts,
				Output:                  "PENDING - waiting for initial check",
				ActiveChecksEnabled:     h.ActiveChecksEnabled,
				PassiveChecksEnabled:    h.PassiveChecksEnabled,
				NotificationsEnabled:    h.NotificationsEnabled,
				BusinessImpact:          h.BusinessImpact,
				EffectiveBusinessImpact: h.BusinessImpact,
				CheckCommand:            h.CheckCommand,
				SchedulerName:           d.opts.Name,
				CustomVars:              h.CustomVars,
				UpdatedAt:               now,
			}
		}
	}

	newSvcCfg := make(map[domain.ServiceKey]domain.Service, len(slice.Services))
	newSvcs := make(map[domain.ServiceKey]*domain.ServiceStatus, len(slice.Services))
	newBPs := make(map[domain.ServiceKey]bprule.Node)
	for _, s := range slice.Services {
		k := s.Key()
		newSvcCfg[k] = s
		if s.BPRule != "" {
			if ast, err := bprule.Parse(s.BPRule); err == nil {
				newBPs[k] = ast
			}
		}
		if existing, ok := d.svcs[k]; ok {
			existing.DisplayName = s.DisplayName
			existing.Realm = s.Realm
			existing.ServiceGroups = s.ServiceGroups
			existing.MaxAttempts = s.MaxCheckAttempts
			existing.BusinessImpact = s.BusinessImpact
			existing.BPRule = s.BPRule
			existing.CheckCommand = s.CheckCommand
			existing.CustomVars = s.CustomVars
			existing.SchedulerName = d.opts.Name
			existing.UpdatedAt = now
			newSvcs[k] = existing
		} else {
			newSvcs[k] = &domain.ServiceStatus{
				HostName:                s.HostName,
				Description:             s.Description,
				DisplayName:             s.DisplayName,
				Realm:                   s.Realm,
				ServiceGroups:           s.ServiceGroups,
				State:                   domain.ServicePending,
				StateType:               domain.StateSoft,
				LastHardState:           domain.ServicePending,
				MaxAttempts:             s.MaxCheckAttempts,
				Output:                  "PENDING - waiting for initial check",
				ActiveChecksEnabled:     s.ActiveChecksEnabled,
				PassiveChecksEnabled:    s.PassiveChecksEnabled,
				NotificationsEnabled:    s.NotificationsEnabled,
				BusinessImpact:          s.BusinessImpact,
				EffectiveBusinessImpact: s.BusinessImpact,
				BPRule:                  s.BPRule,
				CheckCommand:            s.CheckCommand,
				SchedulerName:           d.opts.Name,
				CustomVars:              s.CustomVars,
				UpdatedAt:               now,
			}
		}
	}

	d.hostCfg = newHostCfg
	d.hosts = newHosts
	d.svcCfg = newSvcCfg
	d.svcs = newSvcs
	d.bpASTs = newBPs

	// Rebuild dependency graph including bp_rule edges.
	d.rebuildGraphLocked()

	// Rebuild scheduling heap with fast initial pacing.
	d.heap = nil
	d.queuedKeys = make(map[string]*scheduledItem)
	heap.Init(&d.heap)

	idx := 0
	total := len(slice.Hosts) + len(slice.Services)
	spread := func(i int) time.Duration {
		if total <= 1 {
			return 0
		}
		return time.Duration(i) * defaultStartupSpread / time.Duration(total)
	}
	for _, h := range slice.Hosts {
		if h.ActiveChecksEnabled && h.CheckCommand != "" {
			due := now.Add(spread(idx))
			idx++
			d.scheduleItemLocked(domain.ObjectHost, h.Name, "", due, false)
			d.hosts[h.Name].NextCheck = &due
		}
	}
	for _, s := range slice.Services {
		if s.BPRule != "" {
			continue
		}
		if s.ActiveChecksEnabled && s.CheckCommand != "" {
			due := now.Add(spread(idx))
			idx++
			d.scheduleItemLocked(domain.ObjectService, s.HostName, s.Description, due, false)
			d.svcs[s.Key()].NextCheck = &due
		}
	}

	d.stats.HostCount = len(d.hosts)
	d.stats.ServiceCount = len(d.svcs)
	d.stats.ChecksScheduled = int64(d.heap.Len())

	// Emit full initial sync brok.
	d.emitInitialSyncLocked(now)
}

func (d *Daemon) rebuildGraphLocked() {
	hosts := make([]domain.Host, 0, len(d.hostCfg))
	for _, h := range d.hostCfg {
		hosts = append(hosts, h)
	}
	svcs := make([]domain.Service, 0, len(d.svcCfg))
	for _, s := range d.svcCfg {
		svcs = append(svcs, s)
	}
	lookup := d.stateLookupLocked()
	bpDeps := make(map[domain.ServiceKey][]bprule.NodeID, len(d.bpASTs))
	for k, ast := range d.bpASTs {
		bpDeps[k] = bprule.ExtractDependencies(ast, lookup)
	}
	d.depGraph = graph.New(hosts, svcs, d.hostDeps, d.svcDeps, bpDeps)
}

type schedLookup struct {
	hosts map[string]*domain.HostStatus
	svcs  map[domain.ServiceKey]*domain.ServiceStatus
}

func (l schedLookup) Hosts() []string {
	out := make([]string, 0, len(l.hosts))
	for name := range l.hosts {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func (l schedLookup) Services(hostName string) []string {
	var out []string
	for k := range l.svcs {
		if k.HostName == hostName {
			out = append(out, k.Description)
		}
	}
	sort.Strings(out)
	return out
}

func (l schedLookup) HostState(hostName string) (domain.HostState, bool) {
	h, ok := l.hosts[hostName]
	if !ok {
		return domain.HostPending, false
	}
	return h.State, true
}

func (l schedLookup) ServiceState(hostName, serviceDesc string) (domain.ServiceState, bool) {
	s, ok := l.svcs[domain.ServiceKey{HostName: hostName, Description: serviceDesc}]
	if !ok {
		return domain.ServicePending, false
	}
	return s.State, true
}

func (d *Daemon) stateLookupLocked() bprule.StateLookup {
	return schedLookup{hosts: d.hosts, svcs: d.svcs}
}

// LeaseChecks pops up to max due checks and returns them to a Poller.
func (d *Daemon) LeaseChecks(pollerName string, max int) []domain.CheckRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.active {
		return nil
	}
	if max <= 0 {
		max = 16
	}
	now := d.clk.Now()
	d.requeueExpiredLeasesLocked(now)

	var out []domain.CheckRequest
	for len(out) < max && d.heap.Len() > 0 {
		top := d.heap[0]
		if top.dueAt.After(now) {
			break
		}
		item := heap.Pop(&d.heap).(*scheduledItem)
		delete(d.queuedKeys, item.key)

		req, ok := d.buildCheckRequestLocked(item, now)
		if !ok {
			continue
		}
		d.inflight[req.ID] = inflightLease{req: req, leasedAt: now, poller: pollerName}
		out = append(out, req)
	}
	d.stats.ChecksScheduled = int64(d.heap.Len())
	d.stats.ChecksInFlight = int64(len(d.inflight))
	return out
}

// SubmitResults processes check results from Pollers (or passive checks).
func (d *Daemon) SubmitResults(results []domain.CheckResult) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.clk.Now()
	for _, res := range results {
		if res.RequestID != "" {
			delete(d.inflight, res.RequestID)
		}
		if res.CheckTime.IsZero() {
			res.CheckTime = now
		}
		d.applyCheckResultLocked(res, now)
		d.stats.ChecksExecuted++
	}
	d.evaluateBPRulesLocked(now)
	d.recomputeImpactGraphLocked(now)
	d.stats.ChecksScheduled = int64(d.heap.Len())
	d.stats.ChecksInFlight = int64(len(d.inflight))
	d.stats.ActionsQueued = int64(len(d.actionQueue))
}

func (d *Daemon) applyCheckResultLocked(res domain.CheckResult, now time.Time) {
	ctx := fsm.EvalContext{
		Now:                  now,
		Periods:              d.periods,
		SuppressImpactAlerts: d.opts.SuppressImpactAlerts,
	}

	if res.ObjectType == domain.ObjectHost {
		cfg, okC := d.hostCfg[res.HostName]
		st, okS := d.hosts[res.HostName]
		if !okC || !okS {
			return
		}
		tr := fsm.EvaluateHostCheck(st, cfg, res, d.hostEscs[cfg.Name], ctx)
		if tr.ClearAck {
			d.clearNonPersistentAcksLocked(domain.ObjectHost, cfg.Name, "", now)
		}
		if tr.HistoryEntry != nil {
			d.emitBrokLocked(domain.BrokStateHistory, now, *tr.HistoryEntry)
		}
		for _, n := range tr.Notifications {
			d.enqueueHostNotificationsLocked(cfg, st, n, "", "", now)
		}
		if len(res.Perfdata) > 0 {
			d.emitPerfdataLocked(cfg.Name, "", res.Perfdata, res.CheckTime)
		}
		if !res.Passive && st.ActiveChecksEnabled && cfg.CheckCommand != "" {
			interval := cfg.CheckInterval
			if st.State.IsProblem() && st.StateType == domain.StateSoft && cfg.RetryInterval > 0 {
				interval = cfg.RetryInterval
			}
			due := now.Add(interval)
			st.NextCheck = &due
			d.scheduleItemLocked(domain.ObjectHost, cfg.Name, "", due, false)
		}
		d.emitBrokLocked(domain.BrokHostStatus, now, st.Clone())
		return
	}

	key := domain.ServiceKey{HostName: res.HostName, Description: res.ServiceDesc}
	cfg, okC := d.svcCfg[key]
	st, okS := d.svcs[key]
	if !okC || !okS {
		return
	}
	tr := fsm.EvaluateServiceCheck(st, cfg, res, d.svcEscs[key], ctx)
	if tr.ClearAck {
		d.clearNonPersistentAcksLocked(domain.ObjectService, cfg.HostName, cfg.Description, now)
	}
	if tr.HistoryEntry != nil {
		d.emitBrokLocked(domain.BrokStateHistory, now, *tr.HistoryEntry)
	}
	for _, n := range tr.Notifications {
		d.enqueueServiceNotificationsLocked(cfg, st, n, "", "", now)
	}
	if len(res.Perfdata) > 0 {
		d.emitPerfdataLocked(cfg.HostName, cfg.Description, res.Perfdata, res.CheckTime)
	}
	if !res.Passive && st.ActiveChecksEnabled && cfg.CheckCommand != "" && cfg.BPRule == "" {
		interval := cfg.CheckInterval
		if st.State.IsProblem() && st.StateType == domain.StateSoft && cfg.RetryInterval > 0 {
			interval = cfg.RetryInterval
		}
		due := now.Add(interval)
		st.NextCheck = &due
		d.scheduleItemLocked(domain.ObjectService, cfg.HostName, cfg.Description, due, false)
	}
	d.emitBrokLocked(domain.BrokServiceStatus, now, st.Clone())
}

func (d *Daemon) evaluateBPRulesLocked(now time.Time) {
	if len(d.bpASTs) == 0 {
		return
	}
	lookup := d.stateLookupLocked()
	// Fixed-point loop supports nested bp_rules referencing other bp_rules.
	for range 3 {
		anyChanged := false
		for key, ast := range d.bpASTs {
			cfg := d.svcCfg[key]
			st := d.svcs[key]
			if st == nil {
				continue
			}
			eval := bprule.Evaluate(ast, lookup)
			if st.State == domain.ServicePending && d.hasPendingDepLocked(eval.Dependencies) {
				continue
			}
			st.BPExplanation = eval.Explanation
			res := domain.CheckResult{
				ObjectType:  domain.ObjectService,
				HostName:    key.HostName,
				ServiceDesc: key.Description,
				ExitCode:    int(eval.State),
				Output:      fmt.Sprintf("BP %s - %s", eval.State.String(), eval.Explanation),
				CheckTime:   now,
				Passive:     true,
			}
			prevState := st.State
			prevExpl := st.BPExplanation
			tr := fsm.EvaluateServiceCheck(st, cfg, res, d.svcEscs[key], fsm.EvalContext{
				Now:                  now,
				Periods:              d.periods,
				SuppressImpactAlerts: d.opts.SuppressImpactAlerts,
			})
			st.BPExplanation = eval.Explanation
			if tr.StateChanged || prevState != st.State || prevExpl != eval.Explanation {
				anyChanged = true
				if tr.HistoryEntry != nil {
					d.emitBrokLocked(domain.BrokStateHistory, now, *tr.HistoryEntry)
				}
				for _, n := range tr.Notifications {
					d.enqueueServiceNotificationsLocked(cfg, st, n, "", "", now)
				}
				d.emitBrokLocked(domain.BrokServiceStatus, now, st.Clone())
			}
		}
		if !anyChanged {
			break
		}
	}
}

func (d *Daemon) hasPendingDepLocked(deps []bprule.NodeID) bool {
	for _, dep := range deps {
		if dep.IsService() {
			if s, ok := d.svcs[domain.ServiceKey{HostName: dep.HostName, Description: dep.ServiceDesc}]; ok && s.State == domain.ServicePending {
				return true
			}
		} else {
			if h, ok := d.hosts[dep.HostName]; ok && h.State == domain.HostPending {
				return true
			}
		}
	}
	return false
}

func (d *Daemon) recomputeImpactGraphLocked(now time.Time) {
	if d.depGraph == nil {
		return
	}
	res := graph.Analyze(d.depGraph, d.hosts, d.svcs)
	for _, hName := range res.ChangedHosts {
		if h, ok := d.hosts[hName]; ok {
			h.UpdatedAt = now
			d.emitBrokLocked(domain.BrokHostStatus, now, h.Clone())
		}
	}
	for _, key := range res.ChangedServices {
		if s, ok := d.svcs[key]; ok {
			s.UpdatedAt = now
			d.emitBrokLocked(domain.BrokServiceStatus, now, s.Clone())
		}
	}
}

// LeaseActions pops up to max pending notification requests for a Reactionner.
func (d *Daemon) LeaseActions(reactionnerName string, max int) []domain.NotificationRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	if max <= 0 {
		max = 16
	}
	now := d.clk.Now()
	n := max
	if n > len(d.actionQueue) {
		n = len(d.actionQueue)
	}
	if n == 0 {
		return nil
	}
	out := make([]domain.NotificationRequest, n)
	copy(out, d.actionQueue[:n])
	d.actionQueue = append([]domain.NotificationRequest(nil), d.actionQueue[n:]...)
	for _, act := range out {
		d.inflightAct[act.ID] = inflightAction{req: act, leasedAt: now, reactionner: reactionnerName}
	}
	d.stats.ActionsQueued = int64(len(d.actionQueue))
	return out
}

// SubmitActionResults records delivered notifications as broks.
func (d *Daemon) SubmitActionResults(results []domain.NotificationResult) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.clk.Now()
	for _, r := range results {
		delete(d.inflightAct, r.RequestID)
		d.stats.ActionsSent++
		entry := store.NotificationLogEntry{
			ObjectType:       r.ObjectType,
			HostName:         r.HostName,
			ServiceDesc:      r.ServiceDesc,
			NotificationType: r.NotificationType,
			State:            r.State,
			ContactName:      r.ContactName,
			CommandName:      r.CommandName,
			Output:           r.Output,
			Success:          r.Success,
			OccurredAt:       r.SentAt,
		}
		if entry.OccurredAt.IsZero() {
			entry.OccurredAt = now
		}
		d.emitBrokLocked(domain.BrokNotification, now, entry)
	}
}

// ExecuteCommand executes an operator external command atomically.
func (d *Daemon) ExecuteCommand(cmd domain.ExternalCommand) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.clk.Now()
	if !cmd.Timestamp.IsZero() {
		now = cmd.Timestamp
	}

	switch cmd.Kind {
	case domain.CmdForceCheck:
		if cmd.ObjectType == domain.ObjectHost {
			if _, ok := d.hostCfg[cmd.HostName]; !ok {
				return fmt.Errorf("unknown host %q", cmd.HostName)
			}
			d.scheduleItemLocked(domain.ObjectHost, cmd.HostName, "", now, true)
			d.hosts[cmd.HostName].NextCheck = &now
			d.emitBrokLocked(domain.BrokHostStatus, now, d.hosts[cmd.HostName].Clone())
		} else {
			key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
			cfg, ok := d.svcCfg[key]
			if !ok {
				return fmt.Errorf("unknown service %s", key.String())
			}
			if cfg.BPRule != "" {
				d.evaluateBPRulesLocked(now)
				d.recomputeImpactGraphLocked(now)
			} else {
				d.scheduleItemLocked(domain.ObjectService, cmd.HostName, cmd.ServiceDesc, now, true)
				d.svcs[key].NextCheck = &now
				d.emitBrokLocked(domain.BrokServiceStatus, now, d.svcs[key].Clone())
			}
		}

	case domain.CmdAcknowledge:
		ack := domain.Acknowledgement{
			ID:          uuid.NewString(),
			ObjectType:  cmd.ObjectType,
			HostName:    cmd.HostName,
			ServiceDesc: cmd.ServiceDesc,
			Author:      cmd.Author,
			Comment:     cmd.Comment,
			Sticky:      cmd.Sticky,
			Persistent:  cmd.Persistent,
			Notify:      cmd.Notify,
			Active:      true,
			CreatedAt:   now,
		}
		if cmd.ObjectType == domain.ObjectHost {
			st, ok := d.hosts[cmd.HostName]
			if !ok {
				return fmt.Errorf("unknown host %q", cmd.HostName)
			}
			st.Acknowledged = true
			st.UpdatedAt = now
			d.acks[ack.ID] = ack
			d.emitBrokLocked(domain.BrokAcknowledgement, now, ack)
			d.emitBrokLocked(domain.BrokHostStatus, now, st.Clone())
			if cmd.Notify {
				d.enqueueHostNotificationsLocked(d.hostCfg[cmd.HostName], st, fsm.NotificationEvent{
					Type: "ACKNOWLEDGEMENT", State: st.State.String(), Output: st.Output,
				}, cmd.Author, cmd.Comment, now)
			}
		} else {
			key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
			st, ok := d.svcs[key]
			if !ok {
				return fmt.Errorf("unknown service %s", key.String())
			}
			st.Acknowledged = true
			st.UpdatedAt = now
			d.acks[ack.ID] = ack
			d.emitBrokLocked(domain.BrokAcknowledgement, now, ack)
			d.emitBrokLocked(domain.BrokServiceStatus, now, st.Clone())
			if cmd.Notify {
				d.enqueueServiceNotificationsLocked(d.svcCfg[key], st, fsm.NotificationEvent{
					Type: "ACKNOWLEDGEMENT", State: st.State.String(), Output: st.Output,
				}, cmd.Author, cmd.Comment, now)
			}
		}

	case domain.CmdRemoveAck:
		for id, a := range d.acks {
			if a.Active && a.ObjectType == cmd.ObjectType && a.HostName == cmd.HostName && a.ServiceDesc == cmd.ServiceDesc {
				a.Active = false
				d.acks[id] = a
				d.emitBrokLocked(domain.BrokAcknowledgement, now, a)
			}
		}
		if cmd.ObjectType == domain.ObjectHost {
			if st, ok := d.hosts[cmd.HostName]; ok {
				st.Acknowledged = false
				st.UpdatedAt = now
				d.emitBrokLocked(domain.BrokHostStatus, now, st.Clone())
			}
		} else if st, ok := d.svcs[domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}]; ok {
			st.Acknowledged = false
			st.UpdatedAt = now
			d.emitBrokLocked(domain.BrokServiceStatus, now, st.Clone())
		}

	case domain.CmdScheduleDowntime:
		start := now
		if cmd.StartTime != nil {
			start = cmd.StartTime.UTC()
		}
		end := start.Add(2 * time.Hour)
		if cmd.EndTime != nil {
			end = cmd.EndTime.UTC()
		}
		if !end.After(start) {
			return fmt.Errorf("downtime end_time must be after start_time")
		}
		dt := domain.Downtime{
			ID:          uuid.NewString(),
			ObjectType:  cmd.ObjectType,
			HostName:    cmd.HostName,
			ServiceDesc: cmd.ServiceDesc,
			Author:      cmd.Author,
			Comment:     cmd.Comment,
			StartTime:   start,
			EndTime:     end,
			Active:      !now.Before(start) && now.Before(end),
			CreatedAt:   now,
		}
		d.downtimes[dt.ID] = dt
		d.emitBrokLocked(domain.BrokDowntime, now, dt)
		d.refreshDowntimesLocked(now)

	case domain.CmdCancelDowntime:
		dt, ok := d.downtimes[cmd.TargetID]
		if !ok {
			return fmt.Errorf("unknown downtime %q", cmd.TargetID)
		}
		dt.Cancelled = true
		dt.Active = false
		d.downtimes[dt.ID] = dt
		d.emitBrokLocked(domain.BrokDowntime, now, dt)
		d.refreshDowntimesLocked(now)

	case domain.CmdAddComment:
		c := domain.Comment{
			ID:          uuid.NewString(),
			ObjectType:  cmd.ObjectType,
			HostName:    cmd.HostName,
			ServiceDesc: cmd.ServiceDesc,
			Author:      cmd.Author,
			Content:     cmd.Comment,
			Persistent:  cmd.Persistent,
			CreatedAt:   now,
		}
		d.comments[c.ID] = c
		d.emitBrokLocked(domain.BrokComment, now, c)

	case domain.CmdDeleteComment:
		delete(d.comments, cmd.TargetID)
		d.emitBrokLocked(domain.BrokCommentDelete, now, map[string]string{"id": cmd.TargetID})

	case domain.CmdEnableChecks, domain.CmdDisableChecks:
		enabled := cmd.Kind == domain.CmdEnableChecks
		if cmd.ObjectType == domain.ObjectHost {
			st, ok := d.hosts[cmd.HostName]
			if !ok {
				return fmt.Errorf("unknown host %q", cmd.HostName)
			}
			st.ActiveChecksEnabled = enabled
			st.UpdatedAt = now
			if enabled {
				d.scheduleItemLocked(domain.ObjectHost, cmd.HostName, "", now, false)
			}
			d.emitBrokLocked(domain.BrokHostStatus, now, st.Clone())
		} else {
			key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
			st, ok := d.svcs[key]
			if !ok {
				return fmt.Errorf("unknown service %s", key.String())
			}
			st.ActiveChecksEnabled = enabled
			st.UpdatedAt = now
			if enabled && d.svcCfg[key].BPRule == "" {
				d.scheduleItemLocked(domain.ObjectService, cmd.HostName, cmd.ServiceDesc, now, false)
			}
			d.emitBrokLocked(domain.BrokServiceStatus, now, st.Clone())
		}

	case domain.CmdEnableNotifications, domain.CmdDisableNotifications:
		enabled := cmd.Kind == domain.CmdEnableNotifications
		if cmd.ObjectType == domain.ObjectHost {
			st, ok := d.hosts[cmd.HostName]
			if !ok {
				return fmt.Errorf("unknown host %q", cmd.HostName)
			}
			st.NotificationsEnabled = enabled
			st.UpdatedAt = now
			d.emitBrokLocked(domain.BrokHostStatus, now, st.Clone())
		} else {
			key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
			st, ok := d.svcs[key]
			if !ok {
				return fmt.Errorf("unknown service %s", key.String())
			}
			st.NotificationsEnabled = enabled
			st.UpdatedAt = now
			d.emitBrokLocked(domain.BrokServiceStatus, now, st.Clone())
		}

	case domain.CmdPassiveCheckResult:
		objType := domain.ObjectHost
		if cmd.ServiceDesc != "" {
			objType = domain.ObjectService
		}
		res := domain.CheckResult{
			ObjectType:  objType,
			HostName:    cmd.HostName,
			ServiceDesc: cmd.ServiceDesc,
			ExitCode:    cmd.ExitCode,
			Output:      cmd.Output,
			PerfdataRaw: cmd.PerfdataRaw,
			CheckTime:   now,
			Passive:     true,
		}
		d.applyCheckResultLocked(res, now)
		d.evaluateBPRulesLocked(now)
		d.recomputeImpactGraphLocked(now)

	default:
		return fmt.Errorf("unsupported command %q", cmd.Kind)
	}
	return nil
}

// FetchBroks returns broks strictly after seq. If the caller fell behind the ring buffer, Reset=true.
func (d *Daemon) FetchBroks(after uint64, limit int) rpc.BrokBatchResponse {
	d.mu.Lock()
	defer d.mu.Unlock()
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	if after == 0 && len(d.broks) == 0 {
		return rpc.BrokBatchResponse{LastSeq: d.brokSeq}
	}
	if after > 0 && after < d.brokBaseSeq {
		// Slow broker fell behind bounded buffer; emit a fresh initial sync.
		d.emitInitialSyncLocked(d.clk.Now())
		return rpc.BrokBatchResponse{
			Reset:   true,
			LastSeq: d.brokSeq,
			Broks:   []domain.Brok{d.broks[len(d.broks)-1]},
		}
	}
	var out []domain.Brok
	for _, b := range d.broks {
		if b.Seq > after {
			out = append(out, b)
			if len(out) >= limit {
				break
			}
		}
	}
	return rpc.BrokBatchResponse{
		Broks:   out,
		LastSeq: d.brokSeq,
	}
}

func (d *Daemon) scheduleItemLocked(obj domain.ObjectType, hostName, svcDesc string, due time.Time, forced bool) {
	key := string(obj) + ":" + hostName + "\x00" + svcDesc
	if existing, ok := d.queuedKeys[key]; ok {
		if forced || due.Before(existing.dueAt) {
			existing.dueAt = due
			existing.forced = forced || existing.forced
			heap.Fix(&d.heap, existing.index)
		}
		return
	}
	it := &scheduledItem{
		key:        key,
		objectType: obj,
		hostName:   hostName,
		svcDesc:    svcDesc,
		dueAt:      due,
		forced:     forced,
	}
	d.queuedKeys[key] = it
	heap.Push(&d.heap, it)
}

func (d *Daemon) buildCheckRequestLocked(item *scheduledItem, now time.Time) (domain.CheckRequest, bool) {
	if item.objectType == domain.ObjectHost {
		cfg, ok := d.hostCfg[item.hostName]
		st, okS := d.hosts[item.hostName]
		if !ok || !okS || (!item.forced && !st.ActiveChecksEnabled) {
			return domain.CheckRequest{}, false
		}
		if !item.forced && d.periods != nil && !d.periods.IsActive(cfg.CheckPeriod, now) {
			next, found := d.periods.NextValidTime(cfg.CheckPeriod, now.Add(time.Minute))
			if found {
				d.scheduleItemLocked(domain.ObjectHost, cfg.Name, "", next, false)
			}
			return domain.CheckRequest{}, false
		}
		cmdLine, okCmd := d.resolveCommandLineLocked(cfg.CheckCommand, &cfg, st, nil, nil, "", "", "", now)
		if !okCmd {
			return domain.CheckRequest{}, false
		}
		return domain.CheckRequest{
			ID:          uuid.NewString(),
			ObjectType:  domain.ObjectHost,
			HostName:    cfg.Name,
			CommandLine: cmdLine,
			Timeout:     cfg.CheckTimeout,
			ScheduledAt: item.dueAt,
			Realm:       cfg.Realm,
			Scheduler:   d.opts.Name,
		}, true
	}

	sKey := domain.ServiceKey{HostName: item.hostName, Description: item.svcDesc}
	cfg, ok := d.svcCfg[sKey]
	st, okS := d.svcs[sKey]
	if !ok || !okS || (!item.forced && !st.ActiveChecksEnabled) {
		return domain.CheckRequest{}, false
	}
	if !item.forced && d.periods != nil && !d.periods.IsActive(cfg.CheckPeriod, now) {
		next, found := d.periods.NextValidTime(cfg.CheckPeriod, now.Add(time.Minute))
		if found {
			d.scheduleItemLocked(domain.ObjectService, cfg.HostName, cfg.Description, next, false)
		}
		return domain.CheckRequest{}, false
	}
	hCfg := d.hostCfg[cfg.HostName]
	hSt := d.hosts[cfg.HostName]
	cmdLine, okCmd := d.resolveCommandLineLocked(cfg.CheckCommand, &hCfg, hSt, &cfg, st, "", "", "", now)
	if !okCmd {
		return domain.CheckRequest{}, false
	}
	return domain.CheckRequest{
		ID:          uuid.NewString(),
		ObjectType:  domain.ObjectService,
		HostName:    cfg.HostName,
		ServiceDesc: cfg.Description,
		CommandLine: cmdLine,
		Timeout:     cfg.CheckTimeout,
		ScheduledAt: item.dueAt,
		Realm:       cfg.Realm,
		Scheduler:   d.opts.Name,
	}, true
}

func (d *Daemon) resolveCommandLineLocked(
	spec string,
	host *domain.Host,
	hostSt *domain.HostStatus,
	svc *domain.Service,
	svcSt *domain.ServiceStatus,
	contactName, notifType, notifComment string,
	now time.Time,
) (string, bool) {
	cmdName, args := macro.SplitCommandCall(spec)
	cmd, ok := d.commands[cmdName]
	if !ok {
		return "", false
	}
	var contact *domain.Contact
	if contactName != "" {
		if c, exists := d.contacts[contactName]; exists {
			contact = &c
		}
	}
	return macro.Resolve(cmd.CommandLine, macro.Context{
		Host:                host,
		HostStatus:          hostSt,
		Service:             svc,
		ServiceStatus:       svcSt,
		Contact:             contact,
		NotificationType:    notifType,
		NotificationComment: notifComment,
		Args:                args,
		UserMacros:          d.userMacros,
		Now:                 now,
	}), true
}

func (d *Daemon) enqueueHostNotificationsLocked(cfg domain.Host, st *domain.HostStatus, ev fsm.NotificationEvent, author, comment string, now time.Time) {
	contacts := d.expandContactsLocked(cfg.Contacts, cfg.ContactGroups)
	if ev.UseEsc && len(ev.Targets) > 0 {
		contacts = ev.Targets
	}
	for _, cname := range contacts {
		c, ok := d.contacts[cname]
		if !ok || !c.HostNotificationsEnabled {
			continue
		}
		cmdSpec := "notify-log"
		if len(c.HostNotificationCommands) > 0 {
			cmdSpec = c.HostNotificationCommands[0]
		}
		cmdLine, _ := d.resolveCommandLineLocked(cmdSpec, &cfg, st, nil, nil, cname, ev.Type, comment, now)
		if cmdLine == "" {
			cmdLine = "builtin://notify_log"
		}
		cmdName, _ := macro.SplitCommandCall(cmdSpec)
		d.actionQueue = append(d.actionQueue, domain.NotificationRequest{
			ID:               uuid.NewString(),
			ObjectType:       domain.ObjectHost,
			HostName:         cfg.Name,
			NotificationType: ev.Type,
			State:            ev.State,
			Output:           ev.Output,
			ContactName:      cname,
			ContactEmail:     c.Email,
			CommandName:      cmdName,
			CommandLine:      cmdLine,
			Author:           author,
			Comment:          comment,
			Timeout:          10 * time.Second,
			CreatedAt:        now,
			Realm:            cfg.Realm,
			Scheduler:        d.opts.Name,
		})
	}
}

func (d *Daemon) enqueueServiceNotificationsLocked(cfg domain.Service, st *domain.ServiceStatus, ev fsm.NotificationEvent, author, comment string, now time.Time) {
	contacts := d.expandContactsLocked(cfg.Contacts, cfg.ContactGroups)
	if ev.UseEsc && len(ev.Targets) > 0 {
		contacts = ev.Targets
	}
	hCfg := d.hostCfg[cfg.HostName]
	hSt := d.hosts[cfg.HostName]
	for _, cname := range contacts {
		c, ok := d.contacts[cname]
		if !ok || !c.ServiceNotificationsEnabled {
			continue
		}
		cmdSpec := "notify-log"
		if len(c.ServiceNotificationCommands) > 0 {
			cmdSpec = c.ServiceNotificationCommands[0]
		}
		cmdLine, _ := d.resolveCommandLineLocked(cmdSpec, &hCfg, hSt, &cfg, st, cname, ev.Type, comment, now)
		if cmdLine == "" {
			cmdLine = "builtin://notify_log"
		}
		cmdName, _ := macro.SplitCommandCall(cmdSpec)
		d.actionQueue = append(d.actionQueue, domain.NotificationRequest{
			ID:               uuid.NewString(),
			ObjectType:       domain.ObjectService,
			HostName:         cfg.HostName,
			ServiceDesc:      cfg.Description,
			NotificationType: ev.Type,
			State:            ev.State,
			Output:           ev.Output,
			ContactName:      cname,
			ContactEmail:     c.Email,
			CommandName:      cmdName,
			CommandLine:      cmdLine,
			Author:           author,
			Comment:          comment,
			Timeout:          10 * time.Second,
			CreatedAt:        now,
			Realm:            cfg.Realm,
			Scheduler:        d.opts.Name,
		})
	}
}

func (d *Daemon) expandContactsLocked(direct, groups []string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, c := range direct {
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	for _, gname := range groups {
		if cg, ok := d.contactGrps[gname]; ok {
			for _, m := range cg.Members {
				if !seen[m] {
					seen[m] = true
					out = append(out, m)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

func (d *Daemon) requeueExpiredLeasesLocked(now time.Time) {
	for id, lease := range d.inflight {
		if now.Sub(lease.leasedAt) >= defaultLeaseTimeout {
			delete(d.inflight, id)
			d.scheduleItemLocked(lease.req.ObjectType, lease.req.HostName, lease.req.ServiceDesc, now, false)
		}
	}
	for id, act := range d.inflightAct {
		if now.Sub(act.leasedAt) >= defaultLeaseTimeout {
			delete(d.inflightAct, id)
			d.actionQueue = append(d.actionQueue, act.req)
		}
	}
}

func (d *Daemon) clearNonPersistentAcksLocked(obj domain.ObjectType, hostName, svcDesc string, now time.Time) {
	for id, a := range d.acks {
		if a.Active && !a.Persistent && a.ObjectType == obj && a.HostName == hostName && a.ServiceDesc == svcDesc {
			a.Active = false
			d.acks[id] = a
			d.emitBrokLocked(domain.BrokAcknowledgement, now, a)
		}
	}
}

func (d *Daemon) refreshDowntimesLocked(now time.Time) {
	hostDepth := make(map[string]int)
	svcDepth := make(map[domain.ServiceKey]int)
	for id, dt := range d.downtimes {
		active := !dt.Cancelled && !now.Before(dt.StartTime) && now.Before(dt.EndTime)
		if active != dt.Active {
			dt.Active = active
			d.downtimes[id] = dt
			d.emitBrokLocked(domain.BrokDowntime, now, dt)
		}
		if active {
			if dt.ObjectType == domain.ObjectHost {
				hostDepth[dt.HostName]++
			} else {
				svcDepth[domain.ServiceKey{HostName: dt.HostName, Description: dt.ServiceDesc}]++
			}
		}
	}
	for name, h := range d.hosts {
		depth := hostDepth[name]
		if depth != h.DowntimeDepth {
			h.DowntimeDepth = depth
			h.InDowntime = depth > 0
			h.UpdatedAt = now
			d.emitBrokLocked(domain.BrokHostStatus, now, h.Clone())
		}
	}
	for key, s := range d.svcs {
		depth := svcDepth[key]
		if depth != s.DowntimeDepth {
			s.DowntimeDepth = depth
			s.InDowntime = depth > 0
			s.UpdatedAt = now
			d.emitBrokLocked(domain.BrokServiceStatus, now, s.Clone())
		}
	}
}

func (d *Daemon) emitPerfdataLocked(hostName, svcDesc string, metrics []domain.PerfMetric, ts time.Time) {
	pts := make([]domain.PerfdataPoint, 0, len(metrics))
	for _, m := range metrics {
		pts = append(pts, domain.PerfdataPoint{
			Time: ts, HostName: hostName, ServiceDesc: svcDesc,
			Metric: m.Label, Value: m.Value, UOM: m.UOM,
			Warn: m.Warn, Crit: m.Crit, Min: m.Min, Max: m.Max,
		})
	}
	d.emitBrokLocked(domain.BrokPerfdata, ts, domain.PerfdataBatchPayload{Points: pts})
}

func (d *Daemon) emitInitialSyncLocked(now time.Time) {
	payload := domain.InitialSyncPayload{
		SchedulerName:    d.opts.Name,
		Hosts:            make([]domain.HostStatus, 0, len(d.hosts)),
		Services:         make([]domain.ServiceStatus, 0, len(d.svcs)),
		Downtimes:        make([]domain.Downtime, 0, len(d.downtimes)),
		Acknowledgements: make([]domain.Acknowledgement, 0, len(d.acks)),
		Comments:         make([]domain.Comment, 0, len(d.comments)),
	}
	for _, h := range d.hosts {
		payload.Hosts = append(payload.Hosts, *h.Clone())
	}
	for _, s := range d.svcs {
		payload.Services = append(payload.Services, *s.Clone())
	}
	for _, dt := range d.downtimes {
		payload.Downtimes = append(payload.Downtimes, dt)
	}
	for _, a := range d.acks {
		payload.Acknowledgements = append(payload.Acknowledgements, a)
	}
	for _, c := range d.comments {
		payload.Comments = append(payload.Comments, c)
	}
	d.emitBrokLocked(domain.BrokInitialSync, now, payload)
}

func (d *Daemon) emitBrokLocked(typ domain.BrokType, ts time.Time, payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		d.logger.Error("failed to marshal brok payload", "type", typ, "err", err)
		return
	}
	d.brokSeq++
	d.broks = append(d.broks, domain.Brok{
		Seq:       d.brokSeq,
		Type:      typ,
		Timestamp: ts,
		Source:    d.opts.Name,
		Payload:   raw,
	})
	d.stats.BroksEmitted++
	if len(d.broks) > d.opts.MaxBroks {
		drop := len(d.broks) - d.opts.MaxBroks
		d.broks = append([]domain.Brok(nil), d.broks[drop:]...)
		d.brokBaseSeq = d.broks[0].Seq - 1
	}
}

func (d *Daemon) Info() domain.DaemonInfo {
	d.mu.Lock()
	defer d.mu.Unlock()
	return domain.DaemonInfo{
		Name:          d.opts.Name,
		Role:          domain.RoleScheduler,
		Realm:         d.opts.Realm,
		Address:       d.opts.Address,
		Port:          d.opts.Port,
		Active:        d.active,
		Healthy:       true,
		ConfigHash:    d.configHash,
		Version:       d.opts.Version,
		LastHeartbeat: d.clk.Now(),
		StartedAt:     d.startedAt,
		Stats:         d.stats,
	}
}

func (d *Daemon) handlePing(w http.ResponseWriter, _ *http.Request) {
	info := d.Info()
	rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{Info: info, ConfigHash: info.ConfigHash, Stats: info.Stats})
}

func (d *Daemon) handlePushConfig(w http.ResponseWriter, r *http.Request) {
	var req rpc.PushConfigRequest
	if err := rpc.DecodeJSON(r, &req); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	d.ApplyConfig(req)
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (d *Daemon) handleLeaseChecks(w http.ResponseWriter, r *http.Request) {
	var req rpc.LeaseChecksRequest
	if err := rpc.DecodeJSON(r, &req); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	checks := d.LeaseChecks(req.PollerName, req.Max)
	rpc.WriteJSON(w, http.StatusOK, rpc.LeaseChecksResponse{Checks: checks})
}

func (d *Daemon) handleSubmitResults(w http.ResponseWriter, r *http.Request) {
	var req rpc.SubmitResultsRequest
	if err := rpc.DecodeJSON(r, &req); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	d.SubmitResults(req.Results)
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (d *Daemon) handleLeaseActions(w http.ResponseWriter, r *http.Request) {
	var req rpc.LeaseActionsRequest
	if err := rpc.DecodeJSON(r, &req); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	actions := d.LeaseActions(req.ReactionnerName, req.Max)
	rpc.WriteJSON(w, http.StatusOK, rpc.LeaseActionsResponse{Actions: actions})
}

func (d *Daemon) handleSubmitActionResults(w http.ResponseWriter, r *http.Request) {
	var req rpc.SubmitActionResultsRequest
	if err := rpc.DecodeJSON(r, &req); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	d.SubmitActionResults(req.Results)
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (d *Daemon) handleFetchBroks(w http.ResponseWriter, r *http.Request) {
	after, _ := strconv.ParseUint(strings.TrimSpace(r.URL.Query().Get("after")), 10, 64)
	limit, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
	rpc.WriteJSON(w, http.StatusOK, d.FetchBroks(after, limit))
}

func (d *Daemon) handleCommand(w http.ResponseWriter, r *http.Request) {
	var cmd domain.ExternalCommand
	if err := rpc.DecodeJSON(r, &cmd); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := d.ExecuteCommand(cmd); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (d *Daemon) handlePassive(w http.ResponseWriter, r *http.Request) {
	var req rpc.PassiveCheckRequest
	if err := rpc.DecodeJSON(r, &req); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	objType := domain.ObjectHost
	if req.ServiceDesc != "" {
		objType = domain.ObjectService
	}
	err := d.ExecuteCommand(domain.ExternalCommand{
		Kind:        domain.CmdPassiveCheckResult,
		ObjectType:  objType,
		HostName:    req.HostName,
		ServiceDesc: req.ServiceDesc,
		Author:      req.Author,
		ExitCode:    req.ExitCode,
		Output:      req.Output,
		PerfdataRaw: req.PerfdataRaw,
		Timestamp:   d.clk.Now(),
	})
	if err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
