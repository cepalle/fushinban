// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/outputcodec"
	"github.com/cepalle/fushinban/internal/store"
)

// Kind is a family of records that a mirror Store holds.
type Kind string

// The records of the live state, and what operators left on it.
const (
	KindHost            Kind = "host"
	KindService         Kind = "service"
	KindDowntime        Kind = "downtime"
	KindContactDowntime Kind = "contact_downtime"
	KindOverride        Kind = "override"
	KindAcknowledgement Kind = "acknowledgement"
	KindComment         Kind = "comment"
	KindUser            Kind = "user"
	KindDictionary      Kind = "dictionary"
)

// Origin identifies the message that brought a record, so that receiving it again changes nothing.
// It is empty when the record did not come from a Scheduler.
type Origin struct {
	Source string
	Epoch  int64
	Seq    int64
}

// Sink turns a Store into the mirror of a database: the Store keeps applying the rules and serving
// the live state, but tells the sink what changed, and hands over what it no longer keeps, the
// histories and the measurements. The sink is called while the Store is locked: it must not call back.
type Sink interface {
	// Changed names a record that was written or deleted. ExportRecord gives its new content.
	Changed(kind Kind, key string)
	StateChange(entry domain.StateHistoryEntry, origin Origin)
	Notification(entry store.NotificationLogEntry, origin Origin)
	Perfdata(points []domain.PerfdataPoint, origin Origin)
	Daemon(d domain.DaemonInfo)
	Snapshot(snap domain.ConfigSnapshot)
	// SaveDictionary stores a dictionary trained by the Store. It is called without any lock.
	SaveDictionary(ctx context.Context, dict outputcodec.Dictionary) error
}

func (s *Store) changed(kind Kind, key string) {
	if s.opts.Sink != nil {
		s.opts.Sink.Changed(kind, key)
	}
}

func (k *brokIdempKey) origin() Origin {
	if k == nil {
		return Origin{}
	}
	return Origin{Source: k.source, Epoch: k.epoch, Seq: k.seq}
}

const recordKeySeparator = "\x00"

func serviceRecordKey(k domain.ServiceKey) string {
	return k.HostName + recordKeySeparator + k.Description
}

func parseServiceRecordKey(key string) domain.ServiceKey {
	host, desc, _ := strings.Cut(key, recordKeySeparator)
	return domain.ServiceKey{HostName: host, Description: desc}
}

func overrideRecordKey(k domain.OverrideKey) string {
	return strings.Join([]string{string(k.Scope), k.HostName, k.ServiceDesc, k.ContactName, string(k.Attribute)}, recordKeySeparator)
}

func parseOverrideRecordKey(key string) (domain.OverrideKey, error) {
	parts := strings.Split(key, recordKeySeparator)
	if len(parts) != 5 {
		return domain.OverrideKey{}, fmt.Errorf("invalid override key %q", key)
	}
	return domain.OverrideKey{
		Scope:       domain.CommandScope(parts[0]),
		HostName:    parts[1],
		ServiceDesc: parts[2],
		ContactName: parts[3],
		Attribute:   domain.Attribute(parts[4]),
	}, nil
}

// DictionaryKey returns the key of the record of a dictionary.
func DictionaryKey(id int32) string { return strconv.FormatInt(int64(id), 10) }

// statusRecord is a host or a service with what the store knows about it besides its status.
type statusRecord struct {
	Host       *domain.HostStatus    `json:"h,omitempty"`
	Service    *domain.ServiceStatus `json:"s,omitempty"`
	Epoch      int64                 `json:"e,omitempty"`
	Seq        int64                 `json:"q,omitempty"`
	LongSHA256 string                `json:"l,omitempty"`
	DictID     int32                 `json:"d,omitempty"`
	LongBlob   []byte                `json:"b,omitempty"`
}

type userRecord struct {
	store.User
	PasswordHash string `json:"password_hash"`
	TokenVersion int64  `json:"token_version"`
}

type dictRecord struct {
	ID            int32     `json:"id"`
	FamilyKey     string    `json:"family_key"`
	Kind          string    `json:"kind"`
	Bytes         []byte    `json:"bytes"`
	ContentSHA256 string    `json:"content_sha256"`
	SampleCount   int       `json:"sample_count"`
	CreatedAt     time.Time `json:"created_at"`
	LastUsedAt    time.Time `json:"last_used_at"`
}

func exportFrom[K comparable, V any](m map[K]V, key K) ([]byte, bool, error) {
	v, ok := m[key]
	if !ok {
		return nil, false, nil
	}
	raw, err := json.Marshal(v)
	return raw, true, err
}

// ExportRecord returns the content of a record. The second result is false once it is deleted.
func (s *Store) ExportRecord(kind Kind, key string) (raw []byte, exists bool, err error) {
	switch kind {
	case KindHost, KindService, KindDictionary:
		s.stateMu.RLock()
		defer s.stateMu.RUnlock()
	default:
		s.opsMu.RLock()
		defer s.opsMu.RUnlock()
	}
	switch kind {
	case KindHost:
		h, ok := s.hosts[key]
		if !ok {
			return nil, false, nil
		}
		status := h
		status.Output = s.materializeHostOutputLocked(key, h.Output)
		return exportStatus(statusRecord{Host: &status}, s.hostFences[key], s.hostLongOutputs[key], s.hostLongHashes[key], &status.LongOutput)
	case KindService:
		k := parseServiceRecordKey(key)
		svc, ok := s.services[k]
		if !ok {
			return nil, false, nil
		}
		status := svc
		status.Output = s.materializeServiceOutputLocked(k, svc.Output)
		return exportStatus(statusRecord{Service: &status}, s.serviceFences[k], s.svcLongOutputs[k], s.svcLongHashes[k], &status.LongOutput)
	case KindDowntime:
		return exportFrom(s.downtimes, key)
	case KindContactDowntime:
		return exportFrom(s.contactDowntimes, key)
	case KindAcknowledgement:
		return exportFrom(s.acks, key)
	case KindComment:
		return exportFrom(s.comments, key)
	case KindOverride:
		k, err := parseOverrideRecordKey(key)
		if err != nil {
			return nil, false, err
		}
		return exportFrom(s.overrides, k)
	case KindUser:
		u, ok := s.users[key]
		if !ok {
			return nil, false, nil
		}
		raw, err := json.Marshal(userRecord{User: u, PasswordHash: u.PasswordHash, TokenVersion: u.TokenVersion})
		return raw, true, err
	case KindDictionary:
		id, err := strconv.ParseInt(key, 10, 32)
		if err != nil {
			return nil, false, err
		}
		s.dictMu.RLock()
		defer s.dictMu.RUnlock()
		d, ok := s.outputDicts[int32(id)]
		if !ok {
			return nil, false, nil
		}
		raw, err := ExportDictionary(d)
		return raw, true, err
	default:
		return nil, false, fmt.Errorf("unknown record kind %q", kind)
	}
}

func exportStatus(rec statusRecord, fence fenceMark, long storedLongOutput, sha string, plain *string) ([]byte, bool, error) {
	rec.Epoch, rec.Seq, rec.LongSHA256 = fence.epoch, fence.seq, sha
	if len(long.blob) > 0 {
		rec.DictID, rec.LongBlob = long.dictID, long.blob
	} else if long.compact.IsCompacted() {
		*plain = long.compact.String()
	}
	raw, err := json.Marshal(rec)
	return raw, true, err
}

// ExportDictionary returns the content of the record of a dictionary.
func ExportDictionary(d outputcodec.Dictionary) ([]byte, error) {
	return json.Marshal(dictRecord{
		ID: d.ID, FamilyKey: d.FamilyKey, Kind: d.Kind, Bytes: d.Bytes, ContentSHA256: d.ContentSHA256,
		SampleCount: d.SampleCount, CreatedAt: d.CreatedAt, LastUsedAt: d.LastUsedAt,
	})
}

// ImportDictionary reads the record of a dictionary.
func ImportDictionary(raw []byte) (outputcodec.Dictionary, error) {
	var r dictRecord
	err := json.Unmarshal(raw, &r)
	return outputcodec.Dictionary{
		ID: r.ID, FamilyKey: r.FamilyKey, Kind: r.Kind, Bytes: r.Bytes, ContentSHA256: r.ContentSHA256,
		SampleCount: r.SampleCount, CreatedAt: r.CreatedAt, LastUsedAt: r.LastUsedAt,
	}, err
}

func importInto[K comparable, V any](m map[K]V, key K, raw []byte) error {
	if raw == nil {
		delete(m, key)
		return nil
	}
	var v V
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	m[key] = v
	return nil
}

// ImportRecord replaces a record by what the database holds, or deletes it when raw is nil. The sink
// is not told: the record comes from it.
func (s *Store) ImportRecord(kind Kind, key string, raw []byte) error {
	switch kind {
	case KindHost, KindService:
		return s.importStatus(kind, key, raw)
	case KindDictionary:
		return s.importDictionary(key, raw)
	default:
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	switch kind {
	case KindDowntime:
		return importInto(s.downtimes, key, raw)
	case KindContactDowntime:
		return importInto(s.contactDowntimes, key, raw)
	case KindAcknowledgement:
		return importInto(s.acks, key, raw)
	case KindComment:
		return importInto(s.comments, key, raw)
	case KindOverride:
		k, err := parseOverrideRecordKey(key)
		if err != nil {
			return err
		}
		return importInto(s.overrides, k, raw)
	case KindUser:
		if raw == nil {
			delete(s.users, key)
			return nil
		}
		var r userRecord
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		u := r.User
		u.PasswordHash, u.TokenVersion = r.PasswordHash, r.TokenVersion
		s.users[key] = u
		s.ReserveIDs(u.ID)
		return nil
	default:
		return fmt.Errorf("unknown record kind %q", kind)
	}
}

func (s *Store) importDictionary(key string, raw []byte) error {
	id, err := strconv.ParseInt(key, 10, 32)
	if err != nil {
		return err
	}
	if raw == nil {
		s.dictMu.Lock()
		delete(s.outputDicts, int32(id))
		s.dictMu.Unlock()
		if s.outputCodec != nil {
			s.outputCodec.EvictDictionary(int32(id))
		}
		return nil
	}
	d, err := ImportDictionary(raw)
	if err != nil {
		return err
	}
	s.dictMu.Lock()
	s.outputDicts[d.ID] = d
	s.dictMu.Unlock()
	return nil
}

func (s *Store) importStatus(kind Kind, key string, raw []byte) error {
	var rec statusRecord
	if raw != nil {
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		if (kind == KindHost) != (rec.Host != nil) || (kind == KindService) != (rec.Service != nil) {
			return fmt.Errorf("the record of %s %q holds something else", kind, key)
		}
	}
	fence := fenceMark{epoch: rec.Epoch, seq: rec.Seq}
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if kind == KindHost {
		if raw == nil {
			delete(s.hosts, key)
			importOutputs(key, key, nil, nil, rec, s.hostOutputs, s.hostLongOutputs, s.hostLongHashes)
			delete(s.hostFences, key)
			return nil
		}
		importOutputs(key, key, &rec.Host.Output, &rec.Host.LongOutput, rec, s.hostOutputs, s.hostLongOutputs, s.hostLongHashes)
		s.hosts[key], s.hostFences[key] = *rec.Host, fence
		return nil
	}
	k := parseServiceRecordKey(key)
	if raw == nil {
		delete(s.services, k)
		importOutputs(k, k.HostName, nil, nil, rec, s.svcOutputs, s.svcLongOutputs, s.svcLongHashes)
		delete(s.serviceFences, k)
		return nil
	}
	importOutputs(k, k.HostName, &rec.Service.Output, &rec.Service.LongOutput, rec, s.svcOutputs, s.svcLongOutputs, s.svcLongHashes)
	s.services[k], s.serviceFences[k] = *rec.Service, fence
	return nil
}

// importOutputs puts the texts of a status in their compact form, and empties the fields they leave.
func importOutputs[K comparable](
	key K, hostHint string, output, long *string, rec statusRecord,
	outputs map[K]outputcodec.CompactText, longs map[K]storedLongOutput, hashes map[K]string,
) {
	delete(outputs, key)
	delete(longs, key)
	delete(hashes, key)
	if output == nil {
		return
	}
	if len(*output) >= outputcodec.MinCompactOutputBytes {
		if c := outputcodec.CompactWithMin(*output, hostHint, outputcodec.MinCompactOutputBytes); c.IsCompacted() {
			outputs[key], *output = c, ""
		}
	}
	if rec.LongSHA256 != "" {
		hashes[key] = rec.LongSHA256
	}
	if len(rec.LongBlob) > 0 {
		longs[key] = storedLongOutput{sha256: rec.LongSHA256, dictID: rec.DictID, blob: rec.LongBlob}
		*long = ""
	} else if n := len(*long); n >= outputcodec.MinCompactBytes && n < outputcodec.MinCompressBytes {
		if c := outputcodec.Compact(*long, hostHint); c.IsCompacted() {
			longs[key] = storedLongOutput{sha256: rec.LongSHA256, compact: c}
			*long = ""
		}
	}
}

// ReserveIDs makes the next identifier greater than last, and returns the last one given.
func (s *Store) ReserveIDs(last int64) int64 {
	for {
		cur := s.nextID.Load()
		if cur >= last {
			return cur
		}
		if s.nextID.CompareAndSwap(cur, last) {
			return last
		}
	}
}

// SetCoordination replaces the leases and the ingestion progress, which a mirror reads from the
// database before each batch.
func (s *Store) SetCoordination(leases []store.Lease, cursors []store.BrokCursor) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	clear(s.leases)
	for _, l := range leases {
		s.leases[l.Key] = l
	}
	clear(s.brokCursors)
	for _, c := range cursors {
		s.brokCursors[c.SchedulerName] = c
	}
}

// BrokCursors returns the ingestion progress of every Scheduler.
func (s *Store) BrokCursors() []store.BrokCursor {
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	out := make([]store.BrokCursor, 0, len(s.brokCursors))
	for _, c := range s.brokCursors {
		out = append(out, c)
	}
	return out
}

// ObjectsByHost returns the hosts and services that keep selects. Under each host are the
// descriptions of its services, and "" for the host itself.
func (s *Store) ObjectsByHost(keep func(host, desc string) bool) map[string]map[string]bool {
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	out := make(map[string]map[string]bool, len(s.hosts))
	add := func(host, desc string) {
		if !keep(host, desc) {
			return
		}
		if out[host] == nil {
			out[host] = make(map[string]bool)
		}
		out[host][desc] = true
	}
	for h := range s.hosts {
		add(h, "")
	}
	for k := range s.services {
		add(k.HostName, k.Description)
	}
	return out
}

// MatchingObjectsByHost returns the live hosts and services selected by f and its visibility
// filter, using O(K) map lookups when f targets specific objects or a scoped service list
// instead of walking all 250k services.
func (s *Store) MatchingObjectsByHost(f store.HistoryFilter) map[string]map[string]bool {
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	visible := store.VisibilityOf(f.AllowedHosts, f.AllowedServices)
	out := make(map[string]map[string]bool)
	add := func(host, desc string) {
		if !f.Concerns(host, desc) || !visible.Allows(host, desc) {
			return
		}
		if out[host] == nil {
			out[host] = make(map[string]bool)
		}
		out[host][desc] = true
	}

	if f.HostName != "" && f.ServiceDesc != "" {
		if !f.HostsOnly {
			k := domain.ServiceKey{HostName: f.HostName, Description: f.ServiceDesc}
			if _, ok := s.services[k]; ok {
				add(k.HostName, k.Description)
			}
		}
		return out
	}
	if f.HostName != "" && f.HostsOnly {
		if _, ok := s.hosts[f.HostName]; ok {
			add(f.HostName, "")
		}
		return out
	}

	restricted := f.AllowedHosts != nil || f.AllowedServices != nil
	if restricted {
		if f.ServiceDesc == "" {
			if f.HostName != "" {
				if _, ok := s.hosts[f.HostName]; ok {
					add(f.HostName, "")
				}
			} else {
				for _, h := range f.AllowedHosts {
					if _, ok := s.hosts[h]; ok {
						add(h, "")
					}
				}
				for _, k := range f.AllowedServices {
					if k.Description == "" {
						if _, ok := s.hosts[k.HostName]; ok {
							add(k.HostName, "")
						}
					}
				}
			}
		}
		if f.HostsOnly {
			return out
		}
		if len(f.AllowedHosts) == 0 {
			for _, k := range f.AllowedServices {
				if k.Description != "" {
					if _, ok := s.services[k]; ok {
						add(k.HostName, k.Description)
					}
				}
			}
			return out
		}
		if f.ServiceDesc != "" {
			for _, h := range f.AllowedHosts {
				k := domain.ServiceKey{HostName: h, Description: f.ServiceDesc}
				if _, ok := s.services[k]; ok {
					add(k.HostName, k.Description)
				}
			}
			for _, k := range f.AllowedServices {
				if k.Description == f.ServiceDesc {
					if _, ok := s.services[k]; ok {
						add(k.HostName, k.Description)
					}
				}
			}
			return out
		}
		for k := range s.services {
			add(k.HostName, k.Description)
		}
		return out
	}

	if f.ServiceDesc == "" {
		if f.HostName != "" {
			if _, ok := s.hosts[f.HostName]; ok {
				add(f.HostName, "")
			}
		} else {
			for h := range s.hosts {
				add(h, "")
			}
		}
	}
	if !f.HostsOnly {
		for k := range s.services {
			add(k.HostName, k.Description)
		}
	}
	return out
}

// HourlyPoint sums up the points of one metric during one hour. Its value is their average.
type HourlyPoint struct {
	domain.PerfdataPoint
	Samples int
}

func (b hourlyBucket) export() HourlyPoint {
	sp := storedPerfPoint{
		timeUnixNano: b.bucket.UnixNano(), value: b.avgVal, minVal: b.minVal, maxVal: b.maxVal,
		warn: b.warn, crit: b.crit, uom: b.uom, flags: b.flags | perfHasMin | perfHasMax,
	}
	return HourlyPoint{PerfdataPoint: sp.toDomain(b.hostName, b.serviceDesc, b.metric), Samples: b.samples}
}

func importHourly(p HourlyPoint) hourlyBucket {
	sp := toStoredPerfPoint(p.PerfdataPoint)
	return hourlyBucket{
		bucket: p.Time.UTC(), hostName: p.HostName, serviceDesc: p.ServiceDesc, metric: p.Metric, avgVal: p.Value,
		minVal: sp.minVal, maxVal: sp.maxVal, samples: p.Samples, uom: p.UOM, warn: sp.warn, crit: sp.crit,
		flags: sp.flags & (perfHasWarn | perfHasCrit),
	}
}

// RollUp sums up the points of one metric hour by hour, oldest first.
func RollUp(points []domain.PerfdataPoint) []HourlyPoint {
	if len(points) == 0 {
		return nil
	}
	hours := make(map[time.Time]hourlyAgg)
	for _, p := range points {
		at := p.Time.UTC().Truncate(time.Hour)
		hours[at] = hours[at].with(toStoredPerfPoint(p))
	}
	out := make([]HourlyPoint, 0, len(hours))
	for at, agg := range hours {
		out = append(out, agg.bucket(at, domain.ServiceKey{HostName: points[0].HostName, Description: points[0].ServiceDesc}, points[0].Metric).export())
	}
	slices.SortFunc(out, func(a, b HourlyPoint) int { return a.Time.Compare(b.Time) })
	return out
}

// Improves tells whether p, computed later, says more than prev about the same hour.
func (p HourlyPoint) Improves(prev HourlyPoint) bool {
	return importHourly(p).improves(importHourly(prev))
}

// QueryMetric answers a query on one metric from the given measurements, as a store that holds
// nothing else would.
func QueryMetric(ctx context.Context, q store.PerfdataQuery, points []domain.PerfdataPoint, hours []HourlyPoint) ([]domain.PerfdataPoint, error) {
	sk := domain.ServiceKey{HostName: q.HostName, Description: q.ServiceDesc}
	s := &Store{
		perfSeries:     map[domain.ServiceKey]map[string][]storedPerfPoint{},
		perfdataHourly: map[domain.ServiceKey]map[string]map[time.Time]hourlyBucket{},
	}
	series := make([]storedPerfPoint, len(points))
	for i, p := range points {
		series[i] = toStoredPerfPoint(p)
	}
	s.perfSeries[sk] = map[string][]storedPerfPoint{q.Metric: series}
	if len(hours) > 0 {
		byBucket := make(map[time.Time]hourlyBucket, len(hours))
		for _, h := range hours {
			b := importHourly(h)
			byBucket[b.bucket] = b
		}
		s.perfdataHourly[sk] = map[string]map[time.Time]hourlyBucket{q.Metric: byBucket}
		s.perfdataHourlyCount = int64(len(byBucket))
	}
	return s.QueryPerfdata(ctx, q)
}
