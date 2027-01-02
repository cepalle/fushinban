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
	// key is the primary key, a number unless textKey. When key2 is non-empty, (key, key2)
	// forms a composite text primary key (e.g. service_states (host_name, description)).
	key, key2 string
	textKey   bool
	json      bool
	// context are the columns that aad needs, apart from the key. aad is what the value is bound to.
	context []string
	aad     func(key, key2 string, context []string) string
	// legacyUnbound enables decrypting legacy enc:v2: rows that were encrypted before AAD binding
	// was added, upgrading them transparently to bound AAD during ReencryptAll.
	legacyUnbound bool
	// outputs tells that encryption is an option of its own: see FUSHINBAN_DB_ENCRYPT_OUTPUTS.
	outputs bool
	log     bool // grows with time
}

func boundToKey(table, column string) func(string, string, []string) string {
	return func(key, _ string, _ []string) string { return table + "|" + key + "|" + column }
}

func boundToCompositeKey(table, column string) func(string, string, []string) string {
	return func(k1, k2 string, _ []string) string { return table + "|" + k1 + "|" + k2 + "|" + column }
}

var encryptedColumns = []encryptedColumn{
	{table: "canonical_config_files", column: "content", key: "path", textKey: true, aad: boundToKey("canonical_config_files", "content")},
	{table: "config_revisions", column: "content", key: "id", aad: boundToKey("config_revisions", "content"), legacyUnbound: true},
	{table: "config_revisions", column: "previous_content", key: "id", aad: boundToKey("config_revisions", "previous_content"), legacyUnbound: true},
	{table: "comments", column: "content", key: "id", textKey: true, aad: boundToKey("comments", "content")},
	{table: "acknowledgements", column: "comment", key: "id", textKey: true, aad: boundToKey("acknowledgements", "comment")},
	{table: "downtimes", column: "comment", key: "id", textKey: true, aad: boundToKey("downtimes", "comment")},
	{table: "contact_downtimes", column: "comment", key: "id", textKey: true, aad: boundToKey("contact_downtimes", "comment")},
	{table: "recurring_downtimes", column: "comment", key: "id", textKey: true, aad: boundToKey("recurring_downtimes", "comment")},
	{table: "host_states", column: "ack_comment", key: "name", textKey: true, aad: boundToKey("host_states", "ack_comment")},
	{table: "service_states", column: "ack_comment", key: "host_name", key2: "description", textKey: true, aad: boundToCompositeKey("service_states", "ack_comment")},
	{table: "oidc_states", column: "code_verifier", key: "state", textKey: true, aad: boundToKey("oidc_states", "code_verifier")},
	{table: "discovery_runs", column: "generated_cfg", key: "id", textKey: true, aad: boundToKey("discovery_runs", "generated_cfg"), legacyUnbound: true},
	{table: "discovery_runs", column: "results", key: "id", textKey: true, json: true, aad: boundToKey("discovery_runs", "results"), legacyUnbound: true},
	{table: "audit_log", column: "details", key: "id", json: true, log: true, aad: boundToKey("audit_log", "details"), legacyUnbound: true},
	{table: "config_drafts", column: "changes_json", key: "id", textKey: true, json: true, aad: boundToKey("config_drafts", "changes_json")},
	{table: "collector_runs", column: "details_json", key: "id", textKey: true, json: true, aad: boundToKey("collector_runs", "details")},
	{
		table: "config_snapshots", column: "raw_summary", key: "id", json: true, context: []string{"hash"},
		aad: func(_, _ string, c []string) string { return "config_snapshots|" + c[0] + "|raw_summary" },
	},
	{
		table: "state_history", column: "output", key: "id", context: []string{"host_name", "service_desc"}, outputs: true, log: true,
		aad: func(_, _ string, c []string) string { return "state_history|" + c[0] + "|" + c[1] + "|output" },
	},
}

// isEncrypted is the SQL condition that finds the encrypted values of the column.
func (c encryptedColumn) isEncrypted() string {
	if c.json {
		return fmt.Sprintf("(jsonb_typeof(%s) = 'object' AND %s ? '_enc' AND (%s - '_enc') = '{}'::jsonb AND (%s->>'_enc' LIKE 'enc:v1:%%' OR %s->>'_enc' LIKE 'enc:v2:%%'))",
			c.column, c.column, c.column, c.column, c.column)
	}
	return fmt.Sprintf("(%s LIKE 'enc:v1:%%' OR %s LIKE 'enc:v2:%%')", c.column, c.column)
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
	key2    string
	context []string
	value   string
}

func (r encryptedRow) label() string {
	if r.key2 != "" {
		return r.key + "/" + r.key2
	}
	return r.key
}

func (s *Store) reencryptColumn(ctx context.Context, c encryptedColumn) (updated int64, unreadable []string, err error) {
	keyType := "bigint"
	if c.textKey {
		keyType = "text"
	}
	composite := c.key2 != ""
	var selected string
	if composite {
		selected = fmt.Sprintf("SELECT %s::text, %s::text, %s::text", c.key, c.key2, c.column)
	} else {
		selected = fmt.Sprintf("SELECT %s::text, %s::text", c.key, c.column)
	}
	for _, name := range c.context {
		selected += ", " + name
	}
	selected += " FROM " + c.table
	filter := ""
	if c.outputs && !s.encryptOutputs {
		filter = " AND " + c.isEncrypted()
	}

	var first, next, one string
	if composite {
		orderBy := fmt.Sprintf("ORDER BY %s.%s, %s.%s", c.table, c.key, c.table, c.key2)
		first = fmt.Sprintf("%s WHERE TRUE%s %s LIMIT %d", selected, filter, orderBy, reencryptBatch)
		next = fmt.Sprintf("%s WHERE (%s, %s) > ($1::text, $2::text)%s %s LIMIT %d", selected, c.key, c.key2, filter, orderBy, reencryptBatch)
		one = fmt.Sprintf("%s WHERE %s = $1::text AND %s = $2::text", selected, c.key, c.key2)
	} else {
		// The table is named in ORDER BY because the key alone would mean the text that is selected.
		first = fmt.Sprintf("%s WHERE TRUE%s ORDER BY %s.%s LIMIT %d", selected, filter, c.table, c.key, reencryptBatch)
		next = fmt.Sprintf("%s WHERE %s > $1::text::%s%s ORDER BY %s.%s LIMIT %d", selected, c.key, keyType, filter, c.table, c.key, reencryptBatch)
		one = fmt.Sprintf("%s WHERE %s = $1::text::%s", selected, c.key, keyType)
	}

	scan := func(row pgx.CollectableRow) (encryptedRow, error) {
		r := encryptedRow{context: make([]string, len(c.context))}
		var dest []any
		if composite {
			dest = []any{&r.key, &r.key2, &r.value}
		} else {
			dest = []any{&r.key, &r.value}
		}
		for i := range r.context {
			dest = append(dest, &r.context[i])
		}
		return r, row.Scan(dest...)
	}
	read := func(query string, args ...any) ([]encryptedRow, error) {
		rows, err := s.pool.Query(ctx, query, args...)
		if err != nil {
			return nil, mapPGError(err)
		}
		out, err := pgx.CollectRows(rows, scan)
		return out, mapPGError(err)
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
				if composite {
					again, rowErr = read(one, row.key, row.key2)
				} else {
					again, rowErr = read(one, row.key)
				}
				if rowErr != nil || len(again) == 0 {
					break
				}
				changed, rowErr = s.reencryptRow(ctx, c, keyType, again[0])
			}
			switch {
			case errors.Is(rowErr, cryptobox.ErrDecryptFailed):
				unreadable = append(unreadable, c.table+"."+c.column+" "+row.label())
			case rowErr != nil:
				return updated, unreadable, rowErr
			case changed:
				updated++
			}
		}
		if len(batch) < reencryptBatch {
			return updated, unreadable, nil
		}
		last := batch[len(batch)-1]
		if composite {
			batch, err = read(next, last.key, last.key2)
		} else {
			batch, err = read(next, last.key)
		}
	}
}

var errValueChanged = errors.New("the value changed while it was encrypted")

// reencryptRow replaces a value, unless it is already under the primary key and bound to aad.
func (s *Store) reencryptRow(ctx context.Context, c encryptedColumn, keyType string, row encryptedRow) (bool, error) {
	aad := c.aad(row.key, row.key2, row.context)
	var sealed string
	if c.json {
		if s.crypto.IsCurrentJSON(json.RawMessage(row.value), aad) {
			return false, nil
		}
		var (
			plain json.RawMessage
			err   error
		)
		if c.legacyUnbound {
			plain, err = s.crypto.DecryptJSONWithAADOrLegacy(json.RawMessage(row.value), aad)
		} else {
			plain, err = s.crypto.DecryptJSONWithAAD(json.RawMessage(row.value), aad)
		}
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
		var (
			plain string
			err   error
		)
		if c.legacyUnbound {
			plain, err = s.crypto.DecryptWithAADOrLegacy(row.value, aad)
		} else {
			plain, err = s.crypto.DecryptWithAAD(row.value, aad)
		}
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
	var (
		tag interface{ RowsAffected() int64 }
		err error
	)
	if c.key2 != "" {
		tag, err = s.pool.Exec(ctx, fmt.Sprintf("UPDATE %s SET %s = $3::text::%s WHERE %s = $1::text AND %s = $2::text AND %s = $4::text::%s",
			c.table, c.column, valueType, c.key, c.key2, c.column, valueType), row.key, row.key2, sealed, row.value)
	} else {
		tag, err = s.pool.Exec(ctx, fmt.Sprintf("UPDATE %s SET %s = $2::text::%s WHERE %s = $1::text::%s AND %s = $3::text::%s",
			c.table, c.column, valueType, c.key, keyType, c.column, valueType), row.key, sealed, row.value)
	}
	if err != nil {
		return false, mapPGError(err)
	}
	if tag.RowsAffected() == 0 {
		return false, errValueChanged
	}
	return true, nil
}
