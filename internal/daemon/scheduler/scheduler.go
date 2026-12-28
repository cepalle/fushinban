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
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/fsm"
	"github.com/cepalle/shinken-go/internal/graph"
	"github.com/cepalle/shinken-go/internal/macro"
	"github.com/cepalle/shinken-go/internal/perfdata"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/timeperiod"
	"github.com/cepalle/shinken-go/internal/trigger"
)

const (
	defaultMaxBroks      = 65536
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
	TLS                  rpc.TLSConfig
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
	req        domain.CheckRequest
	leasedAt   time.Time
	poller     string
	activeMods []string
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
	client    *rpc.Client
	startedAt time.Time

	mu               sync.Mutex
	active           bool
	configHash       string
	userMacros       map[string]string
	commands         map[string]domain.Command
	contacts         map[string]domain.Contact
	contactGrps      map[string]domain.ContactGroup
	notificationWays map[string]domain.NotificationWay
	triggers         map[string]domain.Trigger
	periods          *timeperiod.Evaluator
	hostDeps         []domain.HostDependency
	svcDeps          []domain.ServiceDependency
	hostEscs         map[string][]domain.HostEscalation
	svcEscs          map[domain.ServiceKey][]domain.ServiceEscalation
	checkMods        map[string]domain.CheckModulation
	resultMods       map[string]domain.ResultModulation
	biMods           map[string]domain.BusinessImpactModulation
	macroMods        map[string]domain.MacroModulation
	checkActiveMods  map[string][]string

	hostCfg      map[string]domain.Host
	svcCfg       map[domain.ServiceKey]domain.Service
	hosts        map[string]*domain.HostStatus
	svcs         map[domain.ServiceKey]*domain.ServiceStatus
	sortedHosts  []string
	hostServices map[string][]string
	bpASTs       map[domain.ServiceKey]bprule.Node
	bpCompiled   map[domain.ServiceKey]*bprule.CompiledRule
	bpByDep      map[bprule.NodeID][]domain.ServiceKey
	depGraph     *graph.DependencyGraph

	downtimes         map[string]domain.Downtime
	contactDowntimes  map[string]domain.ContactDowntime
	acks              map[string]domain.Acknowledgement
	comments          map[string]domain.Comment
	hasActiveDowntime bool

	heap              checkHeap
	queuedKeys        map[string]*scheduledItem
	inflight          map[string]inflightLease
	inflightOrder     []string
	inflightOrderHead int
	actionBuf         []domain.NotificationRequest
	actionHead        int
	actionCount       int
	inflightAct       map[string]inflightAction
	inflightActOrder  []string
	inflightActHead   int

	brokSeq     uint64
	brokRing    []domain.Brok
	brokHead    int
	brokCount   int
	brokBaseSeq uint64
	reqSeq      atomic.Uint64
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
	logger := opts.Logger.With("daemon", opts.Name, "role", "scheduler")
	client := rpc.NewClient(opts.Token, 5*time.Second)
	if opts.TLS.Enabled() {
		if c, err := rpc.NewClientWithTLS(opts.Token, 5*time.Second, opts.TLS); err != nil {
			logger.Error("failed to initialize RPC TLS client, falling back to plain client", "err", err)
		} else {
			client = c
		}
	}
	return &Daemon{
		opts:             opts,
		clk:              opts.Clock,
		logger:           logger,
		client:           client,
		startedAt:        opts.Clock.Now(),
		commands:         make(map[string]domain.Command),
		contacts:         make(map[string]domain.Contact),
		contactGrps:      make(map[string]domain.ContactGroup),
		notificationWays: make(map[string]domain.NotificationWay),
		triggers:         make(map[string]domain.Trigger),
		hostEscs:         make(map[string][]domain.HostEscalation),
		svcEscs:          make(map[domain.ServiceKey][]domain.ServiceEscalation),
		checkMods:        make(map[string]domain.CheckModulation),
		resultMods:       make(map[string]domain.ResultModulation),
		biMods:           make(map[string]domain.BusinessImpactModulation),
		macroMods:        make(map[string]domain.MacroModulation),
		checkActiveMods:  make(map[string][]string),
		hostCfg:          make(map[string]domain.Host),
		svcCfg:           make(map[domain.ServiceKey]domain.Service),
		hosts:            make(map[string]*domain.HostStatus),
		svcs:             make(map[domain.ServiceKey]*domain.ServiceStatus),
		hostServices:     make(map[string][]string),
		bpASTs:           make(map[domain.ServiceKey]bprule.Node),
		bpCompiled:       make(map[domain.ServiceKey]*bprule.CompiledRule),
		bpByDep:          make(map[bprule.NodeID][]domain.ServiceKey),
		downtimes:        make(map[string]domain.Downtime),
		contactDowntimes: make(map[string]domain.ContactDowntime),
		acks:             make(map[string]domain.Acknowledgement),
		comments:         make(map[string]domain.Comment),
		queuedKeys:       make(map[string]*scheduledItem),
		inflight:         make(map[string]inflightLease),
		inflightAct:      make(map[string]inflightAction),
		brokRing:         make([]domain.Brok, opts.MaxBroks),
	}
}

func (d *Daemon) nextReqID(prefix string) string {
	return prefix + strconv.FormatUint(d.reqSeq.Add(1), 10)
}

func (d *Daemon) pushActionLocked(act domain.NotificationRequest) {
	if len(d.actionBuf) == 0 {
		d.actionBuf = make([]domain.NotificationRequest, 64)
	}
	if d.actionCount == len(d.actionBuf) {
		newBuf := make([]domain.NotificationRequest, len(d.actionBuf)*2)
		n1 := copy(newBuf, d.actionBuf[d.actionHead:])
		copy(newBuf[n1:], d.actionBuf[:d.actionHead])
		d.actionBuf = newBuf
		d.actionHead = 0
	}
	tail := (d.actionHead + d.actionCount) % len(d.actionBuf)
	d.actionBuf[tail] = act
	d.actionCount++
}

func (d *Daemon) popActionsLocked(max int) []domain.NotificationRequest {
	if d.actionCount == 0 || max <= 0 {
		return nil
	}
	n := max
	if n > d.actionCount {
		n = d.actionCount
	}
	out := make([]domain.NotificationRequest, n)
	capBuf := len(d.actionBuf)
	for i := range n {
		idx := (d.actionHead + i) % capBuf
		out[i] = d.actionBuf[idx]
		d.actionBuf[idx] = domain.NotificationRequest{} // release references for GC
	}
	d.actionHead = (d.actionHead + n) % capBuf
	d.actionCount -= n
	if d.actionCount == 0 {
		d.actionHead = 0
	}
	return out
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
// On cold start or standby->active HA spare promotion, it hydrates persisted runtime state
// from Broker when Peers.BrokerURL is available.
func (d *Daemon) ApplyConfig(req rpc.PushConfigRequest) {
	// Fetch retention outside d.mu so ping/stats never stall during Broker I/O.
	d.mu.Lock()
	needHydrate := (len(d.hosts) == 0 || !d.active) && req.Active && req.Peers.BrokerURL != "" && req.Slice != nil && len(req.Slice.Hosts) > 0
	d.mu.Unlock()

	var hydrated *domain.RetentionSnapshot
	if needHydrate {
		hostNames := make([]string, len(req.Slice.Hosts))
		for i, h := range req.Slice.Hosts {
			hostNames[i] = h.Name
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		snap, err := d.client.FetchRetention(ctx, req.Peers.BrokerURL, rpc.RetentionRequest{
			SchedulerName: d.opts.Name,
			HostNames:     hostNames,
		})
		cancel()
		if err != nil {
			d.logger.Warn("retention hydration unavailable, continuing fresh", "broker_url", req.Peers.BrokerURL, "err", err)
		} else {
			hydrated = &snap
			d.logger.Info("hydrated runtime state from broker retention",
				"broker_url", req.Peers.BrokerURL,
				"hosts", len(snap.Hosts),
				"services", len(snap.Services),
				"downtimes", len(snap.Downtimes),
				"contact_downtimes", len(snap.ContactDowntimes),
				"acks", len(snap.Acknowledgements),
				"comments", len(snap.Comments),
			)
		}
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	wasActive := d.active
	d.active = req.Active
	if req.Slice == nil {
		return
	}
	slice := req.Slice
	now := d.clk.Now()

	// Only apply fetched retention on cold start or standby->active promotion.
	if len(d.hosts) > 0 && wasActive {
		hydrated = nil
	}

	var retainedHosts map[string]*domain.HostStatus
	var retainedSvcs map[domain.ServiceKey]*domain.ServiceStatus
	if hydrated != nil {
		retainedHosts = make(map[string]*domain.HostStatus, len(hydrated.Hosts))
		for i := range hydrated.Hosts {
			h := hydrated.Hosts[i].Clone()
			retainedHosts[h.Name] = h
		}
		retainedSvcs = make(map[domain.ServiceKey]*domain.ServiceStatus, len(hydrated.Services))
		for i := range hydrated.Services {
			s := hydrated.Services[i].Clone()
			retainedSvcs[s.Key()] = s
		}
	}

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
	d.notificationWays = make(map[string]domain.NotificationWay, len(slice.NotificationWays))
	for _, nw := range slice.NotificationWays {
		d.notificationWays[nw.Name] = nw
	}
	d.triggers = make(map[string]domain.Trigger, len(slice.Triggers))
	for _, tr := range slice.Triggers {
		d.triggers[tr.Name] = tr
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

	d.checkMods = make(map[string]domain.CheckModulation, len(slice.CheckModulations))
	for _, m := range slice.CheckModulations {
		d.checkMods[m.Name] = m
	}
	d.resultMods = make(map[string]domain.ResultModulation, len(slice.ResultModulations))
	for _, m := range slice.ResultModulations {
		d.resultMods[m.Name] = m
	}
	d.biMods = make(map[string]domain.BusinessImpactModulation, len(slice.BIModulations))
	for _, m := range slice.BIModulations {
		d.biMods[m.Name] = m
	}
	d.macroMods = make(map[string]domain.MacroModulation, len(slice.MacroModulations))
	for _, m := range slice.MacroModulations {
		d.macroMods[m.Name] = m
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
			existing.EventHandler = h.EventHandler
			existing.EventHandlerEnabled = h.EventHandlerEnabled
			existing.Notes = h.Notes
			existing.NotesURL = h.NotesURL
			existing.ActionURL = h.ActionURL
			existing.IconImage = h.IconImage
			existing.IconImageAlt = h.IconImageAlt
			existing.Coords2D = h.Coords2D
			existing.CustomVars = h.CustomVars
			existing.SchedulerName = d.opts.Name
			existing.UpdatedAt = now
			if rh, ok := retainedHosts[h.Name]; ok {
				applyRetainedHostFields(existing, rh)
			}
			newHosts[h.Name] = existing
		} else {
			st := &domain.HostStatus{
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
				EventHandler:            h.EventHandler,
				EventHandlerEnabled:     h.EventHandlerEnabled,
				Notes:                   h.Notes,
				NotesURL:                h.NotesURL,
				ActionURL:               h.ActionURL,
				IconImage:               h.IconImage,
				IconImageAlt:            h.IconImageAlt,
				Coords2D:                h.Coords2D,
				SchedulerName:           d.opts.Name,
				CustomVars:              h.CustomVars,
				UpdatedAt:               now,
			}
			if rh, ok := retainedHosts[h.Name]; ok {
				applyRetainedHostFields(st, rh)
			}
			newHosts[h.Name] = st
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
			existing.EventHandler = s.EventHandler
			existing.EventHandlerEnabled = s.EventHandlerEnabled
			existing.Notes = s.Notes
			existing.NotesURL = s.NotesURL
			existing.ActionURL = s.ActionURL
			existing.IconImage = s.IconImage
			existing.IconImageAlt = s.IconImageAlt
			existing.Coords2D = s.Coords2D
			existing.CustomVars = s.CustomVars
			existing.SchedulerName = d.opts.Name
			existing.UpdatedAt = now
			if rs, ok := retainedSvcs[k]; ok {
				applyRetainedServiceFields(existing, rs)
			}
			newSvcs[k] = existing
		} else {
			st := &domain.ServiceStatus{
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
				EventHandler:            s.EventHandler,
				EventHandlerEnabled:     s.EventHandlerEnabled,
				Notes:                   s.Notes,
				NotesURL:                s.NotesURL,
				ActionURL:               s.ActionURL,
				IconImage:               s.IconImage,
				IconImageAlt:            s.IconImageAlt,
				Coords2D:                s.Coords2D,
				SchedulerName:           d.opts.Name,
				CustomVars:              s.CustomVars,
				UpdatedAt:               now,
			}
			if rs, ok := retainedSvcs[k]; ok {
				applyRetainedServiceFields(st, rs)
			}
			newSvcs[k] = st
		}
	}

	if hydrated != nil {
		d.downtimes = make(map[string]domain.Downtime, len(hydrated.Downtimes))
		d.acks = make(map[string]domain.Acknowledgement, len(hydrated.Acknowledgements))
		d.comments = make(map[string]domain.Comment, len(hydrated.Comments))
		hostDTDepth := make(map[string]int)
		svcDTDepth := make(map[domain.ServiceKey]int)
		for _, dt := range hydrated.Downtimes {
			if dt.Cancelled {
				continue
			}
			if _, ok := newHostCfg[dt.HostName]; !ok {
				continue
			}
			d.downtimes[dt.ID] = dt
			if dt.Active || (!now.Before(dt.StartTime) && now.Before(dt.EndTime)) {
				if dt.ObjectType == domain.ObjectHost {
					hostDTDepth[dt.HostName]++
				} else {
					svcDTDepth[domain.ServiceKey{HostName: dt.HostName, Description: dt.ServiceDesc}]++
				}
			}
		}
		for name, depth := range hostDTDepth {
			if st, ok := newHosts[name]; ok && depth > st.DowntimeDepth {
				st.DowntimeDepth = depth
				st.InDowntime = true
			}
		}
		for k, depth := range svcDTDepth {
			if st, ok := newSvcs[k]; ok && depth > st.DowntimeDepth {
				st.DowntimeDepth = depth
				st.InDowntime = true
			}
		}
		for _, ack := range hydrated.Acknowledgements {
			if !ack.Active {
				continue
			}
			if _, ok := newHostCfg[ack.HostName]; !ok {
				continue
			}
			d.acks[ack.ID] = ack
			if ack.ObjectType == domain.ObjectHost {
				if st, ok := newHosts[ack.HostName]; ok {
					st.Acknowledged = true
				}
			} else {
				if st, ok := newSvcs[domain.ServiceKey{HostName: ack.HostName, Description: ack.ServiceDesc}]; ok {
					st.Acknowledged = true
				}
			}
		}
		for _, c := range hydrated.Comments {
			if _, ok := newHostCfg[c.HostName]; !ok {
				continue
			}
			d.comments[c.ID] = c
		}
		d.contactDowntimes = make(map[string]domain.ContactDowntime, len(hydrated.ContactDowntimes))
		for _, cd := range hydrated.ContactDowntimes {
			if cd.Cancelled {
				continue
			}
			cd.Active = !now.Before(cd.StartTime) && now.Before(cd.EndTime)
			d.contactDowntimes[cd.ID] = cd
		}
	}

	d.hostCfg = newHostCfg
	d.hosts = newHosts
	d.svcCfg = newSvcCfg
	d.svcs = newSvcs
	d.bpASTs = newBPs

	// Rebuild dependency graph including bp_rule edges.
	d.rebuildGraphLocked()
	if hydrated != nil {
		graph.Analyze(d.depGraph, d.hosts, d.svcs)
	}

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
		st := d.hosts[h.Name]
		if st.ActiveChecksEnabled && h.CheckCommand != "" {
			due := now.Add(spread(idx))
			idx++
			d.scheduleItemLocked(domain.ObjectHost, h.Name, "", due, false)
			st.NextCheck = &due
		}
	}
	for _, s := range slice.Services {
		if s.BPRule != "" {
			continue
		}
		st := d.svcs[s.Key()]
		if st.ActiveChecksEnabled && s.CheckCommand != "" {
			due := now.Add(spread(idx))
			idx++
			d.scheduleItemLocked(domain.ObjectService, s.HostName, s.Description, due, false)
			st.NextCheck = &due
		}
	}

	d.stats.HostCount = len(d.hosts)
	d.stats.ServiceCount = len(d.svcs)
	d.stats.ChecksScheduled = int64(d.heap.Len())

	// Emit full initial sync brok.
	d.emitInitialSyncLocked(now)
}

func applyRetainedHostFields(dst, src *domain.HostStatus) {
	dst.State = src.State
	dst.StateType = src.StateType
	dst.Attempt = src.Attempt
	dst.LastCheck = src.LastCheck
	dst.LastStateChange = src.LastStateChange
	dst.LastHardState = src.LastHardState
	dst.LastHardStateChange = src.LastHardStateChange
	dst.LastNotification = src.LastNotification
	dst.NotificationNumber = src.NotificationNumber
	dst.ProblemStartedAt = src.ProblemStartedAt
	dst.Flapping = src.Flapping
	dst.PercentStateChange = src.PercentStateChange
	dst.StateHistory = src.StateHistory
	dst.Acknowledged = src.Acknowledged
	dst.InDowntime = src.InDowntime
	dst.DowntimeDepth = src.DowntimeDepth
	dst.ActiveChecksEnabled = src.ActiveChecksEnabled
	dst.NotificationsEnabled = src.NotificationsEnabled
	dst.Output = src.Output
	dst.LongOutput = src.LongOutput
	dst.Perfdata = src.Perfdata
	dst.PerfdataRaw = src.PerfdataRaw
}

func applyRetainedServiceFields(dst, src *domain.ServiceStatus) {
	dst.State = src.State
	dst.StateType = src.StateType
	dst.Attempt = src.Attempt
	dst.LastCheck = src.LastCheck
	dst.LastStateChange = src.LastStateChange
	dst.LastHardState = src.LastHardState
	dst.LastHardStateChange = src.LastHardStateChange
	dst.LastNotification = src.LastNotification
	dst.NotificationNumber = src.NotificationNumber
	dst.ProblemStartedAt = src.ProblemStartedAt
	dst.Flapping = src.Flapping
	dst.PercentStateChange = src.PercentStateChange
	dst.StateHistory = src.StateHistory
	dst.Acknowledged = src.Acknowledged
	dst.InDowntime = src.InDowntime
	dst.DowntimeDepth = src.DowntimeDepth
	dst.ActiveChecksEnabled = src.ActiveChecksEnabled
	dst.NotificationsEnabled = src.NotificationsEnabled
	dst.Output = src.Output
	dst.LongOutput = src.LongOutput
	dst.Perfdata = src.Perfdata
	dst.PerfdataRaw = src.PerfdataRaw
}

func (d *Daemon) rebuildGraphLocked() {
	hosts := make([]domain.Host, 0, len(d.hostCfg))
	sortedHosts := make([]string, 0, len(d.hostCfg))
	for name, h := range d.hostCfg {
		hosts = append(hosts, h)
		sortedHosts = append(sortedHosts, name)
	}
	sort.Strings(sortedHosts)
	d.sortedHosts = sortedHosts

	svcs := make([]domain.Service, 0, len(d.svcCfg))
	hostServices := make(map[string][]string, len(d.hostCfg))
	for _, s := range d.svcCfg {
		svcs = append(svcs, s)
		hostServices[s.HostName] = append(hostServices[s.HostName], s.Description)
	}
	for h := range hostServices {
		sort.Strings(hostServices[h])
	}
	d.hostServices = hostServices

	lookup := d.stateLookupLocked()
	bpDeps := make(map[domain.ServiceKey][]bprule.NodeID, len(d.bpASTs))
	bpCompiled := make(map[domain.ServiceKey]*bprule.CompiledRule, len(d.bpASTs))
	bpByDep := make(map[bprule.NodeID][]domain.ServiceKey, len(d.bpASTs)*2)

	for k, ast := range d.bpASTs {
		compiled := bprule.Compile(ast, lookup)
		bpCompiled[k] = compiled
		bpDeps[k] = compiled.Dependencies
		for _, dep := range compiled.Dependencies {
			bpByDep[dep] = append(bpByDep[dep], k)
		}
	}
	d.bpCompiled = bpCompiled
	d.bpByDep = bpByDep
	d.depGraph = graph.New(hosts, svcs, d.hostDeps, d.svcDeps, bpDeps)
}

type schedLookup struct {
	hosts        map[string]*domain.HostStatus
	svcs         map[domain.ServiceKey]*domain.ServiceStatus
	sortedHosts  []string
	hostServices map[string][]string
}

func (l schedLookup) Hosts() []string {
	return l.sortedHosts
}

func (l schedLookup) Services(hostName string) []string {
	return l.hostServices[hostName]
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
	return schedLookup{
		hosts:        d.hosts,
		svcs:         d.svcs,
		sortedHosts:  d.sortedHosts,
		hostServices: d.hostServices,
	}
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

	out := make([]domain.CheckRequest, 0, min(max, d.heap.Len()))
	for len(out) < max && d.heap.Len() > 0 {
		top := d.heap[0]
		if top.dueAt.After(now) {
			break
		}
		item := heap.Pop(&d.heap).(*scheduledItem)
		delete(d.queuedKeys, item.key)

		req, activeMods, ok := d.buildCheckRequestLocked(item, now)
		if !ok {
			continue
		}
		d.inflight[req.ID] = inflightLease{req: req, leasedAt: now, poller: pollerName, activeMods: activeMods}
		d.inflightOrder = append(d.inflightOrder, req.ID)
		out = append(out, req)
	}
	d.stats.ChecksScheduled = int64(d.heap.Len())
	d.stats.ChecksInFlight = int64(len(d.inflight))
	return out
}

// SubmitResults processes check results from Pollers (or passive checks).
// Only triggers BP rule and impact graph recomputation when at least one object
// changed state or exited PENDING, keeping steady-state OK checks O(len(results)).
func (d *Daemon) SubmitResults(results []domain.CheckResult) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.clk.Now()
	anyStateChanged := false
	var dirtyBPs map[domain.ServiceKey]struct{}

	for _, res := range results {
		var checkMods []string
		var foundLease bool
		if res.RequestID != "" {
			if lease, ok := d.inflight[res.RequestID]; ok {
				checkMods = lease.activeMods
				foundLease = true
				delete(d.inflight, res.RequestID)
			}
		}
		if !foundLease && !res.Passive {
			objKey := string(res.ObjectType) + ":" + res.HostName + "\x00" + res.ServiceDesc
			checkMods = d.checkActiveMods[objKey]
		}
		if res.CheckTime.IsZero() {
			res.CheckTime = now
		}
		if stateChanged := d.applyCheckResultLocked(res, checkMods, now); stateChanged {
			anyStateChanged = true
			if len(d.bpByDep) > 0 {
				var depID bprule.NodeID
				if res.ObjectType == domain.ObjectHost {
					depID = bprule.NodeID{HostName: res.HostName}
				} else {
					depID = bprule.NodeID{HostName: res.HostName, ServiceDesc: res.ServiceDesc}
				}
				if affected := d.bpByDep[depID]; len(affected) > 0 {
					if dirtyBPs == nil {
						dirtyBPs = make(map[domain.ServiceKey]struct{}, len(affected))
					}
					for _, k := range affected {
						dirtyBPs[k] = struct{}{}
					}
				}
			}
		}
		d.stats.ChecksExecuted++
	}
	if len(dirtyBPs) > 0 {
		d.evaluateDirtyBPRulesLocked(dirtyBPs, now)
	}
	if anyStateChanged {
		d.recomputeImpactGraphLocked(now)
	}
	d.stats.ChecksScheduled = int64(d.heap.Len())
	d.stats.ChecksInFlight = int64(len(d.inflight))
	d.stats.ActionsQueued = int64(d.actionCount)
}

func (d *Daemon) applyCheckResultLocked(res domain.CheckResult, checkMods []string, now time.Time) bool {
	if len(res.Perfdata) == 0 && strings.TrimSpace(res.PerfdataRaw) != "" {
		if parsed, err := perfdata.Parse(res.PerfdataRaw); err == nil {
			res.Perfdata = parsed
		}
	}

	if res.ObjectType == domain.ObjectHost {
		cfg, okC := d.hostCfg[res.HostName]
		st, okS := d.hosts[res.HostName]
		if !okC || !okS {
			return false
		}
		prevState := st.State
		evalCfg := cfg
		if trigs := d.resolveTriggersLocked(cfg.Triggers); len(trigs) > 0 {
			tout := trigger.Evaluate(trigs, trigger.EvalInput{
				ObjectType:     domain.ObjectHost,
				HostName:       cfg.Name,
				ExitCode:       res.ExitCode,
				Output:         res.Output,
				Perfdata:       res.Perfdata,
				BusinessImpact: cfg.BusinessImpact,
			})
			if len(tout.MatchedTriggers) > 0 {
				res.ExitCode = tout.ExitCode
				res.Output = tout.Output
				res.Perfdata = tout.Perfdata
				evalCfg.BusinessImpact = tout.BusinessImpact.Clamp()
			}
		}
		ctx := fsm.EvalContext{
			Now:                  now,
			Periods:              d.periods,
			SuppressImpactAlerts: d.opts.SuppressImpactAlerts,
			ResultModulations:    d.resolveResultModsLocked(evalCfg.ResultModulations),
			BIModulations:        d.resolveBIModsLocked(evalCfg.BIModulations),
		}
		tr := fsm.EvaluateHostCheck(st, evalCfg, res, d.hostEscs[cfg.Name], ctx)
		st.EventHandler = cfg.EventHandler
		st.EventHandlerEnabled = cfg.EventHandlerEnabled
		st.ActiveModulations = mergeUniqueStrings(checkMods, st.ActiveModulations)
		if tr.ClearAck {
			d.clearNonPersistentAcksLocked(domain.ObjectHost, cfg.Name, "", now)
		}
		if tr.HistoryEntry != nil {
			d.emitBrokLocked(domain.BrokStateHistory, now, *tr.HistoryEntry)
		}
		if tr.EventHandler != nil {
			d.enqueueHostEventHandlerLocked(cfg, st, tr.EventHandler, now)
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
		return prevState != st.State || tr.StateChanged
	}

	key := domain.ServiceKey{HostName: res.HostName, Description: res.ServiceDesc}
	cfg, okC := d.svcCfg[key]
	st, okS := d.svcs[key]
	if !okC || !okS {
		return false
	}
	prevState := st.State
	evalCfg := cfg
	if trigs := d.resolveTriggersLocked(cfg.Triggers); len(trigs) > 0 {
		tout := trigger.Evaluate(trigs, trigger.EvalInput{
			ObjectType:     domain.ObjectService,
			HostName:       cfg.HostName,
			ServiceDesc:    cfg.Description,
			ExitCode:       res.ExitCode,
			Output:         res.Output,
			Perfdata:       res.Perfdata,
			BusinessImpact: cfg.BusinessImpact,
		})
		if len(tout.MatchedTriggers) > 0 {
			res.ExitCode = tout.ExitCode
			res.Output = tout.Output
			res.Perfdata = tout.Perfdata
			evalCfg.BusinessImpact = tout.BusinessImpact.Clamp()
		}
	}
	ctx := fsm.EvalContext{
		Now:                  now,
		Periods:              d.periods,
		SuppressImpactAlerts: d.opts.SuppressImpactAlerts,
		ResultModulations:    d.resolveResultModsLocked(evalCfg.ResultModulations),
		BIModulations:        d.resolveBIModsLocked(evalCfg.BIModulations),
	}
	tr := fsm.EvaluateServiceCheck(st, evalCfg, res, d.svcEscs[key], ctx)
	st.EventHandler = cfg.EventHandler
	st.EventHandlerEnabled = cfg.EventHandlerEnabled
	st.ActiveModulations = mergeUniqueStrings(checkMods, st.ActiveModulations)
	if tr.ClearAck {
		d.clearNonPersistentAcksLocked(domain.ObjectService, cfg.HostName, cfg.Description, now)
	}
	if tr.HistoryEntry != nil {
		d.emitBrokLocked(domain.BrokStateHistory, now, *tr.HistoryEntry)
	}
	if tr.EventHandler != nil {
		d.enqueueServiceEventHandlerLocked(cfg, st, tr.EventHandler, now)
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
	return prevState != st.State || tr.StateChanged
}

func (d *Daemon) evaluateBPRulesLocked(now time.Time) {
	if len(d.bpCompiled) == 0 {
		return
	}
	all := make(map[domain.ServiceKey]struct{}, len(d.bpCompiled))
	for k := range d.bpCompiled {
		all[k] = struct{}{}
	}
	d.evaluateDirtyBPRulesLocked(all, now)
}

func (d *Daemon) evaluateDirtyBPRulesLocked(dirty map[domain.ServiceKey]struct{}, now time.Time) {
	if len(dirty) == 0 || len(d.bpCompiled) == 0 {
		return
	}
	lookup := d.stateLookupLocked()
	// Propagate only across dirty BP rules and any parent BP rules that depend on them (max 3 hops).
	curDirty := dirty
	for range 3 {
		var nextDirty map[domain.ServiceKey]struct{}
		for key := range curDirty {
			compiled := d.bpCompiled[key]
			cfg := d.svcCfg[key]
			st := d.svcs[key]
			if compiled == nil || st == nil {
				continue
			}
			if st.State == domain.ServicePending && d.hasPendingDepLocked(compiled.Dependencies) {
				continue
			}
			eval := compiled.Evaluate(lookup)
			prevState := st.State
			prevExpl := st.BPExplanation
			if prevState == eval.State && prevExpl == eval.Explanation && st.StateType == domain.StateHard {
				// Fast path: unchanged BP state & explanation — avoid running FSM/flap spam.
				continue
			}
			res := domain.CheckResult{
				ObjectType:  domain.ObjectService,
				HostName:    key.HostName,
				ServiceDesc: key.Description,
				ExitCode:    int(eval.State),
				Output:      fmt.Sprintf("BP %s - %s", eval.State.String(), eval.Explanation),
				CheckTime:   now,
				Passive:     true,
			}
			tr := fsm.EvaluateServiceCheck(st, cfg, res, d.svcEscs[key], fsm.EvalContext{
				Now:                  now,
				Periods:              d.periods,
				SuppressImpactAlerts: d.opts.SuppressImpactAlerts,
				ResultModulations:    d.resolveResultModsLocked(cfg.ResultModulations),
				BIModulations:        d.resolveBIModsLocked(cfg.BIModulations),
			})
			st.EventHandler = cfg.EventHandler
			st.EventHandlerEnabled = cfg.EventHandlerEnabled
			st.BPExplanation = eval.Explanation
			if tr.StateChanged || prevState != st.State || prevExpl != eval.Explanation {
				if tr.HistoryEntry != nil {
					d.emitBrokLocked(domain.BrokStateHistory, now, *tr.HistoryEntry)
				}
				if tr.EventHandler != nil {
					d.enqueueServiceEventHandlerLocked(cfg, st, tr.EventHandler, now)
				}
				for _, n := range tr.Notifications {
					d.enqueueServiceNotificationsLocked(cfg, st, n, "", "", now)
				}
				d.emitBrokLocked(domain.BrokServiceStatus, now, st.Clone())
				if parents := d.bpByDep[bprule.NodeID{HostName: key.HostName, ServiceDesc: key.Description}]; len(parents) > 0 {
					if nextDirty == nil {
						nextDirty = make(map[domain.ServiceKey]struct{}, len(parents))
					}
					for _, pk := range parents {
						nextDirty[pk] = struct{}{}
					}
				}
			}
		}
		if len(nextDirty) == 0 {
			break
		}
		curDirty = nextDirty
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

// LeaseActions pops up to max pending notification requests for a Reactionner in O(n) via ring buffer.
func (d *Daemon) LeaseActions(reactionnerName string, max int) []domain.NotificationRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	if max <= 0 {
		max = 16
	}
	now := d.clk.Now()
	out := d.popActionsLocked(max)
	if len(out) == 0 {
		return nil
	}
	for _, act := range out {
		d.inflightAct[act.ID] = inflightAction{req: act, leasedAt: now, reactionner: reactionnerName}
		d.inflightActOrder = append(d.inflightActOrder, act.ID)
	}
	d.stats.ActionsQueued = int64(d.actionCount)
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

	case domain.CmdScheduleContactDowntime:
		contactName := strings.TrimSpace(cmd.ContactName)
		if contactName == "" {
			return fmt.Errorf("contact_name is required")
		}
		start := now
		if cmd.StartTime != nil {
			start = cmd.StartTime.UTC()
		}
		end := start.Add(2 * time.Hour)
		if cmd.EndTime != nil {
			end = cmd.EndTime.UTC()
		}
		if !end.After(start) {
			return fmt.Errorf("contact downtime end_time must be after start_time")
		}
		id := strings.TrimSpace(cmd.TargetID)
		if id == "" {
			id = uuid.NewString()
		}
		cd := domain.ContactDowntime{
			ID:          id,
			ContactName: contactName,
			Author:      cmd.Author,
			Comment:     cmd.Comment,
			StartTime:   start,
			EndTime:     end,
			Active:      !now.Before(start) && now.Before(end),
			CreatedAt:   now,
		}
		d.contactDowntimes[cd.ID] = cd
		d.emitBrokLocked(domain.BrokContactDowntime, now, cd)

	case domain.CmdCancelContactDowntime:
		cd, ok := d.contactDowntimes[cmd.TargetID]
		if !ok {
			return fmt.Errorf("unknown contact downtime %q", cmd.TargetID)
		}
		cd.Cancelled = true
		cd.Active = false
		d.contactDowntimes[cd.ID] = cd
		d.emitBrokLocked(domain.BrokContactDowntime, now, cd)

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
		d.applyCheckResultLocked(res, nil, now)
		d.evaluateBPRulesLocked(now)
		d.recomputeImpactGraphLocked(now)
		d.stats.ActionsQueued = int64(d.actionCount)

	default:
		return fmt.Errorf("unsupported command %q", cmd.Kind)
	}
	return nil
}

// FetchBroks returns broks strictly after seq in O(returned) time using direct ring indexing.
// If the caller fell behind the ring buffer, Reset=true.
func (d *Daemon) FetchBroks(after uint64, limit int) rpc.BrokBatchResponse {
	d.mu.Lock()
	defer d.mu.Unlock()
	if limit <= 0 {
		limit = 200
	} else if limit > 2000 {
		limit = 2000
	}
	if after == 0 && d.brokCount == 0 {
		return rpc.BrokBatchResponse{LastSeq: d.brokSeq}
	}
	if after > 0 && d.brokSeq == 0 {
		// Scheduler restarted and has not emitted initial sync yet; instruct broker to reset cursor to 0.
		return rpc.BrokBatchResponse{Reset: true, LastSeq: 0}
	}
	if after > 0 && (after < d.brokBaseSeq || after > d.brokSeq) {
		// Slow broker fell behind bounded buffer, or scheduler restarted with lower brokSeq; emit fresh initial sync.
		d.emitInitialSyncLocked(d.clk.Now())
		lastIdx := (d.brokHead + d.brokCount - 1) % len(d.brokRing)
		return rpc.BrokBatchResponse{
			Reset:   true,
			LastSeq: d.brokSeq,
			Broks:   []domain.Brok{d.brokRing[lastIdx]},
		}
	}
	if d.brokCount == 0 || after >= d.brokSeq {
		return rpc.BrokBatchResponse{LastSeq: d.brokSeq}
	}
	startOffset := 0
	if after > d.brokBaseSeq {
		startOffset = int(after - d.brokBaseSeq)
	}
	if startOffset >= d.brokCount {
		return rpc.BrokBatchResponse{LastSeq: d.brokSeq}
	}
	avail := d.brokCount - startOffset
	if avail > limit {
		avail = limit
	}
	out := make([]domain.Brok, avail)
	ringCap := len(d.brokRing)
	for i := range avail {
		out[i] = d.brokRing[(d.brokHead+startOffset+i)%ringCap]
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

func (d *Daemon) buildCheckRequestLocked(item *scheduledItem, now time.Time) (domain.CheckRequest, []string, bool) {
	if item.objectType == domain.ObjectHost {
		cfg, ok := d.hostCfg[item.hostName]
		st, okS := d.hosts[item.hostName]
		if !ok || !okS || (!item.forced && !st.ActiveChecksEnabled) {
			return domain.CheckRequest{}, nil, false
		}
		if !item.forced && d.periods != nil && !d.periods.IsActive(cfg.CheckPeriod, now) {
			next, found := d.periods.NextValidTime(cfg.CheckPeriod, now.Add(time.Minute))
			if found {
				d.scheduleItemLocked(domain.ObjectHost, cfg.Name, "", next, false)
			}
			return domain.CheckRequest{}, nil, false
		}

		cmdSpec := cfg.CheckCommand
		var activeMods []string
		if overridden, modName := d.applyCheckModulationsLocked(cfg.CheckModulations, now); modName != "" {
			cmdSpec = overridden
			activeMods = appendUniqueString(activeMods, modName)
		}
		hostCopy := cfg
		if mergedVars, modNames := d.applyMacroModulationsLocked(cfg.CustomVars, cfg.MacroModulations, now); len(modNames) > 0 {
			hostCopy.CustomVars = mergedVars
			activeMods = mergeUniqueStrings(activeMods, modNames)
		}
		if len(activeMods) > 0 {
			d.checkActiveMods[item.key] = activeMods
		} else {
			delete(d.checkActiveMods, item.key)
		}

		cmdLine, okCmd := d.resolveCommandLineLocked(cmdSpec, &hostCopy, st, nil, nil, "", "", "", now)
		if !okCmd {
			return domain.CheckRequest{}, nil, false
		}
		return domain.CheckRequest{
			ID:          d.nextReqID("chk-"),
			ObjectType:  domain.ObjectHost,
			HostName:    cfg.Name,
			CommandLine: cmdLine,
			Timeout:     cfg.CheckTimeout,
			ScheduledAt: item.dueAt,
			Realm:       cfg.Realm,
			Scheduler:   d.opts.Name,
		}, activeMods, true
	}

	sKey := domain.ServiceKey{HostName: item.hostName, Description: item.svcDesc}
	cfg, ok := d.svcCfg[sKey]
	st, okS := d.svcs[sKey]
	if !ok || !okS || (!item.forced && !st.ActiveChecksEnabled) {
		return domain.CheckRequest{}, nil, false
	}
	if !item.forced && d.periods != nil && !d.periods.IsActive(cfg.CheckPeriod, now) {
		next, found := d.periods.NextValidTime(cfg.CheckPeriod, now.Add(time.Minute))
		if found {
			d.scheduleItemLocked(domain.ObjectService, cfg.HostName, cfg.Description, next, false)
		}
		return domain.CheckRequest{}, nil, false
	}

	cmdSpec := cfg.CheckCommand
	var activeMods []string
	if overridden, modName := d.applyCheckModulationsLocked(cfg.CheckModulations, now); modName != "" {
		cmdSpec = overridden
		activeMods = appendUniqueString(activeMods, modName)
	}

	hCfgCopy := d.hostCfg[cfg.HostName]
	if mergedHostVars, modNames := d.applyMacroModulationsLocked(hCfgCopy.CustomVars, hCfgCopy.MacroModulations, now); len(modNames) > 0 {
		hCfgCopy.CustomVars = mergedHostVars
	}
	svcCopy := cfg
	if mergedVars, modNames := d.applyMacroModulationsLocked(cfg.CustomVars, cfg.MacroModulations, now); len(modNames) > 0 {
		svcCopy.CustomVars = mergedVars
		activeMods = mergeUniqueStrings(activeMods, modNames)
	}
	if len(activeMods) > 0 {
		d.checkActiveMods[item.key] = activeMods
	} else {
		delete(d.checkActiveMods, item.key)
	}

	hSt := d.hosts[cfg.HostName]
	cmdLine, okCmd := d.resolveCommandLineLocked(cmdSpec, &hCfgCopy, hSt, &svcCopy, st, "", "", "", now)
	if !okCmd {
		return domain.CheckRequest{}, nil, false
	}
	return domain.CheckRequest{
		ID:          d.nextReqID("chk-"),
		ObjectType:  domain.ObjectService,
		HostName:    cfg.HostName,
		ServiceDesc: cfg.Description,
		CommandLine: cmdLine,
		Timeout:     cfg.CheckTimeout,
		ScheduledAt: item.dueAt,
		Realm:       cfg.Realm,
		Scheduler:   d.opts.Name,
	}, activeMods, true
}

func (d *Daemon) applyCheckModulationsLocked(modNames []string, now time.Time) (string, string) {
	for _, name := range modNames {
		cm, ok := d.checkMods[name]
		if !ok || cm.CheckCommand == "" {
			continue
		}
		if d.periods.IsActive(cm.CheckPeriod, now) {
			return cm.CheckCommand, cm.Name
		}
	}
	return "", ""
}

func (d *Daemon) applyMacroModulationsLocked(base map[string]string, modNames []string, now time.Time) (map[string]string, []string) {
	var active []string
	var merged map[string]string
	for _, name := range modNames {
		mm, ok := d.macroMods[name]
		if !ok || len(mm.Macros) == 0 {
			continue
		}
		if !d.periods.IsActive(mm.ModulationPeriod, now) {
			continue
		}
		if merged == nil {
			merged = make(map[string]string, len(base)+len(mm.Macros))
			for k, v := range base {
				merged[k] = v
			}
		}
		for k, v := range mm.Macros {
			target := strings.TrimPrefix(k, "_")
			for existingKey := range merged {
				if strings.EqualFold(strings.TrimPrefix(existingKey, "_"), target) {
					delete(merged, existingKey)
				}
			}
			merged[k] = v
		}
		if mm.Name != "" {
			active = appendUniqueString(active, mm.Name)
		}
	}
	if merged == nil {
		return base, nil
	}
	return merged, active
}

func (d *Daemon) resolveResultModsLocked(names []string) []domain.ResultModulation {
	if len(names) == 0 {
		return nil
	}
	out := make([]domain.ResultModulation, 0, len(names))
	for _, name := range names {
		if m, ok := d.resultMods[name]; ok {
			out = append(out, m)
		}
	}
	return out
}

func (d *Daemon) resolveBIModsLocked(names []string) []domain.BusinessImpactModulation {
	if len(names) == 0 {
		return nil
	}
	out := make([]domain.BusinessImpactModulation, 0, len(names))
	for _, name := range names {
		if m, ok := d.biMods[name]; ok {
			out = append(out, m)
		}
	}
	return out
}

func (d *Daemon) resolveTriggersLocked(names []string) []domain.Trigger {
	if len(names) == 0 {
		return nil
	}
	out := make([]domain.Trigger, 0, len(names))
	for _, name := range names {
		if tr, ok := d.triggers[name]; ok {
			out = append(out, tr)
		}
	}
	return out
}

func (d *Daemon) isContactInDowntimeLocked(contactName string, now time.Time) bool {
	for _, cd := range d.contactDowntimes {
		if cd.ContactName != contactName || cd.Cancelled {
			continue
		}
		if !now.Before(cd.StartTime) && now.Before(cd.EndTime) {
			return true
		}
	}
	return false
}

func hostNotificationOptionCode(ev fsm.NotificationEvent, st *domain.HostStatus) string {
	switch strings.ToUpper(strings.TrimSpace(ev.Type)) {
	case "RECOVERY":
		return "r"
	case "PROBLEM":
		if strings.EqualFold(ev.State, "UNREACHABLE") || (st != nil && st.State == domain.HostUnreachable) {
			return "u"
		}
		return "d"
	default:
		return ""
	}
}

func serviceNotificationOptionCode(ev fsm.NotificationEvent, st *domain.ServiceStatus) string {
	switch strings.ToUpper(strings.TrimSpace(ev.Type)) {
	case "RECOVERY":
		return "r"
	case "PROBLEM":
		switch strings.ToUpper(strings.TrimSpace(ev.State)) {
		case "CRITICAL":
			return "c"
		case "UNKNOWN":
			return "u"
		case "WARNING":
			return "w"
		}
		if st != nil {
			switch st.State {
			case domain.ServiceCritical:
				return "c"
			case domain.ServiceUnknown:
				return "u"
			default:
				return "w"
			}
		}
		return "w"
	default:
		return ""
	}
}

func notifOptionAllowed(options []string, code string) bool {
	if len(options) == 0 {
		return true
	}
	for _, o := range options {
		lo := strings.ToLower(strings.TrimSpace(o))
		if lo == "n" || lo == "none" {
			return false
		}
		if code == "" || lo == "a" || lo == "all" || lo == code {
			return true
		}
	}
	return false
}

func appendUniqueString(list []string, s string) []string {
	if s == "" {
		return list
	}
	for _, item := range list {
		if item == s {
			return list
		}
	}
	return append(list, s)
}

func mergeUniqueStrings(a, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := make([]string, 0, len(a)+len(b))
	for _, s := range a {
		out = appendUniqueString(out, s)
	}
	for _, s := range b {
		out = appendUniqueString(out, s)
	}
	return out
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
	effectiveBI := st.EffectiveBusinessImpact
	if len(st.Impacts) == 0 || st.BusinessImpact > effectiveBI {
		effectiveBI = st.BusinessImpact
	}
	optCode := hostNotificationOptionCode(ev, st)

	for _, cname := range contacts {
		c, ok := d.contacts[cname]
		if !ok || !c.HostNotificationsEnabled {
			continue
		}
		if d.isContactInDowntimeLocked(cname, now) {
			continue
		}

		cmdSpecs := d.selectHostNotificationCommandsLocked(c, effectiveBI, optCode, now)
		for _, cmdSpec := range cmdSpecs {
			cmdLine, _ := d.resolveCommandLineLocked(cmdSpec, &cfg, st, nil, nil, cname, ev.Type, comment, now)
			if cmdLine == "" {
				cmdLine = "builtin://notify_log"
			}
			cmdName, _ := macro.SplitCommandCall(cmdSpec)
			d.pushActionLocked(domain.NotificationRequest{
				ID:               d.nextReqID("act-"),
				Kind:             "notification",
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
	d.stats.ActionsQueued = int64(d.actionCount)
}

func (d *Daemon) enqueueServiceNotificationsLocked(cfg domain.Service, st *domain.ServiceStatus, ev fsm.NotificationEvent, author, comment string, now time.Time) {
	contacts := d.expandContactsLocked(cfg.Contacts, cfg.ContactGroups)
	if ev.UseEsc && len(ev.Targets) > 0 {
		contacts = ev.Targets
	}
	effectiveBI := st.EffectiveBusinessImpact
	if len(st.Impacts) == 0 || st.BusinessImpact > effectiveBI {
		effectiveBI = st.BusinessImpact
	}
	optCode := serviceNotificationOptionCode(ev, st)

	hCfg := d.hostCfg[cfg.HostName]
	hSt := d.hosts[cfg.HostName]
	for _, cname := range contacts {
		c, ok := d.contacts[cname]
		if !ok || !c.ServiceNotificationsEnabled {
			continue
		}
		if d.isContactInDowntimeLocked(cname, now) {
			continue
		}

		cmdSpecs := d.selectServiceNotificationCommandsLocked(c, effectiveBI, optCode, now)
		for _, cmdSpec := range cmdSpecs {
			cmdLine, _ := d.resolveCommandLineLocked(cmdSpec, &hCfg, hSt, &cfg, st, cname, ev.Type, comment, now)
			if cmdLine == "" {
				cmdLine = "builtin://notify_log"
			}
			cmdName, _ := macro.SplitCommandCall(cmdSpec)
			d.pushActionLocked(domain.NotificationRequest{
				ID:               d.nextReqID("act-"),
				Kind:             "notification",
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
	d.stats.ActionsQueued = int64(d.actionCount)
}

func (d *Daemon) selectHostNotificationCommandsLocked(c domain.Contact, effectiveBI domain.BusinessImpact, optCode string, now time.Time) []string {
	if len(c.NotificationWays) == 0 {
		if c.HostNotificationPeriod != "" && d.periods != nil && !d.periods.IsActive(c.HostNotificationPeriod, now) {
			return nil
		}
		if !notifOptionAllowed(c.HostNotificationOptions, optCode) {
			return nil
		}
		if len(c.HostNotificationCommands) > 0 {
			return c.HostNotificationCommands
		}
		return []string{"notify-log"}
	}

	var cmds []string
	for _, wayName := range c.NotificationWays {
		way, ok := d.notificationWays[wayName]
		if !ok {
			continue
		}
		if effectiveBI < way.MinBusinessImpact {
			continue
		}
		period := way.HostNotificationPeriod
		if period == "" {
			period = c.HostNotificationPeriod
		}
		if period != "" && d.periods != nil && !d.periods.IsActive(period, now) {
			continue
		}
		opts := way.HostNotificationOptions
		if len(opts) == 0 {
			opts = c.HostNotificationOptions
		}
		if !notifOptionAllowed(opts, optCode) {
			continue
		}
		wayCmds := way.HostNotificationCommands
		if len(wayCmds) == 0 {
			wayCmds = c.HostNotificationCommands
		}
		if len(wayCmds) == 0 {
			wayCmds = []string{"notify-log"}
		}
		cmds = append(cmds, wayCmds...)
	}
	return cmds
}

func (d *Daemon) selectServiceNotificationCommandsLocked(c domain.Contact, effectiveBI domain.BusinessImpact, optCode string, now time.Time) []string {
	if len(c.NotificationWays) == 0 {
		if c.ServiceNotificationPeriod != "" && d.periods != nil && !d.periods.IsActive(c.ServiceNotificationPeriod, now) {
			return nil
		}
		if !notifOptionAllowed(c.ServiceNotificationOptions, optCode) {
			return nil
		}
		if len(c.ServiceNotificationCommands) > 0 {
			return c.ServiceNotificationCommands
		}
		return []string{"notify-log"}
	}

	var cmds []string
	for _, wayName := range c.NotificationWays {
		way, ok := d.notificationWays[wayName]
		if !ok {
			continue
		}
		if effectiveBI < way.MinBusinessImpact {
			continue
		}
		period := way.ServiceNotificationPeriod
		if period == "" {
			period = c.ServiceNotificationPeriod
		}
		if period != "" && d.periods != nil && !d.periods.IsActive(period, now) {
			continue
		}
		opts := way.ServiceNotificationOptions
		if len(opts) == 0 {
			opts = c.ServiceNotificationOptions
		}
		if !notifOptionAllowed(opts, optCode) {
			continue
		}
		wayCmds := way.ServiceNotificationCommands
		if len(wayCmds) == 0 {
			wayCmds = c.ServiceNotificationCommands
		}
		if len(wayCmds) == 0 {
			wayCmds = []string{"notify-log"}
		}
		cmds = append(cmds, wayCmds...)
	}
	return cmds
}

func (d *Daemon) enqueueHostEventHandlerLocked(cfg domain.Host, st *domain.HostStatus, ev *fsm.EventHandlerEvent, now time.Time) {
	hostCopy := cfg
	if mergedVars, modNames := d.applyMacroModulationsLocked(cfg.CustomVars, cfg.MacroModulations, now); len(modNames) > 0 {
		hostCopy.CustomVars = mergedVars
	}
	cmdName, _ := macro.SplitCommandCall(ev.CommandSpec)
	cmdLine, ok := d.resolveCommandLineLocked(ev.CommandSpec, &hostCopy, st, nil, nil, "", "EVENT_HANDLER", "", now)
	if !ok {
		if strings.HasPrefix(ev.CommandSpec, "builtin://") {
			cmdLine = macro.Resolve(ev.CommandSpec, macro.Context{
				Host:             &hostCopy,
				HostStatus:       st,
				NotificationType: "EVENT_HANDLER",
				UserMacros:       d.userMacros,
				Now:              now,
			})
		} else {
			d.logger.Warn("unknown event_handler command for host", "host", cfg.Name, "command", cmdName)
			return
		}
	}
	timeout := cfg.CheckTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	d.pushActionLocked(domain.NotificationRequest{
		ID:               d.nextReqID("act-"),
		Kind:             "event_handler",
		ObjectType:       domain.ObjectHost,
		HostName:         ev.HostName,
		NotificationType: "EVENT_HANDLER",
		State:            ev.State,
		Output:           ev.Output,
		CommandName:      cmdName,
		CommandLine:      cmdLine,
		Timeout:          timeout,
		CreatedAt:        now,
		Realm:            cfg.Realm,
		Scheduler:        d.opts.Name,
	})
	d.stats.ActionsQueued = int64(d.actionCount)
}

func (d *Daemon) enqueueServiceEventHandlerLocked(cfg domain.Service, st *domain.ServiceStatus, ev *fsm.EventHandlerEvent, now time.Time) {
	hCfgCopy := d.hostCfg[cfg.HostName]
	if mergedHostVars, modNames := d.applyMacroModulationsLocked(hCfgCopy.CustomVars, hCfgCopy.MacroModulations, now); len(modNames) > 0 {
		hCfgCopy.CustomVars = mergedHostVars
	}
	svcCopy := cfg
	if mergedVars, modNames := d.applyMacroModulationsLocked(cfg.CustomVars, cfg.MacroModulations, now); len(modNames) > 0 {
		svcCopy.CustomVars = mergedVars
	}
	hSt := d.hosts[cfg.HostName]
	cmdName, _ := macro.SplitCommandCall(ev.CommandSpec)
	cmdLine, ok := d.resolveCommandLineLocked(ev.CommandSpec, &hCfgCopy, hSt, &svcCopy, st, "", "EVENT_HANDLER", "", now)
	if !ok {
		if strings.HasPrefix(ev.CommandSpec, "builtin://") {
			cmdLine = macro.Resolve(ev.CommandSpec, macro.Context{
				Host:             &hCfgCopy,
				HostStatus:       hSt,
				Service:          &svcCopy,
				ServiceStatus:    st,
				NotificationType: "EVENT_HANDLER",
				UserMacros:       d.userMacros,
				Now:              now,
			})
		} else {
			d.logger.Warn("unknown event_handler command for service", "host", cfg.HostName, "service", cfg.Description, "command", cmdName)
			return
		}
	}
	timeout := cfg.CheckTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	d.pushActionLocked(domain.NotificationRequest{
		ID:               d.nextReqID("act-"),
		Kind:             "event_handler",
		ObjectType:       domain.ObjectService,
		HostName:         ev.HostName,
		ServiceDesc:      ev.ServiceDesc,
		NotificationType: "EVENT_HANDLER",
		State:            ev.State,
		Output:           ev.Output,
		CommandName:      cmdName,
		CommandLine:      cmdLine,
		Timeout:          timeout,
		CreatedAt:        now,
		Realm:            cfg.Realm,
		Scheduler:        d.opts.Name,
	})
	d.stats.ActionsQueued = int64(d.actionCount)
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

// requeueExpiredLeasesLocked expires timed-out check and action leases in O(1) amortized
// time by draining FIFO insertion queues (all leases share constant defaultLeaseTimeout).
func (d *Daemon) requeueExpiredLeasesLocked(now time.Time) {
	for d.inflightOrderHead < len(d.inflightOrder) {
		id := d.inflightOrder[d.inflightOrderHead]
		lease, ok := d.inflight[id]
		if !ok {
			d.inflightOrder[d.inflightOrderHead] = ""
			d.inflightOrderHead++
			continue
		}
		if now.Sub(lease.leasedAt) < defaultLeaseTimeout {
			break
		}
		delete(d.inflight, id)
		d.inflightOrder[d.inflightOrderHead] = ""
		d.inflightOrderHead++
		d.scheduleItemLocked(lease.req.ObjectType, lease.req.HostName, lease.req.ServiceDesc, now, false)
	}
	if d.inflightOrderHead > 1024 && d.inflightOrderHead*2 >= len(d.inflightOrder) {
		rem := copy(d.inflightOrder, d.inflightOrder[d.inflightOrderHead:])
		d.inflightOrder = d.inflightOrder[:rem]
		d.inflightOrderHead = 0
	} else if d.inflightOrderHead == len(d.inflightOrder) {
		d.inflightOrder = d.inflightOrder[:0]
		d.inflightOrderHead = 0
	}

	for d.inflightActHead < len(d.inflightActOrder) {
		id := d.inflightActOrder[d.inflightActHead]
		act, ok := d.inflightAct[id]
		if !ok {
			d.inflightActOrder[d.inflightActHead] = ""
			d.inflightActHead++
			continue
		}
		if now.Sub(act.leasedAt) < defaultLeaseTimeout {
			break
		}
		delete(d.inflightAct, id)
		d.inflightActOrder[d.inflightActHead] = ""
		d.inflightActHead++
		d.pushActionLocked(act.req)
	}
	if d.inflightActHead > 512 && d.inflightActHead*2 >= len(d.inflightActOrder) {
		rem := copy(d.inflightActOrder, d.inflightActOrder[d.inflightActHead:])
		d.inflightActOrder = d.inflightActOrder[:rem]
		d.inflightActHead = 0
	} else if d.inflightActHead == len(d.inflightActOrder) {
		d.inflightActOrder = d.inflightActOrder[:0]
		d.inflightActHead = 0
	}
}

func (d *Daemon) clearNonPersistentAcksLocked(obj domain.ObjectType, hostName, svcDesc string, now time.Time) {
	for id, a := range d.acks {
		if a.Active && !a.Persistent && a.ObjectType == obj && a.HostName == hostName && a.ServiceDesc == svcDesc {
			a.Active = false
			d.emitBrokLocked(domain.BrokAcknowledgement, now, a)
			delete(d.acks, id)
		}
	}
}

func (d *Daemon) refreshDowntimesLocked(now time.Time) {
	// Fast-path O(1) exit when there are no downtimes or contact downtimes to reconcile.
	if len(d.downtimes) == 0 && len(d.contactDowntimes) == 0 && !d.hasActiveDowntime {
		return
	}
	var hostDepth map[string]int
	var svcDepth map[domain.ServiceKey]int
	anyActive := false
	pruneCutoff := now.Add(-1 * time.Hour)

	for id, dt := range d.downtimes {
		active := !dt.Cancelled && !now.Before(dt.StartTime) && now.Before(dt.EndTime)
		if active != dt.Active {
			dt.Active = active
			d.downtimes[id] = dt
			d.emitBrokLocked(domain.BrokDowntime, now, dt)
		}
		if active {
			anyActive = true
			if dt.ObjectType == domain.ObjectHost {
				if hostDepth == nil {
					hostDepth = make(map[string]int)
				}
				hostDepth[dt.HostName]++
			} else {
				if svcDepth == nil {
					svcDepth = make(map[domain.ServiceKey]int)
				}
				svcDepth[domain.ServiceKey{HostName: dt.HostName, Description: dt.ServiceDesc}]++
			}
		} else if dt.Cancelled || dt.EndTime.Before(pruneCutoff) {
			// Garbage-collect old expired/cancelled downtimes so state maps stay bounded forever.
			delete(d.downtimes, id)
		}
	}

	if anyActive || d.hasActiveDowntime {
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
	d.hasActiveDowntime = anyActive

	for id, cd := range d.contactDowntimes {
		active := !cd.Cancelled && !now.Before(cd.StartTime) && now.Before(cd.EndTime)
		if active != cd.Active {
			cd.Active = active
			d.contactDowntimes[id] = cd
			d.emitBrokLocked(domain.BrokContactDowntime, now, cd)
		}
		if !active && (cd.Cancelled || cd.EndTime.Before(pruneCutoff)) {
			delete(d.contactDowntimes, id)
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
		ContactDowntimes: make([]domain.ContactDowntime, 0, len(d.contactDowntimes)),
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
	for _, cd := range d.contactDowntimes {
		payload.ContactDowntimes = append(payload.ContactDowntimes, cd)
	}
	d.emitBrokLocked(domain.BrokInitialSync, now, payload)
}

// emitBrokLocked appends a brok into the fixed-capacity circular ring buffer in O(1)
// with zero slice reallocation or copy churn.
func (d *Daemon) emitBrokLocked(typ domain.BrokType, ts time.Time, payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		d.logger.Error("failed to marshal brok payload", "type", typ, "err", err)
		return
	}
	d.brokSeq++
	b := domain.Brok{
		Seq:       d.brokSeq,
		Type:      typ,
		Timestamp: ts,
		Source:    d.opts.Name,
		Payload:   raw,
	}
	ringCap := len(d.brokRing)
	if ringCap == 0 {
		ringCap = defaultMaxBroks
		d.brokRing = make([]domain.Brok, ringCap)
	}
	if d.brokCount < ringCap {
		idx := (d.brokHead + d.brokCount) % ringCap
		d.brokRing[idx] = b
		d.brokCount++
	} else {
		d.brokRing[d.brokHead] = b
		d.brokHead = (d.brokHead + 1) % ringCap
		d.brokBaseSeq = d.brokRing[d.brokHead].Seq - 1
	}
	d.stats.BroksEmitted++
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
