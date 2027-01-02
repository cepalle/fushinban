// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"maps"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/outputcodec"
	"github.com/cepalle/fushinban/internal/store"
)

const (
	maxNotifyPayloadBytes = 7500
	minShrinkMapPeak      = 128

	// Default memory-mode row/series caps (used when Options field == 0; < 0 means unlimited).
	DefaultMaxPerfdataPoints   = 500_000
	DefaultMaxHourlyBuckets    = 250_000
	DefaultMaxHistoryRows      = 50_000
	DefaultMaxNotificationRows = 50_000
	DefaultMaxAuditRows        = 50_000
	DefaultMaxOutboxRows       = 20_000
	DefaultMaxSnapshots        = 32
	DefaultMaxConfigRevisions  = 200
	DefaultMaxDiscoveryRuns    = 50

	// memoryLimitBaselineBytes is the memory the default caps are for.
	memoryLimitBaselineBytes int64 = 1 << 30

	minScaledPerfdataPoints   = 5_000
	minScaledHourlyBuckets    = 2_500
	minScaledHistoryRows      = 1_000
	minScaledNotificationRows = 1_000
	minScaledAuditRows        = 1_000
	minScaledOutboxRows       = 500
	minScaledSnapshots        = 4
	minScaledConfigRevisions  = 10
	minScaledDiscoveryRuns    = 5
)

const (
	perfHasWarn uint8 = 1 << iota
	perfHasCrit
	perfHasMin
	perfHasMax
)

// storedPerfPoint is a pointer-free value representation of a perfdata sample stored in s.perfSeries,
// avoiding 4 *float64 heap allocations and redundant key strings per point.
type storedPerfPoint struct {
	timeUnixNano int64
	value        float64
	warn         float64
	crit         float64
	minVal       float64
	maxVal       float64
	uom          string
	flags        uint8
}

func toStoredPerfPoint(p domain.PerfdataPoint) storedPerfPoint {
	sp := storedPerfPoint{
		timeUnixNano: p.Time.UTC().UnixNano(),
		value:        p.Value,
		uom:          p.UOM,
	}
	if p.Warn != nil {
		sp.warn = *p.Warn
		sp.flags |= perfHasWarn
	}
	if p.Crit != nil {
		sp.crit = *p.Crit
		sp.flags |= perfHasCrit
	}
	if p.Min != nil {
		sp.minVal = *p.Min
		sp.flags |= perfHasMin
	}
	if p.Max != nil {
		sp.maxVal = *p.Max
		sp.flags |= perfHasMax
	}
	return sp
}

func (sp storedPerfPoint) toDomain(hostName, serviceDesc, metric string) domain.PerfdataPoint {
	p := domain.PerfdataPoint{
		Time:        time.Unix(0, sp.timeUnixNano).UTC(),
		HostName:    hostName,
		ServiceDesc: serviceDesc,
		Metric:      metric,
		Value:       sp.value,
		UOM:         sp.uom,
	}
	if sp.flags&perfHasWarn != 0 {
		v := sp.warn
		p.Warn = &v
	}
	if sp.flags&perfHasCrit != 0 {
		v := sp.crit
		p.Crit = &v
	}
	if sp.flags&perfHasMin != 0 {
		v := sp.minVal
		p.Min = &v
	}
	if sp.flags&perfHasMax != 0 {
		v := sp.maxVal
		p.Max = &v
	}
	return p
}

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
	warn        float64
	crit        float64
	flags       uint8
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
	opts Options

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
	dictMu          sync.RWMutex
	outputDicts     map[int32]outputcodec.Dictionary
	peakOutputDicts int
	outputCodec     *outputcodec.Codec
	trainCh         chan outputTrainJob
	trainCancel     context.CancelFunc
	trainWG         sync.WaitGroup

	// perfMu protects perfdata time series, hourly rollups, metric catalog, and retention run metadata.
	perfMu              sync.RWMutex
	perfSeries          map[domain.ServiceKey]map[string][]storedPerfPoint
	perfdataCount       int64
	perfIdemp           map[perfIdempKey]struct{}
	metricCatalog       map[domain.ServiceKey]map[string]time.Time
	perfdataHourly      map[domain.ServiceKey]map[string]map[time.Time]hourlyBucket
	perfdataHourlyCount int64
	peakPerfSeries      int
	peakPerfIdemp       int
	peakMetricCatalog   int
	peakPerfdataHourly  int
	lastRunAt           *time.Time
	lastRollupHour      *time.Time
	prunedLastRun       int64
	rolledUpLastRun     int64

	// histMu protects append-only state_history, notifications, and audit_log.
	histMu           sync.RWMutex
	history          []domain.StateHistoryEntry
	historyIdemp     map[brokIdempKey]time.Time
	notifications    []store.NotificationLogEntry
	notifIdemp       map[brokIdempKey]time.Time
	audit            []domain.AuditEntry
	peakHistoryIdemp int
	peakNotifIdemp   int

	// outboxMu protects notification_outbox, alert_owners, and alert_latest_object_state.
	outboxMu             sync.RWMutex
	outbox               map[string]store.OutboxEntry
	outboxByIdemp        map[string]string
	outboxOrder          []string
	outboxDispatch       map[string]outboxDispatch
	alertOwners          map[string]domain.AlertOwner
	alertTerms           map[string]int64
	alertLatestState     map[domain.ServiceKey]alertLatestRecord
	peakOutbox           int
	peakOutboxByIdemp    int
	peakOutboxDispatch   int
	peakAlertLatestState int

	// opsMu protects operational tables (downtimes, acks, comments, discovery, revisions, snapshots) and auth/OIDC/SSE tickets.
	opsMu                sync.RWMutex
	downtimes            map[string]domain.Downtime
	contactDowntimes     map[string]domain.ContactDowntime
	recurringDowntimes   map[string]domain.RecurringDowntime
	overrides            map[domain.OverrideKey]domain.RuntimeOverride
	acks                 map[string]domain.Acknowledgement
	comments             map[string]domain.Comment
	snapshots            []domain.ConfigSnapshot
	configRevisions      []domain.ConfigRevision
	users                map[string]store.User
	savedViews           map[string]store.SavedView
	slaRollups           map[slaRollupKey]store.SLADailyRollup
	configDrafts         map[string]store.ConfigDraft
	collectorRuns        []store.CollectorRun
	discoveryRuns        []domain.DiscoveryRun
	oidcStates           map[string]store.OIDCState
	sseTickets           map[string]store.SSETicket
	peakDowntimes        int
	peakContactDowntimes int
	peakOverrides        int
	peakAcks             int
	peakComments         int
	peakOIDCStates       int
	peakSSETickets       int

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
	_ store.SavedViewStore            = (*Store)(nil)
	_ store.RecurringDowntimeStore    = (*Store)(nil)
	_ store.UserDelegationStore       = (*Store)(nil)
	_ store.CanonicalConfigBatchStore = (*Store)(nil)
	_ store.ScheduleQueueStatsStore   = (*Store)(nil)
	_ store.AuditEntryWriter          = (*Store)(nil)
	_ store.UserTokenVersionSetter    = (*Store)(nil)
	_ store.LeaseLister               = (*Store)(nil)
	_ store.FencingEpochAdvancer      = (*Store)(nil)
	_ store.RawPerfdataReader         = (*Store)(nil)
	_ store.HourlyPerfdataCopier      = (*Store)(nil)
)

func checkCtx(ctx context.Context) error {
	if ctx != nil {
		return ctx.Err()
	}
	return nil
}

// Options configures an in-memory Store.
// Cap fields use generous defaults when == 0; values < 0 disable the cap (unlimited).
type Options struct {
	DisableOutputCodec bool
	// OutputCodec is shared with the caller, who closes it. By default the store has its own.
	OutputCodec *outputcodec.Codec
	// Sink makes the store the mirror of a database: see Sink.
	Sink                Sink
	MaxPerfdataPoints   int
	MaxHourlyBuckets    int
	MaxHistoryRows      int
	MaxNotificationRows int
	MaxAuditRows        int
	MaxOutboxRows       int
	MaxSnapshots        int
	MaxConfigRevisions  int
	MaxDiscoveryRuns    int
}

func resolveCap(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

func (o Options) withDefaults() Options {
	o.MaxPerfdataPoints = resolveCap(o.MaxPerfdataPoints, DefaultMaxPerfdataPoints)
	o.MaxHourlyBuckets = resolveCap(o.MaxHourlyBuckets, DefaultMaxHourlyBuckets)
	o.MaxHistoryRows = resolveCap(o.MaxHistoryRows, DefaultMaxHistoryRows)
	o.MaxNotificationRows = resolveCap(o.MaxNotificationRows, DefaultMaxNotificationRows)
	o.MaxAuditRows = resolveCap(o.MaxAuditRows, DefaultMaxAuditRows)
	o.MaxOutboxRows = resolveCap(o.MaxOutboxRows, DefaultMaxOutboxRows)
	o.MaxSnapshots = resolveCap(o.MaxSnapshots, DefaultMaxSnapshots)
	o.MaxConfigRevisions = resolveCap(o.MaxConfigRevisions, DefaultMaxConfigRevisions)
	o.MaxDiscoveryRuns = resolveCap(o.MaxDiscoveryRuns, DefaultMaxDiscoveryRuns)
	return o
}

// WithDefaultsForMemoryLimit resolves unset (== 0) cap fields in proportion to the memory the process
// may use, the defaults being for 1 GiB. How many old configurations and scans are kept does not grow
// above. Caps set to a value, or to unlimited, are kept. It also tells whether any cap was scaled.
func (o Options) WithDefaultsForMemoryLimit(limitBytes int64) (Options, bool) {
	if limitBytes <= 0 || limitBytes == math.MaxInt64 {
		return o.withDefaults(), false
	}
	scale := float64(limitBytes) / float64(memoryLimitBaselineBytes)
	anyScaled := false
	for _, c := range []struct {
		field      *int
		def, floor int
		grows      bool
	}{
		{&o.MaxPerfdataPoints, DefaultMaxPerfdataPoints, minScaledPerfdataPoints, true},
		{&o.MaxHourlyBuckets, DefaultMaxHourlyBuckets, minScaledHourlyBuckets, true},
		{&o.MaxHistoryRows, DefaultMaxHistoryRows, minScaledHistoryRows, true},
		{&o.MaxNotificationRows, DefaultMaxNotificationRows, minScaledNotificationRows, true},
		{&o.MaxAuditRows, DefaultMaxAuditRows, minScaledAuditRows, true},
		{&o.MaxOutboxRows, DefaultMaxOutboxRows, minScaledOutboxRows, true},
		{&o.MaxSnapshots, DefaultMaxSnapshots, minScaledSnapshots, false},
		{&o.MaxConfigRevisions, DefaultMaxConfigRevisions, minScaledConfigRevisions, false},
		{&o.MaxDiscoveryRuns, DefaultMaxDiscoveryRuns, minScaledDiscoveryRuns, false},
	} {
		if *c.field != 0 {
			continue
		}
		*c.field = max(int(math.Round(float64(c.def)*scale)), c.floor)
		if !c.grows {
			*c.field = min(*c.field, c.def)
		}
		anyScaled = anyScaled || *c.field != c.def
	}
	return o, anyScaled
}

// Options returns the effective resolved options of the in-memory store.
func (s *Store) Options() Options {
	return s.opts
}

func New() *Store {
	return NewWithOptions(Options{})
}

func NewWithOptions(opts Options) *Store {
	opts = opts.withDefaults()
	var codec *outputcodec.Codec
	var trainCtx context.Context
	var trainCancel context.CancelFunc
	var trainCh chan outputTrainJob
	if !opts.DisableOutputCodec {
		if codec = opts.OutputCodec; codec == nil {
			var err error
			codec, err = outputcodec.NewCodec(outputcodec.CodecOptions{})
			if err != nil {
				panic("memory.New: init outputcodec: " + err.Error())
			}
		}
		trainCtx, trainCancel = context.WithCancel(context.Background())
		trainCh = make(chan outputTrainJob, outputTrainQueueCap)
	}
	s := &Store{
		opts:               opts,
		hosts:              make(map[string]domain.HostStatus),
		hostFences:         make(map[string]fenceMark),
		hostLongOutputs:    make(map[string]storedLongOutput),
		hostLongHashes:     make(map[string]string),
		hostOutputs:        make(map[string]outputcodec.CompactText),
		services:           make(map[domain.ServiceKey]domain.ServiceStatus),
		serviceFences:      make(map[domain.ServiceKey]fenceMark),
		svcLongOutputs:     make(map[domain.ServiceKey]storedLongOutput),
		svcLongHashes:      make(map[domain.ServiceKey]string),
		svcOutputs:         make(map[domain.ServiceKey]outputcodec.CompactText),
		outputDicts:        make(map[int32]outputcodec.Dictionary),
		outputCodec:        codec,
		trainCh:            trainCh,
		trainCancel:        trainCancel,
		historyIdemp:       make(map[brokIdempKey]time.Time),
		perfSeries:         make(map[domain.ServiceKey]map[string][]storedPerfPoint),
		perfIdemp:          make(map[perfIdempKey]struct{}),
		metricCatalog:      make(map[domain.ServiceKey]map[string]time.Time),
		perfdataHourly:     make(map[domain.ServiceKey]map[string]map[time.Time]hourlyBucket),
		downtimes:          make(map[string]domain.Downtime),
		contactDowntimes:   make(map[string]domain.ContactDowntime),
		recurringDowntimes: make(map[string]domain.RecurringDowntime),
		overrides:          make(map[domain.OverrideKey]domain.RuntimeOverride),
		acks:               make(map[string]domain.Acknowledgement),
		comments:           make(map[string]domain.Comment),
		notifIdemp:         make(map[brokIdempKey]time.Time),
		daemons:            make(map[string]domain.DaemonInfo),
		users:              make(map[string]store.User),
		savedViews:         make(map[string]store.SavedView),
		slaRollups:         make(map[slaRollupKey]store.SLADailyRollup),
		configDrafts:       make(map[string]store.ConfigDraft),
		leases:             make(map[string]store.Lease),
		brokCursors:        make(map[string]store.BrokCursor),
		canonicalConfigs:   make(map[string]store.CanonicalConfigFile),
		canonicalEpochs:    make(map[string]int64),
		oidcStates:         make(map[string]store.OIDCState),
		sseTickets:         make(map[string]store.SSETicket),
		outbox:             make(map[string]store.OutboxEntry),
		outboxByIdemp:      make(map[string]string),
		outboxDispatch:     make(map[string]outboxDispatch),
		alertOwners:        make(map[string]domain.AlertOwner),
		alertTerms:         make(map[string]int64),
		alertLatestState:   make(map[domain.ServiceKey]alertLatestRecord),
		eventSubs:          make(map[uint64]*eventSub),
	}
	if s.outputCodec != nil {
		if opts.OutputCodec == nil {
			s.outputCodec.SetLoader(s.GetOutputDictionary)
		}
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
	if s.outputCodec != nil && s.opts.OutputCodec == nil {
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

func observeMapPeak(cur int, peak *int) {
	if cur > *peak {
		*peak = cur
	}
}

// shrinkMapIfSparse tracks the peak size of m in *peak and reallocates m when its
// current size has dropped below 1/4 of a non-trivial peak, freeing Go map buckets.
func shrinkMapIfSparse[K comparable, V any](m map[K]V, peak *int) map[K]V {
	if n := len(m); n > *peak {
		*peak = n
	}
	if *peak < minShrinkMapPeak || len(m)*4 >= *peak {
		return m
	}
	shrunk := make(map[K]V, len(m))
	maps.Copy(shrunk, m)
	*peak = len(shrunk)
	return shrunk
}

func copySlice[T any](src []T) []T {
	if len(src) == 0 {
		return nil
	}
	out := make([]T, len(src))
	copy(out, src)
	return out
}

// trimOldestSlice enforces maxRows on an append-only slice, dropping oldest entries from
// the front and shrinking oversized backing arrays. For large caps (>= 1000), drops a 5%
// slack batch to keep appends O(1) amortized.
func trimOldestSlice[T any](src []T, maxRows int) []T {
	if maxRows <= 0 || len(src) <= maxRows {
		return src
	}
	target := maxRows
	if maxRows >= 1000 {
		target = maxRows - maxRows/20
	}
	drop := len(src) - target
	kept := len(src) - drop
	if cap(src) > maxRows*2 {
		shrunk := make([]T, kept, maxRows)
		copy(shrunk, src[drop:])
		clear(src)
		return shrunk
	}
	copy(src, src[drop:])
	clear(src[kept:])
	return src[:kept]
}
