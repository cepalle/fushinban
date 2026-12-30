// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/outputcodec"
	"github.com/cepalle/shinken-go/internal/store"
)

const maxNotifyPayloadBytes = 7500

type hourlyKey struct {
	bucket      time.Time
	hostName    string
	serviceDesc string
	metric      string
}

type hourlyBucket struct {
	bucket      time.Time
	hostName    string
	serviceDesc string
	metric      string
	avgVal      float64
	minVal      float64
	maxVal      float64
	samples     int
	uom         string
	warn        *float64
	crit        *float64
}

type metricCatalogKey struct {
	hostName    string
	serviceDesc string
	metric      string
}

type fenceMark struct {
	epoch int64
	seq   int64
}

type brokIdempKey struct {
	source  string
	epoch   int64
	seq     int64
	itemIdx int
}

type perfIdempKey struct {
	timeUnixNano int64
	source       string
	epoch        int64
	seq          int64
	itemIdx      int
}

type eventSub struct {
	ch     chan []byte
	resync atomic.Bool
}

type alertLatestRecord struct {
	entry     store.OutboxEntry
	updatedAt time.Time
}

// Store is a thread-safe in-memory implementation of store.Store and all
// coordination, fencing, keyset pagination, canonical config, auth security,
// and outbox interfaces with full behavioral parity against postgres.Store.
//
// Locks are sharded by domain so RunRetentionMaintenance does not stall live
// state reads/writes. Whenever multiple locks are acquired together, they MUST
// follow the strict canonical order:
//
//	stateMu -> dictMu -> perfMu -> histMu -> outboxMu -> opsMu -> eventMu
type Store struct {
	// stateMu protects live host/service status, daemons, leases, cursors, and canonical config.
	stateMu          sync.RWMutex
	hosts            map[string]domain.HostStatus
	hostFences       map[string]fenceMark
	hostLongOutputs  map[string]storedLongOutput
	hostLongHashes   map[string]string
	hostOutputs      map[string]outputcodec.CompactText
	services         map[domain.ServiceKey]domain.ServiceStatus
	serviceFences    map[domain.ServiceKey]fenceMark
	svcLongOutputs   map[domain.ServiceKey]storedLongOutput
	svcLongHashes    map[domain.ServiceKey]string
	svcOutputs       map[domain.ServiceKey]outputcodec.CompactText
	daemons          map[string]domain.DaemonInfo
	leases           map[string]store.Lease
	brokCursors      map[string]store.BrokCursor
	canonicalConfigs map[string]store.CanonicalConfigFile
	canonicalEpochs  map[string]int64

	// dictMu protects outputDicts (always acquired after stateMu when both are needed).
	dictMu      sync.RWMutex
	outputDicts map[int32]outputcodec.Dictionary
	outputCodec *outputcodec.Codec
	trainCh     chan outputTrainJob
	trainCancel context.CancelFunc
	trainWG     sync.WaitGroup

	// perfMu protects perfdata time series, hourly rollups, metric catalog, and retention run metadata.
	perfMu          sync.RWMutex
	perfSeries      map[domain.ServiceKey]map[string][]domain.PerfdataPoint
	perfdataCount   int64
	perfIdemp       map[perfIdempKey]struct{}
	metricCatalog   map[metricCatalogKey]time.Time
	perfdataHourly  map[hourlyKey]hourlyBucket
	lastRunAt       *time.Time
	lastRollupHour  *time.Time
	prunedLastRun   int64
	rolledUpLastRun int64

	// histMu protects append-only state_history, notifications, and audit_log.
	histMu        sync.RWMutex
	history       []domain.StateHistoryEntry
	historyIdemp  map[brokIdempKey]time.Time
	notifications []store.NotificationLogEntry
	notifIdemp    map[brokIdempKey]time.Time
	audit         []domain.AuditEntry

	// outboxMu protects notification_outbox, alert_owners, and alert_latest_object_state.
	outboxMu         sync.RWMutex
	outbox           map[string]store.OutboxEntry
	outboxByIdemp    map[string]string
	outboxOrder      []string
	outboxDispatch   map[string]outboxDispatch
	alertOwners      map[string]domain.AlertOwner
	alertTerms       map[string]int64
	alertLatestState map[domain.ServiceKey]alertLatestRecord

	// opsMu protects operational tables (downtimes, acks, comments, discovery, revisions, snapshots) and auth/OIDC/SSE tickets.
	opsMu            sync.RWMutex
	downtimes        map[string]domain.Downtime
	contactDowntimes map[string]domain.ContactDowntime
	acks             map[string]domain.Acknowledgement
	comments         map[string]domain.Comment
	snapshots        []domain.ConfigSnapshot
	configRevisions  []domain.ConfigRevision
	users            map[string]store.User
	discoveryRuns    []domain.DiscoveryRun
	oidcStates       map[string]store.OIDCState
	sseTickets       map[string]store.SSETicket

	nextID atomic.Int64

	eventMu         sync.RWMutex
	eventSubs       map[uint64]*eventSub
	nextSubID       uint64
	droppedPublish  atomic.Int64
	droppedDispatch atomic.Int64
}

var (
	_ store.Store                     = (*Store)(nil)
	_ store.ArbiterStore              = (*Store)(nil)
	_ store.SchedulerStore            = (*Store)(nil)
	_ store.BrokerStore               = (*Store)(nil)
	_ store.APIStore                  = (*Store)(nil)
	_ store.BrokBatchStore            = (*Store)(nil)
	_ store.LeaseStore                = (*Store)(nil)
	_ store.BrokCursorStore           = (*Store)(nil)
	_ store.FencedStateStore          = (*Store)(nil)
	_ store.PaginatedStateStore       = (*Store)(nil)
	_ store.KeysetStateStore          = (*Store)(nil)
	_ store.CanonicalConfigStore      = (*Store)(nil)
	_ store.AuthSecurityStore         = (*Store)(nil)
	_ store.NotificationOutboxStore   = (*Store)(nil)
	_ store.FencingEpochStore         = (*Store)(nil)
	_ store.OutputDictionaryStore     = (*Store)(nil)
	_ store.OutputDictionaryMetaStore = (*Store)(nil)
	_ store.OutputCodecProvider       = (*Store)(nil)
	_ store.CompactRetentionStore     = (*Store)(nil)
)

func checkCtx(ctx context.Context) error {
	if ctx != nil {
		return ctx.Err()
	}
	return nil
}

// Options configures an in-memory Store.
type Options struct {
	DisableOutputCodec bool
}

func New() *Store {
	return NewWithOptions(Options{})
}

func NewWithOptions(opts Options) *Store {
	var codec *outputcodec.Codec
	var trainCtx context.Context
	var trainCancel context.CancelFunc
	var trainCh chan outputTrainJob
	if !opts.DisableOutputCodec {
		var err error
		codec, err = outputcodec.NewCodec(outputcodec.CodecOptions{})
		if err != nil {
			panic("memory.New: init outputcodec: " + err.Error())
		}
		trainCtx, trainCancel = context.WithCancel(context.Background())
		trainCh = make(chan outputTrainJob, outputTrainQueueCap)
	}
	s := &Store{
		hosts:            make(map[string]domain.HostStatus),
		hostFences:       make(map[string]fenceMark),
		hostLongOutputs:  make(map[string]storedLongOutput),
		hostLongHashes:   make(map[string]string),
		hostOutputs:      make(map[string]outputcodec.CompactText),
		services:         make(map[domain.ServiceKey]domain.ServiceStatus),
		serviceFences:    make(map[domain.ServiceKey]fenceMark),
		svcLongOutputs:   make(map[domain.ServiceKey]storedLongOutput),
		svcLongHashes:    make(map[domain.ServiceKey]string),
		svcOutputs:       make(map[domain.ServiceKey]outputcodec.CompactText),
		outputDicts:      make(map[int32]outputcodec.Dictionary),
		outputCodec:      codec,
		trainCh:          trainCh,
		trainCancel:      trainCancel,
		historyIdemp:     make(map[brokIdempKey]time.Time),
		perfSeries:       make(map[domain.ServiceKey]map[string][]domain.PerfdataPoint),
		perfIdemp:        make(map[perfIdempKey]struct{}),
		metricCatalog:    make(map[metricCatalogKey]time.Time),
		perfdataHourly:   make(map[hourlyKey]hourlyBucket),
		downtimes:        make(map[string]domain.Downtime),
		contactDowntimes: make(map[string]domain.ContactDowntime),
		acks:             make(map[string]domain.Acknowledgement),
		comments:         make(map[string]domain.Comment),
		notifIdemp:       make(map[brokIdempKey]time.Time),
		daemons:          make(map[string]domain.DaemonInfo),
		users:            make(map[string]store.User),
		leases:           make(map[string]store.Lease),
		brokCursors:      make(map[string]store.BrokCursor),
		canonicalConfigs: make(map[string]store.CanonicalConfigFile),
		canonicalEpochs:  make(map[string]int64),
		oidcStates:       make(map[string]store.OIDCState),
		sseTickets:       make(map[string]store.SSETicket),
		outbox:           make(map[string]store.OutboxEntry),
		outboxByIdemp:    make(map[string]string),
		outboxDispatch:   make(map[string]outboxDispatch),
		alertOwners:      make(map[string]domain.AlertOwner),
		alertTerms:       make(map[string]int64),
		alertLatestState: make(map[domain.ServiceKey]alertLatestRecord),
		eventSubs:        make(map[uint64]*eventSub),
	}
	if s.outputCodec != nil {
		s.outputCodec.SetLoader(s.GetOutputDictionary)
		s.trainWG.Add(1)
		go s.runOutputDictTrainer(trainCtx)
	}
	return s
}

func (s *Store) Ping(ctx context.Context) error { return checkCtx(ctx) }
func (s *Store) Close() {
	if s.trainCancel != nil {
		s.trainCancel()
	}
	s.trainWG.Wait()
	if s.outputCodec != nil {
		s.outputCodec.Close()
	}
}
func (s *Store) DroppedPublish() int64  { return s.droppedPublish.Load() }
func (s *Store) DroppedDispatch() int64 { return s.droppedDispatch.Load() }

func allowFencedUpdate(existing fenceMark, epoch, seq int64) bool {
	if epoch > existing.epoch {
		return true
	}
	if epoch < existing.epoch {
		return false
	}
	return seq >= existing.seq || (epoch == 0 && seq == 0 && existing.epoch == 0)
}

func nextFenceMark(existing fenceMark, epoch, seq int64) fenceMark {
	if epoch > existing.epoch {
		return fenceMark{epoch: epoch, seq: seq}
	}
	if seq > existing.seq {
		return fenceMark{epoch: epoch, seq: seq}
	}
	return fenceMark{epoch: epoch, seq: existing.seq}
}

func clampHistoryLimit(limit int) int {
	if limit <= 0 {
		return 100
	}
	if limit > 500 {
		return 500
	}
	return limit
}

func clampOutboxLimit(limit int) int {
	if limit <= 0 {
		return 100
	}
	if limit > 1000 {
		return 1000
	}
	return limit
}

// --- EventBus ---

func compactOversizedEnvelope(payload []byte) []byte {
	return store.CompactOversizedEnvelope(payload)
}

func syntheticResyncEnvelope(origin, reason string) []byte {
	return store.SyntheticResyncEnvelope(origin, reason)
}

func (s *Store) PublishEvent(ctx context.Context, payload []byte) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if len(payload) == 0 {
		return nil
	}
	outPayload := payload
	if len(payload) > maxNotifyPayloadBytes {
		s.droppedPublish.Add(1)
		outPayload = compactOversizedEnvelope(payload)
	}
	s.eventMu.RLock()
	for _, sub := range s.eventSubs {
		cp := append([]byte(nil), outPayload...)
		select {
		case sub.ch <- cp:
		default:
			s.droppedDispatch.Add(1)
			sub.resync.Store(true)
		}
	}
	s.eventMu.RUnlock()
	return nil
}

func (s *Store) SubscribeEvents(ctx context.Context, handler func(payload []byte)) error {
	sub := &eventSub{ch: make(chan []byte, 64)}
	s.eventMu.Lock()
	s.nextSubID++
	id := s.nextSubID
	if s.eventSubs == nil {
		s.eventSubs = make(map[uint64]*eventSub)
	}
	s.eventSubs[id] = sub
	s.eventMu.Unlock()

	defer func() {
		s.eventMu.Lock()
		delete(s.eventSubs, id)
		s.eventMu.Unlock()
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		case payload := <-sub.ch:
			if handler != nil {
				handler(payload)
				if sub.resync.Swap(false) {
					handler(syntheticResyncEnvelope("local_reconnect", "dispatch_overflow"))
				}
			}
		}
	}
}

func cloneFloatPtr(v *float64) *float64 {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func clonePerfdataPoint(p domain.PerfdataPoint) domain.PerfdataPoint {
	p.Warn = cloneFloatPtr(p.Warn)
	p.Crit = cloneFloatPtr(p.Crit)
	p.Min = cloneFloatPtr(p.Min)
	p.Max = cloneFloatPtr(p.Max)
	return p
}

func contains(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}
