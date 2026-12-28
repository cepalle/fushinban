// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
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

// Store is a thread-safe in-memory implementation of store.Store and all
// coordination, fencing, keyset pagination, canonical config, auth security,
// and outbox interfaces with full behavioral parity against postgres.Store.
type Store struct {
	mu               sync.RWMutex
	hosts            map[string]domain.HostStatus
	hostFences       map[string]fenceMark
	services         map[domain.ServiceKey]domain.ServiceStatus
	serviceFences    map[domain.ServiceKey]fenceMark
	history          []domain.StateHistoryEntry
	historyIdemp     map[brokIdempKey]struct{}
	perfdata         []domain.PerfdataPoint
	perfIdemp        map[perfIdempKey]struct{}
	metricCatalog    map[metricCatalogKey]time.Time
	perfdataHourly   map[hourlyKey]hourlyBucket
	downtimes        map[string]domain.Downtime
	contactDowntimes map[string]domain.ContactDowntime
	acks             map[string]domain.Acknowledgement
	comments         map[string]domain.Comment
	notifications    []store.NotificationLogEntry
	notifIdemp       map[brokIdempKey]struct{}
	audit            []domain.AuditEntry
	daemons          map[string]domain.DaemonInfo
	snapshots        []domain.ConfigSnapshot
	configRevisions  []domain.ConfigRevision
	users            map[string]store.User
	discoveryRuns    []domain.DiscoveryRun
	leases           map[string]store.Lease
	brokCursors      map[string]store.BrokCursor
	canonicalConfigs map[string]store.CanonicalConfigFile
	oidcStates       map[string]store.OIDCState
	sseTickets       map[string]store.SSETicket
	outbox           map[string]store.OutboxEntry
	outboxByIdemp    map[string]string
	nextID           int64

	lastRunAt       *time.Time
	lastRollupHour  *time.Time
	prunedLastRun   int64
	rolledUpLastRun int64

	eventMu         sync.RWMutex
	eventSubs       map[uint64]chan []byte
	nextSubID       uint64
	droppedPublish  atomic.Int64
	droppedDispatch atomic.Int64
}

var (
	_ store.Store                   = (*Store)(nil)
	_ store.BrokBatchStore          = (*Store)(nil)
	_ store.LeaseStore              = (*Store)(nil)
	_ store.BrokCursorStore         = (*Store)(nil)
	_ store.FencedStateStore        = (*Store)(nil)
	_ store.PaginatedStateStore     = (*Store)(nil)
	_ store.KeysetStateStore        = (*Store)(nil)
	_ store.CanonicalConfigStore    = (*Store)(nil)
	_ store.AuthSecurityStore       = (*Store)(nil)
	_ store.NotificationOutboxStore = (*Store)(nil)
)

func New() *Store {
	return &Store{
		hosts:            make(map[string]domain.HostStatus),
		hostFences:       make(map[string]fenceMark),
		services:         make(map[domain.ServiceKey]domain.ServiceStatus),
		serviceFences:    make(map[domain.ServiceKey]fenceMark),
		historyIdemp:     make(map[brokIdempKey]struct{}),
		perfIdemp:        make(map[perfIdempKey]struct{}),
		metricCatalog:    make(map[metricCatalogKey]time.Time),
		perfdataHourly:   make(map[hourlyKey]hourlyBucket),
		downtimes:        make(map[string]domain.Downtime),
		contactDowntimes: make(map[string]domain.ContactDowntime),
		acks:             make(map[string]domain.Acknowledgement),
		comments:         make(map[string]domain.Comment),
		notifIdemp:       make(map[brokIdempKey]struct{}),
		daemons:          make(map[string]domain.DaemonInfo),
		users:            make(map[string]store.User),
		leases:           make(map[string]store.Lease),
		brokCursors:      make(map[string]store.BrokCursor),
		canonicalConfigs: make(map[string]store.CanonicalConfigFile),
		oidcStates:       make(map[string]store.OIDCState),
		sseTickets:       make(map[string]store.SSETicket),
		outbox:           make(map[string]store.OutboxEntry),
		outboxByIdemp:    make(map[string]string),
		eventSubs:        make(map[uint64]chan []byte),
	}
}

func (s *Store) Ping(context.Context) error { return nil }
func (s *Store) Close()                     {}
func (s *Store) DroppedPublish() int64      { return s.droppedPublish.Load() }
func (s *Store) DroppedDispatch() int64     { return s.droppedDispatch.Load() }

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

// --- EventBus ---

func compactOversizedEnvelope(payload []byte) []byte {
	var meta struct {
		Type   string `json:"type"`
		Source string `json:"source"`
	}
	if err := json.Unmarshal(payload, &meta); err != nil {
		meta.Type = ""
		meta.Source = ""
	}
	if len(meta.Source) > 128 {
		meta.Source = meta.Source[:128]
	}
	if len(meta.Type) > 64 {
		meta.Type = meta.Type[:64]
	}
	env := struct {
		Type         string `json:"type"`
		Source       string `json:"source"`
		OriginalType string `json:"original_type,omitempty"`
		Truncated    bool   `json:"truncated"`
	}{
		Type:         "resync_object",
		Source:       meta.Source,
		OriginalType: meta.Type,
		Truncated:    true,
	}
	b, err := json.Marshal(env)
	if err != nil {
		return []byte(`{"type":"resync_object","truncated":true}`)
	}
	return b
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
	for _, ch := range s.eventSubs {
		cp := append([]byte(nil), outPayload...)
		select {
		case ch <- cp:
		default:
			s.droppedDispatch.Add(1)
		}
	}
	s.eventMu.RUnlock()
	return nil
}

func (s *Store) SubscribeEvents(ctx context.Context, handler func(payload []byte)) error {
	ch := make(chan []byte, 64)
	s.eventMu.Lock()
	s.nextSubID++
	id := s.nextSubID
	if s.eventSubs == nil {
		s.eventSubs = make(map[uint64]chan []byte)
	}
	s.eventSubs[id] = ch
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
		case payload := <-ch:
			if handler != nil {
				handler(payload)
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

func contains(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}
