// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/outputcodec"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

const (
	// keptChanges is how many changes a mirror may be late by. Beyond, it reads everything again.
	keptChanges = 1000
	// maxChangeKeys is the greatest number of records listed in a change. Beyond, the other mirrors
	// read everything again.
	maxChangeKeys = 20_000
	pruneEvery    = 256
	pruneBatch    = 5000
)

// mirror is a copy in memory of the live state, which lists, filters and sorts it like the store
// that has no database. The database stays the reference. Every write goes to both, in a
// transaction that first brings the copy up to date, and every read first checks that it is.
//
// Only the processes that read the state have a copy: the Broker, and the API that it serves.
type mirror struct {
	mem atomic.Pointer[memory.Store]
	// revision is the last change that mem holds.
	revision atomic.Int64
	// unsure tells that some records of mem may differ from the database.
	unsure atomic.Bool

	mu sync.Mutex // held by the only writer, and protects what follows
	// doubtful holds the records that a failed transaction left in mem.
	doubtful map[recordID]struct{}
	journal  journal
}

type recordID struct {
	kind memory.Kind
	key  string
}

func (r recordID) String() string { return string(r.kind) + "\x00" + r.key }

func parseRecordID(s string) recordID {
	kind, key, _ := strings.Cut(s, "\x00")
	return recordID{memory.Kind(kind), key}
}

// change lists the records that a transaction wrote.
type change struct {
	Records [][]byte `json:"r,omitempty"`
	All     bool     `json:"a,omitempty"`
}

// journal collects what the memory store did during a transaction.
type journal struct {
	store         *Store
	records       map[recordID]struct{}
	stateChanges  []logged[domain.StateHistoryEntry]
	notifications []logged[store.NotificationLogEntry]
	points        []domain.PerfdataPoint
	daemons       []domain.DaemonInfo
	snapshots     []domain.ConfigSnapshot
}

type logged[T any] struct {
	entry  T
	origin memory.Origin
}

var _ memory.Sink = (*journal)(nil)

func (j *journal) reset(s *Store) {
	*j = journal{store: s, records: make(map[recordID]struct{})}
}

func (j *journal) Changed(kind memory.Kind, key string) { j.records[recordID{kind, key}] = struct{}{} }

func (j *journal) StateChange(e domain.StateHistoryEntry, o memory.Origin) {
	j.stateChanges = append(j.stateChanges, logged[domain.StateHistoryEntry]{e, o})
}

func (j *journal) Notification(e store.NotificationLogEntry, o memory.Origin) {
	j.notifications = append(j.notifications, logged[store.NotificationLogEntry]{e, o})
}

func (j *journal) Perfdata(points []domain.PerfdataPoint, _ memory.Origin) {
	j.points = append(j.points, points...)
}

func (j *journal) Daemon(d domain.DaemonInfo) { j.daemons = append(j.daemons, d) }

func (j *journal) Snapshot(snap domain.ConfigSnapshot) { j.snapshots = append(j.snapshots, snap) }

// SaveDictionary is called by the goroutine that trains dictionaries, never during a transaction.
func (j *journal) SaveDictionary(ctx context.Context, dict outputcodec.Dictionary) error {
	return j.store.SaveOutputDictionary(ctx, dict)
}

// The body of a record starts with its name, which its key may have cut.
func encodeRecord(id recordID, raw []byte) []byte {
	name := id.String()
	out := make([]byte, 0, binary.MaxVarintLen64+len(name)+len(raw))
	out = binary.AppendUvarint(out, uint64(len(name)))
	out = append(out, name...)
	return append(out, raw...)
}

func decodeRecord(body []byte) (recordID, []byte, error) {
	size, n := binary.Uvarint(body)
	if n <= 0 || size > uint64(len(body)-n) {
		return recordID{}, nil, errors.New("read a record of the live state: truncated document")
	}
	end := n + int(size) //nolint:gosec // smaller than the body
	return parseRecordID(string(body[n:end])), body[end:], nil
}

// hostGroup is the group of what concerns a host. What concerns none, such as the downtime of a
// contact, is in the group of "", for the Schedulers that load the state of their hosts.
func hostGroup(host string) string { return hashKey(host) }

func recordGroup(id recordID, raw []byte) (string, error) {
	switch id.kind {
	case memory.KindUser, memory.KindDictionary:
		return "", nil
	case memory.KindHost:
		return hostGroup(id.key), nil
	case memory.KindService:
		host, _, _ := strings.Cut(id.key, "\x00")
		return hostGroup(host), nil
	default:
		var on struct {
			HostName string `json:"host_name"`
		}
		err := json.Unmarshal(raw, &on)
		return hostGroup(on.HostName), err
	}
}

func readRevision(ctx context.Context, r Reader) (int64, error) {
	revision, _, err := readJSON[int64](ctx, r, metaTable, metaRevision)
	return revision, err
}

// state returns the live state, up to date.
//
//nolint:contextcheck // some callers have no context
func (s *Store) state(ctx context.Context) (*memory.Store, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	revision, err := readRevision(ctx, s.eng)
	if err != nil {
		return nil, err
	}
	m := &s.live
	if mem := m.mem.Load(); mem != nil && m.revision.Load() == revision && !m.unsure.Load() {
		return mem, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := s.refresh(ctx, s.eng); err != nil {
		return nil, err
	}
	return m.mem.Load(), nil
}

// refresh brings the mirror up to date, with its lock held.
func (s *Store) refresh(ctx context.Context, r Reader) error {
	m := &s.live
	revision, err := readRevision(ctx, r)
	if err != nil {
		return err
	}
	mem, held := m.mem.Load(), m.revision.Load()
	if mem == nil || revision < held || revision-held > keptChanges {
		return s.reload(ctx, r)
	}
	wanted := make(map[recordID]struct{}, len(m.doubtful))
	for id := range m.doubtful {
		wanted[id] = struct{}{}
	}
	if revision > held {
		changes, err := readAll[change](ctx, r, changeTable, Range{From: be64(uint64(held + 1)), To: be64(uint64(revision + 1))}) //nolint:gosec // counts up from 0
		if err != nil {
			return err
		}
		complete := int64(len(changes)) == revision-held
		for _, c := range changes {
			complete = complete && !c.All
			for _, name := range c.Records {
				wanted[parseRecordID(string(name))] = struct{}{}
			}
		}
		if !complete {
			return s.reload(ctx, r)
		}
	}
	if err := s.importRecords(ctx, r, mem, wanted); err != nil {
		return err
	}
	m.settle(revision)
	return nil
}

func (m *mirror) settle(revision int64) {
	m.revision.Store(revision)
	clear(m.doubtful)
	m.unsure.Store(false)
}

func (s *Store) importRecords(ctx context.Context, r Reader, mem *memory.Store, ids map[recordID]struct{}) error {
	if len(ids) == 0 {
		return nil
	}
	keys := make([]string, 0, len(ids))
	for id := range ids {
		keys = append(keys, nameKey(id.String()))
	}
	found, err := r.Get(ctx, recordTable, keys)
	if err != nil {
		return err
	}
	for id := range ids {
		var raw []byte
		if body, exists := found[nameKey(id.String())]; exists {
			if _, raw, err = decodeRecord(body); err != nil {
				return err
			}
		}
		if err := s.importRecord(mem, id, raw); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) importRecord(mem *memory.Store, id recordID, raw []byte) error {
	if err := mem.ImportRecord(id.kind, id.key, raw); err != nil {
		return fmt.Errorf("read a record of the live state (%s): %w", id.kind, err)
	}
	if id.kind == memory.KindDictionary && raw != nil && s.codec != nil {
		if d, err := memory.ImportDictionary(raw); err == nil {
			s.codec.LoadDictionaries([]outputcodec.Dictionary{d})
		}
	}
	return nil
}

// reload reads the whole live state again.
func (s *Store) reload(ctx context.Context, r Reader) error {
	m := &s.live
	revision, err := readRevision(ctx, r)
	if err != nil {
		return err
	}
	//nolint:contextcheck // lives as long as the store
	mem := memory.NewWithOptions(s.memoryOptions(&m.journal))
	err = each(ctx, r, recordTable, Range{}, func(d Doc) (bool, error) {
		id, raw, err := decodeRecord(d.Body)
		if err != nil {
			return false, err
		}
		return true, s.importRecord(mem, id, raw)
	})
	if err != nil {
		s.discard(mem)
		return err
	}
	old := m.mem.Swap(mem)
	s.discard(old)
	m.settle(revision)
	// What was written while the state was read is in the changes that follow.
	if now, err := readRevision(ctx, r); err != nil || now == revision {
		return err
	}
	return s.refresh(ctx, r)
}

// discard closes a mirror that was replaced. The dictionary it may be saving waits for the lock of
// the caller, so it cannot be waited for here.
func (s *Store) discard(mem *memory.Store) {
	if mem != nil {
		s.closing.Go(mem.Close)
	}
}

// record is the new content of a record that the mirror changed.
type record struct {
	id     recordID
	exists bool
	doc    Doc
}

// errOvertaken ends a write that another process came in the middle of.
var errOvertaken = fmt.Errorf("%w: another process changed the live state at the same time", store.ErrTransient)

func (u *unit) hasWrites(t Table) bool {
	for _, c := range u.tables[t] {
		if c.changed {
			return true
		}
	}
	return false
}

// change runs a write of the live state: fn applies it to the mirror, and what the mirror tells it
// changed is written in the same transaction.
//
// Some databases cannot take a large write, such as the first state of a Scheduler, in a single
// transaction. The records are then written in several ones, and what fn wrote itself, which says
// that the whole is done, in the last one. Before each of them, still tells whether nothing changed
// in the meantime.
func (s *Store) change(ctx context.Context, fn func(*unit, *memory.Store) error, still ...func(*unit) error) error {
	return s.changeWithLock(ctx, "", fn, still...)
}

// changeWithLock behaves like change, acquiring preLock (if non-empty, e.g. lockLease+key)
// strictly BEFORE lockState in every transaction, and refusing to split a fenced or
// cursor-updating transaction across multiple partial commits so uncommitted-cursor state
// can never leak durably.
func (s *Store) changeWithLock(ctx context.Context, preLock string, fn func(*unit, *memory.Store) error, still ...func(*unit) error) error {
	if ctx == nil {
		ctx = context.Background() //nolint:contextcheck // for a caller without a context
	}
	m := &s.live
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.doubtful == nil {
		m.doubtful = make(map[recordID]struct{})
	}
	m.journal.reset(s)
	var (
		first    int64 // the revision before the write
		revision int64
		written  *unit
		batches  [][]record
		seen     map[string]string
	)
	finish := func(u *unit, last []record) (err error) {
		if err := writeRecords(ctx, u, last, revision); err != nil {
			return err
		}
		if seen, err = s.writeJournal(ctx, u); err != nil {
			return err
		}
		return u.flush(ctx)
	}
	err := s.eng.Update(ctx, func(tx Tx) error {
		m.distrust()
		m.journal.reset(s)
		if preLock != "" {
			if err := tx.Lock(ctx, preLock); err != nil {
				return err
			}
		}
		if err := tx.Lock(ctx, lockState); err != nil {
			return err
		}
		if err := s.refresh(ctx, tx); err != nil {
			return err
		}
		first = m.revision.Load()
		written = newUnit(tx)
		if err := fn(written, m.mem.Load()); err != nil {
			return err
		}
		var err error
		if batches, err = s.changedRecords(); err != nil {
			return err
		}
		switch len(batches) {
		case 0:
			revision = first
			return finish(written, nil)
		case 1:
			revision = first + 1
			return finish(written, batches[0])
		default:
			// Never silently leave partial records durable ahead of a fenced lease or
			// cursorTable update when the engine enforces a per-transaction MaxWrite limit.
			if preLock != "" || written.hasWrites(cursorTable) {
				return fmt.Errorf("%w: fenced batch (%d chunks) exceeds engine single-transaction write limit (%d bytes)", store.ErrValidation, len(batches), s.eng.MaxWrite())
			}
			revision = first + 1
			u := newUnit(tx)
			if err := writeRecords(ctx, u, batches[0], revision); err != nil {
				return err
			}
			return u.flush(ctx)
		}
	})
	for i := 1; err == nil && i < len(batches); i++ {
		revision = first + int64(i) + 1
		err = s.eng.Update(ctx, func(tx Tx) error {
			if preLock != "" {
				if err := tx.Lock(ctx, preLock); err != nil {
					return err
				}
			}
			if err := tx.Lock(ctx, lockState); err != nil {
				return err
			}
			if held, err := readRevision(ctx, tx); err != nil {
				return err
			} else if held != revision-1 {
				return errOvertaken
			}
			for _, check := range still {
				if err := check(newUnit(tx)); err != nil {
					return err
				}
			}
			if i == len(batches)-1 {
				return finish(written.fork(tx), batches[i])
			}
			u := newUnit(tx)
			if err := writeRecords(ctx, u, batches[i], revision); err != nil {
				return err
			}
			return u.flush(ctx)
		})
	}
	if err != nil {
		m.distrust()
		return err
	}
	m.revision.Store(revision)
	s.perf.remember(seen)
	return nil
}

// distrust marks the records that a transaction changed in the mirror, and maybe not in the
// database, to read them again before anything else.
func (m *mirror) distrust() {
	for id := range m.journal.records {
		m.doubtful[id] = struct{}{}
		m.unsure.Store(true)
	}
}

// writeJournal writes what the mirror handed over because it does not keep it.
func (s *Store) writeJournal(ctx context.Context, u *unit) (seen map[string]string, err error) {
	j := &s.live.journal
	if err := writeLog(ctx, u, stateLog, j.stateChanges); err != nil {
		return nil, err
	}
	if err := writeLog(ctx, u, notificationLog, j.notifications); err != nil {
		return nil, err
	}
	for _, d := range j.daemons {
		if err := putDaemon(u, d); err != nil {
			return nil, err
		}
	}
	for _, snap := range j.snapshots {
		if err := putSnapshot(ctx, u, snap); err != nil {
			return nil, err
		}
	}
	return s.writePerfdata(ctx, u, j.points)
}

// changedRecords returns the records that the mirror changed, in as many batches as it takes
// transactions to write them.
func (s *Store) changedRecords() ([][]record, error) {
	mem, limit := s.live.mem.Load(), s.eng.MaxWrite()
	var batches [][]record
	size := 0
	for id := range s.live.journal.records {
		raw, exists, err := mem.ExportRecord(id.kind, id.key)
		if err != nil {
			return nil, err
		}
		r := record{id: id, exists: exists, doc: Doc{Key: nameKey(id.String())}}
		if exists {
			if r.doc.Group, err = recordGroup(id, raw); err != nil {
				return nil, err
			}
			r.doc.Body = encodeRecord(id, raw)
		}
		if size += len(r.doc.Key) + len(r.doc.Body); batches == nil || limit > 0 && size > limit {
			batches = append(batches, nil)
			size = len(r.doc.Key) + len(r.doc.Body)
		}
		last := len(batches) - 1
		batches[last] = append(batches[last], r)
	}
	return batches, nil
}

func writeRecords(ctx context.Context, u *unit, records []record, revision int64) error {
	if len(records) == 0 {
		return nil
	}
	written := change{All: len(records) > maxChangeKeys}
	for _, r := range records {
		if r.exists {
			u.put(recordTable, r.doc)
		} else {
			u.remove(recordTable, r.doc.Key)
		}
		if !written.All {
			written.Records = append(written.Records, []byte(r.id.String()))
		}
	}
	if err := putJSON(u, changeTable, be64(uint64(revision)), "", written); err != nil { //nolint:gosec // counts up from 0
		return err
	}
	if revision%pruneEvery == 0 && revision > keptChanges {
		if _, err := u.DeleteRange(ctx, changeTable, Range{
			From: be64(0), To: be64(uint64(revision - keptChanges)), Limit: pruneBatch, //nolint:gosec // counts up from 0
		}); err != nil {
			return err
		}
	}
	return putJSON(u, metaTable, metaRevision, "", revision)
}
