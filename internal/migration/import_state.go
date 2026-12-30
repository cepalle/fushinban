// SPDX-License-Identifier: AGPL-3.0-or-later

package migration

import (
	"bufio"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

const (
	scannerInitBufBytes   = 64 * 1024
	scannerMaxLineBytes   = 16 * 1024 * 1024
	maxImportWarnings     = 200
	legacyImportBrokSrc   = "legacy-import"
	legacyImportLRUCap    = 65536
	legacyImportBatchSize = 500
)

// LegacyDataImportOptions specifies legacy Nagios/Shinken runtime and history inputs.
type LegacyDataImportOptions struct {
	RetentionFile string      // Nagios/Shinken retention.dat or status.dat path
	LogFiles      []string    // nagios.log / shinken.log / archives/*.log paths (or directories)
	PerfdataFiles []string    // Nagios/Shinken host/service perfdata spool files (or directories)
	WhisperFiles  []string    // Graphite Whisper (.wsp) binary files (or directories)
	RRDXMLFiles   []string    // rrdtool dump (.xml) files (or directories)
	DryRun        bool        // Parse and report counts without mutating the store
	RunRollups    bool        // Trigger hourly perfdata rollups with full backfill after importing perfdata
	Clock         clock.Clock // Optional deterministic clock fallback
}

// LegacyDataImportReport summarizes every imported record for zero-loss verification.
type LegacyDataImportReport struct {
	DryRun           bool     `json:"dry_run"`
	HostsImported    int      `json:"hosts_imported"`
	ServicesImported int      `json:"services_imported"`
	Downtimes        int      `json:"downtimes"`
	ContactDowntimes int      `json:"contact_downtimes"`
	Acknowledgements int      `json:"acknowledgements"`
	Comments         int      `json:"comments"`
	StateHistory     int      `json:"state_history"`
	Notifications    int      `json:"notifications"`
	PerfdataPoints   int      `json:"perfdata_points"`
	RollupsCreated   int64    `json:"rollups_created,omitempty"`
	Warnings         []string `json:"warnings,omitempty"`
}

func (r *LegacyDataImportReport) addWarning(msg string) {
	if len(r.Warnings) < maxImportWarnings {
		r.Warnings = append(r.Warnings, msg)
	}
}

// ImportLegacyData reads legacy Nagios/Shinken retention.dat/status.dat, archive logs,
// and perfdata spool logs and imports them idempotently into a Shinken-Go Store.
func ImportLegacyData(ctx context.Context, st store.Store, opts LegacyDataImportOptions) (*LegacyDataImportReport, error) {
	now := time.Now().UTC()
	if opts.Clock != nil {
		now = opts.Clock.Now().UTC()
	}
	return ImportLegacyDataWithTime(ctx, st, opts, now)
}

// ImportLegacyDataWithTime imports legacy Nagios/Shinken runtime, log, and perfdata
// files using an explicit deterministic timestamp now (UTC).
func ImportLegacyDataWithTime(ctx context.Context, st store.Store, opts LegacyDataImportOptions, now time.Time) (*LegacyDataImportReport, error) {
	if !opts.DryRun && st == nil {
		return nil, fmt.Errorf("store is required when dry-run is false")
	}
	if now.IsZero() {
		if opts.Clock != nil {
			now = opts.Clock.Now().UTC()
		} else {
			now = time.Now().UTC()
		}
	} else {
		now = now.UTC()
	}

	report := &LegacyDataImportReport{DryRun: opts.DryRun}

	if strings.TrimSpace(opts.RetentionFile) != "" {
		if err := importRetentionDat(ctx, st, opts.RetentionFile, opts.DryRun, now, report); err != nil {
			return report, err
		}
	}

	logPaths, err := expandInputFiles(opts.LogFiles)
	if err != nil {
		return report, err
	}
	if len(logPaths) > 0 {
		seenHist := newBoundedLRU(legacyImportLRUCap)
		seenNotif := newBoundedLRU(legacyImportLRUCap)
		for _, p := range logPaths {
			if err := importNagiosLog(ctx, st, p, opts.DryRun, seenHist, seenNotif, report); err != nil {
				return report, err
			}
		}
	}

	perfPaths, err := expandInputFiles(opts.PerfdataFiles)
	if err != nil {
		return report, err
	}
	whisperPaths, err := expandInputFiles(opts.WhisperFiles)
	if err != nil {
		return report, err
	}
	rrdXMLPaths, err := expandInputFiles(opts.RRDXMLFiles)
	if err != nil {
		return report, err
	}
	if len(perfPaths) > 0 || len(whisperPaths) > 0 || len(rrdXMLPaths) > 0 {
		seenPerf := newBoundedLRU(legacyImportLRUCap)
		for _, p := range perfPaths {
			if err := importPerfdataLog(ctx, st, p, opts.DryRun, seenPerf, report); err != nil {
				return report, err
			}
		}
		if len(whisperPaths) > 0 {
			if err := ImportWhisperFiles(ctx, st, whisperPaths, opts.DryRun, seenPerf, report); err != nil {
				return report, err
			}
		}
		if len(rrdXMLPaths) > 0 {
			if err := ImportRRDXMLFiles(ctx, st, rrdXMLPaths, opts.DryRun, seenPerf, report); err != nil {
				return report, err
			}
		}
	}

	if !opts.DryRun && opts.RunRollups && report.PerfdataPoints > 0 {
		policy := store.DefaultRetentionPolicy()
		policy.BackfillRollups = true
		stats, err := st.RunRetentionMaintenance(ctx, policy)
		if err != nil {
			report.addWarning(fmt.Sprintf("post-import hourly rollup warning: %v", err))
		} else {
			report.RollupsCreated = stats.RolledUpLastRun
		}
	}

	return report, nil
}

// boundedLRU tracks recently seen uint64 idempotency hashes with strictly bounded memory.
type boundedLRU struct {
	cap   int
	ll    *list.List
	items map[uint64]*list.Element
}

func newBoundedLRU(capacity int) *boundedLRU {
	if capacity <= 0 {
		capacity = legacyImportLRUCap
	}
	return &boundedLRU{
		cap:   capacity,
		ll:    list.New(),
		items: make(map[uint64]*list.Element, min(capacity, 1024)),
	}
}

func (c *boundedLRU) seenOrAdd(key uint64) bool {
	if el, ok := c.items[key]; ok {
		c.ll.MoveToFront(el)
		return true
	}
	el := c.ll.PushFront(key)
	c.items[key] = el
	if c.ll.Len() > c.cap {
		tail := c.ll.Back()
		if tail != nil {
			c.ll.Remove(tail)
			if k, ok := tail.Value.(uint64); ok {
				delete(c.items, k)
			}
		}
	}
	return false
}

func expandInputFiles(inputs []string) ([]string, error) {
	var out []string
	seen := make(map[string]bool)
	for _, raw := range inputs {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		info, err := os.Stat(p)
		if err != nil {
			return nil, fmt.Errorf("stat %s: %w", p, err)
		}
		if !info.IsDir() {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
			continue
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return nil, fmt.Errorf("read dir %s: %w", p, err)
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			full := filepath.Join(p, e.Name())
			if !seen[full] {
				seen[full] = true
				out = append(out, full)
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

// openStreamingScanner opens path for streaming line-by-line reading with a large
// buffer (no full-file os.ReadFile), handling UTF-8/UTF-16LE/UTF-16BE BOMs cleanly.
func openStreamingScanner(path string) (*bufio.Scanner, io.Closer, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	br := bufio.NewReaderSize(f, scannerInitBufBytes)
	var r io.Reader = br

	if bom, peekErr := br.Peek(3); peekErr == nil && bom[0] == 0xEF && bom[1] == 0xBB && bom[2] == 0xBF {
		if _, err := br.Discard(3); err != nil {
			_ = f.Close()
			return nil, nil, err
		}
	} else if bom2, peekErr2 := br.Peek(2); peekErr2 == nil {
		if bom2[0] == 0xFF && bom2[1] == 0xFE {
			if _, err := br.Discard(2); err != nil {
				_ = f.Close()
				return nil, nil, err
			}
			r = &utf16StreamReader{br: br, order: binary.LittleEndian}
		} else if bom2[0] == 0xFE && bom2[1] == 0xFF {
			if _, err := br.Discard(2); err != nil {
				_ = f.Close()
				return nil, nil, err
			}
			r = &utf16StreamReader{br: br, order: binary.BigEndian}
		}
	}

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, scannerInitBufBytes), scannerMaxLineBytes)
	return sc, f, nil
}

// utf16StreamReader decodes UTF-16LE/BE streams incrementally into UTF-8 bytes in O(1) memory.
type utf16StreamReader struct {
	br       *bufio.Reader
	order    binary.ByteOrder
	pending  []byte
	highSurr rune
	eof      bool
}

func (u *utf16StreamReader) Read(p []byte) (int, error) {
	if len(u.pending) > 0 {
		n := copy(p, u.pending)
		u.pending = u.pending[n:]
		return n, nil
	}
	if u.eof {
		return 0, io.EOF
	}
	var raw [4096]byte
	nRead, err := io.ReadFull(u.br, raw[:])
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		u.eof = true
		err = nil
	}
	if err != nil {
		return 0, err
	}
	nPairs := nRead / 2
	if nPairs == 0 {
		if u.highSurr != 0 {
			u.highSurr = 0
			u.pending = utf8.AppendRune(u.pending[:0], utf8.RuneError)
			n := copy(p, u.pending)
			u.pending = u.pending[n:]
			return n, nil
		}
		return 0, io.EOF
	}
	out := make([]byte, 0, nPairs*3)
	for i := range nPairs {
		code := rune(u.order.Uint16(raw[i*2 : i*2+2]))
		if u.highSurr != 0 {
			if code >= 0xDC00 && code <= 0xDFFF {
				out = utf8.AppendRune(out, utf16.DecodeRune(u.highSurr, code))
				u.highSurr = 0
				continue
			}
			out = utf8.AppendRune(out, utf8.RuneError)
			u.highSurr = 0
		}
		if code >= 0xD800 && code <= 0xDBFF {
			u.highSurr = code
			continue
		}
		if code == 0 || code == '\uFEFF' {
			continue
		}
		if code >= 0xDC00 && code <= 0xDFFF {
			out = utf8.AppendRune(out, utf8.RuneError)
			continue
		}
		out = utf8.AppendRune(out, code)
	}
	n := copy(p, out)
	if n < len(out) {
		u.pending = append(u.pending[:0], out[n:]...)
	}
	return n, nil
}

func parseIntDef(raw string, def int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil {
		return n
	}
	return def
}

func parseFloatDef(raw string, def float64) float64 {
	if f, err := strconv.ParseFloat(strings.TrimSpace(raw), 64); err == nil {
		return f
	}
	return def
}

func parseDatBool(raw string, def bool) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return def
	}
	return s == "1" || s == "true" || s == "yes"
}

func parseStateType(raw string) domain.StateType {
	s := strings.ToUpper(strings.TrimSpace(raw))
	if s == "0" || s == "SOFT" {
		return domain.StateSoft
	}
	return domain.StateHard
}

func parseUnixPtr(raw string) *time.Time {
	s := strings.TrimSpace(raw)
	if s == "" || s == "0" {
		return nil
	}
	sec, err := strconv.ParseInt(s, 10, 64)
	if err != nil || sec <= 0 {
		return nil
	}
	t := time.Unix(sec, 0).UTC()
	return &t
}

func parseUnixVal(raw string, fallback time.Time) time.Time {
	if p := parseUnixPtr(raw); p != nil {
		return *p
	}
	return fallback
}

func stableLegacyID(prefix string, parts ...string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(prefix))
	for _, p := range parts {
		_, _ = h.Write([]byte{0x1f})
		_, _ = h.Write([]byte(p))
	}
	var sum [32]byte
	h.Sum(sum[:0])
	return prefix + "-" + hex.EncodeToString(sum[:8])
}

func deterministicBrokSeq(kind string, parts ...string) uint64 {
	h := sha256.New()
	_, _ = h.Write([]byte(kind))
	for _, p := range parts {
		_, _ = h.Write([]byte{0x1f})
		_, _ = h.Write([]byte(p))
	}
	var sum [32]byte
	h.Sum(sum[:0])
	seq := binary.BigEndian.Uint64(sum[:8]) & 0x7FFFFFFFFFFFFFFF
	if seq == 0 {
		return 1
	}
	return seq
}
