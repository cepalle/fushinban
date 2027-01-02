// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"

	"github.com/cepalle/fushinban/internal/cryptobox"
	"github.com/cepalle/fushinban/internal/outputcodec"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

// The tables of the store.
var (
	metaTable = Table{Name: "meta"}

	// The live state, what operators left on it, and the log of its changes.
	recordTable = Table{Name: "records", Grouped: true}
	changeTable = Table{Name: "changes"}

	leaseTable             = Table{Name: "leases"}
	cursorTable            = Table{Name: "brok_cursors"}
	configTable            = Table{Name: "canonical_config"}
	daemonTable            = Table{Name: "daemons"}
	snapshotTable          = Table{Name: "config_snapshots"}
	revisionTable          = Table{Name: "config_revisions", Grouped: true}
	discoverTable          = Table{Name: "discovery_runs"}
	viewTable              = Table{Name: "saved_views"}
	slaRollupTable         = Table{Name: "sla_daily_rollups", Grouped: true}
	draftTable             = Table{Name: "config_drafts"}
	collectorTable         = Table{Name: "collector_runs"}
	recurringDowntimeTable = Table{Name: "recurring_downtimes"}
	oidcTable              = Table{Name: "oidc_states"}
	ticketTable            = Table{Name: "sse_tickets"}

	ownerTable      = Table{Name: "alert_owners"}
	outboxTable     = Table{Name: "alert_outbox", Grouped: true}
	outboxKeyTable  = Table{Name: "alert_outbox_keys"}
	alertStateTable = Table{Name: "alert_latest_state", Grouped: true}

	historyTable      = Table{Name: "state_history", Grouped: true}
	notificationTable = Table{Name: "notifications", Grouped: true}
	auditTable        = Table{Name: "audit_log"}

	perfdataTable = Table{Name: "perfdata", Grouped: true, Small: true}
	hourlyTable   = Table{Name: "perfdata_hourly", Grouped: true, Small: true}
	metricTable   = Table{Name: "perfdata_metrics", Grouped: true}

	eventTable = Table{Name: "events"}
)

// Tables returns every table of the store.
func Tables() []Table {
	return []Table{
		metaTable, recordTable, changeTable, leaseTable, cursorTable, configTable, daemonTable, snapshotTable, revisionTable,
		discoverTable, viewTable, slaRollupTable, draftTable, collectorTable, recurringDowntimeTable, oidcTable, ticketTable, ownerTable, outboxTable, outboxKeyTable, alertStateTable, historyTable,
		notificationTable, auditTable, perfdataTable, hourlyTable, metricTable, eventTable,
	}
}

// The documents of the meta table.
const (
	metaSchema      = "schema"
	metaRevision    = "revision"
	metaSequence    = "sequence"
	metaMaintenance = "maintenance"
)

// schemaVersion changes when an older version of the program could no longer read the tables.
const schemaVersion = 1

// The locks. A transaction that takes several does so in this order: a lease, then one of the
// others, then lockSequence.
const (
	lockSchema     = "schema"
	lockLease      = "lease:"
	lockState      = "state"
	lockConfig     = "config"
	lockAlerts     = "alerts"
	lockOIDCStates = "oidc_states"
	lockSSETickets = "sse_tickets"
	lockSequence   = "sequence"
)

// Options configures a Store.
type Options struct {
	// Create makes the missing tables.
	Create             bool
	DisableOutputCodec bool
	// EncryptionBox optionally supplies an AES-256-GCM box for encrypting Doc.Body at rest.
	// When nil, cryptobox.FromEnv() is consulted (FUSHINBAN_DB_ENCRYPTION_KEY).
	EncryptionBox *cryptobox.Box
}

// Store implements store.Store on an Engine.
type Store struct {
	eng    Engine
	crypto *cryptobox.Box
	codec  *outputcodec.Codec
	live   mirror
	perf   metricCache
	bus    eventBus
	// closing collects the mirrors that were replaced.
	closing sync.WaitGroup
}

var (
	_ store.Store                     = (*Store)(nil)
	_ store.BrokerStore               = (*Store)(nil)
	_ store.RecurringDowntimeStore    = (*Store)(nil)
	_ store.CanonicalConfigBatchStore = (*Store)(nil)
	_ store.ScheduleQueueStatsStore   = (*Store)(nil)
	_ store.AuditEntryWriter          = (*Store)(nil)
	_ store.UserTokenVersionSetter    = (*Store)(nil)
	_ store.LeaseLister               = (*Store)(nil)
	_ store.FencingEpochAdvancer      = (*Store)(nil)
	_ store.RawPerfdataReader         = (*Store)(nil)
	_ store.StorageBackendProvider    = (*Store)(nil)
	_ store.HourlyPerfdataCopier      = (*Store)(nil)
)

// Open makes a store of an engine, which it closes at the end, or when it fails.
func Open(ctx context.Context, eng Engine, opts Options) (*Store, error) {
	box := opts.EncryptionBox
	if box == nil {
		var err error
		box, err = cryptobox.FromEnv()
		if err != nil {
			eng.Close()
			return nil, fmt.Errorf("init db encryption: %w", err)
		}
	}
	if err := prepare(ctx, eng, opts.Create); err != nil {
		eng.Close()
		return nil, err
	}
	// Check whether the database already holds encrypted documents.
	encryptedFlag, _, err := readJSON[bool](ctx, eng, metaTable, metaEncrypted)
	if err != nil {
		eng.Close()
		return nil, err
	}
	if encryptedFlag && !box.Enabled() {
		eng.Close()
		return nil, fmt.Errorf("the %s database contains encrypted data, but %s is not set", eng.Name(), cryptobox.EnvEncryptionKey)
	}
	if box.Enabled() && !encryptedFlag {
		if err := eng.Update(ctx, func(tx Tx) error {
			u := newUnit(tx)
			if err := putJSON(u, metaTable, metaEncrypted, "", true); err != nil {
				return err
			}
			return u.flush(ctx)
		}); err != nil {
			eng.Close()
			return nil, err
		}
	}
	// Wrap with encryptedEngine whenever encryption is enabled (or with nil box to escape literal headers safely).
	wrapped := &encryptedEngine{base: eng, box: box}
	s := &Store{eng: wrapped, crypto: box}
	if !opts.DisableOutputCodec {
		codec, err := outputcodec.NewCodec(outputcodec.CodecOptions{})
		if err != nil {
			wrapped.Close()
			return nil, err
		}
		codec.SetLoader(s.GetOutputDictionary)
		s.codec = codec
	}
	s.bus.init(rand.Text()) //nolint:contextcheck // lives as long as the store
	return s, nil
}

// EncryptionEnabled reports whether at-rest AES-256-GCM encryption is active.
func (s *Store) EncryptionEnabled() bool {
	return s != nil && s.crypto.Enabled()
}

func prepare(ctx context.Context, eng Engine, create bool) error {
	if err := eng.Ping(ctx); err != nil {
		return err
	}
	if create {
		if err := eng.Prepare(ctx, Tables()); err != nil {
			return err
		}
	}
	version, exists, err := readJSON[int](ctx, eng, metaTable, metaSchema)
	switch {
	case err != nil && !create && !store.IsRetryable(err):
		return fmt.Errorf("the %s database has no Fushinban tables yet: run \"fushinban migrate\", or start with --auto-migrate: %w", eng.Name(), err)
	case err != nil:
		return err
	case exists && version > schemaVersion:
		return fmt.Errorf("the %s database was written by a newer version of Fushinban (schema %d, this one knows %d)", eng.Name(), version, schemaVersion)
	case exists:
		return nil
	case !create:
		return fmt.Errorf("the %s database has no Fushinban tables yet: run \"fushinban migrate\", or start with --auto-migrate", eng.Name())
	}
	return eng.Update(ctx, func(tx Tx) error {
		if err := tx.Lock(ctx, lockSchema); err != nil {
			return err
		}
		u := newUnit(tx)
		if err := putJSON(u, metaTable, metaSchema, "", schemaVersion); err != nil {
			return err
		}
		return u.flush(ctx)
	})
}

// Backend returns the name of the database, and whether several machines can share it.
func (s *Store) Backend() (name string, shared bool) { return s.eng.Name(), s.eng.Shared() }

// Ping implements store.Store.
func (s *Store) Ping(ctx context.Context) error { return s.eng.Ping(ctx) }

// Close implements store.Store.
func (s *Store) Close() {
	s.bus.close()
	if mem := s.live.mem.Load(); mem != nil {
		mem.Close()
	}
	s.closing.Wait()
	if s.codec != nil {
		s.codec.Close()
	}
	s.eng.Close()
}

// OutputCodec implements store.OutputCodecProvider.
func (s *Store) OutputCodec() *outputcodec.Codec { return s.codec }

func (s *Store) memoryOptions(sink memory.Sink) memory.Options {
	return memory.Options{DisableOutputCodec: s.codec == nil, OutputCodec: s.codec, Sink: sink}
}

// update runs fn in a transaction that holds a lock, and sends what it wrote.
func (s *Store) update(ctx context.Context, lock string, fn func(*unit) error) error {
	return s.eng.Update(ctx, func(tx Tx) error {
		if lock != "" {
			if err := tx.Lock(ctx, lock); err != nil {
				return err
			}
		}
		u := newUnit(tx)
		if err := fn(u); err != nil {
			return err
		}
		return u.flush(ctx)
	})
}

// nextIDs reserves n identifiers, and returns the first one.
func nextIDs(ctx context.Context, u *unit, n int) (int64, error) {
	last, err := lastID(ctx, u)
	if err != nil {
		return 0, err
	}
	return last + 1, putJSON(u, metaTable, metaSequence, "", last+int64(n))
}

// lastID returns the last identifier given. No other transaction gives any until this one ends.
func lastID(ctx context.Context, u *unit) (int64, error) {
	if err := u.Lock(ctx, lockSequence); err != nil {
		return 0, err
	}
	last, _, err := getJSON[int64](ctx, u, metaTable, metaSequence)
	return last, err
}

func isNotFound(err error) bool { return errors.Is(err, store.ErrNotFound) }
