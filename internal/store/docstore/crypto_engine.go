// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore

import (
	"context"
	"fmt"
	"time"

	"github.com/cepalle/shinken-go/internal/cryptobox"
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

// ReencryptAll re-writes every non-meta document across all docstore tables
// using the active primary encryption key (used by `shinken db-encrypt`).
func (s *Store) ReencryptAll(ctx context.Context) (int64, error) {
	if !s.EncryptionEnabled() {
		return 0, fmt.Errorf("%s is not configured", cryptobox.EnvEncryptionKey)
	}
	var count int64
	for _, t := range Tables() {
		if t.Name == metaTable.Name {
			continue
		}
		var after string
		for {
			docs, err := s.eng.Scan(ctx, t, Range{From: after, After: after != "", Limit: 200})
			if err != nil {
				return count, fmt.Errorf("scan %s: %w", t.Name, err)
			}
			if len(docs) == 0 {
				break
			}
			if err := s.eng.Update(ctx, func(tx Tx) error {
				return tx.Put(ctx, t, docs)
			}); err != nil {
				return count, fmt.Errorf("reencrypt %s: %w", t.Name, err)
			}
			count += int64(len(docs))
			after = docs[len(docs)-1].Key
			if len(docs) < 200 {
				break
			}
		}
	}
	return count, nil
}
