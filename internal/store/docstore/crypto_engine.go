// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cepalle/fushinban/internal/cryptobox"
	"github.com/cepalle/fushinban/internal/store"
)

const metaEncrypted = "encrypted"

// encryptedEngine transparently encrypts every Doc.Body (except metaTable)
// using AES-256-GCM bound to table+key AAD, keeping Key and Group plaintext so
// indexing and range queries continue to work across MySQL, MariaDB, MongoDB,
// Oracle, and SQLite.
type encryptedEngine struct {
	base Engine
	box  *cryptobox.Box
}

func docAAD(t Table, key string) string {
	return "docstore|" + t.Name + "|" + key
}

func (e *encryptedEngine) Get(ctx context.Context, t Table, keys []string) (map[string][]byte, error) {
	raw, err := e.base.Get(ctx, t, keys)
	if err != nil || t.Name == metaTable.Name {
		return raw, err
	}
	for k, body := range raw {
		dec, err := e.box.DecryptBytes(body, docAAD(t, k))
		if err != nil {
			return nil, fmt.Errorf("decrypt %s document: %w", t.Name, err)
		}
		raw[k] = dec
	}
	return raw, nil
}

func (e *encryptedEngine) Scan(ctx context.Context, t Table, r Range) ([]Doc, error) {
	docs, err := e.base.Scan(ctx, t, r)
	if err != nil || t.Name == metaTable.Name {
		return docs, err
	}
	for i := range docs {
		dec, err := e.box.DecryptBytes(docs[i].Body, docAAD(t, docs[i].Key))
		if err != nil {
			return nil, fmt.Errorf("decrypt %s document: %w", t.Name, err)
		}
		docs[i].Body = dec
	}
	return docs, nil
}

func (e *encryptedEngine) FirstGroup(ctx context.Context, t Table, from string) (string, error) {
	return e.base.FirstGroup(ctx, t, from)
}

func (e *encryptedEngine) Update(ctx context.Context, fn func(Tx) error) error {
	return e.base.Update(ctx, func(tx Tx) error {
		return fn(&encryptedTx{base: tx, box: e.box})
	})
}

func (e *encryptedEngine) Count(ctx context.Context, t Table) (int64, error) {
	return e.base.Count(ctx, t)
}
func (e *encryptedEngine) Prepare(ctx context.Context, tables []Table) error {
	return e.base.Prepare(ctx, tables)
}
func (e *encryptedEngine) Ping(ctx context.Context) error { return e.base.Ping(ctx) }
func (e *encryptedEngine) Close()                         { e.base.Close() }
func (e *encryptedEngine) Name() string                   { return e.base.Name() }
func (e *encryptedEngine) MaxWrite() int                  { return e.base.MaxWrite() }
func (e *encryptedEngine) Shared() bool                   { return e.base.Shared() }

type encryptedTx struct {
	base Tx
	box  *cryptobox.Box
}

func (tx *encryptedTx) Get(ctx context.Context, t Table, keys []string) (map[string][]byte, error) {
	raw, err := tx.base.Get(ctx, t, keys)
	if err != nil || t.Name == metaTable.Name {
		return raw, err
	}
	for k, body := range raw {
		dec, err := tx.box.DecryptBytes(body, docAAD(t, k))
		if err != nil {
			return nil, fmt.Errorf("decrypt %s document: %w", t.Name, err)
		}
		raw[k] = dec
	}
	return raw, nil
}

func (tx *encryptedTx) Scan(ctx context.Context, t Table, r Range) ([]Doc, error) {
	docs, err := tx.base.Scan(ctx, t, r)
	if err != nil || t.Name == metaTable.Name {
		return docs, err
	}
	for i := range docs {
		dec, err := tx.box.DecryptBytes(docs[i].Body, docAAD(t, docs[i].Key))
		if err != nil {
			return nil, fmt.Errorf("decrypt %s document: %w", t.Name, err)
		}
		docs[i].Body = dec
	}
	return docs, nil
}

func (tx *encryptedTx) FirstGroup(ctx context.Context, t Table, from string) (string, error) {
	return tx.base.FirstGroup(ctx, t, from)
}
func (tx *encryptedTx) Lock(ctx context.Context, name string) error { return tx.base.Lock(ctx, name) }
func (tx *encryptedTx) Now(ctx context.Context) (time.Time, error)  { return tx.base.Now(ctx) }
func (tx *encryptedTx) Delete(ctx context.Context, t Table, keys []string) error {
	return tx.base.Delete(ctx, t, keys)
}
func (tx *encryptedTx) DeleteRange(ctx context.Context, t Table, r Range) (int64, error) {
	return tx.base.DeleteRange(ctx, t, r)
}

func (tx *encryptedTx) Put(ctx context.Context, t Table, docs []Doc) error {
	if t.Name == metaTable.Name || len(docs) == 0 {
		return tx.base.Put(ctx, t, docs)
	}
	sealed := make([]Doc, len(docs))
	for i, d := range docs {
		enc, err := tx.box.EncryptBytes(d.Body, docAAD(t, d.Key))
		if err != nil {
			return fmt.Errorf("encrypt %s document: %w", t.Name, err)
		}
		sealed[i] = Doc{Key: d.Key, Group: d.Group, Body: enc}
	}
	return tx.base.Put(ctx, t, sealed)
}

// quietTime is how long a service must have been silent to be seen as stopped.
const quietTime = time.Minute

// checkUnused fails when a service uses the database.
func (s *Store) checkUnused(ctx context.Context) error {
	var now time.Time
	if err := s.eng.Update(ctx, func(tx Tx) (err error) {
		now, err = tx.Now(ctx)
		return err
	}); err != nil {
		return err
	}
	leases, err := readAll[store.Lease](ctx, s.eng, leaseTable, Range{})
	if err != nil {
		return err
	}
	for _, l := range leases {
		if l.ExpiresAt.After(now) {
			return fmt.Errorf("%w: %s holds %s", errInUse, l.Holder, l.Key)
		}
	}
	daemons, err := s.readDaemons(ctx)
	if err != nil {
		return err
	}
	for _, d := range daemons {
		if d.LastHeartbeat.After(now.Add(-quietTime)) {
			return fmt.Errorf("%w: %s was there less than a minute ago", errInUse, d.Name)
		}
	}
	return nil
}

var errInUse = errors.New("stop all the services first: a service that writes at the same time could lose what it writes")

// ReencryptAll re-writes every non-meta document across all docstore tables that is not
// already encrypted with the active primary key and expected AAD (used by `fushinban db-encrypt`).
// Documents already under the primary key are skipped without rewriting.
// It refuses to run while a service uses the database: an alert marked as sent in the meantime
// could be marked as unsent again.
func (s *Store) ReencryptAll(ctx context.Context) (int64, error) {
	if !s.EncryptionEnabled() {
		return 0, fmt.Errorf("%s is not configured", cryptobox.EnvEncryptionKey)
	}
	if err := s.checkUnused(ctx); err != nil {
		return 0, err
	}
	rawEng := s.eng
	if ee, ok := s.eng.(*encryptedEngine); ok {
		rawEng = ee.base
	}
	var count int64
	for _, t := range Tables() {
		if t.Name == metaTable.Name {
			continue
		}
		var after string
		for {
			rawDocs, err := rawEng.Scan(ctx, t, Range{From: after, After: after != "", Limit: reencryptBatch})
			if err != nil {
				return count, fmt.Errorf("scan %s: %w", t.Name, err)
			}
			var toRewrite []Doc
			for _, d := range rawDocs {
				aad := docAAD(t, d.Key)
				if len(d.Body) == 0 || s.crypto.IsCurrentBytes(d.Body, aad) {
					continue
				}
				plain, err := s.crypto.DecryptBytes(d.Body, aad)
				if err != nil {
					return count, fmt.Errorf("decrypt %s document: %w", t.Name, err)
				}
				toRewrite = append(toRewrite, Doc{Key: d.Key, Group: d.Group, Body: plain})
			}
			for rest := toRewrite; len(rest) > 0; {
				part := firstWithin(rest, s.eng.MaxWrite())
				if err := s.eng.Update(ctx, func(tx Tx) error { return tx.Put(ctx, t, part) }); err != nil {
					return count, fmt.Errorf("reencrypt %s: %w", t.Name, err)
				}
				count += int64(len(part))
				rest = rest[len(part):]
			}
			if len(rawDocs) < reencryptBatch {
				break
			}
			after = rawDocs[len(rawDocs)-1].Key
		}
	}
	return count, nil
}

const reencryptBatch = 200

// firstWithin returns as many of the first documents as limit bytes hold, and one at least. 0 is no
// limit.
func firstWithin(docs []Doc, limit int) []Doc {
	const overhead = 64 // what encryption adds to a body
	size := 0
	for i, d := range docs {
		size += len(d.Key) + len(d.Group) + len(d.Body) + overhead
		if limit > 0 && size > limit && i > 0 {
			return docs[:i]
		}
	}
	return docs
}
