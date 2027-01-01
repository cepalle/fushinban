// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/nagfmt"
	"github.com/cepalle/fushinban/internal/netguard"
)

const (
	defaultSyslogFacility = 16 // local0
	defaultSyslogTimeout  = 3 * time.Second
)

// Severities of RFC 5424.
const (
	syslogError   = 3
	syslogWarning = 4
	syslogNotice  = 5
	syslogInfo    = 6
)

// syslogModule sends the event log to a syslog server, over RFC 5424 or RFC 3164.
type syslogModule struct {
	broker  *Daemon
	journal nagfmt.Journal

	network  string
	addr     string
	format   string // "rfc5424" | "rfc3164"
	facility int
	appName  string
	hostname string
	timeout  time.Duration
	dialer   *netguard.SafeDialer
	pid      int
	conn     net.Conn
	// bestEffort leaves out what cannot be sent, as the syslog function of the system does.
	bestEffort bool
}

// newLocalSyslog returns the module that use_syslog asks for: it writes to the syslog of this
// computer what Nagios would.
func newLocalSyslog(socket string) BrokerModule {
	return &syslogModule{
		network: "unixgram", addr: socket, format: "local", facility: 1, // user
		appName: "nagios", timeout: defaultSyslogTimeout, pid: os.Getpid(), bestEffort: true,
	}
}

// localSyslogSocket is where the syslog of this computer listens, "" when there is none.
func localSyslogSocket() string {
	for _, path := range []string{"/dev/log", "/var/run/syslog", "/var/run/log"} {
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	return ""
}

func (m *syslogModule) setBroker(d *Daemon) { m.broker = d }

func (m *syslogModule) Name() string          { return "syslog" }
func (m *syslogModule) NeedsLongOutput() bool { return false }

func (m *syslogModule) Init(_ context.Context, cfg map[string]any) error {
	if m.format == "local" {
		return nil
	}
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
	appName := sanitizeSyslogToken(cfgString(cfg, "app_name", "tag"), "fushinban", 48)
	hostname := cfgString(cfg, "hostname")
	if hostname == "" {
		if h, herr := os.Hostname(); herr == nil && h != "" {
			hostname = h
		} else {
			hostname = "localhost"
		}
	}
	hostname = sanitizeSyslogToken(hostname, "localhost", 255)

	policy, err := moduleNetPolicy(cfg, timeout, false)
	if err != nil {
		return fmt.Errorf("syslog module network policy: %w", err)
	}

	m.network = network
	m.addr = addr
	m.format = format
	m.facility = int(fac)
	m.appName = appName
	m.hostname = hostname
	m.timeout = timeout
	m.dialer = netguard.NewSafeDialer(policy)
	m.pid = os.Getpid()
	m.conn = nil
	return nil
}

func sanitizeSyslogToken(s, fallback string, maxLen int) string {
	s = strings.TrimSpace(s)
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

func syslogSeverity(e *nagfmt.Entry) int {
	switch e.Topic {
	case nagfmt.TopicDowntime, nagfmt.TopicExternalCommand:
		return syslogNotice
	default:
	}
	switch e.State {
	case "CRITICAL", "DOWN":
		return syslogError
	case "WARNING", "UNREACHABLE", "UNKNOWN":
		return syslogWarning
	default:
		return syslogInfo
	}
}

// message formats an entry; id is the kind of the event the entry comes from.
func (m *syslogModule) message(e *nagfmt.Entry, id domain.BrokType) []byte {
	priority, at := m.facility*8+syslogSeverity(e), e.At.UTC()
	if m.format == "local" {
		return fmt.Appendf(nil, "<%d>%s %s[%d]: %s", m.facility*8+syslogInfo, e.At.Local().Format(time.Stamp), m.appName, m.pid, e.Text)
	}
	if m.format == "rfc3164" {
		return fmt.Appendf(nil, "<%d>%s %s %s[%d]: %s\n", priority, at.Format(time.Stamp), m.hostname, m.appName, m.pid, e.Text)
	}
	return fmt.Appendf(nil, "<%d>1 %s %s %s %d %s - %s\n", priority, at.Format(time.RFC3339), m.hostname, m.appName, m.pid, id, e.Text)
}

func (m *syslogModule) HandleBroks(ctx context.Context, broks []domain.Brok) error {
	if m.addr == "" {
		return errors.New("syslog module not initialized")
	}
	settings := m.broker.settings(ctx)
	for i := range broks {
		b := &broks[i]
		for _, e := range m.journal.Entries(b) {
			if !e.Wanted(&settings) {
				continue
			}
			// When the server does not answer, waiting for it once is enough.
			err := m.send(ctx, m.message(&e, b.Type))
			if err != nil && m.bestEffort {
				return nil
			}
			if err != nil {
				return fmt.Errorf("syslog %s: %w", m.addr, err)
			}
		}
	}
	return nil
}

// send writes a message, on a new connection if the current one is broken.
func (m *syslogModule) send(ctx context.Context, message []byte) error {
	if m.conn != nil {
		if err := m.write(message); err == nil {
			return nil
		}
	}
	var (
		conn net.Conn
		err  error
	)
	if m.network == "unixgram" || m.format == "local" {
		dialer := net.Dialer{Timeout: m.timeout}
		conn, err = dialer.DialContext(ctx, m.network, m.addr)
	} else {
		dialer := m.dialer
		if dialer == nil {
			p := netguard.MonitoringPolicy()
			p.DialTimeout = m.timeout
			dialer = netguard.NewSafeDialer(p)
		}
		conn, err = dialer.DialContext(ctx, m.network, m.addr)
	}
	if err != nil {
		return err
	}
	m.conn = conn
	return m.write(message)
}

func (m *syslogModule) write(message []byte) error {
	err := m.conn.SetWriteDeadline(time.Now().Add(m.timeout))
	if err == nil {
		_, err = m.conn.Write(message)
	}
	if err != nil {
		_ = m.conn.Close()
		m.conn = nil
	}
	return err
}

func (m *syslogModule) Close() error {
	if m.conn == nil {
		return nil
	}
	err := m.conn.Close()
	m.conn = nil
	return err
}
