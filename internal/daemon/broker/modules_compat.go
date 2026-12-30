// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/fsutil"
)

const (
	defaultStatusDatInterval  = 5 * time.Second
	defaultCompatMaxFileBytes = int64(64 << 20) // 64 MiB rotation threshold
	defaultSyslogFacility     = 16              // local0
	defaultSyslogTimeout      = 3 * time.Second
)

// --- Shared config & safe I/O helpers ---

func openConfinedPath(rawPath, modName string) (*os.Root, string, error) {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return nil, "", fmt.Errorf("%s broker module requires config key \"path\"", modName)
	}
	absPath, err := filepath.Abs(rawPath)
	if err != nil {
		return nil, "", fmt.Errorf("%s module resolve path: %w", modName, err)
	}
	dir := filepath.Dir(absPath)
	base := filepath.Base(absPath)
	if base == "" || base == "." || base == string(filepath.Separator) {
		return nil, "", fmt.Errorf("%s module invalid file path %q", modName, rawPath)
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, "", fmt.Errorf("%s module mkdir %s: %w", modName, dir, err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, "", fmt.Errorf("%s module open root %s: %w", modName, dir, err)
	}
	return root, base, nil
}

func cfgLookup(cfg map[string]any, keys ...string) (any, bool) {
	for _, k := range keys {
		if v, ok := cfg[k]; ok {
			return v, true
		}
		for ck, cv := range cfg {
			if strings.EqualFold(strings.TrimSpace(ck), k) {
				return cv, true
			}
		}
	}
	return nil, false
}

func cfgString(cfg map[string]any, keys ...string) string {
	v, ok := cfgLookup(cfg, keys...)
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func cfgInt64(cfg map[string]any, def int64, keys ...string) (int64, error) {
	v, ok := cfgLookup(cfg, keys...)
	if !ok || v == nil {
		return def, nil
	}
	switch n := v.(type) {
	case int:
		return int64(n), nil
	case int32:
		return int64(n), nil
	case int64:
		return n, nil
	case float64:
		return int64(n), nil
	case string:
		s := strings.TrimSpace(n)
		if s == "" {
			return def, nil
		}
		parsed, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid integer %q for %s: %w", s, keys[0], err)
		}
		return parsed, nil
	default:
		return 0, fmt.Errorf("invalid integer type %T for %s", v, keys[0])
	}
}

func cfgDuration(cfg map[string]any, def time.Duration, keys ...string) (time.Duration, error) {
	v, ok := cfgLookup(cfg, keys...)
	if !ok || v == nil {
		return def, nil
	}
	switch d := v.(type) {
	case time.Duration:
		return d, nil
	case int:
		return time.Duration(d) * time.Second, nil
	case int64:
		return time.Duration(d) * time.Second, nil
	case float64:
		return time.Duration(d * float64(time.Second)), nil
	case string:
		s := strings.TrimSpace(d)
		if s == "" {
			return def, nil
		}
		if secs, err := strconv.ParseInt(s, 10, 64); err == nil {
			return time.Duration(secs) * time.Second, nil
		}
		parsed, err := time.ParseDuration(s)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q for %s: %w", s, keys[0], err)
		}
		return parsed, nil
	default:
		return 0, fmt.Errorf("invalid duration type %T for %s", v, keys[0])
	}
}

func sanitizeOneLine(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\r', '\n', 0:
			b.WriteByte(' ')
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func sanitizeLogField(s string) string {
	s = sanitizeOneLine(s)
	return strings.ReplaceAll(s, ";", ":")
}

func sanitizeTSV(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\r', '\n', '\t', 0:
			b.WriteByte(' ')
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func escapeStatusLongOutput(s string) string {
	s = strings.ReplaceAll(s, "\x00", "")
	s = strings.ReplaceAll(s, "\r\n", "\\n")
	s = strings.ReplaceAll(s, "\r", "\\n")
	s = strings.ReplaceAll(s, "\n", "\\n")
	return s
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func unixOrZero(t *time.Time) int64 {
	if t == nil || t.IsZero() {
		return 0
	}
	return t.UTC().Unix()
}

func stablePositiveID(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	id := h.Sum64() & 0x7fffffffffffffff
	if id == 0 {
		return 1
	}
	return id
}

// rotatingAppendFile writes lines inside an os.Root-confined directory,
// rotating base -> base.1 when maxBytes is exceeded.
type rotatingAppendFile struct {
	mu       sync.Mutex
	root     *os.Root
	base     string
	file     *os.File
	buf      *bufio.Writer
	size     int64
	maxBytes int64
}

func openRotatingAppendFile(rawPath, modName string, maxBytes int64) (*rotatingAppendFile, error) {
	root, base, err := openConfinedPath(rawPath, modName)
	if err != nil {
		return nil, err
	}
	f, err := root.OpenFile(base, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("%s module open %s: %w", modName, base, err)
	}
	var sz int64
	if st, serr := f.Stat(); serr == nil {
		sz = st.Size()
	}
	return &rotatingAppendFile{
		root:     root,
		base:     base,
		file:     f,
		buf:      bufio.NewWriterSize(f, 32*1024),
		size:     sz,
		maxBytes: maxBytes,
	}, nil
}

func (w *rotatingAppendFile) writeLines(lines []string) error {
	if len(lines) == 0 {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.buf == nil {
		return errors.New("append file is closed")
	}
	for _, line := range lines {
		need := int64(len(line) + 1)
		if w.maxBytes > 0 && w.size > 0 && w.size+need > w.maxBytes {
			if err := w.rotateLocked(); err != nil {
				return err
			}
		}
		if _, err := w.buf.WriteString(line); err != nil {
			return err
		}
		if err := w.buf.WriteByte('\n'); err != nil {
			return err
		}
		w.size += need
	}
	return w.buf.Flush()
}

func (w *rotatingAppendFile) rotateLocked() error {
	return w.rotateToLocked(w.base + ".1")
}

func (w *rotatingAppendFile) rotateTo(archiveName string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.buf == nil {
		return errors.New("append file is closed")
	}
	return w.rotateToLocked(archiveName)
}

func (w *rotatingAppendFile) rotateToLocked(backup string) error {
	if err := w.buf.Flush(); err != nil {
		return err
	}
	if err := w.file.Close(); err != nil {
		return err
	}
	if err := w.root.Remove(backup); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := w.root.Rename(w.base, backup); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := w.root.OpenFile(w.base, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		w.file = nil
		w.buf = nil
		return err
	}
	w.file = f
	w.buf = bufio.NewWriterSize(f, 32*1024)
	w.size = 0
	return nil
}

func (w *rotatingAppendFile) close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	var errs []error
	if w.buf != nil {
		if err := w.buf.Flush(); err != nil {
			errs = append(errs, err)
		}
		w.buf = nil
	}
	if w.file != nil {
		if err := w.file.Close(); err != nil {
			errs = append(errs, err)
		}
		w.file = nil
	}
	if w.root != nil {
		if err := w.root.Close(); err != nil {
			errs = append(errs, err)
		}
		w.root = nil
	}
	return errors.Join(errs...)
}

// --- 1. status-dat module (Nagios 4.5 status.dat snapshot writer) ---

// ProgramStatusSnapshot holds live global engine fields rendered into
// status.dat programstatus {} and retention.dat program {}.
type ProgramStatusSnapshot struct {
	PID                         int
	ProgramStart                time.Time
	LastCommandCheck            time.Time
	EnableNotifications         bool
	ActiveServiceChecksEnabled  bool
	PassiveServiceChecksEnabled bool
	ActiveHostChecksEnabled     bool
	PassiveHostChecksEnabled    bool
	EnableEventHandlers         bool
	EnableFlapDetection         bool
	ProcessPerformanceData      bool
	ObsessOverHosts             bool
	ObsessOverServices          bool
	CheckHostFreshness          bool
	CheckServiceFreshness       bool
	GlobalHostEventHandler      string
	GlobalServiceEventHandler   string
	CheckWorkers                int
}

func defaultProgramStatusSnapshot(startedAt, _ time.Time) ProgramStatusSnapshot {
	return ProgramStatusSnapshot{
		PID:                         os.Getpid(),
		ProgramStart:                startedAt,
		EnableNotifications:         true,
		ActiveServiceChecksEnabled:  true,
		PassiveServiceChecksEnabled: true,
		ActiveHostChecksEnabled:     true,
		PassiveHostChecksEnabled:    true,
		EnableEventHandlers:         true,
		EnableFlapDetection:         true,
		ProcessPerformanceData:      true,
	}
}

type statusDatModule struct {
	mu        sync.Mutex
	broker    *Daemon
	root      *os.Root
	base      string
	version   string
	interval  time.Duration
	startedAt time.Time
	lastFlush time.Time
	dirty     bool
	nowFn     func() time.Time
	programFn func() ProgramStatusSnapshot
	contacts  []domain.Contact
	hosts     map[string]domain.HostStatus
	services  map[domain.ServiceKey]domain.ServiceStatus
	downtimes map[string]domain.Downtime
	comments  map[string]domain.Comment

	stopCh chan struct{}
	wg     sync.WaitGroup
}

func (m *statusDatModule) Name() string { return "status-dat" }

func (m *statusDatModule) setBroker(d *Daemon) {
	m.mu.Lock()
	m.broker = d
	m.mu.Unlock()
}

func (m *statusDatModule) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (m *statusDatModule) Init(ctx context.Context, cfg map[string]any) error {
	root, base, err := openConfinedPath(cfgString(cfg, "path"), m.Name())
	if err != nil {
		return err
	}
	interval, err := cfgDuration(cfg, defaultStatusDatInterval, "interval", "flush_interval", "status_update_interval")
	if err != nil {
		_ = root.Close()
		return err
	}
	if interval < 0 {
		_ = root.Close()
		return errors.New("status-dat module interval must be >= 0")
	}
	ver := cfgString(cfg, "version")
	if ver == "" {
		ver = "shinken-go"
	}
	m.mu.Lock()
	m.root = root
	m.base = base
	m.version = sanitizeOneLine(ver)
	m.interval = interval
	m.startedAt = m.now()
	m.lastFlush = time.Time{}
	m.dirty = false
	m.hosts = make(map[string]domain.HostStatus)
	m.services = make(map[domain.ServiceKey]domain.ServiceStatus)
	m.downtimes = make(map[string]domain.Downtime)
	m.comments = make(map[string]domain.Comment)
	brk := m.broker
	if interval > 0 {
		stopCh := make(chan struct{})
		m.stopCh = stopCh
		m.wg.Add(1)
		go m.runTicker(interval, stopCh)
	}
	m.mu.Unlock()

	if brk != nil {
		fetchCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		obj, ferr := brk.GetConfigObjects(fetchCtx)
		cancel()
		if ferr == nil && len(obj) > 0 {
			m.mu.Lock()
			m.contacts = decodeConfigSlice[domain.Contact](obj, "contacts")
			m.mu.Unlock()
		}
	}
	return nil
}

func (m *statusDatModule) runTicker(interval time.Duration, stopCh <-chan struct{}) {
	defer m.wg.Done()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-t.C:
			m.mu.Lock()
			if m.root != nil {
				_ = m.flushLocked(m.now())
			}
			m.mu.Unlock()
		}
	}
}

func (m *statusDatModule) HandleBroks(ctx context.Context, broks []domain.Brok) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.root == nil {
		return errors.New("status-dat module not initialized")
	}
	changed := false
	for _, b := range broks {
		switch b.Type {
		case domain.BrokInitialSync:
			var p domain.InitialSyncPayload
			if err := json.Unmarshal(b.Payload, &p); err != nil {
				continue
			}
			for _, h := range p.Hosts {
				m.hosts[h.Name] = h
			}
			for _, s := range p.Services {
				m.services[s.Key()] = s
			}
			for _, dt := range p.Downtimes {
				if dt.Cancelled || !dt.Active {
					delete(m.downtimes, dt.ID)
				} else {
					m.downtimes[dt.ID] = dt
				}
			}
			for _, c := range p.Comments {
				m.comments[c.ID] = c
			}
			changed = true
		case domain.BrokHostStatus:
			var h domain.HostStatus
			if err := json.Unmarshal(b.Payload, &h); err != nil || h.Name == "" {
				continue
			}
			m.hosts[h.Name] = h
			changed = true
		case domain.BrokServiceStatus:
			var s domain.ServiceStatus
			if err := json.Unmarshal(b.Payload, &s); err != nil || s.HostName == "" || s.Description == "" {
				continue
			}
			m.services[s.Key()] = s
			changed = true
		case domain.BrokDowntime:
			var dt domain.Downtime
			if err := json.Unmarshal(b.Payload, &dt); err != nil || dt.ID == "" {
				continue
			}
			if dt.Cancelled || !dt.Active {
				delete(m.downtimes, dt.ID)
			} else {
				m.downtimes[dt.ID] = dt
			}
			changed = true
		case domain.BrokComment:
			var c domain.Comment
			if err := json.Unmarshal(b.Payload, &c); err != nil || c.ID == "" {
				continue
			}
			m.comments[c.ID] = c
			changed = true
		case domain.BrokCommentDelete:
			var del struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(b.Payload, &del); err == nil && del.ID != "" {
				delete(m.comments, del.ID)
				changed = true
			}
		case domain.BrokConfigSnapshot:
			if m.broker != nil {
				brk := m.broker
				m.mu.Unlock()
				fetchCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				obj, ferr := brk.GetConfigObjects(fetchCtx)
				cancel()
				m.mu.Lock()
				if ferr == nil && len(obj) > 0 {
					m.contacts = decodeConfigSlice[domain.Contact](obj, "contacts")
					changed = true
				}
			}
		default:
		}
	}
	if !changed {
		return nil
	}
	m.dirty = true
	now := m.now()
	if m.interval == 0 || m.lastFlush.IsZero() || now.Sub(m.lastFlush) >= m.interval {
		return m.flushLocked(now)
	}
	return nil
}

func (m *statusDatModule) flushLocked(now time.Time) error {
	if m.root == nil {
		return errors.New("status-dat module not initialized")
	}
	data := m.renderLocked(now)
	if err := fsutil.WriteFileAtomicInRoot(m.root, m.base, data, 0o640); err != nil {
		return fmt.Errorf("status-dat write %s: %w", m.base, err)
	}
	m.lastFlush = now
	m.dirty = false
	return nil
}

func (m *statusDatModule) renderLocked(now time.Time) []byte {
	var buf bytes.Buffer
	nowUnix := now.Unix()
	ps := defaultProgramStatusSnapshot(m.startedAt, now)
	if m.programFn != nil {
		ps = m.programFn()
	}
	if ps.ProgramStart.IsZero() {
		ps.ProgramStart = m.startedAt
	}
	if ps.PID <= 0 {
		ps.PID = os.Getpid()
	}
	lastCmdCheck := int64(0)
	if !ps.LastCommandCheck.IsZero() {
		lastCmdCheck = ps.LastCommandCheck.UTC().Unix()
	}
	fmt.Fprintf(&buf, "info {\n\tcreated=%d\n\tversion=%s\n\tlast_update_check=%d\n\t}\n\n",
		nowUnix, m.version, nowUnix)
	fmt.Fprintf(&buf, "programstatus {\n"+
		"\tmodified_host_attributes=0\n"+
		"\tmodified_service_attributes=0\n"+
		"\tnagios_pid=%d\n"+
		"\tdaemon_mode=1\n"+
		"\tprogram_start=%d\n"+
		"\tlast_alive=%d\n"+
		"\tlast_command_check=%d\n"+
		"\tis_currently_running=1\n"+
		"\tenable_notifications=%d\n"+
		"\tactive_service_checks_enabled=%d\n"+
		"\tpassive_service_checks_enabled=%d\n"+
		"\tactive_host_checks_enabled=%d\n"+
		"\tpassive_host_checks_enabled=%d\n"+
		"\tenable_event_handlers=%d\n"+
		"\tenable_flap_detection=%d\n"+
		"\tprocess_performance_data=%d\n"+
		"\tobsess_over_hosts=%d\n"+
		"\tobsess_over_services=%d\n"+
		"\tcheck_host_freshness=%d\n"+
		"\tcheck_service_freshness=%d\n"+
		"\tglobal_host_event_handler=%s\n"+
		"\tglobal_service_event_handler=%s\n"+
		"\tcheck_workers=%d\n"+
		"\t}\n\n",
		ps.PID,
		ps.ProgramStart.UTC().Unix(),
		nowUnix,
		lastCmdCheck,
		boolInt(ps.EnableNotifications),
		boolInt(ps.ActiveServiceChecksEnabled),
		boolInt(ps.PassiveServiceChecksEnabled),
		boolInt(ps.ActiveHostChecksEnabled),
		boolInt(ps.PassiveHostChecksEnabled),
		boolInt(ps.EnableEventHandlers),
		boolInt(ps.EnableFlapDetection),
		boolInt(ps.ProcessPerformanceData),
		boolInt(ps.ObsessOverHosts),
		boolInt(ps.ObsessOverServices),
		boolInt(ps.CheckHostFreshness),
		boolInt(ps.CheckServiceFreshness),
		sanitizeOneLine(ps.GlobalHostEventHandler),
		sanitizeOneLine(ps.GlobalServiceEventHandler),
		ps.CheckWorkers,
	)

	hostNames := make([]string, 0, len(m.hosts))
	for name := range m.hosts {
		hostNames = append(hostNames, name)
	}
	sort.Strings(hostNames)
	for _, name := range hostNames {
		h := m.hosts[name]
		ackType := h.AckType
		if h.Acknowledged && ackType == 0 {
			ackType = 1
		}
		fmt.Fprintf(&buf, "hoststatus {\n"+
			"\thost_name=%s\n"+
			"\tmodified_attributes=%d\n"+
			"\tcheck_command=%s\n"+
			"\tevent_handler=%s\n"+
			"\tcurrent_state=%d\n"+
			"\tstate_type=%d\n"+
			"\tcheck_type=%d\n"+
			"\tcurrent_attempt=%d\n"+
			"\tmax_attempts=%d\n"+
			"\thas_been_checked=%d\n"+
			"\tcurrent_event_id=%d\n"+
			"\tlast_event_id=%d\n"+
			"\tcurrent_problem_id=%d\n"+
			"\tlast_problem_id=%d\n"+
			"\tlast_check=%d\n"+
			"\tnext_check=%d\n"+
			"\tlast_state_change=%d\n"+
			"\tlast_hard_state_change=%d\n"+
			"\tlast_hard_state=%d\n"+
			"\tlast_notification=%d\n"+
			"\tcurrent_notification_number=%d\n"+
			"\tproblem_has_been_acknowledged=%d\n"+
			"\tacknowledgement_type=%d\n"+
			"\tscheduled_downtime_depth=%d\n"+
			"\tactive_checks_enabled=%d\n"+
			"\tpassive_checks_enabled=%d\n"+
			"\tnotifications_enabled=%d\n"+
			"\tevent_handler_enabled=%d\n"+
			"\tis_flapping=%d\n"+
			"\tpercent_state_change=%.2f\n"+
			"\tcheck_latency=%.3f\n"+
			"\tcheck_execution_time=%.3f\n"+
			"\tplugin_output=%s\n"+
			"\tlong_plugin_output=%s\n"+
			"\tperformance_data=%s\n"+
			"\tlast_update=%d\n"+
			"\t}\n\n",
			sanitizeOneLine(h.Name),
			h.ModifiedAttributes,
			sanitizeOneLine(h.CheckCommand),
			sanitizeOneLine(h.EventHandler),
			int(h.State),
			int(h.StateType),
			h.CheckType,
			h.Attempt,
			h.MaxAttempts,
			boolInt(h.LastCheck != nil && !h.LastCheck.IsZero()),
			h.EventID,
			h.LastEventID,
			h.ProblemID,
			h.LastProblemID,
			unixOrZero(h.LastCheck),
			unixOrZero(h.NextCheck),
			unixOrZero(h.LastStateChange),
			unixOrZero(h.LastHardStateChange),
			int(h.LastHardState),
			unixOrZero(h.LastNotification),
			h.NotificationNumber,
			boolInt(h.Acknowledged),
			ackType,
			h.DowntimeDepth,
			boolInt(h.ActiveChecksEnabled),
			boolInt(h.PassiveChecksEnabled),
			boolInt(h.NotificationsEnabled),
			boolInt(h.EventHandlerEnabled),
			boolInt(h.Flapping),
			h.PercentStateChange,
			h.LatencyMs/1000.0,
			h.ExecutionTimeMs/1000.0,
			sanitizeOneLine(h.Output),
			escapeStatusLongOutput(h.LongOutput),
			sanitizeOneLine(h.PerfdataRaw),
			nowUnix,
		)
	}

	svcKeys := make([]domain.ServiceKey, 0, len(m.services))
	for k := range m.services {
		svcKeys = append(svcKeys, k)
	}
	sort.Slice(svcKeys, func(i, j int) bool {
		if svcKeys[i].HostName != svcKeys[j].HostName {
			return svcKeys[i].HostName < svcKeys[j].HostName
		}
		return svcKeys[i].Description < svcKeys[j].Description
	})
	for _, k := range svcKeys {
		s := m.services[k]
		ackType := s.AckType
		if s.Acknowledged && ackType == 0 {
			ackType = 1
		}
		fmt.Fprintf(&buf, "servicestatus {\n"+
			"\thost_name=%s\n"+
			"\tservice_description=%s\n"+
			"\tdisplay_name=%s\n"+
			"\tmodified_attributes=%d\n"+
			"\tcheck_command=%s\n"+
			"\tevent_handler=%s\n"+
			"\tcurrent_state=%d\n"+
			"\tstate_type=%d\n"+
			"\tcheck_type=%d\n"+
			"\tcurrent_attempt=%d\n"+
			"\tmax_attempts=%d\n"+
			"\thas_been_checked=%d\n"+
			"\tcurrent_event_id=%d\n"+
			"\tlast_event_id=%d\n"+
			"\tcurrent_problem_id=%d\n"+
			"\tlast_problem_id=%d\n"+
			"\tlast_check=%d\n"+
			"\tnext_check=%d\n"+
			"\tlast_state_change=%d\n"+
			"\tlast_hard_state_change=%d\n"+
			"\tlast_hard_state=%d\n"+
			"\tlast_notification=%d\n"+
			"\tcurrent_notification_number=%d\n"+
			"\tproblem_has_been_acknowledged=%d\n"+
			"\tacknowledgement_type=%d\n"+
			"\tscheduled_downtime_depth=%d\n"+
			"\tactive_checks_enabled=%d\n"+
			"\tpassive_checks_enabled=%d\n"+
			"\tnotifications_enabled=%d\n"+
			"\tevent_handler_enabled=%d\n"+
			"\tis_flapping=%d\n"+
			"\tpercent_state_change=%.2f\n"+
			"\tcheck_latency=%.3f\n"+
			"\tcheck_execution_time=%.3f\n"+
			"\tplugin_output=%s\n"+
			"\tlong_plugin_output=%s\n"+
			"\tperformance_data=%s\n"+
			"\tlast_update=%d\n"+
			"\t}\n\n",
			sanitizeOneLine(s.HostName),
			sanitizeOneLine(s.Description),
			sanitizeOneLine(s.DisplayName),
			s.ModifiedAttributes,
			sanitizeOneLine(s.CheckCommand),
			sanitizeOneLine(s.EventHandler),
			int(s.State),
			int(s.StateType),
			s.CheckType,
			s.Attempt,
			s.MaxAttempts,
			boolInt(s.LastCheck != nil && !s.LastCheck.IsZero()),
			s.EventID,
			s.LastEventID,
			s.ProblemID,
			s.LastProblemID,
			unixOrZero(s.LastCheck),
			unixOrZero(s.NextCheck),
			unixOrZero(s.LastStateChange),
			unixOrZero(s.LastHardStateChange),
			int(s.LastHardState),
			unixOrZero(s.LastNotification),
			s.NotificationNumber,
			boolInt(s.Acknowledged),
			ackType,
			s.DowntimeDepth,
			boolInt(s.ActiveChecksEnabled),
			boolInt(s.PassiveChecksEnabled),
			boolInt(s.NotificationsEnabled),
			boolInt(s.EventHandlerEnabled),
			boolInt(s.Flapping),
			s.PercentStateChange,
			s.LatencyMs/1000.0,
			s.ExecutionTimeMs/1000.0,
			sanitizeOneLine(s.Output),
			escapeStatusLongOutput(s.LongOutput),
			sanitizeOneLine(s.PerfdataRaw),
			nowUnix,
		)
	}

	contacts := append([]domain.Contact(nil), m.contacts...)
	sort.Slice(contacts, func(i, j int) bool { return contacts[i].Name < contacts[j].Name })
	for _, c := range contacts {
		fmt.Fprintf(&buf, "contactstatus {\n"+
			"\tcontact_name=%s\n"+
			"\tmodified_attributes=0\n"+
			"\tmodified_host_attributes=0\n"+
			"\tmodified_service_attributes=0\n"+
			"\thost_notification_period=%s\n"+
			"\tservice_notification_period=%s\n"+
			"\tlast_host_notification=0\n"+
			"\tlast_service_notification=0\n"+
			"\thost_notifications_enabled=%d\n"+
			"\tservice_notifications_enabled=%d\n"+
			"\t}\n\n",
			sanitizeOneLine(c.Name),
			sanitizeOneLine(c.HostNotificationPeriod),
			sanitizeOneLine(c.ServiceNotificationPeriod),
			boolInt(c.HostNotificationsEnabled),
			boolInt(c.ServiceNotificationsEnabled),
		)
	}

	dtIDs := make([]string, 0, len(m.downtimes))
	for id := range m.downtimes {
		dtIDs = append(dtIDs, id)
	}
	sort.Strings(dtIDs)
	for _, id := range dtIDs {
		dt := m.downtimes[id]
		if dt.ObjectType == domain.ObjectService || dt.ServiceDesc != "" {
			fmt.Fprintf(&buf, "servicedowntime {\n\thost_name=%s\n\tservice_description=%s\n\tdowntime_id=%d\n\tentry_time=%d\n\tstart_time=%d\n\tend_time=%d\n\tfixed=1\n\tauthor=%s\n\tcomment=%s\n\t}\n\n",
				sanitizeOneLine(dt.HostName), sanitizeOneLine(dt.ServiceDesc), stablePositiveID(dt.ID),
				dt.CreatedAt.UTC().Unix(), dt.StartTime.UTC().Unix(), dt.EndTime.UTC().Unix(),
				sanitizeOneLine(dt.Author), sanitizeOneLine(dt.Comment))
		} else {
			fmt.Fprintf(&buf, "hostdowntime {\n\thost_name=%s\n\tdowntime_id=%d\n\tentry_time=%d\n\tstart_time=%d\n\tend_time=%d\n\tfixed=1\n\tauthor=%s\n\tcomment=%s\n\t}\n\n",
				sanitizeOneLine(dt.HostName), stablePositiveID(dt.ID),
				dt.CreatedAt.UTC().Unix(), dt.StartTime.UTC().Unix(), dt.EndTime.UTC().Unix(),
				sanitizeOneLine(dt.Author), sanitizeOneLine(dt.Comment))
		}
	}

	cIDs := make([]string, 0, len(m.comments))
	for id := range m.comments {
		cIDs = append(cIDs, id)
	}
	sort.Strings(cIDs)
	for _, id := range cIDs {
		c := m.comments[id]
		if c.ObjectType == domain.ObjectService || c.ServiceDesc != "" {
			fmt.Fprintf(&buf, "servicecomment {\n\thost_name=%s\n\tservice_description=%s\n\tcomment_id=%d\n\tentry_time=%d\n\tauthor=%s\n\tcomment_data=%s\n\tpersistent=%d\n\t}\n\n",
				sanitizeOneLine(c.HostName), sanitizeOneLine(c.ServiceDesc), stablePositiveID(c.ID),
				c.CreatedAt.UTC().Unix(), sanitizeOneLine(c.Author), sanitizeOneLine(c.Content), boolInt(c.Persistent))
		} else {
			fmt.Fprintf(&buf, "hostcomment {\n\thost_name=%s\n\tcomment_id=%d\n\tentry_time=%d\n\tauthor=%s\n\tcomment_data=%s\n\tpersistent=%d\n\t}\n\n",
				sanitizeOneLine(c.HostName), stablePositiveID(c.ID),
				c.CreatedAt.UTC().Unix(), sanitizeOneLine(c.Author), sanitizeOneLine(c.Content), boolInt(c.Persistent))
		}
	}
	return buf.Bytes()
}

func (m *statusDatModule) Close() error {
	m.mu.Lock()
	stopCh := m.stopCh
	m.stopCh = nil
	m.mu.Unlock()
	if stopCh != nil {
		close(stopCh)
	}
	m.wg.Wait()

	m.mu.Lock()
	defer m.mu.Unlock()
	var errs []error
	if m.root != nil && m.dirty {
		if err := m.flushLocked(m.now()); err != nil {
			errs = append(errs, err)
		}
	}
	if m.root != nil {
		if err := m.root.Close(); err != nil {
			errs = append(errs, err)
		}
		m.root = nil
	}
	return errors.Join(errs...)
}

// --- 2. nagios-log / simple-log module (Nagios 4.5 format + time-based rotation) ---

type nagiosLogModule struct {
	mu              sync.Mutex
	name            string
	out             *rotatingAppendFile
	rotationMethod  string // "n" | "h" | "d" | "w" | "m"
	lastBucket      string
	initialLogged   bool
	nowFn           func() time.Time
	hosts           map[string]domain.HostStatus
	services        map[domain.ServiceKey]domain.ServiceStatus
	lastPassiveHost map[string]int64
	lastPassiveSvc  map[domain.ServiceKey]int64
}

func (m *nagiosLogModule) Name() string {
	if m.name != "" {
		return m.name
	}
	return "nagios-log"
}

func (m *nagiosLogModule) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn().UTC()
	}
	return time.Now().UTC()
}

func normalizeLogRotationMethod(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "n", "none":
		return "n", nil
	case "h", "hourly":
		return "h", nil
	case "d", "daily":
		return "d", nil
	case "w", "weekly":
		return "w", nil
	case "m", "monthly":
		return "m", nil
	default:
		return "", fmt.Errorf("invalid log_rotation_method %q (expected n, h, d, w, or m)", raw)
	}
}

func logRotationBucket(method string, t time.Time) string {
	u := t.UTC()
	switch method {
	case "h":
		return u.Format("2006-01-02-15")
	case "d":
		return u.Format("2006-01-02")
	case "w":
		y, w := u.ISOWeek()
		return fmt.Sprintf("%04d-W%02d", y, w)
	case "m":
		return u.Format("2006-01")
	default:
		return ""
	}
}

func logRotationLabel(method string) string {
	switch method {
	case "h":
		return "HOURLY"
	case "d":
		return "DAILY"
	case "w":
		return "WEEKLY"
	case "m":
		return "MONTHLY"
	default:
		return "NONE"
	}
}

func (m *nagiosLogModule) Init(_ context.Context, cfg map[string]any) error {
	maxBytes, err := cfgInt64(cfg, defaultCompatMaxFileBytes, "max_bytes")
	if err != nil {
		return err
	}
	if maxBytes < 0 {
		return errors.New("nagios-log module max_bytes must be >= 0")
	}
	rotMethod, err := normalizeLogRotationMethod(cfgString(cfg, "log_rotation_method", "rotation_method"))
	if err != nil {
		return err
	}
	out, err := openRotatingAppendFile(cfgString(cfg, "path"), m.Name(), maxBytes)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.out = out
	m.rotationMethod = rotMethod
	m.lastBucket = logRotationBucket(rotMethod, m.now())
	m.initialLogged = false
	m.hosts = make(map[string]domain.HostStatus)
	m.services = make(map[domain.ServiceKey]domain.ServiceStatus)
	m.lastPassiveHost = make(map[string]int64)
	m.lastPassiveSvc = make(map[domain.ServiceKey]int64)
	m.mu.Unlock()
	return nil
}

func (m *nagiosLogModule) maybeRotateByTimeLocked(ts time.Time) error {
	if m.rotationMethod == "n" || m.out == nil {
		return nil
	}
	bucket := logRotationBucket(m.rotationMethod, ts)
	if m.lastBucket == "" {
		m.lastBucket = bucket
		return nil
	}
	if bucket == m.lastBucket {
		return nil
	}
	archiveName := fmt.Sprintf("nagios-%s.log", ts.UTC().Format("01-02-2006-15"))
	if err := m.out.rotateTo(archiveName); err != nil {
		return err
	}
	m.lastBucket = bucket

	var lines []string
	lines = append(lines, fmt.Sprintf("[%d] LOG ROTATION: %s", ts.UTC().Unix(), logRotationLabel(m.rotationMethod)))
	lines = append(lines, m.snapshotStateLinesLocked("CURRENT", ts)...)
	return m.out.writeLines(lines)
}

func (m *nagiosLogModule) snapshotStateLinesLocked(prefix string, ts time.Time) []string {
	var lines []string
	unix := ts.UTC().Unix()
	hostNames := make([]string, 0, len(m.hosts))
	for name := range m.hosts {
		hostNames = append(hostNames, name)
	}
	sort.Strings(hostNames)
	for _, name := range hostNames {
		h := m.hosts[name]
		lines = append(lines, fmt.Sprintf("[%d] %s HOST STATE: %s;%s;%s;%d;%s",
			unix, prefix,
			sanitizeLogField(h.Name),
			sanitizeLogField(strings.ToUpper(h.State.String())),
			h.StateType.String(),
			h.Attempt,
			sanitizeOneLine(h.Output),
		))
	}
	svcKeys := make([]domain.ServiceKey, 0, len(m.services))
	for k := range m.services {
		svcKeys = append(svcKeys, k)
	}
	sort.Slice(svcKeys, func(i, j int) bool {
		if svcKeys[i].HostName != svcKeys[j].HostName {
			return svcKeys[i].HostName < svcKeys[j].HostName
		}
		return svcKeys[i].Description < svcKeys[j].Description
	})
	for _, k := range svcKeys {
		s := m.services[k]
		lines = append(lines, fmt.Sprintf("[%d] %s SERVICE STATE: %s;%s;%s;%s;%d;%s",
			unix, prefix,
			sanitizeLogField(s.HostName),
			sanitizeLogField(s.Description),
			sanitizeLogField(strings.ToUpper(s.State.String())),
			s.StateType.String(),
			s.Attempt,
			sanitizeOneLine(s.Output),
		))
	}
	return lines
}

// LogExternalCommand appends a Nagios 4 EXTERNAL COMMAND line.
func (m *nagiosLogModule) LogExternalCommand(raw string, ts time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.out == nil {
		return errors.New("nagios-log module not initialized")
	}
	if ts.IsZero() {
		ts = m.now()
	}
	if err := m.maybeRotateByTimeLocked(ts); err != nil {
		return err
	}
	line := fmt.Sprintf("[%d] EXTERNAL COMMAND: %s", ts.UTC().Unix(), sanitizeOneLine(strings.TrimSpace(raw)))
	return m.out.writeLines([]string{line})
}

// LogLifecycle appends a Nagios 4 RESTART / SHUTDOWN lifecycle message.
func (m *nagiosLogModule) LogLifecycle(kind string, ts time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.out == nil {
		return errors.New("nagios-log module not initialized")
	}
	if ts.IsZero() {
		ts = m.now()
	}
	if err := m.maybeRotateByTimeLocked(ts); err != nil {
		return err
	}
	label := strings.ToUpper(strings.TrimSpace(kind))
	line := fmt.Sprintf("[%d] %s", ts.UTC().Unix(), sanitizeOneLine(label))
	return m.out.writeLines([]string{line})
}

func (m *nagiosLogModule) HandleBroks(_ context.Context, broks []domain.Brok) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.out == nil {
		return errors.New("nagios-log module not initialized")
	}
	if len(broks) == 0 {
		return nil
	}
	nowTS := m.now()
	if err := m.maybeRotateByTimeLocked(nowTS); err != nil {
		return err
	}
	var lines []string
	for _, b := range broks {
		switch b.Type {
		case domain.BrokInitialSync:
			var p domain.InitialSyncPayload
			if err := json.Unmarshal(b.Payload, &p); err != nil {
				continue
			}
			for _, h := range p.Hosts {
				m.hosts[h.Name] = h
			}
			for _, s := range p.Services {
				m.services[s.Key()] = s
			}
			if !m.initialLogged {
				ts := b.Timestamp
				if ts.IsZero() {
					ts = nowTS
				}
				lines = append(lines, m.snapshotStateLinesLocked("INITIAL", ts)...)
				m.initialLogged = true
			}
		case domain.BrokHostStatus:
			var h domain.HostStatus
			if err := json.Unmarshal(b.Payload, &h); err != nil || h.Name == "" {
				continue
			}
			m.hosts[h.Name] = h
			if h.CheckType == 1 && h.LastCheck != nil && !h.LastCheck.IsZero() {
				lc := h.LastCheck.UTC().Unix()
				if prev, ok := m.lastPassiveHost[h.Name]; !ok || prev != lc {
					m.lastPassiveHost[h.Name] = lc
					lines = append(lines, fmt.Sprintf("[%d] PASSIVE HOST CHECK: %s;%d;%s",
						lc, sanitizeLogField(h.Name), int(h.State), sanitizeOneLine(h.Output)))
				}
			}
		case domain.BrokServiceStatus:
			var s domain.ServiceStatus
			if err := json.Unmarshal(b.Payload, &s); err != nil || s.HostName == "" || s.Description == "" {
				continue
			}
			k := s.Key()
			m.services[k] = s
			if s.CheckType == 1 && s.LastCheck != nil && !s.LastCheck.IsZero() {
				lc := s.LastCheck.UTC().Unix()
				if prev, ok := m.lastPassiveSvc[k]; !ok || prev != lc {
					m.lastPassiveSvc[k] = lc
					lines = append(lines, fmt.Sprintf("[%d] PASSIVE SERVICE CHECK: %s;%s;%d;%s",
						lc, sanitizeLogField(s.HostName), sanitizeLogField(s.Description), int(s.State), sanitizeOneLine(s.Output)))
				}
			}
		default:
			if line, ok := formatNagiosLogLine(b); ok {
				lines = append(lines, line)
			}
		}
	}
	return m.out.writeLines(lines)
}

func formatNagiosLogLine(b domain.Brok) (string, bool) {
	switch b.Type {
	case domain.BrokStateHistory:
		var e domain.StateHistoryEntry
		if err := json.Unmarshal(b.Payload, &e); err != nil {
			return "", false
		}
		ts := e.OccurredAt
		if ts.IsZero() {
			ts = b.Timestamp
		}
		if e.ObjectType == domain.ObjectService || e.ServiceDesc != "" {
			return fmt.Sprintf("[%d] SERVICE ALERT: %s;%s;%s;%s;%d;%s",
				ts.UTC().Unix(),
				sanitizeLogField(e.HostName),
				sanitizeLogField(e.ServiceDesc),
				sanitizeLogField(strings.ToUpper(e.State)),
				e.StateType.String(),
				e.Attempt,
				sanitizeOneLine(e.Output),
			), true
		}
		return fmt.Sprintf("[%d] HOST ALERT: %s;%s;%s;%d;%s",
			ts.UTC().Unix(),
			sanitizeLogField(e.HostName),
			sanitizeLogField(strings.ToUpper(e.State)),
			e.StateType.String(),
			e.Attempt,
			sanitizeOneLine(e.Output),
		), true

	case domain.BrokNotification:
		var n domain.NotificationLogEntry
		if err := json.Unmarshal(b.Payload, &n); err != nil {
			return "", false
		}
		ts := n.OccurredAt
		if ts.IsZero() {
			ts = b.Timestamp
		}
		switch strings.ToUpper(strings.TrimSpace(n.NotificationType)) {
		case domain.NotificationFlappingStart, domain.NotificationFlappingStop, domain.NotificationFlappingDisabled:
			action := "STARTED"
			switch strings.ToUpper(strings.TrimSpace(n.NotificationType)) {
			case domain.NotificationFlappingStop:
				action = "STOPPED"
			case domain.NotificationFlappingDisabled:
				action = "DISABLED"
			}
			if n.ObjectType == domain.ObjectService || n.ServiceDesc != "" {
				return fmt.Sprintf("[%d] SERVICE FLAPPING ALERT: %s;%s;%s;%s",
					ts.UTC().Unix(),
					sanitizeLogField(n.HostName),
					sanitizeLogField(n.ServiceDesc),
					action,
					sanitizeOneLine(n.Output),
				), true
			}
			return fmt.Sprintf("[%d] HOST FLAPPING ALERT: %s;%s;%s",
				ts.UTC().Unix(),
				sanitizeLogField(n.HostName),
				action,
				sanitizeOneLine(n.Output),
			), true
		}
		stateLabel := sanitizeLogField(strings.ToUpper(n.State))
		if n.NotificationType != "" && n.NotificationType != domain.NotificationProblem {
			stateLabel = sanitizeLogField(strings.ToUpper(n.NotificationType))
			if n.State != "" && !strings.EqualFold(n.State, n.NotificationType) {
				stateLabel = fmt.Sprintf("%s (%s)", stateLabel, sanitizeLogField(strings.ToUpper(n.State)))
			}
		}
		if n.ObjectType == domain.ObjectService || n.ServiceDesc != "" {
			return fmt.Sprintf("[%d] SERVICE NOTIFICATION: %s;%s;%s;%s;%s;%s",
				ts.UTC().Unix(),
				sanitizeLogField(n.ContactName),
				sanitizeLogField(n.HostName),
				sanitizeLogField(n.ServiceDesc),
				stateLabel,
				sanitizeLogField(n.CommandName),
				sanitizeOneLine(n.Output),
			), true
		}
		return fmt.Sprintf("[%d] HOST NOTIFICATION: %s;%s;%s;%s;%s",
			ts.UTC().Unix(),
			sanitizeLogField(n.ContactName),
			sanitizeLogField(n.HostName),
			stateLabel,
			sanitizeLogField(n.CommandName),
			sanitizeOneLine(n.Output),
		), true

	case domain.BrokDowntime:
		var dt domain.Downtime
		if err := json.Unmarshal(b.Payload, &dt); err != nil {
			return "", false
		}
		ts := b.Timestamp
		if ts.IsZero() {
			ts = dt.CreatedAt
		}
		action := "STARTED"
		switch {
		case dt.Cancelled:
			action = "CANCELLED"
		case !dt.Active:
			action = "STOPPED"
		}
		if dt.ObjectType == domain.ObjectService || dt.ServiceDesc != "" {
			return fmt.Sprintf("[%d] SERVICE DOWNTIME ALERT: %s;%s;%s;%s",
				ts.UTC().Unix(),
				sanitizeLogField(dt.HostName),
				sanitizeLogField(dt.ServiceDesc),
				action,
				sanitizeOneLine(dt.Comment),
			), true
		}
		return fmt.Sprintf("[%d] HOST DOWNTIME ALERT: %s;%s;%s",
			ts.UTC().Unix(),
			sanitizeLogField(dt.HostName),
			action,
			sanitizeOneLine(dt.Comment),
		), true

	case domain.BrokAcknowledgement:
		var ack domain.Acknowledgement
		if err := json.Unmarshal(b.Payload, &ack); err != nil || !ack.Active {
			return "", false
		}
		ts := ack.CreatedAt
		if ts.IsZero() {
			ts = b.Timestamp
		}
		sticky := 1
		if ack.Sticky {
			sticky = 2
		}
		if ack.ObjectType == domain.ObjectService || ack.ServiceDesc != "" {
			return fmt.Sprintf("[%d] EXTERNAL COMMAND: ACKNOWLEDGE_SVC_PROBLEM;%s;%s;%d;%d;%d;%s;%s",
				ts.UTC().Unix(),
				sanitizeLogField(ack.HostName),
				sanitizeLogField(ack.ServiceDesc),
				sticky,
				boolInt(ack.Notify),
				boolInt(ack.Persistent),
				sanitizeLogField(ack.Author),
				sanitizeOneLine(ack.Comment),
			), true
		}
		return fmt.Sprintf("[%d] EXTERNAL COMMAND: ACKNOWLEDGE_HOST_PROBLEM;%s;%d;%d;%d;%s;%s",
			ts.UTC().Unix(),
			sanitizeLogField(ack.HostName),
			sticky,
			boolInt(ack.Notify),
			boolInt(ack.Persistent),
			sanitizeLogField(ack.Author),
			sanitizeOneLine(ack.Comment),
		), true
	default:
		return "", false
	}
}

func (m *nagiosLogModule) Close() error {
	if m.out == nil {
		return nil
	}
	err := m.out.close()
	m.out = nil
	return err
}

// --- 3. perfdata-file / service-perfdata / host-perfdata module (Nagios/PNP4Nagios TSV) ---

type perfdataFileModule struct {
	name string
	mode string // "both" | "service" | "host"
	out  *rotatingAppendFile
}

func (m *perfdataFileModule) Name() string {
	if m.name != "" {
		return m.name
	}
	return "perfdata-file"
}

func (m *perfdataFileModule) Init(_ context.Context, cfg map[string]any) error {
	mode := m.mode
	if override := strings.ToLower(cfgString(cfg, "mode")); override != "" {
		mode = override
	}
	if mode == "" {
		mode = "both"
	}
	switch mode {
	case "both", "service", "host":
	default:
		return fmt.Errorf("%s module invalid mode %q (expected both, service, or host)", m.Name(), mode)
	}
	maxBytes, err := cfgInt64(cfg, defaultCompatMaxFileBytes, "max_bytes")
	if err != nil {
		return err
	}
	if maxBytes < 0 {
		return fmt.Errorf("%s module max_bytes must be >= 0", m.Name())
	}
	out, err := openRotatingAppendFile(cfgString(cfg, "path"), m.Name(), maxBytes)
	if err != nil {
		return err
	}
	m.mode = mode
	m.out = out
	return nil
}

func (m *perfdataFileModule) HandleBroks(_ context.Context, broks []domain.Brok) error {
	if m.out == nil {
		return fmt.Errorf("%s module not initialized", m.Name())
	}
	type groupKey struct {
		host string
		svc  string
		ts   int64
	}
	var lines []string
	for _, b := range broks {
		if b.Type != domain.BrokPerfdata {
			continue
		}
		var batch domain.PerfdataBatchPayload
		if err := json.Unmarshal(b.Payload, &batch); err != nil || len(batch.Points) == 0 {
			continue
		}
		var order []groupKey
		groups := make(map[groupKey][]string)
		for _, pt := range batch.Points {
			isSvc := pt.ServiceDesc != ""
			if m.mode == "service" && !isSvc {
				continue
			}
			if m.mode == "host" && isSvc {
				continue
			}
			ts := pt.Time
			if ts.IsZero() {
				ts = b.Timestamp
			}
			gk := groupKey{host: pt.HostName, svc: pt.ServiceDesc, ts: ts.UTC().Unix()}
			if _, ok := groups[gk]; !ok {
				order = append(order, gk)
			}
			groups[gk] = append(groups[gk], formatPerfdataMetric(pt))
		}
		for _, gk := range order {
			perfStr := strings.Join(groups[gk], " ")
			if gk.svc != "" {
				lines = append(lines, fmt.Sprintf(
					"DATATYPE::SERVICEPERFDATA\tTIMET::%d\tHOSTNAME::%s\tSERVICEDESC::%s\tSERVICEPERFDATA::%s",
					gk.ts, sanitizeTSV(gk.host), sanitizeTSV(gk.svc), sanitizeTSV(perfStr),
				))
			} else {
				lines = append(lines, fmt.Sprintf(
					"DATATYPE::HOSTPERFDATA\tTIMET::%d\tHOSTNAME::%s\tHOSTPERFDATA::%s",
					gk.ts, sanitizeTSV(gk.host), sanitizeTSV(perfStr),
				))
			}
		}
	}
	return m.out.writeLines(lines)
}

func formatPerfdataMetric(pt domain.PerfdataPoint) string {
	label := strings.ReplaceAll(sanitizeTSV(pt.Metric), "'", "''")
	fmtOpt := func(v *float64) string {
		if v == nil {
			return ""
		}
		return strconv.FormatFloat(*v, 'g', -1, 64)
	}
	return fmt.Sprintf("'%s'=%s%s;%s;%s;%s;%s",
		label,
		strconv.FormatFloat(pt.Value, 'g', -1, 64),
		sanitizeTSV(pt.UOM),
		fmtOpt(pt.Warn),
		fmtOpt(pt.Crit),
		fmtOpt(pt.Min),
		fmtOpt(pt.Max),
	)
}

func (m *perfdataFileModule) Close() error {
	if m.out == nil {
		return nil
	}
	err := m.out.close()
	m.out = nil
	return err
}

// --- 4. syslog module (cross-platform pure-Go RFC 5424 / RFC 3164 emitter) ---

type syslogModule struct {
	mu       sync.Mutex
	network  string
	addr     string
	format   string // "rfc5424" | "rfc3164"
	facility int
	appName  string
	hostname string
	timeout  time.Duration
	pid      int
	conn     net.Conn
}

func (m *syslogModule) Name() string { return "syslog" }

func (m *syslogModule) Init(_ context.Context, cfg map[string]any) error {
	addr := cfgString(cfg, "addr", "address")
	if addr == "" {
		host := cfgString(cfg, "host")
		port := cfgString(cfg, "port")
		if host != "" && port != "" {
			addr = net.JoinHostPort(host, port)
		}
	}
	if addr == "" {
		return errors.New("syslog broker module requires config key \"addr\" (host:port)")
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return fmt.Errorf("syslog module invalid addr %q: %w", addr, err)
	}
	network := strings.ToLower(cfgString(cfg, "network", "protocol"))
	if network == "" {
		network = "udp"
	}
	switch network {
	case "udp", "udp4", "udp6", "tcp", "tcp4", "tcp6":
	default:
		return fmt.Errorf("syslog module unsupported network %q (expected udp or tcp)", network)
	}
	format := strings.ToLower(cfgString(cfg, "format"))
	if format == "" {
		format = "rfc5424"
	}
	switch format {
	case "rfc5424", "rfc3164":
	default:
		return fmt.Errorf("syslog module unsupported format %q (expected rfc5424 or rfc3164)", format)
	}
	fac, err := cfgInt64(cfg, defaultSyslogFacility, "facility")
	if err != nil {
		return err
	}
	if fac < 0 || fac > 23 {
		return fmt.Errorf("syslog module facility %d out of range [0..23]", fac)
	}
	timeout, err := cfgDuration(cfg, defaultSyslogTimeout, "timeout")
	if err != nil {
		return err
	}
	if timeout <= 0 {
		timeout = defaultSyslogTimeout
	}
	appName := sanitizeSyslogToken(cfgString(cfg, "app_name", "tag"), "shinken-go", 48)
	hostname := cfgString(cfg, "hostname")
	if hostname == "" {
		if h, herr := os.Hostname(); herr == nil && h != "" {
			hostname = h
		} else {
			hostname = "localhost"
		}
	}
	hostname = sanitizeSyslogToken(hostname, "localhost", 255)

	m.mu.Lock()
	m.network = network
	m.addr = addr
	m.format = format
	m.facility = int(fac)
	m.appName = appName
	m.hostname = hostname
	m.timeout = timeout
	m.pid = os.Getpid()
	m.conn = nil
	m.mu.Unlock()
	return nil
}

func sanitizeSyslogToken(s, fallback string, maxLen int) string {
	s = strings.TrimSpace(sanitizeOneLine(s))
	s = strings.Map(func(r rune) rune {
		if r <= 0x20 || r > 0x7e {
			return '_'
		}
		return r
	}, s)
	if s == "" {
		return fallback
	}
	if len(s) > maxLen {
		return s[:maxLen]
	}
	return s
}

func syslogSeverityForState(state string) int {
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "CRITICAL", "DOWN":
		return 3 // err
	case "WARNING", "UNREACHABLE", "UNKNOWN":
		return 4 // warning
	default:
		return 6 // info
	}
}

func (m *syslogModule) formatEvent(b domain.Brok) (string, bool) {
	var (
		ts  time.Time
		sev int
		msg string
		id  string
	)
	switch b.Type {
	case domain.BrokStateHistory:
		var e domain.StateHistoryEntry
		if err := json.Unmarshal(b.Payload, &e); err != nil {
			return "", false
		}
		ts = e.OccurredAt
		sev = syslogSeverityForState(e.State)
		id = "state"
		if e.ObjectType == domain.ObjectService || e.ServiceDesc != "" {
			msg = fmt.Sprintf("SERVICE ALERT: %s;%s;%s;%s;%d;%s",
				sanitizeLogField(e.HostName), sanitizeLogField(e.ServiceDesc),
				sanitizeLogField(strings.ToUpper(e.State)), e.StateType.String(), e.Attempt, sanitizeOneLine(e.Output))
		} else {
			msg = fmt.Sprintf("HOST ALERT: %s;%s;%s;%d;%s",
				sanitizeLogField(e.HostName), sanitizeLogField(strings.ToUpper(e.State)),
				e.StateType.String(), e.Attempt, sanitizeOneLine(e.Output))
		}
	case domain.BrokNotification:
		var n domain.NotificationLogEntry
		if err := json.Unmarshal(b.Payload, &n); err != nil {
			return "", false
		}
		ts = n.OccurredAt
		sev = syslogSeverityForState(n.State)
		if n.NotificationType == domain.NotificationRecovery {
			sev = 6
		}
		id = "notification"
		if n.ObjectType == domain.ObjectService || n.ServiceDesc != "" {
			msg = fmt.Sprintf("SERVICE NOTIFICATION: %s;%s;%s;%s;%s;%s",
				sanitizeLogField(n.ContactName), sanitizeLogField(n.HostName), sanitizeLogField(n.ServiceDesc),
				sanitizeLogField(strings.ToUpper(n.NotificationType)), sanitizeLogField(n.CommandName), sanitizeOneLine(n.Output))
		} else {
			msg = fmt.Sprintf("HOST NOTIFICATION: %s;%s;%s;%s;%s",
				sanitizeLogField(n.ContactName), sanitizeLogField(n.HostName),
				sanitizeLogField(strings.ToUpper(n.NotificationType)), sanitizeLogField(n.CommandName), sanitizeOneLine(n.Output))
		}
	case domain.BrokDowntime:
		var dt domain.Downtime
		if err := json.Unmarshal(b.Payload, &dt); err != nil {
			return "", false
		}
		ts = b.Timestamp
		sev = 5 // notice
		id = "downtime"
		action := "STARTED"
		switch {
		case dt.Cancelled:
			action = "CANCELLED"
		case !dt.Active:
			action = "STOPPED"
		}
		if dt.ObjectType == domain.ObjectService || dt.ServiceDesc != "" {
			msg = fmt.Sprintf("SERVICE DOWNTIME: %s;%s;%s;%s", sanitizeLogField(dt.HostName), sanitizeLogField(dt.ServiceDesc), action, sanitizeOneLine(dt.Comment))
		} else {
			msg = fmt.Sprintf("HOST DOWNTIME: %s;%s;%s", sanitizeLogField(dt.HostName), action, sanitizeOneLine(dt.Comment))
		}
	case domain.BrokAcknowledgement:
		var ack domain.Acknowledgement
		if err := json.Unmarshal(b.Payload, &ack); err != nil || !ack.Active {
			return "", false
		}
		ts = ack.CreatedAt
		sev = 5 // notice
		id = "ack"
		if ack.ObjectType == domain.ObjectService || ack.ServiceDesc != "" {
			msg = fmt.Sprintf("SERVICE ACKNOWLEDGEMENT: %s;%s;%s;%s", sanitizeLogField(ack.HostName), sanitizeLogField(ack.ServiceDesc), sanitizeLogField(ack.Author), sanitizeOneLine(ack.Comment))
		} else {
			msg = fmt.Sprintf("HOST ACKNOWLEDGEMENT: %s;%s;%s", sanitizeLogField(ack.HostName), sanitizeLogField(ack.Author), sanitizeOneLine(ack.Comment))
		}
	default:
		return "", false
	}
	if ts.IsZero() {
		ts = b.Timestamp
	}
	if ts.IsZero() {
		ts = time.Now().UTC()
	} else {
		ts = ts.UTC()
	}
	pri := m.facility*8 + sev
	if m.format == "rfc3164" {
		return fmt.Sprintf("<%d>%s %s %s[%d]: %s\n", pri, ts.Format(time.Stamp), m.hostname, m.appName, m.pid, msg), true
	}
	return fmt.Sprintf("<%d>1 %s %s %s %d %s - %s\n", pri, ts.Format(time.RFC3339), m.hostname, m.appName, m.pid, id, msg), true
}

func (m *syslogModule) ensureConnLocked() (net.Conn, error) {
	if m.conn != nil {
		return m.conn, nil
	}
	conn, err := net.DialTimeout(m.network, m.addr, m.timeout)
	if err != nil {
		return nil, err
	}
	m.conn = conn
	return conn, nil
}

func (m *syslogModule) HandleBroks(_ context.Context, broks []domain.Brok) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.addr == "" {
		return errors.New("syslog module not initialized")
	}
	var errs []error
	for _, b := range broks {
		line, ok := m.formatEvent(b)
		if !ok {
			continue
		}
		if err := m.sendLocked([]byte(line)); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (m *syslogModule) sendLocked(payload []byte) error {
	for attempt := range 2 {
		conn, err := m.ensureConnLocked()
		if err != nil {
			return err
		}
		if err := conn.SetWriteDeadline(time.Now().Add(m.timeout)); err != nil {
			_ = conn.Close()
			m.conn = nil
			if attempt == 0 {
				continue
			}
			return err
		}
		if _, err := conn.Write(payload); err != nil {
			_ = conn.Close()
			m.conn = nil
			if attempt == 0 {
				continue
			}
			return err
		}
		return nil
	}
	return errors.New("syslog send failed")
}

func (m *syslogModule) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conn != nil {
		err := m.conn.Close()
		m.conn = nil
		return err
	}
	return nil
}
