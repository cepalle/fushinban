// SPDX-License-Identifier: AGPL-3.0-or-later

package migration

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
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
	"github.com/cepalle/shinken-go/internal/perfdata"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/textenc"
)

const (
	scannerInitBufBytes = 64 * 1024
	scannerMaxLineBytes = 16 * 1024 * 1024
	maxImportWarnings   = 200
)

// LegacyDataImportOptions specifies legacy Nagios/Shinken runtime and history inputs.
type LegacyDataImportOptions struct {
	RetentionFile string      // Nagios/Shinken retention.dat or status.dat path
	LogFiles      []string    // nagios.log / shinken.log / archives/*.log paths (or directories)
	PerfdataFiles []string    // Nagios/Shinken host/service perfdata spool files (or directories)
	DryRun        bool        // Parse and report counts without mutating the store
	RunRollups    bool        // Trigger PostgreSQL hourly perfdata rollups after importing perfdata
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
		dedup := newLogImportDeduper(st, opts.DryRun)
		for _, p := range logPaths {
			if err := importNagiosLog(ctx, st, p, opts.DryRun, dedup, report); err != nil {
				return report, err
			}
		}
	}

	perfPaths, err := expandInputFiles(opts.PerfdataFiles)
	if err != nil {
		return report, err
	}
	if len(perfPaths) > 0 {
		seenPerf := make(map[perfDedupKey]struct{})
		for _, p := range perfPaths {
			if err := importPerfdataLog(ctx, st, p, opts.DryRun, now, seenPerf, report); err != nil {
				return report, err
			}
		}
	}

	if !opts.DryRun && opts.RunRollups && report.PerfdataPoints > 0 {
		stats, err := st.RunRetentionMaintenance(ctx, store.DefaultRetentionPolicy())
		if err != nil {
			report.addWarning(fmt.Sprintf("post-import hourly rollup warning: %v", err))
		} else {
			report.RollupsCreated = stats.RolledUpLastRun
		}
	}

	return report, nil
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
	if err == io.EOF || err == io.ErrUnexpectedEOF {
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
			if utf16.IsSurrogate(code) {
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
		if utf16.IsSurrogate(code) {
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

type datBlock struct {
	kind   string
	fields map[string]string
}

func importRetentionDat(ctx context.Context, st store.Store, path string, dryRun bool, now time.Time, report *LegacyDataImportReport) error {
	sc, closer, err := openStreamingScanner(path)
	if err != nil {
		return fmt.Errorf("open retention file %s: %w", path, err)
	}
	defer func() { _ = closer.Close() }()

	var cur *datBlock
	blockIdx := 0

	for sc.Scan() {
		line := strings.TrimSpace(textenc.DecodeBytes(sc.Bytes()))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if cur == nil {
			if strings.HasSuffix(line, "{") {
				kind := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(line, "{")))
				cur = &datBlock{kind: kind, fields: make(map[string]string)}
			}
			continue
		}
		if line == "}" {
			if err := applyRetentionBlock(ctx, st, *cur, blockIdx, dryRun, now, report); err != nil {
				return err
			}
			blockIdx++
			cur = nil
			continue
		}
		if eq := strings.IndexByte(line, '='); eq > 0 {
			k := strings.ToLower(strings.TrimSpace(line[:eq]))
			v := strings.TrimSpace(line[eq+1:])
			cur.fields[k] = v
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("scan retention file %s: %w", path, err)
	}
	return nil
}

func parseCheckedHostState(raw string, fallback domain.HostState, hostName, field string, report *LegacyDataImportReport) domain.HostState {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil {
		report.addWarning(fmt.Sprintf("host %s: invalid %s %q, defaulting to %s", hostName, field, raw, domain.HostPending))
		return domain.HostPending
	}
	st, ok := domain.ValidHostState(n)
	if !ok {
		report.addWarning(fmt.Sprintf("host %s: out-of-range %s %d, defaulting to %s", hostName, field, n, domain.HostPending))
		return domain.HostPending
	}
	return st
}

func parseCheckedServiceState(raw string, fallback domain.ServiceState, hostName, desc, field string, report *LegacyDataImportReport) domain.ServiceState {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil {
		report.addWarning(fmt.Sprintf("service %s/%s: invalid %s %q, defaulting to %s", hostName, desc, field, raw, domain.ServicePending))
		return domain.ServicePending
	}
	st, ok := domain.ValidServiceState(n)
	if !ok {
		report.addWarning(fmt.Sprintf("service %s/%s: out-of-range %s %d, defaulting to %s", hostName, desc, field, n, domain.ServicePending))
		return domain.ServicePending
	}
	return st
}

func applyRetentionBlock(ctx context.Context, st store.Store, b datBlock, idx int, dryRun bool, now time.Time, report *LegacyDataImportReport) error {
	switch b.kind {
	case "host", "hoststatus":
		hostName := b.fields["host_name"]
		if hostName == "" {
			return nil
		}
		hostState := parseCheckedHostState(b.fields["current_state"], domain.HostUp, hostName, "current_state", report)
		lastHardState := parseCheckedHostState(b.fields["last_hard_state"], hostState, hostName, "last_hard_state", report)
		hs := domain.HostStatus{
			Name:                 hostName,
			Alias:                defaultStr(b.fields["alias"], hostName),
			Address:              defaultStr(b.fields["address"], hostName),
			Realm:                defaultStr(b.fields["realm"], "All"),
			State:                hostState,
			LastHardState:        lastHardState,
			StateType:            parseStateType(b.fields["state_type"]),
			Attempt:              parseIntDef(b.fields["current_attempt"], 1),
			MaxAttempts:          parseIntDef(b.fields["max_attempts"], 3),
			Output:               b.fields["plugin_output"],
			LongOutput:           strings.ReplaceAll(b.fields["long_plugin_output"], `\n`, "\n"),
			PerfdataRaw:          b.fields["performance_data"],
			LastCheck:            parseUnixPtr(b.fields["last_check"]),
			NextCheck:            parseUnixPtr(b.fields["next_check"]),
			LastStateChange:      parseUnixPtr(b.fields["last_state_change"]),
			LastHardStateChange:  parseUnixPtr(b.fields["last_hard_state_change"]),
			Acknowledged:         parseDatBool(b.fields["problem_has_been_acknowledged"], false),
			InDowntime:           parseIntDef(b.fields["scheduled_downtime_depth"], 0) > 0,
			DowntimeDepth:        parseIntDef(b.fields["scheduled_downtime_depth"], 0),
			Flapping:             parseDatBool(b.fields["is_flapping"], false),
			PercentStateChange:   parseFloatDef(b.fields["percent_state_change"], 0),
			ActiveChecksEnabled:  parseDatBool(b.fields["active_checks_enabled"], true),
			PassiveChecksEnabled: parseDatBool(b.fields["passive_checks_enabled"], true),
			NotificationsEnabled: parseDatBool(b.fields["notifications_enabled"], true),
			NotificationNumber:   parseIntDef(b.fields["current_notification_number"], 0),
			LastNotification:     parseUnixPtr(b.fields["last_notification"]),
			BusinessImpact:       domain.BusinessImpact(parseIntDef(b.fields["business_impact"], int(domain.ImpactMedium))).Clamp(),
			EffectiveBusinessImpact: domain.BusinessImpact(
				parseIntDef(b.fields["business_impact"], int(domain.ImpactMedium)),
			).Clamp(),
			UpdatedAt: now,
		}
		if !dryRun {
			if err := st.UpsertHostStatus(ctx, hs); err != nil {
				return fmt.Errorf("upsert host %s: %w", hostName, err)
			}
		}
		report.HostsImported++

		if hs.Acknowledged {
			ack := domain.Acknowledgement{
				ID:         stableLegacyID("ack-host", hostName, "", b.fields["last_state_change"]),
				ObjectType: domain.ObjectHost,
				HostName:   hostName,
				Author:     defaultStr(b.fields["acknowledgement_author"], "legacy-migration"),
				Comment:    defaultStr(b.fields["acknowledgement_comment"], "Migrated active host acknowledgement"),
				Sticky:     parseIntDef(b.fields["acknowledgement_type"], 1) == 2,
				Persistent: true,
				Active:     true,
				CreatedAt:  now,
			}
			if !dryRun {
				if err := st.UpsertAcknowledgement(ctx, ack); err != nil {
					return fmt.Errorf("upsert host ack %s: %w", hostName, err)
				}
			}
			report.Acknowledgements++
		}

	case "service", "servicestatus":
		hostName := b.fields["host_name"]
		desc := b.fields["service_description"]
		if hostName == "" || desc == "" {
			return nil
		}
		svcState := parseCheckedServiceState(b.fields["current_state"], domain.ServiceOK, hostName, desc, "current_state", report)
		lastHardState := parseCheckedServiceState(b.fields["last_hard_state"], svcState, hostName, desc, "last_hard_state", report)
		ss := domain.ServiceStatus{
			HostName:             hostName,
			Description:          desc,
			DisplayName:          defaultStr(b.fields["display_name"], desc),
			Realm:                defaultStr(b.fields["realm"], "All"),
			State:                svcState,
			LastHardState:        lastHardState,
			StateType:            parseStateType(b.fields["state_type"]),
			Attempt:              parseIntDef(b.fields["current_attempt"], 1),
			MaxAttempts:          parseIntDef(b.fields["max_attempts"], 3),
			Output:               b.fields["plugin_output"],
			LongOutput:           strings.ReplaceAll(b.fields["long_plugin_output"], `\n`, "\n"),
			PerfdataRaw:          b.fields["performance_data"],
			LastCheck:            parseUnixPtr(b.fields["last_check"]),
			NextCheck:            parseUnixPtr(b.fields["next_check"]),
			LastStateChange:      parseUnixPtr(b.fields["last_state_change"]),
			LastHardStateChange:  parseUnixPtr(b.fields["last_hard_state_change"]),
			Acknowledged:         parseDatBool(b.fields["problem_has_been_acknowledged"], false),
			InDowntime:           parseIntDef(b.fields["scheduled_downtime_depth"], 0) > 0,
			DowntimeDepth:        parseIntDef(b.fields["scheduled_downtime_depth"], 0),
			Flapping:             parseDatBool(b.fields["is_flapping"], false),
			PercentStateChange:   parseFloatDef(b.fields["percent_state_change"], 0),
			ActiveChecksEnabled:  parseDatBool(b.fields["active_checks_enabled"], true),
			PassiveChecksEnabled: parseDatBool(b.fields["passive_checks_enabled"], true),
			NotificationsEnabled: parseDatBool(b.fields["notifications_enabled"], true),
			NotificationNumber:   parseIntDef(b.fields["current_notification_number"], 0),
			LastNotification:     parseUnixPtr(b.fields["last_notification"]),
			BusinessImpact:       domain.BusinessImpact(parseIntDef(b.fields["business_impact"], int(domain.ImpactMedium))).Clamp(),
			EffectiveBusinessImpact: domain.BusinessImpact(
				parseIntDef(b.fields["business_impact"], int(domain.ImpactMedium)),
			).Clamp(),
			UpdatedAt: now,
		}
		if !dryRun {
			if err := st.UpsertServiceStatus(ctx, ss); err != nil {
				return fmt.Errorf("upsert service %s/%s: %w", hostName, desc, err)
			}
		}
		report.ServicesImported++

		if ss.Acknowledged {
			ack := domain.Acknowledgement{
				ID:          stableLegacyID("ack-svc", hostName, desc, b.fields["last_state_change"]),
				ObjectType:  domain.ObjectService,
				HostName:    hostName,
				ServiceDesc: desc,
				Author:      defaultStr(b.fields["acknowledgement_author"], "legacy-migration"),
				Comment:     defaultStr(b.fields["acknowledgement_comment"], "Migrated active service acknowledgement"),
				Sticky:      parseIntDef(b.fields["acknowledgement_type"], 1) == 2,
				Persistent:  true,
				Active:      true,
				CreatedAt:   now,
			}
			if !dryRun {
				if err := st.UpsertAcknowledgement(ctx, ack); err != nil {
					return fmt.Errorf("upsert service ack %s/%s: %w", hostName, desc, err)
				}
			}
			report.Acknowledgements++
		}

	case "hostdowntime", "servicedowntime":
		hostName := b.fields["host_name"]
		if hostName == "" {
			return nil
		}
		svcDesc := b.fields["service_description"]
		objType := domain.ObjectHost
		if b.kind == "servicedowntime" || svcDesc != "" {
			objType = domain.ObjectService
		}
		startT := parseUnixVal(b.fields["start_time"], now)
		endT := parseUnixVal(b.fields["end_time"], startT.Add(time.Hour))
		if !endT.After(startT) {
			return nil
		}
		id := b.fields["downtime_id"]
		if id == "" {
			id = stableLegacyID("dt", hostName, svcDesc, fmt.Sprintf("%d-%d", startT.Unix(), idx))
		} else {
			id = "legacy-dt-" + id
		}
		dt := domain.Downtime{
			ID:          id,
			ObjectType:  objType,
			HostName:    hostName,
			ServiceDesc: svcDesc,
			Author:      defaultStr(b.fields["author"], "legacy-migration"),
			Comment:     b.fields["comment"],
			StartTime:   startT,
			EndTime:     endT,
			Active:      !now.Before(startT) && now.Before(endT),
			Cancelled:   false,
			CreatedAt:   parseUnixVal(b.fields["entry_time"], now),
		}
		if !dryRun {
			if err := st.UpsertDowntime(ctx, dt); err != nil {
				return fmt.Errorf("upsert downtime %s: %w", dt.ID, err)
			}
		}
		report.Downtimes++

	case "contactdowntime":
		contact := b.fields["contact_name"]
		if contact == "" {
			return nil
		}
		startT := parseUnixVal(b.fields["start_time"], now)
		endT := parseUnixVal(b.fields["end_time"], startT.Add(time.Hour))
		if !endT.After(startT) {
			return nil
		}
		id := b.fields["downtime_id"]
		if id == "" {
			id = stableLegacyID("cdt", contact, "", fmt.Sprintf("%d-%d", startT.Unix(), idx))
		} else {
			id = "legacy-cdt-" + id
		}
		cdt := domain.ContactDowntime{
			ID:          id,
			ContactName: contact,
			Author:      defaultStr(b.fields["author"], "legacy-migration"),
			Comment:     b.fields["comment"],
			StartTime:   startT,
			EndTime:     endT,
			Active:      !now.Before(startT) && now.Before(endT),
			Cancelled:   false,
			CreatedAt:   parseUnixVal(b.fields["entry_time"], now),
		}
		if !dryRun {
			if err := st.UpsertContactDowntime(ctx, cdt); err != nil {
				return fmt.Errorf("upsert contact downtime %s: %w", cdt.ID, err)
			}
		}
		report.ContactDowntimes++

	case "hostcomment", "servicecomment":
		hostName := b.fields["host_name"]
		content := b.fields["comment_data"]
		if hostName == "" || content == "" {
			return nil
		}
		svcDesc := b.fields["service_description"]
		objType := domain.ObjectHost
		if b.kind == "servicecomment" || svcDesc != "" {
			objType = domain.ObjectService
		}
		id := b.fields["comment_id"]
		if id == "" {
			id = stableLegacyID("cmt", hostName, svcDesc, fmt.Sprintf("%s-%d", content, idx))
		} else {
			id = "legacy-cmt-" + id
		}
		cmt := domain.Comment{
			ID:          id,
			ObjectType:  objType,
			HostName:    hostName,
			ServiceDesc: svcDesc,
			Author:      defaultStr(b.fields["author"], "legacy-migration"),
			Content:     content,
			Persistent:  parseDatBool(b.fields["persistent"], true),
			CreatedAt:   parseUnixVal(b.fields["entry_time"], now),
		}
		if !dryRun {
			if err := st.UpsertComment(ctx, cmt); err != nil {
				return fmt.Errorf("upsert comment %s: %w", cmt.ID, err)
			}
		}
		report.Comments++
	}
	return nil
}

type historyDedupKey struct {
	objType     domain.ObjectType
	hostName    string
	serviceDesc string
	state       string
	stateType   domain.StateType
	attempt     int
	output      string
	unixSec     int64
}

type notifDedupKey struct {
	objType     domain.ObjectType
	hostName    string
	serviceDesc string
	contactName string
	notifType   string
	state       string
	commandName string
	output      string
	unixSec     int64
}

type perfDedupKey struct {
	unixSec     int64
	hostName    string
	serviceDesc string
	metric      string
}

type logImportDeduper struct {
	st              store.Store
	dryRun          bool
	loadedHistHosts map[string]bool
	loadedNotifHost map[string]bool
	seenHistory     map[historyDedupKey]struct{}
	seenNotifs      map[notifDedupKey]struct{}
}

func newLogImportDeduper(st store.Store, dryRun bool) *logImportDeduper {
	return &logImportDeduper{
		st:              st,
		dryRun:          dryRun,
		loadedHistHosts: make(map[string]bool),
		loadedNotifHost: make(map[string]bool),
		seenHistory:     make(map[historyDedupKey]struct{}),
		seenNotifs:      make(map[notifDedupKey]struct{}),
	}
}

func (d *logImportDeduper) checkAndMarkHistory(ctx context.Context, e domain.StateHistoryEntry) (bool, error) {
	if !d.dryRun && d.st != nil && !d.loadedHistHosts[e.HostName] {
		d.loadedHistHosts[e.HostName] = true
		existing, err := d.st.ListStateHistory(ctx, store.HistoryFilter{HostName: e.HostName, Limit: 10000})
		if err != nil {
			return false, fmt.Errorf("load existing state history for %s: %w", e.HostName, err)
		}
		for _, ex := range existing {
			d.seenHistory[historyKeyOf(ex)] = struct{}{}
		}
	}
	k := historyKeyOf(e)
	if _, dup := d.seenHistory[k]; dup {
		return true, nil
	}
	d.seenHistory[k] = struct{}{}
	return false, nil
}

func (d *logImportDeduper) checkAndMarkNotif(ctx context.Context, e store.NotificationLogEntry) (bool, error) {
	if !d.dryRun && d.st != nil && !d.loadedNotifHost[e.HostName] {
		d.loadedNotifHost[e.HostName] = true
		existing, err := d.st.ListNotifications(ctx, store.HistoryFilter{HostName: e.HostName, Limit: 10000})
		if err != nil {
			return false, fmt.Errorf("load existing notifications for %s: %w", e.HostName, err)
		}
		for _, ex := range existing {
			d.seenNotifs[notifKeyOf(ex)] = struct{}{}
		}
	}
	k := notifKeyOf(e)
	if _, dup := d.seenNotifs[k]; dup {
		return true, nil
	}
	d.seenNotifs[k] = struct{}{}
	return false, nil
}

func historyKeyOf(e domain.StateHistoryEntry) historyDedupKey {
	return historyDedupKey{
		objType:     e.ObjectType,
		hostName:    e.HostName,
		serviceDesc: e.ServiceDesc,
		state:       e.State,
		stateType:   e.StateType,
		attempt:     e.Attempt,
		output:      e.Output,
		unixSec:     e.OccurredAt.UTC().Unix(),
	}
}

func notifKeyOf(e store.NotificationLogEntry) notifDedupKey {
	return notifDedupKey{
		objType:     e.ObjectType,
		hostName:    e.HostName,
		serviceDesc: e.ServiceDesc,
		contactName: e.ContactName,
		notifType:   e.NotificationType,
		state:       e.State,
		commandName: e.CommandName,
		output:      e.Output,
		unixSec:     e.OccurredAt.UTC().Unix(),
	}
}

func importNagiosLog(ctx context.Context, st store.Store, path string, dryRun bool, dedup *logImportDeduper, report *LegacyDataImportReport) error {
	sc, closer, err := openStreamingScanner(path)
	if err != nil {
		return fmt.Errorf("open log file %s: %w", path, err)
	}
	defer func() { _ = closer.Close() }()

	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(textenc.DecodeBytes(sc.Bytes()))
		if !strings.HasPrefix(line, "[") {
			continue
		}
		closeIdx := strings.IndexByte(line, ']')
		if closeIdx <= 1 {
			continue
		}
		tsUnix, err := strconv.ParseInt(strings.TrimSpace(line[1:closeIdx]), 10, 64)
		if err != nil {
			continue
		}
		ts := time.Unix(tsUnix, 0).UTC()
		body := strings.TrimSpace(line[closeIdx+1:])

		switch {
		case strings.HasPrefix(body, "HOST ALERT:"):
			// HOST ALERT: <host>;<state>;<state_type>;<attempt>;<output>
			parts := strings.SplitN(strings.TrimSpace(strings.TrimPrefix(body, "HOST ALERT:")), ";", 5)
			if len(parts) < 5 {
				report.addWarning(fmt.Sprintf("%s:%d: malformed HOST ALERT line", filepath.Base(path), lineNo))
				continue
			}
			entry := domain.StateHistoryEntry{
				ObjectType: domain.ObjectHost,
				HostName:   strings.TrimSpace(parts[0]),
				State:      strings.ToUpper(strings.TrimSpace(parts[1])),
				StateType:  parseStateType(parts[2]),
				Attempt:    parseIntDef(parts[3], 1),
				Output:     strings.TrimSpace(parts[4]),
				OccurredAt: ts,
			}
			dup, err := dedup.checkAndMarkHistory(ctx, entry)
			if err != nil {
				return err
			}
			if dup {
				continue
			}
			if !dryRun {
				if err := st.AppendStateHistory(ctx, entry); err != nil {
					return fmt.Errorf("append host alert history: %w", err)
				}
			}
			report.StateHistory++

		case strings.HasPrefix(body, "SERVICE ALERT:"):
			// SERVICE ALERT: <host>;<service>;<state>;<state_type>;<attempt>;<output>
			parts := strings.SplitN(strings.TrimSpace(strings.TrimPrefix(body, "SERVICE ALERT:")), ";", 6)
			if len(parts) < 6 {
				report.addWarning(fmt.Sprintf("%s:%d: malformed SERVICE ALERT line", filepath.Base(path), lineNo))
				continue
			}
			entry := domain.StateHistoryEntry{
				ObjectType:  domain.ObjectService,
				HostName:    strings.TrimSpace(parts[0]),
				ServiceDesc: strings.TrimSpace(parts[1]),
				State:       strings.ToUpper(strings.TrimSpace(parts[2])),
				StateType:   parseStateType(parts[3]),
				Attempt:     parseIntDef(parts[4], 1),
				Output:      strings.TrimSpace(parts[5]),
				OccurredAt:  ts,
			}
			dup, err := dedup.checkAndMarkHistory(ctx, entry)
			if err != nil {
				return err
			}
			if dup {
				continue
			}
			if !dryRun {
				if err := st.AppendStateHistory(ctx, entry); err != nil {
					return fmt.Errorf("append service alert history: %w", err)
				}
			}
			report.StateHistory++

		case strings.HasPrefix(body, "HOST NOTIFICATION:"):
			// HOST NOTIFICATION: <contact>;<host>;<state>;<command>;<output>
			parts := strings.SplitN(strings.TrimSpace(strings.TrimPrefix(body, "HOST NOTIFICATION:")), ";", 5)
			if len(parts) < 5 {
				report.addWarning(fmt.Sprintf("%s:%d: malformed HOST NOTIFICATION line", filepath.Base(path), lineNo))
				continue
			}
			entry := store.NotificationLogEntry{
				ObjectType:       domain.ObjectHost,
				ContactName:      strings.TrimSpace(parts[0]),
				HostName:         strings.TrimSpace(parts[1]),
				NotificationType: domain.NotificationProblem,
				State:            strings.ToUpper(strings.TrimSpace(parts[2])),
				CommandName:      strings.TrimSpace(parts[3]),
				Output:           strings.TrimSpace(parts[4]),
				Success:          true,
				OccurredAt:       ts,
			}
			if strings.Contains(entry.State, "UP") || strings.Contains(entry.State, "RECOVERY") {
				entry.NotificationType = domain.NotificationRecovery
			}
			dup, err := dedup.checkAndMarkNotif(ctx, entry)
			if err != nil {
				return err
			}
			if dup {
				continue
			}
			if !dryRun {
				if err := st.AppendNotification(ctx, entry); err != nil {
					return fmt.Errorf("append host notification: %w", err)
				}
			}
			report.Notifications++

		case strings.HasPrefix(body, "SERVICE NOTIFICATION:"):
			// SERVICE NOTIFICATION: <contact>;<host>;<service>;<state>;<command>;<output>
			parts := strings.SplitN(strings.TrimSpace(strings.TrimPrefix(body, "SERVICE NOTIFICATION:")), ";", 6)
			if len(parts) < 6 {
				report.addWarning(fmt.Sprintf("%s:%d: malformed SERVICE NOTIFICATION line", filepath.Base(path), lineNo))
				continue
			}
			entry := store.NotificationLogEntry{
				ObjectType:       domain.ObjectService,
				ContactName:      strings.TrimSpace(parts[0]),
				HostName:         strings.TrimSpace(parts[1]),
				ServiceDesc:      strings.TrimSpace(parts[2]),
				NotificationType: domain.NotificationProblem,
				State:            strings.ToUpper(strings.TrimSpace(parts[3])),
				CommandName:      strings.TrimSpace(parts[4]),
				Output:           strings.TrimSpace(parts[5]),
				Success:          true,
				OccurredAt:       ts,
			}
			if strings.Contains(entry.State, "OK") || strings.Contains(entry.State, "RECOVERY") {
				entry.NotificationType = domain.NotificationRecovery
			}
			dup, err := dedup.checkAndMarkNotif(ctx, entry)
			if err != nil {
				return err
			}
			if dup {
				continue
			}
			if !dryRun {
				if err := st.AppendNotification(ctx, entry); err != nil {
					return fmt.Errorf("append service notification: %w", err)
				}
			}
			report.Notifications++
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("scan log file %s: %w", path, err)
	}
	return nil
}

func importPerfdataLog(ctx context.Context, st store.Store, path string, dryRun bool, now time.Time, seen map[perfDedupKey]struct{}, report *LegacyDataImportReport) error {
	sc, closer, err := openStreamingScanner(path)
	if err != nil {
		return fmt.Errorf("open perfdata file %s: %w", path, err)
	}
	defer func() { _ = closer.Close() }()

	var batch []domain.PerfdataPoint
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if !dryRun {
			if err := st.InsertPerfdata(ctx, batch); err != nil {
				return fmt.Errorf("insert perfdata batch: %w", err)
			}
		}
		report.PerfdataPoints += len(batch)
		batch = batch[:0]
		return nil
	}

	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(textenc.DecodeBytes(sc.Bytes()))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		kv := make(map[string]string)
		for _, tok := range strings.Split(line, "\t") {
			if sep := strings.Index(tok, "::"); sep > 0 {
				kv[strings.ToUpper(strings.TrimSpace(tok[:sep]))] = strings.TrimSpace(tok[sep+2:])
			}
		}
		host := kv["HOSTNAME"]
		if host == "" {
			continue
		}
		ts := parseUnixVal(kv["TIMET"], now)
		svc := kv["SERVICEDESC"]
		rawPerf := kv["SERVICEPERFDATA"]
		if rawPerf == "" {
			rawPerf = kv["HOSTPERFDATA"]
		}
		if rawPerf == "" {
			continue
		}
		metrics, parseErr := perfdata.Parse(rawPerf)
		if parseErr != nil {
			report.addWarning(fmt.Sprintf("%s:%d: perfdata parse warning for %s/%s: %v", filepath.Base(path), lineNo, host, svc, parseErr))
		}
		for _, m := range metrics {
			dk := perfDedupKey{unixSec: ts.Unix(), hostName: host, serviceDesc: svc, metric: m.Label}
			if _, dup := seen[dk]; dup {
				continue
			}
			seen[dk] = struct{}{}
			batch = append(batch, domain.PerfdataPoint{
				Time:        ts,
				HostName:    host,
				ServiceDesc: svc,
				Metric:      m.Label,
				Value:       m.Value,
				UOM:         m.UOM,
				Warn:        m.Warn,
				Crit:        m.Crit,
				Min:         m.Min,
				Max:         m.Max,
			})
		}
		if len(batch) >= 500 {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("scan perfdata file %s: %w", path, err)
	}
	return flush()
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

func stableLegacyID(prefix, a, b, c string) string {
	sum := sha256.Sum256([]byte(prefix + "\x1f" + a + "\x1f" + b + "\x1f" + c))
	return prefix + "-" + hex.EncodeToString(sum[:8])
}
