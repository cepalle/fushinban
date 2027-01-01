// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/outputcodec"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
	"github.com/cepalle/fushinban/internal/store/storetest"
)

func TestPostgresStore_SQLSchemaConsistency(t *testing.T) {
	placeholderRe := regexp.MustCompile(`\$\d+`)

	splitTopLevelCols := func(s string) []string {
		var cols []string
		depth := 0
		start := 0
		for i := 0; i < len(s); i++ {
			switch s[i] {
			case '(':
				depth++
			case ')':
				depth--
			case ',':
				if depth == 0 {
					cols = append(cols, strings.TrimSpace(s[start:i]))
					start = i + 1
				}
			}
		}
		if tail := strings.TrimSpace(s[start:]); tail != "" {
			cols = append(cols, tail)
		}
		return cols
	}

	checkSplit := func(name, hotSQL, metaSQL, selectCols string, expectedSelect, expectedHot, expectedMeta int, metaCols []string) {
		t.Helper()
		cols := splitTopLevelCols(selectCols)
		if len(cols) != expectedSelect {
			t.Fatalf("%s selectCols has %d columns, want %d", name, len(cols), expectedSelect)
		}
		distinctPlaceholders := func(sql string) int {
			seen := make(map[string]struct{})
			for _, m := range placeholderRe.FindAllString(sql, -1) {
				seen[m] = struct{}{}
			}
			for i := 1; i <= len(seen); i++ {
				if _, ok := seen[fmt.Sprintf("$%d", i)]; !ok {
					t.Fatalf("%s SQL placeholder sequence missing $%d (seen=%d)", name, i, len(seen))
				}
			}
			return len(seen)
		}
		if got := distinctPlaceholders(hotSQL); got != expectedHot {
			t.Fatalf("%s hot upsert has %d distinct placeholders, want %d", name, got, expectedHot)
		}
		if got := distinctPlaceholders(metaSQL); got != expectedMeta {
			t.Fatalf("%s metadata upsert has %d distinct placeholders, want %d", name, got, expectedMeta)
		}
		for _, wantCol := range metaCols {
			colRe := regexp.MustCompile(`\b` + regexp.QuoteMeta(wantCol) + `\b`)
			if colRe.MatchString(hotSQL) {
				t.Fatalf("%s hot upsert must not reference cold column %s", name, wantCol)
			}
			if !strings.Contains(metaSQL, wantCol) || !strings.Contains(metaSQL, "EXCLUDED."+wantCol) {
				t.Fatalf("%s metadata upsert missing %s", name, wantCol)
			}
			if !strings.Contains(selectCols, wantCol) {
				t.Fatalf("%s selectCols missing %s", name, wantCol)
			}
		}
		if strings.Contains(hotSQL, "OR EXCLUDED.brok_seq = 0") {
			t.Fatalf("%s hot upsert must not contain OR EXCLUDED.brok_seq = 0 loophole", name)
		}
		for _, fenceCol := range []string{"scheduler_epoch", "brok_seq"} {
			if !strings.Contains(hotSQL, fenceCol) {
				t.Fatalf("%s hot upsert missing fencing column %s", name, fenceCol)
			}
		}
		if !strings.Contains(hotSQL, "WHERE EXCLUDED.scheduler_epoch >") {
			t.Fatalf("%s hot upsert missing monotonic fencing WHERE guard", name)
		}
	}

	checkSplit("host", hostHotUpsertSQL, hostMetadataUpsertSQL, hostSelectCols, 69, 57, 17,
		[]string{"display_name", "alias", "address", "host_groups", "parents", "check_command", "event_handler", "event_handler_enabled", "notes", "notes_url", "action_url", "icon_image", "icon_image_alt", "coords_2d", "custom_vars"})
	checkSplit("service", serviceHotUpsertSQL, serviceMetadataUpsertSQL, serviceSelectCols, 69, 60, 16,
		[]string{"display_name", "service_groups", "bp_rule", "check_command", "event_handler", "event_handler_enabled", "notes", "notes_url", "action_url", "icon_image", "icon_image_alt", "coords_2d", "custom_vars"})
	if got := len(splitTopLevelCols(hostListSelectCols)); got != 69 {
		t.Fatalf("hostListSelectCols has %d columns, want 69", got)
	}
	if got := len(splitTopLevelCols(serviceListSelectCols)); got != 69 {
		t.Fatalf("serviceListSelectCols has %d columns, want 69", got)
	}
	for _, col := range []string{"long_output_dict_id", "long_output_blob", "long_output_sha256"} {
		colRe := regexp.MustCompile(`\b` + regexp.QuoteMeta(col) + `\b`)
		if !colRe.MatchString(hostHotUpsertSQL) || !colRe.MatchString(hostSelectCols) {
			t.Fatalf("host hot upsert / selectCols missing %s", col)
		}
		if !colRe.MatchString(serviceHotUpsertSQL) || !colRe.MatchString(serviceSelectCols) {
			t.Fatalf("service hot upsert / selectCols missing %s", col)
		}
		if colRe.MatchString(hostMetadataUpsertSQL) || colRe.MatchString(serviceMetadataUpsertSQL) {
			t.Fatalf("metadata upsert must not reference hot mutualization column %s", col)
		}
	}
	for _, omitted := range []string{"hs.long_output,", "hs.long_output_dict_id", "hs.long_output_blob"} {
		if strings.Contains(hostListSelectCols, omitted) {
			t.Fatalf("hostListSelectCols must omit %q", omitted)
		}
	}
	for _, omitted := range []string{"ss.long_output,", "ss.long_output_dict_id", "ss.long_output_blob"} {
		if strings.Contains(serviceListSelectCols, omitted) {
			t.Fatalf("serviceListSelectCols must omit %q", omitted)
		}
	}
	if !strings.Contains(hostListSelectCols, "hs.long_output_sha256") || !strings.Contains(serviceListSelectCols, "ss.long_output_sha256") {
		t.Fatal("list select cols must retain long_output_sha256")
	}
	for _, wantCol := range []string{"has_bp_rule", "bp_explanation"} {
		if !strings.Contains(serviceHotUpsertSQL, wantCol) {
			t.Fatalf("serviceHotUpsertSQL missing %s", wantCol)
		}
	}
	if strings.Contains(serviceMetadataUpsertSQL, "bp_explanation") || !strings.Contains(serviceSelectCols, "ss.bp_explanation") {
		t.Fatal("service bp_explanation must not be written to service_metadata and must be read from ss.bp_explanation")
	}
	if !strings.Contains(hostHotUpsertReturningSQL, "RETURNING (xmax = 0)") || !strings.Contains(serviceHotUpsertReturningSQL, "RETURNING (xmax = 0)") {
		t.Fatal("brok batch hot upserts must use RETURNING (xmax = 0)")
	}
}

func TestCompactOversizedEnvelope_OriginAndUTF8(t *testing.T) {
	longSource := strings.Repeat("é", 200)
	longType := strings.Repeat("ж", 100)
	payload, err := json.Marshal(map[string]any{
		"origin": "broker-east-1",
		"events": []map[string]any{
			{"type": longType, "source": longSource},
		},
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	compacted := compactOversizedEnvelope(payload)
	var env struct {
		Origin string `json:"origin"`
		Events []struct {
			Type      string    `json:"type"`
			Source    string    `json:"source"`
			Timestamp time.Time `json:"timestamp"`
			Data      struct {
				OriginalType string `json:"original_type"`
				Truncated    bool   `json:"truncated"`
			} `json:"data"`
		} `json:"events"`
	}
	if err := json.Unmarshal([]byte(compacted), &env); err != nil {
		t.Fatalf("unmarshal compacted envelope: %v (raw=%s)", err, compacted)
	}
	if env.Origin != "broker-east-1" {
		t.Fatalf("origin = %q, want broker-east-1", env.Origin)
	}
	if len(env.Events) != 1 || env.Events[0].Type != "resync_object" || !env.Events[0].Data.Truncated {
		t.Fatalf("unexpected resync event: %+v", env)
	}
	if env.Events[0].Timestamp.IsZero() {
		t.Fatal("expected non-zero timestamp in compacted envelope")
	}
	if gotRunes := len([]rune(env.Events[0].Source)); gotRunes != 128 {
		t.Fatalf("source runes = %d, want 128", gotRunes)
	}
	if gotRunes := len([]rune(env.Events[0].Data.OriginalType)); gotRunes != 64 {
		t.Fatalf("original_type runes = %d, want 64", gotRunes)
	}

	invalid := store.SanitizeTruncateUTF8Runes("ab\xff\xfecd", 5)
	if invalid != "ab\uFFFD\uFFFDc" {
		t.Fatalf("SanitizeTruncateUTF8Runes invalid = %q", invalid)
	}
}

func TestMigration0007_StaticChecks(t *testing.T) {
	b, err := fs.ReadFile(migrationsFS, "migrations/0007_review_hardening.sql")
	if err != nil {
		t.Fatalf("ReadFile 0007: %v", err)
	}
	sql := string(b)
	if strings.Contains(strings.ToLower(sql), "isfinite(") {
		t.Fatal("0007 migration must not use PostgreSQL-invalid isfinite()")
	}
	for _, want := range []string{
		"bp_explanation",
		"service_hot_states",
		"session_exp",
		"claimed_by",
		"claimed_until",
		"idx_notification_outbox_pending_host",
		"DROP INDEX IF EXISTS idx_host_states_name_trgm",
		"DROP INDEX IF EXISTS idx_service_states_host_trgm",
		"DROP INDEX IF EXISTS idx_service_states_desc_trgm",
		"idx_host_metadata_name_trgm",
		"idx_service_metadata_host_trgm",
		"idx_service_metadata_desc_trgm",
		"WHERE is_problem = TRUE AND state IN (1, 2)",
		"WHERE is_problem = TRUE AND state IN (1, 2, 3)",
		"USING gin (parents jsonb_ops)",
		"idx_perfdata_metric_catalog_last_seen",
		"idx_downtimes_prune",
		"idx_contact_downtimes_prune",
		"idx_acknowledgements_prune",
		"idx_notification_outbox_prune",
		"value <> 'NaN'::float8 AND value <> 'Infinity'::float8 AND value <> '-Infinity'::float8",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("0007 migration missing expected snippet %q", want)
		}
	}
}

func TestMigration0010_StaticChecks(t *testing.T) {
	b, err := fs.ReadFile(migrationsFS, "migrations/0010_output_mutualization.sql")
	if err != nil {
		t.Fatalf("ReadFile 0010: %v", err)
	}
	sql := string(b)
	for _, want := range []string{
		"CREATE TABLE IF NOT EXISTS output_dictionaries",
		"dict_id",
		"family_key",
		"CHECK (kind IN ('zstd', 'raw'))",
		"content_sha256",
		"dict_bytes",
		"sample_count",
		"idx_output_dictionaries_family_created",
		"ALTER TABLE host_states",
		"ALTER TABLE service_states",
		"long_output_dict_id",
		"long_output_blob",
		"long_output_sha256",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("0010 migration missing expected snippet %q", want)
		}
	}
}

func TestBrokBatchCoalescing_LongOutput(t *testing.T) {
	plain := strings.Repeat("check-plugin-line host=web-01 status=ok metric=123\n", 40)
	plainHash := outputcodec.SHA256Hex(plain)
	otherHash := outputcodec.SHA256Hex(plain + "delta")
	blob1 := []byte("zstd-blob-1")
	blob2 := []byte("zstd-blob-2")

	hostPayload := func(name, longOut string) json.RawMessage {
		raw, err := json.Marshal(domain.HostStatus{Name: name, LongOutput: longOut})
		if err != nil {
			t.Fatalf("marshal host: %v", err)
		}
		return raw
	}
	svcPayload := func(host, desc, longOut string) json.RawMessage {
		raw, err := json.Marshal(domain.ServiceStatus{HostName: host, Description: desc, LongOutput: longOut})
		if err != nil {
			t.Fatalf("marshal service: %v", err)
		}
		return raw
	}

	st := &brokBatchState{
		hosts: make(map[string]fencedHost),
		svcs:  make(map[domain.ServiceKey]fencedService),
	}

	// Host: zstd -> unchanged -> unchanged retains blob1.
	if err := st.recordHostBrok(domain.Brok{Seq: 1, Type: domain.BrokHostStatus, Payload: hostPayload("h-chain", ""), LongOutputMode: domain.BrokLongOutputZstd, LongOutputDictID: 40001, LongOutputSHA256: plainHash, LongOutputBlob: blob1}, 1); err != nil {
		t.Fatal(err)
	}
	if err := st.recordHostBrok(domain.Brok{Seq: 2, Type: domain.BrokHostStatus, Payload: hostPayload("h-chain", ""), LongOutputMode: domain.BrokLongOutputUnchanged, LongOutputSHA256: plainHash}, 2); err != nil {
		t.Fatal(err)
	}
	if err := st.recordHostBrok(domain.Brok{Seq: 3, Type: domain.BrokHostStatus, Payload: hostPayload("h-chain", ""), LongOutputMode: domain.BrokLongOutputUnchanged, LongOutputSHA256: plainHash}, 3); err != nil {
		t.Fatal(err)
	}
	if got := st.hosts["h-chain"]; got.seq != 3 || got.pre == nil || got.pre.mode != domain.BrokLongOutputZstd || got.pre.dictID != 40001 || !bytes.Equal(got.pre.blob, blob1) {
		t.Fatalf("h-chain unexpected coalesced entry: %+v", got)
	}

	// Host: plaintext -> unchanged with matching hash retains plaintext.
	if err := st.recordHostBrok(domain.Brok{Seq: 1, Type: domain.BrokHostStatus, Payload: hostPayload("h-plain", plain)}, 1); err != nil {
		t.Fatal(err)
	}
	if err := st.recordHostBrok(domain.Brok{Seq: 2, Type: domain.BrokHostStatus, Payload: hostPayload("h-plain", ""), LongOutputMode: domain.BrokLongOutputUnchanged, LongOutputSHA256: plainHash}, 2); err != nil {
		t.Fatal(err)
	}
	if got := st.hosts["h-plain"]; got.seq != 2 || got.pre != nil || got.status.LongOutput != plain {
		t.Fatalf("h-plain unexpected coalesced entry: seq=%d pre=%+v len=%d", got.seq, got.pre, len(got.status.LongOutput))
	}

	// Host: zstd -> unchanged with DIFFERENT hash must return ErrLongOutputDesync (never masked).
	if err := st.recordHostBrok(domain.Brok{Seq: 1, Type: domain.BrokHostStatus, Payload: hostPayload("h-mismatch", ""), LongOutputMode: domain.BrokLongOutputZstd, LongOutputSHA256: plainHash, LongOutputBlob: blob1}, 1); err != nil {
		t.Fatal(err)
	}
	if err := st.recordHostBrok(domain.Brok{Seq: 2, Type: domain.BrokHostStatus, Payload: hostPayload("h-mismatch", ""), LongOutputMode: domain.BrokLongOutputUnchanged, LongOutputSHA256: otherHash}, 2); !errors.Is(err, store.ErrLongOutputDesync) {
		t.Fatalf("h-mismatch expected ErrLongOutputDesync, got %v", err)
	}

	// Host: zstd -> clear empties pre and LongOutput; subsequent unchanged(plainHash) fails with ErrLongOutputDesync.
	if err := st.recordHostBrok(domain.Brok{Seq: 1, Type: domain.BrokHostStatus, Payload: hostPayload("h-clear", ""), LongOutputMode: domain.BrokLongOutputZstd, LongOutputSHA256: plainHash, LongOutputBlob: blob1}, 1); err != nil {
		t.Fatal(err)
	}
	if err := st.recordHostBrok(domain.Brok{Seq: 2, Type: domain.BrokHostStatus, Payload: hostPayload("h-clear", "")}, 2); err != nil {
		t.Fatal(err)
	}
	if got := st.hosts["h-clear"]; got.pre != nil || got.status.LongOutput != "" {
		t.Fatalf("h-clear expected empty state, got pre=%+v long=%q", got.pre, got.status.LongOutput)
	}
	if err := st.recordHostBrok(domain.Brok{Seq: 3, Type: domain.BrokHostStatus, Payload: hostPayload("h-clear", ""), LongOutputMode: domain.BrokLongOutputUnchanged, LongOutputSHA256: plainHash}, 3); !errors.Is(err, store.ErrLongOutputDesync) {
		t.Fatalf("h-clear->unchanged expected ErrLongOutputDesync, got %v", err)
	}

	// Service: zstd -> zstd keeps newer blob; lower seq ignored.
	sk := domain.ServiceKey{HostName: "web-01", Description: "HTTP"}
	if err := st.recordServiceBrok(domain.Brok{Seq: 1, Type: domain.BrokServiceStatus, Payload: svcPayload("web-01", "HTTP", ""), LongOutputMode: domain.BrokLongOutputZstd, LongOutputSHA256: plainHash, LongOutputBlob: blob1}, 1); err != nil {
		t.Fatal(err)
	}
	if err := st.recordServiceBrok(domain.Brok{Seq: 3, Type: domain.BrokServiceStatus, Payload: svcPayload("web-01", "HTTP", ""), LongOutputMode: domain.BrokLongOutputZstd, LongOutputSHA256: otherHash, LongOutputBlob: blob2}, 3); err != nil {
		t.Fatal(err)
	}
	if err := st.recordServiceBrok(domain.Brok{Seq: 2, Type: domain.BrokServiceStatus, Payload: svcPayload("web-01", "HTTP", ""), LongOutputMode: domain.BrokLongOutputUnchanged, LongOutputSHA256: plainHash}, 2); err != nil {
		t.Fatal(err)
	}
	if err := st.recordServiceBrok(domain.Brok{Seq: 4, Type: domain.BrokServiceStatus, Payload: svcPayload("web-01", "HTTP", ""), LongOutputMode: domain.BrokLongOutputUnchanged, LongOutputSHA256: otherHash}, 4); err != nil {
		t.Fatal(err)
	}
	if got := st.svcs[sk]; got.seq != 4 || got.pre == nil || got.pre.mode != domain.BrokLongOutputZstd || !bytes.Equal(got.pre.blob, blob2) || got.pre.sha256 != otherHash {
		t.Fatalf("service coalescing mismatch: %+v", got)
	}
}

func TestEncodeLongOutputForWrite_AndNilClose(t *testing.T) {
	ctx := context.Background()

	// Zero-value Store must be safe to Close and encode with nil codec.
	empty := &Store{}
	empty.Close()

	codec, err := outputcodec.NewCodec(outputcodec.CodecOptions{TrainMinSamples: 64})
	if err != nil {
		t.Fatalf("NewCodec: %v", err)
	}
	s := &Store{outputCodec: codec}
	defer s.Close()

	// Empty string clears all columns.
	if p, id, blob, sha, unch, err := s.encodeLongOutputForWrite(ctx, "cmd:test", "", nil); err != nil || unch || p != "" || id != 0 || len(blob) != 0 || sha != "" {
		t.Fatalf("empty encode mismatch: p=%q id=%d blob=%d sha=%q unch=%v err=%v", p, id, len(blob), sha, unch, err)
	}

	// Short text stays plaintext with non-nil empty blob slice.
	short := "short detail"
	if p, id, blob, sha, unch, err := s.encodeLongOutputForWrite(ctx, "cmd:test", short, nil); err != nil || unch || p != short || id != 0 || blob == nil || len(blob) != 0 || sha != outputcodec.SHA256Hex(short) {
		t.Fatalf("short encode mismatch: p=%q id=%d blobNil=%v len=%d sha=%q unch=%v err=%v", p, id, blob == nil, len(blob), sha, unch, err)
	}

	// Unchanged sidecar returns isUnchanged=true with empty plaintext/blob and hash.
	wantSHA := outputcodec.SHA256Hex("sample")
	if p, id, blob, sha, unch, err := s.encodeLongOutputForWrite(ctx, "cmd:test", "ignored", &preEncodedLongOutput{mode: domain.BrokLongOutputUnchanged, sha256: wantSHA}); err != nil || !unch || p != "" || id != 0 || blob == nil || len(blob) != 0 || sha != wantSHA {
		t.Fatalf("unchanged encode mismatch: p=%q id=%d blobNil=%v sha=%q unch=%v err=%v", p, id, blob == nil, sha, unch, err)
	}

	// Corrupt non-Zstd blob is rejected with ErrValidation.
	if _, _, _, _, _, err := s.encodeLongOutputForWrite(ctx, "cmd:test", "", &preEncodedLongOutput{mode: domain.BrokLongOutputZstd, dictID: 54321, sha256: wantSHA, blob: []byte("opaque-not-zstd")}); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid zstd frame, got %v", err)
	}

	// Standalone zstd blob is upgraded to active family dictionary when available.
	fam := "cmd:check_upgrade"
	var samples [][]byte
	for i := range 12 {
		samples = append(samples, []byte(fmt.Sprintf("service check report node=%02d region=eu-west-1 ", i)+strings.Repeat("pool=primary status=OK latency_ms=1.23 queue_depth=0\n", 40)))
	}
	dict, err := outputcodec.TrainDictionary(fam, samples)
	if err != nil {
		t.Fatalf("TrainDictionary: %v", err)
	}
	if err := codec.RegisterDictionary(dict); err != nil {
		t.Fatalf("RegisterDictionary: %v", err)
	}
	target := string(samples[0])
	targetSHA := outputcodec.SHA256Hex(target)
	standaloneCodec, err := outputcodec.NewCodec(outputcodec.CodecOptions{})
	if err != nil {
		t.Fatalf("NewCodec standalone: %v", err)
	}
	defer standaloneCodec.Close()
	_, standaloneBlob, ok := standaloneCodec.Encode(fam, target)
	if !ok {
		t.Fatal("expected standalone compression to shrink target")
	}
	p, id, upgradedBlob, sha, unch, err := s.encodeLongOutputForWrite(ctx, fam, "", &preEncodedLongOutput{
		mode:   domain.BrokLongOutputZstd,
		dictID: 0,
		sha256: targetSHA,
		blob:   standaloneBlob,
	})
	if err != nil || unch || p != "" || id != dict.ID || sha != targetSHA || len(upgradedBlob) == 0 {
		t.Fatalf("expected standalone upgrade to dict %d, got p=%q id=%d len=%d sha=%q unch=%v err=%v", dict.ID, p, id, len(upgradedBlob), sha, unch, err)
	}
	decoded, err := codec.Decode(ctx, id, upgradedBlob)
	if err != nil || decoded != target {
		t.Fatalf("upgraded blob decode mismatch: err=%v eq=%v", err, decoded == target)
	}

	// Pre-encoded dictID > 0 matching cached family passes through untouched.
	if p2, id2, blob2, sha2, unch2, err2 := s.encodeLongOutputForWrite(ctx, fam, "", &preEncodedLongOutput{
		mode:   domain.BrokLongOutputZstd,
		dictID: dict.ID,
		sha256: targetSHA,
		blob:   upgradedBlob,
	}); err2 != nil || unch2 || p2 != "" || id2 != dict.ID || !bytes.Equal(blob2, upgradedBlob) || sha2 != targetSHA {
		t.Fatalf("dict passthrough mismatch: p=%q id=%d blobLen=%d sha=%q unch=%v err=%v", p2, id2, len(blob2), sha2, unch2, err2)
	}

	// Cross-family dictID is rejected with ErrValidation.
	if _, _, _, _, _, err := s.encodeLongOutputForWrite(ctx, "cmd:other_family", "", &preEncodedLongOutput{
		mode:   domain.BrokLongOutputZstd,
		dictID: dict.ID,
		sha256: targetSHA,
		blob:   upgradedBlob,
	}); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("expected ErrValidation for cross-family dict, got %v", err)
	}
}

func TestSeverityOrderingHelpers(t *testing.T) {
	if hostStateSeverity(domain.HostDown) <= hostStateSeverity(domain.HostUnreachable) ||
		hostStateSeverity(domain.HostUnreachable) <= hostStateSeverity(domain.HostUp) ||
		hostStateSeverity(domain.HostUp) <= hostStateSeverity(domain.HostPending) {
		t.Fatal("host severity ordering invariant violated")
	}
	if serviceStateSeverity(domain.ServiceCritical) <= serviceStateSeverity(domain.ServiceWarning) ||
		serviceStateSeverity(domain.ServiceWarning) <= serviceStateSeverity(domain.ServiceUnknown) ||
		serviceStateSeverity(domain.ServiceUnknown) <= serviceStateSeverity(domain.ServiceOK) ||
		serviceStateSeverity(domain.ServiceOK) <= serviceStateSeverity(domain.ServicePending) {
		t.Fatal("service severity ordering invariant violated")
	}
}

func TestSplitSQLStatements_EscapesAndBlockComments(t *testing.T) {
	script := `
		/* leading block comment */
		SELECT E'semi\;inside\'escape;still-string', foo$bar$baz;
		/* only comment; not a statement */
		SELECT $$dollar;quote$$;
		/* outer /* nested */ comment */
	`
	stmts := splitSQLStatements(script)
	if len(stmts) != 2 {
		t.Fatalf("expected 2 statements, got %d: %#v", len(stmts), stmts)
	}
	if !isCommentsOnly("/* a */ \n /* b /* c */ */ -- line\n") {
		t.Fatal("expected block+line comments to be treated as comments only")
	}
	if isCommentsOnly("/* a */ SELECT 1") {
		t.Fatal("expected statement after block comment not to be comments only")
	}
}

func TestStripJSONNullEscapesAndMustJSON(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{`{"a":"ok\u0000clean"}`, `{"a":"okclean"}`},
		{`{"a":"\\u0000"}`, `{"a":"\\u0000"}`},
		{`{"a":"\\\u0000"}`, `{"a":"\\"}`},
		{`{"a":"\\\\u0000"}`, `{"a":"\\\\u0000"}`},
		{`{"a":"no-null"}`, `{"a":"no-null"}`},
	}
	for _, tc := range cases {
		if got := stripJSONNullEscapes(tc.in); got != tc.want {
			t.Fatalf("stripJSONNullEscapes(%s) = %s, want %s", tc.in, got, tc.want)
		}
	}
	nanVal := math.NaN()
	gotMetrics := mustJSON([]domain.PerfMetric{
		{Label: "cpu", Value: math.Inf(1), Warn: &nanVal},
		{Label: "mem", Value: 42.5},
	}, "[]")
	if !strings.Contains(gotMetrics, `"label":"cpu"`) || !strings.Contains(gotMetrics, `"label":"mem"`) {
		t.Fatalf("mustJSON non-finite PerfMetric dropped entire slice: %s", gotMetrics)
	}
	if clampOutboxLimit(1000) != 1000 || clampOutboxLimit(1500) != 1000 || clampOutboxLimit(0) != 100 {
		t.Fatal("clampOutboxLimit invariant failed")
	}
}

func TestDSNHasParam(t *testing.T) {
	cases := []struct {
		dsn  string
		key  string
		want bool
	}{
		{"postgres://u:p@127.0.0.1:5432/db?pool_max_conns=8&sslmode=disable", "pool_max_conns", true},
		{"postgres://u:p@127.0.0.1:5432/db?sslmode=disable", "pool_max_conns", false},
		{"host=127.0.0.1 port=5432 dbname=fushinban pool_max_conns=12", "pool_max_conns", true},
		{"host=127.0.0.1 port=5432 dbname=fushinban", "pool_max_conns", false},
	}
	for _, tc := range cases {
		if got := dsnHasParam(tc.dsn, tc.key); got != tc.want {
			t.Fatalf("dsnHasParam(%q, %q) = %v, want %v", tc.dsn, tc.key, got, tc.want)
		}
	}
}

func TestMemoryStore_V2Methods(t *testing.T) {
	st := memory.New()
	defer st.Close()
	runV2StoreContractSuite(t, st, "mem-test-")
}

func TestMemoryStore_V3Methods(t *testing.T) {
	st := memory.New()
	defer st.Close()
	runV3StoreContractSuite(t, st, "mem-v3-")
}

func TestPostgresStore_Integration(t *testing.T) {
	dsn := os.Getenv("FUSHINBAN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("FUSHINBAN_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Re-run migrate to prove idempotency across all embedded migrations.
	if err := Migrate(ctx, st.pool); err != nil {
		t.Fatalf("idempotent Migrate: %v", err)
	}

	prefix := "pg-test-"
	// Reset rollup watermark so repeated integration test runs within the same hour remain deterministic.
	if _, err := st.pool.Exec(ctx, "DELETE FROM maintenance_runs"); err != nil {
		t.Fatalf("reset maintenance_runs: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM service_states WHERE host_name LIKE $1 OR scheduler_name = 'pg-test-sched'", prefix+"%")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM host_states WHERE name LIKE $1 OR scheduler_name = 'pg-test-sched'", prefix+"%")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM perfdata_points WHERE host_name LIKE $1", prefix+"%")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM perfdata_hourly WHERE host_name LIKE $1", prefix+"%")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM state_history WHERE host_name LIKE $1", prefix+"%")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM notifications WHERE host_name LIKE $1", prefix+"%")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM audit_log WHERE actor = 'tester' OR target LIKE $1", prefix+"%")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM downtimes WHERE id LIKE $1", prefix+"%")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM contact_downtimes WHERE id LIKE $1", prefix+"%")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM acknowledgements WHERE id LIKE $1", prefix+"%")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM comments WHERE id LIKE $1", prefix+"%")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM discovery_runs WHERE id LIKE $1", prefix+"%")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM config_revisions WHERE path LIKE $1", prefix+"%")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM users WHERE username LIKE $1", prefix+"%")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM maintenance_runs")
	})

	now := time.Now().UTC().Truncate(time.Microsecond)
	err = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name:                    prefix + "gw",
		Alias:                   "Test Gateway",
		Address:                 "10.10.0.1",
		Realm:                   "All",
		HostGroups:              []string{"core"},
		State:                   domain.HostDown,
		StateType:               domain.StateHard,
		Attempt:                 3,
		MaxAttempts:             3,
		Output:                  "CRITICAL - link down",
		BusinessImpact:          domain.ImpactHigh,
		EffectiveBusinessImpact: domain.ImpactCritical,
		IsProblem:               true,
		Impacts:                 []string{prefix + "child"},
		EventHandler:            "restart_gw",
		EventHandlerEnabled:     true,
		ActiveModulations:       []string{"night_bi", "maintenance_check"},
		LastCheck:               &now,
		ProblemStartedAt:        &now,
		UpdatedAt:               now,
	})
	if err != nil {
		t.Fatalf("UpsertHostStatus: %v", err)
	}

	got, err := st.GetHost(ctx, prefix+"gw")
	if err != nil || got.EffectiveBusinessImpact != domain.ImpactCritical || !got.IsProblem {
		t.Fatalf("GetHost mismatch: %+v err=%v", got, err)
	}
	if got.EventHandler != "restart_gw" || !got.EventHandlerEnabled || !reflect.DeepEqual(got.ActiveModulations, []string{"night_bi", "maintenance_check"}) {
		t.Fatalf("host v2 fields mismatch: handler=%q enabled=%v mods=%v", got.EventHandler, got.EventHandlerEnabled, got.ActiveModulations)
	}

	if err := st.InsertPerfdata(ctx, []domain.PerfdataPoint{
		{Time: now, HostName: prefix + "gw", ServiceDesc: "", Metric: "rtt", Value: 12.5, UOM: "ms"},
	}); err != nil {
		t.Fatalf("InsertPerfdata: %v", err)
	}
	pts, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: prefix + "gw", Metric: "rtt", From: now.Add(-time.Minute), To: now.Add(time.Minute),
	})
	if err != nil || len(pts) == 0 {
		t.Fatalf("QueryPerfdata failed: pts=%d err=%v", len(pts), err)
	}

	if err := st.AppendAudit(ctx, "tester", "TEST_ACTION", prefix+"gw", json.RawMessage(`{"ok":true}`)); err != nil {
		t.Fatalf("AppendAudit: %v", err)
	}
	audit, err := st.ListAudit(ctx, store.HistoryFilter{Limit: 5})
	if err != nil || len(audit) == 0 {
		t.Fatalf("ListAudit failed: %+v err=%v", audit, err)
	}

	ov, err := st.GetOverview(ctx)
	if err != nil || ov.TotalHosts < 1 {
		t.Fatalf("GetOverview failed: %+v err=%v", ov, err)
	}

	if err := st.SyncSchedulerState(ctx, "pg-test-sched",
		[]domain.HostStatus{{
			Name: prefix + "gw", Alias: "Test GW", Address: "10.10.0.1", Realm: "All", State: domain.HostUp,
			EventHandler: "restart_gw", EventHandlerEnabled: true, ActiveModulations: []string{"peak_bi"}, UpdatedAt: now,
		}},
		[]domain.ServiceStatus{{
			HostName: prefix + "gw", Description: "HTTP", DisplayName: "HTTP", Realm: "All", State: domain.ServiceOK,
			EventHandler: "restart_http", EventHandlerEnabled: true, ActiveModulations: []string{"soft_remap"}, UpdatedAt: now,
		}},
	); err != nil {
		t.Fatalf("SyncSchedulerState: %v", err)
	}

	gotSvc, err := st.GetService(ctx, prefix+"gw", "HTTP")
	if err != nil {
		t.Fatalf("GetService: %v", err)
	}
	if gotSvc.EventHandler != "restart_http" || !gotSvc.EventHandlerEnabled || !reflect.DeepEqual(gotSvc.ActiveModulations, []string{"soft_remap"}) {
		t.Fatalf("service v2 fields mismatch: handler=%q enabled=%v mods=%v", gotSvc.EventHandler, gotSvc.EventHandlerEnabled, gotSvc.ActiveModulations)
	}

	runV2StoreContractSuite(t, st, prefix)
	runV3StoreContractSuite(t, st, prefix)

	// Verify PostgreSQL UTF-8 / NUL-byte defense-in-depth across host, service, history, perfdata, comment, contact downtime & revision tables.
	rawWin1252WithNul := string([]byte{'O', 'K', ' ', '-', ' ', 'D', 'i', 's', 'q', 'u', 'e', ' ', 'C', ':', '\\', ' ', 'u', 't', 'i', 'l', 'i', 's', 0xE9, 0x00, ' ', '1', '0', 0x80})
	encHost := prefix + "enc-host"
	if err := st.UpsertHostStatus(ctx, domain.HostStatus{
		Name:      encHost,
		Alias:     rawWin1252WithNul,
		Address:   "10.99.0.1",
		Realm:     "All",
		State:     domain.HostUp,
		StateType: domain.StateHard,
		Output:    rawWin1252WithNul,
		Notes:     "Note\x00avec\x00NUL",
		CustomVars: map[string]string{
			"DESC": rawWin1252WithNul,
		},
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("UpsertHostStatus non-UTF8/NUL failed: %v", err)
	}
	gotEncHost, err := st.GetHost(ctx, encHost)
	if err != nil {
		t.Fatalf("GetHost encHost: %v", err)
	}
	if gotEncHost.Output != `OK - Disque C:\ utilisé 10€` || gotEncHost.Notes != "NoteavecNUL" {
		t.Fatalf("unexpected sanitized PG host fields: out=%q notes=%q", gotEncHost.Output, gotEncHost.Notes)
	}
	if err := st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectHost, HostName: encHost, State: "UP", StateType: domain.StateHard, Attempt: 1,
		Output: rawWin1252WithNul, OccurredAt: now,
	}); err != nil {
		t.Fatalf("AppendStateHistory non-UTF8/NUL failed: %v", err)
	}
	if err := st.InsertPerfdata(ctx, []domain.PerfdataPoint{
		{Time: now, HostName: encHost, ServiceDesc: "", Metric: string([]byte{'u', 't', 'i', 'l', 'i', 's', 0xE9, 0x00}), Value: 55.5, UOM: "%"},
	}); err != nil {
		t.Fatalf("InsertPerfdata non-UTF8/NUL failed: %v", err)
	}
	if err := st.UpsertComment(ctx, domain.Comment{
		ID: prefix + "cmt-enc", ObjectType: domain.ObjectHost, HostName: encHost, Author: "ops",
		Content: rawWin1252WithNul, Persistent: true, CreatedAt: now,
	}); err != nil {
		t.Fatalf("UpsertComment non-UTF8/NUL failed: %v", err)
	}
	if err := st.UpsertContactDowntime(ctx, domain.ContactDowntime{
		ID: prefix + "cd-enc", ContactName: "alice", Author: "ops", Comment: rawWin1252WithNul,
		StartTime: now, EndTime: now.Add(time.Hour), Active: true, CreatedAt: now,
	}); err != nil {
		t.Fatalf("UpsertContactDowntime non-UTF8/NUL failed: %v", err)
	}
	if _, err := st.SaveConfigRevision(ctx, domain.ConfigRevision{
		Path: prefix + "enc.cfg", Content: rawWin1252WithNul, Author: "ops", Message: rawWin1252WithNul, SHA256: "enc-sha", CreatedAt: now,
	}); err != nil {
		t.Fatalf("SaveConfigRevision non-UTF8/NUL failed: %v", err)
	}
	if err := st.AppendAudit(ctx, "tester", "ENC_TEST", encHost, json.RawMessage(`{"msg":"ok\u0000clean"}`)); err != nil {
		t.Fatalf("AppendAudit JSONB NUL escape failed: %v", err)
	}

	// Verify coalesced ApplyBroksBatch + pgx.CopyFrom (>= 8 perfdata points) path on real PostgreSQL 16.
	batchHost := prefix + "batch-host"
	h1Raw, _ := json.Marshal(domain.HostStatus{
		Name: batchHost, Alias: "v1", Address: "10.88.0.1", Realm: "All", State: domain.HostDown, StateType: domain.StateHard, Output: "first", UpdatedAt: now,
	})
	h2Raw, _ := json.Marshal(domain.HostStatus{
		Name: batchHost, Alias: "v2", Address: "10.88.0.1", Realm: "All", State: domain.HostUp, StateType: domain.StateHard, Output: "coalesced-latest", UpdatedAt: now,
	})
	copyPts := make([]domain.PerfdataPoint, 12)
	for i := range copyPts {
		copyPts[i] = domain.PerfdataPoint{
			Time: now.Add(-time.Duration(12-i) * time.Second), HostName: batchHost, ServiceDesc: "", Metric: "copy_metric", Value: float64(i * 10), UOM: "ms",
		}
	}
	perfRaw, _ := json.Marshal(domain.PerfdataBatchPayload{Points: copyPts})
	if err := st.ApplyBroksBatch(ctx, []domain.Brok{
		{Seq: 1, Type: domain.BrokHostStatus, Payload: h1Raw},
		{Seq: 2, Type: domain.BrokHostStatus, Payload: h2Raw},
		{Seq: 3, Type: domain.BrokPerfdata, Payload: perfRaw},
	}); err != nil {
		t.Fatalf("ApplyBroksBatch: %v", err)
	}
	gotBatchHost, err := st.GetHost(ctx, batchHost)
	if err != nil || gotBatchHost.Output != "coalesced-latest" || gotBatchHost.State != domain.HostUp {
		t.Fatalf("ApplyBroksBatch coalesced host mismatch: %+v err=%v", gotBatchHost, err)
	}
	gotCopyPts, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: batchHost, Metric: "copy_metric", From: now.Add(-time.Minute), To: now.Add(time.Minute),
	})
	if err != nil || len(gotCopyPts) != 12 {
		t.Fatalf("ApplyBroksBatch CopyFrom perfdata mismatch: len=%d err=%v", len(gotCopyPts), err)
	}

	// Verify audit_log TTL pruning on real PostgreSQL by backdating one test row.
	if err := st.AppendAudit(ctx, "tester", "OLD_AUDIT_TEST", prefix+"old-audit", json.RawMessage(`{"old":true}`)); err != nil {
		t.Fatalf("AppendAudit old: %v", err)
	}
	if _, err := st.pool.Exec(ctx, "UPDATE audit_log SET occurred_at = $1 WHERE target = $2", now.Add(-400*24*time.Hour), prefix+"old-audit"); err != nil {
		t.Fatalf("backdate audit_log: %v", err)
	}
	auditStats, err := st.RunRetentionMaintenance(ctx, store.DefaultRetentionPolicy())
	if err != nil {
		t.Fatalf("RunRetentionMaintenance default policy: %v", err)
	}
	if auditStats.PrunedLastRun < 1 {
		t.Fatalf("expected backdated audit_log row to be pruned, got PrunedLastRun=%d", auditStats.PrunedLastRun)
	}

	// Verify real cross-connection PostgreSQL LISTEN/NOTIFY across two independent Store pools.
	publisher, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("Open publisher store: %v", err)
	}
	defer publisher.Close()

	subCtx, cancelSub := context.WithCancel(ctx)
	defer cancelSub()
	received := make(chan []byte, 4)
	subDone := make(chan error, 1)
	go func() {
		subDone <- st.SubscribeEvents(subCtx, func(payload []byte) {
			received <- append([]byte(nil), payload...)
		})
	}()

	wantPayload := []byte(`{"type":"host_status","host":"` + prefix + `cross-conn"}`)
	deadline := time.Now().Add(5 * time.Second)
	var gotPayload []byte
	for time.Now().Before(deadline) {
		if err := publisher.PublishEvent(ctx, wantPayload); err != nil {
			t.Fatalf("cross-conn PublishEvent: %v", err)
		}
		select {
		case p := <-received:
			if bytes.Equal(p, wantPayload) {
				gotPayload = p
			}
		case <-time.After(100 * time.Millisecond):
		}
		if gotPayload != nil {
			break
		}
	}
	if !bytes.Equal(gotPayload, wantPayload) {
		t.Fatalf("cross-connection LISTEN/NOTIFY did not receive %q within deadline", string(wantPayload))
	}
	cancelSub()
	select {
	case err := <-subDone:
		if err != nil {
			t.Fatalf("SubscribeEvents returned unexpected error on cancel: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("SubscribeEvents did not exit cleanly after context cancel")
	}
}

func runV2StoreContractSuite(t *testing.T, st store.Store, prefix string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	// 1. User CRUD: CreateUser, GetUserByID, UpdateUser (empty + non-empty password), DeleteUser.
	created, err := st.CreateUser(ctx, store.User{
		Username:     prefix + "alice",
		PasswordHash: "hash-v1",
		Role:         "viewer",
		DisplayName:  "Alice V1",
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	byID, err := st.GetUserByID(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if byID.Username != created.Username || byID.PasswordHash != "hash-v1" || byID.Role != "viewer" {
		t.Fatalf("GetUserByID mismatch: %+v", byID)
	}

	// Update without password change (empty passwordHash keeps hash-v1).
	updated1, err := st.UpdateUser(ctx, created.ID, "operator", "Alice V2", "")
	if err != nil {
		t.Fatalf("UpdateUser (no pw): %v", err)
	}
	if updated1.Role != "operator" || updated1.DisplayName != "Alice V2" || updated1.PasswordHash != "hash-v1" {
		t.Fatalf("UpdateUser (no pw) mismatch: %+v", updated1)
	}

	// Update with password change.
	updated2, err := st.UpdateUser(ctx, created.ID, "admin", "Alice Admin", "hash-v2")
	if err != nil {
		t.Fatalf("UpdateUser (with pw): %v", err)
	}
	if updated2.Role != "admin" || updated2.DisplayName != "Alice Admin" || updated2.PasswordHash != "hash-v2" {
		t.Fatalf("UpdateUser (with pw) mismatch: %+v", updated2)
	}

	// Create a second admin before deleting created (sole-admin deletion is blocked by ErrLastAdmin).
	backupAdmin, err := st.CreateUser(ctx, store.User{
		Username:     prefix + "backup-admin",
		PasswordHash: "hash-backup",
		Role:         "admin",
		DisplayName:  "Backup Admin",
	})
	if err != nil {
		t.Fatalf("CreateUser backup admin: %v", err)
	}
	_ = backupAdmin

	if err := st.DeleteUser(ctx, created.ID); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}
	if err := st.DeleteUser(ctx, created.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("DeleteUser second time expected ErrNotFound, got %v", err)
	}
	if _, err := st.GetUserByID(ctx, created.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetUserByID after delete expected ErrNotFound, got %v", err)
	}
	if _, err := st.UpdateUser(ctx, created.ID, "viewer", "Ghost", ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("UpdateUser after delete expected ErrNotFound, got %v", err)
	}

	// 2. Discovery runs persistence.
	run1 := domain.DiscoveryRun{
		ID:          prefix + "run-1",
		Targets:     "127.0.0.1",
		Ports:       []int{22, 80},
		TriggeredBy: "admin",
		StartedAt:   now.Add(-2 * time.Minute),
		CompletedAt: now.Add(-1 * time.Minute),
		HostsFound:  1,
		Results: []domain.DiscoveryHostResult{
			{
				Address:          "127.0.0.1",
				Hostname:         "localhost",
				OpenPorts:        []int{80},
				HTTPTitle:        "Welcome",
				MatchedRules:     []string{"web-http"},
				HostTemplate:     "linux-server",
				SuggestedGroups:  []string{"web-servers"},
				SuggestedService: []string{"HTTP"},
			},
		},
		GeneratedCfg: "define host {\n    host_name localhost\n}\n",
	}
	run2 := domain.DiscoveryRun{
		ID:           prefix + "run-2",
		Targets:      "10.0.0.0/30",
		Ports:        []int{5432},
		TriggeredBy:  "operator",
		StartedAt:    now.Add(-30 * time.Second),
		CompletedAt:  now.Add(-25 * time.Second),
		HostsFound:   0,
		Results:      []domain.DiscoveryHostResult{},
		GeneratedCfg: "# no hosts\n",
	}
	if err := st.SaveDiscoveryRun(ctx, run1); err != nil {
		t.Fatalf("SaveDiscoveryRun run1: %v", err)
	}
	if err := st.SaveDiscoveryRun(ctx, run2); err != nil {
		t.Fatalf("SaveDiscoveryRun run2: %v", err)
	}
	runs, err := st.ListDiscoveryRuns(ctx, 10)
	if err != nil {
		t.Fatalf("ListDiscoveryRuns: %v", err)
	}
	var found1, found2 *domain.DiscoveryRun
	idx1, idx2 := -1, -1
	for i := range runs {
		switch runs[i].ID {
		case run1.ID:
			found1 = &runs[i]
			idx1 = i
		case run2.ID:
			found2 = &runs[i]
			idx2 = i
		}
	}
	if found1 == nil || found2 == nil {
		t.Fatalf("ListDiscoveryRuns missing saved runs: %+v", runs)
	}
	if idx2 > idx1 {
		t.Fatalf("expected newer run2 (idx %d) before older run1 (idx %d)", idx2, idx1)
	}
	if !reflect.DeepEqual(found1.Ports, []int{22, 80}) || len(found1.Results) != 1 || found1.Results[0].HTTPTitle != "Welcome" || found1.GeneratedCfg != run1.GeneratedCfg {
		t.Fatalf("DiscoveryRun run1 round-trip mismatch: %+v", found1)
	}
	limited, err := st.ListDiscoveryRuns(ctx, 1)
	if err != nil || len(limited) != 1 {
		t.Fatalf("ListDiscoveryRuns limit=1 failed: len=%d err=%v", len(limited), err)
	}

	// 3. Event handlers, active modulations & LoadRetention.
	hostA := prefix + "ret-a"
	hostB := prefix + "ret-b"
	if err := st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: hostA, Alias: "Ret A", Address: "10.0.1.1", Realm: "All",
		State: domain.HostDown, StateType: domain.StateHard,
		EventHandler: "eh-host-a", EventHandlerEnabled: true,
		ActiveModulations: []string{"mod-a1", "mod-a2"}, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("UpsertHostStatus hostA: %v", err)
	}
	if err := st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: hostB, Alias: "Ret B", Address: "10.0.1.2", Realm: "All",
		State: domain.HostUp, StateType: domain.StateHard, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("UpsertHostStatus hostB: %v", err)
	}
	if err := st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: hostA, Description: "API", DisplayName: "API", Realm: "All",
		State: domain.ServiceCritical, StateType: domain.StateHard,
		EventHandler: "eh-svc-a", EventHandlerEnabled: true,
		ActiveModulations: []string{"mod-svc-1"}, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("UpsertServiceStatus hostA/API: %v", err)
	}
	if err := st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: hostB, Description: "SSH", DisplayName: "SSH", Realm: "All",
		State: domain.ServiceOK, StateType: domain.StateHard, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("UpsertServiceStatus hostB/SSH: %v", err)
	}

	// Downtimes: active/unexpired, expired, cancelled, and hostB active.
	for _, d := range []domain.Downtime{
		{ID: prefix + "dt-active", ObjectType: domain.ObjectHost, HostName: hostA, Author: "ops", Comment: "maint", StartTime: now.Add(-time.Minute), EndTime: now.Add(time.Hour), Active: true, CreatedAt: now},
		{ID: prefix + "dt-expired", ObjectType: domain.ObjectHost, HostName: hostA, Author: "ops", Comment: "old", StartTime: now.Add(-2 * time.Hour), EndTime: now.Add(-time.Hour), Active: false, CreatedAt: now},
		{ID: prefix + "dt-cancelled", ObjectType: domain.ObjectHost, HostName: hostA, Author: "ops", Comment: "cancel", StartTime: now.Add(-time.Minute), EndTime: now.Add(time.Hour), Active: false, Cancelled: true, CreatedAt: now},
		{ID: prefix + "dt-other", ObjectType: domain.ObjectHost, HostName: hostB, Author: "ops", Comment: "other", StartTime: now.Add(-time.Minute), EndTime: now.Add(time.Hour), Active: true, CreatedAt: now},
	} {
		if err := st.UpsertDowntime(ctx, d); err != nil {
			t.Fatalf("UpsertDowntime %s: %v", d.ID, err)
		}
	}

	// Acknowledgements: active, inactive, expired, and hostB active.
	past := now.Add(-time.Minute)
	future := now.Add(time.Hour)
	for _, a := range []domain.Acknowledgement{
		{ID: prefix + "ack-active", ObjectType: domain.ObjectHost, HostName: hostA, Author: "ops", Comment: "investigating", Active: true, ExpiresAt: &future, CreatedAt: now},
		{ID: prefix + "ack-inactive", ObjectType: domain.ObjectHost, HostName: hostA, Author: "ops", Comment: "cleared", Active: false, CreatedAt: now},
		{ID: prefix + "ack-expired", ObjectType: domain.ObjectHost, HostName: hostA, Author: "ops", Comment: "expired", Active: true, ExpiresAt: &past, CreatedAt: now},
		{ID: prefix + "ack-other", ObjectType: domain.ObjectHost, HostName: hostB, Author: "ops", Comment: "other", Active: true, CreatedAt: now},
	} {
		if err := st.UpsertAcknowledgement(ctx, a); err != nil {
			t.Fatalf("UpsertAcknowledgement %s: %v", a.ID, err)
		}
	}

	// Comments.
	for _, c := range []domain.Comment{
		{ID: prefix + "cmt-a", ObjectType: domain.ObjectHost, HostName: hostA, Author: "ops", Content: "note-a", Persistent: true, CreatedAt: now},
		{ID: prefix + "cmt-b", ObjectType: domain.ObjectHost, HostName: hostB, Author: "ops", Content: "note-b", Persistent: true, CreatedAt: now},
	} {
		if err := st.UpsertComment(ctx, c); err != nil {
			t.Fatalf("UpsertComment %s: %v", c.ID, err)
		}
	}

	// Filtered LoadRetention for hostA only.
	snapA, err := st.LoadRetention(ctx, []string{hostA})
	if err != nil {
		t.Fatalf("LoadRetention(hostA): %v", err)
	}
	if len(snapA.Hosts) != 1 || snapA.Hosts[0].Name != hostA {
		t.Fatalf("LoadRetention(hostA) hosts mismatch: %+v", snapA.Hosts)
	}
	if snapA.Hosts[0].EventHandler != "eh-host-a" || !snapA.Hosts[0].EventHandlerEnabled || !reflect.DeepEqual(snapA.Hosts[0].ActiveModulations, []string{"mod-a1", "mod-a2"}) {
		t.Fatalf("LoadRetention(hostA) host v2 fields mismatch: %+v", snapA.Hosts[0])
	}
	if len(snapA.Services) != 1 || snapA.Services[0].Description != "API" || snapA.Services[0].EventHandler != "eh-svc-a" || !snapA.Services[0].EventHandlerEnabled || !reflect.DeepEqual(snapA.Services[0].ActiveModulations, []string{"mod-svc-1"}) {
		t.Fatalf("LoadRetention(hostA) services mismatch: %+v", snapA.Services)
	}
	if len(snapA.Downtimes) != 1 || snapA.Downtimes[0].ID != prefix+"dt-active" {
		t.Fatalf("LoadRetention(hostA) downtimes mismatch: %+v", snapA.Downtimes)
	}
	if len(snapA.Acknowledgements) != 1 || snapA.Acknowledgements[0].ID != prefix+"ack-active" {
		t.Fatalf("LoadRetention(hostA) acks mismatch: %+v", snapA.Acknowledgements)
	}
	if len(snapA.Comments) != 1 || snapA.Comments[0].ID != prefix+"cmt-a" {
		t.Fatalf("LoadRetention(hostA) comments mismatch: %+v", snapA.Comments)
	}

	// Unfiltered LoadRetention returns both hosts.
	snapAll, err := st.LoadRetention(ctx, nil)
	if err != nil {
		t.Fatalf("LoadRetention(all): %v", err)
	}
	seenHosts := map[string]bool{}
	for _, h := range snapAll.Hosts {
		seenHosts[h.Name] = true
	}
	if !seenHosts[hostA] || !seenHosts[hostB] {
		t.Fatalf("LoadRetention(all) missing expected hosts: %+v", seenHosts)
	}
	seenDT := map[string]bool{}
	for _, d := range snapAll.Downtimes {
		seenDT[d.ID] = true
	}
	if !seenDT[prefix+"dt-active"] || !seenDT[prefix+"dt-other"] || seenDT[prefix+"dt-expired"] || seenDT[prefix+"dt-cancelled"] {
		t.Fatalf("LoadRetention(all) downtimes filter mismatch: %+v", seenDT)
	}
}

func runV3StoreContractSuite(t *testing.T, st store.Store, prefix string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	// 1. ExtInfo fields roundtrip on host_states and service_states (Upsert, Get, LoadRetention).
	extHost := prefix + "ext-host"
	if err := st.UpsertHostStatus(ctx, domain.HostStatus{
		Name:         extHost,
		Alias:        "ExtInfo Host",
		Address:      "10.20.0.1",
		Realm:        "All",
		State:        domain.HostUp,
		StateType:    domain.StateHard,
		Notes:        "Core edge router",
		NotesURL:     "https://wiki.example.local/edge-router",
		ActionURL:    "https://grafana.example.local/d/edge",
		IconImage:    "router.svg",
		IconImageAlt: "Edge Router",
		Coords2D:     "120,240",
		UpdatedAt:    now,
	}); err != nil {
		t.Fatalf("UpsertHostStatus extHost: %v", err)
	}
	gotHost, err := st.GetHost(ctx, extHost)
	if err != nil {
		t.Fatalf("GetHost extHost: %v", err)
	}
	if gotHost.Notes != "Core edge router" ||
		gotHost.NotesURL != "https://wiki.example.local/edge-router" ||
		gotHost.ActionURL != "https://grafana.example.local/d/edge" ||
		gotHost.IconImage != "router.svg" ||
		gotHost.IconImageAlt != "Edge Router" ||
		gotHost.Coords2D != "120,240" {
		t.Fatalf("host ExtInfo mismatch: %+v", gotHost)
	}

	if err := st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName:     extHost,
		Description:  "HTTPS",
		DisplayName:  "HTTPS",
		Realm:        "All",
		State:        domain.ServiceOK,
		StateType:    domain.StateHard,
		Notes:        "Public TLS endpoint",
		NotesURL:     "https://wiki.example.local/https",
		ActionURL:    "https://grafana.example.local/d/https",
		IconImage:    "tls.svg",
		IconImageAlt: "TLS",
		Coords2D:     "140,260",
		UpdatedAt:    now,
	}); err != nil {
		t.Fatalf("UpsertServiceStatus extHost/HTTPS: %v", err)
	}
	gotSvc, err := st.GetService(ctx, extHost, "HTTPS")
	if err != nil {
		t.Fatalf("GetService extHost/HTTPS: %v", err)
	}
	if gotSvc.Notes != "Public TLS endpoint" ||
		gotSvc.NotesURL != "https://wiki.example.local/https" ||
		gotSvc.ActionURL != "https://grafana.example.local/d/https" ||
		gotSvc.IconImage != "tls.svg" ||
		gotSvc.IconImageAlt != "TLS" ||
		gotSvc.Coords2D != "140,260" {
		t.Fatalf("service ExtInfo mismatch: %+v", gotSvc)
	}

	// 2. ContactDowntimeStore CRUD + ApplyBrok + LoadRetention inclusion.
	alice := prefix + "contact-alice"
	bob := prefix + "contact-bob"
	for _, cd := range []domain.ContactDowntime{
		{ID: prefix + "cd-alice-active", ContactName: alice, Author: "ops", Comment: "vacation", StartTime: now.Add(-time.Minute), EndTime: now.Add(2 * time.Hour), Active: true, CreatedAt: now},
		{ID: prefix + "cd-alice-expired", ContactName: alice, Author: "ops", Comment: "past", StartTime: now.Add(-3 * time.Hour), EndTime: now.Add(-time.Hour), Active: false, CreatedAt: now},
		{ID: prefix + "cd-alice-cancelled", ContactName: alice, Author: "ops", Comment: "cancelled", StartTime: now.Add(-time.Minute), EndTime: now.Add(2 * time.Hour), Active: false, Cancelled: true, CreatedAt: now},
		{ID: prefix + "cd-bob-active", ContactName: bob, Author: "ops", Comment: "on-call off", StartTime: now.Add(-time.Minute), EndTime: now.Add(time.Hour), Active: true, CreatedAt: now},
	} {
		if err := st.UpsertContactDowntime(ctx, cd); err != nil {
			t.Fatalf("UpsertContactDowntime %s: %v", cd.ID, err)
		}
	}

	aliceActive, err := st.ListContactDowntimes(ctx, alice, true)
	if err != nil {
		t.Fatalf("ListContactDowntimes(alice, active): %v", err)
	}
	if len(aliceActive) != 1 || aliceActive[0].ID != prefix+"cd-alice-active" {
		t.Fatalf("expected 1 active contact downtime for alice, got %+v", aliceActive)
	}
	aliceAll, err := st.ListContactDowntimes(ctx, alice, false)
	if err != nil {
		t.Fatalf("ListContactDowntimes(alice, all): %v", err)
	}
	if len(aliceAll) != 3 {
		t.Fatalf("expected 3 total contact downtimes for alice, got %d", len(aliceAll))
	}

	// BrokContactDowntime via ApplyBrok.
	brokCD := domain.ContactDowntime{
		ID:          prefix + "cd-brok",
		ContactName: bob,
		Author:      "scheduler-1",
		Comment:     "via brok",
		StartTime:   now.Add(-time.Minute),
		EndTime:     now.Add(3 * time.Hour),
		Active:      true,
		CreatedAt:   now,
	}
	brokPayload, err := json.Marshal(brokCD)
	if err != nil {
		t.Fatalf("marshal brokCD: %v", err)
	}
	if err := st.ApplyBrok(ctx, domain.Brok{Type: domain.BrokContactDowntime, Payload: brokPayload}); err != nil {
		t.Fatalf("ApplyBrok(BrokContactDowntime): %v", err)
	}

	// BrokInitialSync with ContactDowntimes.
	initCD := domain.ContactDowntime{
		ID:          prefix + "cd-init",
		ContactName: alice,
		Author:      "scheduler-1",
		Comment:     "via initial sync",
		StartTime:   now.Add(-time.Minute),
		EndTime:     now.Add(4 * time.Hour),
		Active:      true,
		CreatedAt:   now,
	}
	initPayload, err := json.Marshal(domain.InitialSyncPayload{
		SchedulerName:    prefix + "sched-sync",
		Hosts:            []domain.HostStatus{*gotHost},
		Services:         []domain.ServiceStatus{*gotSvc},
		ContactDowntimes: []domain.ContactDowntime{initCD},
	})
	if err != nil {
		t.Fatalf("marshal InitialSyncPayload: %v", err)
	}
	if err := st.ApplyBrok(ctx, domain.Brok{Type: domain.BrokInitialSync, Payload: initPayload}); err != nil {
		t.Fatalf("ApplyBrok(BrokInitialSync): %v", err)
	}

	retSnap, err := st.LoadRetention(ctx, []string{extHost})
	if err != nil {
		t.Fatalf("LoadRetention(extHost): %v", err)
	}
	if len(retSnap.Hosts) != 1 || retSnap.Hosts[0].Notes != "Core edge router" || retSnap.Hosts[0].Coords2D != "120,240" {
		t.Fatalf("LoadRetention host ExtInfo mismatch: %+v", retSnap.Hosts)
	}
	if len(retSnap.Services) != 1 || retSnap.Services[0].ActionURL != "https://grafana.example.local/d/https" {
		t.Fatalf("LoadRetention service ExtInfo mismatch: %+v", retSnap.Services)
	}
	seenCD := map[string]bool{}
	for _, cd := range retSnap.ContactDowntimes {
		seenCD[cd.ID] = true
	}
	for _, wantID := range []string{prefix + "cd-alice-active", prefix + "cd-bob-active", prefix + "cd-brok", prefix + "cd-init"} {
		if !seenCD[wantID] {
			t.Fatalf("LoadRetention missing active contact downtime %s (got %+v)", wantID, seenCD)
		}
	}
	for _, rejectID := range []string{prefix + "cd-alice-expired", prefix + "cd-alice-cancelled"} {
		if seenCD[rejectID] {
			t.Fatalf("LoadRetention unexpectedly included inactive contact downtime %s", rejectID)
		}
	}

	// 3. ConfigRevisionStore save/list/get.
	pathA := prefix + "hosts/web.cfg"
	pathB := prefix + "services/http.cfg"
	rev1, err := st.SaveConfigRevision(ctx, domain.ConfigRevision{
		Path:            pathA,
		Content:         "define host { host_name web-1 }\n",
		PreviousContent: "",
		Author:          "admin",
		Message:         "initial web-1",
		SHA256:          "sha-1",
		CreatedAt:       now.Add(-2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("SaveConfigRevision rev1: %v", err)
	}
	rev2, err := st.SaveConfigRevision(ctx, domain.ConfigRevision{
		Path:            pathA,
		Content:         "define host { host_name web-1\n alias Web 1 }\n",
		PreviousContent: rev1.Content,
		Author:          "operator",
		Message:         "add alias",
		SHA256:          "sha-2",
		CreatedAt:       now.Add(-time.Minute),
	})
	if err != nil {
		t.Fatalf("SaveConfigRevision rev2: %v", err)
	}
	rev3, err := st.SaveConfigRevision(ctx, domain.ConfigRevision{
		Path:            pathB,
		Content:         "define service { service_description HTTP }\n",
		PreviousContent: "",
		Author:          "admin",
		Message:         "add http service",
		SHA256:          "sha-3",
		CreatedAt:       now.Add(-30 * time.Second),
	})
	if err != nil {
		t.Fatalf("SaveConfigRevision rev3: %v", err)
	}

	pathARevs, err := st.ListConfigRevisions(ctx, pathA, 10)
	if err != nil {
		t.Fatalf("ListConfigRevisions(pathA): %v", err)
	}
	if len(pathARevs) != 2 || pathARevs[0].ID != rev2.ID || pathARevs[1].ID != rev1.ID {
		t.Fatalf("ListConfigRevisions(pathA) order/count mismatch: %+v", pathARevs)
	}
	if pathARevs[0].PreviousContent != rev1.Content || pathARevs[0].SHA256 != "sha-2" {
		t.Fatalf("ListConfigRevisions(pathA) content mismatch: %+v", pathARevs[0])
	}

	allRevs, err := st.ListConfigRevisions(ctx, "", 50)
	if err != nil {
		t.Fatalf("ListConfigRevisions(all): %v", err)
	}
	idxRev3, idxRev2 := -1, -1
	for i, r := range allRevs {
		switch r.ID {
		case rev3.ID:
			idxRev3 = i
		case rev2.ID:
			idxRev2 = i
		}
	}
	if idxRev3 == -1 || idxRev2 == -1 || idxRev3 > idxRev2 {
		t.Fatalf("expected rev3 before rev2 in unfiltered ListConfigRevisions: idxRev3=%d idxRev2=%d", idxRev3, idxRev2)
	}

	gotRev1, err := st.GetConfigRevision(ctx, rev1.ID)
	if err != nil {
		t.Fatalf("GetConfigRevision(rev1): %v", err)
	}
	if gotRev1.Path != pathA || gotRev1.Message != "initial web-1" || gotRev1.Content != rev1.Content {
		t.Fatalf("GetConfigRevision(rev1) mismatch: %+v", gotRev1)
	}
	if _, err := st.GetConfigRevision(ctx, 999999999); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetConfigRevision(missing) expected ErrNotFound, got %v", err)
	}

	// 4. Retention maintenance: >24h fallback to raw, hourly rollup, TTL pruning, and >24h hourly query.
	perfHost := prefix + "perf-host"
	fallbackTime := now.Add(-30 * time.Minute)
	if err := st.InsertPerfdata(ctx, []domain.PerfdataPoint{
		{Time: fallbackTime, HostName: perfHost, ServiceDesc: "CPU", Metric: "fallback_metric", Value: 42.5, UOM: "%"},
	}); err != nil {
		t.Fatalf("InsertPerfdata fallback: %v", err)
	}
	fallbackPts, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName:    perfHost,
		ServiceDesc: "CPU",
		Metric:      "fallback_metric",
		From:        now.Add(-48 * time.Hour),
		To:          now,
	})
	if err != nil || len(fallbackPts) != 1 || fallbackPts[0].Value != 42.5 {
		t.Fatalf("QueryPerfdata >24h raw fallback failed: pts=%+v err=%v", fallbackPts, err)
	}

	baseHour := now.UTC().Truncate(time.Hour).Add(-48 * time.Hour)
	prevClosedHour := now.UTC().Truncate(time.Hour).Add(-2 * time.Hour)
	warnVal := 50.0
	critVal := 80.0
	if err := st.InsertPerfdata(ctx, []domain.PerfdataPoint{
		{Time: baseHour.Add(10 * time.Minute), HostName: perfHost, ServiceDesc: "HTTP", Metric: "latency", Value: 10.0, UOM: "ms", Warn: &warnVal, Crit: &critVal},
		{Time: baseHour.Add(20 * time.Minute), HostName: perfHost, ServiceDesc: "HTTP", Metric: "latency", Value: 30.0, UOM: "ms", Warn: &warnVal, Crit: &critVal},
		{Time: prevClosedHour.Add(15 * time.Minute), HostName: perfHost, ServiceDesc: "HTTP", Metric: "latency", Value: 5.0, UOM: "ms", Warn: &warnVal, Crit: &critVal},
	}); err != nil {
		t.Fatalf("InsertPerfdata rollup samples: %v", err)
	}

	if err := st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectHost, HostName: perfHost, State: "DOWN", StateType: domain.StateHard, Attempt: 3, Output: "expired history",
		OccurredAt: now.Add(-45 * 24 * time.Hour),
	}); err != nil {
		t.Fatalf("AppendStateHistory old: %v", err)
	}
	if err := st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectHost, HostName: perfHost, State: "UP", StateType: domain.StateHard, Attempt: 1, Output: "fresh history",
		OccurredAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatalf("AppendStateHistory fresh: %v", err)
	}
	if err := st.AppendNotification(ctx, store.NotificationLogEntry{
		ObjectType: domain.ObjectHost, HostName: perfHost, NotificationType: "PROBLEM", State: "DOWN", ContactName: alice, Output: "expired notif", Success: true,
		OccurredAt: now.Add(-45 * 24 * time.Hour),
	}); err != nil {
		t.Fatalf("AppendNotification old: %v", err)
	}

	retStats, err := st.RunRetentionMaintenance(ctx, store.RetentionPolicy{
		PerfdataDays:     1,
		HourlyRollupDays: 30,
		HistoryDays:      30,
		NotificationDays: 30,
		AuditDays:        365,
	})
	if err != nil {
		t.Fatalf("RunRetentionMaintenance: %v", err)
	}
	if retStats.LastRunAt == nil {
		t.Fatal("expected LastRunAt to be set after RunRetentionMaintenance")
	}
	if retStats.RolledUpLastRun < 2 {
		t.Fatalf("expected RolledUpLastRun >= 2, got %d", retStats.RolledUpLastRun)
	}
	// Partition drop row counts come from O(1) pg_class.reltuples / pg_stat_user_tables.n_live_tup
	// estimates (never SELECT COUNT(*)), which can lag on a brand-new partition; assert the exact
	// batch-deleted history+notification count and verify raw perfdata rows are gone.
	if retStats.PrunedLastRun < 2 {
		t.Fatalf("expected PrunedLastRun >= 2 (1 history + 1 notification), got %d", retStats.PrunedLastRun)
	}
	rawExpired, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName:    perfHost,
		ServiceDesc: "HTTP",
		Metric:      "latency",
		From:        baseHour,
		To:          baseHour.Add(time.Hour),
	})
	if err != nil || len(rawExpired) != 0 {
		t.Fatalf("expected expired raw perfdata partition dropped, got pts=%+v err=%v", rawExpired, err)
	}
	if retStats.HourlyRollupRows < 2 {
		t.Fatalf("expected HourlyRollupRows >= 2, got %d", retStats.HourlyRollupRows)
	}

	gotStats, err := st.GetRetentionStats(ctx)
	if err != nil {
		t.Fatalf("GetRetentionStats: %v", err)
	}
	if gotStats.LastRunAt == nil || gotStats.RolledUpLastRun != retStats.RolledUpLastRun || gotStats.PrunedLastRun != retStats.PrunedLastRun {
		t.Fatalf("GetRetentionStats mismatch: got=%+v want=%+v", gotStats, retStats)
	}

	// QueryPerfdata over >24h window should return the rolled-up hourly average (20.0) from perfdata_hourly
	// even though the 48h-old raw perfdata_points were pruned!
	hourlyPts, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName:    perfHost,
		ServiceDesc: "HTTP",
		Metric:      "latency",
		From:        baseHour.Add(-time.Hour),
		To:          now,
	})
	if err != nil {
		t.Fatalf("QueryPerfdata >24h hourly: %v", err)
	}
	var foundBucket *domain.PerfdataPoint
	for i := range hourlyPts {
		if hourlyPts[i].Time.UTC().Equal(baseHour) {
			foundBucket = &hourlyPts[i]
			break
		}
	}
	if foundBucket == nil {
		t.Fatalf("expected hourly bucket %v in QueryPerfdata(>24h), got %+v", baseHour, hourlyPts)
	}
	if math.Abs(foundBucket.Value-20.0) > 1e-6 {
		t.Fatalf("expected hourly avg_val=20.0, got %v", foundBucket.Value)
	}
	if foundBucket.Min == nil || math.Abs(*foundBucket.Min-10.0) > 1e-6 || foundBucket.Max == nil || math.Abs(*foundBucket.Max-30.0) > 1e-6 {
		t.Fatalf("expected hourly min=10 max=30, got min=%v max=%v", foundBucket.Min, foundBucket.Max)
	}
	if foundBucket.UOM != "ms" {
		t.Fatalf("expected hourly UOM=ms, got %q", foundBucket.UOM)
	}

	// 5. EventBus: SubscribeEvents + PublishEvent + oversized payload compaction + clean cancel.
	if err := st.PublishEvent(ctx, bytes.Repeat([]byte("x"), 8000)); err != nil {
		t.Fatalf("PublishEvent oversized payload should compact into resync envelope, got err=%v", err)
	}

	subCtx, cancelSub := context.WithCancel(ctx)
	defer cancelSub()
	gotCh := make(chan []byte, 4)
	subErrCh := make(chan error, 1)
	go func() {
		subErrCh <- st.SubscribeEvents(subCtx, func(payload []byte) {
			gotCh <- append([]byte(nil), payload...)
		})
	}()

	wantEvt := []byte(`{"event":"brok","prefix":"` + prefix + `"}`)
	deadline := time.Now().Add(4 * time.Second)
	var receivedEvt []byte
	for time.Now().Before(deadline) {
		if err := st.PublishEvent(ctx, wantEvt); err != nil {
			t.Fatalf("PublishEvent: %v", err)
		}
		select {
		case p := <-gotCh:
			if bytes.Equal(p, wantEvt) {
				receivedEvt = p
			}
		case <-time.After(50 * time.Millisecond):
		}
		if receivedEvt != nil {
			break
		}
	}
	if !bytes.Equal(receivedEvt, wantEvt) {
		t.Fatalf("SubscribeEvents did not receive published payload %q", string(wantEvt))
	}

	cancelSub()
	select {
	case err := <-subErrCh:
		if err != nil {
			t.Fatalf("SubscribeEvents returned unexpected error after cancel: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("SubscribeEvents did not exit cleanly after context cancellation")
	}
}

func TestPostgresStore_ContractSuite(t *testing.T) {
	dsn := os.Getenv("FUSHINBAN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("FUSHINBAN_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	storetest.RunContractSuite(t, func(t *testing.T) storetest.FullStore {
		t.Helper()
		// Clean tables between subtests for strict isolation.
		tables := []string{
			"service_states", "host_states", "output_dictionaries", "perfdata_points", "perfdata_hourly",
			"perfdata_metric_catalog", "state_history", "notifications", "audit_log",
			"downtimes", "contact_downtimes", "runtime_overrides", "acknowledgements", "comments",
			"discovery_runs", "config_revisions", "config_snapshots", "daemons",
			"ha_leases", "brok_cursors", "canonical_config_files", "oidc_states",
			"sse_tickets", "notification_outbox", "alert_owners", "alert_latest_object_state",
			"maintenance_runs", "users",
		}
		for _, tbl := range tables {
			if _, err := st.pool.Exec(ctx, "TRUNCATE TABLE "+tbl+" RESTART IDENTITY CASCADE"); err != nil {
				t.Fatalf("truncate %s: %v", tbl, err)
			}
		}
		return st
	})
}

func openIsolatedTestSchema(t *testing.T, ctx context.Context, prefix string) (scopedDSN, schema string) {
	t.Helper()
	dsn := os.Getenv("FUSHINBAN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("FUSHINBAN_TEST_DATABASE_URL not set")
	}
	basePool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(basePool.Close)

	var randBuf [4]byte
	if _, err := rand.Read(randBuf[:]); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	schema = fmt.Sprintf("%s_%d_%s", prefix, time.Now().UnixNano(), hex.EncodeToString(randBuf[:]))
	if _, err := basePool.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create schema %s: %v", schema, err)
	}
	t.Cleanup(func() {
		_, _ = basePool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
	})
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + "search_path=" + schema, schema
}

func TestPostgresStore_MigrationUpgradeNoTxAndChecksum(t *testing.T) {
	ctx := context.Background()
	scopedDSN, schema := openIsolatedTestSchema(t, ctx, "fushinban_mig_test")

	stNoAuto, err := OpenWithOptions(ctx, scopedDSN, OpenOptions{AutoMigrate: false})
	if err != nil {
		t.Fatalf("OpenWithOptions(AutoMigrate=false): %v", err)
	}
	defer stNoAuto.Close()

	// Apply only 0001..0004 first (simulating pre-Wave-1 live database).
	preFS := fstest.MapFS{}
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		t.Fatalf("ReadDir migrations: %v", err)
	}
	for _, e := range entries {
		if e.Name() >= "0005_" {
			continue
		}
		b, err := fs.ReadFile(migrationsFS, "migrations/"+e.Name())
		if err != nil {
			t.Fatalf("ReadFile %s: %v", e.Name(), err)
		}
		preFS["migrations/"+e.Name()] = &fstest.MapFile{Data: b}
	}
	if err := migrateFromFS(ctx, stNoAuto.pool, preFS, "migrations"); err != nil {
		t.Fatalf("migrate 0001..0004: %v", err)
	}

	// Seed pre-existing live perfdata, host & BP service rows before upgrading to 0005/0006.
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := stNoAuto.pool.Exec(ctx,
		`INSERT INTO perfdata_points (time, host_name, service_desc, metric, value, uom) VALUES ($1, 'legacy-host', 'HTTP', 'rta', 42.5, 'ms')`,
		now,
	); err != nil {
		t.Fatalf("seed legacy perfdata: %v", err)
	}
	if _, err := stNoAuto.pool.Exec(ctx,
		`INSERT INTO host_states (name, alias, address, realm, notes) VALUES ('legacy-host', 'Legacy Alias', '10.10.10.10', 'All', 'Cold Note')`,
	); err != nil {
		t.Fatalf("seed legacy host: %v", err)
	}
	if _, err := stNoAuto.pool.Exec(ctx,
		`INSERT INTO service_states (host_name, description, display_name, realm, bp_rule, bp_explanation, notes) VALUES ('legacy-host', 'BP', 'BP Display', 'All', 'a,b & c,d', 'BP rule explanation', 'BP Note')`,
	); err != nil {
		t.Fatalf("seed legacy service: %v", err)
	}

	// Now upgrade through full embedded migrations (0005 partitioning + 0006 HOT split + 0007 review hardening).
	if err := stNoAuto.Migrate(ctx); err != nil {
		t.Fatalf("upgrade 0005..0007: %v", err)
	}
	if err := stNoAuto.EnsurePerfdataPartitions(ctx, now, 7); err != nil {
		t.Fatalf("EnsurePerfdataPartitions: %v", err)
	}

	// Verify cold columns were physically dropped from host_states and service_states.
	var droppedCount int
	if err := stNoAuto.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM information_schema.columns
		WHERE table_schema = $1 AND table_name IN ('host_states', 'service_states')
		  AND column_name IN ('alias', 'address', 'bp_rule', 'notes', 'custom_vars')
	`, schema).Scan(&droppedCount); err != nil {
		t.Fatalf("check dropped cold cols: %v", err)
	}
	if droppedCount != 0 {
		t.Fatalf("expected 0 cold columns left on hot tables, found %d", droppedCount)
	}

	// Verify backfilled host/service metadata & hot-tick preservation.
	gotH, err := stNoAuto.GetHost(ctx, "legacy-host")
	if err != nil || gotH.Alias != "Legacy Alias" || gotH.Address != "10.10.10.10" || gotH.Notes != "Cold Note" {
		t.Fatalf("0006 host_metadata backfill mismatch: %+v err=%v", gotH, err)
	}
	gotS, err := stNoAuto.GetService(ctx, "legacy-host", "BP")
	if err != nil || gotS.DisplayName != "BP Display" || gotS.BPRule != "a,b & c,d" || gotS.BPExplanation != "BP rule explanation" || gotS.Notes != "BP Note" {
		t.Fatalf("0006/0007 service backfill mismatch: %+v err=%v", gotS, err)
	}
	hotTickRaw, _ := json.Marshal(domain.HostStatus{
		Name: "legacy-host", Alias: "SHOULD-NOT-OVERWRITE", Realm: "All", State: domain.HostDown, Output: "tick", UpdatedAt: now,
	})
	if err := stNoAuto.ApplyBroksBatchWithCursor(ctx, "sched-hot", 1, []domain.Brok{
		{Seq: 1, Type: domain.BrokHostStatus, Source: "sched-hot", Timestamp: now, Payload: hotTickRaw},
	}, 1); err != nil {
		t.Fatalf("hot BrokHostStatus tick: %v", err)
	}
	gotHAfter, err := stNoAuto.GetHost(ctx, "legacy-host")
	if err != nil || gotHAfter.State != domain.HostDown || gotHAfter.Alias != "Legacy Alias" || gotHAfter.Notes != "Cold Note" {
		t.Fatalf("hot tick must update hot state without overwriting host_metadata: %+v err=%v", gotHAfter, err)
	}
	ov, err := stNoAuto.GetOverview(ctx)
	if err != nil || ov.BPRuleServices != 1 {
		t.Fatalf("expected has_bp_rule backfilled for GetOverview, got %+v err=%v", ov, err)
	}

	// Verify redundant indexes were dropped.
	var staleIdx int
	if err := stNoAuto.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM pg_indexes
		WHERE schemaname = $1 AND indexname IN ('idx_service_states_problem_bi', 'idx_host_states_scheduler', 'idx_service_states_scheduler')
	`, schema).Scan(&staleIdx); err != nil {
		t.Fatalf("check dropped indexes: %v", err)
	}
	if staleIdx != 0 {
		t.Fatalf("expected 3 redundant indexes dropped, found %d", staleIdx)
	}

	// Verify 0007 + 0013 review hardening schema artifacts (claimed_by & claimed_until dropped by 0013).
	var colCount int
	if err := stNoAuto.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM information_schema.columns
		WHERE table_schema = $1 AND (
			(table_name = 'service_states' AND column_name = 'bp_explanation') OR
			(table_name = 'service_hot_states' AND column_name = 'bp_explanation') OR
			(table_name = 'sse_tickets' AND column_name = 'session_exp')
		)
	`, schema).Scan(&colCount); err != nil {
		t.Fatalf("check 0007 columns: %v", err)
	}
	if colCount != 3 {
		t.Fatalf("expected 3 live columns from 0007 (bp_explanation on service_states & service_hot_states, session_exp), got %d", colCount)
	}

	var deadOutboxCols int
	if err := stNoAuto.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM information_schema.columns
		WHERE table_schema = $1 AND table_name = 'notification_outbox' AND column_name IN ('claimed_by', 'claimed_until')
	`, schema).Scan(&deadOutboxCols); err != nil {
		t.Fatalf("check dropped 0007 outbox columns: %v", err)
	}
	if deadOutboxCols != 0 {
		t.Fatalf("expected dead claimed_by/claimed_until columns dropped by 0013, found %d", deadOutboxCols)
	}

	var deadIndexes int
	if err := stNoAuto.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM pg_indexes
		WHERE schemaname = $1 AND indexname IN (
			'idx_notification_outbox_pending',
			'idx_notification_outbox_global_pending',
			'idx_perfdata_points_brok_idemp'
		)
	`, schema).Scan(&deadIndexes); err != nil {
		t.Fatalf("check dropped 0013 indexes: %v", err)
	}
	if deadIndexes != 0 {
		t.Fatalf("expected dead 0007/idemp indexes dropped by 0013, found %d", deadIndexes)
	}

	var defPartCount int
	if err := stNoAuto.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relname = 'perfdata_points_default'
	`, schema).Scan(&defPartCount); err != nil {
		t.Fatalf("check dropped perfdata_points_default: %v", err)
	}
	if defPartCount != 0 {
		t.Fatalf("expected perfdata_points_default dropped by 0013, found %d", defPartCount)
	}

	var fkCount int
	if err := stNoAuto.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM pg_constraint con JOIN pg_namespace n ON n.oid = con.connamespace
		WHERE n.nspname = $1 AND con.conname IN ('fk_host_states_long_output_dict', 'fk_service_states_long_output_dict')
	`, schema).Scan(&fkCount); err != nil {
		t.Fatalf("check C6 FKs: %v", err)
	}
	if fkCount != 2 {
		t.Fatalf("expected 2 output_dictionaries FKs from 0013, found %d", fkCount)
	}

	var idx0014Count int
	if err := stNoAuto.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM pg_indexes
		WHERE schemaname = $1 AND indexname IN (
			'idx_comments_created_at',
			'idx_state_history_host_trgm',
			'idx_notifications_host_trgm',
			'idx_audit_log_actor_target_trgm'
		)
	`, schema).Scan(&idx0014Count); err != nil {
		t.Fatalf("check 0014 concurrent indexes: %v", err)
	}
	if idx0014Count < 1 {
		t.Fatalf("expected at least idx_comments_created_at from 0014, found %d", idx0014Count)
	}

	var hotTrgmCount int
	if err := stNoAuto.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM pg_indexes
		WHERE schemaname = $1 AND indexname IN ('idx_host_states_name_trgm', 'idx_service_states_host_trgm', 'idx_service_states_desc_trgm')
	`, schema).Scan(&hotTrgmCount); err != nil {
		t.Fatalf("check dropped hot trgm indexes: %v", err)
	}
	if hotTrgmCount != 0 {
		t.Fatalf("expected 0 hot trgm indexes remaining after 0007, found %d", hotTrgmCount)
	}

	var parentsGinCount int
	if err := stNoAuto.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM pg_indexes
		WHERE schemaname = $1 AND indexname = 'idx_host_metadata_parents_gin'
	`, schema).Scan(&parentsGinCount); err != nil {
		t.Fatalf("check idx_host_metadata_parents_gin: %v", err)
	}
	if parentsGinCount != 1 {
		t.Fatalf("expected idx_host_metadata_parents_gin to exist after 0007, found %d", parentsGinCount)
	}

	var finiteConstraintCount int
	if err := stNoAuto.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM pg_constraint con
		JOIN pg_namespace n ON n.oid = con.connamespace
		JOIN pg_class c ON c.oid = con.conrelid
		WHERE n.nspname = $1 AND c.relname = 'perfdata_points' AND con.conname = 'chk_perfdata_points_value_finite'
	`, schema).Scan(&finiteConstraintCount); err != nil {
		t.Fatalf("check chk_perfdata_points_value_finite: %v", err)
	}
	if finiteConstraintCount != 1 {
		t.Fatalf("expected chk_perfdata_points_value_finite on %s.perfdata_points, found %d", schema, finiteConstraintCount)
	}
	for _, badVal := range []string{"'NaN'::float8", "'Infinity'::float8", "'-Infinity'::float8"} {
		_, err := stNoAuto.pool.Exec(ctx,
			`INSERT INTO perfdata_points (time, host_name, service_desc, metric, value, uom) VALUES ($1, 'legacy-host', 'HTTP', 'bad', `+badVal+`, 'ms')`,
			now,
		)
		if err == nil {
			t.Fatalf("expected chk_perfdata_points_value_finite to reject %s", badVal)
		}
	}

	// Verify legacy row survived partitioning migration intact!
	var val float64
	if err := stNoAuto.pool.QueryRow(ctx, `SELECT value FROM perfdata_points WHERE host_name = 'legacy-host' AND metric = 'rta'`).Scan(&val); err != nil {
		t.Fatalf("verify migrated perfdata row: %v", err)
	}
	if math.Abs(val-42.5) > 1e-6 {
		t.Fatalf("migrated value = %v, want 42.5", val)
	}

	// Verify perfdata_points is genuinely partitioned (relkind = 'p').
	var relkind string
	if err := stNoAuto.pool.QueryRow(ctx, `SELECT c.relkind::text FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND c.relname = 'perfdata_points'`, schema).Scan(&relkind); err != nil {
		t.Fatalf("check relkind: %v", err)
	}
	if relkind != "p" {
		t.Fatalf("expected perfdata_points relkind='p' (partitioned), got %q", relkind)
	}

	// Verify -- shinken:no-transaction supports CREATE INDEX CONCURRENTLY!
	noTxFS := fstest.MapFS{
		"migrations/9999_concurrent_idx.sql": &fstest.MapFile{
			Data: []byte("-- shinken:no-transaction\nCREATE INDEX CONCURRENTLY IF NOT EXISTS idx_daemons_role_conc ON daemons (role);\n"),
		},
	}
	if err := migrateFromFS(ctx, stNoAuto.pool, noTxFS, "migrations"); err != nil {
		t.Fatalf("no-tx CONCURRENTLY migration failed: %v", err)
	}

	// Verify tampered migration checksum is rejected.
	tamperedFS := fstest.MapFS{
		"migrations/9999_concurrent_idx.sql": &fstest.MapFile{
			Data: []byte("-- shinken:no-transaction\n-- tampered\n"),
		},
	}
	if err := migrateFromFS(ctx, stNoAuto.pool, tamperedFS, "migrations"); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch error, got %v", err)
	}
}

func TestPostgresStore_Migration0008MultiSchemaConstraints(t *testing.T) {
	dsn := os.Getenv("FUSHINBAN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("FUSHINBAN_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	basePool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer basePool.Close()

	var randBuf [4]byte
	if _, err := rand.Read(randBuf[:]); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	suffix := fmt.Sprintf("%d_%s", time.Now().UnixNano(), hex.EncodeToString(randBuf[:]))
	schema1 := "fushinban_ms1_" + suffix
	schema2 := "fushinban_ms2_" + suffix
	if _, err := basePool.Exec(ctx, fmt.Sprintf("CREATE SCHEMA %s; CREATE SCHEMA %s", schema1, schema2)); err != nil {
		t.Fatalf("create schemas: %v", err)
	}
	defer func() {
		_, _ = basePool.Exec(context.Background(), fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE; DROP SCHEMA IF EXISTS %s CASCADE", schema1, schema2))
	}()

	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	st1, err := OpenWithOptions(ctx, dsn+sep+"search_path="+schema1, OpenOptions{AutoMigrate: true})
	if err != nil {
		t.Fatalf("Open schema1: %v", err)
	}
	defer st1.Close()

	st2, err := OpenWithOptions(ctx, dsn+sep+"search_path="+schema2, OpenOptions{AutoMigrate: true})
	if err != nil {
		t.Fatalf("Open schema2: %v", err)
	}
	defer st2.Close()

	wantConstraints := []string{
		"chk_downtimes_time_order",
		"chk_contact_downtimes_time_order",
		"chk_host_states_ranges",
		"chk_service_states_ranges",
		"chk_users_auth_source",
		"chk_perfdata_points_value_finite",
	}
	for _, sc := range []string{schema1, schema2} {
		for _, con := range wantConstraints {
			var validated bool
			err := basePool.QueryRow(ctx, `
				SELECT con.convalidated
				FROM pg_constraint con
				JOIN pg_namespace n ON n.oid = con.connamespace
				WHERE n.nspname = $1 AND con.conname = $2
			`, sc, con).Scan(&validated)
			if err != nil {
				t.Fatalf("schema %s missing constraint %s: %v", sc, con, err)
			}
			if !validated {
				t.Fatalf("schema %s constraint %s is NOT validated", sc, con)
			}
		}
	}

	// Verify re-running Migrate on schema2 is idempotent and StorageBackend reports "SQL Database".
	if err := st2.Migrate(ctx); err != nil {
		t.Fatalf("idempotent Migrate schema2: %v", err)
	}
	ov, err := st2.GetOverview(ctx)
	if err != nil || ov.StorageBackend != "SQL Database" {
		t.Fatalf("expected StorageBackend='SQL Database', got %+v err=%v", ov, err)
	}
}

func TestPostgresStore_OutputMutualizationContract(t *testing.T) {
	dsn := os.Getenv("FUSHINBAN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("FUSHINBAN_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	basePool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer basePool.Close()

	storetest.TestOutputMutualizationContract(t, func() (store.Store, func()) {
		t.Helper()
		var randBuf [4]byte
		if _, err := rand.Read(randBuf[:]); err != nil {
			t.Fatalf("rand.Read: %v", err)
		}
		schema := fmt.Sprintf("fushinban_om_%d_%s", time.Now().UnixNano(), hex.EncodeToString(randBuf[:]))
		if _, err := basePool.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
			t.Fatalf("create schema %s: %v", schema, err)
		}
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		st, err := OpenWithOptions(ctx, dsn+sep+"search_path="+schema, OpenOptions{AutoMigrate: true})
		if err != nil {
			_, _ = basePool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
			t.Fatalf("Open %s: %v", schema, err)
		}
		return st, func() {
			st.Close()
			_, _ = basePool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
		}
	})
}

func TestPostgresStore_OutputDictionaryLazyLoadAndRetention(t *testing.T) {
	ctx := context.Background()
	scopedDSN, _ := openIsolatedTestSchema(t, ctx, "fushinban_dict")

	stA, err := OpenWithOptions(ctx, scopedDSN, OpenOptions{AutoMigrate: true})
	if err != nil {
		t.Fatalf("Open stA: %v", err)
	}
	defer stA.Close()

	makeReport := func(i int) string {
		var b strings.Builder
		for line := range 80 {
			fmt.Fprintf(&b, "[OK] 2026-12-29T15:00:%02dZ node-%02d subsystem=worker-pool-%02d state=healthy pid=%d rss=%dMB latency=%.2fms\n",
				i%60, i, line%12, 1000+i*13+line, 256+line*4, float64(line)*1.17+float64(i)*0.1)
		}
		return b.String()
	}

	family := outputcodec.FamilyKey(string(domain.ObjectHost), "check_diag", "")
	samples := make([][]byte, 20)
	for i := range samples {
		samples[i] = []byte(makeReport(i))
	}
	dictRef, err := outputcodec.TrainDictionary(family, samples)
	if err != nil {
		t.Fatalf("TrainDictionary: %v", err)
	}
	if err := stA.SaveOutputDictionary(ctx, dictRef); err != nil {
		t.Fatalf("SaveOutputDictionary dictRef: %v", err)
	}
	if err := stA.OutputCodec().RegisterDictionary(dictRef); err != nil {
		t.Fatalf("RegisterDictionary dictRef: %v", err)
	}

	// Open stB BEFORE dictRef? No, create a codec-empty stB by opening first then inserting dictRef via stA,
	// proving HA peer B lazy-loads unknown dictID from PostgreSQL on read!
	stB, err := OpenWithOptions(ctx, scopedDSN, OpenOptions{AutoMigrate: false})
	if err != nil {
		t.Fatalf("Open stB: %v", err)
	}
	defer stB.Close()

	// Insert a second dictionary AFTER stB opened so stB definitely doesn't have it cached in RAM.
	dict2Bytes := append([]byte(makeReport(99)), []byte("EXTRA-V2-MARKER\n")...)
	dict2 := outputcodec.Dictionary{
		ID:            outputcodec.DeterministicDictID(family, dict2Bytes),
		FamilyKey:     family,
		Kind:          outputcodec.DictKindRaw,
		ContentSHA256: outputcodec.SHA256Hex(string(dict2Bytes)),
		Bytes:         dict2Bytes,
		SampleCount:   1,
		CreatedAt:     time.Now().UTC().Add(time.Minute),
		LastUsedAt:    time.Now().UTC().Add(time.Minute),
	}
	if dict2.ID == dictRef.ID {
		t.Fatalf("expected distinct dict IDs")
	}
	if err := stA.SaveOutputDictionary(ctx, dict2); err != nil {
		t.Fatalf("SaveOutputDictionary dict2: %v", err)
	}
	if err := stA.OutputCodec().RegisterDictionary(dict2); err != nil {
		t.Fatalf("RegisterDictionary dict2: %v", err)
	}

	wantText := makeReport(42) + "EXTRA-V2-MARKER\n"
	now := time.Now().UTC()
	if err := stA.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "lazy-host", CheckCommand: "check_diag", Realm: "All",
		State: domain.HostUp, Output: "OK", LongOutput: wantText, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("UpsertHostStatus lazy-host: %v", err)
	}

	// Verify stA actually stored a compressed blob referencing dict2.
	var storedDictID int32
	var storedBlobLen int
	if err := stA.pool.QueryRow(ctx, "SELECT long_output_dict_id, length(long_output_blob) FROM host_states WHERE name = 'lazy-host'").Scan(&storedDictID, &storedBlobLen); err != nil {
		t.Fatalf("inspect stored blob: %v", err)
	}
	if storedDictID != dict2.ID || storedBlobLen == 0 || storedBlobLen >= len(wantText) {
		t.Fatalf("expected compressed blob with dict2=%d, got dict=%d blobLen=%d plainLen=%d", dict2.ID, storedDictID, storedBlobLen, len(wantText))
	}

	// stB did not have dict2 in RAM; reading must lazy-load it from output_dictionaries and decode verbatim.
	gotB, err := stB.GetHost(ctx, "lazy-host")
	if err != nil {
		t.Fatalf("stB.GetHost lazy-host: %v", err)
	}
	if gotB.LongOutput != wantText {
		t.Fatalf("stB decoded LongOutput mismatch: got len=%d want len=%d", len(gotB.LongOutput), len(wantText))
	}

	// Retention pruning test:
	// - dictRef: old (30d ago), unreferenced, NOT newest -> MUST BE PRUNED.
	// - dictRefActive: old (30d ago), referenced by host -> MUST BE KEPT.
	// - dict2: old (30d ago), newest in family -> MUST BE KEPT.
	activeBytes := append([]byte(makeReport(77)), []byte("OLD-ACTIVE-MARKER\n")...)
	dictOldActive := outputcodec.Dictionary{
		ID:            outputcodec.DeterministicDictID(family, activeBytes),
		FamilyKey:     family,
		Kind:          outputcodec.DictKindRaw,
		ContentSHA256: outputcodec.SHA256Hex(string(activeBytes)),
		Bytes:         activeBytes,
		SampleCount:   1,
		CreatedAt:     now.Add(-35 * 24 * time.Hour),
		LastUsedAt:    now.Add(-35 * 24 * time.Hour),
	}
	if err := stA.SaveOutputDictionary(ctx, dictOldActive); err != nil {
		t.Fatalf("SaveOutputDictionary dictOldActive: %v", err)
	}
	if err := stA.OutputCodec().RegisterDictionary(dictOldActive); err != nil {
		t.Fatalf("RegisterDictionary dictOldActive: %v", err)
	}
	// Force host 'active-old-host' to reference dictOldActive specifically.
	if err := stA.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "active-old-host", CheckCommand: "check_diag", Realm: "All",
		State: domain.HostUp, Output: "OK", LongOutput: string(activeBytes), UpdatedAt: now,
	}); err != nil {
		t.Fatalf("UpsertHostStatus active-old-host: %v", err)
	}
	if _, err := stA.pool.Exec(ctx, "UPDATE host_states SET long_output_dict_id = $1 WHERE name = 'active-old-host'", dictOldActive.ID); err != nil {
		t.Fatalf("pin host to dictOldActive: %v", err)
	}
	// Backdate all 3 dictionaries well beyond 7-day perfdataCutoff.
	if _, err := stA.pool.Exec(ctx, "UPDATE output_dictionaries SET last_used_at = $1, created_at = $2 WHERE dict_id = $3", now.Add(-40*24*time.Hour), now.Add(-40*24*time.Hour), dictRef.ID); err != nil {
		t.Fatalf("backdate dictRef: %v", err)
	}
	if _, err := stA.pool.Exec(ctx, "UPDATE output_dictionaries SET last_used_at = $1, created_at = $2 WHERE dict_id = $3", now.Add(-35*24*time.Hour), now.Add(-35*24*time.Hour), dictOldActive.ID); err != nil {
		t.Fatalf("backdate dictOldActive: %v", err)
	}
	if _, err := stA.pool.Exec(ctx, "UPDATE output_dictionaries SET last_used_at = $1, created_at = $2 WHERE dict_id = $3", now.Add(-30*24*time.Hour), now.Add(-30*24*time.Hour), dict2.ID); err != nil {
		t.Fatalf("backdate dict2: %v", err)
	}

	if _, err := stA.RunRetentionMaintenance(ctx, store.DefaultRetentionPolicy()); err != nil {
		t.Fatalf("RunRetentionMaintenance: %v", err)
	}
	if _, err := stA.GetOutputDictionary(ctx, dictRef.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected stale unreferenced dictRef (%d) to be pruned, err=%v", dictRef.ID, err)
	}
	if _, err := stA.GetOutputDictionary(ctx, dictOldActive.ID); err != nil {
		t.Fatalf("expected referenced old dictOldActive (%d) to be kept, err=%v", dictOldActive.ID, err)
	}
	if _, err := stA.GetOutputDictionary(ctx, dict2.ID); err != nil {
		t.Fatalf("expected newest dict2 (%d) to be kept, err=%v", dict2.ID, err)
	}
}

func TestPoolMaxConns1NoDeadlockOnLazyDictDecode(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	scopedDSN, _ := openIsolatedTestSchema(t, ctx, "test_pool1")

	stWriter, err := OpenWithOptions(ctx, scopedDSN, OpenOptions{AutoMigrate: true})
	if err != nil {
		t.Fatalf("Open stWriter: %v", err)
	}
	defer stWriter.Close()

	makeReport := func(i int) string {
		var b strings.Builder
		for line := range 60 {
			fmt.Fprintf(&b, "[OK] node-%02d subsystem=pool1 line=%d rss=%dMB status=steady_state_replication\n", i, line, 200+line)
		}
		return b.String()
	}
	fk := outputcodec.FamilyKey(string(domain.ObjectHost), "check_pool1", "")
	samples := make([][]byte, 20)
	for i := range samples {
		samples[i] = []byte(makeReport(i))
	}
	d, err := outputcodec.TrainDictionary(fk, samples)
	if err != nil {
		t.Fatalf("TrainDictionary: %v", err)
	}
	if err := stWriter.SaveOutputDictionary(ctx, d); err != nil {
		t.Fatalf("SaveOutputDictionary: %v", err)
	}
	if err := stWriter.OutputCodec().RegisterDictionary(d); err != nil {
		t.Fatalf("RegisterDictionary: %v", err)
	}
	wantText := makeReport(99)
	if err := stWriter.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "pool1-host", Realm: "All", State: domain.HostUp, Output: "OK",
		LongOutput: wantText, CheckCommand: "check_pool1", UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertHostStatus: %v", err)
	}

	// Open a separate pool strictly capped at MaxConns = 1 with an empty codec cache.
	cfg, err := pgxpool.ParseConfig(scopedDSN)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	cfg.MaxConns = 1
	pool1, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("pgxpool.NewWithConfig(MaxConns=1): %v", err)
	}
	defer pool1.Close()

	freshCodec, err := outputcodec.NewCodec(outputcodec.CodecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer freshCodec.Close()
	stReader := &Store{pool: pool1, outputCodec: freshCodec}
	freshCodec.SetLoader(stReader.GetOutputDictionary)

	// Must NOT deadlock even with MaxConns=1 and cold codec cache.
	hosts, err := stReader.ListHosts(ctx, store.HostFilter{OmitLongOutput: false})
	if err != nil {
		t.Fatalf("ListHosts on MaxConns=1: %v", err)
	}
	if len(hosts) != 1 || hosts[0].LongOutput != wantText {
		t.Fatalf("ListHosts decode mismatch: len=%d gotLen=%d wantLen=%d", len(hosts), len(hosts[0].LongOutput), len(wantText))
	}

	freshCodec.EvictDictionary(d.ID)
	snap, err := stReader.LoadRetention(ctx, nil)
	if err != nil {
		t.Fatalf("LoadRetention on MaxConns=1: %v", err)
	}
	if len(snap.Hosts) != 1 || snap.Hosts[0].LongOutput != wantText {
		t.Fatalf("LoadRetention decode mismatch: len=%d", len(snap.Hosts))
	}
}

func TestPruneOutputDictionariesDecoupledFromPerfdata(t *testing.T) {
	ctx := context.Background()
	scopedDSN, _ := openIsolatedTestSchema(t, ctx, "test_prunedec")

	st, err := OpenWithOptions(ctx, scopedDSN, OpenOptions{AutoMigrate: true})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	fam := "cmd:check_decoupled"
	saveOld := func(tag string, age time.Duration) int32 {
		b := []byte("decoupled-dict-" + tag + strings.Repeat("-padding", 10))
		d := outputcodec.Dictionary{
			ID:            outputcodec.DeterministicDictID(fam, b),
			FamilyKey:     fam,
			Kind:          outputcodec.DictKindRaw,
			ContentSHA256: outputcodec.SHA256Hex(string(b)),
			Bytes:         b,
			SampleCount:   4,
			CreatedAt:     now.Add(-age),
			LastUsedAt:    now.Add(-age),
		}
		if err := st.SaveOutputDictionary(ctx, d); err != nil {
			t.Fatalf("SaveOutputDictionary %s: %v", tag, err)
		}
		if _, err := st.pool.Exec(ctx, "UPDATE output_dictionaries SET created_at=$1, last_used_at=$1 WHERE dict_id=$2", now.Add(-age), d.ID); err != nil {
			t.Fatalf("backdate %s: %v", tag, err)
		}
		return d.ID
	}

	id50d := saveOld("50d", 50*24*time.Hour)
	id20d := saveOld("20d", 20*24*time.Hour)
	idNewest := saveOld("newest", 1*24*time.Hour)

	// PerfdataDays=7, OutputDictDays=45 -> 20d dict MUST survive, 50d unreferenced non-newest MUST be pruned.
	pol := store.DefaultRetentionPolicy()
	pol.PerfdataDays = 7
	pol.OutputDictDays = 45
	if _, err := st.RunRetentionMaintenance(ctx, pol); err != nil {
		t.Fatalf("RunRetentionMaintenance: %v", err)
	}
	if _, err := st.GetOutputDictionary(ctx, id50d); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected 50d dict pruned under OutputDictDays=45, got err=%v", err)
	}
	if _, err := st.GetOutputDictionary(ctx, id20d); err != nil {
		t.Fatalf("expected 20d dict kept despite PerfdataDays=7 (OutputDictDays=45), got err=%v", err)
	}
	if _, err := st.GetOutputDictionary(ctx, idNewest); err != nil {
		t.Fatalf("expected newest dict kept, got err=%v", err)
	}
}

func TestPostgresStore_Migration0013HardeningUpgrade(t *testing.T) {
	ctx := context.Background()
	scopedDSN, schema := openIsolatedTestSchema(t, ctx, "fushinban_m0013")

	st, err := OpenWithOptions(ctx, scopedDSN, OpenOptions{AutoMigrate: false, ManagePartitions: new(false)})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	defer st.Close()

	// Apply 0001..0012 first.
	preFS := fstest.MapFS{}
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		t.Fatalf("ReadDir migrations: %v", err)
	}
	for _, e := range entries {
		if e.Name() >= "0013_" {
			continue
		}
		b, err := fs.ReadFile(migrationsFS, "migrations/"+e.Name())
		if err != nil {
			t.Fatalf("ReadFile %s: %v", e.Name(), err)
		}
		preFS["migrations/"+e.Name()] = &fstest.MapFile{Data: b}
	}
	if err := migrateFromFS(ctx, st.pool, preFS, "migrations"); err != nil {
		t.Fatalf("migrate 0001..0012: %v", err)
	}

	// Seed pre-0013 data:
	// 1) host with dict_id=0, host with orphaned dict_id=999999, host with valid dict_id=50001
	if _, err := st.pool.Exec(ctx, `
		INSERT INTO output_dictionaries (dict_id, family_key, kind, content_sha256, dict_bytes, sample_count)
		VALUES (50001, 'cmd:valid', 'raw', 'sha-valid', 'dict-payload'::bytea, 4)
	`); err != nil {
		t.Fatalf("seed output_dictionaries: %v", err)
	}
	for _, row := range []struct {
		name   string
		dictID int32
		long   string
	}{
		{"h-zero-dict", 0, "plain-text"},
		{"h-orphan-dict", 999999, ""},
		{"h-valid-dict", 50001, ""},
	} {
		if _, err := st.pool.Exec(ctx, `INSERT INTO host_states (name, realm, long_output, long_output_dict_id, long_output_blob) VALUES ($1, 'All', $2, $3, 'blob'::bytea)`, row.name, row.long, row.dictID); err != nil {
			t.Fatalf("seed host_states %s: %v", row.name, err)
		}
		if _, err := st.pool.Exec(ctx, `INSERT INTO host_metadata (name) VALUES ($1)`, row.name); err != nil {
			t.Fatalf("seed host_metadata %s: %v", row.name, err)
		}
	}

	// 2) valid historical row & corrupted 1950 row in perfdata_points_default
	validHist := time.Date(2025, 6, 15, 14, 30, 0, 0, time.UTC)
	badHist := time.Date(1950, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := st.pool.Exec(ctx, `INSERT INTO perfdata_points_default (time, host_name, service_desc, metric, value, uom) VALUES ($1, 'evac-h', 'CPU', 'load', 77.5, '%'), ($2, 'bad-h', 'CPU', 'load', 1.0, '%')`, validHist, badHist); err != nil {
		t.Fatalf("seed perfdata_points_default: %v", err)
	}

	// 3) notification_outbox row with object_state for alert_latest_object_state backfill
	stateJSON, _ := json.Marshal(outboxObjectState{
		Host: &domain.HostStatus{Name: "h-backfill", State: domain.HostDown, NotificationNumber: 3},
	})
	reqJSON, _ := json.Marshal(domain.NotificationRequest{ID: "ob-bf", ObjectType: domain.ObjectHost, HostName: "h-backfill"})
	if _, err := st.pool.Exec(ctx, `
		INSERT INTO notification_outbox (id, idempotency_key, scheduler_name, request_json, object_state, status, created_at)
		VALUES ('ob-bf', 'k-bf', 'sched-1', $1::jsonb, $2::jsonb, 'delivered', NOW() - INTERVAL '1 hour')
	`, string(reqJSON), string(stateJSON)); err != nil {
		t.Fatalf("seed notification_outbox: %v", err)
	}

	// Upgrade through 0013 + 0014.
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate 0013+0014: %v", err)
	}

	// Verify C6 nullable conversion, orphan cleanup & ON DELETE RESTRICT FK enforcement.
	var zeroIsNull, orphanIsNull bool
	var validDictID int32
	if err := st.pool.QueryRow(ctx, `SELECT long_output_dict_id IS NULL FROM host_states WHERE name = 'h-zero-dict'`).Scan(&zeroIsNull); err != nil || !zeroIsNull {
		t.Fatalf("h-zero-dict expected NULL dict_id, got %v err=%v", zeroIsNull, err)
	}
	if err := st.pool.QueryRow(ctx, `SELECT long_output_dict_id IS NULL FROM host_states WHERE name = 'h-orphan-dict'`).Scan(&orphanIsNull); err != nil || !orphanIsNull {
		t.Fatalf("h-orphan-dict expected orphaned dict_id cleaned to NULL, got %v err=%v", orphanIsNull, err)
	}
	if err := st.pool.QueryRow(ctx, `SELECT long_output_dict_id FROM host_states WHERE name = 'h-valid-dict'`).Scan(&validDictID); err != nil || validDictID != 50001 {
		t.Fatalf("h-valid-dict expected dict_id=50001 preserved, got %d err=%v", validDictID, err)
	}
	if err := st.DeleteOutputDictionary(ctx, 50001); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("DeleteOutputDictionary referenced dict expected ErrConflict (FK RESTRICT), got %v", err)
	}
	if _, err := st.pool.Exec(ctx, `UPDATE host_states SET long_output_dict_id = 888888 WHERE name = 'h-zero-dict'`); !isLongOutputDictFKViolation(err) {
		t.Fatalf("expected FK 23503 violation inserting dangling dict_id, got %v", err)
	}

	// Verify C7 default evacuation, drop, and +14d partitions.
	var defExists bool
	if err := st.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname='perfdata_points_default')`, schema).Scan(&defExists); err != nil || defExists {
		t.Fatalf("perfdata_points_default must be dropped, exists=%v err=%v", defExists, err)
	}
	var evacVal float64
	if err := st.pool.QueryRow(ctx, `SELECT value FROM perfdata_points WHERE host_name = 'evac-h'`).Scan(&evacVal); err != nil || math.Abs(evacVal-77.5) > 1e-6 {
		t.Fatalf("evacuated perfdata row missing: val=%v err=%v", evacVal, err)
	}
	var badCount int
	if err := st.pool.QueryRow(ctx, `SELECT COUNT(*) FROM perfdata_points WHERE host_name = 'bad-h'`).Scan(&badCount); err != nil || badCount != 0 {
		t.Fatalf("out-of-range 1950 perfdata row should have been dropped, count=%d err=%v", badCount, err)
	}
	day14 := "perfdata_points_" + time.Now().UTC().AddDate(0, 0, 14).Format("20060102")
	var day14Exists bool
	if err := st.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname=$2)`, schema, day14).Scan(&day14Exists); err != nil || !day14Exists {
		t.Fatalf("expected +14d partition %s to exist, exists=%v err=%v", day14, day14Exists, err)
	}

	// Verify H9 alert_latest_object_state backfill works through TakeOverAlerts.
	taken, err := st.TakeOverAlerts(ctx, domain.AlertOwner{ID: "sched/1", LeaderEpoch: 1, SchedulerEpoch: 1}, map[string]int64{"h-backfill": 0})
	if err != nil || len(taken.Latest) != 1 || taken.Latest[0].HostStatus == nil || taken.Latest[0].HostStatus.NotificationNumber != 3 {
		t.Fatalf("TakeOverAlerts backfilled alert_latest_object_state mismatch: %+v err=%v", taken.Latest, err)
	}
}

func TestPostgresStore_ConcurrentPartitionDetachAndDrop(t *testing.T) {
	ctx := context.Background()
	scopedDSN, schema := openIsolatedTestSchema(t, ctx, "fushinban_detach")

	st, err := OpenWithOptions(ctx, scopedDSN, OpenOptions{AutoMigrate: true})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	oldDay := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -45)
	oldPart := "perfdata_points_" + oldDay.Format("20060102")
	if err := st.InsertPerfdata(ctx, []domain.PerfdataPoint{
		{Time: oldDay.Add(2 * time.Hour), HostName: "detach-h", ServiceDesc: "PING", Metric: "rta", Value: 5.5, UOM: "ms"},
	}); err != nil {
		t.Fatalf("InsertPerfdata expired day: %v", err)
	}
	var existsBefore bool
	if err := st.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname=$2)`, schema, oldPart).Scan(&existsBefore); err != nil || !existsBefore {
		t.Fatalf("expected %s to exist before retention, exists=%v err=%v", oldPart, existsBefore, err)
	}

	pol := store.DefaultRetentionPolicy()
	pol.PerfdataDays = 7
	if _, err := st.RunRetentionMaintenance(ctx, pol); err != nil {
		t.Fatalf("RunRetentionMaintenance: %v", err)
	}

	var existsAfter bool
	if err := st.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname=$2)`, schema, oldPart).Scan(&existsAfter); err != nil || existsAfter {
		t.Fatalf("expected %s to be detached CONCURRENTLY and dropped, exists=%v err=%v", oldPart, existsAfter, err)
	}
}

func TestPostgresStore_OpenOptionsManagePartitionsAndPgBouncer(t *testing.T) {
	ctx := context.Background()
	scopedDSN, schema := openIsolatedTestSchema(t, ctx, "fushinban_opts")

	// Migrate once first so schema exists, then test ManagePartitions=false on an extra future day.
	stInit, err := OpenWithOptions(ctx, scopedDSN, OpenOptions{AutoMigrate: true})
	if err != nil {
		t.Fatalf("Open init: %v", err)
	}
	stInit.Close()

	// Opening with ManagePartitions=false and PerfdataPartitionDaysAhead=25 must NOT create day+25.
	stNoPart, err := OpenWithOptions(ctx, scopedDSN, OpenOptions{
		AutoMigrate:                false,
		ManagePartitions:           new(false),
		PerfdataPartitionDaysAhead: 25,
	})
	if err != nil {
		t.Fatalf("Open ManagePartitions=false: %v", err)
	}
	day25 := "perfdata_points_" + time.Now().UTC().AddDate(0, 0, 25).Format("20060102")
	var exists25 bool
	if err := stNoPart.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname=$2)`, schema, day25).Scan(&exists25); err != nil || exists25 {
		t.Fatalf("ManagePartitions=false should not create %s, exists=%v err=%v", day25, exists25, err)
	}
	stNoPart.Close()

	// Opening with PgBouncerTransactionPool=true uses QueryExecModeSimpleProtocol and works end-to-end.
	stPgb, err := OpenWithOptions(ctx, scopedDSN, OpenOptions{
		AutoMigrate:              false,
		ManagePartitions:         new(false),
		PgBouncerTransactionPool: true,
	})
	if err != nil {
		t.Fatalf("Open PgBouncerTransactionPool=true: %v", err)
	}
	defer stPgb.Close()

	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := stPgb.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "pgb-host", Realm: "All", State: domain.HostUp, Output: "ok", UpdatedAt: now,
	}); err != nil {
		t.Fatalf("PgBouncer UpsertHostStatus: %v", err)
	}
	perfRaw, _ := json.Marshal(domain.PerfdataBatchPayload{
		Points: []domain.PerfdataPoint{{Time: now, HostName: "pgb-host", Metric: "rtt", Value: 3.1, UOM: "ms"}},
	})
	if err := stPgb.ApplyBroksBatchWithCursor(ctx, "sched-pgb", 1, []domain.Brok{
		{Seq: 1, Type: domain.BrokPerfdata, Source: "sched-pgb", Timestamp: now, Payload: perfRaw},
	}, 1); err != nil {
		t.Fatalf("PgBouncer ApplyBroksBatchWithCursor CopyFrom: %v", err)
	}
	pts, err := stPgb.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: "pgb-host", Metric: "rtt", From: now.Add(-time.Minute), To: now.Add(time.Minute),
	})
	if err != nil || len(pts) != 1 {
		t.Fatalf("PgBouncer QueryPerfdata: len=%d err=%v", len(pts), err)
	}
	hosts, _, total, err := stPgb.ListHostsKeyset(ctx, store.HostFilter{Sort: "impact", Limit: 5, SkipCount: true})
	if err != nil || total != -1 || len(hosts) != 1 {
		t.Fatalf("PgBouncer ListHostsKeyset: len=%d total=%d err=%v", len(hosts), total, err)
	}
}

func TestPostgresStore_LoadRetentionChunked(t *testing.T) {
	ctx := context.Background()
	scopedDSN, _ := openIsolatedTestSchema(t, ctx, "fushinban_chunkret")

	st, err := OpenWithOptions(ctx, scopedDSN, OpenOptions{AutoMigrate: true})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC().Truncate(time.Microsecond)
	// Seed 2 hosts that fall in chunk 0 (index 0) and chunk 1 (index 2050).
	for _, name := range []string{"chunk-host-first", "chunk-host-second"} {
		if err := st.UpsertHostStatus(ctx, domain.HostStatus{
			Name: name, Realm: "All", State: domain.HostUp, Output: "ok", UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.UpsertServiceStatus(ctx, domain.ServiceStatus{
			HostName: name, Description: "PING", Realm: "All", State: domain.ServiceOK, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.UpsertComment(ctx, domain.Comment{
			ID: "cmt-" + name, ObjectType: domain.ObjectHost, HostName: name, Author: "ops", Content: "hi", CreatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	hostNames := make([]string, 2055)
	hostNames[0] = "chunk-host-first"
	for i := 1; i < 2054; i++ {
		hostNames[i] = fmt.Sprintf("pad-missing-%04d", i)
	}
	hostNames[2054] = "chunk-host-second"

	snap, err := st.LoadRetention(ctx, hostNames)
	if err != nil {
		t.Fatalf("LoadRetention(2055 hostNames): %v", err)
	}
	if len(snap.Hosts) != 2 || len(snap.Services) != 2 || len(snap.Comments) != 2 {
		t.Fatalf("LoadRetention chunked mismatch: hosts=%d svcs=%d comments=%d", len(snap.Hosts), len(snap.Services), len(snap.Comments))
	}
}

func TestPostgresStore_ErrorMappingAndRetryable(t *testing.T) {
	if err := mapPGError(&pgconn.PgError{Code: "23514", ConstraintName: "chk_x"}); !errors.Is(err, store.ErrValidation) || store.IsRetryable(err) {
		t.Fatalf("23514 expected ErrValidation non-retryable, got %v", err)
	}
	if err := mapPGError(&pgconn.PgError{Code: "23505"}); !errors.Is(err, store.ErrConflict) || store.IsRetryable(err) {
		t.Fatalf("23505 expected ErrConflict non-retryable, got %v", err)
	}
	if err := mapPGError(&pgconn.PgError{Code: "23503"}); !errors.Is(err, store.ErrConflict) || store.IsRetryable(err) {
		t.Fatalf("23503 expected ErrConflict non-retryable, got %v", err)
	}
	for _, code := range []string{"08000", "08006", "40001", "40P01", "53300", "55P03", "57P01", "57P02", "57P03"} {
		err := mapPGError(&pgconn.PgError{Code: code})
		if !errors.Is(err, store.ErrTransient) || !store.IsRetryable(err) {
			t.Fatalf("SQLSTATE %s expected ErrTransient+IsRetryable, got %v", code, err)
		}
	}
	connErr := mapPGError(&pgconn.ConnectError{})
	if !errors.Is(connErr, store.ErrTransient) || !store.IsRetryable(connErr) {
		t.Fatalf("ConnectError expected ErrTransient+IsRetryable, got %v", connErr)
	}
	for _, nonRetry := range []error{nil, store.ErrNotFound, store.ErrValidation, store.ErrConflict, store.ErrLastAdmin} {
		if store.IsRetryable(nonRetry) {
			t.Fatalf("expected IsRetryable(%v) == false", nonRetry)
		}
	}
}

func TestPostgresStore_QueryPlansTrgmAndKeysetUnion(t *testing.T) {
	ctx := context.Background()
	scopedDSN, _ := openIsolatedTestSchema(t, ctx, "fushinban_plan")

	st, err := OpenWithOptions(ctx, scopedDSN, OpenOptions{AutoMigrate: true})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Verify ?q= splits metadata search from output search via UNION (H11).
	whereH, argsH, _ := buildHostFilterWhere(store.HostFilter{Query: "needle"})
	if !strings.Contains(whereH, "UNION SELECT hs_q.name FROM host_states hs_q") {
		t.Fatalf("host ?q= filter missing UNION split: %s", whereH)
	}
	var planLine string
	if err := st.pool.QueryRow(ctx, "EXPLAIN SELECT "+hostCols(true)+hostFromSQL+whereH, argsH...).Scan(&planLine); err != nil {
		t.Fatalf("EXPLAIN host ?q= query failed: %v", err)
	}

	whereS, argsS, _ := buildServiceFilterWhere(store.ServiceFilter{Query: "needle"})
	if !strings.Contains(whereS, "UNION SELECT ss_q.host_name, ss_q.description FROM service_states ss_q") {
		t.Fatalf("service ?q= filter missing UNION split: %s", whereS)
	}
	if err := st.pool.QueryRow(ctx, "EXPLAIN SELECT "+serviceCols(true)+serviceFromSQL+whereS, argsS...).Scan(&planLine); err != nil {
		t.Fatalf("EXPLAIN service ?q= query failed: %v", err)
	}

	// Verify mixed-direction keyset pagination emits 3-branch UNION ALL (H12).
	for _, sortKey := range []string{"impact", "state"} {
		sqlH, kArgsH := buildHostKeysetSQL(store.HostFilter{Sort: sortKey, Limit: 10, OmitLongOutput: true}, sortKey, "", nil, true, store.HostCursor{Sort: sortKey, Impact: 3, State: 1, Name: "h1"})
		if strings.Count(sqlH, "UNION ALL") != 2 {
			t.Fatalf("host keyset(%s) expected 3-branch UNION ALL, got: %s", sortKey, sqlH)
		}
		if err := st.pool.QueryRow(ctx, "EXPLAIN "+sqlH, kArgsH...).Scan(&planLine); err != nil {
			t.Fatalf("EXPLAIN host keyset(%s) failed: %v", sortKey, err)
		}
		sqlS, kArgsS := buildServiceKeysetSQL(store.ServiceFilter{Sort: sortKey, Limit: 10, OmitLongOutput: true}, sortKey, "", nil, true, store.ServiceCursor{Sort: sortKey, Impact: 3, State: 2, HostName: "h1", Description: "HTTP"})
		if strings.Count(sqlS, "UNION ALL") != 2 {
			t.Fatalf("service keyset(%s) expected 3-branch UNION ALL, got: %s", sortKey, sqlS)
		}
		if err := st.pool.QueryRow(ctx, "EXPLAIN "+sqlS, kArgsS...).Scan(&planLine); err != nil {
			t.Fatalf("EXPLAIN service keyset(%s) failed: %v", sortKey, err)
		}
	}

	// Verify root-problem severity partial indexes satisfy ordered LIMIT scans without full sorts.
	tx, err := st.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin EXPLAIN tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off; SET LOCAL enable_bitmapscan = off"); err != nil {
		t.Fatalf("SET LOCAL scan flags: %v", err)
	}
	for _, tc := range []struct {
		index string
		sql   string
	}{
		{
			index: "idx_host_states_root_problems_severity",
			sql: `EXPLAIN SELECT hs.name FROM host_states hs
				WHERE hs.is_problem = TRUE AND hs.state IN (1, 2)
				ORDER BY hs.effective_business_impact DESC, (CASE hs.state WHEN 1 THEN 5 ELSE 3 END) DESC, hs.name COLLATE "C" ASC
				LIMIT 10`,
		},
		{
			index: "idx_service_states_root_problems_severity",
			sql: `EXPLAIN SELECT ss.host_name, ss.description FROM service_states ss
				WHERE ss.is_problem = TRUE AND ss.state IN (1, 2, 3)
				ORDER BY ss.effective_business_impact DESC, (CASE ss.state WHEN 2 THEN 4 WHEN 3 THEN 2 ELSE 1 END) DESC, ss.host_name COLLATE "C" ASC, ss.description COLLATE "C" ASC
				LIMIT 10`,
		},
	} {
		rows, err := tx.Query(ctx, tc.sql)
		if err != nil {
			t.Fatalf("EXPLAIN %s: %v", tc.index, err)
		}
		var plan strings.Builder
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				rows.Close()
				t.Fatalf("scan plan %s: %v", tc.index, err)
			}
			plan.WriteString(line)
			plan.WriteByte('\n')
		}
		rows.Close()
		if !strings.Contains(plan.String(), tc.index) || strings.Contains(plan.String(), "Sort ") {
			t.Fatalf("expected index-ordered scan using %s without Sort, got:\n%s", tc.index, plan.String())
		}
	}
}
