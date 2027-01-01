// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cepalle/fushinban/internal/cryptobox"
)

// encryptedColumn is a column that holds encrypted values. Every column that the store encrypts has
// to be listed in encryptedColumns: db-encrypt and the check at startup know no others.
type encryptedColumn struct {
	table, column string
	// key is the primary key, a number unless textKey.
	key     string
	textKey bool
	json    bool
	// context are the columns that aad needs, apart from the key. aad is what the value is bound to.
	context []string
	aad     func(key string, context []string) string
	// outputs tells that encryption is an option of its own: see FUSHINBAN_DB_ENCRYPT_OUTPUTS.
	outputs bool
	log     bool // grows with time
}

func boundToKey(table, column string) func(string, []string) string {
	return func(key string, _ []string) string { return table + "|" + key + "|" + column }
}

func unbound(string, []string) string { return "" }

var encryptedColumns = []encryptedColumn{
	{table: "canonical_config_files", column: "content", key: "path", textKey: true, aad: boundToKey("canonical_config_files", "content")},
	{table: "config_revisions", column: "content", key: "id", aad: unbound},
	{table: "config_revisions", column: "previous_content", key: "id", aad: unbound},
	{table: "comments", column: "content", key: "id", textKey: true, aad: boundToKey("comments", "content")},
	{table: "acknowledgements", column: "comment", key: "id", textKey: true, aad: boundToKey("acknowledgements", "comment")},
	{table: "downtimes", column: "comment", key: "id", textKey: true, aad: boundToKey("downtimes", "comment")},
	{table: "contact_downtimes", column: "comment", key: "id", textKey: true, aad: boundToKey("contact_downtimes", "comment")},
	{table: "discovery_runs", column: "generated_cfg", key: "id", textKey: true, aad: unbound},
	{table: "discovery_runs", column: "results", key: "id", textKey: true, json: true, aad: unbound},
	{table: "audit_log", column: "details", key: "id", json: true, log: true, aad: unbound},
	{table: "config_drafts", column: "changes_json", key: "id", textKey: true, json: true, aad: boundToKey("config_drafts", "changes_json")},
	{table: "collector_runs", column: "details_json", key: "id", textKey: true, json: true, aad: boundToKey("collector_runs", "details")},
	{
		table: "config_snapshots", column: "raw_summary", key: "id", json: true, context: []string{"hash"},
		aad: func(_ string, c []string) string { return "config_snapshots|" + c[0] + "|raw_summary" },
	},
	{
		table: "state_history", column: "output", key: "id", context: []string{"host_name", "service_desc"}, outputs: true, log: true,
		aad: func(_ string, c []string) string { return "state_history|" + c[0] + "|" + c[1] + "|output" },
	},
}

// isEncrypted is the SQL condition that finds the encrypted values of the column.
func (c encryptedColumn) isEncrypted() string {
	value := c.column
	if c.json {
		value = c.column + "->>'_enc'"
	}
	return fmt.Sprintf("(%s LIKE 'enc:v1:%%' OR %s LIKE 'enc:v2:%%')", value, value)
}

// verifyEncryptionConfigured refuses to open a PostgreSQL database that already
// contains encrypted values when FUSHINBAN_DB_ENCRYPTION_KEY is missing.
func (s *Store) verifyEncryptionConfigured(ctx context.Context) error {
	if s.crypto.Enabled() {
		return nil
	}
	for _, c := range encryptedColumns {
		from := c.table
		if c.log {
			// It grows without limit: looking at all of it would delay the start.
			from = fmt.Sprintf("(SELECT * FROM %s ORDER BY id DESC LIMIT 1000) AS latest", c.table)
		}
		var found bool
		err := s.pool.QueryRow(ctx, fmt.Sprintf("SELECT EXISTS (SELECT 1 FROM %s WHERE %s)", from, c.isEncrypted())).Scan(&found)
		if err != nil {
			// Table may not exist yet before migrations run.
			continue
		}
		if found {
			return fmt.Errorf("database table %s.%s contains encrypted values, but %s is not set", c.table, c.column, cryptobox.EnvEncryptionKey)
		}
	}
	return nil
}

const reencryptBatch = 500

// ReencryptAll encrypts with the primary key all the values that are in clear or under a previous
// key, in every table. It may run while the services do: a value that changes in the meantime is
// never overwritten. Values that no key can read are left as they are, and reported at the end.
func (s *Store) ReencryptAll(ctx context.Context) (int64, error) {
	if !s.crypto.Enabled() {
		return 0, fmt.Errorf("%s is not configured", cryptobox.EnvEncryptionKey)
	}
	var updated int64
	var unreadable []string
	for _, c := range encryptedColumns {
		n, bad, err := s.reencryptColumn(ctx, c)
		updated += n
		unreadable = append(unreadable, bad...)
		if err != nil {
			return updated, fmt.Errorf("reencrypt %s.%s: %w", c.table, c.column, err)
		}
	}
	if len(unreadable) > 0 {
		shown := unreadable[:min(len(unreadable), 10)]
		return updated, fmt.Errorf("%d values are left as they were, because no configured key can read them: keep the previous keys in %s (%s)",
			len(unreadable), cryptobox.EnvPreviousEncryptionKeys, strings.Join(shown, ", "))
	}
	return updated, nil
}

type encryptedRow struct {
	key     string
	context []string
	value   string
}

func (s *Store) reencryptColumn(ctx context.Context, c encryptedColumn) (updated int64, unreadable []string, err error) {
	keyType := "bigint"
	if c.textKey {
		keyType = "text"
	}
	selected := fmt.Sprintf("SELECT %s::text, %s::text", c.key, c.column)
	for _, name := range c.context {
		selected += ", " + name
	}
	selected += " FROM " + c.table
	filter := ""
	if c.outputs && !s.encryptOutputs {
		filter = " AND " + c.isEncrypted()
	}
	// The table is named in ORDER BY because the key alone would mean the text that is selected.
	first := fmt.Sprintf("%s WHERE TRUE%s ORDER BY %s.%s LIMIT %d", selected, filter, c.table, c.key, reencryptBatch)
	next := fmt.Sprintf("%s WHERE %s > $1::text::%s%s ORDER BY %s.%s LIMIT %d", selected, c.key, keyType, filter, c.table, c.key, reencryptBatch)
	one := fmt.Sprintf("%s WHERE %s = $1::text::%s", selected, c.key, keyType)

	scan := func(row pgx.CollectableRow) (encryptedRow, error) {
		r := encryptedRow{context: make([]string, len(c.context))}
		dest := []any{&r.key, &r.value}
		for i := range r.context {
			dest = append(dest, &r.context[i])
		}
		return r, row.Scan(dest...)
	}
	read := func(query string, args ...any) ([]encryptedRow, error) {
		rows, err := s.pool.Query(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, scan)
	}

	batch, err := read(first)
	for {
		if err != nil {
			return updated, unreadable, err
		}
		for _, row := range batch {
			changed, rowErr := s.reencryptRow(ctx, c, keyType, row)
			// Someone wrote the value since it was read: start again from the new one.
			for attempt := 0; errors.Is(rowErr, errValueChanged) && attempt < 5; attempt++ {
				var again []encryptedRow
				if again, rowErr = read(one, row.key); rowErr != nil || len(again) == 0 {
					break
				}
				changed, rowErr = s.reencryptRow(ctx, c, keyType, again[0])
			}
			switch {
			case errors.Is(rowErr, cryptobox.ErrDecryptFailed):
				unreadable = append(unreadable, c.table+"."+c.column+" "+row.key)
			case rowErr != nil:
				return updated, unreadable, rowErr
			case changed:
				updated++
			}
		}
		if len(batch) < reencryptBatch {
			return updated, unreadable, nil
		}
		batch, err = read(next, batch[len(batch)-1].key)
	}
}

var errValueChanged = errors.New("the value changed while it was encrypted")

// reencryptRow replaces a value, unless it is already under the primary key.
func (s *Store) reencryptRow(ctx context.Context, c encryptedColumn, keyType string, row encryptedRow) (bool, error) {
	aad := c.aad(row.key, row.context)
	var sealed string
	if c.json {
		if s.crypto.IsCurrentJSON(json.RawMessage(row.value), aad) {
			return false, nil
		}
		plain, err := s.crypto.DecryptJSONWithAAD(json.RawMessage(row.value), aad)
		if err != nil {
			return false, err
		}
		enc, err := s.crypto.EncryptJSONWithAAD(plain, aad)
		if err != nil {
			return false, err
		}
		sealed = string(enc)
	} else {
		if s.crypto.IsCurrent(row.value, aad) {
			return false, nil
		}
		plain, err := s.crypto.DecryptWithAAD(row.value, aad)
		if err != nil {
			return false, err
		}
		if sealed, err = s.crypto.EncryptWithAAD(plain, aad); err != nil {
			return false, err
		}
	}
	if sealed == row.value {
		return false, nil // an empty value
	}
	valueType := "text"
	if c.json {
		valueType = "jsonb"
	}
	tag, err := s.pool.Exec(ctx, fmt.Sprintf("UPDATE %s SET %s = $2::text::%s WHERE %s = $1::text::%s AND %s = $3::text::%s",
		c.table, c.column, valueType, c.key, keyType, c.column, valueType), row.key, sealed, row.value)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return false, errValueChanged
	}
	return true, nil
}
